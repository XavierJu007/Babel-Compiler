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
	case s == "async_warmup" || strings.Contains(r, "预热") || strings.Contains(r, "首次出现") || strings.Contains(r, "warmup"):
		return ReasonFirstSeenWarmup
	case s == "cache_protected" || strings.Contains(r, "cache_control") || strings.Contains(r, "prompt_cache_key") || strings.Contains(r, "缓存前缀"):
		return ReasonUpstreamCachePrefixGuard
	case s == "circuit_open" || strings.Contains(r, "熔断"):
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

// StageTiming records the outcome and duration of a single compression pipeline stage.
type StageTiming struct {
	Name       string  `json:"name"`
	Label      string  `json:"label"`
	Status     string  `json:"status"` // ok | skipped | failed | fallback
	DurationMs float64 `json:"duration_ms"`
	Detail     string  `json:"detail,omitempty"`
}

// PricingSnapshot captures per-1M USD pricing at the exact moment a request completes.
// Cost calculations MUST always use the recorded snapshot rather than current config.
type PricingSnapshot struct {
	ConsumerInputUSDPer1M  float64 `json:"consumer_input_usd_per_1m"`
	CompilerInputUSDPer1M  float64 `json:"compiler_input_usd_per_1m"`
	CompilerOutputUSDPer1M float64 `json:"compiler_output_usd_per_1m"`
	CacheReadDiscount      float64 `json:"cache_read_discount"`
	Configured             bool    `json:"configured,omitempty"`
}

// HasPricing reports whether any non-zero USD rate is configured in this snapshot.
func (p PricingSnapshot) HasPricing() bool {
	return p.Configured || p.ConsumerInputUSDPer1M > 0 || p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0
}

// MeteringDetail carries per-request token and USD accounting for the Request Inspector.
type MeteringDetail struct {
	OriginalTokens       int64            `json:"original_tokens"`
	SentTokens           int64            `json:"sent_tokens"`
	SavedTokens          int64            `json:"saved_tokens"`
	CompilerInputTokens  int64            `json:"compiler_input_tokens"`
	CompilerOutputTokens int64            `json:"compiler_output_tokens"`
	ValidatorInputTokens int64            `json:"validator_input_tokens"`
	ValidatorOutputTokens int64           `json:"validator_output_tokens"`
	Precision            string           `json:"precision"` // exact | estimated
	PricingSnapshot      *PricingSnapshot `json:"pricing_snapshot,omitempty"`
	GrossSavedUSD        float64          `json:"gross_saved_usd"`
	CompilerCostUSD      float64          `json:"compiler_cost_usd"`
	ValidatorCostUSD     float64          `json:"validator_cost_usd"`
	NetSavedUSD          float64          `json:"net_saved_usd"`
}

// RequestCompleted is the single source of truth event emitted ONCE per proxy request
// after the final upstream outcome is known.
type RequestCompleted struct {
	RequestID string    `json:"request_id"`
	Timestamp time.Time `json:"timestamp"`

	Protocol      string `json:"protocol"`       // openai | responses | anthropic | gemini
	ClientName    string `json:"client_name"`    // Claude Code | Codex | Gemini CLI | OpenAI SDK | Unknown
	Profile       string `json:"profile"`
	UpstreamModel string `json:"upstream_model"`

	Outcome           string `json:"outcome"`            // adopted | local_fast | passthrough | dry_run | budget_timeout | bypass | oversize | upstream_error | canceled
	Mode              string `json:"mode"`               // live | dry_run
	Strategy          string `json:"strategy"`           // local_fast | cache | llm | distill | passthrough | ...
	CompressionSource string `json:"compression_source"` // local | llm | passthrough
	CacheHit          bool   `json:"cache_hit"`

	UpstreamStatus int  `json:"upstream_status"`
	UpstreamOK     bool `json:"upstream_ok"`

	ReasonCode   ReasonCode `json:"reason_code"`
	ReasonLabel  string     `json:"reason_label"`
	ReasonDetail string     `json:"reason_detail,omitempty"`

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

	ExactMetering   bool            `json:"exact_metering"`
	TokenEncoding   string          `json:"token_encoding,omitempty"`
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
	if e.PricingSnapshot.HasPricing() {
		e.PricingSnapshot.Configured = true
	}
}

// ComputeCosts calculates request-time USD costs strictly from the event's PricingSnapshot.
func (e RequestCompleted) ComputeCosts() (origCostUSD, grossSavedUSD, compilerCostUSD, validatorCostUSD, upstreamCacheSavedUSD, netSavedUSD float64) {
	p := e.PricingSnapshot
	if !p.HasPricing() {
		return 0, 0, 0, 0, 0, 0
	}
	origCostUSD = float64(e.OriginalTokens) * p.ConsumerInputUSDPer1M / 1e6
	compilerCostUSD = (float64(e.CompilerInputTokens)*p.CompilerInputUSDPer1M + float64(e.CompilerOutputTokens)*p.CompilerOutputUSDPer1M) / 1e6
	validatorCostUSD = (float64(e.ValidatorInputTokens)*p.CompilerInputUSDPer1M + float64(e.ValidatorOutputTokens)*p.CompilerOutputUSDPer1M) / 1e6
	if e.Mode == "live" && e.UpstreamOK {
		grossSavedUSD = float64(e.SavedTokens) * p.ConsumerInputUSDPer1M / 1e6
		upstreamCacheSavedUSD = float64(e.UpstreamCachedTokens) * p.ConsumerInputUSDPer1M * p.CacheReadDiscount / 1e6
		netSavedUSD = grossSavedUSD - compilerCostUSD - validatorCostUSD
	}
	return origCostUSD, grossSavedUSD, compilerCostUSD, validatorCostUSD, upstreamCacheSavedUSD, netSavedUSD
}

// BuildMetering constructs the Inspector MeteringDetail from a normalized event.
func (e RequestCompleted) BuildMetering() MeteringDetail {
	_, grossSavedUSD, compilerCostUSD, validatorCostUSD, _, netSavedUSD := e.ComputeCosts()
	precision := "estimated"
	if e.ExactMetering {
		precision = "exact"
	}
	var snapCopy *PricingSnapshot
	if e.PricingSnapshot.HasPricing() {
		s := e.PricingSnapshot
		snapCopy = &s
	}
	return MeteringDetail{
		OriginalTokens:        e.OriginalTokens,
		SentTokens:            e.SentTokens,
		SavedTokens:           e.SavedTokens,
		CompilerInputTokens:   e.CompilerInputTokens,
		CompilerOutputTokens:  e.CompilerOutputTokens,
		ValidatorInputTokens:  e.ValidatorInputTokens,
		ValidatorOutputTokens: e.ValidatorOutputTokens,
		Precision:             precision,
		PricingSnapshot:       snapCopy,
		GrossSavedUSD:         RoundUSD(grossSavedUSD),
		CompilerCostUSD:       RoundUSD(compilerCostUSD),
		ValidatorCostUSD:      RoundUSD(validatorCostUSD),
		NetSavedUSD:           RoundUSD(netSavedUSD),
	}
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
