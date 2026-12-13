package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

type usageRoleKey struct{}
type requestUsageKey struct{}
type modelCallMetaKey struct{}

const (
	usageRoleCompiler  = "compiler"
	usageRoleValidator = "validator"
	usageRoleReader    = "reader"

	modelCallOriginLiveProxy       = "live_proxy"
	modelCallOriginDryRun          = "dry_run"
	modelCallOriginManualWorkbench = "manual_workbench"
)

type modelCallContextMeta struct {
	origin         string
	requestID      string
	jobID          string
	purpose        telemetry.ModelCallPurpose
	primaryProfile *Profile
}

func modelCallMetaFromContext(ctx context.Context) modelCallContextMeta {
	if ctx == nil {
		return modelCallContextMeta{}
	}
	if m, ok := ctx.Value(modelCallMetaKey{}).(modelCallContextMeta); ok {
		return m
	}
	return modelCallContextMeta{}
}

func withModelCallOrigin(ctx context.Context, origin, requestID, jobID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m := modelCallMetaFromContext(ctx)
	m.origin = origin
	if requestID != "" {
		m.requestID = requestID
	}
	if jobID != "" {
		m.jobID = jobID
	}
	return context.WithValue(ctx, modelCallMetaKey{}, m)
}

func withModelCallPurpose(ctx context.Context, purpose telemetry.ModelCallPurpose) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m := modelCallMetaFromContext(ctx)
	m.purpose = purpose
	return context.WithValue(ctx, modelCallMetaKey{}, m)
}

func withPrimaryProfile(ctx context.Context, p Profile) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m := modelCallMetaFromContext(ctx)
	pCopy := p
	m.primaryProfile = &pCopy
	return context.WithValue(ctx, modelCallMetaKey{}, m)
}

// requestUsageTracker accumulates exact per-request compiler/validator LLM token usage,
// actual per-call USD costs, and real measured stage observations across all blocks/chunks.
type requestUsageTracker struct {
	compilerIn         atomic.Int64
	compilerOut        atomic.Int64
	validatorIn        atomic.Int64
	validatorOut       atomic.Int64
	usedLocal          atomic.Bool
	usedCache          atomic.Bool
	valRejected        atomic.Bool
	localSaved         atomic.Int64
	modelCallsRecorded atomic.Bool

	mu                    sync.Mutex
	compilerCostUSD       float64
	validatorCostUSD      float64
	localCompressExecuted bool
	localCompressDur      time.Duration
	localCompressMethods  []string
	cacheLookupExecuted   bool
	cacheLookupDur        time.Duration
	cacheValidationMethod string
	llmCompileExecuted    bool
	llmCompileDur         time.Duration
	llmFallbackUsed       bool
	llmModels             []string
	validationExecuted    bool
	validationReused      bool
	validationDur         time.Duration
	validationMethod      string
	validationStatus      string
	validationIssues      []string
	blockReasons          []telemetry.BlockReason
	primaryFallbackCode   telemetry.ReasonCode
	primaryFallbackStrat  string
	primaryFallbackReason string
}

type stageObservationsSnapshot struct {
	localCompressExecuted bool
	localCompressDur      time.Duration
	localCompressMethods  []string
	cacheLookupExecuted   bool
	cacheLookupDur        time.Duration
	cacheValidationMethod string
	llmCompileExecuted    bool
	llmCompileDur         time.Duration
	llmFallbackUsed       bool
	llmModels             []string
	validationExecuted    bool
	validationReused      bool
	validationDur         time.Duration
	validationMethod      string
	validationStatus      string
	validationIssues      []string
	compilerCostUSD       float64
	validatorCostUSD      float64
	blockReasons          []telemetry.BlockReason
	primaryFallbackCode   telemetry.ReasonCode
	primaryFallbackStrat  string
	primaryFallbackReason string
}

func appendUniqueStr(dst []string, v string) []string {
	if v == "" {
		return dst
	}
	for _, existing := range dst {
		if existing == v {
			return dst
		}
	}
	return append(dst, v)
}

