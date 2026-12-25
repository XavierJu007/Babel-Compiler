package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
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
	inited  atomic.Bool
}

type shardedTokenCountCache struct {
	perShard int
	shards   [tokenCountCacheShards]*tokenCountCacheShard
	shardBuf [tokenCountCacheShards]tokenCountCacheShard
}

func newShardedTokenCountCache(capacity int) *shardedTokenCountCache {
	perShard := capacity / tokenCountCacheShards
	if perShard < 16 {
		perShard = 16
	}
	cache := &shardedTokenCountCache{perShard: perShard}
	for i := range cache.shards {
		cache.shards[i] = &cache.shardBuf[i]
	}
	return cache
}

func (c *shardedTokenCountCache) shardFor(key tokenCountCacheKey) *tokenCountCacheShard {
	return c.shards[key.sum[0]&(tokenCountCacheShards-1)]
}

func (c *shardedTokenCountCache) Get(key tokenCountCacheKey) (int, bool) {
	s := c.shardFor(key)
	if !s.inited.Load() {
		return 0, false
	}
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
	if s.entries == nil {
		perShard := c.perShard
		if perShard < 16 {
			perShard = 16
		}
		s.entries = make(map[tokenCountCacheKey]int, perShard)
		s.slots = make([]tokenCountCacheSlot, perShard)
		s.inited.Store(true)
	}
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

// Exact BPE piece token-count caches eliminate repeated dlclark/regexp2 full-document
// scans and Match allocations on cold cache misses while preserving bit-for-bit parity.
// Tier 1: lock-free direct-mapped atomic cache for pieces <= 7 bytes (exact key packed into uint64).
// Tier 2: 64-shard RWMutex clock cache for pieces 8..64 bytes.
const (
	bpeShortPieceCacheSize = 16384
	bpeShortCountShift     = 56
	bpeShortCountMask      = uint64(7) << bpeShortCountShift
	bpeMedPieceShards      = 64
	bpeMedPiecePerShard    = 64
	bpeMedPieceMaxLen      = 64
)

var bpeShortPieceCache [bpeShortPieceCacheSize]atomic.Uint64

type bpeMedPieceKey struct {
	piece string
	enc   uint8
}

type bpeMedPieceSlot struct {
	key    bpeMedPieceKey
	tokens int
	ref    atomic.Bool
	used   bool
}

type bpeMedPieceShard struct {
	mu      sync.RWMutex
	entries map[bpeMedPieceKey]int
	slots   []bpeMedPieceSlot
	hand    int
	inited  atomic.Bool
}

type shardedBPEMedPieceCache struct {
	shards   [bpeMedPieceShards]*bpeMedPieceShard
	shardBuf [bpeMedPieceShards]bpeMedPieceShard
}

func newShardedBPEMedPieceCache() *shardedBPEMedPieceCache {
	c := &shardedBPEMedPieceCache{}
	for i := range c.shards {
		c.shards[i] = &c.shardBuf[i]
	}
	return c
}

var bpeMedPieceCache = newShardedBPEMedPieceCache()

func bpeMedShardIndex(piece string, enc uint8) int {
	h := uint32(2166136261) ^ uint32(enc)
	for i := 0; i < len(piece); i++ {
		h ^= uint32(piece[i])
		h *= 16777619
	}
	return int(h & (bpeMedPieceShards - 1))
}

func (c *shardedBPEMedPieceCache) Get(piece string, enc uint8) (int, bool) {
	s := c.shards[bpeMedShardIndex(piece, enc)]
	if !s.inited.Load() {
		return 0, false
	}
	s.mu.RLock()
	idx, ok := s.entries[bpeMedPieceKey{piece: piece, enc: enc}]
	if !ok {
		s.mu.RUnlock()
		return 0, false
	}
	slot := &s.slots[idx]
	if !slot.ref.Load() {
		slot.ref.Store(true)
	}
	tok := slot.tokens
	s.mu.RUnlock()
	return tok, true
}

func (c *shardedBPEMedPieceCache) Put(piece string, enc uint8, tokens int) {
	s := c.shards[bpeMedShardIndex(piece, enc)]
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[bpeMedPieceKey]int, bpeMedPiecePerShard)
		s.slots = make([]bpeMedPieceSlot, bpeMedPiecePerShard)
		s.inited.Store(true)
	}
	if idx, ok := s.entries[bpeMedPieceKey{piece: piece, enc: enc}]; ok {
		s.slots[idx].tokens = tokens
		s.slots[idx].ref.Store(true)
		s.mu.Unlock()
		return
	}
	cloned := bpeMedPieceKey{piece: strings.Clone(piece), enc: enc}
	for {
		slot := &s.slots[s.hand]
		if !slot.used {
			slot.key = cloned
			slot.tokens = tokens
			slot.used = true
			slot.ref.Store(true)
			s.entries[cloned] = s.hand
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
		slot.key = cloned
		slot.tokens = tokens
		slot.ref.Store(true)
		s.entries[cloned] = s.hand
		s.hand = (s.hand + 1) % len(s.slots)
		s.mu.Unlock()
		return
	}
}

