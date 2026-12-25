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
	origin             string
	requestID          string
	jobID              string
	dryRunExperimentID string
	clientName         string
	upstreamModel      string
	purpose            telemetry.ModelCallPurpose
	primaryProfile     *Profile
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

func withModelCallGroup(ctx context.Context, clientName, upstreamModel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m := modelCallMetaFromContext(ctx)
	if c := strings.TrimSpace(clientName); c != "" {
		m.clientName = c
	}
	if u := strings.TrimSpace(upstreamModel); u != "" {
		m.upstreamModel = u
	}
	return context.WithValue(ctx, modelCallMetaKey{}, m)
}

func withDryRunExperimentID(ctx context.Context, experimentID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m := modelCallMetaFromContext(ctx)
	m.dryRunExperimentID = strings.TrimSpace(experimentID)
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

	mu                        sync.Mutex
	startedAt                 time.Time
	compilerCostUSD           float64
	validatorCostUSD          float64
	localCompressExecuted     bool
	localCompressStartOffset  time.Duration
	localCompressDur          time.Duration
	localCompressMethods      []string
	cacheLookupExecuted       bool
	cacheLookupStartOffset    time.Duration
	cacheLookupDur            time.Duration
	cacheValidationMethod     string
	llmCompileExecuted        bool
	llmCompileStartOffset     time.Duration
	llmCompileSucceeded       bool
	llmCompileFailed          bool
	llmErrorDetail            string
	llmCompileDur             time.Duration
	llmFallbackUsed           bool
	llmModels                 []string
	validationExecuted        bool
	validationStartOffset     time.Duration
	validationReused          bool
	validationRejectionReused bool
	validationRejectionMethod string
	validationRejectionIssues []string
	validationRepaired        bool
	validationRepairedReused  bool
	validationDur             time.Duration
	validationMethod          string
	validationStatus          string
	validationIssues          []string
	validationAttempts        []telemetry.ValidationAttempt
	blockReasons              []telemetry.BlockReason
	primaryFallbackCode       telemetry.ReasonCode
	primaryFallbackStrat      string
	primaryFallbackReason     string
}

func newRequestUsageTracker(startedAt time.Time) *requestUsageTracker {
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	return &requestUsageTracker{startedAt: startedAt}
}

func (tr *requestUsageTracker) stageStartOffsetLocked(d time.Duration) time.Duration {
	if tr.startedAt.IsZero() {
		return 0
	}
	elapsed := time.Since(tr.startedAt) - d
	if elapsed <= 0 {
		return time.Nanosecond
	}
	return elapsed
}

type stageObservationsSnapshot struct {
	localCompressExecuted     bool
	localCompressStartOffset  time.Duration
	localCompressDur          time.Duration
	localCompressMethods      []string
	cacheLookupExecuted       bool
	cacheLookupStartOffset    time.Duration
	cacheLookupDur            time.Duration
	cacheValidationMethod     string
	llmCompileExecuted        bool
	llmCompileStartOffset     time.Duration
	llmCompileSucceeded       bool
	llmCompileFailed          bool
	llmErrorDetail            string
	llmCompileDur             time.Duration
	llmFallbackUsed           bool
	llmModels                 []string
	validationExecuted        bool
	validationStartOffset     time.Duration
	validationReused          bool
	validationRejectionReused bool
	validationRejectionMethod string
	validationRejectionIssues []string
	validationRepaired        bool
	validationRepairedReused  bool
	validationDur             time.Duration
	validationMethod          string
	validationStatus          string
	validationIssues          []string
	validationAttempts        []telemetry.ValidationAttempt
	compilerCostUSD           float64
	validatorCostUSD          float64
	blockReasons              []telemetry.BlockReason
	primaryFallbackCode       telemetry.ReasonCode
	primaryFallbackStrat      string
	primaryFallbackReason     string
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
	var attempts []telemetry.ValidationAttempt
	if len(tr.validationAttempts) > 0 {
		attempts = make([]telemetry.ValidationAttempt, len(tr.validationAttempts))
		for i, a := range tr.validationAttempts {
			ac := a
			if len(a.Issues) > 0 {
				ac.Issues = append([]string(nil), a.Issues...)
			}
			attempts[i] = ac
		}
	}
	return stageObservationsSnapshot{
		localCompressExecuted:     tr.localCompressExecuted,
		localCompressStartOffset:  tr.localCompressStartOffset,
		localCompressDur:          tr.localCompressDur,
		localCompressMethods:      append([]string(nil), tr.localCompressMethods...),
		cacheLookupExecuted:       tr.cacheLookupExecuted,
		cacheLookupStartOffset:    tr.cacheLookupStartOffset,
		cacheLookupDur:            tr.cacheLookupDur,
		cacheValidationMethod:     tr.cacheValidationMethod,
		llmCompileExecuted:        tr.llmCompileExecuted,
		llmCompileStartOffset:     tr.llmCompileStartOffset,
		llmCompileSucceeded:       tr.llmCompileSucceeded,
		llmCompileFailed:          tr.llmCompileFailed,
		llmErrorDetail:            tr.llmErrorDetail,
		llmCompileDur:             tr.llmCompileDur,
		llmFallbackUsed:           tr.llmFallbackUsed,
		llmModels:                 append([]string(nil), tr.llmModels...),
		validationExecuted:        tr.validationExecuted,
		validationStartOffset:     tr.validationStartOffset,
		validationReused:          tr.validationReused,
		validationRejectionReused: tr.validationRejectionReused,
		validationRejectionMethod: tr.validationRejectionMethod,
		validationRejectionIssues: append([]string(nil), tr.validationRejectionIssues...),
		validationRepaired:        tr.validationRepaired,
		validationRepairedReused:  tr.validationRepairedReused,
		validationDur:             tr.validationDur,
		validationMethod:          tr.validationMethod,
		validationStatus:          tr.validationStatus,
		validationIssues:          append([]string(nil), tr.validationIssues...),
		validationAttempts:        attempts,
		compilerCostUSD:           tr.compilerCostUSD,
		validatorCostUSD:          tr.validatorCostUSD,
		blockReasons:              append([]telemetry.BlockReason(nil), tr.blockReasons...),
		primaryFallbackCode:       tr.primaryFallbackCode,
		primaryFallbackStrat:      tr.primaryFallbackStrat,
		primaryFallbackReason:     tr.primaryFallbackReason,
	}
}

