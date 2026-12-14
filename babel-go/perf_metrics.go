package main

import (
	"slices"
	"sync/atomic"
)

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
	ttftLatency       proxyLatencyTracker
	sseForwardDelayUS proxyLatencyTracker
	validatorLatency  proxyLatencyTracker

	tokenMeasurementsTotal         atomic.Uint64
	tokenMeasurementsReusedTotal   atomic.Uint64
	tokenMeasurementBytesTotal     atomic.Uint64
	tokenMeasurementUniqueBytesTotal atomic.Uint64
	tokenMeasurementDurationUS     atomic.Uint64

	jsonPatchFastPathHits atomic.Uint64
	jsonPatchFallbacks    atomic.Uint64

	foregroundQueueWaitMS      atomic.Uint64
	warmupQueueWaitMS          atomic.Uint64
	foregroundWaitingTotal     atomic.Uint64
	warmupAdmissionDeniedTotal atomic.Uint64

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
	perfMetrics.ttftLatency.Reset()
	perfMetrics.sseForwardDelayUS.Reset()
	perfMetrics.validatorLatency.Reset()
	perfMetrics.tokenMeasurementsTotal.Store(0)
	perfMetrics.tokenMeasurementsReusedTotal.Store(0)
	perfMetrics.tokenMeasurementBytesTotal.Store(0)
	perfMetrics.tokenMeasurementUniqueBytesTotal.Store(0)
	perfMetrics.tokenMeasurementDurationUS.Store(0)
	perfMetrics.jsonPatchFastPathHits.Store(0)
	perfMetrics.jsonPatchFallbacks.Store(0)
	perfMetrics.foregroundQueueWaitMS.Store(0)
	perfMetrics.warmupQueueWaitMS.Store(0)
	perfMetrics.foregroundWaitingTotal.Store(0)
	perfMetrics.warmupAdmissionDeniedTotal.Store(0)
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
		"ttft_latency_ms":        latencyTrackerSummary(&perfMetrics.ttftLatency),
		"sse_forward_delay_us":   latencyTrackerSummary(&perfMetrics.sseForwardDelayUS),
		"validator_latency_ms":   latencyTrackerSummary(&perfMetrics.validatorLatency),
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
