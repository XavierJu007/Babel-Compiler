package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var cachePersistMutex sync.Mutex

var (
	diskCacheTrackedBytes  int64
	diskCacheTrackedLen    int
	diskCacheTrackedMapPtr uintptr
	diskCacheTrackedValid  bool
)

const (
	candidateCacheVersion = "candidate-v3"
	defaultMaxCacheBytes  = 32 * 1024 * 1024 // 32 MiB disk cache budget
)

func maxCacheBytesLimit() int64 {
	raw := strings.TrimSpace(os.Getenv("BABEL_CACHE_MAX_BYTES"))
	if raw == "" {
		return defaultMaxCacheBytes
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return n
	}
	return defaultMaxCacheBytes
}

func cacheEntryApproxBytes(key string, entry CacheEntry) int64 {
	return int64(len(key) + len(entry.Compiled) + len(entry.Model) + len(entry.Mode) + len(entry.CreatedAt) + 96)
}

func diskCacheApproxBytesLocked() int64 {
	var total int64
	for k, v := range diskCache {
		total += cacheEntryApproxBytes(k, v)
	}
	return total
}

func diskCacheMapPtrLocked() uintptr {
	return reflect.ValueOf(diskCache).Pointer()
}

func syncDiskCacheTrackerLocked() {
	curPtr := diskCacheMapPtrLocked()
	if diskCacheTrackedValid && len(diskCache) == diskCacheTrackedLen && curPtr == diskCacheTrackedMapPtr {
		return
	}
	if len(diskCache) == 0 {
		diskCacheTrackedBytes = 0
	} else {
		diskCacheTrackedBytes = diskCacheApproxBytesLocked()
	}
	diskCacheTrackedLen = len(diskCache)
	diskCacheTrackedMapPtr = curPtr
	diskCacheTrackedValid = true
}

func setDiskCacheEntryLocked(key string, entry CacheEntry) {
	syncDiskCacheTrackerLocked()
	if prev, exists := diskCache[key]; exists {
		diskCacheTrackedBytes -= cacheEntryApproxBytes(key, prev)
	} else {
		diskCacheTrackedLen++
	}
	diskCacheTrackedBytes += cacheEntryApproxBytes(key, entry)
	diskCache[key] = entry
}

// clearAllRuntimeCaches 清空磁盘/内存候选缓存、校验缓存、负缓存及预热频次记录，
// 并立即同步落盘空缓存，确保重启后不会回读旧缓存。
func clearAllRuntimeCaches() int {
	cacheMutex.Lock()
	cleared := len(diskCache)
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedBytes = 0
	diskCacheTrackedLen = 0
	diskCacheTrackedMapPtr = diskCacheMapPtrLocked()
	diskCacheTrackedValid = true
	cacheMutex.Unlock()
	validationCache.Reset()
	negativeCache.Reset()
	resetWarmupAdmissionCache()
	saveDiskCache()
	if !proxyValidationCachePersist {
		if _, err := os.Stat(validationCacheFilePath()); err == nil {
			saveValidationCache()
		}
	}
	return cleared
}

func cacheFilePath() string {
	localCache := "babel.cache.json"
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localCache
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localCache
	}
	return filepath.Join(home, ".babel_cache.json")
}

func initDiskCache() {
	readLimit := int64(maxCacheBytesLimit()) * 2
	if readLimit < 64*1024*1024 {
		readLimit = 64 * 1024 * 1024
	}
	data, err := readBoundedRegularFile(cacheFilePath(), readLimit)
	if err != nil {
		return
	}
	var restored map[string]CacheEntry
	if json.Unmarshal(data, &restored) != nil || restored == nil {
		return
	}
	for key, entry := range restored {
		entry.Audit = ""
		restored[key] = entry
	}
	cacheMutex.Lock()
	diskCache = restored
	diskCacheTrackedValid = false
	evictCacheIfNeededLocked()
	cacheMutex.Unlock()
}

func evictCacheIfNeededLocked() {
	syncDiskCacheTrackerLocked()
	byteLimit := maxCacheBytesLimit()
	totalBytes := diskCacheTrackedBytes
	if len(diskCache) <= maxCacheEntries && totalBytes <= byteLimit {
		return
	}
	type cacheOrderItem struct {
		key        string
		lastAccess int64
		size       int64
	}
	items := make([]cacheOrderItem, 0, len(diskCache))
	for k, v := range diskCache {
		items = append(items, cacheOrderItem{
			key:        k,
			lastAccess: v.LastAccess,
			size:       cacheEntryApproxBytes(k, v),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].lastAccess != items[j].lastAccess {
			return items[i].lastAccess < items[j].lastAccess
		}
		return items[i].key < items[j].key
	})
	for _, item := range items {
		if len(diskCache) <= maxCacheEntries && totalBytes <= byteLimit {
			break
		}
		delete(diskCache, item.key)
		totalBytes -= item.size
	}
	diskCacheTrackedBytes = totalBytes
	diskCacheTrackedLen = len(diskCache)
}

const cachePersistWarnInterval = 60 * time.Second