func blockReasonPriority(code telemetry.ReasonCode) int {
	switch code {
	case telemetry.ReasonValidationFailedFallback:
		return 90
	case telemetry.ReasonAuditFormatError:
		return 88
	case telemetry.ReasonBudgetTimeout:
		return 85
	case telemetry.ReasonCircuitOpen:
		return 80
	case telemetry.ReasonRateLimited:
		return 79
	case telemetry.ReasonCompilerError:
		return 78
	case telemetry.ReasonWarmupCooldown:
		return 77
	case telemetry.ReasonWarmupQueueFull:
		return 76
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
	recordRequestBlockReasonWithTokens(ctx, role, strategy, code, reason, validationMethod, 0, 0)
}

func recordRequestBlockReasonWithTokens(ctx context.Context, role, strategy string, code telemetry.ReasonCode, reason, validationMethod string, origTokens, savedTokens int) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil || code == "" {
		return
	}
	if origTokens < 0 {
		origTokens = 0
	}
	if savedTokens < 0 {
		savedTokens = 0
	}
	if origTokens > 0 && savedTokens > origTokens {
		savedTokens = origTokens
	}
	role, _ = redactSecretText(role)
	reason, _ = redactSecretText(reason)
	label, _ := telemetry.ReasonMeta(code)
	tr.mu.Lock()
	tr.blockReasons = append(tr.blockReasons, telemetry.BlockReason{
		Role:             role,
		Strategy:         strategy,
		ReasonCode:       code,
		ReasonLabel:      label,
		ValidationMethod: validationMethod,
		OrigTokens:       origTokens,
		SavedTokens:      savedTokens,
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

func validationMethodRank(method string) int {
	switch method {
	case "blind_validation":
		return 4
	case "compare_llm":
		return 3
	case "local_guards":
		return 2
	case "schema_structural_guards", "duplicate_backref", "local_distill":
		return 1
	default:
		return 0
	}
}

func roundDurationMs(d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return telemetry.RoundPct(float64(d) / float64(time.Millisecond))
}

func recordRequestLocalCompressObservation(ctx context.Context, d time.Duration, method string, saved int, guardsPassed bool, guardsDur time.Duration) {
	guardMethod := ""
	if guardsPassed {
		guardMethod = "local_guards"
	}
	recordRequestLocalCompressObservationWithGuard(ctx, d, method, saved, guardMethod, guardsDur)
}

func recordRequestLocalCompressObservationWithGuard(ctx context.Context, d time.Duration, method string, saved int, guardMethod string, guardsDur time.Duration) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	if saved > 0 {
		tr.usedLocal.Store(true)
	}
	tr.mu.Lock()
	if !tr.localCompressExecuted {
		tr.localCompressStartOffset = tr.stageStartOffsetLocked(d)
	}
	tr.localCompressExecuted = true
	tr.localCompressDur += d
	if method != "" {
		tr.localCompressMethods = appendUniqueStr(tr.localCompressMethods, method)
	}
	if guardMethod != "" {
		if !tr.validationExecuted {
			tr.validationStartOffset = tr.stageStartOffsetLocked(guardsDur)
		}
		tr.validationExecuted = true
		tr.validationDur += guardsDur
		if validationMethodRank(guardMethod) > validationMethodRank(tr.validationMethod) || tr.validationMethod == "" {
			tr.validationMethod = guardMethod
		}
		if tr.validationStatus == "" {
			tr.validationStatus = "passed"
		}
		detail := "本地保护器校验通过"
		switch guardMethod {
		case "schema_structural_guards":
			detail = "工具 Schema 裁剪结构保护通过（未运行文本字面量/语义审计）"
		case "duplicate_backref":
			detail = "重复内容引用去重（内容哈希一致，未运行语义审计）"
		case "local_distill":
			detail = "历史工具输出结构化摘要（可能省略中间细节，未运行字面量/语义等价校验）"
		}
		tr.validationAttempts = append(tr.validationAttempts, telemetry.ValidationAttempt{
			Attempt:    len(tr.validationAttempts) + 1,
			Method:     guardMethod,
			Status:     "passed",
			DurationMs: roundDurationMs(guardsDur),
			Detail:     detail,
		})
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
	if !tr.cacheLookupExecuted {
		tr.cacheLookupStartOffset = tr.stageStartOffsetLocked(d)
	}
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

func recordRequestLLMCompileObservation(ctx context.Context, d time.Duration, fallback bool, model string, succeeded bool, errDetail string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if !tr.llmCompileExecuted {
		tr.llmCompileStartOffset = tr.stageStartOffsetLocked(d)
	}
	tr.llmCompileExecuted = true
	tr.llmCompileDur += d
	if fallback {
		tr.llmFallbackUsed = true
	}
	if succeeded {
		tr.llmCompileSucceeded = true
	} else {
		tr.llmCompileFailed = true
		if detail := sanitizeCircuitError(errDetail); detail != "" {
			tr.llmErrorDetail = detail
		}
	}
	tr.llmModels = appendUniqueStr(tr.llmModels, model)
	tr.mu.Unlock()
}

func recordRequestLiteralRepairObservation(ctx context.Context, d time.Duration, succeeded bool, detail string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	detail, _ = redactSecretText(detail)
	status := "failed"
	if succeeded {
		status = "repaired"
	}
	tr.mu.Lock()
	tr.validationDur += d
	tr.validationAttempts = append(tr.validationAttempts, telemetry.ValidationAttempt{
		Attempt:    len(tr.validationAttempts) + 1,
		Method:     "literal_repair",
		Status:     status,
		DurationMs: roundDurationMs(d),
		Detail:     detail,
	})
	tr.mu.Unlock()
}

func recordRequestValidationObservation(ctx context.Context, method, status string, d time.Duration, issues []string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	var issuesCopy []string
	if len(issues) > 0 {
		issuesCopy = make([]string, len(issues))
		for i, iss := range issues {
			issuesCopy[i], _ = redactSecretText(iss)
		}
	}
	tr.mu.Lock()
	if !tr.validationExecuted {
		tr.validationStartOffset = tr.stageStartOffsetLocked(d)
	}
	tr.validationExecuted = true
	tr.validationDur += d
	if validationMethodRank(method) > validationMethodRank(tr.validationMethod) || tr.validationMethod == "" {
		tr.validationMethod = method
	}
	tr.validationStatus = status
	if status == "failed" && len(issuesCopy) > 0 {
		tr.validationIssues = append(tr.validationIssues, issuesCopy...)
	} else if status == "passed" {
		tr.validationIssues = nil
	}
	tr.validationAttempts = append(tr.validationAttempts, telemetry.ValidationAttempt{
		Attempt:    len(tr.validationAttempts) + 1,
		Method:     method,
		Status:     status,
		DurationMs: roundDurationMs(d),
		Issues:     issuesCopy,
	})
	tr.mu.Unlock()
}

func recordRequestValidationRepaired(ctx context.Context, method string, reused bool, detail string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	detail, _ = redactSecretText(detail)
	tr.mu.Lock()
	tr.validationRepaired = true
	tr.validationIssues = nil
	if reused {
		// R5-P2-07: Cached post-repair validation MUST NOT claim fresh validation execution or "passed".
		tr.validationReused = true
		tr.validationRepairedReused = true
		if method != "" && tr.cacheValidationMethod == "" {
			tr.cacheValidationMethod = method
		}
		if tr.validationStatus != "passed" {
			tr.validationStatus = "reused_validation"
		}
		tr.validationAttempts = append(tr.validationAttempts, telemetry.ValidationAttempt{
			Attempt: len(tr.validationAttempts) + 1,
			Method:  method,
			Status:  "reused_validation",
			Detail:  detail,
		})
	} else {
		if !tr.validationExecuted {
			tr.validationStartOffset = tr.stageStartOffsetLocked(0)
		}
		tr.validationExecuted = true
		tr.validationStatus = "passed"
		if validationMethodRank(method) > validationMethodRank(tr.validationMethod) || tr.validationMethod == "" {
			tr.validationMethod = method
		}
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

// recordRequestValidationRejectionReused records a negative validation cache hit without claiming fresh validation execution (R4-P2-07).
func recordRequestValidationRejectionReused(ctx context.Context, cachedMethod string, issues []string) {
	tr := requestTrackerFromContext(ctx)
	if tr == nil {
		return
	}
	var issuesCopy []string
	if len(issues) > 0 {
		issuesCopy = make([]string, len(issues))
		for i, iss := range issues {
			issuesCopy[i], _ = redactSecretText(iss)
		}
	}
	tr.mu.Lock()
	tr.validationRejectionReused = true
	if cachedMethod != "" && tr.validationRejectionMethod == "" {
		tr.validationRejectionMethod = cachedMethod
	}
	if len(issuesCopy) > 0 {
		tr.validationRejectionIssues = append(tr.validationRejectionIssues, issuesCopy...)
	}
	tr.validationAttempts = append(tr.validationAttempts, telemetry.ValidationAttempt{
		Attempt: len(tr.validationAttempts) + 1,
		Method:  cachedMethod,
		Status:  "reused_rejection",
		Detail:  "复用近期负校验缓存拒绝结论，未重复执行校验",
		Issues:  issuesCopy,
	})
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

func profileHasCompilerPricing(p Profile) bool {
	if p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0 {
		return true
	}
	eff := effectiveCompilerProfile(p)
	model := strings.TrimSpace(eff.Model)
	if model != "" {
		if _, ok := lookupProfileModelRate(p.ModelRates, "", model); ok {
			return true
		}
		if mp, ok := estimateModelPricing(model); ok && mp.InputUSDPer1M == 0 && mp.OutputUSDPer1M == 0 {
			return true
		}
	}
	return false
}

// resolveModelCallPricing resolves the exact USD pricing snapshot for an actual called profile & model
// (primary, fallback, reader, or auditor independently), distinguishing consumer-only pricing from
// explicitly configured (including explicit $0.00 local) compiler pricing (R5-P2-04).
func resolveModelCallPricing(called Profile, primary *Profile) (telemetry.PricingSnapshot, string) {
	eff := effectiveCompilerProfile(called)
	model := strings.TrimSpace(eff.Model)

	// 1. Explicit per-model rate map on the called profile, including explicit $0.00 local model entries.
	if r, ok := lookupProfileModelRate(called.ModelRates, "", model); ok {
		return telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  r.InputUSDPer1M,
			CompilerOutputUSDPer1M: r.OutputUSDPer1M,
			CacheReadDiscount:      r.CacheReadDiscount,
			Configured:             true,
			CompilerConfigured:     true,
		}, telemetry.PricingBasisModelSnapshot
	}

	// 2. Explicit positive compiler pricing configured directly on the called profile.
	//    Must take precedence over primary.ModelRates so a fallback/auditor/reader with its
	//    own explicit per-1M rates is never overridden by primary's model rate map.
	if called.CompilerInputUSDPer1M > 0 || called.CompilerOutputUSDPer1M > 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M:  called.ConsumerInputUSDPer1M,
			CompilerInputUSDPer1M:  called.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: called.CompilerOutputUSDPer1M,
			CacheReadDiscount:      called.CacheReadDiscount,
			Configured:             true,
			ConsumerConfigured:     called.ConsumerInputUSDPer1M > 0,
			CompilerConfigured:     true,
		}, telemetry.PricingBasisModelSnapshot
	}

	// 3. Per-model rate map on the primary profile when the linked profile has no explicit rates of its own.
	if primary != nil {
		if r, ok := lookupProfileModelRate(primary.ModelRates, "", model); ok {
			return telemetry.PricingSnapshot{
				CompilerInputUSDPer1M:  r.InputUSDPer1M,
				CompilerOutputUSDPer1M: r.OutputUSDPer1M,
				CacheReadDiscount:      r.CacheReadDiscount,
				Configured:             true,
				CompilerConfigured:     true,
			}, telemetry.PricingBasisModelSnapshot
		}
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
				CompilerConfigured:     true,
			}, telemetry.PricingBasisModelSnapshot
		}
		if primary.CompilerInputUSDPer1M > 0 || primary.CompilerOutputUSDPer1M > 0 {
			return telemetry.PricingSnapshot{
				CompilerInputUSDPer1M:  primary.CompilerInputUSDPer1M,
				CompilerOutputUSDPer1M: primary.CompilerOutputUSDPer1M,
				CacheReadDiscount:      primary.CacheReadDiscount,
				Configured:             true,
				CompilerConfigured:     true,
			}, telemetry.PricingBasisProfileEstimate
		}
		return telemetry.PricingSnapshot{}, telemetry.PricingBasisUnknown
	}

	// 4. Primary profile without explicit compiler rate: ONLY recognize known $0.00 local/free models
	// (e.g. ollama/*, local/*, lmstudio/*, *:free, qwen3 local tags) as known-$0 compiler pricing.
	// Consumer-only pricing MUST NEVER establish compiler pricing availability (R5-P2-04).
	if mp, ok := estimateModelPricing(model); ok && mp.InputUSDPer1M == 0 && mp.OutputUSDPer1M == 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: called.ConsumerInputUSDPer1M,
			CacheReadDiscount:     called.CacheReadDiscount,
			Configured:            true,
			ConsumerConfigured:    called.ConsumerInputUSDPer1M > 0,
			CompilerConfigured:    true,
		}, telemetry.PricingBasisModelSnapshot
	}
	if called.ConsumerInputUSDPer1M > 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: called.ConsumerInputUSDPer1M,
			CacheReadDiscount:     called.CacheReadDiscount,
			ConsumerConfigured:    true,
			CompilerConfigured:    false,
		}, telemetry.PricingBasisUnknown
	}

	return telemetry.PricingSnapshot{}, telemetry.PricingBasisUnknown
}

