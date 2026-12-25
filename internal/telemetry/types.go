package telemetry

import (
	"math"
	"strings"
	"time"
)

// ReasonCode classifies why a request or block was adopted or kept as original.
type ReasonCode string

const (
	ReasonAdoptedLocal             ReasonCode = "adopted_local"
	ReasonAdoptedCache             ReasonCode = "adopted_cache"
	ReasonAdoptedLLM               ReasonCode = "adopted_llm"
	ReasonAdoptedDistill           ReasonCode = "adopted_distill"
	ReasonDryRun                   ReasonCode = "dry_run"
	ReasonTooShort                 ReasonCode = "too_short"
	ReasonFirstSeenWarmup          ReasonCode = "first_seen_warmup"
	ReasonUpstreamCachePrefixGuard ReasonCode = "upstream_cache_prefix_guard"
	ReasonCandidateLongerOrLowGain ReasonCode = "candidate_longer_or_low_gain"
	ReasonValidationFailedFallback ReasonCode = "validation_failed_fallback"
	ReasonBudgetTimeout            ReasonCode = "budget_timeout"
	ReasonCompilerUnconfigured     ReasonCode = "compiler_unconfigured"
	ReasonCircuitOpen              ReasonCode = "circuit_open"
	ReasonRateLimited              ReasonCode = "rate_limited"
	ReasonCompilerError            ReasonCode = "compiler_error"
	ReasonWarmupCooldown           ReasonCode = "warmup_cooldown"
	ReasonWarmupQueueFull          ReasonCode = "warmup_queue_full"
	ReasonAuditFormatError         ReasonCode = "audit_format_error"
	ReasonNonProseSkipped          ReasonCode = "non_prose_skipped"
	ReasonOversize                 ReasonCode = "oversize"
	ReasonUpstreamError            ReasonCode = "upstream_error"
	ReasonPassthroughPolicy        ReasonCode = "passthrough_policy"
)

// ReasonMeta returns the concise human-readable label and default explanation for a ReasonCode.
func ReasonMeta(code ReasonCode) (label string, defaultDetail string) {
	switch code {
	case ReasonAdoptedLocal:
		return "本地压缩", "已通过本地确定性压缩缩短文本（<1ms），零模型调用开销"
	case ReasonAdoptedCache:
		return "缓存命中", "复用已通过校验的历史编译缓存，低延迟完成压缩"
	case ReasonAdoptedLLM:
		return "LLM 编译", "通过编译模型语义压缩并通过校验门禁，已采纳候选结果"
	case ReasonAdoptedDistill:
		return "历史蒸馏", "历史工具返回已完成无损/分代蒸馏，减少重复上下文"
	case ReasonDryRun:
		return "Dry-Run 观察", "处于 Dry-Run 实验模式：仅测算潜在可省空间，已原样转发原文"
	case ReasonTooShort:
		return "文本太短", "提示词长度未达到最小压缩阈值，已保留原文直通"
	case ReasonFirstSeenWarmup:
		return "首次出现", "首次出现的内容已进入后台预热队列，后续重复请求可命中缓存"
	case ReasonUpstreamCachePrefixGuard:
		return "缓存前缀保护", "为保持上游 Prompt Cache 前缀命中，本次保留原文"
	case ReasonCandidateLongerOrLowGain:
		return "编译后更长", "候选结果未缩短或收益不足，已自动放弃并保留原文"
	case ReasonValidationFailedFallback:
		return "校验失败", "部分字面量、数值或语义约束未通过校验，已自动回退原文"
	case ReasonBudgetTimeout:
		return "预算超时", "超过当前编译时间预算，已自动回退原文并直通上游"
	case ReasonCompilerUnconfigured:
		return "编译模型未配置", "未配置编译模型凭据，当前仅启用本地确定性压缩"
	case ReasonCircuitOpen:
		return "熔断直通", "编译器熔断器处于 OPEN 状态，已自动跳过编译并保留原文"
	case ReasonRateLimited:
		return "编译触发限流", "编译模型触发 429 限流（AIMD 已降并发退避，未熔断），本次保留原文"
	case ReasonCompilerError:
		return "编译请求失败", "编译模型网络或服务端调用失败，已自动回退原文"
	case ReasonWarmupCooldown:
		return "预热冷却中", "相同内容近期编译失败处于冷却期，跳过后台预热并保留原文"
	case ReasonWarmupQueueFull:
		return "预热队列已满", "后台预热队列已满已丢弃本次预热，保留原文直通"
	case ReasonAuditFormatError:
		return "审计格式异常", "校验模型返回非预期格式，安全回退原文"
	case ReasonNonProseSkipped:
		return "非自然语言载荷", "检测到纯代码或 JSON 载荷，跳过编译以保障结构完整性"
	case ReasonOversize:
		return "超出编译上限", "请求正文超过编译缓冲上限，已流式直通上游"
	case ReasonUpstreamError:
		return "上游请求失败", "上游返回非 2xx 或连接中断，本次未计入有效节省"
	default:
		return "原文透传", "按当前策略保留原文直通上游"
	}
}