func packShortPieceKey(piece string, encID uint8) (uint64, uint64) {
	var packed uint64
	for i := 0; i < len(piece); i++ {
		packed |= uint64(piece[i]) << (uint(i) * 8)
	}
	encBit := uint64(0)
	if encID == 2 {
		encBit = 1
	}
	keyPart := (uint64(1) << 63) | (encBit << 62) | (uint64(len(piece)-1) << 59) | packed
	h := keyPart * 0x9e3779b97f4a7c15
	idx := (h ^ (h >> 32)) & (bpeShortPieceCacheSize - 1)
	return keyPart, idx
}

func countBPEPieceTokens(piece string, encID uint8, codec tokenizer.Codec) (int, error) {
	if len(piece) <= 7 {
		keyPart, idx := packShortPieceKey(piece, encID)
		v := bpeShortPieceCache[idx].Load()
		if (v & ^bpeShortCountMask) == keyPart {
			return int((v >> bpeShortCountShift) & 7), nil
		}
		ids, _, err := codec.Encode(piece)
		if err != nil {
			return 0, err
		}
		n := len(ids)
		if n >= 1 && n <= 7 {
			bpeShortPieceCache[idx].Store(keyPart | (uint64(n) << bpeShortCountShift))
		}
		return n, nil
	}
	if len(piece) <= bpeMedPieceMaxLen {
		if n, ok := bpeMedPieceCache.Get(piece, encID); ok {
			return n, nil
		}
		ids, _, err := codec.Encode(piece)
		if err != nil {
			return 0, err
		}
		n := len(ids)
		bpeMedPieceCache.Put(piece, encID, n)
		return n, nil
	}
	ids, _, err := codec.Encode(piece)
	if err != nil {
		return 0, err
	}
	return len(ids), nil
}

const (
	bpeClsL uint8 = 1 << iota
	bpeClsN
	bpeClsS
	bpeClsLuLtLmLoM
	bpeClsLlLmLoM
)

var asciiBPEClass = func() [128]uint8 {
	var t [128]uint8
	for c := 'a'; c <= 'z'; c++ {
		t[c] = bpeClsL | bpeClsLlLmLoM
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = bpeClsL | bpeClsLuLtLmLoM
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = bpeClsN
	}
	for _, c := range []byte{' ', '\t', '\n', '\r', '\v', '\f'} {
		t[c] = bpeClsS
	}
	return t
}()

