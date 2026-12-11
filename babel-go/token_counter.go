package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"github.com/tiktoken-go/tokenizer"
)

// TokenCount describes the count of ordinary text, without chat framing,
// tool definitions, image tokens, or other provider-specific request overhead.
// Exact means exact for Encoding, not verified usage of an inferred model.
type TokenCount struct {
	Tokens   int
	Kind     string
	Source   string
	Scope    string
	Encoding string
	Version  string
}

const tokenCounterVersion = "v0.3.0"

func normalizeTokenEncoding(encoding string) string {
	switch encoding {
	case "", "estimate":
		return "estimate"
	case "cl100k_base", "o200k_base":
		return encoding
	}
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	if encoding == "" {
		return "estimate"
	}
	return encoding
}

// supportedTokenEncodings returns a fresh slice so callers cannot mutate the
// process-wide set. Encoding selection is deliberately independent of models.
func supportedTokenEncodings() []string {
	return []string{"estimate", "cl100k_base", "o200k_base"}
}

func validateTokenEncoding(encoding string) error {
	switch normalizeTokenEncoding(encoding) {
	case "estimate", "cl100k_base", "o200k_base":
		return nil
	default:
		return fmt.Errorf("unsupported token encoding %q; choose estimate, cl100k_base, or o200k_base", encoding)
	}
}

type tokenCodecState struct {
	once  sync.Once
	codec tokenizer.Codec
	err   error
}

// Only Encode is used. Decode builds a mutable reverse vocabulary in this
// library version and must not be called on these shared codecs.
var tokenCodecs = map[string]*tokenCodecState{
	"cl100k_base": {},
	"o200k_base":  {},
}

// tokenCountCache 缓存确定性的精确计数：同一段文本在同一编码下重复分词是纯浪费。
// 键为文本 SHA256 摘要 + 编码 ID（无堆分配、无 GC 指针）；采用 64 分片 RWMutex + Clock 淘汰，
// 并发代理热路径读命中走 RLock 零分配且避免热点键独占锁争抢。
const (
	tokenCountCacheShards = 64
	tokenCountCacheCap    = 4096
)

type tokenCountCacheKey struct {
	sum [32]byte
	enc uint8
}

type tokenCountCacheSlot struct {
	key    tokenCountCacheKey
	tokens int
	ref    atomic.Bool
	used   bool
}

type tokenCountCacheShard struct {
	mu      sync.RWMutex
	entries map[tokenCountCacheKey]int
	slots   []tokenCountCacheSlot
	hand    int
}

type shardedTokenCountCache struct {
	shards [tokenCountCacheShards]*tokenCountCacheShard
}

func newShardedTokenCountCache(capacity int) *shardedTokenCountCache {
	cache := &shardedTokenCountCache{}
	perShard := capacity / tokenCountCacheShards
	if perShard < 16 {
		perShard = 16
	}
	for i := range cache.shards {
		cache.shards[i] = &tokenCountCacheShard{
			entries: make(map[tokenCountCacheKey]int, perShard),
			slots:   make([]tokenCountCacheSlot, perShard),
		}
	}
	return cache
}

func (c *shardedTokenCountCache) shardFor(key tokenCountCacheKey) *tokenCountCacheShard {
	return c.shards[key.sum[0]&(tokenCountCacheShards-1)]
}

func (c *shardedTokenCountCache) Get(key tokenCountCacheKey) (int, bool) {
	s := c.shardFor(key)
	s.mu.RLock()
	idx, ok := s.entries[key]
	if !ok {
		s.mu.RUnlock()
		return 0, false
	}
	slot := &s.slots[idx]
	if !slot.ref.Load() {
		slot.ref.Store(true)
	}
	tokens := slot.tokens
	s.mu.RUnlock()
	return tokens, true
}

