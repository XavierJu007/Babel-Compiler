package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const proxyStreamBufSize = 4096

var proxyStreamBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, proxyStreamBufSize)
		return &b
	},
}

func putProxyStreamBuf(bufPtr *[]byte) {
	if bufPtr == nil || cap(*bufPtr) != proxyStreamBufSize {
		return
	}
	*bufPtr = (*bufPtr)[:proxyStreamBufSize]
	proxyStreamBufPool.Put(bufPtr)
}

const (
	proxyLatencyWindowSize  = 256
	proxyLatencySLATargetMS = 2000
)

type proxyLatencyTracker struct {
	mu      sync.Mutex
	samples [proxyLatencyWindowSize]uint64
	count   int
	next    int
}

func (t *proxyLatencyTracker) Record(elapsedMS int64) {
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	t.mu.Lock()
	t.samples[t.next] = uint64(elapsedMS)
	t.next = (t.next + 1) % proxyLatencyWindowSize
	if t.count < proxyLatencyWindowSize {
		t.count++
	}
	t.mu.Unlock()
}

func percentileIdx(n, pct int) int {
	if n <= 1 {
		return 0
	}
	idx := (pct*n+99)/100 - 1
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

func (t *proxyLatencyTracker) Percentiles() (sampleCount, p50, p95, maxVal uint64) {
	t.mu.Lock()
	n := t.count
	if n == 0 {
		t.mu.Unlock()
		return 0, 0, 0, 0
	}
	var buf [proxyLatencyWindowSize]uint64
	copy(buf[:n], t.samples[:n])
	t.mu.Unlock()

	slices.Sort(buf[:n])
	return uint64(n), buf[percentileIdx(n, 50)], buf[percentileIdx(n, 95)], buf[n-1]
}

func (t *proxyLatencyTracker) Reset() {
	t.mu.Lock()
	t.count = 0
	t.next = 0
	t.mu.Unlock()
}

type proxyRuntimeMetrics struct {
	requestsTotal                    atomic.Uint64
	adoptedTotal                     atomic.Uint64
	adoptedOrigTokensTotal           atomic.Uint64
	adoptedSavedTokensTotal          atomic.Uint64
	fastPathHitTotal                 atomic.Uint64
	passthroughTotal                 atomic.Uint64
	bypassTotal                      atomic.Uint64
	dryRunTotal                      atomic.Uint64
	dryRunWouldAdoptTotal            atomic.Uint64
	dryRunOrigTokensTotal            atomic.Uint64
	dryRunPotentialSavedTokensTotal  atomic.Uint64
	validationRejectedTotal          atomic.Uint64
	oversizeTotal                    atomic.Uint64
	budgetTimeoutTotal               atomic.Uint64
	upstreamErrorTotal               atomic.Uint64
	redactAsyncTotal                 atomic.Uint64
	redactSyncFallbackTotal          atomic.Uint64
	redactMatchedTotal               atomic.Uint64
	compileSamplesTotal              atomic.Uint64
	compileUnder2sTotal              atomic.Uint64
	compileOver2sTotal               atomic.Uint64
	localFastTotal                   atomic.Uint64
	cacheHitTotal                    atomic.Uint64
	cacheMissTotal                   atomic.Uint64
	cachePrefixProtectedTotal        atomic.Uint64
	chunkCacheHitTotal               atomic.Uint64
	upstreamPromptTokensTotal        atomic.Uint64
	upstreamCachedTokensTotal        atomic.Uint64
	upstreamCacheCreationTokensTotal atomic.Uint64
	compilerCallsTotal               atomic.Uint64
	compilerPromptTokensTotal        atomic.Uint64
	compilerCompletionTokensTotal    atomic.Uint64
	validatorCallsTotal              atomic.Uint64
	validatorPromptTokensTotal       atomic.Uint64
	validatorCompletionTokensTotal   atomic.Uint64
	totalOrigTokensTotal             atomic.Uint64
	totalSentTokensTotal             atomic.Uint64
	toolResultCompactedTotal         atomic.Uint64
	compilerFailoverTotal            atomic.Uint64
	compilerRateLimitTotal           atomic.Uint64
	warmupShedTotal                  atomic.Uint64
	chunkSingleflightSavedTotal      atomic.Uint64
	literalRepairAttemptTotal        atomic.Uint64
	literalRepairSuccessTotal        atomic.Uint64
	toolResultDistilledTotal         atomic.Uint64
}

func recordCompilerUsage(promptTok, completionTok int) {
	proxyMetrics.compilerCallsTotal.Add(1)
	if promptTok > 0 {
		proxyMetrics.compilerPromptTokensTotal.Add(uint64(promptTok))
	}
	if completionTok > 0 {
		proxyMetrics.compilerCompletionTokensTotal.Add(uint64(completionTok))
	}
}

var (
	proxyMetrics        proxyRuntimeMetrics
	proxyCompileLatency proxyLatencyTracker
)

type proxyRoleCounters struct {
	origTokens   atomic.Uint64
	savedTokens  atomic.Uint64
	adoptedCount atomic.Uint64
}

type proxyProtocolCounters struct {
	requests    atomic.Uint64
	savedTokens atomic.Uint64
}

var proxyBreakdown = struct {
	roles map[string]*proxyRoleCounters
	proto map[string]*proxyProtocolCounters
}{
	roles: map[string]*proxyRoleCounters{
		"system":      {},
		"user":        {},
		"tools":       {},
		"tool_result": {},
	},
	proto: map[string]*proxyProtocolCounters{
		"openai":    {},
		"anthropic": {},
		"gemini":    {},
	},
}

func normalizeProxyBreakdownRole(role string) string {
	lower := strings.ToLower(strings.TrimSpace(role))
	switch {
	case lower == "tool_result":
		return "tool_result"
	case strings.HasPrefix(lower, "tool"):
		return "tools"
	case lower == "system" || lower == "developer":
		return "system"
	default:
		return "user"
	}
}

func recordProxyRoleSavings(role string, origTok, savedTok int) {
	if savedTok <= 0 {
		return
	}
	counters, ok := proxyBreakdown.roles[normalizeProxyBreakdownRole(role)]
	if !ok {
		return
	}
	if origTok > 0 {
		counters.origTokens.Add(uint64(origTok))
	}
	counters.savedTokens.Add(uint64(savedTok))
	counters.adoptedCount.Add(1)
}

func recordProxyProtocolStats(protocol string, savedTok int) {
	counters, ok := proxyBreakdown.proto[strings.ToLower(strings.TrimSpace(protocol))]
	if !ok {
		return
	}
	counters.requests.Add(1)
	if savedTok > 0 {
		counters.savedTokens.Add(uint64(savedTok))
	}
}

func proxyBreakdownSnapshot() map[string]any {
	rolesOut := make(map[string]map[string]uint64, len(proxyBreakdown.roles))
	for name, c := range proxyBreakdown.roles {
		rolesOut[name] = map[string]uint64{
			"orig_tokens":   c.origTokens.Load(),
			"saved_tokens":  c.savedTokens.Load(),
			"adopted_count": c.adoptedCount.Load(),
		}
	}
	protoOut := make(map[string]map[string]uint64, len(proxyBreakdown.proto))
	for name, c := range proxyBreakdown.proto {
		protoOut[name] = map[string]uint64{
			"requests":     c.requests.Load(),
			"saved_tokens": c.savedTokens.Load(),
		}
	}
	return map[string]any{
		"by_role":     rolesOut,
		"by_protocol": protoOut,
	}
}

func resetProxyBreakdownMetrics() {
	for _, c := range proxyBreakdown.roles {
		c.origTokens.Store(0)
		c.savedTokens.Store(0)
		c.adoptedCount.Store(0)
	}
	for _, c := range proxyBreakdown.proto {
		c.requests.Store(0)
		c.savedTokens.Store(0)
	}
}

func recordProxyCompileLatency(elapsedMS int64) {
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	proxyCompileLatency.Record(elapsedMS)
	proxyMetrics.compileSamplesTotal.Add(1)
	if elapsedMS <= proxyLatencySLATargetMS {
		proxyMetrics.compileUnder2sTotal.Add(1)
	} else {
		proxyMetrics.compileOver2sTotal.Add(1)
	}
}

func proxyMetricsSnapshot() map[string]uint64 {
	windowCount, p50, p95, maxMS := proxyCompileLatency.Percentiles()
	return map[string]uint64{
		"requests_total":                       proxyMetrics.requestsTotal.Load(),
		"adopted_total":                        proxyMetrics.adoptedTotal.Load(),
		"adopted_orig_tokens_total":            proxyMetrics.adoptedOrigTokensTotal.Load(),
		"adopted_saved_tokens_total":           proxyMetrics.adoptedSavedTokensTotal.Load(),
		"fast_path_hit_total":                  proxyMetrics.fastPathHitTotal.Load(),
		"passthrough_total":                    proxyMetrics.passthroughTotal.Load(),
		"bypass_total":                         proxyMetrics.bypassTotal.Load(),
		"dry_run_total":                        proxyMetrics.dryRunTotal.Load(),
		"dry_run_would_adopt_total":            proxyMetrics.dryRunWouldAdoptTotal.Load(),
		"dry_run_orig_tokens_total":            proxyMetrics.dryRunOrigTokensTotal.Load(),
		"dry_run_potential_saved_tokens_total": proxyMetrics.dryRunPotentialSavedTokensTotal.Load(),
		"validation_rejected_total":            proxyMetrics.validationRejectedTotal.Load(),
		"oversize_total":                       proxyMetrics.oversizeTotal.Load(),
		"budget_timeout_total":                 proxyMetrics.budgetTimeoutTotal.Load(),
		"upstream_error_total":                 proxyMetrics.upstreamErrorTotal.Load(),
		"redact_async_total":                   proxyMetrics.redactAsyncTotal.Load(),
		"redact_sync_fallback_total":           proxyMetrics.redactSyncFallbackTotal.Load(),
		"redact_matched_total":                 proxyMetrics.redactMatchedTotal.Load(),
		"compile_samples_total":                proxyMetrics.compileSamplesTotal.Load(),
		"compile_under_2s_total":               proxyMetrics.compileUnder2sTotal.Load(),
		"compile_over_2s_total":                proxyMetrics.compileOver2sTotal.Load(),
		"compile_ms_window_count":              windowCount,
		"compile_ms_p50":                       p50,
		"compile_ms_p95":                       p95,
		"compile_ms_max":                       maxMS,
		"local_fast_total":                     proxyMetrics.localFastTotal.Load(),
		"cache_hit_total":                      proxyMetrics.cacheHitTotal.Load(),
		"cache_miss_total":                     proxyMetrics.cacheMissTotal.Load(),
		"cache_prefix_protected_total":         proxyMetrics.cachePrefixProtectedTotal.Load(),
		"chunk_cache_hit_total":                proxyMetrics.chunkCacheHitTotal.Load(),
		"upstream_prompt_tokens_total":         proxyMetrics.upstreamPromptTokensTotal.Load(),
		"upstream_cached_tokens_total":         proxyMetrics.upstreamCachedTokensTotal.Load(),
		"upstream_cache_creation_tokens_total": proxyMetrics.upstreamCacheCreationTokensTotal.Load(),
		"compiler_calls_total":                 proxyMetrics.compilerCallsTotal.Load(),
		"compiler_prompt_tokens_total":         proxyMetrics.compilerPromptTokensTotal.Load(),
		"compiler_completion_tokens_total":     proxyMetrics.compilerCompletionTokensTotal.Load(),
		"validator_calls_total":                proxyMetrics.validatorCallsTotal.Load(),
		"validator_prompt_tokens_total":        proxyMetrics.validatorPromptTokensTotal.Load(),
		"validator_completion_tokens_total":    proxyMetrics.validatorCompletionTokensTotal.Load(),
		"total_orig_tokens_total":              proxyMetrics.totalOrigTokensTotal.Load(),
		"total_sent_tokens_total":              proxyMetrics.totalSentTokensTotal.Load(),
		"tool_result_compacted_total":          proxyMetrics.toolResultCompactedTotal.Load(),
		"compiler_failover_total":              proxyMetrics.compilerFailoverTotal.Load(),
		"compiler_rate_limit_total":            proxyMetrics.compilerRateLimitTotal.Load(),
		"warmup_shed_total":                    proxyMetrics.warmupShedTotal.Load(),
		"chunk_singleflight_saved_total":       proxyMetrics.chunkSingleflightSavedTotal.Load(),
		"literal_repair_attempt_total":         proxyMetrics.literalRepairAttemptTotal.Load(),
		"literal_repair_success_total":         proxyMetrics.literalRepairSuccessTotal.Load(),
		"tool_result_distilled_total":          proxyMetrics.toolResultDistilledTotal.Load(),
	}
}

func proxyROISummary() map[string]any {
	effProfile, _ := resolveEffectiveServerProfile(loadConfigHot())
	return proxyROISummaryForProfile(effProfile)
}

func buildROIMapFromLedgerTotals(scope string, t telemetry.LedgerTotals, p Profile) map[string]any {
	roundUSD := func(v float64) float64 {
		return math.Round(v*1e6) / 1e6
	}
	fullOrig := uint64(max(int64(0), t.FullOrigTokens))
	fullSent := uint64(max(int64(0), t.FullSentTokens))
	adoptedOrig := uint64(max(int64(0), t.AdoptedOrigTokens))
	adoptedSaved := uint64(max(int64(0), t.AdoptedSavedTokens))

	pureCompIn := uint64(max(int64(0), t.CompilerIn))
	pureCompOut := uint64(max(int64(0), t.CompilerOut))
	valIn := uint64(max(int64(0), t.ValidatorIn))
	valOut := uint64(max(int64(0), t.ValidatorOut))
	compIn := pureCompIn + valIn
	compOut := pureCompOut + valOut
	compTotal := compIn + compOut
	netSavedTokens := int64(adoptedSaved) - int64(compTotal)

	unknownOpCalls := max(int64(0), t.UnknownOperatingCostCalls)
	if t.AnyUnknownCompilerPricing && unknownOpCalls == 0 {
		unknownOpCalls = max(int64(1), t.CompilerCalls+t.ValidatorCalls)
	}
	operatingCostComplete := unknownOpCalls == 0 && !t.AnyUnknownCompilerPricing
	consumerPricingConfigured := t.AnyConsumerPricing || p.ConsumerInputUSDPer1M > 0
	compilerPricingConfigured := operatingCostComplete && (t.AnyCompilerPricing || profileHasCompilerPricing(p))
	pricingConfigured := t.AnyPricing || consumerPricingConfigured || compilerPricingConfigured
	rawGrossSavedUSD := t.GrossSavedUSD
	rawCompilerCostUSD := t.CompilerCostUSD
	rawValidatorCostUSD := t.ValidatorCostUSD
	rawUpstreamCacheSavedUSD := t.UpstreamCacheSavedUSD
	pricingBasis := "request_time_ledger"
	if !t.AnyPricing && pricingConfigured {
		rawGrossSavedUSD = float64(adoptedSaved) * p.ConsumerInputUSDPer1M / 1e6
		rawCompilerCostUSD = (float64(pureCompIn)*p.CompilerInputUSDPer1M + float64(pureCompOut)*p.CompilerOutputUSDPer1M) / 1e6
		rawValidatorCostUSD = (float64(valIn)*p.CompilerInputUSDPer1M + float64(valOut)*p.CompilerOutputUSDPer1M) / 1e6
		pricingBasis = "profile_estimate"
	}

	rawOverheadUSD := rawCompilerCostUSD + rawValidatorCostUSD
	rawNetSavedUSD := rawGrossSavedUSD - rawOverheadUSD

	compilerCostUSD := roundUSD(rawCompilerCostUSD)
	validatorCostUSD := roundUSD(rawValidatorCostUSD)
	totalOverheadCostUSD := roundUSD(rawOverheadUSD)
	consumerGrossSavedUSD := roundUSD(rawGrossSavedUSD)
	upstreamCacheSavedUSD := roundUSD(rawUpstreamCacheSavedUSD)
	netSavedUSD := roundUSD(rawNetSavedUSD)
	combinedSavedUSD := roundUSD(rawNetSavedUSD + rawUpstreamCacheSavedUSD)

	var roiMultiple any
	if pricingConfigured && operatingCostComplete && rawOverheadUSD > 0 {
		roiMultiple = math.Round((rawGrossSavedUSD/rawOverheadUSD)*100) / 100
	}
	costBreakEven := pricingConfigured && operatingCostComplete && adoptedSaved > 0 && rawNetSavedUSD >= 0

	fullTrafficRate := 0.0
	if fullOrig > 0 {
		fullTrafficRate = telemetry.RoundPct(float64(adoptedSaved) / float64(fullOrig) * 100)
	}
	hitOnlyRate := 0.0
	if adoptedOrig > 0 {
		hitOnlyRate = telemetry.RoundPct(float64(adoptedSaved) / float64(adoptedOrig) * 100)
	}
	passthroughRatio := 0.0
	if t.ProxyRequests > 0 {
		passthroughRatio = telemetry.RoundPct(float64(t.PassthroughRequests) / float64(t.ProxyRequests) * 100)
	}
	compilerCostRatio := 0.0
	if rawGrossSavedUSD > 0 {
		compilerCostRatio = telemetry.RoundPct(rawOverheadUSD / rawGrossSavedUSD * 100)
	}

	measurementKind := "exact"
	if normalizeTokenEncoding(p.TokenEncoding) == "estimate" {
		measurementKind = "estimated"
	}
	meteringPrecision := "estimated"
	switch {
	case t.ExactCount > 0 && t.EstimatedCount == 0:
		meteringPrecision = "exact"
	case t.ExactCount > 0 && t.EstimatedCount > 0:
		meteringPrecision = "mixed"
	case t.MeteringQuality.Sent == "provider" || t.MeteringQuality.Original == "tokenizer" || t.MeteringQuality.Sent == "tokenizer":
		meteringPrecision = "mixed"
	case !t.HasData:
		meteringPrecision = measurementKind
	}

	compilerCalls := uint64(max(int64(0), t.CompilerCalls+t.ValidatorCalls))
	validatorCalls := uint64(max(int64(0), t.ValidatorCalls))
	upstreamPromptTok := uint64(0)
	upstreamCachedTok := uint64(0)
	upstreamCacheCreateTok := uint64(0)
	successfulReqs := uint64(max(int64(0), t.ProxyRequests+t.UnmeteredRequests))
	failedReqs := uint64(max(int64(0), t.FailedRequests))
	dryRunReqs := uint64(max(int64(0), t.DryRunRequests))
	completedReqs := successfulReqs + failedReqs + dryRunReqs
	receivedReqs := completedReqs
	if scope == "session" {
		receivedReqs = proxyMetrics.requestsTotal.Load()
		upstreamPromptTok = proxyMetrics.upstreamPromptTokensTotal.Load()
		upstreamCachedTok = proxyMetrics.upstreamCachedTokensTotal.Load()
		upstreamCacheCreateTok = proxyMetrics.upstreamCacheCreationTokensTotal.Load()
	}

	effectivePricingBasis := t.PricingBasis
	effectiveMQ := t.MeteringQuality
	if !operatingCostComplete {
		if pricingConfigured {
			effectivePricingBasis = telemetry.PricingBasisPartialUnknown
			effectiveMQ.Pricing = telemetry.PricingBasisPartialUnknown
		} else {
			effectivePricingBasis = telemetry.PricingBasisUnknown
			effectiveMQ.Pricing = telemetry.PricingBasisUnknown
		}
	}

	return map[string]any{
		"scope":                          scope,
		"requests":                       successfulReqs,
		"received_requests":              receivedReqs,
		"completed_requests":             completedReqs,
		"successful_requests":            successfulReqs,
		"metered_requests":               uint64(max(int64(0), t.ProxyRequests)),
		"adopted_requests":               uint64(max(int64(0), t.AdoptedRequests)),
		"passthrough_requests":           uint64(max(int64(0), t.PassthroughRequests)),
		"unmetered_requests":             uint64(max(int64(0), t.UnmeteredRequests)),
		"failed_requests":                failedReqs,
		"dry_run_requests":               dryRunReqs,
		"adopted_saved_tokens":           adoptedSaved,
		"proxy_full_orig_tokens":         fullOrig,
		"proxy_full_sent_tokens":         fullSent,
		"proxy_adopted_orig_tokens":      adoptedOrig,
		"full_traffic_savings_rate_pct":  fullTrafficRate,
		"hit_only_compression_rate_pct":  hitOnlyRate,
		"passthrough_ratio_pct":          passthroughRatio,
		"compiler_cost_ratio_pct":        compilerCostRatio,
		"compiler_calls":                 compilerCalls,
		"compiler_input_tokens":          compIn,
		"compiler_output_tokens":         compOut,
		"validator_calls":                validatorCalls,
		"validator_input_tokens":         valIn,
		"validator_output_tokens":        valOut,
		"compiler_total_tokens":          compTotal,
		"net_saved_tokens":               netSavedTokens,
		"upstream_prompt_tokens":         upstreamPromptTok,
		"upstream_cached_tokens":         upstreamCachedTok,
		"upstream_cache_creation_tokens": upstreamCacheCreateTok,
		"break_even_reached":             adoptedSaved > 0 && netSavedTokens >= 0,
		"pricing_configured":             pricingConfigured,
		"consumer_pricing_configured":    consumerPricingConfigured,
		"compiler_pricing_configured":    compilerPricingConfigured,
		"operating_cost_complete":        operatingCostComplete,
		"unknown_operating_cost_calls":   unknownOpCalls,
		"compiler_cost_usd":              compilerCostUSD,
		"compiler_cost_usd_exact":        rawCompilerCostUSD,
		"validator_cost_usd":             validatorCostUSD,
		"total_overhead_cost_usd":        totalOverheadCostUSD,
		"total_operating_cost_usd":       totalOverheadCostUSD,
		"cost_breakdown":                 t.CostBreakdown.Rounded(),
		"consumer_gross_saved_usd":       consumerGrossSavedUSD,
		"upstream_cache_saved_usd":       upstreamCacheSavedUSD,
		"net_saved_usd":                  netSavedUSD,
		"net_saved_usd_exact":            rawNetSavedUSD,
		"combined_saved_usd":             combinedSavedUSD,
		"roi_multiple":                   roiMultiple,
		"cost_break_even_reached":        costBreakEven,
		"token_encoding":                 normalizeTokenEncoding(p.TokenEncoding),
		"measurement_kind":               measurementKind,
		"metering_precision":             meteringPrecision,
		"metering_quality":               effectiveMQ,
		"pricing_basis":                  effectivePricingBasis,
		"pricing_snapshot_basis":         pricingBasis,
		"pricing_disclaimer":             "成本账本按请求及每次模型调用发生时的单价快照计量，不含手动编译台文本缩减，不代表实际账单",
	}
}

func buildSessionMetricsFallbackROI(p Profile) map[string]any {
	adoptedSaved := proxyMetrics.adoptedSavedTokensTotal.Load()
	adoptedOrig := proxyMetrics.adoptedOrigTokensTotal.Load()
	fullOrig := proxyMetrics.totalOrigTokensTotal.Load()
	fullSent := proxyMetrics.totalSentTokensTotal.Load()
	if fullOrig < adoptedOrig {
		fullOrig = adoptedOrig
	}
	if fullSent == 0 && fullOrig > 0 && fullOrig >= adoptedSaved {
		fullSent = fullOrig - adoptedSaved
	}
	compIn := proxyMetrics.compilerPromptTokensTotal.Load()
	compOut := proxyMetrics.compilerCompletionTokensTotal.Load()
	valIn := proxyMetrics.validatorPromptTokensTotal.Load()
	valOut := proxyMetrics.validatorCompletionTokensTotal.Load()
	pureCompIn := uint64(0)
	if compIn > valIn {
		pureCompIn = compIn - valIn
	}
	pureCompOut := uint64(0)
	if compOut > valOut {
		pureCompOut = compOut - valOut
	}
	compTotal := compIn + compOut
	netSaved := int64(adoptedSaved) - int64(compTotal)
	upstreamCached := proxyMetrics.upstreamCachedTokensTotal.Load()

	roundUSD := func(v float64) float64 {
		return math.Round(v*1e6) / 1e6
	}
	consumerPricingConfigured := p.ConsumerInputUSDPer1M > 0
	compilerPricingConfigured := profileHasCompilerPricing(p)
	totalOpCalls := proxyMetrics.compilerCallsTotal.Load() + proxyMetrics.validatorCallsTotal.Load()
	var unknownOpCalls int64
	if !compilerPricingConfigured && totalOpCalls > 0 {
		unknownOpCalls = int64(totalOpCalls)
	}
	operatingCostComplete := unknownOpCalls == 0
	pricingConfigured := consumerPricingConfigured || compilerPricingConfigured
	rawCompilerCostUSD := (float64(pureCompIn)*p.CompilerInputUSDPer1M + float64(pureCompOut)*p.CompilerOutputUSDPer1M) / 1e6
	rawValidatorCostUSD := (float64(valIn)*p.CompilerInputUSDPer1M + float64(valOut)*p.CompilerOutputUSDPer1M) / 1e6
	rawGrossSavedUSD := float64(adoptedSaved) * p.ConsumerInputUSDPer1M / 1e6
	rawUpstreamCacheSavedUSD := float64(upstreamCached) * p.ConsumerInputUSDPer1M * p.CacheReadDiscount / 1e6

	rawOverheadUSD := rawCompilerCostUSD + rawValidatorCostUSD
	rawNetSavedUSD := rawGrossSavedUSD - rawOverheadUSD

	var roiMultiple any
	if pricingConfigured && operatingCostComplete && rawOverheadUSD > 0 {
		roiMultiple = math.Round((rawGrossSavedUSD/rawOverheadUSD)*100) / 100
	}
	costBreakEven := pricingConfigured && operatingCostComplete && adoptedSaved > 0 && rawNetSavedUSD >= 0

	fullTrafficRate := 0.0
	if fullOrig > 0 {
		fullTrafficRate = telemetry.RoundPct(float64(adoptedSaved) / float64(fullOrig) * 100)
	}
	hitOnlyRate := 0.0
	if adoptedOrig > 0 {
		hitOnlyRate = telemetry.RoundPct(float64(adoptedSaved) / float64(adoptedOrig) * 100)
	}
	adoptedCnt := proxyMetrics.adoptedTotal.Load()
	passCnt := proxyMetrics.passthroughTotal.Load()
	passthroughRatio := 0.0
	if adoptedCnt+passCnt > 0 {
		passthroughRatio = telemetry.RoundPct(float64(passCnt) / float64(adoptedCnt+passCnt) * 100)
	}
	compilerCostRatio := 0.0
	if rawGrossSavedUSD > 0 {
		compilerCostRatio = telemetry.RoundPct(rawOverheadUSD / rawGrossSavedUSD * 100)
	}
	measurementKind := "exact"
	origSrc := "tokenizer"
	if normalizeTokenEncoding(p.TokenEncoding) == "estimate" {
		measurementKind = "estimated"
		origSrc = "heuristic"
	}
	pricingBasis := telemetry.PricingBasisUnknown
	if pricingConfigured {
		if !operatingCostComplete {
			pricingBasis = telemetry.PricingBasisPartialUnknown
		} else {
			pricingBasis = telemetry.PricingBasisProfileEstimate
		}
	}
	bd := telemetry.OperatingCostBreakdown{
		SyncCompileUSD: rawCompilerCostUSD,
		ValidatorUSD:   rawValidatorCostUSD,
	}.Rounded()

	unmeteredCnt := proxyMetrics.bypassTotal.Load() + proxyMetrics.oversizeTotal.Load()
	successfulCnt := adoptedCnt + passCnt + unmeteredCnt
	failedCnt := proxyMetrics.upstreamErrorTotal.Load()
	dryRunCnt := proxyMetrics.dryRunTotal.Load()
	receivedCnt := proxyMetrics.requestsTotal.Load()
	return map[string]any{
		"scope":                          "session",
		"requests":                       successfulCnt,
		"received_requests":              receivedCnt,
		"completed_requests":             successfulCnt + failedCnt + dryRunCnt,
		"successful_requests":            successfulCnt,
		"metered_requests":               adoptedCnt + passCnt,
		"adopted_requests":               adoptedCnt,
		"passthrough_requests":           passCnt,
		"unmetered_requests":             unmeteredCnt,
		"failed_requests":                failedCnt,
		"dry_run_requests":               dryRunCnt,
		"adopted_saved_tokens":           adoptedSaved,
		"proxy_full_orig_tokens":         fullOrig,
		"proxy_full_sent_tokens":         fullSent,
		"proxy_adopted_orig_tokens":      adoptedOrig,
		"full_traffic_savings_rate_pct":  fullTrafficRate,
		"hit_only_compression_rate_pct":  hitOnlyRate,
		"passthrough_ratio_pct":          passthroughRatio,
		"compiler_cost_ratio_pct":        compilerCostRatio,
		"compiler_calls":                 proxyMetrics.compilerCallsTotal.Load(),
		"compiler_input_tokens":          compIn,
		"compiler_output_tokens":         compOut,
		"validator_calls":                proxyMetrics.validatorCallsTotal.Load(),
		"validator_input_tokens":         valIn,
		"validator_output_tokens":        valOut,
		"compiler_total_tokens":          compTotal,
		"net_saved_tokens":               netSaved,
		"upstream_prompt_tokens":         proxyMetrics.upstreamPromptTokensTotal.Load(),
		"upstream_cached_tokens":         upstreamCached,
		"upstream_cache_creation_tokens": proxyMetrics.upstreamCacheCreationTokensTotal.Load(),
		"break_even_reached":             adoptedSaved > 0 && netSaved >= 0,
		"pricing_configured":             pricingConfigured,
		"consumer_pricing_configured":    consumerPricingConfigured,
		"compiler_pricing_configured":    compilerPricingConfigured,
		"operating_cost_complete":        operatingCostComplete,
		"unknown_operating_cost_calls":   unknownOpCalls,
		"compiler_cost_usd":              roundUSD(rawCompilerCostUSD),
		"compiler_cost_usd_exact":        rawCompilerCostUSD,
		"validator_cost_usd":             roundUSD(rawValidatorCostUSD),
		"total_overhead_cost_usd":        roundUSD(rawOverheadUSD),
		"total_operating_cost_usd":       roundUSD(rawOverheadUSD),
		"cost_breakdown":                 bd,
		"consumer_gross_saved_usd":       roundUSD(rawGrossSavedUSD),
		"upstream_cache_saved_usd":       roundUSD(rawUpstreamCacheSavedUSD),
		"net_saved_usd":                  roundUSD(rawNetSavedUSD),
		"net_saved_usd_exact":            rawNetSavedUSD,
		"combined_saved_usd":             roundUSD(rawNetSavedUSD + rawUpstreamCacheSavedUSD),
		"roi_multiple":                   roiMultiple,
		"cost_break_even_reached":        costBreakEven,
		"token_encoding":                 normalizeTokenEncoding(p.TokenEncoding),
		"measurement_kind":               measurementKind,
		"metering_precision":             measurementKind,
		"metering_quality": telemetry.MeteringQuality{
			Original: origSrc,
			Sent:     origSrc,
			Savings:  "estimated",
			Pricing:  pricingBasis,
		},
		"pricing_basis":          pricingBasis,
		"pricing_snapshot_basis": "profile_estimate",
		"pricing_disclaimer":     "成本账本按请求及每次模型调用发生时的单价快照计量，不含手动编译台文本缩减，不代表实际账单",
	}
}

// buildProxyROISummaries computes roi, session_roi, and ledger_roi while sampling
// costLedger.TotalsStructSnapshot() and sessionLedger.TotalsStructSnapshot() at most ONCE each (PERF-07).
func buildProxyROISummaries(p Profile) (roi, sessionROI, ledgerROI map[string]any) {
	lt := costLedger.TotalsStructSnapshot()
	ledgerROI = buildROIMapFromLedgerTotals("ledger", lt, p)
	if sessionLedger != nil {
		st := sessionLedger.TotalsStructSnapshot()
		sessionROI = buildROIMapFromLedgerTotals("session", st, p)
	} else {
		sessionROI = buildSessionMetricsFallbackROI(p)
	}
	if lt.HasData {
		roi = ledgerROI
	} else {
		roi = sessionROI
	}
	return roi, sessionROI, ledgerROI
}

// proxySessionROISummaryForProfile returns strictly process-lifetime ROI from sessionLedger (A-P1-03).
// When sessionLedger is initialized, it is authoritative even when live activity is zero —
// legacy metrics fallback is used ONLY when sessionLedger is nil (unavailable).
func proxySessionROISummaryForProfile(p Profile) map[string]any {
	if sessionLedger != nil {
		return buildROIMapFromLedgerTotals("session", sessionLedger.TotalsStructSnapshot(), p)
	}
	return buildSessionMetricsFallbackROI(p)
}

// proxyLedgerROISummaryForProfile returns strictly persisted historical cost ledger ROI (ACC-09).
func proxyLedgerROISummaryForProfile(p Profile) map[string]any {
	lt := costLedger.TotalsStructSnapshot()
	return buildROIMapFromLedgerTotals("ledger", lt, p)
}

// proxyROISummaryForProfile returns the backwards-compatible roi summary with explicit scope tagging.
func proxyROISummaryForProfile(p Profile) map[string]any {
	roi, _, _ := buildProxyROISummaries(p)
	return roi
}

type modelPricing struct {
	InputUSDPer1M     float64
	OutputUSDPer1M    float64
	CacheReadDiscount float64
}

type modelPricingRule struct {
	prefix  string
	pricing modelPricing
}

// Reference USD per 1M token pricing (2025–2026) sorted longest-prefix first at init.
var modelPricingTable = []modelPricingRule{
	// Anthropic Claude 4.x & 3.x
	{"claude-opus-4-6", modelPricing{InputUSDPer1M: 5.00, OutputUSDPer1M: 25.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4.6", modelPricing{InputUSDPer1M: 5.00, OutputUSDPer1M: 25.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4-5", modelPricing{InputUSDPer1M: 5.00, OutputUSDPer1M: 25.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4.5", modelPricing{InputUSDPer1M: 5.00, OutputUSDPer1M: 25.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4-1", modelPricing{InputUSDPer1M: 15.00, OutputUSDPer1M: 75.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4.1", modelPricing{InputUSDPer1M: 15.00, OutputUSDPer1M: 75.00, CacheReadDiscount: 0.90}},
	{"claude-opus-4", modelPricing{InputUSDPer1M: 15.00, OutputUSDPer1M: 75.00, CacheReadDiscount: 0.90}},
	{"claude-sonnet-4-6", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-sonnet-4.6", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-sonnet-4-5", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-sonnet-4.5", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-sonnet-4", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-haiku-4-5", modelPricing{InputUSDPer1M: 1.00, OutputUSDPer1M: 5.00, CacheReadDiscount: 0.90}},
	{"claude-haiku-4.5", modelPricing{InputUSDPer1M: 1.00, OutputUSDPer1M: 5.00, CacheReadDiscount: 0.90}},
	{"claude-3-7-sonnet", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-3.7-sonnet", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-3-5-sonnet", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-3.5-sonnet", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-3-5-haiku", modelPricing{InputUSDPer1M: 0.80, OutputUSDPer1M: 4.00, CacheReadDiscount: 0.90}},
	{"claude-3.5-haiku", modelPricing{InputUSDPer1M: 0.80, OutputUSDPer1M: 4.00, CacheReadDiscount: 0.90}},
	{"claude-3-opus", modelPricing{InputUSDPer1M: 15.00, OutputUSDPer1M: 75.00, CacheReadDiscount: 0.90}},
	{"claude-3-sonnet", modelPricing{InputUSDPer1M: 3.00, OutputUSDPer1M: 15.00, CacheReadDiscount: 0.90}},
	{"claude-3-haiku", modelPricing{InputUSDPer1M: 0.25, OutputUSDPer1M: 1.25, CacheReadDiscount: 0.90}},

	// OpenAI GPT-5, GPT-4.1, GPT-4o, and o-series
	{"gpt-5-mini", modelPricing{InputUSDPer1M: 0.25, OutputUSDPer1M: 2.00, CacheReadDiscount: 0.90}},
	{"gpt-5-nano", modelPricing{InputUSDPer1M: 0.05, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.90}},
	{"gpt-5", modelPricing{InputUSDPer1M: 1.25, OutputUSDPer1M: 10.00, CacheReadDiscount: 0.90}},
	{"gpt-4.1-mini", modelPricing{InputUSDPer1M: 0.40, OutputUSDPer1M: 1.60, CacheReadDiscount: 0.75}},
	{"gpt-4.1-nano", modelPricing{InputUSDPer1M: 0.10, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.75}},
	{"gpt-4.1", modelPricing{InputUSDPer1M: 2.00, OutputUSDPer1M: 8.00, CacheReadDiscount: 0.75}},
	{"gpt-4o-mini", modelPricing{InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadDiscount: 0.50}},
	{"gpt-4o", modelPricing{InputUSDPer1M: 2.50, OutputUSDPer1M: 10.00, CacheReadDiscount: 0.50}},
	{"o4-mini", modelPricing{InputUSDPer1M: 1.10, OutputUSDPer1M: 4.40, CacheReadDiscount: 0.75}},
	{"o3-mini", modelPricing{InputUSDPer1M: 1.10, OutputUSDPer1M: 4.40, CacheReadDiscount: 0.50}},
	{"o3-pro", modelPricing{InputUSDPer1M: 20.00, OutputUSDPer1M: 80.00, CacheReadDiscount: 0.0}},
	{"o3", modelPricing{InputUSDPer1M: 2.00, OutputUSDPer1M: 8.00, CacheReadDiscount: 0.75}},
	{"o1-mini", modelPricing{InputUSDPer1M: 1.10, OutputUSDPer1M: 4.40, CacheReadDiscount: 0.50}},
	{"o1", modelPricing{InputUSDPer1M: 15.00, OutputUSDPer1M: 60.00, CacheReadDiscount: 0.50}},

	// Google Gemini 3, 2.5, and 2.0
	{"gemini-3-pro", modelPricing{InputUSDPer1M: 2.00, OutputUSDPer1M: 12.00, CacheReadDiscount: 0.90}},
	{"gemini-3-flash", modelPricing{InputUSDPer1M: 0.50, OutputUSDPer1M: 3.00, CacheReadDiscount: 0.90}},
	{"gemini-2.5-pro", modelPricing{InputUSDPer1M: 1.25, OutputUSDPer1M: 10.00, CacheReadDiscount: 0.90}},
	{"gemini-2.5-flash-lite", modelPricing{InputUSDPer1M: 0.10, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.90}},
	{"gemini-2.5-flash", modelPricing{InputUSDPer1M: 0.30, OutputUSDPer1M: 2.50, CacheReadDiscount: 0.90}},
	{"gemini-2.0-flash-lite", modelPricing{InputUSDPer1M: 0.075, OutputUSDPer1M: 0.30, CacheReadDiscount: 0.75}},
	{"gemini-2.0-flash", modelPricing{InputUSDPer1M: 0.10, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.75}},

	// DeepSeek
	{"deepseek-reasoner", modelPricing{InputUSDPer1M: 0.55, OutputUSDPer1M: 2.19, CacheReadDiscount: 0.75}},
	{"deepseek-r1", modelPricing{InputUSDPer1M: 0.55, OutputUSDPer1M: 2.19, CacheReadDiscount: 0.75}},
	{"deepseek-chat", modelPricing{InputUSDPer1M: 0.28, OutputUSDPer1M: 0.42, CacheReadDiscount: 0.90}},
	{"deepseek-v3", modelPricing{InputUSDPer1M: 0.28, OutputUSDPer1M: 0.42, CacheReadDiscount: 0.90}},

	// Qwen3 API tiers and local $0 default
	{"qwen3-max", modelPricing{InputUSDPer1M: 1.20, OutputUSDPer1M: 6.00, CacheReadDiscount: 0.80}},
	{"qwen3-coder-plus", modelPricing{InputUSDPer1M: 1.00, OutputUSDPer1M: 5.00, CacheReadDiscount: 0.80}},
	{"qwen3-coder", modelPricing{InputUSDPer1M: 1.00, OutputUSDPer1M: 5.00, CacheReadDiscount: 0.80}},
	{"qwen3-plus", modelPricing{InputUSDPer1M: 0.40, OutputUSDPer1M: 1.20, CacheReadDiscount: 0.80}},
	{"qwen3-flash", modelPricing{InputUSDPer1M: 0.05, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.80}},
	{"qwen3-turbo", modelPricing{InputUSDPer1M: 0.05, OutputUSDPer1M: 0.40, CacheReadDiscount: 0.80}},
	{"qwen3-235b", modelPricing{InputUSDPer1M: 0.22, OutputUSDPer1M: 0.88, CacheReadDiscount: 0.80}},
	{"qwen3-32b", modelPricing{InputUSDPer1M: 0.10, OutputUSDPer1M: 0.30, CacheReadDiscount: 0.0}},
	{"qwen3-30b", modelPricing{InputUSDPer1M: 0.10, OutputUSDPer1M: 0.30, CacheReadDiscount: 0.0}},
	{"qwen3", modelPricing{InputUSDPer1M: 0.0, OutputUSDPer1M: 0.0, CacheReadDiscount: 0.0}},
}

func init() {
	slices.SortFunc(modelPricingTable, func(a, b modelPricingRule) int {
		if len(a.prefix) != len(b.prefix) {
			if len(a.prefix) > len(b.prefix) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.prefix, b.prefix)
	})
}

func stripModelDateSuffix(s string) string {
	for {
		n := len(s)
		switch {
		case n > 11 && s[n-11] == '-' && s[n-6] == '-' && s[n-3] == '-' &&
			isAllASCIIDigits(s[n-10:n-6]) && isAllASCIIDigits(s[n-5:n-3]) && isAllASCIIDigits(s[n-2:]):
			s = s[:n-11]
		case n > 9 && s[n-9] == '-' && isAllASCIIDigits(s[n-8:]):
			s = s[:n-9]
		default:
			return s
		}
	}
}

func isModelPrefixBoundary(b byte) bool {
	return b == '-' || b == '_' || b == ':'
}

func hasLocalQuantSuffix(s string) bool {
	for _, suf := range []string{"-gguf", "-awq", "-gptq", "-fp16", "-q4_k_m", "-q4_k_s", "-q5_k_m", "-q8_0"} {
		if strings.HasSuffix(s, suf) {
			return true
		}
	}
	return false
}

// estimateModelPricing returns reference USD/1M token pricing for a model ID
// using deterministic longest-prefix matching after normalizing provider
// prefixes, :tag suffixes, and trailing date stamps.
func estimateModelPricing(model string) (modelPricing, bool) {
	norm := strings.ToLower(strings.TrimSpace(model))
	if norm == "" {
		return modelPricing{}, false
	}
	if strings.HasPrefix(norm, "ollama/") || strings.HasPrefix(norm, "local/") || strings.HasPrefix(norm, "lmstudio/") {
		return modelPricing{}, true
	}
	if slash := strings.LastIndexByte(norm, '/'); slash >= 0 {
		norm = norm[slash+1:]
		if norm == "" {
			return modelPricing{}, false
		}
	}
	if colon := strings.IndexByte(norm, ':'); colon >= 0 {
		tag := norm[colon:]
		if tag == ":free" || strings.HasPrefix(norm, "qwen3") {
			return modelPricing{}, true
		}
		norm = norm[:colon]
		if norm == "" {
			return modelPricing{}, false
		}
	}
	norm = stripModelDateSuffix(norm)
	if strings.HasPrefix(norm, "qwen3") && hasLocalQuantSuffix(norm) {
		return modelPricing{}, true
	}
	for _, rule := range modelPricingTable {
		if strings.HasPrefix(norm, rule.prefix) {
			if len(norm) == len(rule.prefix) || isModelPrefixBoundary(norm[len(rule.prefix)]) {
				return rule.pricing, true
			}
		}
	}
	return modelPricing{}, false
}

type proxyUpstreamUsage struct {
	PromptTokens        int
	CachedTokens        int
	CacheCreationTokens int
}

func setDiagnosticHeader(h http.Header, key, val string) {
	if val == "" {
		return
	}
	h.Set(key, val)
}

const maxSSELineBytes = 64 * 1024

func sseIsDataLinePrefix(buf, next []byte) bool {
	var prefixBuf [32]byte
	n := copy(prefixBuf[:], buf)
	if n < len(prefixBuf) {
		n += copy(prefixBuf[n:], next)
	}
	return bytes.HasPrefix(bytes.TrimLeft(prefixBuf[:n], " \t\r"), []byte("data:"))
}

func sseLineLimit(buf, next []byte) int {
	if sseIsDataLinePrefix(buf, next) {
		return maxProxyUsageCaptureBytes
	}
	return maxSSELineBytes
}

type sseInspectResult struct {
	usage       proxyUpstreamUsage
	usageFinal  bool
	terminal    bool
	isError     bool
	decodedJSON bool
}

// sseUsageSampler incrementally scans SSE event blocks without truncating JSON
// across Read() chunk boundaries and keeps memory strictly bounded.
type sseUsageSampler struct {
	lineBuf        []byte
	dataBuf        []byte
	eventName      string
	hasData        bool
	eventOverflow  bool
	overflow       bool
	done           bool
	hasError       bool
	sawEvents      bool
	sawTerminal    bool
	sawContentData bool
	usage          proxyUpstreamUsage
	decodeCount    uint64
	inspectEvent   func(eventName string, dataLine []byte) sseInspectResult
	parse          func(line []byte) (proxyUpstreamUsage, bool)
	checkEvent     func(eventName string, dataLine []byte) (terminal bool, isError bool)
}

func (s *sseUsageSampler) DecodeCount() uint64 {
	if s == nil {
		return 0
	}
	return s.decodeCount
}

func sseEventNameIsError(eventName string) bool {
	return strings.EqualFold(eventName, "error") ||
		strings.EqualFold(eventName, "response.failed") ||
		strings.EqualFold(eventName, "response.incomplete") ||
		strings.EqualFold(eventName, "response.cancelled") ||
		strings.EqualFold(eventName, "response.canceled")
}

func isRawJSONNonEmptyError(errRaw json.RawMessage) bool {
	errVal := bytes.TrimSpace(errRaw)
	return len(errVal) > 0 && !bytes.Equal(errVal, []byte("null")) && !bytes.Equal(errVal, []byte("false")) && !bytes.Equal(errVal, []byte(`""`))
}

func (s *sseUsageSampler) resetLineBuf() {
	if cap(s.lineBuf) > maxSSELineBytes {
		s.lineBuf = nil
	} else {
		s.lineBuf = s.lineBuf[:0]
	}
}

func (s *sseUsageSampler) preserveEventError() {
	if s.eventName != "" || s.hasData {
		s.sawEvents = true
	}
	if !s.hasError && sseEventNameIsError(s.eventName) {
		s.hasError = true
	}
	if s.eventName != "" {
		if s.inspectEvent != nil {
			res := s.inspectEvent(s.eventName, nil)
			if res.isError {
				s.hasError = true
			} else if res.terminal {
				s.sawTerminal = true
			}
		} else if s.checkEvent != nil {
			if term, errEv := s.checkEvent(s.eventName, nil); errEv {
				s.hasError = true
			} else if term {
				s.sawTerminal = true
			}
		}
	}
}

func (s *sseUsageSampler) resetEventBuf() {
	s.eventName = ""
	s.hasData = false
	s.eventOverflow = false
	if cap(s.dataBuf) > maxSSELineBytes {
		s.dataBuf = nil
	} else {
		s.dataBuf = s.dataBuf[:0]
	}
}

func isSSEErrorEvent(eventName string, dataLine []byte) bool {
	if sseEventNameIsError(eventName) {
		return true
	}
	return isSSEErrorLine(dataLine)
}

func isSSEErrorLine(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		evName := string(bytes.TrimSpace(trimmed[len("event:"):]))
		return sseEventNameIsError(evName)
	}
	if !bytes.Contains(trimmed, []byte(`"error"`)) &&
		!bytes.Contains(trimmed, []byte(`"response.failed"`)) &&
		!bytes.Contains(trimmed, []byte(`"response.incomplete"`)) &&
		!bytes.Contains(trimmed, []byte(`"response.cancelled"`)) &&
		!bytes.Contains(trimmed, []byte(`"response.canceled"`)) {
		return false
	}
	payload := parseSSEDataPayload(trimmed)
	if payload == nil {
		return false
	}
	var evt struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(payload, &evt) != nil {
		return false
	}
	if sseEventNameIsError(evt.Type) {
		return true
	}
	errVal := bytes.TrimSpace(evt.Error)
	return len(errVal) > 0 && !bytes.Equal(errVal, []byte("null")) && !bytes.Equal(errVal, []byte("false")) && !bytes.Equal(errVal, []byte(`""`))
}

func (s *sseUsageSampler) appendDataLine(val []byte) {
	if trimmed := bytes.TrimSpace(val); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("[DONE]")) {
		s.sawContentData = true
	}
	if s.eventOverflow {
		return
	}
	const prefix = "data: "
	maxDataBuf := len(prefix) + maxProxyUsageCaptureBytes
	if !s.hasData {
		if len(prefix)+len(val) > maxDataBuf {
			s.preserveEventError()
			s.resetEventBuf()
			s.eventOverflow = true
			return
		}
		s.dataBuf = append(s.dataBuf[:0], prefix...)
		s.dataBuf = append(s.dataBuf, val...)
		s.hasData = true
		return
	}
	if len(s.dataBuf)+1+len(val) > maxDataBuf {
		s.preserveEventError()
		s.resetEventBuf()
		s.eventOverflow = true
		return
	}
	s.dataBuf = append(s.dataBuf, '\n')
	s.dataBuf = append(s.dataBuf, val...)
}

func (s *sseUsageSampler) dispatchEvent() {
	if s.eventOverflow {
		s.preserveEventError()
		s.resetEventBuf()
		return
	}
	if s.eventName == "" && !s.hasData {
		return
	}
	s.sawEvents = true
	perfMetrics.sseEventsTotal.Add(1)
	var dataLine []byte
	if s.hasData {
		dataLine = s.dataBuf
	}
	if s.inspectEvent != nil {
		var res sseInspectResult
		if sseEventNameIsError(s.eventName) {
			res.isError = true
		} else {
			res = s.inspectEvent(s.eventName, dataLine)
		}
		if res.decodedJSON {
			s.decodeCount++
			perfMetrics.sseJSONDecodesTotal.Add(1)
		} else {
			perfMetrics.sseTextDeltasSkippedTotal.Add(1)
		}
		if res.isError {
			s.hasError = true
		} else if res.terminal {
			s.sawTerminal = true
		}
		if !s.done {
			if res.usage.PromptTokens > 0 {
				s.usage = res.usage
			}
			if res.usageFinal {
				s.done = true
			}
		}
		s.resetEventBuf()
		return
	}
	if !s.hasError && isSSEErrorEvent(s.eventName, dataLine) {
		s.hasError = true
	}
	if s.checkEvent != nil {
		term, errEv := s.checkEvent(s.eventName, dataLine)
		if errEv {
			s.hasError = true
		} else if term {
			s.sawTerminal = true
		}
	}
	if !s.done && len(dataLine) > 0 && s.parse != nil {
		if u, stop := s.parse(dataLine); u.PromptTokens > 0 {
			s.usage = u
			if stop {
				s.done = true
			}
		} else if stop {
			s.done = true
		}
	}
	s.resetEventBuf()
}

func (s *sseUsageSampler) processLine(line []byte) {
	for len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	if len(line) == 0 {
		s.dispatchEvent()
		return
	}
	trimmedLeft := line
	for len(trimmedLeft) > 0 && (trimmedLeft[0] == ' ' || trimmedLeft[0] == '\t') {
		trimmedLeft = trimmedLeft[1:]
	}
	if len(trimmedLeft) == 0 || trimmedLeft[0] == ':' {
		return
	}
	if len(trimmedLeft) >= 6 && string(trimmedLeft[:6]) == "event:" {
		s.eventName = string(bytes.TrimSpace(trimmedLeft[6:]))
		return
	}
	if len(trimmedLeft) >= 5 && string(trimmedLeft[:5]) == "data:" {
		val := trimmedLeft[5:]
		if len(val) > 0 && val[0] == ' ' {
			val = val[1:]
		}
		s.appendDataLine(val)
		return
	}
	if len(trimmedLeft) == 4 && string(trimmedLeft) == "data" {
		s.appendDataLine(nil)
	}
}

func (s *sseUsageSampler) Write(chunk []byte) {
	if (s.done && s.hasError) || len(chunk) == 0 {
		return
	}
	for len(chunk) > 0 && !(s.done && s.hasError) {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			if !s.overflow {
				limit := sseLineLimit(s.lineBuf, chunk)
				if len(s.lineBuf)+len(chunk) > limit {
					isDataOverflow := sseIsDataLinePrefix(s.lineBuf, chunk)
					s.resetLineBuf()
					if isDataOverflow {
						wasMultiline := s.hasData
						s.preserveEventError()
						s.resetEventBuf()
						if wasMultiline {
							s.eventOverflow = true
						}
					}
					s.overflow = true
				} else {
					s.lineBuf = append(s.lineBuf, chunk...)
				}
			}
			return
		}
		part := chunk[:nl]
		chunk = chunk[nl+1:]
		if s.overflow {
			s.overflow = false
			s.resetLineBuf()
			continue
		}
		var line []byte
		limit := sseLineLimit(s.lineBuf, part)
		if len(s.lineBuf) > 0 {
			if len(s.lineBuf)+len(part) <= limit {
				s.lineBuf = append(s.lineBuf, part...)
				line = s.lineBuf
			} else if sseIsDataLinePrefix(s.lineBuf, part) {
				wasMultiline := s.hasData
				s.preserveEventError()
				s.resetEventBuf()
				if wasMultiline {
					s.eventOverflow = true
				}
			}
		} else if len(part) <= limit {
			line = part
		} else if sseIsDataLinePrefix(nil, part) {
			wasMultiline := s.hasData
			s.preserveEventError()
			s.resetEventBuf()
			if wasMultiline {
				s.eventOverflow = true
			}
		}
		if line != nil {
			s.processLine(line)
		}
		s.resetLineBuf()
	}
}

func (s *sseUsageSampler) Flush() {
	if s.done && s.hasError {
		s.overflow = false
		s.resetLineBuf()
		s.resetEventBuf()
		return
	}
	if s.overflow {
		s.overflow = false
		s.resetLineBuf()
		s.dispatchEvent()
		return
	}
	if len(s.lineBuf) > 0 {
		s.processLine(s.lineBuf)
		s.resetLineBuf()
	}
	s.dispatchEvent()
}

func (s *sseUsageSampler) HasError() bool {
	s.Flush()
	return s.hasError
}

func (s *sseUsageSampler) IsComplete() bool {
	s.Flush()
	return s.sawTerminal
}

func (s *sseUsageSampler) SawEvents() bool {
	s.Flush()
	return s.sawEvents
}

func (s *sseUsageSampler) Usage() proxyUpstreamUsage {
	s.Flush()
	return s.usage
}

func (s *sseUsageSampler) Tokens() int {
	return s.Usage().PromptTokens
}

func parseSSEDataPayload(line []byte) []byte {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return nil
	}
	return payload
}

// hasOpenAISSEInterestingHint performs a single-pass anchor scan equivalent to checking
// bytes.Contains for `"error"`, `"response.failed"`, `"response.incomplete"`,
// `finish_reason`, and `prompt_tokens`, avoiding 5 full-line scans on every text delta.
func hasOpenAISSEInterestingHint(b []byte) bool {
	n := len(b)
	if n < 7 {
		return false
	}
	for i := 2; i < n-4; i++ {
		switch b[i] {
		case 'r':
			if b[i+1] == 'r' && b[i-1] == 'e' && b[i-2] == '"' && b[i+2] == 'o' && b[i+3] == 'r' && b[i+4] == '"' {
				return true
			}
		case '_':
			if i >= 6 && i+7 <= n {
				seg := string(b[i-6 : i+7])
				if seg == "finish_reason" || seg == "prompt_tokens" {
					return true
				}
			}
		case '.':
			if i >= 9 && i+8 <= n && string(b[i-9:i+1]) == `"response.` {
				if string(b[i+1:i+8]) == `failed"` {
					return true
				}
				if i+12 <= n && string(b[i+1:i+12]) == `incomplete"` {
					return true
				}
			}
		}
	}
	return false
}

func extractSSEDataValueFast(line []byte) (val []byte, ok bool) {
	if len(line) >= 6 && string(line[:6]) == "data: " {
		v := line[6:]
		if len(v) > 0 && v[0] > ' ' && v[0] < 0x80 && v[len(v)-1] > ' ' && v[len(v)-1] < 0x80 {
			return v, true
		}
		return bytes.TrimSpace(v), true
	}
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil, false
	}
	return bytes.TrimSpace(trimmed[len("data:"):]), true
}

func newOpenAISSEUsageSampler() *sseUsageSampler {
	return &sseUsageSampler{
		inspectEvent: func(eventName string, dataLine []byte) sseInspectResult {
			if eventName != "" && sseEventNameIsError(eventName) {
				return sseInspectResult{isError: true}
			}
			if len(dataLine) == 0 {
				return sseInspectResult{}
			}
			payload, ok := extractSSEDataValueFast(dataLine)
			if !ok || len(payload) == 0 {
				return sseInspectResult{}
			}
			if len(payload) == 6 && string(payload) == "[DONE]" {
				return sseInspectResult{terminal: true}
			}
			if !hasOpenAISSEInterestingHint(payload) {
				return sseInspectResult{}
			}
			var chunk struct {
				Type    string          `json:"type"`
				Error   json.RawMessage `json:"error"`
				Choices []struct {
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Usage struct {
					PromptTokens        int `json:"prompt_tokens"`
					PromptTokensDetails struct {
						CachedTokens int `json:"cached_tokens"`
					} `json:"prompt_tokens_details"`
				} `json:"usage"`
			}
			if json.Unmarshal(payload, &chunk) != nil {
				return sseInspectResult{decodedJSON: true}
			}
			res := sseInspectResult{decodedJSON: true}
			if chunk.Type == "error" || chunk.Type == "response.failed" || chunk.Type == "response.incomplete" || isRawJSONNonEmptyError(chunk.Error) {
				res.isError = true
				return res
			}
			for _, ch := range chunk.Choices {
				fr := strings.TrimSpace(ch.FinishReason)
				if strings.EqualFold(fr, "error") {
					res.isError = true
					return res
				}
				if fr != "" {
					res.terminal = true
				}
			}
			if chunk.Usage.PromptTokens > 0 {
				cached := chunk.Usage.PromptTokensDetails.CachedTokens
				if cached < 0 {
					cached = 0
				}
				res.usage = proxyUpstreamUsage{
					PromptTokens: chunk.Usage.PromptTokens,
					CachedTokens: cached,
				}
			}
			return res
		},
	}
}

func newOpenAIResponsesSSEUsageSampler() *sseUsageSampler {
	return &sseUsageSampler{
		inspectEvent: func(eventName string, dataLine []byte) sseInspectResult {
			evLower := strings.ToLower(strings.TrimSpace(eventName))
			if evLower == "response.failed" || evLower == "response.incomplete" || evLower == "response.cancelled" || evLower == "response.canceled" || evLower == "error" {
				return sseInspectResult{isError: true}
			}
			isCompletedName := evLower == "response.completed" || evLower == "response.done"
			if len(dataLine) == 0 {
				return sseInspectResult{terminal: isCompletedName}
			}
			if !isCompletedName &&
				!bytes.Contains(dataLine, []byte("response.completed")) &&
				!bytes.Contains(dataLine, []byte("response.done")) &&
				!bytes.Contains(dataLine, []byte("response.failed")) &&
				!bytes.Contains(dataLine, []byte("response.incomplete")) &&
				!bytes.Contains(dataLine, []byte("response.cancelled")) &&
				!bytes.Contains(dataLine, []byte("response.canceled")) &&
				!bytes.Contains(dataLine, []byte("input_tokens")) &&
				!bytes.Contains(dataLine, []byte(`"error"`)) {
				return sseInspectResult{}
			}
			payload := parseSSEDataPayload(dataLine)
			if payload == nil {
				return sseInspectResult{terminal: isCompletedName}
			}
			var evt struct {
				Type     string          `json:"type"`
				Error    json.RawMessage `json:"error"`
				Response struct {
					Status string `json:"status"`
					Usage  struct {
						InputTokens        int `json:"input_tokens"`
						InputTokensDetails struct {
							CachedTokens int `json:"cached_tokens"`
						} `json:"input_tokens_details"`
					} `json:"usage"`
				} `json:"response"`
				Usage struct {
					InputTokens        int `json:"input_tokens"`
					InputTokensDetails struct {
						CachedTokens int `json:"cached_tokens"`
					} `json:"input_tokens_details"`
				} `json:"usage"`
			}
			if json.Unmarshal(payload, &evt) != nil {
				return sseInspectResult{terminal: isCompletedName, decodedJSON: true}
			}
			res := sseInspectResult{decodedJSON: true}
			if evt.Type == "error" || isRawJSONNonEmptyError(evt.Error) {
				res.isError = true
				return res
			}
			tLower := strings.ToLower(strings.TrimSpace(evt.Type))
			if tLower == "" {
				tLower = evLower
			}
			switch tLower {
			case "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
				res.isError = true
				return res
			case "response.completed", "response.done":
				status := strings.ToLower(strings.TrimSpace(evt.Response.Status))
				if status == "failed" || status == "incomplete" || status == "cancelled" || status == "canceled" {
					res.isError = true
					return res
				}
				res.terminal = true
			}
			completedType := tLower == "response.completed" || tLower == "response.done"
			if evt.Response.Usage.InputTokens > 0 {
				cached := evt.Response.Usage.InputTokensDetails.CachedTokens
				if cached < 0 {
					cached = 0
				}
				res.usage = proxyUpstreamUsage{
					PromptTokens: evt.Response.Usage.InputTokens,
					CachedTokens: cached,
				}
				res.usageFinal = completedType
			} else if evt.Usage.InputTokens > 0 {
				cached := evt.Usage.InputTokensDetails.CachedTokens
				if cached < 0 {
					cached = 0
				}
				res.usage = proxyUpstreamUsage{
					PromptTokens: evt.Usage.InputTokens,
					CachedTokens: cached,
				}
				res.usageFinal = completedType
			}
			return res
		},
	}
}

func newAnthropicSSEUsageSampler() *sseUsageSampler {
	return &sseUsageSampler{
		inspectEvent: func(eventName string, dataLine []byte) sseInspectResult {
			evLower := strings.ToLower(strings.TrimSpace(eventName))
			if evLower == "error" {
				return sseInspectResult{isError: true}
			}
			if evLower == "message_stop" {
				return sseInspectResult{terminal: true, usageFinal: true}
			}
			if len(dataLine) == 0 {
				return sseInspectResult{}
			}
			if evLower != "message_start" && evLower != "message_delta" &&
				!bytes.Contains(dataLine, []byte("message_start")) &&
				!bytes.Contains(dataLine, []byte("message_delta")) &&
				!bytes.Contains(dataLine, []byte("message_stop")) &&
				!bytes.Contains(dataLine, []byte("stop_reason")) &&
				!bytes.Contains(dataLine, []byte(`"error"`)) {
				return sseInspectResult{}
			}
			payload := parseSSEDataPayload(dataLine)
			if payload == nil {
				return sseInspectResult{}
			}
			var evt struct {
				Type  string          `json:"type"`
				Error json.RawMessage `json:"error"`
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Message struct {
					Usage struct {
						InputTokens              int `json:"input_tokens"`
						CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
						CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(payload, &evt) != nil {
				return sseInspectResult{decodedJSON: true}
			}
			res := sseInspectResult{decodedJSON: true}
			if evt.Type == "error" || isRawJSONNonEmptyError(evt.Error) {
				res.isError = true
				return res
			}
			tLower := strings.ToLower(strings.TrimSpace(evt.Type))
			if tLower == "" {
				tLower = evLower
			}
			switch tLower {
			case "message_stop":
				res.terminal = true
				res.usageFinal = true
			case "message_start":
				u := evt.Message.Usage
				input, cacheCreate, cacheRead := u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens
				if input < 0 {
					input = 0
				}
				if cacheCreate < 0 {
					cacheCreate = 0
				}
				if cacheRead < 0 {
					cacheRead = 0
				}
				tot := input
				if cacheCreate > math.MaxInt-tot {
					tot = math.MaxInt
				} else {
					tot += cacheCreate
				}
				if cacheRead > math.MaxInt-tot {
					tot = math.MaxInt
				} else {
					tot += cacheRead
				}
				if tot > 0 {
					res.usage = proxyUpstreamUsage{
						PromptTokens:        tot,
						CachedTokens:        cacheRead,
						CacheCreationTokens: cacheCreate,
					}
					res.usageFinal = true
				}
			case "message_delta":
				if strings.TrimSpace(evt.Delta.StopReason) != "" {
					res.terminal = true
				}
				u := evt.Usage
				input, cacheCreate, cacheRead := u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens
				if input < 0 {
					input = 0
				}
				if cacheCreate < 0 {
					cacheCreate = 0
				}
				if cacheRead < 0 {
					cacheRead = 0
				}
				tot := input
				if cacheCreate > math.MaxInt-tot {
					tot = math.MaxInt
				} else {
					tot += cacheCreate
				}
				if cacheRead > math.MaxInt-tot {
					tot = math.MaxInt
				} else {
					tot += cacheRead
				}
				if tot > 0 {
					res.usage = proxyUpstreamUsage{
						PromptTokens:        tot,
						CachedTokens:        cacheRead,
						CacheCreationTokens: cacheCreate,
					}
					res.usageFinal = true
				}
			}
			return res
		},
	}
}

// RFC 9110 §7.6.1 hop-by-hop headers that a proxy must never forward.
var staticHopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Proxy-Connection":    true,
	"Te":                  true,
	"Trailer":             true,
	"Trailers":            true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func connectionHeaderTokens(h http.Header) map[string]bool {
	var tokens map[string]bool
	for _, val := range h.Values("Connection") {
		for _, part := range strings.Split(val, ",") {
			if name := strings.TrimSpace(part); name != "" {
				if tokens == nil {
					tokens = make(map[string]bool)
				}
				tokens[http.CanonicalHeaderKey(name)] = true
			}
		}
	}
	return tokens
}

func isHopByHopHeader(canonicalKey string, connTokens map[string]bool) bool {
	return staticHopByHopHeaders[canonicalKey] || connTokens[canonicalKey]
}

func isBabelControlHeader(key string) bool {
	lower := strings.ToLower(key)
	return strings.HasPrefix(lower, "x-babel-") || lower == "x-upstream-baseurl"
}

// copyProxyRequestHeaders implements blacklist-based transparent forwarding:
// client headers (OpenAI-Organization, OpenAI-Beta, User-Agent, Accept,
// traceparent, custom routing headers, etc.) are preserved while hop-by-hop
// headers, framing/encoding headers, local browser Origin/Sec-Fetch-* headers,
// and Babel control headers are stripped.
func copyProxyRequestHeaders(dst, src http.Header) {
	connTokens := connectionHeaderTokens(src)
	for k, vals := range src {
		ck := http.CanonicalHeaderKey(k)
		if isHopByHopHeader(ck, connTokens) || isBabelControlHeader(ck) {
			continue
		}
		if ck == "Host" || ck == "Content-Length" || ck == "Accept-Encoding" || ck == "Origin" || ck == "Cookie" || strings.HasPrefix(ck, "Sec-Fetch-") {
			continue
		}
		for _, v := range vals {
			dst.Add(ck, v)
		}
	}
}

// copyProxyResponseHeaders forwards upstream response headers while stripping
// hop-by-hop headers, Content-Length, browser cookie/CORS directives, and any
// upstream-supplied X-Babel-* diagnostic headers.
func copyProxyResponseHeaders(dst, src http.Header) {
	connTokens := connectionHeaderTokens(src)
	for k, vals := range src {
		ck := http.CanonicalHeaderKey(k)
		if isHopByHopHeader(ck, connTokens) || ck == "Content-Length" || ck == "Set-Cookie" {
			continue
		}
		lower := strings.ToLower(ck)
		if strings.HasPrefix(lower, "x-babel-") || strings.HasPrefix(lower, "access-control-") {
			continue
		}
		for _, v := range vals {
			dst.Add(ck, v)
		}
	}
}

// mergeRequestQuery preserves any query parameters configured on targetURL and
// appends query parameters from the incoming proxy request (e.g. Azure api-version).
func mergeRequestQuery(targetURL, rawQuery string) string {
	if rawQuery == "" {
		return targetURL
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return targetURL
	}
	if u.RawQuery == "" {
		u.RawQuery = rawQuery
	} else {
		u.RawQuery = u.RawQuery + "&" + rawQuery
	}
	return u.String()
}

func writeProxyError(w http.ResponseWriter, protocol string, status int, errType, message string) {
	if errType == "" {
		switch status {
		case http.StatusUnauthorized:
			errType = "authentication_error"
		case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType:
			errType = "invalid_request_error"
		default:
			errType = "api_error"
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	message = redactURLQuerySecret(message)
	if protocol == "anthropic" {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    errType,
				"message": message,
			},
		})
		return
	}
	if protocol == "gemini" {
		statusStr := "INTERNAL"
		switch status {
		case http.StatusUnauthorized:
			statusStr = "UNAUTHENTICATED"
		case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType:
			statusStr = "INVALID_ARGUMENT"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": message,
				"status":  statusStr,
			},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    strconv.Itoa(status),
		},
	})
}

func isEventStreamResponse(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	return strings.Contains(ct, "text/event-stream")
}

// proxyMaxBodyLimit returns the max inbound body size allowed on /v1/* routes.
// Defaults to maxLocalJSONBodyBytes (8 MiB) to preserve the local boundary unless
// explicitly raised via BABEL_PROXY_MAX_BODY_BYTES for large multimodal payloads.
func proxyMaxBodyLimit() int64 {
	raw := strings.TrimSpace(os.Getenv("BABEL_PROXY_MAX_BODY_BYTES"))
	if raw == "" {
		return maxLocalJSONBodyBytes
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return n
	}
	return maxLocalJSONBodyBytes
}

// proxyMaxCompileBodyLimit caps how large a request body Babel will buffer and
// JSON-parse for compression; larger bodies (within proxyMaxBodyLimit) stream
// straight through to upstream untouched.
func proxyMaxCompileBodyLimit() int64 {
	raw := strings.TrimSpace(os.Getenv("BABEL_PROXY_MAX_COMPILE_BYTES"))
	if raw == "" {
		return maxLocalJSONBodyBytes
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return n
	}
	return maxLocalJSONBodyBytes
}

func normalizePortNumber(port string) string {
	n, err := strconv.Atoi(strings.TrimSpace(port))
	if err != nil || n < 1 || n > 65535 {
		return ""
	}
	return strconv.Itoa(n)
}

func normalizeSelfTargetAuthority(rawHost, rawPort string) (netip.Addr, string, bool) {
	host := strings.ToLower(strings.TrimSpace(rawHost))
	if host == "" {
		return netip.Addr{}, "", false
	}
	var addr netip.Addr
	if strings.EqualFold(host, "localhost") {
		addr = netip.MustParseAddr("127.0.0.1")
	} else if parsed, ok := parseOutboundIP(host); ok {
		addr = parsed.WithZone("").Unmap()
	} else {
		return netip.Addr{}, "", false
	}
	port := normalizePortNumber(rawPort)
	if port == "" {
		return netip.Addr{}, "", false
	}
	return addr, port, true
}

func isProxySelfTarget(r *http.Request, targetURL string) bool {
	if r == nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	targetPort := u.Port()
	if targetPort == "" {
		if strings.EqualFold(u.Scheme, "https") {
			targetPort = "443"
		} else {
			targetPort = "80"
		}
	}
	targetIP, normTargetPort, ok := normalizeSelfTargetAuthority(u.Hostname(), targetPort)
	if !ok {
		return false
	}
	// 1. Check bound server listener address and actual TCP connection address (immune to Host alias/zero-padding).
	matchListenerAddr := func(raw string) bool {
		if raw == "" {
			return false
		}
		lHost, lPort, splitErr := net.SplitHostPort(raw)
		if splitErr != nil {
			return false
		}
		lIP, normLPort, lOK := normalizeSelfTargetAuthority(lHost, lPort)
		if !lOK || normTargetPort != normLPort {
			return false
		}
		if lIP.IsUnspecified() {
			return targetIP.IsLoopback() || targetIP == lIP || isLocalInterfaceIP(targetIP)
		}
		return targetIP == lIP
	}
	if listenAddr, ok := r.Context().Value(serverListenAddrCtxKey).(string); ok && matchListenerAddr(listenAddr) {
		return true
	}
	if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && localAddr != nil && matchListenerAddr(localAddr.String()) {
		return true
	}
	// 2. Fallback to incoming request Host header (covers httptest/unit tests without LocalAddrContextKey).
	if strings.TrimSpace(r.Host) == "" {
		return false
	}
	reqHost, reqPort, ok := localRequestAuthority(r.Host)
	if !ok {
		return false
	}
	if r.TLS != nil {
		if _, _, splitErr := net.SplitHostPort(r.Host); splitErr != nil {
			reqPort = "443"
		}
	}
	reqIP, normReqPort, ok := normalizeSelfTargetAuthority(reqHost, reqPort)
	if !ok {
		return false
	}
	return targetIP == reqIP && normTargetPort == normReqPort
}

// buildV1PassthroughURL maps an arbitrary /v1/... request path onto upstreamBase
// without duplicating /v1 or appending onto a configured chat/messages endpoint.
func buildV1PassthroughURL(upstreamBase, reqPath, rawQuery string) (string, error) {
	return protocol.BuildV1PassthroughURL(upstreamBase, reqPath, rawQuery)
}

// hasEffectiveRequestHeader returns true when name is non-empty AND will not be
// stripped as a hop-by-hop header nominated in the incoming Connection header.
func hasEffectiveRequestHeader(h http.Header, name string) bool {
	if strings.TrimSpace(h.Get(name)) == "" {
		return false
	}
	connTokens := connectionHeaderTokens(h)
	return !isHopByHopHeader(http.CanonicalHeaderKey(name), connTokens)
}

func copyProxyRequestHeadersForProtocol(dst, src http.Header, protocol string) {
	copyProxyRequestHeaders(dst, src)
	switch protocol {
	case "openai":
		dst.Del("X-Api-Key")
		dst.Del("X-Goog-Api-Key")
	case "anthropic":
		dst.Del("Api-Key")
		dst.Del("X-Goog-Api-Key")
	case "gemini":
		dst.Del("Api-Key")
		dst.Del("X-Api-Key")
	}
}

func proxyForwardContext(r *http.Request) context.Context {
	ctx := r.Context()
	if listenAddr, ok := ctx.Value(serverListenAddrCtxKey).(string); ok && strings.TrimSpace(listenAddr) != "" {
		return withProxyLocalAddr(ctx, listenAddr)
	}
	if la, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
		return withProxyLocalAddr(ctx, la.String())
	}
	return ctx
}

func inferOpenAIBaseFromCompilerURL(raw string) string {
	resolved := stripAuthQueryParams(compilerRequestURL(raw))
	u, err := url.Parse(resolved)
	if err != nil || u.Host == "" {
		return ""
	}
	lowerPath := strings.ToLower(strings.TrimRight(u.Path, "/"))
	if strings.HasSuffix(lowerPath, "/v1/chat/completions") {
		u.Path = u.Path[:len(strings.TrimRight(u.Path, "/"))-len("/chat/completions")]
		u.RawPath = ""
		return u.String()
	}
	return ""
}

func streamPassthroughRequest(w http.ResponseWriter, r *http.Request, protocol, targetURL string, extraHeaders func(http.Header)) {
	streamPassthroughRequestWithStatus(w, r, protocol, targetURL, "passthrough", extraHeaders)
}

func streamPassthroughRequestWithStatus(w http.ResponseWriter, r *http.Request, protocol, targetURL, babelStatus string, extraHeaders func(http.Header)) {
	streamPassthroughBodyWithStatus(w, r, protocol, targetURL, babelStatus, r.Body, r.ContentLength, extraHeaders)
}

func proxyStreamWriteTimeout() time.Duration {
	if raw, ok := os.LookupEnv("BABEL_PROXY_STREAM_WRITE_TIMEOUT"); ok {
		trimmed := strings.TrimSpace(raw)
		if v, err := time.ParseDuration(trimmed); err == nil && v > 0 {
			return v
		}
	}
	return 30 * time.Second
}

type proxyDeadlineWriter struct {
	w                 http.ResponseWriter
	rc                *http.ResponseController
	timeout           time.Duration
	refreshEvery      time.Duration
	lastDeadlineSet   time.Time
	deadlineSupported bool
}

func newProxyDeadlineWriter(w http.ResponseWriter, timeout time.Duration) *proxyDeadlineWriter {
	return &proxyDeadlineWriter{
		w:                 w,
		rc:                http.NewResponseController(w),
		timeout:           timeout,
		refreshEvery:      timeout / 4,
		deadlineSupported: timeout > 0,
	}
}

func configureProxyUpstreamAcceptEncoding(dst, src http.Header, isStream bool) {
	if isStream ||
		strings.Contains(strings.ToLower(src.Get("Accept")), "text/event-stream") ||
		strings.EqualFold(strings.TrimSpace(src.Get("Accept-Encoding")), "identity") {
		// Prevent Go's http.Transport from injecting "Accept-Encoding: gzip" on SSE
		// or explicit identity requests, which causes reverse proxies to gzip-buffer
		// real-time streaming chunks and trigger downstream read timeouts.
		dst.Set("Accept-Encoding", "identity")
	}
}

func (pw *proxyDeadlineWriter) Clear() {
	if !pw.deadlineSupported || pw.lastDeadlineSet.IsZero() {
		return
	}
	_ = pw.rc.SetWriteDeadline(time.Time{})
	pw.lastDeadlineSet = time.Time{}
}

func (pw *proxyDeadlineWriter) ensureDeadline() error {
	if !pw.deadlineSupported {
		return nil
	}
	now := time.Now()
	if !pw.lastDeadlineSet.IsZero() && pw.refreshEvery > 0 && now.Sub(pw.lastDeadlineSet) < pw.refreshEvery {
		return nil
	}
	if err := pw.rc.SetWriteDeadline(now.Add(pw.timeout)); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			pw.deadlineSupported = false
			return nil
		}
		return err
	}
	pw.lastDeadlineSet = now
	return nil
}

