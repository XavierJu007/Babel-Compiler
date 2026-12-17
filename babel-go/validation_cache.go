package main

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const validationCacheSchemaVersion = "valcache-v1"

// ttlLRU 是带容量上限与过期时间的进程内 LRU。
// 内部 map 与链表延迟到首次写入时分配，避免 CLI 短命令在 init 期预分配大量堆内存。
type ttlLRU[K comparable, V any] struct {
	mu       sync.Mutex
	capacity int
	entries  map[K]*list.Element
	order    *list.List // 头部最新
	inited   atomic.Bool
}

type ttlEntry[K comparable, V any] struct {
	key     K
	value   V
	ttl     time.Duration
	expires time.Time
}

func newTTLLRU[K comparable, V any](capacity int) *ttlLRU[K, V] {
	if capacity <= 0 {
		capacity = 1024
	}
	return &ttlLRU[K, V]{capacity: capacity}
}

func (c *ttlLRU[K, V]) Get(key K) (V, bool) {
	val, _, ok := c.GetWithRemaining(key)
	return val, ok
}

func (c *ttlLRU[K, V]) GetWithRemaining(key K) (V, time.Duration, bool) {
	var zero V
	if !c.inited.Load() {
		return zero, 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) == 0 {
		return zero, 0, false
	}
	element, ok := c.entries[key]
	if !ok {
		return zero, 0, false
	}
	entry := element.Value.(*ttlEntry[K, V])
	now := time.Now()
	if !entry.expires.IsZero() && now.After(entry.expires) {
		c.order.Remove(element)
		delete(c.entries, key)
		return zero, 0, false
	}
	// Sliding TTL renewal keeps active multi-turn system/tool prefixes stable
	// instead of expiring mid-conversation and busting upstream prompt caches.
	if entry.ttl > 0 {
		entry.expires = now.Add(entry.ttl)
	}
	var remaining time.Duration
	if !entry.expires.IsZero() {
		remaining = entry.expires.Sub(now)
	}
	c.order.MoveToFront(element)
	return entry.value, remaining, true
}

func (c *ttlLRU[K, V]) Put(key K, value V, ttl time.Duration) {
	c.PutWithExpiry(key, value, ttl, ttl)
}

func (c *ttlLRU[K, V]) PutWithExpiry(key K, value V, ttl, initialRemaining time.Duration) {
	if ttl <= 0 || initialRemaining <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		capHint := c.capacity
		if capHint <= 0 {
			capHint = 1024
			c.capacity = capHint
		}
		c.entries = make(map[K]*list.Element, capHint)
		c.order = list.New()
		c.inited.Store(true)
	}
	expires := time.Now().Add(initialRemaining)
	if element, ok := c.entries[key]; ok {
		entry := element.Value.(*ttlEntry[K, V])
		entry.value = value
		entry.ttl = ttl
		entry.expires = expires
		c.order.MoveToFront(element)
		return
	}
	element := c.order.PushFront(&ttlEntry[K, V]{key: key, value: value, ttl: ttl, expires: expires})
	c.entries[key] = element
	for len(c.entries) > c.capacity {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*ttlEntry[K, V]).key)
	}
}

func (c *ttlLRU[K, V]) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
	c.order = nil
	c.inited.Store(false)
}

// validationCacheKey 覆盖全部会改变「通过/不通过」判断的因子：
// 候选内容、原策略版本、审阅提示词摘要、校验端点/模型/凭据、盲读阅读器，以及必含关键词。
type validationCacheKey struct {
	SourceSHA256          string `json:"source_sha256"`
	CandidateSHA256       string `json:"candidate_sha256"`
	ValidationMode        string `json:"validation_mode"`
	PolicyVersion         string `json:"policy_version"`
	PromptHash            string `json:"prompt_hash"`
	AuditEndpoint         string `json:"audit_endpoint"`
	AuditModel            string `json:"audit_model"`
	AuditCredSHA256       string `json:"audit_cred_sha256"`
	ReaderEndpoint        string `json:"reader_endpoint"`
	ReaderModel           string `json:"reader_model"`
	ReaderCredSHA256      string `json:"reader_cred_sha256"`
	RequiredKeywords      string `json:"required_keywords"`
	AuditDisableThinking  bool   `json:"audit_disable_thinking,omitempty"`
	AuditReasoningEffort  string `json:"audit_reasoning_effort,omitempty"`
	ReaderDisableThinking bool   `json:"reader_disable_thinking,omitempty"`
	ReaderReasoningEffort string `json:"reader_reasoning_effort,omitempty"`
}

