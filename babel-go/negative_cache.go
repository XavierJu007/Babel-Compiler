package main

import (
	"container/list"
	"sync"
	"time"
)

const (
	negativeCacheShards   = 16
	negativeCacheCapacity = 2000
)

// negativeCache 记录「确定性低收益」的文本指纹，避免同一段长文反复消耗编译配额。
// 只允许写入可复现的结果：未变短、结构未达标，或同一原文/候选被同一校验配置明确拒绝（failed）。
// 429、5xx、超时与熔断属于瞬时状态，绝不能进入这里。
type negativeCacheStore struct {
	shards [negativeCacheShards]*negativeCacheShard
}

type negativeCacheShard struct {
	mu       sync.RWMutex
	capacity int
	entries  map[string]*list.Element
	order    *list.List
}

type negativeEntry struct {
	key     string
	expires time.Time
}

func newNegativeCacheStore(capacity int) *negativeCacheStore {
	perShard := capacity / negativeCacheShards
	if perShard < 1 {
		perShard = 1
	}
	store := &negativeCacheStore{}
	for i := range store.shards {
		store.shards[i] = &negativeCacheShard{
			capacity: perShard,
			entries:  make(map[string]*list.Element, perShard),
			order:    list.New(),
		}
	}
	return store
}

var negativeCache = newNegativeCacheStore(negativeCacheCapacity)

func negativeCacheShardIndex(key string) int {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return int(h & (negativeCacheShards - 1))
}

func (c *negativeCacheStore) shardFor(key string) *negativeCacheShard {
	return c.shards[negativeCacheShardIndex(key)]
}

func (c *negativeCacheStore) Get(key string) bool {
	return c.shardFor(key).Get(key)
}

func (c *negativeCacheStore) Put(key string, ttl time.Duration) {
	c.shardFor(key).Put(key, ttl)
}

func (c *negativeCacheStore) Reset() {
	for _, shard := range c.shards {
		shard.Reset()
	}
}

func (s *negativeCacheShard) Get(key string) bool {
	now := time.Now()
	s.mu.RLock()
	element, ok := s.entries[key]
	if !ok {
		s.mu.RUnlock()
		return false
	}
	entry := element.Value.(*negativeEntry)
	if !now.After(entry.expires) && s.order.Front() == element {
		s.mu.RUnlock()
		return true
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	element, ok = s.entries[key]
	if !ok {
		return false
	}
	entry = element.Value.(*negativeEntry)
	if time.Now().After(entry.expires) {
		s.order.Remove(element)
		delete(s.entries, key)
		return false
	}
	s.order.MoveToFront(element)
	return true
}

func (s *negativeCacheShard) Put(key string, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires := time.Now().Add(ttl)
	if element, ok := s.entries[key]; ok {
		element.Value.(*negativeEntry).expires = expires
		s.order.MoveToFront(element)
		return
	}
	element := s.order.PushFront(&negativeEntry{key: key, expires: expires})
	s.entries[key] = element
	for len(s.entries) > s.capacity {
		oldest := s.order.Back()
		if oldest == nil {
			break
		}
		s.order.Remove(oldest)
		delete(s.entries, oldest.Value.(*negativeEntry).key)
	}
}

func (s *negativeCacheShard) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = make(map[string]*list.Element, s.capacity)
	s.order.Init()
}

// negativeCacheKey 绑定表达策略与目标编码：换模型、换词典或换端点后必须重试。
func negativeCacheKey(dialect Dialect, p Profile, text string) string {
	return negativeCacheKeyFromCandidateKey(makeCacheKey(dialect, p, text), p.TokenEncoding)
}

func negativeCacheKeyFromCandidateKey(candidateKey, tokenEncoding string) string {
	// makeCacheKey 不含目标编码：切换 estimate/cl100k_base 后必须能重新尝试。
	return candidateKey + "\x00" + normalizeTokenEncoding(tokenEncoding)
}
