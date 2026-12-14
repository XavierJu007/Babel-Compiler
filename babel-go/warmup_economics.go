package main

import (
	"container/list"
	"sync"
	"sync/atomic"
)

const (
	warmupEconomicsTrackedKeysCapacity = 1024
	minWarmupEconomicsOrigTokens       = 32
)

type warmupEconomicsTracker struct {
	mu                    sync.Mutex
	attempted             atomic.Uint64
	succeeded             atomic.Uint64
	failed                atomic.Uint64
	adopted               atomic.Uint64
	admissionDenied       atomic.Uint64
	tokensInvested        atomic.Uint64
	tokensSavedFromWarmup atomic.Uint64

	lruOrder *list.List
	lruIndex map[string]*list.Element
}

type warmupTrackedKeyEntry struct {
	key     string
	adopted bool
}

var warmupEconomics = &warmupEconomicsTracker{
	lruOrder: list.New(),
	lruIndex: make(map[string]*list.Element, warmupEconomicsTrackedKeysCapacity),
}

func init() {
	warmupEconomicsSnapshot = func() map[string]any {
		return warmupEconomics.Snapshot()
	}
}

func (w *warmupEconomicsTracker) RecordAttempt() {
	w.attempted.Add(1)
}

func (w *warmupEconomicsTracker) RecordAdmissionDenied() {
	w.admissionDenied.Add(1)
	perfMetrics.warmupAdmissionDeniedTotal.Add(1)
}

func (w *warmupEconomicsTracker) RecordResult(cacheKey string, ok bool, investedTokens int) {
	if investedTokens > 0 {
		w.tokensInvested.Add(uint64(investedTokens))
	}
	if !ok {
		w.failed.Add(1)
		return
	}
	w.succeeded.Add(1)
	if cacheKey == "" {
		return
	}
	w.mu.Lock()
	if elem, exists := w.lruIndex[cacheKey]; exists {
		w.lruOrder.MoveToFront(elem)
		w.mu.Unlock()
		return
	}
	if w.lruOrder.Len() >= warmupEconomicsTrackedKeysCapacity {
		oldest := w.lruOrder.Back()
		if oldest != nil {
			ent := w.lruOrder.Remove(oldest).(*warmupTrackedKeyEntry)
			delete(w.lruIndex, ent.key)
		}
	}
	elem := w.lruOrder.PushFront(&warmupTrackedKeyEntry{key: cacheKey})
	w.lruIndex[cacheKey] = elem
	w.mu.Unlock()
}

func (w *warmupEconomicsTracker) RecordAdoption(cacheKey string, savedTokens int) {
	if cacheKey == "" {
		return
	}
	w.mu.Lock()
	elem, exists := w.lruIndex[cacheKey]
	if !exists {
		w.mu.Unlock()
		return
	}
	ent := elem.Value.(*warmupTrackedKeyEntry)
	firstAdoption := !ent.adopted
	ent.adopted = true
	w.lruOrder.MoveToFront(elem)
	w.mu.Unlock()
	if firstAdoption {
		w.adopted.Add(1)
	}
	if savedTokens > 0 {
		w.tokensSavedFromWarmup.Add(uint64(savedTokens))
	}
}

func (w *warmupEconomicsTracker) Snapshot() map[string]any {
	att := w.attempted.Load()
	suc := w.succeeded.Load()
	fail := w.failed.Load()
	adp := w.adopted.Load()
	den := w.admissionDenied.Load()
	inv := w.tokensInvested.Load()
	saved := w.tokensSavedFromWarmup.Load()
	usefulRate := 0.0
	wasteRate := 0.0
	if suc > 0 {
		usefulRate = float64(adp) / float64(suc)
		if usefulRate > 1.0 {
			usefulRate = 1.0
		}
		wasteRate = 1.0 - usefulRate
	}
	return map[string]any{
		"attempted":                att,
		"succeeded":                suc,
		"failed":                   fail,
		"adopted":                  adp,
		"admission_denied":         den,
		"useful_rate":              usefulRate,
		"waste_rate":               wasteRate,
		"tokens_invested":          inv,
		"tokens_saved_from_warmup": saved,
	}
}

func (w *warmupEconomicsTracker) Reset() {
	w.attempted.Store(0)
	w.succeeded.Store(0)
	w.failed.Store(0)
	w.adopted.Store(0)
	w.admissionDenied.Store(0)
	w.tokensInvested.Store(0)
	w.tokensSavedFromWarmup.Store(0)
	w.mu.Lock()
	w.lruOrder.Init()
	w.lruIndex = make(map[string]*list.Element, warmupEconomicsTrackedKeysCapacity)
	w.mu.Unlock()
}

// shouldWarmupBlockWithEconomics enforces repeat-frequency admission via shouldWarmupBlock
// and additionally filters out low-value blocks whose potential token savings cannot pay
// back compiler roundtrip overhead.
func shouldWarmupBlockWithEconomics(role, cacheKey string, origTok int, p Profile, pol proxyPolicySnapshot) (bool, string) {
	if origTok > 0 && origTok < minWarmupEconomicsOrigTokens {
		warmupEconomics.RecordAdmissionDenied()
		return false, "文本 Token 过少，异步预热净收益不足，已跳过预热"
	}
	if !shouldWarmupBlock(role, cacheKey) {
		return false, "一次性 user 文本未达预热频次阈值，本次保留原文直通"
	}
	return true, ""
}