// 16 分片：校验缓存是高并发下最热的共享结构，分片后跨请求不再抢同一把锁。
const validationCacheShards = 16

type shardedValidationCache struct {
	shards   [validationCacheShards]*ttlLRU[validationCacheKey, ValidationResult]
	shardBuf [validationCacheShards]ttlLRU[validationCacheKey, ValidationResult]
}

func newShardedValidationCache(capacity int) *shardedValidationCache {
	cache := &shardedValidationCache{}
	perShard := capacity / validationCacheShards
	if perShard < 16 {
		perShard = 16
	}
	for i := range cache.shards {
		cache.shardBuf[i].capacity = perShard
		cache.shards[i] = &cache.shardBuf[i]
	}
	return cache
}

func (c *shardedValidationCache) shardFor(key validationCacheKey) *ttlLRU[validationCacheKey, ValidationResult] {
	index := 0
	if key.CandidateSHA256 != "" {
		if value, err := strconv.ParseUint(string(key.CandidateSHA256[0]), 16, 8); err == nil {
			index = int(value) % validationCacheShards
		}
	}
	return c.shards[index]
}

func (c *shardedValidationCache) Get(key validationCacheKey) (ValidationResult, bool) {
	return c.shardFor(key).Get(key)
}

func (c *shardedValidationCache) GetWithRemaining(key validationCacheKey) (ValidationResult, time.Duration, bool) {
	return c.shardFor(key).GetWithRemaining(key)
}

func (c *shardedValidationCache) Put(key validationCacheKey, value ValidationResult, ttl time.Duration) {
	c.shardFor(key).Put(key, value, ttl)
}

func (c *shardedValidationCache) Reset() {
	for _, shard := range c.shards {
		shard.Reset()
	}
	resetVerifiedAdoptionCache()
}

var validationCache = newShardedValidationCache(4096)