// IsNotCompressedReason reports whether a ReasonCode belongs in the Why Not Compressed distribution.
func IsNotCompressedReason(code ReasonCode) bool {
	switch code {
	case ReasonAdoptedLocal, ReasonAdoptedCache, ReasonAdoptedLLM, ReasonAdoptedDistill, ReasonDryRun, "":
		return false
	default:
		return true
	}
}

// ClassifyReason derives a structured ReasonCode from legacy decision/strategy/reason strings.
func ClassifyReason(decision, strategy, reason string, cacheHit bool) ReasonCode {
	d := strings.ToLower(strings.TrimSpace(decision))
	s := strings.ToLower(strings.TrimSpace(strategy))
	r := strings.ToLower(strings.TrimSpace(reason))

	switch d {
	case "dry_run_would_adopt", "dry_run", "dry-run", "dry-run-hit":
		return ReasonDryRun
	case "budget_timeout":
		return ReasonBudgetTimeout
	case "oversize":
		return ReasonOversize
	case "upstream_error", "canceled":
		return ReasonUpstreamError
	case "local_fast":
		if strings.Contains(s, "distill") || strings.Contains(r, "蒸馏") {
			return ReasonAdoptedDistill
		}
		return ReasonAdoptedLocal
	case "adopted":
		if cacheHit || strings.Contains(s, "cache") {
			return ReasonAdoptedCache
		}
		if strings.Contains(s, "distill") || strings.Contains(r, "蒸馏") {
			return ReasonAdoptedDistill
		}
		if strings.Contains(s, "local") {
			return ReasonAdoptedLocal
		}
		return ReasonAdoptedLLM
	}

	switch {
	case s == "short_prompt" || strings.Contains(r, "最小压缩阈值") || strings.Contains(r, "短于") || strings.Contains(r, "太短"):
		return ReasonTooShort
	case s == "rate_limited" || strings.Contains(r, "429") || strings.Contains(r, "限流"):
		return ReasonRateLimited
	case s == "warmup_cooldown" || strings.Contains(r, "冷却"):
		return ReasonWarmupCooldown
	case s == "warmup_queue_full" || strings.Contains(r, "预热队列已满"):
		return ReasonWarmupQueueFull
	case s == "audit_format_error" || strings.Contains(r, "审计格式") || strings.Contains(r, "非预期格式"):
		return ReasonAuditFormatError
	case s == "compiler_error":
		return ReasonCompilerError
	case s == "async_warmup" || strings.Contains(r, "预热") || strings.Contains(r, "首次出现") || strings.Contains(r, "warmup"):
		return ReasonFirstSeenWarmup
	case s == "cache_protected" || strings.Contains(r, "cache_control") || strings.Contains(r, "prompt_cache_key") || strings.Contains(r, "缓存前缀"):
		return ReasonUpstreamCachePrefixGuard
	case s == "circuit_open" || (strings.Contains(r, "熔断") && !strings.Contains(r, "未熔断")):
		return ReasonCircuitOpen
	case s == "budget_timeout" || strings.Contains(r, "预算耗尽") || strings.Contains(r, "超时"):
		return ReasonBudgetTimeout
	case s == "non_prose" || strings.Contains(r, "纯 json") || strings.Contains(r, "代码块载荷"):
		return ReasonNonProseSkipped
	case strings.Contains(r, "未配置编译") || strings.Contains(r, "未设置 api key") || strings.Contains(r, "缺少 api key") || s == "compiler_unconfigured":
		return ReasonCompilerUnconfigured
	case strings.Contains(r, "校验") || strings.Contains(r, "门禁") || strings.Contains(r, "审计未通过") || strings.Contains(r, "回退原文") && strings.Contains(r, "约束"):
		return ReasonValidationFailedFallback
	case strings.Contains(r, "未缩短") || strings.Contains(r, "更长") || strings.Contains(r, "收益不足") || strings.Contains(r, "无可省空间"):
		return ReasonCandidateLongerOrLowGain
	case d == "bypass" || s == "bypass" || s == "developer_skipped":
		return ReasonPassthroughPolicy
	default:
		return ReasonPassthroughPolicy
	}
}

// ProxyMode defines the explicit transparent proxy operating mode.
type ProxyMode string

const (
	ProxyModeActive      ProxyMode = "active"
	ProxyModeDryRun      ProxyMode = "dry_run"
	ProxyModePassthrough ProxyMode = "passthrough"
)

// ExperimentState defines the Dry-Run Lab experiment lifecycle independently from ProxyMode.
type ExperimentState string

const (
	ExperimentIdle      ExperimentState = "idle"
	ExperimentRunning   ExperimentState = "running"
	ExperimentCompleted ExperimentState = "completed"
)

// ModelCallPurpose classifies why a Babel-side model invocation was made.
type ModelCallPurpose string

const (
	PurposeProxySyncCompile  ModelCallPurpose = "proxy_sync_compile"
	PurposeProxyAsyncWarmup  ModelCallPurpose = "proxy_async_warmup"
	PurposeValidator         ModelCallPurpose = "validator"
	PurposeReader            ModelCallPurpose = "reader"
	PurposeFallbackCompile   ModelCallPurpose = "fallback_compile"
	PurposeManualWorkbench   ModelCallPurpose = "manual_workbench"
	PurposeDryRunCompile     ModelCallPurpose = "dry_run_compile"
)