func bpeRuneClass(s string, pos int) (cls uint8, width int, r rune) {
	b := s[pos]
	if b < utf8.RuneSelf {
		return asciiBPEClass[b], 1, rune(b)
	}
	r, width = utf8.DecodeRuneInString(s[pos:])
	if unicode.IsLetter(r) {
		cls |= bpeClsL
		switch {
		case unicode.IsLower(r):
			cls |= bpeClsLlLmLoM
		case unicode.IsUpper(r), unicode.IsTitle(r):
			cls |= bpeClsLuLtLmLoM
		default: // Lm, Lo
			cls |= bpeClsLuLtLmLoM | bpeClsLlLmLoM
		}
	} else {
		if unicode.Is(unicode.M, r) {
			cls |= bpeClsLuLtLmLoM | bpeClsLlLmLoM
		}
		if unicode.IsNumber(r) {
			cls |= bpeClsN
		}
		if unicode.IsSpace(r) {
			cls |= bpeClsS
		}
	}
	return cls, width, r
}

func matchBPEContraction(s string, pos int) int {
	if pos+1 >= len(s) || s[pos] != '\'' {
		return 0
	}
	c1 := s[pos+1] | 0x20
	switch c1 {
	case 's', 't', 'm', 'd':
		return 2
	case 'r', 'v':
		if pos+2 < len(s) && (s[pos+2]|0x20) == 'e' {
			return 3
		}
	case 'l':
		if pos+2 < len(s) && (s[pos+2]|0x20) == 'l' {
			return 3
		}
	}
	return 0
}

// matchO200kBranch1Core matches [\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+
// at s[start:]. Returns end offset (> start) if matched, else -1.
func matchO200kBranch1Core(s string, start int) int {
	n := len(s)
	p := start
	lastBoth := -1
	for p < n {
		cls, w, _ := bpeRuneClass(s, p)
		if cls&bpeClsLuLtLmLoM == 0 {
			break
		}
		p += w
		if cls&bpeClsLlLmLoM != 0 {
			lastBoth = p
		}
	}
	q := p
	for q < n {
		cls, w, _ := bpeRuneClass(s, q)
		if cls&bpeClsLlLmLoM == 0 {
			break
		}
		q += w
	}
	if q > p {
		return q
	}
	if lastBoth > start {
		return lastBoth
	}
	return -1
}

// matchO200kBranch2Core matches [\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*
// at s[start:]. Returns end offset (> start) if matched, else -1.
func matchO200kBranch2Core(s string, start int) int {
	n := len(s)
	p := start
	for p < n {
		cls, w, _ := bpeRuneClass(s, p)
		if cls&bpeClsLuLtLmLoM == 0 {
			break
		}
		p += w
	}
	if p == start {
		return -1
	}
	for p < n {
		cls, w, _ := bpeRuneClass(s, p)
		if cls&bpeClsLlLmLoM == 0 {
			break
		}
		p += w
	}
	return p
}