func (tr *requestUsageTracker) snapshotObservations() stageObservationsSnapshot {
	if tr == nil {
		return stageObservationsSnapshot{}
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return stageObservationsSnapshot{
		localCompressExecuted: tr.localCompressExecuted,
		localCompressDur:      tr.localCompressDur,
		localCompressMethods:  append([]string(nil), tr.localCompressMethods...),
		cacheLookupExecuted:   tr.cacheLookupExecuted,
		cacheLookupDur:        tr.cacheLookupDur,
		cacheValidationMethod: tr.cacheValidationMethod,
		llmCompileExecuted:    tr.llmCompileExecuted,
		llmCompileDur:         tr.llmCompileDur,
		llmFallbackUsed:       tr.llmFallbackUsed,
		llmModels:             append([]string(nil), tr.llmModels...),
		validationExecuted:    tr.validationExecuted,
		validationReused:      tr.validationReused,
		validationDur:         tr.validationDur,
		validationMethod:      tr.validationMethod,
		validationStatus:      tr.validationStatus,
		validationIssues:      append([]string(nil), tr.validationIssues...),
		compilerCostUSD:       tr.compilerCostUSD,
		validatorCostUSD:      tr.validatorCostUSD,
		blockReasons:          append([]telemetry.BlockReason(nil), tr.blockReasons...),
		primaryFallbackCode:   tr.primaryFallbackCode,
		primaryFallbackStrat:  tr.primaryFallbackStrat,
		primaryFallbackReason: tr.primaryFallbackReason,
	}
}

func blockReasonPriority(code telemetry.ReasonCode) int {
	switch code {
	case telemetry.ReasonValidationFailedFallback:
		return 90
	case telemetry.ReasonBudgetTimeout:
		return 85
	case telemetry.ReasonCircuitOpen:
		return 80
	case telemetry.ReasonFirstSeenWarmup:
		return 75
	case telemetry.ReasonCompilerUnconfigured:
		return 70
	case telemetry.ReasonUpstreamCachePrefixGuard:
		return 65
	case telemetry.ReasonCandidateLongerOrLowGain:
		return 60
	case telemetry.ReasonNonProseSkipped:
		return 50
	case telemetry.ReasonTooShort:
		return 40
	case telemetry.ReasonPassthroughPolicy:
		return 10
	default:
		return 0
	}
}

func recordRequestBlockReason(ctx context.Context, role, strategy string, code telemetry.ReasonCode, reason, validationMethod string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil || code == "" {
		return
	}
	label, _ := telemetry.ReasonMeta(code)
	tr.mu.Lock()
	tr.blockReasons = append(tr.blockReasons, telemetry.BlockReason{
		Role:             role,
		Strategy:         strategy,
		ReasonCode:       code,
		ReasonLabel:      label,
		ValidationMethod: validationMethod,
	})
	if telemetry.IsNotCompressedReason(code) && blockReasonPriority(code) > blockReasonPriority(tr.primaryFallbackCode) {
		tr.primaryFallbackCode = code
		tr.primaryFallbackStrat = strategy
		tr.primaryFallbackReason = reason
	}
	tr.mu.Unlock()
}

type proxyProbeCaptureKey struct{}

type proxyProbeCapture struct {
	mu             sync.Mutex
	completed      bool
	event          telemetry.RequestCompleted
	decision       string
	compilerCalled bool
	upstreamURL    string
}

func withProxyProbeCapture(ctx context.Context, cap *proxyProbeCapture) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, proxyProbeCaptureKey{}, cap)
}

func proxyProbeCaptureFromContext(ctx context.Context) *proxyProbeCapture {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(proxyProbeCaptureKey{}).(*proxyProbeCapture)
	return c
}

func requestTrackerFromContext(ctx context.Context) *requestUsageTracker {
	if ctx == nil {
		return nil
	}
	tr, _ := ctx.Value(requestUsageKey{}).(*requestUsageTracker)
	return tr
}

func recordRequestLocalFast(ctx context.Context, saved int) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.usedLocal.Store(true)
		if saved > 0 {
			tr.localSaved.Add(int64(saved))
		}
	}
}

func recordRequestLocalCompressObservation(ctx context.Context, d time.Duration, method string, saved int, guardsPassed bool, guardsDur time.Duration) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	if saved > 0 {
		tr.usedLocal.Store(true)
	}
	tr.mu.Lock()
	tr.localCompressExecuted = true
	tr.localCompressDur += d
	if method != "" {
		tr.localCompressMethods = appendUniqueStr(tr.localCompressMethods, method)
	}
	if guardsPassed && !tr.validationExecuted {
		tr.validationExecuted = true
		tr.validationDur += guardsDur
		if tr.validationMethod == "" {
			tr.validationMethod = "local_guards"
		}
		if tr.validationStatus == "" {
			tr.validationStatus = "passed"
		}
	}
	tr.mu.Unlock()
}