// IsLiveOperatingCost reports whether this model call purpose is a live proxy operating cost
// (and therefore deducted from live proxy gross savings).
func (p ModelCallPurpose) IsLiveOperatingCost() bool {
	switch p {
	case PurposeProxySyncCompile, PurposeProxyAsyncWarmup, PurposeFallbackCompile, PurposeValidator, PurposeReader:
		return true
	default:
		return false
	}
}

// PricingBasis indicates how a USD rate snapshot was determined.
const (
	PricingBasisModelSnapshot   = "model_snapshot"
	PricingBasisProfileEstimate = "profile_estimate"
	PricingBasisMixed           = "mixed"
	PricingBasisPartialUnknown  = "partial_unknown"
	PricingBasisUnknown         = "unknown"
)

// MeteringQuality describes the provenance of each metering component rather than
// collapsing counterfactual tokenizer counts into a single optimistic boolean.
type MeteringQuality struct {
	Original string `json:"original"` // provider | tokenizer | heuristic | unknown
	Sent     string `json:"sent"`     // provider | tokenizer | heuristic | unknown
	Savings  string `json:"savings"`  // derived | estimated
	Pricing  string `json:"pricing"`  // model_snapshot | profile_estimate | mixed | partial_unknown | unknown
}

// OperatingCostBreakdown exposes non-overlapping USD cost slices across all Babel model roles.
// Live proxy operating cost = SyncCompileUSD + AsyncWarmupUSD + FallbackCompileUSD + ValidatorUSD + ReaderUSD.
// ManualWorkbenchUSD and DryRunUSD are tracked independently and never deducted from live proxy net savings.
type OperatingCostBreakdown struct {
	SyncCompileUSD     float64 `json:"sync_compile_usd"`
	AsyncWarmupUSD     float64 `json:"async_warmup_usd"`
	FallbackCompileUSD float64 `json:"fallback_compile_usd"`
	ValidatorUSD       float64 `json:"validator_usd"`
	ReaderUSD          float64 `json:"reader_usd"`
	ManualWorkbenchUSD float64 `json:"manual_workbench_usd"`
	DryRunUSD          float64 `json:"dry_run_usd"`
}

// LiveTotal returns the sum of all live proxy operating cost components.
func (b OperatingCostBreakdown) LiveTotal() float64 {
	return b.SyncCompileUSD + b.AsyncWarmupUSD + b.FallbackCompileUSD + b.ValidatorUSD + b.ReaderUSD
}

// CompilerLiveTotal returns live proxy compiler spend (sync + async warmup + fallback).
func (b OperatingCostBreakdown) CompilerLiveTotal() float64 {
	return b.SyncCompileUSD + b.AsyncWarmupUSD + b.FallbackCompileUSD
}

// ValidatorLiveTotal returns live proxy validation spend (auditor/comparator + reader).
func (b OperatingCostBreakdown) ValidatorLiveTotal() float64 {
	return b.ValidatorUSD + b.ReaderUSD
}

// Rounded returns a copy with microdollar rounding for stable JSON display.
func (b OperatingCostBreakdown) Rounded() OperatingCostBreakdown {
	return OperatingCostBreakdown{
		SyncCompileUSD:     RoundUSD(b.SyncCompileUSD),
		AsyncWarmupUSD:     RoundUSD(b.AsyncWarmupUSD),
		FallbackCompileUSD: RoundUSD(b.FallbackCompileUSD),
		ValidatorUSD:       RoundUSD(b.ValidatorUSD),
		ReaderUSD:          RoundUSD(b.ReaderUSD),
		ManualWorkbenchUSD: RoundUSD(b.ManualWorkbenchUSD),
		DryRunUSD:          RoundUSD(b.DryRunUSD),
	}
}

// StorePersistenceHealth exposes separated read (load) vs write health for a single persistent store.
type StorePersistenceHealth struct {
	Status       string `json:"status"` // ok | degraded | error
	LoadError    string `json:"load_error,omitempty"`
	WriteError   string `json:"write_error,omitempty"`
	LastLoadAt   string `json:"last_load_at,omitempty"`
	LastWriteAt  string `json:"last_write_at,omitempty"`
	FailedReads  uint64 `json:"failed_reads"`
	FailedWrites uint64 `json:"failed_writes"`
}

