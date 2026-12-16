package main

import (
	"slices"
	"sync/atomic"
	"time"
)

const dynamicStageBudgetMaxPerStageMS = 10000

// estimateDynamicStageBudget computes the minimum remaining request budget needed
// for remaining sync compile/validate stages using observed p50 stage latencies
// once enough samples exist (>= 3), enforcing minValidationRemainingBudget when validating.
func estimateDynamicStageBudget(needCompile, needValidate bool) time.Duration {
	var totalMS uint64
	if needCompile {
		samples, p50, _, _, _ := perfMetrics.compilerLatency.PercentilesP99()
		if samples >= 3 && p50 > 0 {
			stageMS := (p50 * 80) / 100
			if stageMS > dynamicStageBudgetMaxPerStageMS {
				stageMS = dynamicStageBudgetMaxPerStageMS
			}
			totalMS += stageMS
		}
	}
	if needValidate {
		minValMS := uint64(minValidationRemainingBudget / time.Millisecond)
		samples, p50, _, _, _ := perfMetrics.validatorLatency.PercentilesP99()
		stageMS := minValMS
		if samples >= 3 && p50 > 0 {
			stageMS = (p50 * 80) / 100
			if stageMS < minValMS {
				stageMS = minValMS
			}
			if stageMS > dynamicStageBudgetMaxPerStageMS {
				stageMS = dynamicStageBudgetMaxPerStageMS
			}
		}
		totalMS += stageMS
	}
	return time.Duration(totalMS) * time.Millisecond
}

func (t *proxyLatencyTracker) PercentilesP99() (sampleCount, p50, p95, p99, maxVal uint64) {
	t.mu.Lock()
	n := t.count
	if n == 0 {
		t.mu.Unlock()
		return 0, 0, 0, 0, 0
	}
	var buf [proxyLatencyWindowSize]uint64
	copy(buf[:n], t.samples[:n])
	t.mu.Unlock()

	slices.Sort(buf[:n])
	return uint64(n), buf[percentileIdx(n, 50)], buf[percentileIdx(n, 95)], buf[percentileIdx(n, 99)], buf[n-1]
}

func (t *proxyLatencyTracker) P95Value() uint64 {
	_, _, p95, _ := t.Percentiles()
	return p95
}

func latencyTrackerSummary(t *proxyLatencyTracker) map[string]uint64 {
	n, p50, p95, p99, maxVal := t.PercentilesP99()
	return map[string]uint64{
		"samples": n,
		"p50":     p50,
		"p95":     p95,
		"p99":     p99,
		"max":     maxVal,
	}
}

type runtimePerfMetrics struct {
	proxyAddedLatency proxyLatencyTracker
	cacheHitLatency   proxyLatencyTracker
	firstChunkLatency proxyLatencyTracker
	ttftLatency       proxyLatencyTracker
	sseForwardDelayUS proxyLatencyTracker
	validatorLatency  proxyLatencyTracker
	compilerLatency   proxyLatencyTracker

	tokenMeasurementsTotal           atomic.Uint64
	tokenMeasurementsReusedTotal     atomic.Uint64
	tokenMeasurementBytesTotal       atomic.Uint64
	tokenMeasurementUniqueBytesTotal atomic.Uint64
	tokenMeasurementDurationUS       atomic.Uint64

	jsonPatchFastPathHits atomic.Uint64
	jsonPatchFallbacks    atomic.Uint64

	toolSchemaArtifactHits   atomic.Uint64
	toolSchemaArtifactMisses atomic.Uint64
	contextArtifactHits      atomic.Uint64
	contextArtifactMisses    atomic.Uint64
	verifiedArtifactHits     atomic.Uint64
	verifiedArtifactMisses   atomic.Uint64

	foregroundQueueWaitMS           atomic.Uint64
	warmupQueueWaitMS               atomic.Uint64
	foregroundWaitingTotal          atomic.Uint64
	warmupAdmissionDeniedTotal      atomic.Uint64
	dynamicBudgetShortCircuitsTotal atomic.Uint64

	sseEventsTotal            atomic.Uint64
	sseJSONDecodesTotal       atomic.Uint64
	sseTextDeltasSkippedTotal atomic.Uint64
}

var (
	perfMetrics              runtimePerfMetrics
	warmupEconomicsSnapshot  func() map[string]any
)