func recordRequestCacheLookupObservation(ctx context.Context, d time.Duration, hit bool, validationMethod string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	if hit {
		tr.usedCache.Store(true)
	}
	tr.mu.Lock()
	tr.cacheLookupExecuted = true
	tr.cacheLookupDur += d
	if hit {
		tr.validationReused = true
		if validationMethod != "" {
			tr.cacheValidationMethod = validationMethod
		}
	}
	tr.mu.Unlock()
}

func recordRequestLLMCompileObservation(ctx context.Context, d time.Duration, fallback bool, model string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	tr.mu.Lock()
	tr.llmCompileExecuted = true
	tr.llmCompileDur += d
	if fallback {
		tr.llmFallbackUsed = true
	}
	tr.llmModels = appendUniqueStr(tr.llmModels, model)
	tr.mu.Unlock()
}

func recordRequestValidationObservation(ctx context.Context, method, status string, d time.Duration, issues []string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	if status == "failed" {
		tr.valRejected.Store(true)
	}
	tr.mu.Lock()
	tr.validationExecuted = true
	tr.validationDur += d
	// Prefer stronger validation methods (blind_validation > compare_llm > local_guards).
	if method == "blind_validation" || (method == "compare_llm" && tr.validationMethod != "blind_validation") || tr.validationMethod == "" {
		tr.validationMethod = method
	}
	if status == "failed" || tr.validationStatus != "failed" {
		tr.validationStatus = status
	}
	if len(issues) > 0 {
		tr.validationIssues = append(tr.validationIssues, issues...)
	}
	tr.mu.Unlock()
}

func recordRequestValidationReused(ctx context.Context, cachedMethod string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	tr.mu.Lock()
	tr.validationReused = true
	if cachedMethod != "" && tr.cacheValidationMethod == "" {
		tr.cacheValidationMethod = cachedMethod
	}
	tr.mu.Unlock()
}

func recordRequestCacheHit(ctx context.Context) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.usedCache.Store(true)
	}
}

func recordRequestValRejected(ctx context.Context) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.valRejected.Store(true)
	}
}

func withUsageRole(ctx context.Context, role string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, usageRoleKey{}, role)
}

func withRequestUsageTracker(ctx context.Context, tracker *requestUsageTracker) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if tracker == nil {
		return ctx
	}
	return context.WithValue(ctx, requestUsageKey{}, tracker)
}

var modelCallSeq atomic.Uint64

func lookupProfileModelRate(rates *ModelRateMap, proto, model string) (ModelRate, bool) {
	if rates == nil || len(*rates) == 0 || strings.TrimSpace(model) == "" {
		return ModelRate{}, false
	}
	normModel := strings.ToLower(strings.TrimSpace(model))
	normProto := strings.ToLower(strings.TrimSpace(proto))
	if normProto != "" {
		prefixed := normProto + ":" + normModel
		for k, v := range *rates {
			if strings.ToLower(strings.TrimSpace(k)) == prefixed {
				return v, true
			}
		}
	}
	for k, v := range *rates {
		if strings.ToLower(strings.TrimSpace(k)) == normModel {
			return v, true
		}
	}
	return ModelRate{}, false
}

