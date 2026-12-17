package main

import (
	"container/list"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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

	compileCostUSD      float64
	validateCostUSD     float64
	failedCostUSD       float64
	adoptedCostUSD      float64
	evictedBeforeFirst  uint64
	evictedWasteUSD     float64
	actualSavedUSD      float64
	firstHitLatencyMS   int64
	firstHitCount       uint64

	lruOrder *list.List
	lruIndex map[string]*list.Element
}

type warmupTrackedKeyEntry struct {
	key             string
	createdAt       time.Time
	adopted         bool
	compileCostUSD  float64
	validateCostUSD float64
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
	w.RecordResultWithCost(cacheKey, ok, investedTokens, 0, 0)
}

func (w *warmupEconomicsTracker) RecordResultWithCost(cacheKey string, ok bool, investedTokens int, compileCostUSD, validateCostUSD float64) {
	if investedTokens > 0 {
		w.tokensInvested.Add(uint64(investedTokens))
	}
	if !ok {
		w.failed.Add(1)
		if compileCostUSD > 0 || validateCostUSD > 0 {
			w.mu.Lock()
			if compileCostUSD > 0 {
				w.compileCostUSD += compileCostUSD
			}
			if validateCostUSD > 0 {
				w.validateCostUSD += validateCostUSD
			}
			w.failedCostUSD += compileCostUSD + validateCostUSD
			w.mu.Unlock()
		}
		return
	}
	now := time.Now()
	w.mu.Lock()
	if compileCostUSD > 0 {
		w.compileCostUSD += compileCostUSD
	}
	if validateCostUSD > 0 {
		w.validateCostUSD += validateCostUSD
	}
	if cacheKey == "" {
		w.mu.Unlock()
		w.succeeded.Add(1)
		return
	}
	if elem, exists := w.lruIndex[cacheKey]; exists {
		ent := elem.Value.(*warmupTrackedKeyEntry)
		ent.compileCostUSD += compileCostUSD
		ent.validateCostUSD += validateCostUSD
		if ent.adopted {
			w.adoptedCostUSD += compileCostUSD + validateCostUSD
		}
		w.lruOrder.MoveToFront(elem)
		w.mu.Unlock()
		return
	}
	if w.lruOrder.Len() >= warmupEconomicsTrackedKeysCapacity {
		oldest := w.lruOrder.Back()
		if oldest != nil {
			ent := w.lruOrder.Remove(oldest).(*warmupTrackedKeyEntry)
			delete(w.lruIndex, ent.key)
			if !ent.adopted {
				w.evictedBeforeFirst++
				w.evictedWasteUSD += ent.compileCostUSD + ent.validateCostUSD
			}
		}
	}
	elem := w.lruOrder.PushFront(&warmupTrackedKeyEntry{
		key:             cacheKey,
		createdAt:       now,
		compileCostUSD:  compileCostUSD,
		validateCostUSD: validateCostUSD,
	})
	w.lruIndex[cacheKey] = elem
	w.mu.Unlock()
	w.succeeded.Add(1)
}

func (w *warmupEconomicsTracker) RecordAdoption(cacheKey string, savedTokens int) {
	w.RecordAdoptionWithRate(cacheKey, savedTokens, 0)
}