func (pw *proxyDeadlineWriter) WriteAndFlush(chunk []byte) error {
	if err := pw.ensureDeadline(); err != nil {
		return err
	}
	if len(chunk) > 0 {
		if _, err := pw.w.Write(chunk); err != nil {
			return err
		}
	}
	if err := pw.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// writeAndFlushProxyChunk applies a downstream write deadline and uses
// http.ResponseController.Flush so stalled or disconnected clients immediately
// abort forwarding and close the upstream response body.
func writeAndFlushProxyChunk(w http.ResponseWriter, chunk []byte, writeTimeout time.Duration) error {
	pw := newProxyDeadlineWriter(w, writeTimeout)
	defer pw.Clear()
	return pw.WriteAndFlush(chunk)
}

// copyProxyBodyWithWriteDeadline streams a non-SSE upstream response body to the
// downstream client with an amortized write deadline so slow or stalled clients
// cannot pin handler goroutines indefinitely without calling SetWriteDeadline on every chunk.
func copyProxyBodyWithWriteDeadline(w http.ResponseWriter, src io.Reader, capture io.Writer, writeTimeout time.Duration) error {
	pw := newProxyDeadlineWriter(w, writeTimeout)
	defer pw.Clear()
	bufPtr := proxyStreamBufPool.Get().(*[]byte)
	defer putProxyStreamBuf(bufPtr)
	buf := *bufPtr
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if err := pw.ensureDeadline(); err != nil {
				return err
			}
			if _, writeErr := w.Write(chunk); writeErr != nil {
				return writeErr
			}
			if capture != nil {
				_, _ = capture.Write(chunk)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func isBodylessPassthroughRequest(r *http.Request, body io.Reader, contentLength int64) bool {
	if body == nil || body == http.NoBody {
		return true
	}
	if r == nil || contentLength != 0 || len(r.TransferEncoding) > 0 {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isJSONProxyRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return ct == "" || strings.Contains(ct, "json")
}

func isJSONValueBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ',', '}', ']':
		return true
	default:
		return false
	}
}

// isJSONStreamPrefix scans a JSON object prefix at depth 1 for a top-level
// `"stream": true` boolean field without requiring a complete JSON document.
func isJSONStreamPrefix(data []byte) bool {
	i := 0
	n := len(data)
	skipWS := func() {
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
	}
	skipWS()
	if i >= n || data[i] != '{' {
		return false
	}
	depth := 0
	expectKey := false
	for i < n {
		c := data[i]
		switch c {
		case '"':
			start := i + 1
			i++
			escaped := false
			for i < n {
				b := data[i]
				if escaped {
					escaped = false
					i++
					continue
				}
				if b == '\\' {
					escaped = true
					i++
					continue
				}
				if b == '"' {
					break
				}
				i++
			}
			if i >= n {
				return false
			}
			rawKey := data[start:i]
			i++ // consume closing quote
			if depth == 1 && expectKey {
				expectKey = false
				skipWS()
				if i < n && data[i] == ':' {
					i++
					if bytes.Equal(rawKey, []byte("stream")) {
						skipWS()
						if i+4 <= n && bytes.Equal(data[i:i+4], []byte("true")) {
							if i+4 == n || isJSONValueBoundary(data[i+4]) {
								return true
							}
						}
						if i+5 <= n && bytes.Equal(data[i:i+5], []byte("false")) {
							if i+5 == n || isJSONValueBoundary(data[i+5]) {
								return false
							}
						}
					}
				}
			}
		case '{', '[':
			depth++
			expectKey = c == '{' && depth == 1
			i++
		case '}', ']':
			depth--
			expectKey = false
			i++
			if depth <= 0 {
				return false
			}
		case ',':
			if depth == 1 {
				expectKey = true
			}
			i++
		default:
			i++
		}
	}
	return false
}

type errReader struct {
	err error
}

func (e *errReader) Read([]byte) (int, error) {
	return 0, e.err
}

func isStreamingProxyRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") {
		return true
	}
	return r.URL != nil && isGeminiStreamGeneratePath(r.URL.Path)
}