// resolveModelCallPricing resolves the exact USD pricing snapshot for an actual called profile & model
// (primary, fallback, reader, or auditor independently), falling back to model table or primary profile estimate.
func resolveModelCallPricing(called Profile, primary *Profile) (telemetry.PricingSnapshot, string) {
	eff := effectiveCompilerProfile(called)
	model := strings.TrimSpace(eff.Model)

	// 1. Explicit per-model rate map on the called profile (or primary profile if linked).
	if r, ok := lookupProfileModelRate(called.ModelRates, "", model); ok {
		return telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  r.InputUSDPer1M,
			CompilerOutputUSDPer1M: r.OutputUSDPer1M,
			CacheReadDiscount:      r.CacheReadDiscount,
			Configured:             true,
		}, telemetry.PricingBasisModelSnapshot
	}
	if primary != nil {
		if r, ok := lookupProfileModelRate(primary.ModelRates, "", model); ok {
			return telemetry.PricingSnapshot{
				CompilerInputUSDPer1M:  r.InputUSDPer1M,
				CompilerOutputUSDPer1M: r.OutputUSDPer1M,
				CacheReadDiscount:      r.CacheReadDiscount,
				Configured:             true,
			}, telemetry.PricingBasisModelSnapshot
		}
	}

	// 2. Explicit compiler pricing configured directly on the called profile.
	if called.CompilerInputUSDPer1M > 0 || called.CompilerOutputUSDPer1M > 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M:  called.ConsumerInputUSDPer1M,
			CompilerInputUSDPer1M:  called.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: called.CompilerOutputUSDPer1M,
			CacheReadDiscount:      called.CacheReadDiscount,
			Configured:             true,
		}, telemetry.PricingBasisModelSnapshot
	}

	// 3. Linked profile (fallback/reader/auditor distinct from primary) without explicit profile rates:
	// try built-in model pricing table first, then fall back to primary profile estimate.
	isLinked := primary != nil && (called.Name != primary.Name || (called.Model != "" && called.Model != primary.Model))
	if isLinked {
		if mp, ok := estimateModelPricing(model); ok {
			return telemetry.PricingSnapshot{
				CompilerInputUSDPer1M:  mp.InputUSDPer1M,
				CompilerOutputUSDPer1M: mp.OutputUSDPer1M,
				CacheReadDiscount:      mp.CacheReadDiscount,
				Configured:             true,
			}, telemetry.PricingBasisModelSnapshot
		}
		if primary.CompilerInputUSDPer1M > 0 || primary.CompilerOutputUSDPer1M > 0 {
			return telemetry.PricingSnapshot{
				CompilerInputUSDPer1M:  primary.CompilerInputUSDPer1M,
				CompilerOutputUSDPer1M: primary.CompilerOutputUSDPer1M,
				CacheReadDiscount:      primary.CacheReadDiscount,
				Configured:             true,
			}, telemetry.PricingBasisProfileEstimate
		}
		return telemetry.PricingSnapshot{}, telemetry.PricingBasisUnknown
	}

	// 4. Primary profile explicitly priced consumer ($>0) with $0 compiler (e.g. local Ollama).
	if called.ConsumerInputUSDPer1M > 0 {
		basis := telemetry.PricingBasisProfileEstimate
		if mp, ok := estimateModelPricing(model); ok && mp.InputUSDPer1M == 0 && mp.OutputUSDPer1M == 0 {
			basis = telemetry.PricingBasisModelSnapshot
		}
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: called.ConsumerInputUSDPer1M,
			CacheReadDiscount:     called.CacheReadDiscount,
			Configured:            true,
		}, basis
	}

	return telemetry.PricingSnapshot{}, telemetry.PricingBasisUnknown
}

// resolveConsumerPricingSnapshot resolves upstream consumer input rate for a proxy request,
// checking protocol+model / model rate maps before falling back to profile default rate estimate.
func resolveConsumerPricingSnapshot(p Profile, proto, upstreamModel string) (telemetry.PricingSnapshot, string) {
	if r, ok := lookupProfileModelRate(p.ModelRates, proto, upstreamModel); ok {
		disc := r.CacheReadDiscount
		if disc == 0 {
			disc = p.CacheReadDiscount
		}
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M:  r.InputUSDPer1M,
			CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
			CacheReadDiscount:      disc,
			Configured:             true,
		}, telemetry.PricingBasisModelSnapshot
	}
	if p.ConsumerInputUSDPer1M > 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M:  p.ConsumerInputUSDPer1M,
			CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
			CacheReadDiscount:      p.CacheReadDiscount,
			Configured:             true,
		}, telemetry.PricingBasisProfileEstimate
	}
	if p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0 {
		if mp, ok := estimateModelPricing(upstreamModel); ok && mp.InputUSDPer1M > 0 {
			disc := p.CacheReadDiscount
			if disc == 0 {
				disc = mp.CacheReadDiscount
			}
			return telemetry.PricingSnapshot{
				ConsumerInputUSDPer1M:  mp.InputUSDPer1M,
				CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
				CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
				CacheReadDiscount:      disc,
				Configured:             true,
			}, telemetry.PricingBasisModelSnapshot
		}
		return telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
			CacheReadDiscount:      p.CacheReadDiscount,
			Configured:             true,
		}, telemetry.PricingBasisProfileEstimate
	}
	return telemetry.PricingSnapshot{}, telemetry.PricingBasisUnknown
}