func (w *warmupEconomicsTracker) RecordAdoptionWithRate(cacheKey string, savedTokens int, consumerInputUSDPer1M float64) {
	if cacheKey == "" {
		return
	}
	now := time.Now()
	w.mu.Lock()
	elem, exists := w.lruIndex[cacheKey]
	if !exists {
		w.mu.Unlock()
		return
	}
	ent := elem.Value.(*warmupTrackedKeyEntry)
	firstAdoption := !ent.adopted
	if firstAdoption {
		ent.adopted = true
		w.adoptedCostUSD += ent.compileCostUSD + ent.validateCostUSD
		if !ent.createdAt.IsZero() {
			ms := now.Sub(ent.createdAt).Milliseconds()
			if ms < 0 {
				ms = 0
			}
			w.firstHitLatencyMS += ms
		}
		w.firstHitCount++
	}
	if savedTokens > 0 && consumerInputUSDPer1M > 0 {
		w.actualSavedUSD += float64(savedTokens) * consumerInputUSDPer1M / 1e6
	}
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

	w.mu.Lock()
	compUSD := w.compileCostUSD
	valUSD := w.validateCostUSD
	adoptedUSD := w.adoptedCostUSD
	evictedUnused := w.evictedBeforeFirst
	evictedWasteUSD := w.evictedWasteUSD
	actualSavedUSD := w.actualSavedUSD
	firstHitSum := w.firstHitLatencyMS
	firstHitN := w.firstHitCount
	w.mu.Unlock()

	totalCostUSD := compUSD + valUSD
	unadoptedCostUSD := totalCostUSD - adoptedUSD
	if unadoptedCostUSD < 0 {
		unadoptedCostUSD = 0
	}
	avgFirstHitMS := 0.0
	if firstHitN > 0 {
		avgFirstHitMS = float64(firstHitSum) / float64(firstHitN)
	}

	usefulRate := 0.0
	wasteRate := 0.0
	evictedWasteRate := 0.0
	if suc > 0 {
		usefulRate = float64(adp) / float64(suc)
		if usefulRate > 1.0 {
			usefulRate = 1.0
		}
		wasteRate = 1.0 - usefulRate
		evictedWasteRate = float64(evictedUnused) / float64(suc)
		if evictedWasteRate > 1.0 {
			evictedWasteRate = 1.0
		}
	}
	return map[string]any{
		"attempted":                att,
		"succeeded":                suc,
		"failed":                   fail,
		"adopted":                  adp,
		"admission_denied":         den,
		"useful_rate":              usefulRate,
		"waste_rate":               wasteRate,
		"unadopted_rate":           wasteRate,
		"evicted_waste_rate":       evictedWasteRate,
		"tokens_invested":          inv,
		"tokens_saved_from_warmup": saved,
		"compile_cost_usd":         compUSD,
		"validate_cost_usd":        valUSD,
		"total_cost_usd":           totalCostUSD,
		"adopted_cost_usd":         adoptedUSD,
		"unadopted_cost_usd":       unadoptedCostUSD,
		"evicted_before_first_use": evictedUnused,
		"evicted_waste_usd":        evictedWasteUSD,
		"actual_saved_usd":         actualSavedUSD,
		"net_warmup_roi_usd":       actualSavedUSD - totalCostUSD,
		"avg_time_to_first_hit_ms": avgFirstHitMS,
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
	w.compileCostUSD = 0
	w.validateCostUSD = 0
	w.failedCostUSD = 0
	w.adoptedCostUSD = 0
	w.evictedBeforeFirst = 0
	w.evictedWasteUSD = 0
	w.actualSavedUSD = 0
	w.firstHitLatencyMS = 0
	w.firstHitCount = 0
	w.lruOrder.Init()
	w.lruIndex = make(map[string]*list.Element, warmupEconomicsTrackedKeysCapacity)
	w.mu.Unlock()
}

// shouldWarmupBlockWithEconomics enforces repeat-frequency admission via shouldWarmupBlock
// and additionally filters out low-value blocks whose potential token savings cannot pay
// back compiler roundtrip overhead.
func shouldWarmupBlockWithEconomics(role, cacheKey string, origTok int, p Profile, pol proxyPolicySnapshot) (bool, string) {
	return shouldWarmupBlockWithEconomicsForModel(role, cacheKey, origTok, p, pol, "", "")
}

func shouldWarmupBlockWithEconomicsForModel(role, cacheKey string, origTok int, p Profile, pol proxyPolicySnapshot, protocol, upstreamModel string) (bool, string) {
	return shouldWarmupBlockWithEconomicsForModelOpts(role, cacheKey, origTok, p, pol, protocol, upstreamModel, true)
}

func shouldWarmupBlockWithEconomicsForModelOpts(role, cacheKey string, origTok int, p Profile, pol proxyPolicySnapshot, protocol, upstreamModel string, recordEconomics bool) (bool, string) {
	if origTok > 0 && origTok < minWarmupEconomicsOrigTokens {
		if recordEconomics {
			warmupEconomics.RecordAdmissionDenied()
		}
		return false, "文本 Token 过少，异步预热净收益不足，已跳过预热"
	}
	if origTok > 0 {
		compSnap, _ := resolveModelCallPricing(effectiveCompilerProfile(p), nil)
		consSnap, _ := resolveConsumerPricingSnapshot(p, protocol, upstreamModel)
		if compSnap.HasCompilerPricing() && consSnap.HasConsumerPricing() && consSnap.ConsumerInputUSDPer1M > 0 {
			fTok := float64(origTok)
			inTok := 2.0 * fTok
			outTok := 0.65 * fTok
			if normalizeValidationMode(p.ValidationMode) == "blind" {
				inTok += 0.65 * fTok
				outTok += 0.50 * fTok
			}
			estCostUSD := (inTok*compSnap.CompilerInputUSDPer1M + outTok*compSnap.CompilerOutputUSDPer1M) / 1e6
			expectedReuses := 2.0
			if role == "system" || role == "developer" || strings.HasPrefix(role, "tool") {
				expectedReuses = 8.0
			}
			estSavedUSD := expectedReuses * 0.30 * fTok * consSnap.ConsumerInputUSDPer1M / 1e6
			if estCostUSD > 0 && estSavedUSD < estCostUSD {
				if recordEconomics {
					warmupEconomics.RecordAdmissionDenied()
				}
				return false, "预计异步预热编译开销高于预期节省收益（净收益为负），已跳过预热"
			}
		}
	}
	if !shouldWarmupBlock(role, cacheKey) {
		return false, "一次性 user 文本未达预热频次阈值，本次保留原文直通"
	}
	return true, ""
}