func streamPassthroughBodyWithStatus(w http.ResponseWriter, r *http.Request, protocol, targetURL, babelStatus string, body io.Reader, contentLength int64, extraHeaders func(http.Header)) int {
	status, _ := streamPassthroughBodyWithOutcome(w, r, protocol, targetURL, babelStatus, body, contentLength, extraHeaders)
	return status
}

func streamPassthroughBodyWithOutcome(w http.ResponseWriter, r *http.Request, protocol, targetURL, babelStatus string, body io.Reader, contentLength int64, extraHeaders func(http.Header)) (int, int64) {
	return streamPassthroughBodyWithPrefixAndOutcome(w, r, protocol, targetURL, babelStatus, body, nil, contentLength, extraHeaders)
}

func streamPassthroughBodyWithPrefixAndOutcome(w http.ResponseWriter, r *http.Request, protocol, targetURL, babelStatus string, body io.Reader, preReadPrefix []byte, contentLength int64, extraHeaders func(http.Header)) (int, int64) {
	reqBody := body
	if isBodylessPassthroughRequest(r, body, contentLength) {
		reqBody = nil
	}
	isStream := isStreamingProxyRequest(r)
	if !isStream && len(preReadPrefix) > 0 && isJSONProxyRequest(r) {
		isStream = isJSONStreamPrefix(preReadPrefix)
	}
	if !isStream && reqBody != nil && len(preReadPrefix) == 0 && isJSONProxyRequest(r) {
		const maxStreamPeekBytes = 8192
		peeked, peekErr := io.ReadAll(io.LimitReader(reqBody, maxStreamPeekBytes))
		if peekErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(peekErr, &maxErr) {
				writeProxyError(w, protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
				return http.StatusRequestEntityTooLarge, maxErr.Limit
			}
			reqBody = io.MultiReader(bytes.NewReader(peeked), &errReader{err: peekErr})
		} else {
			isStream = isJSONStreamPrefix(peeked)
			if len(peeked) > 0 {
				reqBody = io.MultiReader(bytes.NewReader(peeked), reqBody)
			}
		}
	}
	proxyReq, err := http.NewRequestWithContext(proxyForwardContext(r), r.Method, targetURL, reqBody)
	if err != nil {
		writeProxyError(w, protocol, http.StatusInternalServerError, "api_error", err.Error())
		return http.StatusInternalServerError, 0
	}
	if reqBody != nil && contentLength >= 0 {
		proxyReq.ContentLength = contentLength
	}
	copyProxyRequestHeadersForProtocol(proxyReq.Header, r.Header, protocol)
	configureProxyUpstreamAcceptEncoding(proxyReq.Header, r.Header, isStream)
	if extraHeaders != nil {
		extraHeaders(proxyReq.Header)
	}

	resp, err := newProxyForwardHTTPClient().Do(proxyReq)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProxyError(w, protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
			return http.StatusRequestEntityTooLarge, maxErr.Limit
		}
		proxyMetrics.upstreamErrorTotal.Add(1)
		setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
		writeProxyError(w, protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("上游转发失败: %s", sanitizeOutboundError(err).Error()))
		return http.StatusBadGateway, 0
	}
	respBody := wrapIdleTimeoutBody(resp.Body, proxyStreamIdleTimeout())
	defer respBody.Close()
	if rejectProxyRedirectForProtocol(w, protocol, resp) {
		proxyMetrics.upstreamErrorTotal.Add(1)
		return http.StatusBadGateway, 0
	}

	effectiveStatus := babelStatus
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		proxyMetrics.upstreamErrorTotal.Add(1)
		effectiveStatus = "upstream_error"
	}

	copyProxyResponseHeaders(w.Header(), resp.Header)
	setDiagnosticHeader(w.Header(), "X-Babel-Status", effectiveStatus)
	w.WriteHeader(resp.StatusCode)

	if isEventStreamResponse(resp) || (isStream && resp.StatusCode >= 200 && resp.StatusCode < 300) {
		pw := newProxyDeadlineWriter(w, proxyStreamWriteTimeout())
		defer pw.Clear()
		if err := pw.WriteAndFlush(nil); err != nil {
			return resp.StatusCode, 0
		}
		bufPtr := proxyStreamBufPool.Get().(*[]byte)
		defer putProxyStreamBuf(bufPtr)
		buf := *bufPtr
		for {
			n, readErr := respBody.Read(buf)
			if n > 0 {
				if writeErr := pw.WriteAndFlush(buf[:n]); writeErr != nil {
					return resp.StatusCode, 0
				}
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) && r.Context().Err() == nil {
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						proxyMetrics.upstreamErrorTotal.Add(1)
					}
					panic(http.ErrAbortHandler)
				}
				return resp.StatusCode, 0
			}
		}
	}

	if copyErr := copyProxyBodyWithWriteDeadline(w, respBody, nil, proxyStreamWriteTimeout()); copyErr != nil && r.Context().Err() == nil {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			proxyMetrics.upstreamErrorTotal.Add(1)
		}
		panic(http.ErrAbortHandler)
	}
	return resp.StatusCode, 0
}

