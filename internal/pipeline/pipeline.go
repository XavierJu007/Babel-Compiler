package pipeline

import (
	"math"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// StageName constants for the explicit compression pipeline.
const (
	StageExtractBlocks   = "extract_blocks"
	StageLocalCompress   = "local_compress"
	StageCacheLookup     = "cache_lookup"
	StageLLMCompile      = "llm_compile"
	StageValidate        = "validate"
	StageUpstreamForward = "upstream_forward"
)

// StageLabel returns the human-readable Chinese title for a pipeline stage.
func StageLabel(name string) string {
	switch name {
	case StageExtractBlocks:
		return "提取文本块"
	case StageLocalCompress:
		return "本地压缩"
	case StageCacheLookup:
		return "查询编译缓存"
	case StageLLMCompile:
		return "LLM 语义编译"
	case StageValidate:
		return "结构与语义校验"
	case StageUpstreamForward:
		return "上游转发"
	default:
		return name
	}
}

// StageTrace records ordered stage timings for a single proxy request.
type StageTrace struct {
	startedAt time.Time
	stages    []telemetry.StageTiming
}

// NewStageTrace creates an empty StageTrace with preallocated capacity for the 6 standard stages.
func NewStageTrace() *StageTrace {
	return &StageTrace{
		startedAt: time.Now(),
		stages:    make([]telemetry.StageTiming, 0, 6),
	}
}

func roundMs(d time.Duration) float64 {
	ms := float64(d) / float64(time.Millisecond)
	return math.Round(ms*100) / 100
}

// StageStatus constants for real stage observations.
const (
	StageStatusPassed           = "passed"
	StageStatusFailed           = "failed"
	StageStatusSkipped          = "skipped"
	StageStatusNotApplicable    = "not_applicable"
	StageStatusReusedValidation = "reused_validation"
	StageStatusReusedRejection  = "reused_rejection"
	StageStatusUnknown          = "unknown"
)

// StageObservation captures a real measured pipeline stage execution and its evidence.
type StageObservation struct {
	Stage            string
	Executed         bool
	Status           string // passed | failed | skipped | not_applicable | reused_validation | reused_rejection | unknown
	StartOffset      time.Duration
	Duration         time.Duration
	Method           string
	Detail           string
	Evidence         []string
	Attempts         []telemetry.ValidationAttempt
	FinalDisposition string
}

func normalizeStageStatus(status string, executed bool) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "passed":
		if !executed {
			return StageStatusNotApplicable
		}
		return StageStatusPassed
	case "failed", "fallback", "error":
		return StageStatusFailed
	case "skipped":
		return StageStatusSkipped
	case "not_applicable", "n/a":
		return StageStatusNotApplicable
	case "reused_validation":
		return StageStatusReusedValidation
	case "reused_rejection":
		return StageStatusReusedRejection
	case "unknown":
		return StageStatusUnknown
	default:
		if !executed {
			return StageStatusNotApplicable
		}
		return StageStatusUnknown
	}
}

// RecordObservation appends a real stage execution observation with measured timing and evidence.
func (t *StageTrace) RecordObservation(obs StageObservation) {
	if t == nil {
		return
	}
	startOffsetMs := 0.0
	durMs := 0.0
	if obs.Executed {
		if obs.Duration > 0 {
			durMs = roundMs(obs.Duration)
		}
		if obs.StartOffset > 0 {
			startOffsetMs = roundMs(obs.StartOffset)
		} else if !t.startedAt.IsZero() {
			elapsed := time.Since(t.startedAt) - obs.Duration
			if elapsed < 0 {
				elapsed = 0
			}
			startOffsetMs = roundMs(elapsed)
		}
	}
	var ev []string
	if len(obs.Evidence) > 0 {
		ev = append([]string(nil), obs.Evidence...)
	}
	var attempts []telemetry.ValidationAttempt
	if len(obs.Attempts) > 0 {
		attempts = make([]telemetry.ValidationAttempt, len(obs.Attempts))
		for i, a := range obs.Attempts {
			ac := a
			if len(a.Issues) > 0 {
				ac.Issues = append([]string(nil), a.Issues...)
			}
			attempts[i] = ac
		}
	}
	t.stages = append(t.stages, telemetry.StageTiming{
		Name:             obs.Stage,
		Label:            StageLabel(obs.Stage),
		Executed:         obs.Executed,
		Status:           normalizeStageStatus(obs.Status, obs.Executed),
		StartOffsetMs:    startOffsetMs,
		DurationMs:       durMs,
		Method:           obs.Method,
		Detail:           obs.Detail,
		Evidence:         ev,
		Attempts:         attempts,
		FinalDisposition: obs.FinalDisposition,
	})
}

// Record appends a completed/skipped/failed stage timing (maps legacy "ok" to "passed").
func (t *StageTrace) Record(name, status string, d time.Duration, detail string) {
	if t == nil {
		return
	}
	low := strings.ToLower(strings.TrimSpace(status))
	executed := low == "ok" || low == "passed" || low == "failed" || low == "fallback" || low == "error"
	t.RecordObservation(StageObservation{
		Stage:    name,
		Executed: executed,
		Status:   status,
		Duration: d,
		Detail:   detail,
	})
}