// PersistenceHealth exposes real disk persistence status for cost ledger, savings history, and audit history.
type PersistenceHealth struct {
	Status        string                            `json:"status"` // ok | degraded | error
	Mode          string                            `json:"mode,omitempty"`
	Writable      *bool                             `json:"writable,omitempty"`
	OwnerPID      int                               `json:"owner_pid,omitempty"`
	OwnerAddr     string                            `json:"owner_addr,omitempty"`
	LockPath      string                            `json:"lock_path,omitempty"`
	Note          string                            `json:"note,omitempty"`
	LastSuccessAt string                            `json:"last_success_at,omitempty"`
	LastAttemptAt string                            `json:"last_attempt_at,omitempty"`
	FailedReads   uint64                            `json:"failed_reads"`
	FailedWrites  uint64                            `json:"failed_writes"`
	LoadError     string                            `json:"load_error,omitempty"`
	WriteError    string                            `json:"write_error,omitempty"`
	LastError     string                            `json:"last_error,omitempty"`
	PendingEvents int                               `json:"pending_events"`
	Stores        map[string]StorePersistenceHealth `json:"stores,omitempty"`
}

// BlockReason records a structured per-block compression decision without parsing prose.
type BlockReason struct {
	Role             string     `json:"role"`
	Strategy         string     `json:"strategy"`
	ReasonCode       ReasonCode `json:"reason_code"`
	ReasonLabel      string     `json:"reason_label"`
	ValidationMethod string     `json:"validation_method,omitempty"`
	OrigTokens       int        `json:"orig_tokens,omitempty"`
	SavedTokens      int        `json:"saved_tokens,omitempty"`
}