// v1PassthroughProxyHandler transparently forwards non-compressed /v1/* endpoints
// (e.g. GET /v1/models, POST /v1/responses, POST /v1/messages/count_tokens,
// POST /v1/embeddings) so standard LLM SDKs and IDEs work out of the box.
const proxyQuickstartDocHint = "接入指南: docs/usage/proxy-quickstart.md"

func missingOpenAIUpstreamMessage(profName string) string {
	name := firstNonEmpty(strings.TrimSpace(profName), "default")
	return fmt.Sprintf("Babel 透明代理未配置 OpenAI 上游（upstream_openai / upstream_url），不知道把请求转发到哪里。修复：在 Web「设置」页填写「OpenAI 上游」（官方为 https://api.openai.com/v1），或运行 babel -profile %s -upstream-openai https://api.openai.com/v1 -save-config 后重启；也可在请求头携带 X-Upstream-BaseURL。%s", name, proxyQuickstartDocHint)
}

func missingAnthropicUpstreamMessage(profName string) string {
	name := firstNonEmpty(strings.TrimSpace(profName), "default")
	return fmt.Sprintf("Babel 透明代理未配置 Anthropic 上游（upstream_anthropic / upstream_url），不知道把请求转发到哪里。修复：在 Web「设置」页填写「Anthropic 上游」（官方为 https://api.anthropic.com），或运行 babel -profile %s -upstream-anthropic https://api.anthropic.com -save-config 后重启；也可用 babel wrap -- claude 自动配置。也可在请求头携带 X-Upstream-BaseURL。%s", name, proxyQuickstartDocHint)
}

