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
	"unicode/utf8"
	"unsafe"
)

var cachePersistMutex sync.Mutex

var (
	diskCacheTrackedBytes  int64
	diskCacheTrackedLen    int
	diskCacheTrackedMapPtr uintptr
	diskCacheTrackedValid  bool
	diskCacheCount         atomic.Int64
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

func diskCacheBytesLocked() int64 {
	if diskCacheTrackedValid && len(diskCache) == diskCacheTrackedLen && diskCacheMapPtrLocked() == diskCacheTrackedMapPtr {
		return diskCacheTrackedBytes
	}
	return diskCacheApproxBytesLocked()
}

func diskCacheMapPtrLocked() uintptr {
	return reflect.ValueOf(diskCache).Pointer()
}

func syncDiskCacheTrackerLocked() {
	curPtr := diskCacheMapPtrLocked()
	if diskCacheTrackedValid && len(diskCache) == diskCacheTrackedLen && curPtr == diskCacheTrackedMapPtr {
		diskCacheCount.Store(int64(diskCacheTrackedLen))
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
	diskCacheCount.Store(int64(diskCacheTrackedLen))
}

func isDiskCacheEmpty() bool {
	cacheMutex.RLock()
	n := len(diskCache)
	if diskCacheCount.Load() != int64(n) {
		diskCacheCount.Store(int64(n))
	}
	cacheMutex.RUnlock()
	return n == 0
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
	diskCacheCount.Store(int64(len(diskCache)))
}

// ClearPersistenceResult describes the outcome of an explicit cache or audit history clear operation.
type ClearPersistenceResult struct {
	MemoryCleared        bool   `json:"memory_cleared"`
	PersistenceCommitted bool   `json:"persistence_committed"`
	RetryPending         bool   `json:"retry_pending"`
	PersistenceMode      string `json:"persistence_mode,omitempty"`
	Error                string `json:"error,omitempty"`
}

func clearAllRuntimeCachesWithResult() (int, ClearPersistenceResult) {
	cacheMutex.Lock()
	cleared := len(diskCache)
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedBytes = 0
	diskCacheTrackedLen = 0
	diskCacheTrackedMapPtr = diskCacheMapPtrLocked()
	diskCacheTrackedValid = true
	diskCacheCount.Store(0)
	cacheMutex.Unlock()
	validationCache.Reset()
	negativeCache.Reset()
	resetWarmupAdmissionCache()
	resetContextArtifactCache()
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()

	mode, writable, _, _, _, _ := currentPersistenceOwnership()
	if !writable {
		return cleared, ClearPersistenceResult{
			MemoryCleared:        true,
			PersistenceCommitted: false,
			RetryPending:         false,
			PersistenceMode:      mode,
		}
	}

	var firstErr error
	if err := saveDiskCacheOnlyErr(); err != nil {
		firstErr = err
	}
	valErr := error(nil)
	if proxyValidationCachePersist {
		valErr = saveValidationCacheErr()
	} else if _, err := os.Stat(validationCacheFilePath()); err == nil {
		valErr = saveValidationCacheErr()
	}
	if firstErr == nil && valErr != nil {
		firstErr = valErr
	}
	if firstErr != nil {
		return cleared, ClearPersistenceResult{
			MemoryCleared:        true,
			PersistenceCommitted: false,
			RetryPending:         true,
			PersistenceMode:      mode,
			Error:                sanitizeCircuitError(firstErr.Error()),
		}
	}
	return cleared, ClearPersistenceResult{
		MemoryCleared:        true,
		PersistenceCommitted: true,
		RetryPending:         false,
		PersistenceMode:      mode,
	}
}

// clearAllRuntimeCaches 清空磁盘/内存候选缓存、校验缓存、负缓存及预热频次记录，
// 并立即同步落盘空缓存，确保重启后不会回读旧缓存。
func clearAllRuntimeCaches() int {
	cleared, _ := clearAllRuntimeCachesWithResult()
	return cleared
}

func cacheFilePath() string {
	localCache := "babel.cache.json"
	if hasLocalWorkspaceConfig() {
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
	diskCacheCount.Store(int64(len(diskCache)))
	cacheMutex.Unlock()
}

func evictCacheIfNeededLocked() {
	syncDiskCacheTrackerLocked()
	byteLimit := maxCacheBytesLimit()
	totalBytes := diskCacheTrackedBytes
	if len(diskCache) <= maxCacheEntries && totalBytes <= byteLimit {
		diskCacheCount.Store(int64(len(diskCache)))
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
	diskCacheCount.Store(int64(len(diskCache)))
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
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func saveDiskCacheOnlyErr() error {
	if !isStatePersistenceWritable() {
		return nil
	}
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
		return err
	}
	return nil
}

func saveDiskCacheOnly() {
	_ = saveDiskCacheOnlyErr()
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
	if !isStatePersistenceWritable() {
		return
	}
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
	if !proxyValidationCachePersist || !isStatePersistenceWritable() {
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

const jsonHexDigits = "0123456789abcdef"

func sha256StringSum(s string) [32]byte {
	return sha256.Sum256(unsafe.Slice(unsafe.StringData(s), len(s)))
}

func writeBytesStringToHash(w io.Writer, scratch *[256]byte, s string) {
	for len(s) > 0 {
		n := copy(scratch[:], s)
		_, _ = w.Write(scratch[:n])
		s = s[n:]
	}
}

// writeJSONStringToHash streams encoding/json's exact string serialization into w
// using a stack buffer so large prompts never allocate intermediate buffers.
func writeJSONStringToHash(w io.Writer, scratch *[256]byte, s string) {
	quote := [1]byte{'"'}
	_, _ = w.Write(quote[:])
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= ' ' && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			if start < i {
				writeBytesStringToHash(w, scratch, s[start:i])
			}
			var esc [6]byte
			escLen := 2
			switch b {
			case '\\', '"':
				esc[0] = '\\'
				esc[1] = b
			case '\b':
				esc[0] = '\\'
				esc[1] = 'b'
			case '\f':
				esc[0] = '\\'
				esc[1] = 'f'
			case '\n':
				esc[0] = '\\'
				esc[1] = 'n'
			case '\r':
				esc[0] = '\\'
				esc[1] = 'r'
			case '\t':
				esc[0] = '\\'
				esc[1] = 't'
			default:
				esc[0] = '\\'
				esc[1] = 'u'
				esc[2] = '0'
				esc[3] = '0'
				esc[4] = jsonHexDigits[b>>4]
				esc[5] = jsonHexDigits[b&0xF]
				escLen = 6
			}
			_, _ = w.Write(esc[:escLen])
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				writeBytesStringToHash(w, scratch, s[start:i])
			}
			_, _ = w.Write([]byte("\ufffd"))
			i++
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				writeBytesStringToHash(w, scratch, s[start:i])
			}
			if r == '\u2028' {
				_, _ = w.Write([]byte(`\u2028`))
			} else {
				_, _ = w.Write([]byte(`\u2029`))
			}
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		writeBytesStringToHash(w, scratch, s[start:])
	}
	_, _ = w.Write(quote[:])
}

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
	endpoint := compilerRequestURL(p.BaseURL)
	effort := normalizeReasoningEffort(p.ReasoningEffort)

	h := sha256.New()
	var scratch [256]byte
	_, _ = h.Write([]byte(`{"Version":`))
	writeJSONStringToHash(h, &scratch, candidateCacheVersion)
	_, _ = h.Write([]byte(`,"Endpoint":`))
	writeJSONStringToHash(h, &scratch, endpoint)
	_, _ = h.Write([]byte(`,"Model":`))
	writeJSONStringToHash(h, &scratch, p.Model)
	_, _ = h.Write([]byte(`,"Dialect":`))
	writeJSONStringToHash(h, &scratch, dialect.Name)
	_, _ = h.Write([]byte(`,"PromptVersion":`))
	writeJSONStringToHash(h, &scratch, dialect.PromptHash)
	_, _ = h.Write([]byte(`,"PromptSHA256":`))
	writeJSONStringToHash(h, &scratch, promptDigest)
	_, _ = h.Write([]byte(`,"GuidanceSHA256":`))
	writeJSONStringToHash(h, &scratch, guidanceDigest)
	_, _ = h.Write([]byte(`,"CredentialSHA256":`))
	writeJSONStringToHash(h, &scratch, credentialDigest)
	_, _ = h.Write([]byte(`,"Text":`))
	writeJSONStringToHash(h, &scratch, text)
	if p.DisableThinking {
		_, _ = h.Write([]byte(`,"DisableThinking":true`))
	}
	if effort != "" {
		_, _ = h.Write([]byte(`,"ReasoningEffort":`))
		writeJSONStringToHash(h, &scratch, effort)
	}
	_, _ = h.Write([]byte{'}'})
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return hex.EncodeToString(sum[:])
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
	endpoint := compilerRequestURL(p.BaseURL)
	effort := normalizeReasoningEffort(p.ReasoningEffort)

	h := sha256.New()
	var scratch [256]byte
	_, _ = h.Write([]byte(`{"Version":`))
	writeJSONStringToHash(h, &scratch, chunkCacheVersion)
	_, _ = h.Write([]byte(`,"Endpoint":`))
	writeJSONStringToHash(h, &scratch, endpoint)
	_, _ = h.Write([]byte(`,"Model":`))
	writeJSONStringToHash(h, &scratch, p.Model)
	_, _ = h.Write([]byte(`,"Dialect":`))
	writeJSONStringToHash(h, &scratch, dialect.Name)
	_, _ = h.Write([]byte(`,"PromptVersion":`))
	writeJSONStringToHash(h, &scratch, dialect.PromptHash)
	_, _ = h.Write([]byte(`,"PromptSHA256":`))
	writeJSONStringToHash(h, &scratch, promptDigest)
	_, _ = h.Write([]byte(`,"GuidanceSHA256":`))
	writeJSONStringToHash(h, &scratch, guidanceDigest)
	_, _ = h.Write([]byte(`,"CredentialSHA256":`))
	writeJSONStringToHash(h, &scratch, credentialDigest)
	_, _ = h.Write([]byte(`,"ChunkRole":`))
	writeJSONStringToHash(h, &scratch, chunkRole)
	if englishOnly {
		_, _ = h.Write([]byte(`,"EnglishOnly":true`))
	} else {
		_, _ = h.Write([]byte(`,"EnglishOnly":false`))
	}
	_, _ = h.Write([]byte(`,"ChunkHintSHA256":`))
	writeJSONStringToHash(h, &scratch, hintDigest)
	_, _ = h.Write([]byte(`,"Text":`))
	writeJSONStringToHash(h, &scratch, chunkText)
	if p.DisableThinking {
		_, _ = h.Write([]byte(`,"DisableThinking":true`))
	}
	if effort != "" {
		_, _ = h.Write([]byte(`,"ReasoningEffort":`))
		writeJSONStringToHash(h, &scratch, effort)
	}
	_, _ = h.Write([]byte{'}'})
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return "chunk-v1:" + hex.EncodeToString(sum[:])
}