func resetPerfMetrics() {
	perfMetrics.proxyAddedLatency.Reset()
	perfMetrics.cacheHitLatency.Reset()
	perfMetrics.firstChunkLatency.Reset()
	perfMetrics.ttftLatency.Reset()
	perfMetrics.sseForwardDelayUS.Reset()
	perfMetrics.validatorLatency.Reset()
	perfMetrics.compilerLatency.Reset()
	perfMetrics.tokenMeasurementsTotal.Store(0)
	perfMetrics.tokenMeasurementsReusedTotal.Store(0)
	perfMetrics.tokenMeasurementBytesTotal.Store(0)
	perfMetrics.tokenMeasurementUniqueBytesTotal.Store(0)
	perfMetrics.tokenMeasurementDurationUS.Store(0)
	perfMetrics.jsonPatchFastPathHits.Store(0)
	perfMetrics.jsonPatchFallbacks.Store(0)
	perfMetrics.toolSchemaArtifactHits.Store(0)
	perfMetrics.toolSchemaArtifactMisses.Store(0)
	perfMetrics.contextArtifactHits.Store(0)
	perfMetrics.contextArtifactMisses.Store(0)
	perfMetrics.verifiedArtifactHits.Store(0)
	perfMetrics.verifiedArtifactMisses.Store(0)
	perfMetrics.foregroundQueueWaitMS.Store(0)
	perfMetrics.warmupQueueWaitMS.Store(0)
	perfMetrics.foregroundWaitingTotal.Store(0)
	perfMetrics.warmupAdmissionDeniedTotal.Store(0)
	perfMetrics.dynamicBudgetShortCircuitsTotal.Store(0)
	perfMetrics.sseEventsTotal.Store(0)
	perfMetrics.sseJSONDecodesTotal.Store(0)
	perfMetrics.sseTextDeltasSkippedTotal.Store(0)
}

func perfMetricsSnapshot() map[string]any {
	tokTotal := perfMetrics.tokenMeasurementsTotal.Load()
	tokReused := perfMetrics.tokenMeasurementsReusedTotal.Load()
	reuseRate := 0.0
	if tokTotal > 0 {
		reuseRate = float64(tokReused) / float64(tokTotal)
	}
	patchHits := perfMetrics.jsonPatchFastPathHits.Load()
	patchFallbacks := perfMetrics.jsonPatchFallbacks.Load()
	patchTotal := patchHits + patchFallbacks
	patchHitRate := 0.0
	if patchTotal > 0 {
		patchHitRate = float64(patchHits) / float64(patchTotal)
	}
	warmupSnap := map[string]any{
		"admission_denied": perfMetrics.warmupAdmissionDeniedTotal.Load(),
	}
	if warmupEconomicsSnapshot != nil {
		warmupSnap = warmupEconomicsSnapshot()
	}
	return map[string]any{
		"proxy_added_latency_ms": latencyTrackerSummary(&perfMetrics.proxyAddedLatency),
		"cache_hit_latency_ms":   latencyTrackerSummary(&perfMetrics.cacheHitLatency),
		"first_chunk_latency_ms": latencyTrackerSummary(&perfMetrics.firstChunkLatency),
		// ttft_latency_ms records Time To First SSE Data frame (non-comment, non-[DONE]), not first generated token.
		"ttft_latency_ms":        latencyTrackerSummary(&perfMetrics.ttftLatency),
		"ttft_semantics":         "time_to_first_sse_data",
		"sse_forward_delay_us":   latencyTrackerSummary(&perfMetrics.sseForwardDelayUS),
		"validator_latency_ms":   latencyTrackerSummary(&perfMetrics.validatorLatency),
		"compiler_latency_ms":    latencyTrackerSummary(&perfMetrics.compilerLatency),
		"token_measurements": map[string]any{
			"total":        tokTotal,
			"reused":       tokReused,
			"reuse_rate":   reuseRate,
			"bytes_total":  perfMetrics.tokenMeasurementBytesTotal.Load(),
			"unique_bytes": perfMetrics.tokenMeasurementUniqueBytesTotal.Load(),
			"duration_us":  perfMetrics.tokenMeasurementDurationUS.Load(),
		},
		"json_patch": map[string]any{
			"fast_path_hits": patchHits,
			"fallbacks":      patchFallbacks,
			"hit_rate":       patchHitRate,
		},
		"artifacts": map[string]any{
			"tool_schema_hits":   perfMetrics.toolSchemaArtifactHits.Load(),
			"tool_schema_misses": perfMetrics.toolSchemaArtifactMisses.Load(),
			"context_hits":       perfMetrics.contextArtifactHits.Load(),
			"context_misses":     perfMetrics.contextArtifactMisses.Load(),
			"verified_hits":      perfMetrics.verifiedArtifactHits.Load(),
			"verified_misses":    perfMetrics.verifiedArtifactMisses.Load(),
		},
		"dynamic_budget_short_circuits": perfMetrics.dynamicBudgetShortCircuitsTotal.Load(),
		"queues": map[string]any{
			"foreground_wait_ms":       perfMetrics.foregroundQueueWaitMS.Load(),
			"warmup_wait_ms":           perfMetrics.warmupQueueWaitMS.Load(),
			"foreground_waiting_total": perfMetrics.foregroundWaitingTotal.Load(),
		},
		"sse": map[string]any{
			"events_total":        perfMetrics.sseEventsTotal.Load(),
			"json_decodes_total":  perfMetrics.sseJSONDecodesTotal.Load(),
			"text_deltas_skipped": perfMetrics.sseTextDeltasSkippedTotal.Load(),
		},
		"warmup": warmupSnap,
	}
}