func recordModelCallUsageContext(ctx context.Context, promptTok, completionTok int) {
	recordModelCallUsageContextWithProfile(ctx, Profile{}, promptTok, completionTok)
}

func recordModelCallUsageContextWithProfile(ctx context.Context, called Profile, promptTok, completionTok int) {
	role := usageRoleCompiler
	if ctx != nil {
		if r, ok := ctx.Value(usageRoleKey{}).(string); ok && r != "" {
			role = r
		}
	}
	meta := modelCallMetaFromContext(ctx)

	// Determine exact accounting purpose from origin + role + explicit purpose.
	var purpose telemetry.ModelCallPurpose
	switch meta.origin {
	case modelCallOriginManualWorkbench:
		purpose = telemetry.PurposeManualWorkbench
	case modelCallOriginDryRun:
		purpose = telemetry.PurposeDryRunCompile
	default:
		switch role {
		case usageRoleReader:
			purpose = telemetry.PurposeReader
		case usageRoleValidator:
			purpose = telemetry.PurposeValidator
		default:
			if meta.purpose != "" {
				purpose = meta.purpose
			} else {
				purpose = telemetry.PurposeProxySyncCompile
			}
		}
	}

	effCalled := effectiveCompilerProfile(called)
	pricingSnap, pricingBasis := resolveModelCallPricing(called, meta.primaryProfile)
	costUSD := 0.0
	if pricingSnap.HasPricing() {
		costUSD = (float64(max(0, promptTok))*pricingSnap.CompilerInputUSDPer1M + float64(max(0, completionTok))*pricingSnap.CompilerOutputUSDPer1M) / 1e6
	}

	callEvt := telemetry.ModelCallCompleted{
		CallID:       fmt.Sprintf("call-%d-%d", time.Now().UnixNano(), modelCallSeq.Add(1)),
		RequestID:    meta.requestID,
		JobID:        meta.jobID,
		Purpose:      purpose,
		Profile:      called.Name,
		Model:        effCalled.Model,
		InputTokens:  int64(max(0, promptTok)),
		OutputTokens: int64(max(0, completionTok)),
		Pricing:      pricingSnap,
		CostUSD:      costUSD,
		PricingBasis: pricingBasis,
		Timestamp:    time.Now(),
	}
	telemetryBus.EmitModelCallCompleted(callEvt)

	// Keep legacy aggregate counters inclusive of all Babel-side model calls (compile + validate)
	// while tracking validator/reader calls/tokens separately for exact cost-waterfall attribution.
	recordCompilerUsage(promptTok, completionTok)
	isValRole := role == usageRoleValidator || role == usageRoleReader
	if isValRole {
		proxyMetrics.validatorCallsTotal.Add(1)
		if promptTok > 0 {
			proxyMetrics.validatorPromptTokensTotal.Add(uint64(promptTok))
		}
		if completionTok > 0 {
			proxyMetrics.validatorCompletionTokensTotal.Add(uint64(completionTok))
		}
	}

	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.modelCallsRecorded.Store(true)
		if isValRole {
			if promptTok > 0 {
				tr.validatorIn.Add(int64(promptTok))
			}
			if completionTok > 0 {
				tr.validatorOut.Add(int64(completionTok))
			}
		} else {
			if promptTok > 0 {
				tr.compilerIn.Add(int64(promptTok))
			}
			if completionTok > 0 {
				tr.compilerOut.Add(int64(completionTok))
			}
		}
		tr.mu.Lock()
		if isValRole {
			tr.validatorCostUSD += costUSD
		} else {
			tr.compilerCostUSD += costUSD
		}
		tr.mu.Unlock()
	}
}

// Unified in-process telemetry bus, persisted cost ledger, process-lifetime session ledger, and dry-run lab singletons.
var (
	costLedger      = telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	sessionLedger   = telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	dryRunLab       = telemetry.NewDryRunLab()
	telemetryBus    = initTelemetryBus()
	ledgerPersistMu sync.Mutex
)