// scanNextBPEPiece returns the end byte index (> pos) of the next BPE pre-token piece
// matching cl100k_base (encID == 1) or o200k_base (encID == 2) splitRegexp.
func scanNextBPEPiece(s string, pos int, encID uint8) int {
	n := len(s)
	cls0, w0, r0 := bpeRuneClass(s, pos)

	if encID == 1 {
		// 1. (?i:'s|'t|'re|'ve|'m|'ll|'d)
		if cLen := matchBPEContraction(s, pos); cLen > 0 {
			return pos + cLen
		}
		// 2. [^\r\n\p{L}\p{N}]?\p{L}+
		if cls0&bpeClsL != 0 {
			p := pos + w0
			for p < n {
				c, w, _ := bpeRuneClass(s, p)
				if c&bpeClsL == 0 {
					break
				}
				p += w
			}
			return p
		}
		if r0 != '\r' && r0 != '\n' && cls0&bpeClsN == 0 && pos+w0 < n {
			c1, w1, _ := bpeRuneClass(s, pos+w0)
			if c1&bpeClsL != 0 {
				p := pos + w0 + w1
				for p < n {
					c, w, _ := bpeRuneClass(s, p)
					if c&bpeClsL == 0 {
						break
					}
					p += w
				}
				return p
			}
		}
	} else {
		// o200k_base Branch 1: [^\r\n\p{L}\p{N}]?[LuLtLmLoM]*[LlLmLoM]+(?i:'s|...)?
		canPrefix := r0 != '\r' && r0 != '\n' && cls0&(bpeClsL|bpeClsN) == 0
		if canPrefix && pos+w0 < n {
			if end := matchO200kBranch1Core(s, pos+w0); end > 0 {
				return end + matchBPEContraction(s, end)
			}
		}
		if cls0&(bpeClsLuLtLmLoM|bpeClsLlLmLoM) != 0 {
			if end := matchO200kBranch1Core(s, pos); end > 0 {
				return end + matchBPEContraction(s, end)
			}
		}
		// o200k_base Branch 2: [^\r\n\p{L}\p{N}]?[LuLtLmLoM]+[LlLmLoM]*(?i:'s|...)?
		if canPrefix && pos+w0 < n {
			if end := matchO200kBranch2Core(s, pos+w0); end > 0 {
				return end + matchBPEContraction(s, end)
			}
		}
		if cls0&bpeClsLuLtLmLoM != 0 {
			if end := matchO200kBranch2Core(s, pos); end > 0 {
				return end + matchBPEContraction(s, end)
			}
		}
	}

	// 3. \p{N}{1,3}
	if cls0&bpeClsN != 0 {
		p := pos + w0
		for count := 1; count < 3 && p < n; count++ {
			c, w, _ := bpeRuneClass(s, p)
			if c&bpeClsN == 0 {
				break
			}
			p += w
		}
		return p
	}

	// 4.  ?[^\s\p{L}\p{N}]+[\r\n]* (cl100k) or  ?[^\s\p{L}\p{N}]+[\r\n/]* (o200k)
	if r0 == ' ' && pos+w0 < n {
		c1, w1, _ := bpeRuneClass(s, pos+w0)
		if c1&(bpeClsS|bpeClsL|bpeClsN) == 0 {
			p := pos + w0 + w1
			for p < n {
				c, w, _ := bpeRuneClass(s, p)
				if c&(bpeClsS|bpeClsL|bpeClsN) != 0 {
					break
				}
				p += w
			}
			for p < n && (s[p] == '\r' || s[p] == '\n' || (encID == 2 && s[p] == '/')) {
				p++
			}
			return p
		}
	}
	if cls0&(bpeClsS|bpeClsL|bpeClsN) == 0 {
		p := pos + w0
		for p < n {
			c, w, _ := bpeRuneClass(s, p)
			if c&(bpeClsS|bpeClsL|bpeClsN) != 0 {
				break
			}
			p += w
		}
		for p < n && (s[p] == '\r' || s[p] == '\n' || (encID == 2 && s[p] == '/')) {
			p++
		}
		return p
	}

	// 5. \s*[\r\n]+  6. \s+(?!\S)  7. \s+
	p := pos + w0
	lastNL := -1
	if r0 == '\r' || r0 == '\n' {
		lastNL = p
	}
	prevWsEnd := pos
	for p < n {
		c, w, r := bpeRuneClass(s, p)
		if c&bpeClsS == 0 {
			break
		}
		prevWsEnd = p
		p += w
		if r == '\r' || r == '\n' {
			lastNL = p
		}
	}
	if lastNL > pos {
		return lastNL
	}
	if p == n {
		return p
	}
	if prevWsEnd > pos {
		return prevWsEnd
	}
	return pos + w0
}

func countExactTokensViaPieces(text string, encID uint8, codec tokenizer.Codec) (int, error) {
	total := 0
	for pos := 0; pos < len(text); {
		end := scanNextBPEPiece(text, pos, encID)
		n, err := countBPEPieceTokens(text[pos:end], encID, codec)
		if err != nil {
			return 0, err
		}
		total += n
		pos = end
	}
	return total, nil
}

var (
	localMaphashSeed1 = maphash.MakeSeed()
	localMaphashSeed2 = maphash.MakeSeed()
)

func sha256SumString(text string) [32]byte {
	// sha256.Sum256 only reads the slice synchronously without mutating or retaining it.
	return sha256.Sum256(unsafe.Slice(unsafe.StringData(text), len(text)))
}