// Stages returns a copy of all recorded stage timings.
func (t *StageTrace) Stages() []telemetry.StageTiming {
	if t == nil || len(t.stages) == 0 {
		return nil
	}
	out := make([]telemetry.StageTiming, len(t.stages))
	copy(out, t.stages)
	return out
}

// RequestSummaryInput aggregates stage execution outcomes into a single CompressionDecision.
type RequestSummaryInput struct {
	DryRun             bool
	BudgetExceeded     bool
	Mutated            bool
	HasBlocks          bool
	OriginalTokens     int
	SentTokens         int
	SavedTokens        int
	LocalFastSaved     int
	UsedLocal          bool
	UsedCache          bool
	UsedLLM            bool
	UsedDistill        bool
	CompilerConfigured bool
	FallbackDecision   string
	FallbackStrategy   string
	FallbackReason     string
	FallbackReasonCode telemetry.ReasonCode
	Validation         verification.ValidationResult
	CompileLatency     time.Duration
	Trace              *StageTrace
}

// ResolveDecision constructs a deterministic CompressionDecision from pipeline stage outputs.
func ResolveDecision(in RequestSummaryInput) CompressionDecision {
	d := CompressionDecision{
		DryRun:          in.DryRun,
		Mutated:         in.Mutated && !in.DryRun,
		OriginalTokens:  in.OriginalTokens,
		CandidateTokens: in.SentTokens,
		SavedTokens:     in.SavedTokens,
		LocalFastSaved:  in.LocalFastSaved,
		CacheHit:        in.UsedCache,
		Validation:      in.Validation,
		Latency:         in.CompileLatency,
		Stages:          in.Trace.Stages(),
	}
	if d.CandidateTokens == 0 && d.OriginalTokens > 0 {
		if d.DryRun {
			d.CandidateTokens = d.OriginalTokens
		} else {
			d.CandidateTokens = max(0, d.OriginalTokens-d.SavedTokens)
		}
	}

	switch {
	case in.BudgetExceeded:
		d.Outcome = OutcomeBudgetTimeout
		d.Strategy = StrategyBudgetTimeout
		d.Reason = telemetry.ReasonBudgetTimeout
		d.CompressionSource = "passthrough"
		d.Mutated = false
		d.SavedTokens = 0
		d.CandidateTokens = d.OriginalTokens
	case in.DryRun:
		if in.SavedTokens > 0 {
			d.Outcome = OutcomeDryRunHit
		} else {
			d.Outcome = OutcomeDryRunMiss
		}
		d.Strategy = StrategyPassthrough
		if in.UsedLLM {
			d.Strategy = StrategyLLMCompile
		} else if in.UsedCache {
			d.Strategy = StrategyCacheReuse
		} else if in.UsedLocal {
			d.Strategy = StrategyLocalFast
		}
		d.Reason = telemetry.ReasonDryRun
		d.CompressionSource = "passthrough"
		if in.UsedLocal && !in.UsedLLM && !in.UsedCache {
			d.CompressionSource = "local"
		} else if in.UsedLLM || in.UsedCache {
			d.CompressionSource = "llm"
		}
	case in.Mutated && in.SavedTokens > 0:
		switch {
		case in.UsedDistill && !in.UsedLLM && !in.UsedCache:
			d.Outcome = OutcomeLocalFast
			d.Strategy = StrategyDistill
			d.Reason = telemetry.ReasonAdoptedDistill
			d.CompressionSource = "local"
		case in.UsedLocal && !in.UsedLLM && !in.UsedCache:
			d.Outcome = OutcomeLocalFast
			d.Strategy = StrategyLocalFast
			d.Reason = telemetry.ReasonAdoptedLocal
			d.CompressionSource = "local"
		case in.UsedCache && !in.UsedLLM:
			d.Outcome = OutcomeAdopted
			d.Strategy = StrategyCacheReuse
			d.Reason = telemetry.ReasonAdoptedCache
			d.CompressionSource = "llm"
		default:
			d.Outcome = OutcomeAdopted
			d.Strategy = StrategyLLMCompile
			d.Reason = telemetry.ReasonAdoptedLLM
			d.CompressionSource = "llm"
		}
	default:
		d.Outcome = OutcomePassthrough
		d.CompressionSource = "passthrough"
		d.Strategy = Strategy(in.FallbackStrategy)
		if d.Strategy == "" {
			d.Strategy = StrategyPassthrough
		}
		if in.FallbackReasonCode != "" {
			d.Reason = in.FallbackReasonCode
		} else {
			d.Reason = telemetry.ClassifyReason(in.FallbackDecision, in.FallbackStrategy, in.FallbackReason, in.UsedCache)
		}
		if d.Reason == telemetry.ReasonPassthroughPolicy && !in.CompilerConfigured && in.HasBlocks {
			d.Reason = telemetry.ReasonCompilerUnconfigured
		}
	}

	label, defDetail := telemetry.ReasonMeta(d.Reason)
	d.ReasonLabel = label
	if strings.TrimSpace(in.FallbackReason) != "" && !d.Mutated && !d.DryRun {
		d.ReasonDetail = in.FallbackReason
	} else {
		d.ReasonDetail = defDetail
	}
	d.WhyAdopted = BuildWhyAdopted(d)
	return d
}