// resolveConsumerPricingSnapshot resolves upstream consumer input rate for a proxy request,
// checking protocol+model / model rate maps before falling back to profile default rate estimate.
func resolveConsumerPricingSnapshot(p Profile, proto, upstreamModel string) (telemetry.PricingSnapshot, string) {
	compConfigured := profileHasCompilerPricing(p)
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
			ConsumerConfigured:     true,
			CompilerConfigured:     compConfigured,
		}, telemetry.PricingBasisModelSnapshot
	}
	if p.ConsumerInputUSDPer1M > 0 {
		return telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M:  p.ConsumerInputUSDPer1M,
			CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
			CacheReadDiscount:      p.CacheReadDiscount,
			Configured:             true,
			ConsumerConfigured:     true,
			CompilerConfigured:     compConfigured,
		}, telemetry.PricingBasisProfileEstimate
	}
	if compConfigured {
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
				ConsumerConfigured:     true,
				CompilerConfigured:     true,
			}, telemetry.PricingBasisModelSnapshot
		}
		return telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
			CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
			CacheReadDiscount:      p.CacheReadDiscount,
			Configured:             true,
			ConsumerConfigured:     false,
			CompilerConfigured:     true,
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
	if pricingSnap.HasCompilerPricing() {
		costUSD = (float64(max(0, promptTok))*pricingSnap.CompilerInputUSDPer1M + float64(max(0, completionTok))*pricingSnap.CompilerOutputUSDPer1M) / 1e6
	}

	callEvt := telemetry.ModelCallCompleted{
		CallID:             fmt.Sprintf("call-%d-%d", time.Now().UnixNano(), modelCallSeq.Add(1)),
		RequestID:          meta.requestID,
		JobID:              meta.jobID,
		DryRunExperimentID: meta.dryRunExperimentID,
		ClientName:         meta.clientName,
		UpstreamModel:      meta.upstreamModel,
		Purpose:            purpose,
		Profile:            called.Name,
		Model:              effCalled.Model,
		InputTokens:        int64(max(0, promptTok)),
		OutputTokens:       int64(max(0, completionTok)),
		Pricing:            pricingSnap,
		CostUSD:            costUSD,
		PricingBasis:       pricingBasis,
		Timestamp:          time.Now(),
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

// Unified in-process telemetry bus, persisted cost ledger, constant-memory session ledger, and dry-run lab singletons.
var (
	costLedger      = telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	sessionLedger   = telemetry.NewSessionLedgerStore()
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
	consumerConfigured := p.ConsumerInputUSDPer1M > 0
	compilerConfigured := profileHasCompilerPricing(p)
	return telemetry.PricingSnapshot{
		ConsumerInputUSDPer1M:  p.ConsumerInputUSDPer1M,
		CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
		CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
		CacheReadDiscount:      p.CacheReadDiscount,
		Configured:             consumerConfigured || compilerConfigured,
		ConsumerConfigured:     consumerConfigured,
		CompilerConfigured:     compilerConfigured,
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
	pol := snapshotProxyPolicy()
	preset := resolveActiveRuntimePreset(pol, p)
	if !isCompilerConfigured(p) {
		if pol.LocalFastPath || preset == StrategyPresetLocalOnly {
			return "local_only"
		}
		return "unconfigured"
	}
	if preset == StrategyPresetLocalOnly {
		return "local_only"
	}
	if compilerCB.IsOpenTarget(compilerCBTargetKey(p)) {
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

// ==================== PersistenceHealth Tracking (R2-P2-10 / A-P2-03) ====================

type storePersistenceInternal struct {
	loadError        string
	writeError       string
	lastLoadAt       time.Time
	lastWriteAt      time.Time
	failedReads      uint64
	failedWrites     uint64
	consecReadFails  uint64
	consecWriteFails uint64
}

type persistenceHealthState struct {
	mu            sync.RWMutex
	lastSuccessAt time.Time
	lastAttemptAt time.Time
	stores        map[string]*storePersistenceInternal
}

var persistenceHealth = &persistenceHealthState{
	stores: make(map[string]*storePersistenceInternal),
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

func (p *persistenceHealthState) ensureStoreLocked(storeKey string) *storePersistenceInternal {
	if p.stores == nil {
		p.stores = make(map[string]*storePersistenceInternal)
	}
	st := p.stores[storeKey]
	if st == nil {
		st = &storePersistenceInternal{}
		p.stores[storeKey] = st
	}
	return st
}

// recordPersistenceRead records a read/load operation independently from write health (A-P2-03).
func recordPersistenceRead(op string, err error) {
	now := time.Now().UTC()
	storeKey := persistenceStoreKey(op)
	persistenceHealth.mu.Lock()
	defer persistenceHealth.mu.Unlock()
	st := persistenceHealth.ensureStoreLocked(storeKey)
	persistenceHealth.lastAttemptAt = now
	if err == nil {
		st.lastLoadAt = now
		st.loadError = ""
		st.consecReadFails = 0
		persistenceHealth.lastSuccessAt = now
		return
	}
	st.failedReads++
	st.consecReadFails++
	st.loadError = sanitizeCircuitError(fmt.Sprintf("%s: %v", op, err))
}

// recordPersistenceWrite records a write/save operation independently from read health (A-P2-03).
// Clean no-op saves (wrote=false, err=nil) NEVER clear load or write errors!
func recordPersistenceWrite(op string, wrote bool, err error) {
	if err == nil && !wrote {
		return
	}
	now := time.Now().UTC()
	storeKey := persistenceStoreKey(op)
	persistenceHealth.mu.Lock()
	defer persistenceHealth.mu.Unlock()
	st := persistenceHealth.ensureStoreLocked(storeKey)
	persistenceHealth.lastAttemptAt = now
	if err == nil {
		st.lastWriteAt = now
		st.writeError = ""
		st.consecWriteFails = 0
		persistenceHealth.lastSuccessAt = now
		return
	}
	st.failedWrites++
	st.consecWriteFails++
	st.writeError = sanitizeCircuitError(fmt.Sprintf("%s: %v", op, err))
}

// recordPersistenceAttempt routes legacy callers cleanly to separated read vs write health tracking.
func recordPersistenceAttempt(op string, err error) {
	if strings.HasSuffix(op, "_load") {
		recordPersistenceRead(op, err)
		return
	}
	recordPersistenceWrite(op, true, err)
}

const (
	persistenceModePrimaryOwner      = "primary_owner"
	persistenceModeEphemeralReadonly = "ephemeral_readonly"
	persistenceModeSecondaryReadonly = "secondary_readonly"
)

var persistenceOwnership = struct {
	mu             sync.RWMutex
	primaryCount   int
	ephemeralCount int
	secondaryCount int
	mode           string
	ownerPID       int
	ownerAddr      string
	lockPath       string
	note           string
}{}

func registerPersistenceOwnership(mode string, owner stateLockMetadata, lockPath, note string) func() {
	persistenceOwnership.mu.Lock()
	switch mode {
	case persistenceModePrimaryOwner:
		persistenceOwnership.primaryCount++
		persistenceOwnership.mode = persistenceModePrimaryOwner
		persistenceOwnership.ownerPID = owner.PID
		persistenceOwnership.ownerAddr = owner.Addr
		persistenceOwnership.lockPath = lockPath
		persistenceOwnership.note = note
	case persistenceModeSecondaryReadonly:
		persistenceOwnership.secondaryCount++
		if persistenceOwnership.primaryCount == 0 {
			persistenceOwnership.mode = persistenceModeSecondaryReadonly
			persistenceOwnership.ownerPID = owner.PID
			persistenceOwnership.ownerAddr = owner.Addr
			persistenceOwnership.lockPath = lockPath
			persistenceOwnership.note = note
		}
	case persistenceModeEphemeralReadonly:
		persistenceOwnership.ephemeralCount++
		if persistenceOwnership.primaryCount == 0 && persistenceOwnership.secondaryCount == 0 {
			persistenceOwnership.mode = persistenceModeEphemeralReadonly
			persistenceOwnership.ownerPID = owner.PID
			persistenceOwnership.ownerAddr = owner.Addr
			persistenceOwnership.lockPath = lockPath
			persistenceOwnership.note = note
		}
	}
	persistenceOwnership.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			persistenceOwnership.mu.Lock()
			switch mode {
			case persistenceModePrimaryOwner:
				if persistenceOwnership.primaryCount > 0 {
					persistenceOwnership.primaryCount--
				}
			case persistenceModeSecondaryReadonly:
				if persistenceOwnership.secondaryCount > 0 {
					persistenceOwnership.secondaryCount--
				}
			case persistenceModeEphemeralReadonly:
				if persistenceOwnership.ephemeralCount > 0 {
					persistenceOwnership.ephemeralCount--
				}
			}
			if persistenceOwnership.primaryCount == 0 && persistenceOwnership.secondaryCount == 0 && persistenceOwnership.ephemeralCount == 0 {
				persistenceOwnership.mode = ""
				persistenceOwnership.ownerPID = 0
				persistenceOwnership.ownerAddr = ""
				persistenceOwnership.lockPath = ""
				persistenceOwnership.note = ""
			}
			persistenceOwnership.mu.Unlock()
		})
	}
}

func resetPersistenceOwnership() {
	persistenceOwnership.mu.Lock()
	persistenceOwnership.primaryCount = 0
	persistenceOwnership.ephemeralCount = 0
	persistenceOwnership.secondaryCount = 0
	persistenceOwnership.mode = ""
	persistenceOwnership.ownerPID = 0
	persistenceOwnership.ownerAddr = ""
	persistenceOwnership.lockPath = ""
	persistenceOwnership.note = ""
	persistenceOwnership.mu.Unlock()
}

func currentPersistenceOwnership() (mode string, writable bool, ownerPID int, ownerAddr, lockPath, note string) {
	persistenceOwnership.mu.RLock()
	defer persistenceOwnership.mu.RUnlock()
	if persistenceOwnership.primaryCount > 0 {
		return persistenceOwnership.mode, true, persistenceOwnership.ownerPID, persistenceOwnership.ownerAddr, persistenceOwnership.lockPath, persistenceOwnership.note
	}
	if persistenceOwnership.secondaryCount > 0 || persistenceOwnership.ephemeralCount > 0 {
		return persistenceOwnership.mode, false, persistenceOwnership.ownerPID, persistenceOwnership.ownerAddr, persistenceOwnership.lockPath, persistenceOwnership.note
	}
	// Standalone CLI commands / unit tests outside server ownership retain direct disk writes.
	return "", true, 0, "", "", ""
}

func isStatePersistenceWritable() bool {
	_, writable, _, _, _, _ := currentPersistenceOwnership()
	return writable
}

func currentPersistenceMode() string {
	mode, _, _, _, _, _ := currentPersistenceOwnership()
	return mode
}

func resetPersistenceHealth() {
	persistenceHealth.mu.Lock()
	persistenceHealth.lastSuccessAt = time.Time{}
	persistenceHealth.lastAttemptAt = time.Time{}
	persistenceHealth.stores = make(map[string]*storePersistenceInternal)
	persistenceHealth.mu.Unlock()
	resetPersistenceOwnership()
}

func persistenceHealthSnapshot() telemetry.PersistenceHealth {
	persistenceHealth.mu.RLock()
	out := telemetry.PersistenceHealth{
		Status: "ok",
	}
	if !persistenceHealth.lastSuccessAt.IsZero() {
		out.LastSuccessAt = persistenceHealth.lastSuccessAt.Format(time.RFC3339)
	}
	if !persistenceHealth.lastAttemptAt.IsZero() {
		out.LastAttemptAt = persistenceHealth.lastAttemptAt.Format(time.RFC3339)
	}
	if len(persistenceHealth.stores) > 0 {
		out.Stores = make(map[string]telemetry.StorePersistenceHealth, len(persistenceHealth.stores))
	}
	storeOrder := []string{"ledger", "savings", "audit_history"}
	seen := make(map[string]bool, len(persistenceHealth.stores))
	for _, k := range storeOrder {
		if _, ok := persistenceHealth.stores[k]; ok {
			seen[k] = true
		}
	}
	for k := range persistenceHealth.stores {
		if !seen[k] {
			storeOrder = append(storeOrder, k)
		}
	}
	hasAnyError := false
	hasSevereError := false
	for _, k := range storeOrder {
		st, ok := persistenceHealth.stores[k]
		if !ok || st == nil {
			continue
		}
		out.FailedReads += st.failedReads
		out.FailedWrites += st.failedWrites
		stStatus := "ok"
		if st.loadError != "" || st.writeError != "" {
			hasAnyError = true
			if st.consecWriteFails >= 3 || st.consecReadFails >= 3 ||
				(st.writeError != "" && st.lastWriteAt.IsZero()) ||
				(st.loadError != "" && st.lastLoadAt.IsZero()) {
				stStatus = "error"
				hasSevereError = true
			} else {
				stStatus = "degraded"
			}
		}
		if st.loadError != "" && out.LoadError == "" {
			out.LoadError = st.loadError
		}
		if st.writeError != "" && out.WriteError == "" {
			out.WriteError = st.writeError
		}
		sh := telemetry.StorePersistenceHealth{
			Status:       stStatus,
			LoadError:    st.loadError,
			WriteError:   st.writeError,
			FailedReads:  st.failedReads,
			FailedWrites: st.failedWrites,
		}
		if !st.lastLoadAt.IsZero() {
			sh.LastLoadAt = st.lastLoadAt.Format(time.RFC3339)
		}
		if !st.lastWriteAt.IsZero() {
			sh.LastWriteAt = st.lastWriteAt.Format(time.RFC3339)
		}
		out.Stores[k] = sh
	}
	if hasAnyError {
		if hasSevereError || persistenceHealth.lastSuccessAt.IsZero() {
			out.Status = "error"
		} else {
			out.Status = "degraded"
		}
		if out.WriteError != "" {
			out.LastError = out.WriteError
		} else {
			out.LastError = out.LoadError
		}
	}
	persistenceHealth.mu.RUnlock()
	mode, writable, ownerPID, ownerAddr, lockPath, note := currentPersistenceOwnership()
	if mode != "" {
		out.Mode = mode
		writableCopy := writable
		out.Writable = &writableCopy
		out.OwnerPID = ownerPID
		out.OwnerAddr = ownerAddr
		out.LockPath = lockPath
		out.Note = note
	}
	if writable {
		out.PendingEvents = costLedger.PendingEvents() + savingsHistory.pendingEventsCount()
	}
	return out
}

func ledgerFilePath() string {
	const localFile = "babel.ledger.json"
	if hasLocalWorkspaceConfig() {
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
	if err == nil {
		telemetryBus.SeedCallIDs(costLedger.AcceptedCallIDs())
	}
	recordPersistenceRead("ledger_load", err)
	return err
}

func loadCostLedger() {
	_ = loadCostLedgerErr()
}

func saveCostLedgerErr() error {
	if !isStatePersistenceWritable() {
		return nil
	}
	ledgerPersistMu.Lock()
	defer ledgerPersistMu.Unlock()
	wrote, err := costLedger.SaveWithStatus(ledgerFilePath())
	recordPersistenceWrite("ledger_save", wrote, err)
	return err
}

func saveCostLedger() {
	_ = saveCostLedgerErr()
}

func resetAllTelemetryState() {
	telemetryBus.ResetDedup()
	_ = costLedger.Reset()
	if sessionLedger != nil {
		_ = sessionLedger.Reset()
	}
	dryRunLab.Reset(time.Now())
	savingsHistory.reset()
	resetPersistenceHealth()
}