// cloneValidationResult 复制 Issues/Stages，避免缓存与调用方共享可变切片。
func cloneValidationResult(result ValidationResult) ValidationResult {
	cloned := result
	cloned.Issues = append([]string(nil), result.Issues...)
	if result.Stages != nil {
		cloned.Stages = make([]ValidationStage, len(result.Stages))
		for i, stage := range result.Stages {
			stage.Issues = append([]string(nil), stage.Issues...)
			cloned.Stages[i] = stage
		}
	}
	return cloned
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func expectedPolicyVersionForMode(mode string) string {
	if normalizeValidationMode(mode) == "blind" {
		return blindValidationPolicyVersion
	}
	return validationPolicyVersion
}

var (
	comparePromptHashOnce sync.Once
	comparePromptSHA256   string
	blindPromptHashOnce   sync.Once
	blindPromptSHA256     string
)

func expectedPromptHashForMode(mode string) string {
	if normalizeValidationMode(mode) == "blind" {
		blindPromptHashOnce.Do(func() {
			blindPromptSHA256 = sha256Hex(blindReaderPrompt + "\x00" + blindComparatorPrompt)
		})
		return blindPromptSHA256
	}
	comparePromptHashOnce.Do(func() {
		comparePromptSHA256 = sha256Hex(verifyGatePrompt)
	})
	return comparePromptSHA256
}

func makeValidationCacheKey(req CompileReq, mode string, auditor, reader Profile, candidate string) validationCacheKey {
	normMode := normalizeValidationMode(mode)
	keywords := append([]string(nil), req.RequiredKeywords...)
	sort.Strings(keywords)
	auditKey := resolveAPIKeyBestEffort(auditor.APIKey)
	auditCredSHA256 := sha256Hex(auditKey)
	readerCredSHA256 := auditCredSHA256
	if reader.APIKey != auditor.APIKey {
		readerKey := resolveAPIKeyBestEffort(reader.APIKey)
		if readerKey != auditKey {
			readerCredSHA256 = sha256Hex(readerKey)
		}
	}
	return validationCacheKey{
		SourceSHA256:          sha256Hex(req.Text),
		CandidateSHA256:       sha256Hex(candidate),
		ValidationMode:        normMode,
		PolicyVersion:         expectedPolicyVersionForMode(normMode),
		PromptHash:            expectedPromptHashForMode(normMode),
		AuditEndpoint:         sanitizeEndpointForCacheKey(compilerRequestURL(auditor.BaseURL)),
		AuditModel:            auditor.Model,
		AuditCredSHA256:       auditCredSHA256,
		ReaderEndpoint:        sanitizeEndpointForCacheKey(compilerRequestURL(reader.BaseURL)),
		ReaderModel:           reader.Model,
		ReaderCredSHA256:      readerCredSHA256,
		RequiredKeywords:      strings.Join(keywords, "\x00"),
		AuditDisableThinking:  auditor.DisableThinking,
		AuditReasoningEffort:  normalizeReasoningEffort(auditor.ReasoningEffort),
		ReaderDisableThinking: reader.DisableThinking,
		ReaderReasoningEffort: normalizeReasoningEffort(reader.ReasoningEffort),
	}
}

type persistedValidationEntry struct {
	Key       validationCacheKey `json:"key"`
	Result    ValidationResult   `json:"result"`
	ExpiresAt int64              `json:"expires_at"`
}

type persistedValidationCacheFile struct {
	SchemaVersion string                     `json:"schema_version"`
	Entries       []persistedValidationEntry `json:"entries"`
}

var valCachePersistMutex sync.Mutex

func validationCacheFilePath() string {
	const localFile = "babel.valcache.json"
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_valcache.json")
}

func (c *shardedValidationCache) Snapshot(now time.Time) []persistedValidationEntry {
	var out []persistedValidationEntry
	for _, shard := range c.shards {
		if !shard.inited.Load() {
			continue
		}
		shard.mu.Lock()
		if shard.order != nil {
			for el := shard.order.Front(); el != nil; {
				next := el.Next()
				ent := el.Value.(*ttlEntry[validationCacheKey, ValidationResult])
				if !ent.expires.IsZero() && now.After(ent.expires) {
					shard.order.Remove(el)
					delete(shard.entries, ent.key)
					el = next
					continue
				}
				if ent.value.Status == "passed" {
					out = append(out, persistedValidationEntry{
						Key:       ent.key,
						Result:    cloneValidationResult(ent.value),
						ExpiresAt: ent.expires.Unix(),
					})
				}
				el = next
			}
		}
		shard.mu.Unlock()
	}
	if len(out) > proxyValidationCacheCapacity {
		sort.Slice(out, func(i, j int) bool {
			return out[i].ExpiresAt > out[j].ExpiresAt
		})
		out = out[:proxyValidationCacheCapacity]
	}
	return out
}

func (c *shardedValidationCache) LoadEntries(entries []persistedValidationEntry, now time.Time) int {
	loaded := 0
	for _, item := range entries {
		if item.Result.Status != "passed" || item.ExpiresAt <= now.Unix() {
			continue
		}
		normMode := normalizeValidationMode(item.Key.ValidationMode)
		if item.Key.PolicyVersion != expectedPolicyVersionForMode(normMode) ||
			item.Key.PromptHash != expectedPromptHashForMode(normMode) {
			continue
		}
		remaining := time.Unix(item.ExpiresAt, 0).Sub(now)
		if remaining <= 0 {
			continue
		}
		slidingTTL := proxyValidationCacheTTL
		if slidingTTL <= 0 {
			slidingTTL = remaining
		}
		c.shardFor(item.Key).PutWithExpiry(item.Key, cloneValidationResult(item.Result), slidingTTL, remaining)
		loaded++
	}
	return loaded
}

func saveValidationCacheErr() error {
	if !isStatePersistenceWritable() {
		return nil
	}
	valCachePersistMutex.Lock()
	defer valCachePersistMutex.Unlock()

	doc := persistedValidationCacheFile{
		SchemaVersion: validationCacheSchemaVersion,
		Entries:       validationCache.Snapshot(time.Now()),
	}
	if doc.Entries == nil {
		doc.Entries = []persistedValidationEntry{}
	}
	path := validationCacheFilePath()
	if err := writeJSONFileAtomic(path, ".babel-valcache-*", doc); err != nil {
		cacheFlushValDirty.Store(true)
		warnCachePersistFailure("validation_cache", path, err)
		return err
	}
	return nil
}

func saveValidationCache() {
	_ = saveValidationCacheErr()
}

const maxValCacheFileBytes = 32 * 1024 * 1024

func initValidationCacheFromDisk() {
	data, err := readBoundedRegularFile(validationCacheFilePath(), maxValCacheFileBytes)
	if err != nil {
		return
	}
	var doc persistedValidationCacheFile
	if err := json.Unmarshal(data, &doc); err != nil || doc.SchemaVersion != validationCacheSchemaVersion {
		return
	}
	validationCache.LoadEntries(doc.Entries, time.Now())
}

// validationRejectMemoKey 绑定同一原文、同一候选与同一校验配置；只用于代理负缓存。
func validationRejectMemoKey(key validationCacheKey) string {
	b, _ := json.Marshal(key)
	return "valfail\x00" + sha256Hex(string(b))
}