var (
	cachePersistWarnMu         sync.Mutex
	cachePersistWarnWriter     io.Writer = os.Stderr
	cachePersistWarnLastAt               = make(map[string]time.Time)
	cachePersistWarnSuppressed           = make(map[string]int64)
)

func warnCachePersistFailure(kind, path string, err error) {
	if err == nil {
		return
	}
	now := time.Now()
	cachePersistWarnMu.Lock()
	defer cachePersistWarnMu.Unlock()
	w := cachePersistWarnWriter
	last := cachePersistWarnLastAt[kind]
	emit := last.IsZero() || now.Sub(last) >= cachePersistWarnInterval
	if !emit {
		cachePersistWarnSuppressed[kind]++
		return
	}
	suppressed := cachePersistWarnSuppressed[kind]
	cachePersistWarnLastAt[kind] = now
	cachePersistWarnSuppressed[kind] = 0
	if w == nil {
		return
	}
	if suppressed > 0 {
		_, _ = fmt.Fprintf(w, "[babel] warning: failed to save %s (%s): %v (%d similar warnings suppressed)\n", kind, path, err, suppressed)
		return
	}
	_, _ = fmt.Fprintf(w, "[babel] warning: failed to save %s (%s): %v\n", kind, path, err)
}

func writeJSONFileAtomic(path, tempPattern string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func saveDiskCacheOnly() {
	// Serialize snapshots and atomically replace the file: concurrent compiles must
	// not truncate each other's JSON or let an older snapshot win a later write.
	cachePersistMutex.Lock()
	defer cachePersistMutex.Unlock()

	cacheMutex.Lock()
	evictCacheIfNeededLocked()
	snapshot := make(map[string]CacheEntry, len(diskCache))
	for k, v := range diskCache {
		snapshot[k] = v
	}
	cacheMutex.Unlock()

	// Marshal outside cacheMutex so large snapshots never stall concurrent readers.
	path := cacheFilePath()
	if err := writeJSONFileAtomic(path, ".babel-cache-*", snapshot); err != nil {
		cacheFlushDiskDirty.Store(true)
		warnCachePersistFailure("disk_cache", path, err)
	}
}

func saveDiskCache() {
	saveDiskCacheOnly()
	if proxyValidationCachePersist {
		saveValidationCache()
	}
}

var (
	cacheFlushMu        sync.Mutex
	cacheFlushActive    bool
	cacheFlushTrigger   chan struct{}
	cacheFlushStop      chan struct{}
	cacheFlushDone      chan struct{}
	cacheFlushDiskDirty atomic.Bool
	cacheFlushValDirty  atomic.Bool
)

// startAsyncCacheFlusher 在服务端模式把突发的缓存写入合并成一次落盘；
// 返回的 stop 函数会先停掉定时器再把未落盘的内容同步刷下去。
// 未启动时 scheduleDiskCacheSave 自动退回同步写盘，CLI 与单测行为不变。
func startAsyncCacheFlusher(debounce time.Duration) func() {
	if debounce <= 0 {
		debounce = 500 * time.Millisecond
	}
	cacheFlushMu.Lock()
	if cacheFlushActive {
		cacheFlushMu.Unlock()
		return func() {}
	}
	trigger := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	cacheFlushTrigger = trigger
	cacheFlushStop = stop
	cacheFlushDone = done
	cacheFlushActive = true
	cacheFlushMu.Unlock()

	go func() {
		defer close(done)
		var (
			timer   *time.Timer
			timerCh <-chan time.Time
			dirty   bool
		)
		stopTimer := func() {
			if timer != nil {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer = nil
				timerCh = nil
			}
		}
		flushDirty := func() {
			saveDisk := cacheFlushDiskDirty.Swap(false)
			saveVal := cacheFlushValDirty.Swap(false)
			if saveDisk {
				saveDiskCacheOnly()
			}
			if saveVal && proxyValidationCachePersist {
				saveValidationCache()
			}
		}
		for {
			select {
			case <-trigger:
				dirty = true
				if timer == nil {
					timer = time.NewTimer(debounce)
					timerCh = timer.C
				}
			case <-timerCh:
				timer = nil
				timerCh = nil
				if dirty {
					dirty = false
					flushDirty()
				}
			case <-stop:
				stopTimer()
				select {
				case <-trigger:
					dirty = true
				default:
				}
				if dirty {
					flushDirty()
				}
				return
			}
		}
	}()

	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cacheFlushMu.Lock()
			if !cacheFlushActive || cacheFlushStop != stop {
				cacheFlushMu.Unlock()
				return
			}
			cacheFlushActive = false
			cacheFlushTrigger = nil
			cacheFlushStop = nil
			cacheFlushDone = nil
			close(stop)
			cacheFlushMu.Unlock()
			<-done
			if cacheFlushDiskDirty.Swap(false) {
				saveDiskCacheOnly()
			}
			if cacheFlushValDirty.Swap(false) && proxyValidationCachePersist {
				saveValidationCache()
			}
		})
	}
}

