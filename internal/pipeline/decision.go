package pipeline

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// Strategy identifies the compression strategy chosen for a block or request.
type Strategy string

const (
	StrategyPassthrough     Strategy = "passthrough"
	StrategyLocalFast       Strategy = "local_fast"
	StrategyLocalToolSchema Strategy = "local_tool_schema"
	StrategyDistill         Strategy = "tool_distill"
	StrategyCacheReuse      Strategy = "cache_hit"
	StrategyLLMCompile      Strategy = "llm_compile"
	StrategyAsyncWarmup     Strategy = "async_warmup"
	StrategyCacheProtected  Strategy = "cache_protected"
	StrategyShortPrompt     Strategy = "short_prompt"
	StrategyNonProse        Strategy = "non_prose"
	StrategyCircuitOpen     Strategy = "circuit_open"
	StrategyBudgetTimeout   Strategy = "budget_timeout"
	StrategyBypass          Strategy = "bypass"
	StrategyOversize        Strategy = "oversize"
)

// Outcome classifies the request-level compression result.
type Outcome string

const (
	OutcomeAdopted       Outcome = "adopted"
	OutcomeLocalFast     Outcome = "local_fast"
	OutcomePassthrough   Outcome = "kept_original"
	OutcomeDryRunHit     Outcome = "dry_run_would_adopt"
	OutcomeDryRunMiss    Outcome = "dry_run"
	OutcomeBudgetTimeout Outcome = "budget_timeout"
	OutcomeBypass        Outcome = "bypass"
	OutcomeOversize      Outcome = "oversize"
	OutcomeUpstreamError Outcome = "upstream_error"
	OutcomeCanceled      Outcome = "canceled"
)

// CompressionDecision is the structured output of the compression pipeline,
// replacing ad-hoc boolean flags with an inspectable, testable record.
type CompressionDecision struct {
	Strategy          Strategy                      `json:"strategy"`
	Outcome           Outcome                       `json:"outcome"`
	Reason            telemetry.ReasonCode          `json:"reason"`
	ReasonLabel       string                        `json:"reason_label"`
	ReasonDetail      string                        `json:"reason_detail"`
	CompressionSource string                        `json:"compression_source"` // local | llm | passthrough
	CacheHit          bool                          `json:"cache_hit"`
	Mutated           bool                          `json:"mutated"`
	DryRun            bool                          `json:"dry_run"`
	OriginalTokens    int                           `json:"original_tokens"`
	CandidateTokens   int                           `json:"candidate_tokens"`
	SavedTokens       int                           `json:"saved_tokens"`
	LocalFastSaved    int                           `json:"local_fast_saved"`
	Validation        verification.ValidationResult `json:"validation"`
	Latency           time.Duration                 `json:"latency"`
	Stages            []telemetry.StageTiming       `json:"stages"`
	WhyAdopted        []string                      `json:"why_adopted"`
}

// SavingsPct returns the compression percentage for this decision.
func (d CompressionDecision) SavingsPct() float64 {
	if d.OriginalTokens <= 0 || d.SavedTokens <= 0 {
		return 0
	}
	return math.Round(float64(d.SavedTokens)/float64(d.OriginalTokens)*1000) / 10
}

// BabelStatusHeader computes the diagnostic X-Babel-Status HTTP header value.
func (d CompressionDecision) BabelStatusHeader() string {
	switch d.Outcome {
	case OutcomeDryRunHit:
		return "dry-run-hit"
	case OutcomeDryRunMiss:
		return "dry-run"
	case OutcomeBudgetTimeout:
		return "budget_timeout"
	case OutcomeAdopted, OutcomeLocalFast:
		return "adopted"
	case OutcomeUpstreamError:
		return "upstream_error"
	case OutcomeBypass:
		return "bypass"
	case OutcomeOversize:
		return "oversize"
	default:
		if d.Reason == telemetry.ReasonValidationFailedFallback || d.Reason == telemetry.ReasonCandidateLongerOrLowGain {
			return "fallback"
		}
		return "passthrough"
	}
}