// maphash128KeyBytes computes a process-local 128-bit maphash + text length
// packed into [32]byte for in-memory-only LRU lookups (never persisted to disk).
func maphash128KeyBytes(text string) [32]byte {
	var out [32]byte
	binary.LittleEndian.PutUint64(out[0:8], maphash.String(localMaphashSeed1, text))
	binary.LittleEndian.PutUint64(out[8:16], maphash.String(localMaphashSeed2, text))
	binary.LittleEndian.PutUint64(out[16:24], uint64(len(text)))
	return out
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
	key := tokenCountCacheKey{sum: maphash128KeyBytes(text), enc: encID}
	if cached, ok := tokenCountCache.Get(key); ok {
		return cached, nil
	}
	// This port's Encode treats special-token-looking strings as ordinary text.
	// User content such as <|endoftext|> is never promoted to a control token.
	tokens, err := countExactTokensViaPieces(text, encID, state.codec)
	if err != nil {
		return 0, fmt.Errorf("cannot count tokens with %s: %w", encoding, err)
	}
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

type requestTokenCacheCtxKey struct{}

type requestTokenCacheKey struct {
	encoding string
	text     string
}

type requestTokenCacheEntry struct {
	count TokenCount
	err   error
}

type requestTokenCache struct {
	mu      sync.Mutex
	entries map[requestTokenCacheKey]requestTokenCacheEntry
}

func withRequestTokenCache(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestTokenCacheCtxKey{}).(*requestTokenCache); ok {
		return ctx
	}
	return context.WithValue(ctx, requestTokenCacheCtxKey{}, &requestTokenCache{
		entries: make(map[requestTokenCacheKey]requestTokenCacheEntry, 16),
	})
}

func requestTokenCacheFromContext(ctx context.Context) *requestTokenCache {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(requestTokenCacheCtxKey{}).(*requestTokenCache)
	return c
}

// measureTokensContext reuses per-request token measurement results on ctx so repeated
// inspections of the same (text, encoding) within a single request do not re-tokenize.
func measureTokensContext(ctx context.Context, text, encoding string) (TokenCount, error) {
	cache := requestTokenCacheFromContext(ctx)
	if cache == nil {
		return measureTokens(text, encoding)
	}
	started := time.Now()
	norm := normalizeTokenEncoding(encoding)
	key := requestTokenCacheKey{encoding: norm, text: text}

	perfMetrics.tokenMeasurementsTotal.Add(1)
	perfMetrics.tokenMeasurementBytesTotal.Add(uint64(len(text)))

	cache.mu.Lock()
	entry, ok := cache.entries[key]
	cache.mu.Unlock()
	if ok {
		perfMetrics.tokenMeasurementsReusedTotal.Add(1)
		perfMetrics.tokenMeasurementDurationUS.Add(uint64(time.Since(started).Microseconds()))
		return entry.count, entry.err
	}

	cnt, err := measureTokens(text, encoding)

	cache.mu.Lock()
	if prev, exists := cache.entries[key]; exists {
		cache.mu.Unlock()
		perfMetrics.tokenMeasurementDurationUS.Add(uint64(time.Since(started).Microseconds()))
		return prev.count, prev.err
	}
	cache.entries[key] = requestTokenCacheEntry{count: cnt, err: err}
	cache.mu.Unlock()

	perfMetrics.tokenMeasurementUniqueBytesTotal.Add(uint64(len(text)))
	perfMetrics.tokenMeasurementDurationUS.Add(uint64(time.Since(started).Microseconds()))
	return cnt, err
}

func countProxyTokensContext(ctx context.Context, text, encoding string) int {
	if requestTokenCacheFromContext(ctx) == nil {
		return countProxyTokens(text, encoding)
	}
	cnt, err := measureTokensContext(ctx, text, encoding)
	if err != nil {
		return estimateTokensBPE(text)
	}
	return cnt.Tokens
}