func scheduleDiskCacheSave() {
	cacheFlushDiskDirty.Store(true)
	cacheFlushMu.Lock()
	active := cacheFlushActive
	trigger := cacheFlushTrigger
	cacheFlushMu.Unlock()
	if !active || trigger == nil {
		if cacheFlushDiskDirty.Swap(false) {
			saveDiskCacheOnly()
		}
		return
	}
	select {
	case trigger <- struct{}{}:
	default:
	}
}

func scheduleValidationCacheSave() {
	if !proxyValidationCachePersist {
		return
	}
	cacheFlushValDirty.Store(true)
	cacheFlushMu.Lock()
	active := cacheFlushActive
	trigger := cacheFlushTrigger
	cacheFlushMu.Unlock()
	if !active || trigger == nil {
		if cacheFlushValDirty.Swap(false) {
			saveValidationCache()
		}
		return
	}
	select {
	case trigger <- struct{}{}:
	default:
	}
}

const emptyStringSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

var composedCompilerPromptSHA256 = sha256Hex(composedCompilerPrompt)

func makeCacheKey(dialect Dialect, p Profile, text string) string {
	p = effectiveCompilerProfile(p)
	// Domain guidance is untrusted user-message data, but still affects the
	// generated candidate. Credentials can route the same endpoint/model to
	// different tenants, so isolate both persisted candidates and singleflight.
	// Only irreversible digests enter the identity; never persist a raw key.
	// Do not trim source text: whitespace can be part of a protected literal.
	promptDigest := composedCompilerPromptSHA256
	if dialect.Prompt != composedCompilerPrompt {
		promptDigest = sha256Hex(dialect.Prompt)
	}
	guidanceDigest := emptyStringSHA256
	if dialect.Guidance != "" {
		guidanceDigest = sha256Hex(dialect.Guidance)
	}
	credentialDigest := emptyStringSHA256
	if resolvedKey := resolveAPIKeyBestEffort(p.APIKey); resolvedKey != "" {
		credentialDigest = sha256Hex(resolvedKey)
	}
	identity := struct {
		Version          string
		Endpoint         string
		Model            string
		Dialect          string
		PromptVersion    string
		PromptSHA256     string
		GuidanceSHA256   string
		CredentialSHA256 string
		Text             string
		DisableThinking  bool   `json:",omitempty"`
		ReasoningEffort  string `json:",omitempty"`
	}{Version: candidateCacheVersion, Endpoint: compilerRequestURL(p.BaseURL), Model: p.Model,
		Dialect: dialect.Name, PromptVersion: dialect.PromptHash, PromptSHA256: promptDigest,
		GuidanceSHA256: guidanceDigest, CredentialSHA256: credentialDigest, Text: text,
		DisableThinking: p.DisableThinking, ReasoningEffort: normalizeReasoningEffort(p.ReasoningEffort)}
	raw, _ := json.Marshal(identity)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

const chunkCacheVersion = "chunk-v1"

// makeChunkCacheKey 为并行分块的单个章节生成隔离键，前缀 chunk-v1 防止与全文缓存碰撞。
func makeChunkCacheKey(dialect Dialect, p Profile, chunkText, chunkRole string, englishOnly bool, chunkHint string) string {
	p = effectiveCompilerProfile(p)
	promptDigest := composedCompilerPromptSHA256
	if dialect.Prompt != composedCompilerPrompt {
		promptDigest = sha256Hex(dialect.Prompt)
	}
	guidanceDigest := emptyStringSHA256
	if dialect.Guidance != "" {
		guidanceDigest = sha256Hex(dialect.Guidance)
	}
	credentialDigest := emptyStringSHA256
	if resolvedKey := resolveAPIKeyBestEffort(p.APIKey); resolvedKey != "" {
		credentialDigest = sha256Hex(resolvedKey)
	}
	hintDigest := emptyStringSHA256
	if chunkHint != "" {
		hintDigest = sha256Hex(chunkHint)
	}
	identity := struct {
		Version          string
		Endpoint         string
		Model            string
		Dialect          string
		PromptVersion    string
		PromptSHA256     string
		GuidanceSHA256   string
		CredentialSHA256 string
		ChunkRole        string
		EnglishOnly      bool
		ChunkHintSHA256  string
		Text             string
		DisableThinking  bool   `json:",omitempty"`
		ReasoningEffort  string `json:",omitempty"`
	}{
		Version: chunkCacheVersion, Endpoint: compilerRequestURL(p.BaseURL), Model: p.Model,
		Dialect: dialect.Name, PromptVersion: dialect.PromptHash, PromptSHA256: promptDigest,
		GuidanceSHA256: guidanceDigest, CredentialSHA256: credentialDigest,
		ChunkRole: chunkRole, EnglishOnly: englishOnly, ChunkHintSHA256: hintDigest, Text: chunkText,
		DisableThinking: p.DisableThinking, ReasoningEffort: normalizeReasoningEffort(p.ReasoningEffort),
	}
	raw, _ := json.Marshal(identity)
	h := sha256.Sum256(raw)
	return "chunk-v1:" + hex.EncodeToString(h[:])
}