// BuildWhyAdopted produces concise, human-readable bullets for the Request Inspector
// explaining why the candidate was adopted or why the original was preserved,
// strictly grounded in real execution and validation facts.
func BuildWhyAdopted(d CompressionDecision) []string {
	var bullets []string
	if d.SavedTokens > 0 && (d.Outcome == OutcomeAdopted || d.Outcome == OutcomeLocalFast || d.Outcome == OutcomeDryRunHit) {
		pct := d.SavingsPct()
		switch d.Reason {
		case telemetry.ReasonAdoptedLocal:
			bullets = append(bullets, "命中确定性本地无损压缩，零编译模型调用开销")
		case telemetry.ReasonAdoptedCache:
			bullets = append(bullets, "命中已校验的编译缓存，避免重复调用编译模型")
		case telemetry.ReasonAdoptedDistill:
			bullets = append(bullets, "对早期历史工具返回执行结构化摘要（保留近期完整轮次；可能省略部分中间细节）")
		case telemetry.ReasonAdoptedLLM:
			bullets = append(bullets, "编译模型完成高密度语义压缩并缩短有效 Token")
		case telemetry.ReasonDryRun:
			if d.Strategy == StrategyDistill {
				bullets = append(bullets, "Dry-Run 实验测算：历史工具输出摘要（可能省略细节）有效，实际仍原样转发原文至上游")
			} else if d.CompressionSource == "local" || d.Strategy == StrategyLocalFast || d.Strategy == StrategyLocalToolSchema {
				bullets = append(bullets, "Dry-Run 实验测算：本地确定性无损压缩有效，实际仍原样转发原文至上游")
			} else {
				bullets = append(bullets, "Dry-Run 实验测算有效，实际仍原样转发原文至上游")
			}
		}
		if d.Validation.Status == "passed" {
			switch d.Validation.Method {
			case "blind_read", "blind_validation":
				bullets = append(bullets, "独立盲读与语义对照校验已通过")
			case "llm_compare", "compare_llm":
				bullets = append(bullets, "LLM 语义对照与字面量/数值校验已通过")
			case "reused_validation", "cached":
				bullets = append(bullets, "复用历史已通过的缓存校验结论，本次未重复调用验证模型")
			case "duplicate_backref":
				bullets = append(bullets, "重复内容引用去重（内容哈希一致，未运行语义审计）")
			case "schema_structural_guards":
				bullets = append(bullets, "工具 Schema 裁剪结构保护通过（未运行文本字面量/语义审计）")
			case "local_distill":
				bullets = append(bullets, "历史工具输出结构化摘要（可能省略中间细节，未运行语义等价校验）")
			case "local_fast", "local_checks", "local_guards":
				bullets = append(bullets, "本地确定性字面量/数值/模态不变量校验通过（未调用语义审计模型）")
			}
		}
		if d.DryRun {
			bullets = append(bullets, fmt.Sprintf("潜在可省 %d Token（%.1f%%），实际未改写请求体", d.SavedTokens, pct))
		} else {
			bullets = append(bullets, fmt.Sprintf("Token 数量减少 %d（%.1f%%）", d.SavedTokens, pct))
		}
		return bullets
	}

	// Not compressed / fallback explanation bullets.
	label, defDetail := telemetry.ReasonMeta(d.Reason)
	detail := strings.TrimSpace(d.ReasonDetail)
	if detail == "" {
		detail = defDetail
	}
	bullets = append(bullets, fmt.Sprintf("原因分类：%s", label))
	bullets = append(bullets, detail)
	if len(d.Validation.Issues) > 0 {
		for i, issue := range d.Validation.Issues {
			if i >= 3 {
				break
			}
			bullets = append(bullets, "校验明细："+issue)
		}
	}
	return bullets
}