func v1PassthroughProxyHandler(w http.ResponseWriter, r *http.Request) {
	switch strings.TrimRight(r.URL.Path, "/") {
	case "/v1/chat/completions":
		openAIProxyHandler(w, r)
		return
	case "/v1/responses":
		openAIResponsesProxyHandler(w, r)
		return
	case "/v1/messages":
		anthropicProxyHandler(w, r)
		return
	}
	proxyMetrics.requestsTotal.Add(1)
	protocol := "openai"
	if strings.HasPrefix(r.URL.Path, "/v1/messages") || hasEffectiveRequestHeader(r.Header, "x-api-key") || hasEffectiveRequestHeader(r.Header, "anthropic-version") {
		protocol = "anthropic"
	}
	if err := rejectDisallowedLANUpstreamHeader(r); err != nil {
		writeProxyError(w, protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	hasAuth := false
	if protocol == "anthropic" {
		hasAuth = hasEffectiveRequestHeader(r.Header, "x-api-key") || hasEffectiveRequestHeader(r.Header, "Authorization")
	} else {
		hasAuth = hasEffectiveRequestHeader(r.Header, "Authorization") || hasEffectiveRequestHeader(r.Header, "api-key")
	}
	if !hasAuth {
		writeProxyError(w, protocol, http.StatusUnauthorized, "authentication_error", "代理请求必须携带最终服务的认证头（Authorization / x-api-key / api-key）；不会使用已保存的编译密钥")
		return
	}

	cfg := loadConfigHot()
	p, err := resolveProxyProfile(r, cfg)
	if err != nil {
		writeProxyError(w, protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	upstreamBase := resolveUpstreamBase(r, protocol, p)
	if upstreamBase == "" {
		msg := missingOpenAIUpstreamMessage(p.Name)
		if protocol == "anthropic" {
			msg = missingAnthropicUpstreamMessage(p.Name)
		}
		writeProxyError(w, protocol, http.StatusBadRequest, "invalid_request_error", msg)
		return
	}

	targetURL, err := buildV1PassthroughURL(upstreamBase, r.URL.Path, stripAuthRawQuery(r.URL.RawQuery))
	if err != nil {
		writeProxyError(w, protocol, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("上游地址无效: %v", err))
		return
	}
	if err := validateOutboundURL(targetURL); err != nil {
		writeProxyError(w, protocol, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("上游地址无效: %v", err))
		return
	}
	if isProxySelfTarget(r, targetURL) {
		writeProxyError(w, protocol, http.StatusLoopDetected, "invalid_request_error", "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
		return
	}

	var extra func(http.Header)
	if protocol == "anthropic" {
		extra = func(h http.Header) {
			if h.Get("anthropic-version") == "" {
				h.Set("anthropic-version", "2023-06-01")
			}
		}
	}
	reqStartedAt := time.Now()
	proxyMetrics.passthroughTotal.Add(1)
	status, clientOversizeLimit := streamPassthroughBodyWithOutcome(w, r, protocol, targetURL, "passthrough", r.Body, r.ContentLength, extra)
	if clientOversizeLimit > 0 {
		emitProxyTerminalLog(protocol, "oversize", 0, 0, 0, 0, status, time.Since(reqStartedAt).Milliseconds())
	} else if status < 200 || status >= 300 {
		emitProxyTerminalLog(protocol, "upstream_error", 0, 0, 0, 0, status, time.Since(reqStartedAt).Milliseconds())
	}
}