// ValidationAttempt records an individual validation or repair attempt inside the validate stage.
type ValidationAttempt struct {
	Attempt    int      `json:"attempt"`
	Method     string   `json:"method"`
	Status     string   `json:"status"` // passed | failed | repaired
	DurationMs float64  `json:"duration_ms,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	Issues     []string `json:"issues,omitempty"`
}

// StageTiming records the real execution observation and duration of a single pipeline stage.
type StageTiming struct {
	Name             string              `json:"name"`
	Label            string              `json:"label"`
	Executed         bool                `json:"executed"`
	Status           string              `json:"status"` // passed | failed | skipped | not_applicable | reused_validation | unknown
	StartOffsetMs    float64             `json:"start_offset_ms,omitempty"`
	DurationMs       float64             `json:"duration_ms"`
	Method           string              `json:"method,omitempty"`
	Detail           string              `json:"detail,omitempty"`
	Evidence         []string            `json:"evidence,omitempty"`
	Attempts         []ValidationAttempt `json:"attempts,omitempty"`
	FinalDisposition string              `json:"final_disposition,omitempty"`
}

// PricingSnapshot captures per-1M USD pricing at the exact moment a request or model call completes.
// Cost calculations MUST always use the recorded snapshot rather than current config.
type PricingSnapshot struct {
	ConsumerInputUSDPer1M  float64 `json:"consumer_input_usd_per_1m"`
	CompilerInputUSDPer1M  float64 `json:"compiler_input_usd_per_1m"`
	CompilerOutputUSDPer1M float64 `json:"compiler_output_usd_per_1m"`
	CacheReadDiscount      float64 `json:"cache_read_discount"`
	Configured             bool    `json:"configured,omitempty"`
	ConsumerConfigured     bool    `json:"consumer_pricing_configured,omitempty"`
	CompilerConfigured     bool    `json:"compiler_pricing_configured,omitempty"`
}

// HasConsumerPricing reports whether an upstream consumer USD rate is configured in this snapshot.
func (p PricingSnapshot) HasConsumerPricing() bool {
	return p.ConsumerConfigured || p.ConsumerInputUSDPer1M > 0
}

// HasCompilerPricing reports whether compiler/validator model-call USD pricing is known in this snapshot
// (either a positive compiler rate, explicit CompilerConfigured=true such as a $0.00 local model,
// or a legacy Configured=true model-call snapshot with no consumer-only rate).
func (p PricingSnapshot) HasCompilerPricing() bool {
	if p.CompilerConfigured || p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0 {
		return true
	}
	return p.Configured && !p.ConsumerConfigured && p.ConsumerInputUSDPer1M <= 0
}

// HasPricing reports whether any USD rate is configured in this snapshot.
func (p PricingSnapshot) HasPricing() bool {
	return p.Configured || p.ConsumerConfigured || p.CompilerConfigured ||
		p.ConsumerInputUSDPer1M > 0 || p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0
}

// ModelCallCompleted is an independent cost event emitted directly at each actual Babel-side
// LLM invocation site (sync compile, async warmup, fallback, validator, reader, workbench, dry-run).
type ModelCallCompleted struct {
	CallID             string           `json:"call_id"`
	RequestID          string           `json:"request_id,omitempty"`
	JobID              string           `json:"job_id,omitempty"`
	DryRunExperimentID string           `json:"dry_run_experiment_id,omitempty"`
	ClientName         string           `json:"client_name,omitempty"`
	UpstreamModel      string           `json:"upstream_model,omitempty"`
	Purpose            ModelCallPurpose `json:"purpose"`
	Profile            string           `json:"profile,omitempty"`
	Model              string           `json:"model,omitempty"`
	InputTokens        int64            `json:"input_tokens"`
	OutputTokens       int64            `json:"output_tokens"`
	Pricing            PricingSnapshot  `json:"pricing"`
	CostUSD            float64          `json:"cost_usd"`
	PricingBasis       string           `json:"pricing_basis"` // model_snapshot | profile_estimate | unknown
	Timestamp          time.Time        `json:"timestamp"`
}

// Normalize enforces accounting invariants and computes CostUSD from the call's own pricing snapshot.
func (m *ModelCallCompleted) Normalize() {
	if m.Timestamp.IsZero() {
		m.Timestamp = time.Now()
	}
	if m.InputTokens < 0 {
		m.InputTokens = 0
	}
	if m.OutputTokens < 0 {
		m.OutputTokens = 0
	}
	if m.Purpose == "" {
		m.Purpose = PurposeProxySyncCompile
	}
	if m.Pricing.ConsumerInputUSDPer1M > 0 {
		m.Pricing.ConsumerConfigured = true
	}
	hasCompPricing := m.Pricing.HasCompilerPricing()
	if hasCompPricing {
		m.Pricing.CompilerConfigured = true
		m.Pricing.Configured = true
	}
	if m.PricingBasis == "" {
		if hasCompPricing {
			m.PricingBasis = PricingBasisProfileEstimate
		} else {
			m.PricingBasis = PricingBasisUnknown
		}
	}
	if m.CostUSD <= 0 && hasCompPricing {
		m.CostUSD = (float64(m.InputTokens)*m.Pricing.CompilerInputUSDPer1M + float64(m.OutputTokens)*m.Pricing.CompilerOutputUSDPer1M) / 1e6
	}
	if m.CostUSD < 0 {
		m.CostUSD = 0
	}
}

// MeteringDetail carries per-request token and USD accounting for the Request Inspector.
type MeteringDetail struct {
	OriginalTokens              int64            `json:"original_tokens"`
	MeasuredContentTokens       int64            `json:"measured_content_tokens,omitempty"`
	EstimatedFullOriginalTokens int64            `json:"estimated_full_original_tokens,omitempty"`
	DenominatorNote             string           `json:"denominator_note,omitempty"`
	SentTokens                  int64            `json:"sent_tokens"`
	CandidateTokens             int64            `json:"candidate_tokens,omitempty"`
	SavedTokens                 int64            `json:"saved_tokens"`
	UpstreamPromptTokens   int64            `json:"upstream_prompt_tokens,omitempty"`
	CompilerInputTokens    int64            `json:"compiler_input_tokens"`
	CompilerOutputTokens   int64            `json:"compiler_output_tokens"`
	ValidatorInputTokens   int64            `json:"validator_input_tokens"`
	ValidatorOutputTokens  int64            `json:"validator_output_tokens"`
	Precision              string           `json:"precision"` // exact | mixed | estimated
	MeteringQuality        *MeteringQuality `json:"metering_quality,omitempty"`
	PricingBasis           string           `json:"pricing_basis,omitempty"`
	PricingSnapshot        *PricingSnapshot `json:"pricing_snapshot,omitempty"`
	PricingAvailable       bool             `json:"pricing_available"`
	GrossSavedUSD          float64          `json:"gross_saved_usd"`
	CompilerCostUSD        float64          `json:"compiler_cost_usd"`
	ValidatorCostUSD       float64          `json:"validator_cost_usd"`
	NetSavedUSD            float64          `json:"net_saved_usd"`
	PotentialGrossSavedUSD *float64         `json:"potential_gross_saved_usd,omitempty"`
	PotentialNetSavedUSD   *float64         `json:"potential_net_saved_usd,omitempty"`
}

// RequestCompleted is the single source of truth event emitted ONCE per proxy request
// after the final upstream outcome is known.
type RequestCompleted struct {
	RequestID          string    `json:"request_id"`
	DryRunExperimentID string    `json:"dry_run_experiment_id,omitempty"`
	Timestamp          time.Time `json:"timestamp"`

	Protocol      string `json:"protocol"`       // openai | responses | anthropic | gemini
	ClientName    string `json:"client_name"`    // Claude Code | Codex | Gemini CLI | OpenAI SDK | Unknown
	Profile       string `json:"profile"`
	UpstreamModel string `json:"upstream_model"`

	Outcome           string `json:"outcome"`            // adopted | local_fast | passthrough | dry_run | budget_timeout | bypass | oversize | upstream_error | canceled
	Mode              string `json:"mode"`               // live | dry_run
	Strategy          string `json:"strategy"`           // local_fast | cache | llm | distill | passthrough | ...
	CompressionSource string `json:"compression_source"` // local | llm | passthrough
	CacheHit          bool   `json:"cache_hit"`
	Unmetered         bool   `json:"unmetered,omitempty"`

	UpstreamStatus int  `json:"upstream_status"`
	UpstreamOK     bool `json:"upstream_ok"`

	ReasonCode   ReasonCode    `json:"reason_code"`
	ReasonLabel  string        `json:"reason_label"`
	ReasonDetail string        `json:"reason_detail,omitempty"`
	BlockReasons []BlockReason `json:"block_reasons,omitempty"`

	// Request-level token accounting (never mixed with block-level sub-counts).
	OriginalTokens int64 `json:"original_tokens"`
	SentTokens     int64 `json:"sent_tokens"`
	// SavedTokens is realized savings for live succeeded requests, or potential savings when Mode == "dry_run".
	SavedTokens          int64 `json:"saved_tokens"`
	LocalFastSavedTokens int64 `json:"local_fast_saved_tokens,omitempty"`

	UpstreamPromptTokens        int64 `json:"upstream_prompt_tokens,omitempty"`
	UpstreamCachedTokens        int64 `json:"upstream_cached_tokens,omitempty"`
	UpstreamCacheCreationTokens int64 `json:"upstream_cache_creation_tokens,omitempty"`

	CompilerInputTokens   int64 `json:"compiler_input_tokens"`
	CompilerOutputTokens  int64 `json:"compiler_output_tokens"`
	ValidatorInputTokens  int64 `json:"validator_input_tokens"`
	ValidatorOutputTokens int64 `json:"validator_output_tokens"`

	// ModelCallsAccounted marks that individual ModelCallCompleted events already booked
	// this request's compiler/validator spend into the cost ledger, preventing double-counting.
	// CompilerCostUSD / ValidatorCostUSD carry the exact per-request summed USD for display & model attribution.
	ModelCallsAccounted bool    `json:"model_calls_accounted,omitempty"`
	CompilerCostUSD     float64 `json:"compiler_cost_usd,omitempty"`
	ValidatorCostUSD    float64 `json:"validator_cost_usd,omitempty"`

	ExactMetering   bool            `json:"exact_metering"`
	MeteringQuality MeteringQuality `json:"metering_quality,omitempty"`
	TokenEncoding   string          `json:"token_encoding,omitempty"`
	PricingBasis    string          `json:"pricing_basis,omitempty"`
	PricingSnapshot PricingSnapshot `json:"pricing_snapshot"`

	LatencyMs        int64         `json:"latency_ms"`
	CompileLatencyMs int64         `json:"compile_latency_ms"`
	Stages           []StageTiming `json:"stages,omitempty"`
}

// Normalize enforces the core accounting invariants on a RequestCompleted event:
// 1. Upstream failures never count as realized savings.
// 2. Dry-Run requests never mutate SentTokens away from OriginalTokens.
// 3. ReasonLabel is always populated from ReasonCode.
func (e *RequestCompleted) Normalize() {
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	if e.Mode == "" {
		e.Mode = "live"
	}
	if e.ClientName == "" {
		e.ClientName = "Unknown"
	}
	if e.UpstreamModel == "" {
		e.UpstreamModel = "unknown"
	}
	if e.OriginalTokens < 0 {
		e.OriginalTokens = 0
	}
	if e.SentTokens < 0 {
		e.SentTokens = 0
	}
	if e.SavedTokens < 0 {
		e.SavedTokens = 0
	}
	if e.LocalFastSavedTokens < 0 {
		e.LocalFastSavedTokens = 0
	}
	if e.LocalFastSavedTokens > e.OriginalTokens && e.OriginalTokens > 0 {
		e.LocalFastSavedTokens = e.OriginalTokens
	}
	// Hard invariant: failed or canceled upstream requests NEVER book realized savings.
	if !e.UpstreamOK || e.Outcome == "upstream_error" || e.Outcome == "canceled" {
		e.UpstreamOK = false
		if e.Mode != "dry_run" {
			e.SavedTokens = 0
			e.SentTokens = e.OriginalTokens
		}
		if e.ReasonCode == "" {
			e.ReasonCode = ReasonUpstreamError
		}
	}
	// Hard invariant: dry-run forwards original unchanged; potential savings are tracked separately.
	if e.Mode == "dry_run" {
		e.SentTokens = e.OriginalTokens
		if e.SavedTokens > e.OriginalTokens && e.OriginalTokens > 0 {
			e.SavedTokens = e.OriginalTokens
		}
		if e.ReasonCode == "" {
			e.ReasonCode = ReasonDryRun
		}
	} else if e.UpstreamOK {
		if e.SavedTokens > e.OriginalTokens && e.OriginalTokens > 0 {
			e.SavedTokens = e.OriginalTokens
		}
		if e.OriginalTokens > 0 && e.SentTokens == 0 {
			e.SentTokens = e.OriginalTokens - e.SavedTokens
		}
	}
	if e.CompressionSource == "" {
		switch e.ReasonCode {
		case ReasonAdoptedLocal, ReasonAdoptedDistill:
			e.CompressionSource = "local"
		case ReasonAdoptedLLM, ReasonAdoptedCache:
			e.CompressionSource = "llm"
		default:
			if e.SavedTokens > 0 && (e.Mode == "live" || e.Mode == "dry_run") {
				if strings.Contains(strings.ToLower(e.Strategy), "local") || e.Outcome == "local_fast" || e.LocalFastSavedTokens > 0 {
					e.CompressionSource = "local"
				} else {
					e.CompressionSource = "llm"
				}
			} else {
				e.CompressionSource = "passthrough"
			}
		}
	}
	if e.ReasonCode == "" {
		e.ReasonCode = ClassifyReason(e.Outcome, e.Strategy, e.ReasonDetail, e.CacheHit)
	}
	if e.ReasonLabel == "" {
		label, defDetail := ReasonMeta(e.ReasonCode)
		e.ReasonLabel = label
		if e.ReasonDetail == "" {
			e.ReasonDetail = defDetail
		}
	}
	if e.PricingSnapshot.ConsumerInputUSDPer1M > 0 {
		e.PricingSnapshot.ConsumerConfigured = true
	}
	if e.PricingSnapshot.CompilerInputUSDPer1M > 0 || e.PricingSnapshot.CompilerOutputUSDPer1M > 0 {
		e.PricingSnapshot.CompilerConfigured = true
	}
	if e.PricingSnapshot.HasPricing() {
		e.PricingSnapshot.Configured = true
	}
	if e.PricingBasis == "" {
		if e.PricingSnapshot.HasPricing() {
			e.PricingBasis = PricingBasisProfileEstimate
		} else {
			e.PricingBasis = PricingBasisUnknown
		}
	}
	if e.OriginalTokens == 0 && (e.Outcome == "bypass" || e.Outcome == "oversize") {
		e.Unmetered = true
	}
	if e.MeteringQuality == (MeteringQuality{}) {
		origSrc := "heuristic"
		sentSrc := "heuristic"
		savingsSrc := "estimated"
		if e.Unmetered || e.OriginalTokens == 0 {
			origSrc = "unknown"
			sentSrc = "unknown"
		} else if e.ExactMetering {
			// Legacy callers/tests that explicitly set ExactMetering without MeteringQuality.
			origSrc = "provider"
			sentSrc = "provider"
			savingsSrc = "derived"
		} else {
			if e.TokenEncoding != "" && e.TokenEncoding != "estimate" {
				origSrc = "tokenizer"
				sentSrc = "tokenizer"
			}
			// Only label a stored token count "provider" when that exact stored value equals the provider count.
			if e.UpstreamPromptTokens > 0 && e.SentTokens == e.UpstreamPromptTokens {
				sentSrc = "provider"
				if e.SavedTokens == 0 && e.OriginalTokens == e.UpstreamPromptTokens {
					origSrc = "provider"
					savingsSrc = "derived"
				}
			}
		}
		e.MeteringQuality = MeteringQuality{
			Original: origSrc,
			Sent:     sentSrc,
			Savings:  savingsSrc,
			Pricing:  e.PricingBasis,
		}
	} else {
		if e.MeteringQuality.Pricing == "" {
			e.MeteringQuality.Pricing = e.PricingBasis
		}
		e.ExactMetering = e.MeteringQuality.Original == "provider" && e.MeteringQuality.Sent == "provider"
	}
}

// HasConsumerPricing reports whether a usable consumer input USD rate is available on this event.
func (e RequestCompleted) HasConsumerPricing() bool {
	if e.PricingSnapshot.HasConsumerPricing() {
		return true
	}
	return e.PricingBasis == PricingBasisModelSnapshot && e.PricingSnapshot.Configured && !e.PricingSnapshot.CompilerConfigured
}

// ComputePotentialCosts computes candidate Dry-Run monetary savings when consumer pricing is available,
// while leaving realized live savings strictly untouched (0 for Dry-Run).
func (e RequestCompleted) ComputePotentialCosts() (pricingAvailable bool, potentialGrossUSD, potentialNetUSD float64) {
	if !e.HasConsumerPricing() {
		return false, 0, 0
	}
	pricingAvailable = true
	if e.Mode != "dry_run" {
		return true, 0, 0
	}
	_, _, compilerCostUSD, validatorCostUSD, _, _ := e.ComputeCosts()
	potentialGrossUSD = float64(e.SavedTokens) * e.PricingSnapshot.ConsumerInputUSDPer1M / 1e6
	potentialNetUSD = potentialGrossUSD - compilerCostUSD - validatorCostUSD
	return true, potentialGrossUSD, potentialNetUSD
}

// ComputeCosts calculates request-time USD costs strictly from the event's PricingSnapshot
// (or exact per-model ModelCallCompleted totals when ModelCallsAccounted is true).
func (e RequestCompleted) ComputeCosts() (origCostUSD, grossSavedUSD, compilerCostUSD, validatorCostUSD, upstreamCacheSavedUSD, netSavedUSD float64) {
	p := e.PricingSnapshot
	if e.ModelCallsAccounted {
		compilerCostUSD = e.CompilerCostUSD
		validatorCostUSD = e.ValidatorCostUSD
	} else if p.HasPricing() {
		compilerCostUSD = (float64(e.CompilerInputTokens)*p.CompilerInputUSDPer1M + float64(e.CompilerOutputTokens)*p.CompilerOutputUSDPer1M) / 1e6
		validatorCostUSD = (float64(e.ValidatorInputTokens)*p.CompilerInputUSDPer1M + float64(e.ValidatorOutputTokens)*p.CompilerOutputUSDPer1M) / 1e6
	}
	if p.HasPricing() {
		origCostUSD = float64(e.OriginalTokens) * p.ConsumerInputUSDPer1M / 1e6
		if e.Mode == "live" && e.UpstreamOK {
			grossSavedUSD = float64(e.SavedTokens) * p.ConsumerInputUSDPer1M / 1e6
			upstreamCacheSavedUSD = float64(e.UpstreamCachedTokens) * p.ConsumerInputUSDPer1M * p.CacheReadDiscount / 1e6
		}
	}
	if e.Mode == "live" && e.UpstreamOK {
		netSavedUSD = grossSavedUSD - compilerCostUSD - validatorCostUSD
	} else if e.Mode == "live" && !e.UpstreamOK {
		netSavedUSD = -(compilerCostUSD + validatorCostUSD)
	}
	return origCostUSD, grossSavedUSD, compilerCostUSD, validatorCostUSD, upstreamCacheSavedUSD, netSavedUSD
}

// BuildMetering constructs the Inspector MeteringDetail from a normalized event.
func (e RequestCompleted) BuildMetering() MeteringDetail {
	e.Normalize()
	_, grossSavedUSD, compilerCostUSD, validatorCostUSD, _, netSavedUSD := e.ComputeCosts()
	pricingAvailable, potGrossUSD, potNetUSD := e.ComputePotentialCosts()
	precision := "estimated"
	if e.ExactMetering || (e.MeteringQuality.Original == "provider" && e.MeteringQuality.Sent == "provider") {
		precision = "exact"
	} else if e.MeteringQuality.Sent == "provider" || e.MeteringQuality.Original == "tokenizer" || e.MeteringQuality.Sent == "tokenizer" {
		precision = "mixed"
	}
	var snapCopy *PricingSnapshot
	if e.PricingSnapshot.HasPricing() {
		s := e.PricingSnapshot
		snapCopy = &s
	}
	mq := e.MeteringQuality
	candidateTokens := e.OriginalTokens - e.SavedTokens
	if candidateTokens < 0 {
		candidateTokens = 0
	}
	detail := MeteringDetail{
		OriginalTokens:        e.OriginalTokens,
		MeasuredContentTokens: e.OriginalTokens,
		SentTokens:            e.SentTokens,
		CandidateTokens:       candidateTokens,
		SavedTokens:           e.SavedTokens,
		UpstreamPromptTokens:  e.UpstreamPromptTokens,
		CompilerInputTokens:   e.CompilerInputTokens,
		CompilerOutputTokens:  e.CompilerOutputTokens,
		ValidatorInputTokens:  e.ValidatorInputTokens,
		ValidatorOutputTokens: e.ValidatorOutputTokens,
		Precision:             precision,
		MeteringQuality:       &mq,
		PricingBasis:          e.PricingBasis,
		PricingSnapshot:       snapCopy,
		PricingAvailable:      pricingAvailable,
		GrossSavedUSD:         RoundUSD(grossSavedUSD),
		CompilerCostUSD:       RoundUSD(compilerCostUSD),
		ValidatorCostUSD:      RoundUSD(validatorCostUSD),
		NetSavedUSD:           RoundUSD(netSavedUSD),
	}
	if e.Mode == "live" && e.UpstreamPromptTokens > 0 && e.SavedTokens > 0 {
		detail.EstimatedFullOriginalTokens = e.UpstreamPromptTokens + e.SavedTokens
		if e.OriginalTokens != detail.EstimatedFullOriginalTokens {
			detail.DenominatorNote = "original_tokens 为本地提取内容分母，sent_tokens 为上游实测总输入 Token；estimated_full_original_tokens (= sent + saved) 仅为推算全量原文，非双侧上游实测"
		}
	}
	if e.Mode == "dry_run" && pricingAvailable {
		pg := RoundUSD(potGrossUSD)
		pn := RoundUSD(potNetUSD)
		detail.PotentialGrossSavedUSD = &pg
		detail.PotentialNetSavedUSD = &pn
	}
	return detail
}

// CompileCompleted represents a manual prompt compiler workbench run,
// kept strictly separate from realized proxy savings.
type CompileCompleted struct {
	Timestamp             time.Time       `json:"timestamp"`
	Profile               string          `json:"profile,omitempty"`
	Model                 string          `json:"model,omitempty"`
	OriginalTokens        int64           `json:"original_tokens"`
	CompiledTokens        int64           `json:"compiled_tokens"`
	ReducedTokens         int64           `json:"reduced_tokens"`
	CompilerInputTokens   int64           `json:"compiler_input_tokens,omitempty"`
	CompilerOutputTokens  int64           `json:"compiler_output_tokens,omitempty"`
	ValidatorInputTokens  int64           `json:"validator_input_tokens,omitempty"`
	ValidatorOutputTokens int64           `json:"validator_output_tokens,omitempty"`
	ExactMetering         bool            `json:"exact_metering"`
	PricingSnapshot       PricingSnapshot `json:"pricing_snapshot"`
	CacheHit              bool            `json:"cache_hit,omitempty"`
	LatencyMs             int64           `json:"latency_ms,omitempty"`
}

// RoundUSD rounds USD figures to microdollar precision for stable JSON display.
func RoundUSD(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

// RoundPct rounds percentage values to 2 decimal places.
func RoundPct(v float64) float64 {
	return math.Round(v*100) / 100
}