type savingsBucketSink struct{}

func (savingsBucketSink) OnRequestCompleted(evt telemetry.RequestCompleted) {
	savingsHistory.recordCompletedRequest(evt)
}

func (savingsBucketSink) OnCompileCompleted(evt telemetry.CompileCompleted) {
	savingsHistory.recordCompletedCompile(evt)
}

func (savingsBucketSink) OnModelCallCompleted(evt telemetry.ModelCallCompleted) {
	savingsHistory.recordCompletedModelCall(evt)
}

func initTelemetryBus() *telemetry.EventBus {
	bus := telemetry.NewEventBus()
	bus.Subscribe(costLedger)
	bus.Subscribe(sessionLedger)
	bus.Subscribe(dryRunLab)
	bus.Subscribe(savingsBucketSink{})
	return bus
}

func pricingSnapshotForProfile(p Profile) telemetry.PricingSnapshot {
	configured := p.ConsumerInputUSDPer1M > 0 || p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0
	return telemetry.PricingSnapshot{
		ConsumerInputUSDPer1M:  p.ConsumerInputUSDPer1M,
		CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
		CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
		CacheReadDiscount:      p.CacheReadDiscount,
		Configured:             configured,
	}
}

func isCompilerConfigured(p Profile) bool {
	if strings.TrimSpace(p.APIKey) == "" {
		return false
	}
	if isEnvSecretRef(p.APIKey) {
		_, err := resolveAPIKeyValue(p.APIKey)
		return err == nil
	}
	return true
}

func deriveCompilerStatus(p Profile) string {
	preset := normalizeStrategyPreset(p.StrategyPreset)
	if !isCompilerConfigured(p) {
		if snapshotProxyPolicy().LocalFastPath || preset == "local_only" {
			return "local_only"
		}
		return "unconfigured"
	}
	if preset == "local_only" {
		return "local_only"
	}
	if compilerCB.IsOpen() {
		return "circuit_open"
	}
	return "ready"
}

func buildUpstreamProfileView(p Profile, effUpstream string) UpstreamProfile {
	uc := protocol.UpstreamConfig{
		OpenAI:    strings.TrimSpace(p.UpstreamOpenAI),
		Anthropic: strings.TrimSpace(p.UpstreamAnthropic),
		Gemini:    strings.TrimSpace(p.UpstreamGemini),
		Fallback:  strings.TrimSpace(effUpstream),
	}
	configured := uc.ConfiguredProtocols()
	if configured == nil {
		configured = []string{}
	}
	return UpstreamProfile{
		OpenAIURL:             sanitizeURLCredentialsForDisplay(p.UpstreamOpenAI),
		AnthropicURL:          sanitizeURLCredentialsForDisplay(p.UpstreamAnthropic),
		GeminiURL:             sanitizeURLCredentialsForDisplay(p.UpstreamGemini),
		FallbackURL:           sanitizeURLCredentialsForDisplay(effUpstream),
		ConfiguredProtocols:   configured,
		ConsumerInputUSDPer1M: p.ConsumerInputUSDPer1M,
		CacheReadDiscount:     p.CacheReadDiscount,
	}
}

func buildCompilerProfileView(p Profile) CompilerProfile {
	return CompilerProfile{
		Name:                   p.Name,
		BaseURL:                sanitizeURLCredentialsForDisplay(p.BaseURL),
		Model:                  p.Model,
		Configured:             isCompilerConfigured(p),
		HasAPIKey:              p.APIKey != "",
		APIKeyMasked:           maskKey(p.APIKey),
		ValidationMode:         normalizeValidationMode(p.ValidationMode),
		ReaderProfile:          p.ReaderProfile,
		AuditProfile:           p.AuditProfile,
		FallbackProfile:        p.FallbackProfile,
		DisableThinking:        p.DisableThinking,
		ReasoningEffort:        p.ReasoningEffort,
		CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
		CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
	}
}

// ==================== PersistenceHealth Tracking (R2-P2-10) ====================

type persistenceHealthState struct {
	mu                  sync.RWMutex
	status              string
	lastSuccessAt       time.Time
	lastAttemptAt       time.Time
	failedWrites        uint64
	consecutiveFailures uint64
	lastError           string
	activeErrors        map[string]string
}