func (c *shardedTokenCountCache) Put(key tokenCountCacheKey, tokens int) {
	s := c.shardFor(key)
	s.mu.Lock()
	if idx, ok := s.entries[key]; ok {
		s.slots[idx].tokens = tokens
		s.slots[idx].ref.Store(true)
		s.mu.Unlock()
		return
	}
	for {
		slot := &s.slots[s.hand]
		if !slot.used {
			slot.key = key
			slot.tokens = tokens
			slot.used = true
			slot.ref.Store(true)
			s.entries[key] = s.hand
			s.hand = (s.hand + 1) % len(s.slots)
			s.mu.Unlock()
			return
		}
		if slot.ref.Load() {
			slot.ref.Store(false)
			s.hand = (s.hand + 1) % len(s.slots)
			continue
		}
		delete(s.entries, slot.key)
		slot.key = key
		slot.tokens = tokens
		slot.ref.Store(true)
		s.entries[key] = s.hand
		s.hand = (s.hand + 1) % len(s.slots)
		s.mu.Unlock()
		return
	}
}

var tokenCountCache = newShardedTokenCountCache(tokenCountCacheCap)

func sha256SumString(text string) [32]byte {
	// sha256.Sum256 only reads the slice synchronously without mutating or retaining it.
	return sha256.Sum256(unsafe.Slice(unsafe.StringData(text), len(text)))
}

func countExactTokens(text, encoding string) (int, error) {
	if !utf8.ValidString(text) {
		return 0, fmt.Errorf("cannot count tokens: text is not valid UTF-8")
	}
	state := tokenCodecs[encoding]
	if state == nil {
		return 0, fmt.Errorf("unsupported token encoding %q; choose estimate, cl100k_base, or o200k_base", encoding)
	}
	state.once.Do(func() {
		state.codec, state.err = tokenizer.Get(tokenizer.Encoding(encoding))
	})
	if state.err != nil {
		return 0, fmt.Errorf("cannot initialize token encoding %s: %w", encoding, state.err)
	}
	if text == "" {
		return 0, nil
	}
	encID := uint8(1)
	if encoding == "o200k_base" {
		encID = 2
	}
	key := tokenCountCacheKey{sum: sha256SumString(text), enc: encID}
	if cached, ok := tokenCountCache.Get(key); ok {
		return cached, nil
	}
	// This port's Encode treats special-token-looking strings as ordinary text.
	// User content such as <|endoftext|> is never promoted to a control token.
	ids, _, err := state.codec.Encode(text)
	if err != nil {
		return 0, fmt.Errorf("cannot count tokens with %s: %w", encoding, err)
	}
	tokens := len(ids)
	tokenCountCache.Put(key, tokens)
	return tokens, nil
}

func measureTokens(text, encoding string) (TokenCount, error) {
	encoding = normalizeTokenEncoding(encoding)
	switch encoding {
	case "estimate":
		if !utf8.ValidString(text) {
			return TokenCount{}, fmt.Errorf("cannot count tokens: text is not valid UTF-8")
		}
		return TokenCount{
			Tokens: estimateTokensBPE(text), Kind: "estimated", Source: "heuristic-v2",
			Scope: "text", Encoding: "estimate", Version: "2",
		}, nil
	case "cl100k_base", "o200k_base":
		tokens, err := countExactTokens(text, encoding)
		if err != nil {
			return TokenCount{}, err
		}
		return TokenCount{
			Tokens: tokens, Kind: "exact", Source: "tiktoken-go/tokenizer",
			Scope: "text", Encoding: encoding, Version: tokenCounterVersion,
		}, nil
	default:
		return TokenCount{}, fmt.Errorf("unsupported token encoding %q; choose estimate, cl100k_base, or o200k_base", encoding)
	}
}

// countProxyTokens 使用配置方案的 TokenEncoding 计量（cl100k_base / o200k_base
// 命中 64 分片 Clock 缓存），仅在未配置或发生极端编码错误时回退估算启发式。
func countProxyTokens(text, encoding string) int {
	norm := normalizeTokenEncoding(encoding)
	switch norm {
	case "estimate":
		return estimateTokensBPE(text)
	case "cl100k_base", "o200k_base":
		tokens, err := countExactTokens(text, norm)
		if err != nil {
			return estimateTokensBPE(text)
		}
		return tokens
	default:
		return estimateTokensBPE(text)
	}
}