var persistenceHealth = &persistenceHealthState{
	status:       "ok",
	activeErrors: make(map[string]string),
}

func persistenceStoreKey(op string) string {
	switch {
	case strings.HasPrefix(op, "ledger"):
		return "ledger"
	case strings.HasPrefix(op, "savings"):
		return "savings"
	case strings.HasPrefix(op, "audit_history"):
		return "audit_history"
	default:
		return op
	}
}

func recordPersistenceAttempt(op string, err error) {
	now := time.Now().UTC()
	storeKey := persistenceStoreKey(op)
	persistenceHealth.mu.Lock()
	defer persistenceHealth.mu.Unlock()
	if persistenceHealth.activeErrors == nil {
		persistenceHealth.activeErrors = make(map[string]string)
	}
	persistenceHealth.lastAttemptAt = now
	if err == nil {
		persistenceHealth.lastSuccessAt = now
		delete(persistenceHealth.activeErrors, storeKey)
		if len(persistenceHealth.activeErrors) == 0 {
			persistenceHealth.consecutiveFailures = 0
			persistenceHealth.lastError = ""
			persistenceHealth.status = "ok"
		} else {
			for _, msg := range persistenceHealth.activeErrors {
				persistenceHealth.lastError = msg
				break
			}
			persistenceHealth.status = "degraded"
		}
		return
	}
	persistenceHealth.failedWrites++
	persistenceHealth.consecutiveFailures++
	errMsg := sanitizeCircuitError(fmt.Sprintf("%s: %v", op, err))
	persistenceHealth.activeErrors[storeKey] = errMsg
	persistenceHealth.lastError = errMsg
	if persistenceHealth.lastSuccessAt.IsZero() || persistenceHealth.consecutiveFailures >= 3 {
		persistenceHealth.status = "error"
	} else {
		persistenceHealth.status = "degraded"
	}
}

func resetPersistenceHealth() {
	persistenceHealth.mu.Lock()
	persistenceHealth.status = "ok"
	persistenceHealth.lastSuccessAt = time.Time{}
	persistenceHealth.lastAttemptAt = time.Time{}
	persistenceHealth.failedWrites = 0
	persistenceHealth.consecutiveFailures = 0
	persistenceHealth.lastError = ""
	persistenceHealth.activeErrors = make(map[string]string)
	persistenceHealth.mu.Unlock()
}

func persistenceHealthSnapshot() telemetry.PersistenceHealth {
	persistenceHealth.mu.RLock()
	status := persistenceHealth.status
	if status == "" {
		status = "ok"
	}
	out := telemetry.PersistenceHealth{
		Status:       status,
		FailedWrites: persistenceHealth.failedWrites,
		LastError:    persistenceHealth.lastError,
	}
	if !persistenceHealth.lastSuccessAt.IsZero() {
		out.LastSuccessAt = persistenceHealth.lastSuccessAt.Format(time.RFC3339)
	}
	if !persistenceHealth.lastAttemptAt.IsZero() {
		out.LastAttemptAt = persistenceHealth.lastAttemptAt.Format(time.RFC3339)
	}
	persistenceHealth.mu.RUnlock()
	out.PendingEvents = costLedger.PendingEvents() + savingsHistory.pendingEventsCount()
	return out
}

func ledgerFilePath() string {
	const localFile = "babel.ledger.json"
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_ledger.json")
}

func loadCostLedgerErr() error {
	ledgerPersistMu.Lock()
	defer ledgerPersistMu.Unlock()
	err := costLedger.Load(ledgerFilePath())
	recordPersistenceAttempt("ledger_load", err)
	return err
}

func loadCostLedger() {
	_ = loadCostLedgerErr()
}

func saveCostLedgerErr() error {
	ledgerPersistMu.Lock()
	defer ledgerPersistMu.Unlock()
	err := costLedger.Save(ledgerFilePath())
	recordPersistenceAttempt("ledger_save", err)
	return err
}

func saveCostLedger() {
	_ = saveCostLedgerErr()
}

func resetAllTelemetryState() {
	_ = costLedger.Reset()
	_ = sessionLedger.Reset()
	dryRunLab.Reset(time.Now())
	savingsHistory.reset()
	resetPersistenceHealth()
}
