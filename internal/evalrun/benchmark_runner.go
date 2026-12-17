package evalrun

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	SemanticModeOfflineRubricOnly = "offline_rubric_only"
	SemanticModeLiveUpstreamModel = "live_upstream_model_evaluated"

	// OperatingCostBasis values disclose the provenance of Babel operating spend (R4-P2-09).
	OperatingCostBasisOfflineSimulated = "offline_simulated"
	OperatingCostBasisRequestLedger    = "request_ledger"
	OperatingCostBasisSessionDelta     = "session_delta"
	OperatingCostBasisMixedEstimate    = "mixed_estimate"
	OperatingCostBasisUnavailable      = "unavailable"
)

// BenchmarkArmNames maps arm letters to canonical arm identifiers.
var BenchmarkArmNames = map[string]string{
	"A": "raw_prompt",
	"B": "local_only",
	"C": "llm_compile_verify",
	"D": "full_auto",
}

// BenchmarkPricing defines explicit USD per 1M token rates snapshotted for a run.
type BenchmarkPricing struct {
	ConsumerInputUSDPer1M   float64 `json:"consumer_input_usd_per_1m"`
	CompilerInputUSDPer1M   float64 `json:"compiler_input_usd_per_1m"`
	CompilerOutputUSDPer1M  float64 `json:"compiler_output_usd_per_1m"`
	ValidatorInputUSDPer1M  float64 `json:"validator_input_usd_per_1m"`
	ValidatorOutputUSDPer1M float64 `json:"validator_output_usd_per_1m"`
	Currency                string  `json:"currency"`
}

func DefaultBenchmarkPricing() BenchmarkPricing {
	return BenchmarkPricing{
		ConsumerInputUSDPer1M:   3.00,
		CompilerInputUSDPer1M:   0.15,
		CompilerOutputUSDPer1M:  0.60,
		ValidatorInputUSDPer1M:  0.15,
		ValidatorOutputUSDPer1M: 0.60,
		Currency:                "USD",
	}
}

// BenchmarkLatencySummary reports mean / p50 / p95 / max extra compression latency in milliseconds.
type BenchmarkLatencySummary struct {
	Samples int     `json:"samples"`
	MeanMS  float64 `json:"mean_ms"`
	P50MS   float64 `json:"p50_ms"`
	P95MS   float64 `json:"p95_ms"`
	MaxMS   float64 `json:"max_ms"`
}

// BenchmarkArmMetrics aggregates all 9 Section 5.2 metrics plus paired completion,
// explicit outcome counts (attempted / completed_ok / model_task_failed /
// infrastructure_error / skipped_by_budget), observed strategy distribution &
// comparability contract, operating-cost observability, and unobservable counts.
type BenchmarkArmMetrics struct {
	Arm                      string `json:"arm"`
	ArmName                  string `json:"arm_name"`
	CasesEvaluated           int    `json:"cases_evaluated"`
	AttemptedCases           int    `json:"attempted_cases"`
	CompletedCases           int    `json:"completed_cases"`
	CompletedOKCases         int    `json:"completed_ok_cases"`
	ModelTaskFailedCases     int    `json:"model_task_failed_cases"`
	InfrastructureErrorCases int    `json:"infrastructure_error_cases"`
	PairedCases              int    `json:"paired_cases"`
	SkippedByBudget          int    `json:"skipped_by_budget"`
	SkippedByBudgetCases     int    `json:"skipped_by_budget_cases"`
	Incomplete               bool   `json:"incomplete"`
	AdoptedCases             int    `json:"adopted_cases"`
	FallbackCases            int    `json:"fallback_cases"`
	CacheHits                int    `json:"cache_hits"`
	Errors                   int    `json:"errors"`

	// Execution contract & strategy isolation evidence (A-P2-08):
	ObservedStrategyDistribution map[string]int `json:"observed_strategy_distribution,omitempty"`
	ContractSatisfied            bool           `json:"contract_satisfied"`
	Comparable                   bool           `json:"comparable"`
	ComparabilityStatus          string         `json:"comparability_status,omitempty"` // comparable | non_comparable
	NonComparableReason          string         `json:"non_comparable_reason,omitempty"`

	// All 9 core metrics from Audit Section 5.2:
	TaskSuccessRate            float64                 `json:"task_success_rate"`
	TaskSuccessDelta           *float64                `json:"task_success_delta,omitempty"`
	ConstraintAdherenceRate    float64                 `json:"constraint_adherence_rate"`
	OutputConstraintCompliance *float64                `json:"output_constraint_compliance"`
	ToolSelectionAccuracy      *float64                `json:"tool_selection_accuracy"`
	ParameterAccuracy          *float64                `json:"parameter_accuracy"`
	OutputFormatAccuracy       float64                 `json:"output_format_accuracy"`
	TokenSavingsRate           float64                 `json:"token_savings_rate"`
	ExtraLatencyMS             BenchmarkLatencySummary `json:"extra_latency_ms"`
	NetCostUSD                 float64                 `json:"net_cost_usd"`
	NetCostDeltaUSD            float64                 `json:"net_cost_delta_usd"`
	FallbackRate               float64                 `json:"fallback_rate"`

	// Supporting transparent breakdown fields:
	HitOnlyCompressionRate    float64  `json:"hit_only_compression_rate"`
	PassthroughRate           float64  `json:"passthrough_rate"`
	PromptLiteralRetention    *float64 `json:"prompt_literal_retention"`
	PromptNumericRetention    *float64 `json:"prompt_numeric_retention"`
	LiteralPreservationRate   float64  `json:"literal_preservation_rate"`
	NumericPreservationRate   float64  `json:"numeric_preservation_rate"`
	AmbiguityPreservationRate *float64 `json:"ambiguity_preservation_rate"`
	TotalConstraints          int      `json:"total_constraints"`
	ObservableConstraints     int      `json:"observable_constraints"`
	UnobservableConstraints   int      `json:"unobservable_constraints"`

	OriginalTokens        int64 `json:"original_tokens"`
	EffectiveTokens       int64 `json:"effective_tokens"`
	SavedTokens           int64 `json:"saved_tokens"`
	CompilerInputTokens   int64 `json:"compiler_input_tokens"`
	CompilerOutputTokens  int64 `json:"compiler_output_tokens"`
	ValidatorInputTokens  int64 `json:"validator_input_tokens"`
	ValidatorOutputTokens int64 `json:"validator_output_tokens"`

	AsyncWarmupCompilerInputTokens   int64   `json:"async_warmup_compiler_input_tokens,omitempty"`
	AsyncWarmupCompilerOutputTokens  int64   `json:"async_warmup_compiler_output_tokens,omitempty"`
	AsyncWarmupValidatorInputTokens  int64   `json:"async_warmup_validator_input_tokens,omitempty"`
	AsyncWarmupValidatorOutputTokens int64   `json:"async_warmup_validator_output_tokens,omitempty"`
	AsyncWarmupOperatingCostUSD      float64 `json:"async_warmup_operating_cost_usd,omitempty"`

	// Arm-level unattributed session-delta residual (R4-P2-11: kept at arm level, never smeared per case).
	ArmResidualCompilerInputTokens   int64   `json:"arm_residual_compiler_input_tokens,omitempty"`
	ArmResidualCompilerOutputTokens  int64   `json:"arm_residual_compiler_output_tokens,omitempty"`
	ArmResidualValidatorInputTokens  int64   `json:"arm_residual_validator_input_tokens,omitempty"`
	ArmResidualValidatorOutputTokens int64   `json:"arm_residual_validator_output_tokens,omitempty"`
	ArmResidualCompilerCostUSD       float64 `json:"arm_residual_compiler_cost_usd,omitempty"`
	ArmResidualValidatorCostUSD      float64 `json:"arm_residual_validator_cost_usd,omitempty"`
	ArmResidualCostDisclosure        string  `json:"arm_residual_cost_disclosure,omitempty"`

	OperatingCostObserved    bool    `json:"operating_cost_observed"`
	OperatingCostBasis       string  `json:"operating_cost_basis,omitempty"`
	GrossUpstreamSavingsOnly bool    `json:"gross_upstream_savings_only,omitempty"`
	UpstreamInputCostUSD     float64 `json:"upstream_input_cost_usd"`
	CompilerCostUSD          float64 `json:"compiler_cost_usd"`
	ValidatorCostUSD         float64 `json:"validator_cost_usd"`
	GrossUpstreamSavingsUSD  float64 `json:"gross_upstream_savings_usd"`
	GrossUpstreamSavingsRate float64 `json:"gross_upstream_savings_rate"`
	NetSavingsUSD            float64 `json:"net_savings_usd"`
	NetSavingsRate           float64 `json:"net_savings_rate"`

	ToolCases       int            `json:"tool_cases"`
	ParamChecks     int            `json:"param_checks"`
	AmbiguityCases  int            `json:"ambiguity_cases"`
	FallbackReasons map[string]int `json:"fallback_reasons,omitempty"`
}

// BenchmarkScenarioBreakdown groups arm metrics for a single scenario slice.
type BenchmarkScenarioBreakdown struct {
	Scenario string                         `json:"scenario"`
	Cases    int                            `json:"cases"`
	Arms     map[string]BenchmarkArmMetrics `json:"arms"`
}

// BenchmarkGateCheck records one automated regression gate check.
type BenchmarkGateCheck struct {
	Name      string  `json:"name"`
	Arm       string  `json:"arm"`
	Passed    bool    `json:"passed"`
	Actual    float64 `json:"actual"`
	Threshold float64 `json:"threshold"`
	Op        string  `json:"op"`
	Detail    string  `json:"detail"`
}

// BenchmarkGateReport summarizes regression thresholds for CI / long-term tracking.
type BenchmarkGateReport struct {
	Enforced       bool                 `json:"enforced"`
	AllPass        bool                 `json:"all_pass"`
	Checks         []BenchmarkGateCheck `json:"checks"`
	DisabledChecks []string             `json:"disabled_checks,omitempty"`
}

// BenchmarkGateThresholds defines configurable regression floors & ceilings.
type BenchmarkGateThresholds struct {
	ArmBMinTokenSavingsRate float64
	ArmDMinTokenSavingsRate float64
	ArmBMaxFallbackRate     float64
	ArmCMaxFallbackRate     float64
	ArmDMaxFallbackRate     float64
	ArmBMaxMeanLatencyMS    float64
	ArmBMaxP95LatencyMS     float64
	ArmDMaxMeanLatencyMS    float64
	ArmDMaxP95LatencyMS     float64
	RequireZeroLitNumReg    bool
	RequireNetCostPositive  bool
}

func DefaultOfflineGateThresholds() BenchmarkGateThresholds {
	return BenchmarkGateThresholds{
		ArmBMinTokenSavingsRate: 0.12,
		ArmDMinTokenSavingsRate: 0.20,
		ArmBMaxFallbackRate:     0.10,
		ArmCMaxFallbackRate:     0.25,
		ArmDMaxFallbackRate:     0.10,
		ArmBMaxMeanLatencyMS:    15.0,
		ArmBMaxP95LatencyMS:     50.0,
		ArmDMaxMeanLatencyMS:    30.0,
		ArmDMaxP95LatencyMS:     100.0,
		RequireZeroLitNumReg:    true,
		RequireNetCostPositive:  true,
	}
}

// BenchmarkRunSummary is the complete machine-readable output of `babel-eval benchmark`.
type BenchmarkRunSummary struct {
	RecordType            string                         `json:"record_type"`
	Operation             string                         `json:"operation"`
	BenchmarkMode         string                         `json:"benchmark_mode"`
	GoldenOnly            bool                           `json:"golden_only,omitempty"`
	DatasetVersion        string                         `json:"dataset_version"`
	DatasetSHA256         string                         `json:"dataset_sha256"`
	SemanticFidelityMode  string                         `json:"semantic_fidelity_mode"`
	LiveSemanticEvaluated bool                           `json:"live_semantic_evaluated"`
	ExecutionDisclaimer   string                         `json:"execution_disclaimer"`
	TokenEncoding          string                         `json:"token_encoding"`
	PricingSnapshot        BenchmarkPricing               `json:"pricing_snapshot"`
	OperatingCostObserved  bool                           `json:"operating_cost_observed"`
	OperatingCostBasis     string                         `json:"operating_cost_basis,omitempty"`
	HumanReviewCoverage    BenchmarkReviewSummary         `json:"human_review_coverage"`
	CasesTotal             int                            `json:"cases_total"`
	ArmsRequested          []string                       `json:"arms_requested"`
	NetworkRequests        int64                          `json:"network_requests"`
	WorkloadHTTPRequests   int64                          `json:"workload_http_requests"`
	ManagementHTTPRequests int64                          `json:"management_http_requests"`
	TotalHTTPRequests      int64                          `json:"total_http_requests"`
	SkippedByBudget        int64                          `json:"skipped_by_budget"`
	ElapsedSeconds         float64                        `json:"elapsed_seconds"`
	Arms                   map[string]BenchmarkArmMetrics `json:"arms"`
	PairedAD               *PairedArmComparison           `json:"paired_a_vs_d,omitempty"`
	ProxyE2E               *BenchmarkProxyE2ESummary      `json:"proxy_e2e,omitempty"`
	ByScenario             []BenchmarkScenarioBreakdown   `json:"by_scenario"`
	RegressionGates        *BenchmarkGateReport           `json:"regression_gates,omitempty"`
}

// BenchmarkCaseObservation is one streamed JSONL row recording all arms for one case.
type BenchmarkCaseObservation struct {
	RecordType   string                             `json:"record_type"`
	Operation    string                             `json:"operation"`
	CaseID       string                             `json:"case_id"`
	Scenario     string                             `json:"scenario"`
	SubScenario  string                             `json:"sub_scenario"`
	Language     string                             `json:"language"`
	Protocol     string                             `json:"protocol"`
	ReviewStatus string                             `json:"review_status"`
	Arms         map[string]BenchmarkArmObservation `json:"arms"`
}

type BenchmarkArmObservation struct {
	Arm                        string       `json:"arm"`
	ArmName                    string       `json:"arm_name"`
	OriginalTokens             int          `json:"original_tokens"`
	EffectiveTokens            int          `json:"effective_tokens"`
	SavedTokens                int          `json:"saved_tokens"`
	TokenBasis                 string       `json:"token_basis,omitempty"`
	CompilerInputTokens        int          `json:"compiler_input_tokens"`
	CompilerOutputTokens       int          `json:"compiler_output_tokens"`
	ValidatorInputTokens       int          `json:"validator_input_tokens"`
	ValidatorOutputTokens      int          `json:"validator_output_tokens"`
	ObservedCompilerCostUSD    float64      `json:"observed_compiler_cost_usd,omitempty"`
	ObservedCompilerCostKnown  bool         `json:"observed_compiler_cost_known,omitempty"`
	ObservedValidatorCostUSD   float64      `json:"observed_validator_cost_usd,omitempty"`
	ObservedValidatorCostKnown bool         `json:"observed_validator_cost_known,omitempty"`
	OperatingCostObserved      bool         `json:"operating_cost_observed,omitempty"`
	OperatingCostBasis         string       `json:"operating_cost_basis,omitempty"`
	ExtraLatencyMS             float64      `json:"extra_latency_ms"`
	Adopted                    bool         `json:"adopted"`
	Fallback                   bool         `json:"fallback"`
	FallbackReason             string       `json:"fallback_reason,omitempty"`
	StrategyDetail             string       `json:"strategy_detail,omitempty"`
	ObservedStrategy           string       `json:"observed_strategy,omitempty"`
	ObservedCompressionSource  string       `json:"observed_compression_source,omitempty"`
	CacheHit                   bool         `json:"cache_hit,omitempty"`
	ProxyRequestID             string       `json:"proxy_request_id,omitempty"`
	ProxyProtocol              string       `json:"proxy_protocol,omitempty"`
	ProxyPath                  string       `json:"proxy_path,omitempty"`
	ProxyStatus                string       `json:"proxy_status,omitempty"`
	Streamed                   bool         `json:"streamed,omitempty"`
	Error                      string       `json:"error,omitempty"`
	SkippedByBudget            bool         `json:"skipped_by_budget,omitempty"`
	Grade                      CaseArmGrade `json:"grade"`
}

type benchmarkOptions struct {
	dataset                    string
	mode                       string
	goldenOnly                 bool
	armsRaw                    string
	scenarios                  repeatedIDs
	caseIDs                    repeatedIDs
	limit                      int
	tokenEncoding              string
	format                     string
	output                     string
	markdownOut                string
	verifyOnly                 bool
	enforceGates               bool
	pricing                    BenchmarkPricing
	live                       bool
	endpoint                   string
	profile                    string
	localProfile               string
	validationProfile          string
	readerProfile              string
	validationMode             string
	consumerEndpoint           string
	consumerModel              string
	consumerKeyEnv             string
	proxyProtocol              string
	stream                     bool
	allowRuntimePolicyMutation bool
	isolateArmCache            bool
	concurrency                int
	maxRequests                int
	timeout                    time.Duration
}

type armAccumulator struct {
	arm                        string
	attempted                  int
	cases                      int
	modelTaskFailed            int
	skippedByBudget            int
	adopted                    int
	fallback                   int
	cacheHits                  int
	errors                     int
	taskSuccess                int
	constraintsTotal           int
	constraintsObservable      int
	constraintsUnobservable    int
	constraintsPassed          int
	toolCases                  int
	toolCorrect                int
	paramsTotal                int
	paramsCorrect              int
	formatAccurate             int
	promptRetentionMeasured    int
	literalsTotal              int
	literalsPreserved          int
	numbersTotal               int
	numbersPreserved           int
	ambiguityCases             int
	ambiguityPreserved         int
	origTokens                 int64
	effectiveTokens            int64
	adoptedOrigTokens          int64
	adoptedSavedTokens         int64
	compilerInTokens           int64
	compilerOutTokens          int64
	validatorInTokens          int64
	validatorOutTokens         int64
	unpricedCompilerInTokens   int64
	unpricedCompilerOutTokens  int64
	unpricedValidatorInTokens  int64
	unpricedValidatorOutTokens int64
	observedCompilerUSD        float64
	observedValidatorUSD       float64
	observedOperatingCases     int
	latenciesMS                []float64
	fallbackReasons            map[string]int
	observedStrategies         map[string]int
}

func newArmAccumulator(arm string) *armAccumulator {
	return &armAccumulator{
		arm:                arm,
		fallbackReasons:    make(map[string]int),
		observedStrategies: make(map[string]int),
	}
}

func (a *armAccumulator) add(obs BenchmarkArmObservation) {
	if obs.SkippedByBudget {
		a.skippedByBudget++
		return
	}
	a.attempted++
	if strings.TrimSpace(obs.Error) != "" {
		a.errors++
		return
	}
	a.cases++
	if obs.Adopted {
		a.adopted++
		a.adoptedOrigTokens += int64(obs.OriginalTokens)
		a.adoptedSavedTokens += int64(obs.OriginalTokens - obs.EffectiveTokens)
	}
	if obs.Fallback {
		a.fallback++
		reason := obs.FallbackReason
		if reason == "" {
			reason = "fallback_unspecified"
		}
		a.fallbackReasons[reason]++
	}
	if obs.CacheHit {
		a.cacheHits++
	}
	strat := strings.TrimSpace(obs.ObservedStrategy)
	if strat == "" {
		strat = strings.TrimSpace(obs.StrategyDetail)
	}
	if strat != "" {
		a.observedStrategies[strat]++
	}
	a.origTokens += int64(obs.OriginalTokens)
	a.effectiveTokens += int64(obs.EffectiveTokens)
	a.compilerInTokens += int64(obs.CompilerInputTokens)
	a.compilerOutTokens += int64(obs.CompilerOutputTokens)
	a.validatorInTokens += int64(obs.ValidatorInputTokens)
	a.validatorOutTokens += int64(obs.ValidatorOutputTokens)
	if obs.OperatingCostObserved {
		a.observedOperatingCases++
	}
	// R4-P2-10: Respect explicit observed $0.00 cost (ObservedCompilerCostKnown) without
	// falling back to paid benchmark default rates.
	if obs.ObservedCompilerCostKnown || obs.ObservedCompilerCostUSD > 0 {
		a.observedCompilerUSD += obs.ObservedCompilerCostUSD
	} else {
		a.unpricedCompilerInTokens += int64(obs.CompilerInputTokens)
		a.unpricedCompilerOutTokens += int64(obs.CompilerOutputTokens)
	}
	if obs.ObservedValidatorCostKnown || obs.ObservedValidatorCostUSD > 0 {
		a.observedValidatorUSD += obs.ObservedValidatorCostUSD
	} else {
		a.unpricedValidatorInTokens += int64(obs.ValidatorInputTokens)
		a.unpricedValidatorOutTokens += int64(obs.ValidatorOutputTokens)
	}
	a.latenciesMS = append(a.latenciesMS, obs.ExtraLatencyMS)

	g := obs.Grade
	if g.TaskSuccess {
		a.taskSuccess++
	} else {
		a.modelTaskFailed++
	}
	a.constraintsTotal += g.ConstraintsTotal
	a.constraintsObservable += g.ConstraintsObservable
	a.constraintsUnobservable += g.ConstraintsUnobservable
	a.constraintsPassed += g.ConstraintsPassed
	if g.HasToolCheck {
		a.toolCases++
		if g.ToolSelectionCorrect {
			a.toolCorrect++
		}
		a.paramsTotal += g.ParamsTotal
		a.paramsCorrect += g.ParamsCorrect
	}
	if g.FormatAccurate {
		a.formatAccurate++
	}
	if g.PromptRetentionMeasured {
		a.promptRetentionMeasured++
		a.literalsTotal += g.PromptLiteralsTotal
		a.literalsPreserved += g.PromptLiteralsPreserved
		a.numbersTotal += g.PromptNumbersTotal
		a.numbersPreserved += g.PromptNumbersPreserved
	}
	if g.AmbiguityChecked {
		a.ambiguityCases++
		if g.AmbiguityPreserved {
			a.ambiguityPreserved++
		}
	}
}

func (a *armAccumulator) finalize(pricing BenchmarkPricing, expectedCases int, hasBaselineA bool, paired *pairedArmIntersection, isLiveOutput bool) BenchmarkArmMetrics {
	opObserved := false
	opBasis := OperatingCostBasisOfflineSimulated
	if isLiveOutput {
		if a.cases > 0 && a.observedOperatingCases == a.cases {
			opObserved = true
			opBasis = OperatingCostBasisRequestLedger
		} else {
			opObserved = false
			opBasis = OperatingCostBasisMixedEstimate
		}
	}
	m := BenchmarkArmMetrics{
		Arm:                      a.arm,
		ArmName:                  BenchmarkArmNames[a.arm],
		CasesEvaluated:           a.cases,
		AttemptedCases:           a.attempted,
		CompletedCases:           a.cases,
		CompletedOKCases:         a.cases,
		ModelTaskFailedCases:     a.modelTaskFailed,
		InfrastructureErrorCases: a.errors,
		SkippedByBudget:          a.skippedByBudget,
		SkippedByBudgetCases:     a.skippedByBudget,
		AdoptedCases:             a.adopted,
		FallbackCases:            a.fallback,
		CacheHits:                a.cacheHits,
		Errors:                   a.errors,
		ContractSatisfied:        true,
		Comparable:               true,
		ComparabilityStatus:      "comparable",
		OperatingCostObserved:    opObserved,
		OperatingCostBasis:       opBasis,
		TotalConstraints:         a.constraintsTotal,
		ObservableConstraints:    a.constraintsObservable,
		UnobservableConstraints:  a.constraintsUnobservable,
		OriginalTokens:           a.origTokens,
		EffectiveTokens:          a.effectiveTokens,
		SavedTokens:              a.origTokens - a.effectiveTokens,
		CompilerInputTokens:      a.compilerInTokens,
		CompilerOutputTokens:     a.compilerOutTokens,
		ValidatorInputTokens:     a.validatorInTokens,
		ValidatorOutputTokens:    a.validatorOutTokens,
		ExtraLatencyMS:           computeBenchmarkLatency(a.latenciesMS),
		ToolCases:                a.toolCases,
		ParamChecks:              a.paramsTotal,
		AmbiguityCases:           a.ambiguityCases,
	}
	if len(a.fallbackReasons) > 0 {
		m.FallbackReasons = a.fallbackReasons
	}
	if len(a.observedStrategies) > 0 {
		dist := make(map[string]int, len(a.observedStrategies))
		for k, v := range a.observedStrategies {
			dist[k] = v
		}
		m.ObservedStrategyDistribution = dist
	}
	if a.cases > 0 {
		m.TaskSuccessRate = roundRate(float64(a.taskSuccess) / float64(a.cases))
		m.OutputFormatAccuracy = roundRate(float64(a.formatAccurate) / float64(a.cases))
		m.FallbackRate = roundRate(float64(a.fallback) / float64(a.cases))
		m.PassthroughRate = roundRate(float64(a.cases-a.adopted) / float64(a.cases))
	}
	if isLiveOutput {
		if a.constraintsObservable > 0 {
			v := roundRate(float64(a.constraintsPassed) / float64(a.constraintsObservable))
			m.OutputConstraintCompliance = &v
			m.ConstraintAdherenceRate = v
		}
	} else {
		if a.constraintsTotal > 0 {
			m.ConstraintAdherenceRate = roundRate(float64(a.constraintsPassed) / float64(a.constraintsTotal))
		}
	}
	if a.toolCases > 0 {
		v := roundRate(float64(a.toolCorrect) / float64(a.toolCases))
		m.ToolSelectionAccuracy = &v
	}
	if a.paramsTotal > 0 {
		v := roundRate(float64(a.paramsCorrect) / float64(a.paramsTotal))
		m.ParameterAccuracy = &v
	}
	if a.origTokens > 0 {
		m.TokenSavingsRate = roundRate(float64(a.origTokens-a.effectiveTokens) / float64(a.origTokens))
	}
	if a.adoptedOrigTokens > 0 {
		m.HitOnlyCompressionRate = roundRate(float64(a.adoptedSavedTokens) / float64(a.adoptedOrigTokens))
	}
	if a.promptRetentionMeasured > 0 {
		if a.literalsTotal > 0 {
			v := roundRate(float64(a.literalsPreserved) / float64(a.literalsTotal))
			m.PromptLiteralRetention = &v
			m.LiteralPreservationRate = v
		}
		if a.numbersTotal > 0 {
			v := roundRate(float64(a.numbersPreserved) / float64(a.numbersTotal))
			m.PromptNumericRetention = &v
			m.NumericPreservationRate = v
		}
	}
	if a.ambiguityCases > 0 {
		v := roundRate(float64(a.ambiguityPreserved) / float64(a.ambiguityCases))
		m.AmbiguityPreservationRate = &v
	}

	m.UpstreamInputCostUSD = roundUSD(float64(a.effectiveTokens) * pricing.ConsumerInputUSDPer1M / 1e6)
	m.CompilerCostUSD = roundUSD(a.observedCompilerUSD + (float64(a.unpricedCompilerInTokens)*pricing.CompilerInputUSDPer1M+float64(a.unpricedCompilerOutTokens)*pricing.CompilerOutputUSDPer1M)/1e6)
	m.ValidatorCostUSD = roundUSD(a.observedValidatorUSD + (float64(a.unpricedValidatorInTokens)*pricing.ValidatorInputUSDPer1M+float64(a.unpricedValidatorOutTokens)*pricing.ValidatorOutputUSDPer1M)/1e6)
	m.NetCostUSD = roundUSD(m.UpstreamInputCostUSD + m.CompilerCostUSD + m.ValidatorCostUSD)

	// Strict paired Case ID intersection against baseline Arm A (R2-P2-14 & A-P2-10).
	if hasBaselineA && paired != nil {
		m.PairedCases = paired.pairedCases
		if paired.pairedCases > 0 {
			m.GrossUpstreamSavingsUSD = roundUSD(paired.pairedUpstreamBase - paired.pairedUpstreamCand)
			if paired.pairedUpstreamBase > 0 {
				m.GrossUpstreamSavingsRate = roundRate((paired.pairedUpstreamBase - paired.pairedUpstreamCand) / paired.pairedUpstreamBase)
			}
			m.NetCostDeltaUSD = roundUSD(paired.pairedCostCand - paired.pairedCostBase)
			m.NetSavingsUSD = roundUSD(paired.pairedCostBase - paired.pairedCostCand)
			if paired.pairedCostBase > 0 {
				m.NetSavingsRate = roundRate((paired.pairedCostBase - paired.pairedCostCand) / paired.pairedCostBase)
			}
			if paired.pairedOrigTokens > 0 {
				m.TokenSavingsRate = roundRate(float64(paired.pairedOrigTokens-paired.pairedEffTokens) / float64(paired.pairedOrigTokens))
			} else {
				m.TokenSavingsRate = 0
			}
			delta := roundRate(float64(paired.pairedSuccessX)/float64(paired.pairedCases) - float64(paired.pairedSuccessA)/float64(paired.pairedCases))
			m.TaskSuccessDelta = &delta
		} else {
			m.GrossUpstreamSavingsUSD = 0
			m.GrossUpstreamSavingsRate = 0
			m.NetCostDeltaUSD = 0
			m.NetSavingsUSD = 0
			m.NetSavingsRate = 0
			m.TokenSavingsRate = 0
			m.TaskSuccessDelta = nil
		}
	} else {
		m.PairedCases = a.cases
		origUpUSD := float64(a.origTokens) * pricing.ConsumerInputUSDPer1M / 1e6
		candUpUSD := float64(a.effectiveTokens) * pricing.ConsumerInputUSDPer1M / 1e6
		m.GrossUpstreamSavingsUSD = roundUSD(origUpUSD - candUpUSD)
		if origUpUSD > 0 {
			m.GrossUpstreamSavingsRate = roundRate((origUpUSD - candUpUSD) / origUpUSD)
		}
	}

	m.Incomplete = a.skippedByBudget > 0 || a.errors > 0 || (expectedCases > 0 && a.cases < expectedCases) || (hasBaselineA && expectedCases > 0 && m.PairedCases < expectedCases)
	return m
}

func computeBenchmarkLatency(samples []float64) BenchmarkLatencySummary {
	if len(samples) == 0 {
		return BenchmarkLatencySummary{}
	}
	sorted := append([]float64(nil), samples...)
	sort.Float64s(sorted)
	sum := 0.0
	for _, s := range sorted {
		sum += s
	}
	round3 := func(v float64) float64 { return math.Round(v*1000) / 1000 }
	return BenchmarkLatencySummary{
		Samples: len(sorted),
		MeanMS:  round3(sum / float64(len(sorted))),
		P50MS:   round3(sorted[latencyPercentileIdx(len(sorted), 50)]),
		P95MS:   round3(sorted[latencyPercentileIdx(len(sorted), 95)]),
		MaxMS:   round3(sorted[len(sorted)-1]),
	}
}

func roundRate(v float64) float64 { return math.Round(v*1e6) / 1e6 }
func roundUSD(v float64) float64  { return math.Round(v*1e6) / 1e6 }

func parseArmsFlag(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return []string{"A", "B", "C", "D"}, nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, part := range strings.Split(raw, ",") {
		arm := strings.ToUpper(strings.TrimSpace(part))
		if arm == "" {
			continue
		}
		if _, ok := BenchmarkArmNames[arm]; !ok {
			return nil, fmt.Errorf("unsupported arm %q (valid: A, B, C, D)", arm)
		}
		if !seen[arm] {
			seen[arm] = true
			out = append(out, arm)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--arms must select at least one of A, B, C, D")
	}
	sort.Strings(out)
	return out, nil
}

// RunBenchmarkOffline executes zero-network deterministic A/B/C/D evaluation over cases.
func RunBenchmarkOffline(cases []BenchmarkCase, datasetSHA string, arms []string, encoding string, pricing BenchmarkPricing, streamWriter io.Writer) (BenchmarkRunSummary, error) {
	return runBenchmarkOfflineInternal(cases, datasetSHA, arms, encoding, pricing, "benchmark_offline_abcd", false, streamWriter, true)
}

func runBenchmarkOfflineInternal(cases []BenchmarkCase, datasetSHA string, arms []string, encoding string, pricing BenchmarkPricing, operation string, goldenOnly bool, streamWriter io.Writer, writeSummary bool) (BenchmarkRunSummary, error) {
	if operation == "" {
		operation = "benchmark_offline_abcd"
	}
	started := time.Now()
	tc, err := NewBenchmarkTokenCounter(encoding)
	if err != nil {
		return BenchmarkRunSummary{}, err
	}
	reviewSummary := ComputeReviewStatus(cases, datasetSHA)
	if goldenOnly {
		reviewSummary.GoldenOnly = true
	}
	cache := NewOfflineArmCache()

	if streamWriter != nil {
		manifest := Record{
			"record_type":             "manifest",
			"format_version":          1,
			"started_at_utc":          time.Now().UTC().Format(time.RFC3339Nano),
			"operation":               operation,
			"dataset_version":         reviewSummary.DatasetVersion,
			"dataset_sha256":          datasetSHA,
			"semantic_fidelity_mode":  SemanticModeOfflineRubricOnly,
			"live_semantic_evaluated": false,
			"token_encoding":          tc.Encoding(),
			"arms_requested":          arms,
			"cases_total":             len(cases),
			"pricing_snapshot":        pricing,
			"human_review_coverage":   reviewSummary,
		}
		if err := writeRecord(streamWriter, manifest); err != nil {
			return BenchmarkRunSummary{}, err
		}
	}

	globalAcc := make(map[string]*armAccumulator, len(arms))
	armCounters := make(map[string]*BenchmarkTokenCounter, len(arms))
	for _, arm := range arms {
		globalAcc[arm] = newArmAccumulator(arm)
		armCounters[arm] = tc.CloneFreshCache()
	}
	scenarioAcc := make(map[string]map[string]*armAccumulator)
	scenarioCounts := make(map[string]int)
	allObs := make([]BenchmarkCaseObservation, 0, len(cases))

	for _, c := range cases {
		scenarioCounts[c.Scenario]++
		if _, ok := scenarioAcc[c.Scenario]; !ok {
			scenarioAcc[c.Scenario] = make(map[string]*armAccumulator, len(arms))
			for _, arm := range arms {
				scenarioAcc[c.Scenario][arm] = newArmAccumulator(arm)
			}
		}
		obs := BenchmarkCaseObservation{
			RecordType:   "observation",
			Operation:    operation,
			CaseID:       c.ID,
			Scenario:     c.Scenario,
			SubScenario:  c.SubScenario,
			Language:     c.Language,
			Protocol:     c.Protocol,
			ReviewStatus: c.ReviewStatus,
			Arms:         make(map[string]BenchmarkArmObservation, len(arms)),
		}
		promptInput := EffectivePrompt{
			SystemPrompt: c.SystemPrompt,
			Messages:     cloneMessages(c.Messages),
			Tools:        cloneTools(c.Tools),
		}
		baselineTokens := tc.MeasurePromptBaseline(promptInput)
		origInv := extractPromptInvariants(promptInput)
		for _, arm := range arms {
			tr := runOfflineArmWithBaseline(arm, promptInput, baselineTokens, origInv, armCounters[arm], cache)
			grade := GradeBenchmarkPromptOffline(c, tr.Prompt)
			armObs := BenchmarkArmObservation{
				Arm:                   arm,
				ArmName:               BenchmarkArmNames[arm],
				OriginalTokens:        tr.OriginalTokens,
				EffectiveTokens:       tr.EffectiveTokens,
				SavedTokens:           tr.OriginalTokens - tr.EffectiveTokens,
				CompilerInputTokens:   tr.CompilerInputTokens,
				CompilerOutputTokens:  tr.CompilerOutputTokens,
				ValidatorInputTokens:  tr.ValidatorInputTokens,
				ValidatorOutputTokens: tr.ValidatorOutputTokens,
				ExtraLatencyMS:        tr.ExtraLatencyMS,
				Adopted:               tr.Adopted,
				Fallback:              tr.Fallback,
				FallbackReason:        tr.FallbackReason,
				StrategyDetail:        tr.StrategyDetail,
				CacheHit:              tr.CacheHit,
				Grade:                 grade,
			}
			obs.Arms[arm] = armObs
			globalAcc[arm].add(armObs)
			scenarioAcc[c.Scenario][arm].add(armObs)
		}
		allObs = append(allObs, obs)
		if streamWriter != nil {
			enc := json.NewEncoder(streamWriter)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(obs); err != nil {
				return BenchmarkRunSummary{}, err
			}
		}
	}

	summary := buildBenchmarkSummary(
		operation,
		BenchmarkModeCompiler,
		SemanticModeOfflineRubricOnly,
		false,
		"Offline deterministic rubric & compression benchmark (0 network requests). Local compression & tool distillation run the shared production internal/compression + internal/verification kernel; offline Arm C/D dense rewriting uses a deterministic local simulation harness. Does NOT substitute for live upstream LLM semantic accuracy; run with --live to measure real model outputs.",
		reviewSummary,
		tc.Encoding(),
		pricing,
		arms,
		len(cases),
		0,
		0,
		elapsed(started),
		allObs,
		globalAcc,
		scenarioAcc,
		scenarioCounts,
	)

	if streamWriter != nil && writeSummary {
		enc := json.NewEncoder(streamWriter)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(summary); err != nil {
			return BenchmarkRunSummary{}, err
		}
	}
	return summary, nil
}

// RunBenchmarkLive executes live HTTP A/B/C/D evaluation against a real Babel service
// (for Arms B/C/D compile + validate) and a real OpenAI-compatible upstream model endpoint.
func RunBenchmarkLive(o benchmarkOptions, consumerChatURL, consumerKey string, cases []BenchmarkCase, datasetSHA string, arms []string, writer io.Writer) (BenchmarkRunSummary, error) {
	return runBenchmarkLiveInternal(o, consumerChatURL, consumerKey, cases, datasetSHA, arms, writer, true)
}

func runBenchmarkLiveInternal(o benchmarkOptions, consumerChatURL, consumerKey string, cases []BenchmarkCase, datasetSHA string, arms []string, writer io.Writer, writeSummary bool) (BenchmarkRunSummary, error) {
	started := time.Now()
	tc, err := NewBenchmarkTokenCounter(o.tokenEncoding)
	if err != nil {
		return BenchmarkRunSummary{}, err
	}
	reviewSummary := ComputeReviewStatus(cases, datasetSHA)
	if o.goldenOnly {
		reviewSummary.GoldenOnly = true
	}

	manifest := Record{
		"record_type":             "manifest",
		"format_version":          1,
		"started_at_utc":          time.Now().UTC().Format(time.RFC3339Nano),
		"operation":               "benchmark_live_abcd",
		"dataset_version":         reviewSummary.DatasetVersion,
		"dataset_sha256":          datasetSHA,
		"semantic_fidelity_mode":  SemanticModeLiveUpstreamModel,
		"live_semantic_evaluated": true,
		"endpoint":                o.endpoint,
		"profile":                 o.profile,
		"validation_profile":      o.validationProfile,
		"validation_mode":         o.validationMode,
		"consumer_endpoint":       consumerChatURL,
		"consumer_model":          o.consumerModel,
		"consumer_key_env":        o.consumerKeyEnv,
		"token_encoding":          tc.Encoding(),
		"arms_requested":          arms,
		"cases_total":             len(cases),
		"concurrency":             o.concurrency,
		"max_requests":            o.maxRequests,
		"pricing_snapshot":        o.pricing,
		"human_review_coverage":   reviewSummary,
	}
	if err := writeRecord(writer, manifest); err != nil {
		return BenchmarkRunSummary{}, err
	}

	var requestsUsed atomic.Int64
	var skippedBudget atomic.Int64
	reserveRequest := func() bool {
		for {
			cur := requestsUsed.Load()
			if cur >= int64(o.maxRequests) {
				return false
			}
			if requestsUsed.CompareAndSwap(cur, cur+1) {
				return true
			}
		}
	}

	client, closeIdle := newDirectHTTPClient(o.timeout)
	defer closeIdle()

	valProfile := o.validationProfile
	if valProfile == "" {
		valProfile = o.profile
	}

	evalOneCase := func(c BenchmarkCase) BenchmarkCaseObservation {
		origPrompt := EffectivePrompt{
			SystemPrompt: c.SystemPrompt,
			Messages:     cloneMessages(c.Messages),
			Tools:        cloneTools(c.Tools),
		}
		origTokens := tc.Count(origPrompt.FullText())
		obs := BenchmarkCaseObservation{
			RecordType:   "observation",
			Operation:    "benchmark_live_abcd",
			CaseID:       c.ID,
			Scenario:     c.Scenario,
			SubScenario:  c.SubScenario,
			Language:     c.Language,
			Protocol:     c.Protocol,
			ReviewStatus: c.ReviewStatus,
			Arms:         make(map[string]BenchmarkArmObservation, len(arms)),
		}

		for _, arm := range arms {
			armObs := BenchmarkArmObservation{
				Arm:             arm,
				ArmName:         BenchmarkArmNames[arm],
				OriginalTokens:  origTokens,
				EffectiveTokens: origTokens,
			}

			effectivePrompt := origPrompt.Clone()
			compStart := time.Now()

			// Stage 1: Babel prompt preparation for Arms B, C, D.
			switch arm {
			case "A":
				armObs.StrategyDetail = "raw_prompt_passthrough"
			case "B":
				if !reserveRequest() {
					skippedBudget.Add(1)
					armObs.SkippedByBudget = true
					obs.Arms[arm] = armObs
					continue
				}
				payload := Record{
					"text":           c.SystemPrompt,
					"profile":        o.profile,
					"mode":           "mixed",
					"domains":        c.Domains,
					"strategy":       "local",
					"verify":         false,
					"strict_gate":    false,
					"no_cache":       true,
					"token_encoding": tc.Encoding(),
				}
				status, body := requestJSONWithClient(client, o.endpoint+"/api/compile", payload)
				armObs.ExtraLatencyMS = float64(time.Since(compStart).Microseconds()) / 1000.0
				if status != http.StatusOK || !nonempty(body["compiled"]) {
					armObs.Fallback = true
					armObs.FallbackReason = "compile_error_fallback"
					armObs.Error = fmt.Sprintf("babel_local_compile_http_%d", status)
				} else {
					candPrompt := origPrompt.Clone()
					candPrompt.SystemPrompt = textValue(body["compiled"])
					// Also apply rubric-blind deterministic tool output distillation locally on tool messages.
					for i := range candPrompt.Messages {
						if candPrompt.Messages[i].Role == "tool" {
							candPrompt.Messages[i].Content = LocalDistillToolOutput(candPrompt.Messages[i].Content)
						}
					}
					candTok := tc.Count(candPrompt.FullText())
					if candTok < origTokens {
						effectivePrompt = candPrompt
						armObs.EffectiveTokens = candTok
						armObs.Adopted = true
						armObs.StrategyDetail = "adopted_live_babel_local"
					} else {
						armObs.Fallback = true
						armObs.FallbackReason = "candidate_not_smaller"
					}
				}

			case "C":
				if !reserveRequest() {
					skippedBudget.Add(1)
					armObs.SkippedByBudget = true
					obs.Arms[arm] = armObs
					continue
				}
				compileReq := Record{
					"text":           c.SystemPrompt,
					"profile":        o.profile,
					"mode":           "mixed",
					"domains":        c.Domains,
					"strategy":       "deep",
					"verify":         false,
					"strict_gate":    false,
					"no_cache":       true,
					"token_encoding": tc.Encoding(),
				}
				cStatus, cBody := requestJSONWithClient(client, o.endpoint+"/api/compile", compileReq)
				cIn, cOut := extractUsageTokens(cBody, tc.Count(c.SystemPrompt), tc.Count(textValue(cBody["compiled"])))
				armObs.CompilerInputTokens = cIn
				armObs.CompilerOutputTokens = cOut

				if cStatus != http.StatusOK || !nonempty(cBody["compiled"]) {
					armObs.ExtraLatencyMS = float64(time.Since(compStart).Microseconds()) / 1000.0
					armObs.Fallback = true
					armObs.FallbackReason = "compile_error_fallback"
					armObs.Error = fmt.Sprintf("babel_compile_http_%d", cStatus)
				} else {
					candSys := textValue(cBody["compiled"])
					if !reserveRequest() {
						armObs.ExtraLatencyMS = float64(time.Since(compStart).Microseconds()) / 1000.0
						skippedBudget.Add(1)
						armObs.SkippedByBudget = true
						obs.Arms[arm] = armObs
						continue
					}
					valReq := Record{
						"text":            c.SystemPrompt,
						"candidate":       candSys,
						"profile":         valProfile,
						"validation_mode": o.validationMode,
					}
					if o.readerProfile != "" {
						valReq["reader_profile"] = o.readerProfile
					}
					vStatus, vBody := requestJSONWithClient(client, o.endpoint+"/api/validate", valReq)
					armObs.ExtraLatencyMS = float64(time.Since(compStart).Microseconds()) / 1000.0
					vIn, vOut := extractUsageTokens(vBody, tc.Count(c.SystemPrompt)+tc.Count(candSys), 36)
					armObs.ValidatorInputTokens = vIn
					armObs.ValidatorOutputTokens = vOut
					valCat, _ := ValidationObservation(vStatus, vBody, o.validationMode)
					candPrompt := origPrompt.Clone()
					candPrompt.SystemPrompt = candSys
					candTok := tc.Count(candPrompt.FullText())
					if valCat == "passed" && candTok < origTokens {
						effectivePrompt = candPrompt
						armObs.EffectiveTokens = candTok
						armObs.Adopted = true
						armObs.StrategyDetail = "adopted_live_llm_compile_verify"
					} else {
						armObs.Fallback = true
						if valCat == "failed" {
							armObs.FallbackReason = "validation_failed_fallback"
						} else if valCat != "passed" {
							armObs.FallbackReason = "validation_error_fallback"
							armObs.Error = fmt.Sprintf("babel_validate_%s_http_%d", valCat, vStatus)
						} else {
							armObs.FallbackReason = "candidate_not_smaller"
						}
					}
				}

			case "D":
				if !reserveRequest() {
					skippedBudget.Add(1)
					armObs.SkippedByBudget = true
					obs.Arms[arm] = armObs
					continue
				}
				compileReq := Record{
					"text":            c.SystemPrompt,
					"profile":         o.profile,
					"mode":            "mixed",
					"domains":         c.Domains,
					"strategy":        "auto",
					"verify":          true,
					"strict_gate":     true,
					"no_cache":        false,
					"token_encoding":  tc.Encoding(),
					"validation_mode": o.validationMode,
				}
				if o.validationProfile != "" {
					compileReq["audit_profile"] = o.validationProfile
				}
				if o.readerProfile != "" {
					compileReq["reader_profile"] = o.readerProfile
				}
				cStatus, cBody := requestJSONWithClient(client, o.endpoint+"/api/compile", compileReq)
				armObs.ExtraLatencyMS = float64(time.Since(compStart).Microseconds()) / 1000.0
				cachedFlag, _ := cBody["cache_hit"].(bool)
				armObs.CacheHit = cachedFlag
				strategyReturned := strings.ToLower(strings.TrimSpace(textValue(cBody["strategy"])))
				isLocalStrategy := strings.HasPrefix(strategyReturned, "local")
				if !cachedFlag && !isLocalStrategy && (cStatus == http.StatusOK || cStatus == http.StatusUnprocessableEntity) {
					candText := textValue(cBody["compiled"])
					cIn, cOut := extractUsageTokens(cBody, tc.Count(c.SystemPrompt), tc.Count(candText))
					armObs.CompilerInputTokens = cIn
					armObs.CompilerOutputTokens = cOut
					vIn, vOut := extractArmDValidatorTokens(cBody, tc.Count(c.SystemPrompt), tc.Count(candText))
					armObs.ValidatorInputTokens = vIn
					armObs.ValidatorOutputTokens = vOut
				}
				if cStatus == http.StatusUnprocessableEntity {
					// Babel strict_gate rejected candidate via validation guard: clean fallback to raw, not a transport error!
					armObs.Fallback = true
					armObs.FallbackReason = "validation_failed_fallback"
					armObs.StrategyDetail = "fallback_raw_after_strict_gate_422"
				} else if cStatus != http.StatusOK || !nonempty(cBody["compiled"]) {
					armObs.Fallback = true
					armObs.FallbackReason = "full_auto_error_fallback"
					if cStatus != http.StatusOK {
						armObs.Error = fmt.Sprintf("babel_auto_http_%d", cStatus)
					}
				} else {
					candPrompt := origPrompt.Clone()
					candPrompt.SystemPrompt = textValue(cBody["compiled"])
					for i := range candPrompt.Messages {
						if candPrompt.Messages[i].Role == "tool" {
							candPrompt.Messages[i].Content = LocalDistillToolOutput(candPrompt.Messages[i].Content)
						}
					}
					candTok := tc.Count(candPrompt.FullText())
					if candTok < origTokens {
						effectivePrompt = candPrompt
						armObs.EffectiveTokens = candTok
						armObs.Adopted = true
						if cachedFlag {
							armObs.StrategyDetail = "adopted_live_cache_hit"
						} else if isLocalStrategy {
							armObs.StrategyDetail = "adopted_live_local_auto"
						} else {
							armObs.StrategyDetail = "adopted_live_full_auto"
						}
					} else {
						armObs.Fallback = true
						armObs.FallbackReason = "candidate_not_smaller"
					}
				}
			}

			armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens

			// Stage 2: Send effective arm prompt to real upstream consumer model & grade response!
			if !reserveRequest() {
				skippedBudget.Add(1)
				armObs.SkippedByBudget = true
				obs.Arms[arm] = armObs
				continue
			}
			uStatus, uBody, uText, uToolCalls := requestBenchmarkConsumerChat(client, consumerChatURL, o.consumerModel, consumerKey, effectivePrompt)
			if uStatus != http.StatusOK || (strings.TrimSpace(uText) == "" && len(uToolCalls) == 0) {
				if armObs.Error == "" {
					armObs.Error = fmt.Sprintf("consumer_http_%d", uStatus)
				}
				armObs.Grade = CaseArmGrade{
					ConstraintsTotal: len(c.Rubric.Constraints),
					LiteralsTotal:    len(c.Rubric.RequiredLiterals),
					NumbersTotal:     len(c.Rubric.RequiredNumbers),
					HasToolCheck:     c.Rubric.ExpectedTool != nil,
					FailureReasons:   []string{fmt.Sprintf("consumer_error_http_%d", uStatus)},
				}
			} else {
				// Keep OriginalTokens and EffectiveTokens on the exact same measurement basis:
				// if Arm A succeeded with upstream-reported prompt_tokens, use upstream billing basis
				// across arms that also report prompt_tokens; otherwise retain exact BPE counts.
				if usage := object(uBody["usage"]); usage != nil {
					if pt, ok := integer(usage["prompt_tokens"]); ok && pt > 0 {
						if arm == "A" {
							armObs.OriginalTokens = int(pt)
							armObs.EffectiveTokens = int(pt)
							armObs.SavedTokens = 0
						} else if armA, hasA := obs.Arms["A"]; hasA && armA.Error == "" && !armA.SkippedByBudget && armA.OriginalTokens > 0 {
							armObs.OriginalTokens = armA.OriginalTokens
							armObs.EffectiveTokens = int(pt)
							armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens
						}
					}
				}
				armObs.Grade = GradeBenchmarkResponseLiveWithPrompt(c, effectivePrompt, uText, uToolCalls)
			}

			obs.Arms[arm] = armObs
		}
		return obs
	}

	results := make([]BenchmarkCaseObservation, len(cases))
	if o.concurrency <= 1 || len(cases) <= 1 {
		for i, c := range cases {
			results[i] = evalOneCase(c)
		}
	} else {
		workers := o.concurrency
		if workers > len(cases) {
			workers = len(cases)
		}
		jobs := make(chan int, len(cases))
		for i := range cases {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					results[idx] = evalOneCase(cases[idx])
				}
			}()
		}
		wg.Wait()
	}

	globalAcc := make(map[string]*armAccumulator, len(arms))
	for _, arm := range arms {
		globalAcc[arm] = newArmAccumulator(arm)
	}
	scenarioAcc := make(map[string]map[string]*armAccumulator)
	scenarioCounts := make(map[string]int)

	enc := json.NewEncoder(writer)
	enc.SetEscapeHTML(false)
	for _, obs := range results {
		scenarioCounts[obs.Scenario]++
		if _, ok := scenarioAcc[obs.Scenario]; !ok {
			scenarioAcc[obs.Scenario] = make(map[string]*armAccumulator, len(arms))
			for _, arm := range arms {
				scenarioAcc[obs.Scenario][arm] = newArmAccumulator(arm)
			}
		}
		for _, arm := range arms {
			if ao, ok := obs.Arms[arm]; ok {
				globalAcc[arm].add(ao)
				scenarioAcc[obs.Scenario][arm].add(ao)
			}
		}
		if err := enc.Encode(obs); err != nil {
			return BenchmarkRunSummary{}, err
		}
	}

	summary := buildBenchmarkSummary(
		"benchmark_live_abcd",
		BenchmarkModeCompiler,
		SemanticModeLiveUpstreamModel,
		true,
		"Live A/B/C/D evaluation against real Babel HTTP service and consumer model endpoint. Upstream model identity is self-reported by endpoint; review human_review_coverage alongside scores.",
		reviewSummary,
		tc.Encoding(),
		o.pricing,
		arms,
		len(cases),
		requestsUsed.Load(),
		skippedBudget.Load(),
		elapsed(started),
		results,
		globalAcc,
		scenarioAcc,
		scenarioCounts,
	)

	if writer != nil && writeSummary {
		if err := enc.Encode(summary); err != nil {
			return BenchmarkRunSummary{}, err
		}
	}
	return summary, nil
}

func extractUsageTokens(body Record, fallbackIn, fallbackOut int) (int, int) {
	if usage := object(body["usage"]); usage != nil {
		inTok, ok1 := integer(usage["prompt_tokens"])
		outTok, ok2 := integer(usage["completion_tokens"])
		if !ok1 {
			inTok, ok1 = integer(usage["input_tokens"])
		}
		if !ok2 {
			outTok, ok2 = integer(usage["output_tokens"])
		}
		if ok1 && ok2 && inTok >= 0 && outTok >= 0 {
			return int(inTok), int(outTok)
		}
	}
	return fallbackIn, fallbackOut
}

// extractArmDValidatorTokens inspects /api/compile's validation receipt so zero LLM
// validator tokens are charged for local-only checks (`local_checks`, `local_fast`, `none`),
// while real LLM validation (`llm_compare`, `blind_read`) uses reported validation usage
// when present and falls back to a BPE estimate otherwise.
func extractArmDValidatorTokens(body Record, origSysTok, candSysTok int) (int, int) {
	valObj := object(body["validation"])
	if valObj == nil {
		return 0, 0
	}
	method := strings.ToLower(strings.TrimSpace(textValue(valObj["method"])))
	switch method {
	case "", "none", "local_checks", "local_fast":
		return 0, 0
	}
	// Prefer explicit validation usage if reported by the service.
	if valUsage := object(valObj["usage"]); valUsage != nil {
		return extractUsageTokens(Record{"usage": valUsage}, origSysTok+candSysTok, 36)
	}
	if valUsage := object(body["validation_usage"]); valUsage != nil {
		return extractUsageTokens(Record{"usage": valUsage}, origSysTok+candSysTok, 36)
	}
	if method == "blind_read" {
		// Blind mode executes reader(candidate) + comparator(original, reading).
		return origSysTok + 2*candSysTok, 160
	}
	return origSysTok + candSysTok, 36
}

func requestBenchmarkConsumerChat(client *http.Client, chatURL, model, apiKey string, prompt EffectivePrompt) (int, Record, string, []ParsedToolCall) {
	msgs := make([]Record, 0, 1+len(prompt.Messages))
	msgs = append(msgs, Record{"role": "system", "content": prompt.SystemPrompt})
	for _, m := range prompt.Messages {
		rec := Record{"role": m.Role, "content": m.Content}
		if m.Role == "tool" && m.ToolCallID != "" {
			rec["tool_call_id"] = m.ToolCallID
		}
		msgs = append(msgs, rec)
	}
	payload := Record{
		"model":       model,
		"temperature": 0,
		"max_tokens":  512,
		"messages":    msgs,
	}
	if len(prompt.Tools) > 0 {
		openAITools := make([]Record, 0, len(prompt.Tools))
		for _, t := range prompt.Tools {
			props := Record{}
			for pname, ptype := range t.ParamTypes {
				props[pname] = Record{"type": ptype}
			}
			openAITools = append(openAITools, Record{
				"type": "function",
				"function": Record{
					"name":        t.Name,
					"description": t.Description,
					"parameters": Record{
						"type":       "object",
						"properties": props,
						"required":   t.RequiredParams,
					},
				},
			})
		}
		payload["tools"] = openAITools
	}

	var data bytes.Buffer
	if err := writeRecord(&data, payload); err != nil {
		return 0, Record{"response_error": "invalid_request"}, "", nil
	}
	req, err := http.NewRequest(http.MethodPost, chatURL, &data)
	if err != nil {
		return 0, Record{"response_error": "transport_error"}, "", nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return 0, Record{"response_error": "transport_error"}, "", nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return resp.StatusCode, Record{"response_error": "transport_error"}, "", nil
	}
	if len(raw) > maxResponseBytes {
		return resp.StatusCode, Record{"response_error": "response_too_large"}, "", nil
	}
	body, err := DecodeRecord(raw)
	if err != nil {
		return resp.StatusCode, Record{"response_error": "invalid_json"}, "", nil
	}
	return resp.StatusCode, body, extractConsumerMessageText(body), ExtractConsumerToolCalls(body)
}

func buildBenchmarkSummary(
	operation, benchmarkMode, semanticMode string,
	liveEvaluated bool,
	disclaimer string,
	review BenchmarkReviewSummary,
	encoding string,
	pricing BenchmarkPricing,
	arms []string,
	casesTotal int,
	netReqs, skipped int64,
	elapsedSec float64,
	observations []BenchmarkCaseObservation,
	globalAcc map[string]*armAccumulator,
	scenarioAcc map[string]map[string]*armAccumulator,
	scenarioCounts map[string]int,
) BenchmarkRunSummary {
	if benchmarkMode == "" {
		benchmarkMode = BenchmarkModeCompiler
	}
	hasA := false
	hasD := false
	for _, arm := range arms {
		if arm == "A" {
			hasA = true
		}
		if arm == "D" {
			hasD = true
		}
	}

	armMetrics := make(map[string]BenchmarkArmMetrics, len(arms))
	for _, arm := range arms {
		var paired *pairedArmIntersection
		if hasA {
			p := computePairedIntersectionForArm(observations, arm, pricing)
			paired = &p
		}
		armMetrics[arm] = globalAcc[arm].finalize(pricing, casesTotal, hasA, paired, liveEvaluated)
	}

	obsByScenario := make(map[string][]BenchmarkCaseObservation, len(BenchmarkScenarios))
	for _, obs := range observations {
		obsByScenario[obs.Scenario] = append(obsByScenario[obs.Scenario], obs)
	}

	byScenario := make([]BenchmarkScenarioBreakdown, 0, len(BenchmarkScenarios))
	for _, sc := range BenchmarkScenarios {
		cnt := scenarioCounts[sc]
		if cnt == 0 {
			continue
		}
		scObs := obsByScenario[sc]
		scArms := make(map[string]BenchmarkArmMetrics, len(arms))
		for _, arm := range arms {
			var paired *pairedArmIntersection
			if hasA {
				p := computePairedIntersectionForArm(scObs, arm, pricing)
				paired = &p
			}
			scArms[arm] = scenarioAcc[sc][arm].finalize(pricing, cnt, hasA, paired, liveEvaluated)
		}
		byScenario = append(byScenario, BenchmarkScenarioBreakdown{
			Scenario: sc,
			Cases:    cnt,
			Arms:     scArms,
		})
	}

	var pairedAD *PairedArmComparison
	if hasA && hasD {
		pairedAD = ComputePairedArmComparison(observations, "A", "D", pricing)
		if !liveEvaluated {
			pairedAD.OperatingCostObserved = false
			pairedAD.OperatingCostBasis = OperatingCostBasisOfflineSimulated
		} else if !pairedAD.OperatingCostObserved && pairedAD.OperatingCostBasis == "" {
			pairedAD.OperatingCostBasis = OperatingCostBasisMixedEstimate
		}
	}

	summaryOpObserved := false
	summaryOpBasis := OperatingCostBasisOfflineSimulated
	if liveEvaluated {
		allObs := len(arms) > 0
		for _, arm := range arms {
			if !armMetrics[arm].OperatingCostObserved {
				allObs = false
				break
			}
		}
		summaryOpObserved = allObs
		if allObs {
			summaryOpBasis = OperatingCostBasisRequestLedger
		} else {
			summaryOpBasis = OperatingCostBasisMixedEstimate
		}
	}

	return BenchmarkRunSummary{
		RecordType:             "summary",
		Operation:              operation,
		BenchmarkMode:          benchmarkMode,
		GoldenOnly:             review.GoldenOnly,
		DatasetVersion:         review.DatasetVersion,
		DatasetSHA256:          review.DatasetSHA256,
		SemanticFidelityMode:   semanticMode,
		LiveSemanticEvaluated:  liveEvaluated,
		ExecutionDisclaimer:    disclaimer,
		TokenEncoding:          encoding,
		PricingSnapshot:        pricing,
		OperatingCostObserved:  summaryOpObserved,
		OperatingCostBasis:     summaryOpBasis,
		HumanReviewCoverage:    review,
		CasesTotal:             casesTotal,
		ArmsRequested:          arms,
		NetworkRequests:        netReqs,
		WorkloadHTTPRequests:   netReqs,
		ManagementHTTPRequests: 0,
		TotalHTTPRequests:      netReqs,
		SkippedByBudget:        skipped,
		ElapsedSeconds:         elapsedSec,
		Arms:                   armMetrics,
		PairedAD:               pairedAD,
		ByScenario:             byScenario,
	}
}

// EvaluateBenchmarkGates verifies 100% paired coverage, latency budgets, compression
// efficiency floor, fallback ceiling, zero literal/numeric/ambiguity regression,
// arm contract comparability (live proxy-e2e), and net-cost positivity (when operating
// costs are observed).
func EvaluateBenchmarkGates(summary BenchmarkRunSummary, t BenchmarkGateThresholds) BenchmarkGateReport {
	var checks []BenchmarkGateCheck
	var disabledChecks []string
	add := func(name, arm, op string, actual, threshold float64, passed bool, detail string) {
		checks = append(checks, BenchmarkGateCheck{
			Name: name, Arm: arm, Op: op, Actual: actual, Threshold: threshold, Passed: passed, Detail: detail,
		})
	}

	isLiveProxyE2E := summary.LiveSemanticEvaluated && summary.BenchmarkMode == BenchmarkModeProxyE2E

	// Enforce 100% paired coverage and zero incomplete/infra-error/budget-skipped arms for formal gates (R2-P2-14 & A-P2-10).
	_, hasA := summary.Arms["A"]
	for _, arm := range summary.ArmsRequested {
		m, ok := summary.Arms[arm]
		if !ok {
			add("paired_coverage_complete", arm, "==", 0.0, 1.0, false,
				fmt.Sprintf("Arm %s missing from summary", arm))
			continue
		}
		cov := 0.0
		if summary.CasesTotal > 0 {
			cov = float64(m.PairedCases) / float64(summary.CasesTotal)
		}
		complete := !m.Incomplete && m.CompletedCases == summary.CasesTotal && m.InfrastructureErrorCases == 0 && m.SkippedByBudget == 0 && (!hasA || m.PairedCases == summary.CasesTotal)
		add("paired_coverage_complete", arm, "==", roundRate(cov), 1.0, complete,
			fmt.Sprintf("Arm %s completed=%d/%d paired=%d/%d infra_errors=%d skipped_by_budget=%d incomplete=%t",
				arm, m.CompletedCases, summary.CasesTotal, m.PairedCases, summary.CasesTotal, m.InfrastructureErrorCases, m.SkippedByBudget, m.Incomplete))
		if isLiveProxyE2E {
			val := 0.0
			if m.ContractSatisfied && m.Comparable {
				val = 1.0
			}
			detail := fmt.Sprintf("Arm %s execution contract satisfied (comparable=%t)", arm, m.Comparable)
			if m.NonComparableReason != "" {
				detail = fmt.Sprintf("Arm %s non_comparable: %s", arm, m.NonComparableReason)
			}
			add("arm_contract_comparable", arm, "==", val, 1.0, m.ContractSatisfied && m.Comparable, detail)
		}
	}

	if t.RequireZeroLitNumReg {
		for _, arm := range summary.ArmsRequested {
			m, ok := summary.Arms[arm]
			if !ok {
				continue
			}
			if m.PromptLiteralRetention != nil {
				add("zero_literal_regression", arm, "==", *m.PromptLiteralRetention, 1.0,
					*m.PromptLiteralRetention == 1.0,
					fmt.Sprintf("prompt literal retention %.4f (must be 1.0)", *m.PromptLiteralRetention))
			}
			if m.PromptNumericRetention != nil {
				add("zero_numeric_regression", arm, "==", *m.PromptNumericRetention, 1.0,
					*m.PromptNumericRetention == 1.0,
					fmt.Sprintf("prompt numeric retention %.4f (must be 1.0)", *m.PromptNumericRetention))
			}
			if m.AmbiguityPreservationRate != nil {
				add("zero_ambiguity_regression", arm, "==", *m.AmbiguityPreservationRate, 1.0,
					*m.AmbiguityPreservationRate == 1.0,
					fmt.Sprintf("ambiguity preservation %.4f (must be 1.0)", *m.AmbiguityPreservationRate))
			}
		}
	}

	if mB, ok := summary.Arms["B"]; ok {
		add("compression_floor_local", "B", ">=", mB.TokenSavingsRate, t.ArmBMinTokenSavingsRate,
			!mB.Incomplete && mB.TokenSavingsRate >= t.ArmBMinTokenSavingsRate,
			fmt.Sprintf("Arm B token savings %.2f%% >= %.2f%% (paired=%d/%d)", mB.TokenSavingsRate*100, t.ArmBMinTokenSavingsRate*100, mB.PairedCases, summary.CasesTotal))
		add("fallback_ceiling_local", "B", "<=", mB.FallbackRate, t.ArmBMaxFallbackRate,
			mB.FallbackRate <= t.ArmBMaxFallbackRate,
			fmt.Sprintf("Arm B fallback rate %.2f%% <= %.2f%%", mB.FallbackRate*100, t.ArmBMaxFallbackRate*100))
		add("latency_mean_budget_local", "B", "<=", mB.ExtraLatencyMS.MeanMS, t.ArmBMaxMeanLatencyMS,
			mB.ExtraLatencyMS.MeanMS <= t.ArmBMaxMeanLatencyMS,
			fmt.Sprintf("Arm B mean latency %.3fms <= %.1fms", mB.ExtraLatencyMS.MeanMS, t.ArmBMaxMeanLatencyMS))
		add("latency_p95_budget_local", "B", "<=", mB.ExtraLatencyMS.P95MS, t.ArmBMaxP95LatencyMS,
			mB.ExtraLatencyMS.P95MS <= t.ArmBMaxP95LatencyMS,
			fmt.Sprintf("Arm B p95 latency %.3fms <= %.1fms", mB.ExtraLatencyMS.P95MS, t.ArmBMaxP95LatencyMS))
		if t.RequireNetCostPositive && hasA {
			if isLiveProxyE2E && (!mB.OperatingCostObserved || mB.GrossUpstreamSavingsOnly) {
				disabledChecks = append(disabledChecks, "net_cost_positive_local: disabled (live operating cost unobserved; gross upstream savings only)")
			} else {
				add("net_cost_positive_local", "B", "<", mB.NetCostDeltaUSD, 0.0,
					!mB.Incomplete && mB.PairedCases == summary.CasesTotal && mB.NetCostDeltaUSD < 0.0,
					fmt.Sprintf("Arm B paired net cost delta $%.6f < $0 (paired=%d/%d, net saved $%.6f)", mB.NetCostDeltaUSD, mB.PairedCases, summary.CasesTotal, mB.NetSavingsUSD))
			}
		}
	}

	if mC, ok := summary.Arms["C"]; ok {
		add("fallback_ceiling_llm_verify", "C", "<=", mC.FallbackRate, t.ArmCMaxFallbackRate,
			mC.FallbackRate <= t.ArmCMaxFallbackRate,
			fmt.Sprintf("Arm C fallback rate %.2f%% <= %.2f%%", mC.FallbackRate*100, t.ArmCMaxFallbackRate*100))
	}

	if mD, ok := summary.Arms["D"]; ok {
		add("compression_floor_full_auto", "D", ">=", mD.TokenSavingsRate, t.ArmDMinTokenSavingsRate,
			!mD.Incomplete && mD.TokenSavingsRate >= t.ArmDMinTokenSavingsRate,
			fmt.Sprintf("Arm D token savings %.2f%% >= %.2f%% (paired=%d/%d)", mD.TokenSavingsRate*100, t.ArmDMinTokenSavingsRate*100, mD.PairedCases, summary.CasesTotal))
		add("fallback_ceiling_full_auto", "D", "<=", mD.FallbackRate, t.ArmDMaxFallbackRate,
			mD.FallbackRate <= t.ArmDMaxFallbackRate,
			fmt.Sprintf("Arm D fallback rate %.2f%% <= %.2f%%", mD.FallbackRate*100, t.ArmDMaxFallbackRate*100))
		add("latency_mean_budget_full_auto", "D", "<=", mD.ExtraLatencyMS.MeanMS, t.ArmDMaxMeanLatencyMS,
			mD.ExtraLatencyMS.MeanMS <= t.ArmDMaxMeanLatencyMS,
			fmt.Sprintf("Arm D mean latency %.3fms <= %.1fms", mD.ExtraLatencyMS.MeanMS, t.ArmDMaxMeanLatencyMS))
		add("latency_p95_budget_full_auto", "D", "<=", mD.ExtraLatencyMS.P95MS, t.ArmDMaxP95LatencyMS,
			mD.ExtraLatencyMS.P95MS <= t.ArmDMaxP95LatencyMS,
			fmt.Sprintf("Arm D p95 latency %.3fms <= %.1fms", mD.ExtraLatencyMS.P95MS, t.ArmDMaxP95LatencyMS))
		if t.RequireNetCostPositive && hasA {
			if isLiveProxyE2E && (!mD.OperatingCostObserved || mD.GrossUpstreamSavingsOnly) {
				disabledChecks = append(disabledChecks, "net_cost_positive_full_auto: disabled (live operating cost unobserved; gross upstream savings only)")
			} else {
				add("net_cost_positive_full_auto", "D", "<", mD.NetCostDeltaUSD, 0.0,
					!mD.Incomplete && mD.PairedCases == summary.CasesTotal && mD.NetCostDeltaUSD < 0.0,
					fmt.Sprintf("Arm D paired net cost delta $%.6f < $0 (paired=%d/%d, net saved $%.6f)", mD.NetCostDeltaUSD, mD.PairedCases, summary.CasesTotal, mD.NetSavingsUSD))
			}
		}
	}

	allPass := true
	for _, ch := range checks {
		if !ch.Passed {
			allPass = false
			break
		}
	}
	return BenchmarkGateReport{
		Enforced:       true,
		AllPass:        allPass,
		Checks:         checks,
		DisabledChecks: disabledChecks,
	}
}

// FormatBenchmarkMarkdown renders a human-readable GitHub-Flavored Markdown report
// with honest fidelity/review banners, 4-arm 9-metric comparison, paired A vs D
// confusion matrix & regression analytics, cost waterfall, per-scenario breakdown,
// and regression gates.
func FormatBenchmarkMarkdown(s BenchmarkRunSummary) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Babel Benchmark Report (`%s`)\n\n", s.DatasetVersion)
	fmt.Fprintf(&sb, "- **Operation**: `%s` | **Mode**: `%s`", s.Operation, s.BenchmarkMode)
	if s.GoldenOnly {
		sb.WriteString(" | **Subset**: `golden-200`")
	}
	sb.WriteString("\n")
	fmt.Fprintf(&sb, "- **Semantic Fidelity Mode**: `%s` (`live_semantic_evaluated=%t`)\n", s.SemanticFidelityMode, s.LiveSemanticEvaluated)
	fmt.Fprintf(&sb, "- **Human Review Coverage**: `%d / %d` (`%.1f%%`) — %s\n",
		s.HumanReviewCoverage.HumanReviewed, s.HumanReviewCoverage.TotalCases,
		s.HumanReviewCoverage.HumanCoverageRate*100, s.HumanReviewCoverage.HonestyDisclosure)
	if s.HumanReviewCoverage.Golden200 != nil {
		g := s.HumanReviewCoverage.Golden200
		fmt.Fprintf(&sb, "- **Golden 200 Review Coverage**: `%d / %d` (`%.1f%%`, pending=%d, needs_revision=%d)\n",
			g.HumanReviewed, g.TotalCases, g.HumanCoverageRate*100, g.PendingHumanReview, g.NeedsRevision)
	}
	fmt.Fprintf(&sb, "- **Dataset SHA-256**: `%s`\n", s.DatasetSHA256)
	fmt.Fprintf(&sb, "- **Operating Cost Provenance**: `operating_cost_observed=%t` (`operating_cost_basis=%s`)\n", s.OperatingCostObserved, s.OperatingCostBasis)
	totalHTTP := s.TotalHTTPRequests
	if totalHTTP == 0 {
		totalHTTP = s.WorkloadHTTPRequests + s.ManagementHTTPRequests
	}
	workloadHTTP := s.WorkloadHTTPRequests
	if workloadHTTP == 0 && s.NetworkRequests > 0 {
		workloadHTTP = s.NetworkRequests
	}
	fmt.Fprintf(&sb, "- **Token Encoding**: `%s` | **Cases Evaluated**: `%d` | **Workload HTTP Requests**: `%d` | **Management HTTP Requests**: `%d` | **Total HTTP Requests**: `%d` | **Skipped by Budget**: `%d`\n",
		s.TokenEncoding, s.CasesTotal, workloadHTTP, s.ManagementHTTPRequests, totalHTTP, s.SkippedByBudget)
	fmt.Fprintf(&sb, "- **Disclaimer**: %s\n\n", s.ExecutionDisclaimer)

	isGrossOnlyArm := func(m BenchmarkArmMetrics) bool {
		return m.GrossUpstreamSavingsOnly || m.OperatingCostBasis == OperatingCostBasisUnavailable
	}

	sb.WriteString("## 1. Four-Arm Comparison (All 9 Section 5.2 Metrics)\n\n")
	sb.WriteString("| Arm | Strategy | Completed / Paired | Task Success | Output Compliance | Prompt Lit / Num | Tool Acc | Param Acc | Format Acc | Token Savings | Extra Latency (mean / p50 / p95) | Net Cost (USD) | Paired Net Δ vs A | Fallback Rate |\n")
	sb.WriteString("| --- | --- | --- | ---: | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	fmtOptPct := func(v *float64) string {
		if v == nil {
			return "N/A"
		}
		return fmt.Sprintf("%.2f%%", *v*100)
	}
	for _, arm := range s.ArmsRequested {
		m := s.Arms[arm]
		statusTag := fmt.Sprintf("%d / %d", m.CompletedCases, m.PairedCases)
		if m.InfrastructureErrorCases > 0 {
			statusTag += fmt.Sprintf(" (%d err)", m.InfrastructureErrorCases)
		}
		if m.Incomplete {
			statusTag += " (INCOMPLETE)"
		}
		if m.ComparabilityStatus == "non_comparable" || !m.Comparable {
			statusTag += " (NON-COMPARABLE)"
		}
		promptRet := fmt.Sprintf("%s / %s", fmtOptPct(m.PromptLiteralRetention), fmtOptPct(m.PromptNumericRetention))
		outComp := fmtOptPct(m.OutputConstraintCompliance)
		if !s.LiveSemanticEvaluated {
			outComp = fmt.Sprintf("%.2f%% (prompt)", m.ConstraintAdherenceRate*100)
		} else if m.UnobservableConstraints > 0 {
			outComp += fmt.Sprintf(" (%d N/A)", m.UnobservableConstraints)
		}
		netCostCol := fmt.Sprintf("$%.4f", m.NetCostUSD)
		netDeltaCol := fmt.Sprintf("%+.4f", m.NetCostDeltaUSD)
		if isGrossOnlyArm(m) {
			netCostCol = "N/A (gross only)"
			netDeltaCol = fmt.Sprintf("N/A (gross -$%.4f)", m.GrossUpstreamSavingsUSD)
		}
		fmt.Fprintf(&sb, "| **%s** | `%s` | %s | %.2f%% | %s | %s | %s | %s | %.2f%% | %.2f%% | %.2f / %.2f / %.2f ms | %s | %s | %.2f%% |\n",
			m.Arm, m.ArmName, statusTag,
			m.TaskSuccessRate*100,
			outComp,
			promptRet,
			fmtOptPct(m.ToolSelectionAccuracy), fmtOptPct(m.ParameterAccuracy),
			m.OutputFormatAccuracy*100,
			m.TokenSavingsRate*100,
			m.ExtraLatencyMS.MeanMS, m.ExtraLatencyMS.P50MS, m.ExtraLatencyMS.P95MS,
			netCostCol, netDeltaCol,
			m.FallbackRate*100,
		)
	}

	sb.WriteString("\n## 2. Token & Net Cost Breakdown\n\n")
	fmt.Fprintf(&sb, "_Pricing snapshot (USD / 1M tokens): consumer_in=$%.2f, compiler_in=$%.2f, compiler_out=$%.2f, validator_in=$%.2f, validator_out=$%.2f_\n\n",
		s.PricingSnapshot.ConsumerInputUSDPer1M, s.PricingSnapshot.CompilerInputUSDPer1M,
		s.PricingSnapshot.CompilerOutputUSDPer1M, s.PricingSnapshot.ValidatorInputUSDPer1M,
		s.PricingSnapshot.ValidatorOutputUSDPer1M)
	sb.WriteString("| Arm | Orig Tokens | Effective Tokens | Saved Tokens | Upstream USD | Compiler USD | Validator USD | Net Cost USD | Paired Net Savings % | Cache Hits |\n")
	sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, arm := range s.ArmsRequested {
		m := s.Arms[arm]
		compUSD := fmt.Sprintf("$%.4f", m.CompilerCostUSD)
		valUSD := fmt.Sprintf("$%.4f", m.ValidatorCostUSD)
		netUSD := fmt.Sprintf("$%.4f", m.NetCostUSD)
		netPct := fmt.Sprintf("%.2f%%", m.NetSavingsRate*100)
		if isGrossOnlyArm(m) {
			compUSD = "N/A"
			valUSD = "N/A"
			netUSD = "N/A (gross only)"
			netPct = fmt.Sprintf("gross %.2f%%", m.GrossUpstreamSavingsRate*100)
		}
		fmt.Fprintf(&sb, "| **%s** (`%s`) | %d | %d | %d | $%.4f | %s | %s | %s | %s | %d |\n",
			m.Arm, m.ArmName, m.OriginalTokens, m.EffectiveTokens, m.SavedTokens,
			m.UpstreamInputCostUSD, compUSD, valUSD, netUSD,
			netPct, m.CacheHits)
	}

	sb.WriteString("\n## 3. Per-Scenario Token Savings & Net Savings Breakdown\n\n")
	sb.WriteString("| Scenario | Cases |")
	for _, arm := range s.ArmsRequested {
		fmt.Fprintf(&sb, " Arm %s Savings / Paired Net Δ |", arm)
	}
	sb.WriteString("\n| --- | ---: |")
	for range s.ArmsRequested {
		sb.WriteString(" ---: |")
	}
	sb.WriteString("\n")
	for _, sc := range s.ByScenario {
		fmt.Fprintf(&sb, "| `%s` | %d |", sc.Scenario, sc.Cases)
		for _, arm := range s.ArmsRequested {
			m := sc.Arms[arm]
			if isGrossOnlyArm(m) {
				fmt.Fprintf(&sb, " %.1f%% / N/A |", m.TokenSavingsRate*100)
			} else {
				fmt.Fprintf(&sb, " %.1f%% / %+.4f |", m.TokenSavingsRate*100, m.NetCostDeltaUSD)
			}
		}
		sb.WriteString("\n")
	}

	sectionNum := 4
	if s.PairedAD != nil {
		p := s.PairedAD
		fmt.Fprintf(&sb, "\n## %d. Paired A vs D Confusion Matrix & Regression Analytics\n\n", sectionNum)
		sectionNum++
		fmt.Fprintf(&sb, "- **Paired Coverage**: `%d / %d` (`%.1f%%`, complete=`%t`, excluded_infra_errors=`%d`)\n",
			p.PairedCases, p.TotalCases, p.PairedCoverageRate*100, p.Complete, p.InfrastructureErrorCases)
		if p.GrossUpstreamSavingsOnly || p.OperatingCostBasis == OperatingCostBasisUnavailable {
			fmt.Fprintf(&sb, "- **Cost Accounting**: `operating_cost_observed=false` (`operating_cost_basis=%s`, `gross_upstream_savings_only=true`, gross upstream savings=`$%.4f`; net cost unavailable)\n", p.OperatingCostBasis, p.GrossUpstreamSavingsUSD)
		} else if p.OperatingCostBasis != "" {
			fmt.Fprintf(&sb, "- **Cost Accounting**: `operating_cost_observed=%t` (`operating_cost_basis=%s`, arm_residual_operating_cost_usd=`$%.6f`)\n", p.OperatingCostObserved, p.OperatingCostBasis, p.ArmResidualOperatingCostUSD)
		}
		fmt.Fprintf(&sb, "- **Confusion Matrix**: `both_pass=%d` | `a_pass_d_fail (regressions)=%d` | `a_fail_d_pass=%d` | `both_fail=%d`\n",
			p.BothPass, p.APassDFail, p.AFailDPass, p.BothFail)
		if p.SuccessDeltaCI95 != nil && p.RegressionRateCI95 != nil {
			fmt.Fprintf(&sb, "- **Paired Task Success Delta (D - A)**: `%+.2f%%` (95%% CI `[%+.2f%%, %+.2f%%]`, `%s`) | **Regression Rate**: `%.2f%%` (95%% Wilson CI `[%.2f%%, %.2f%%]`)\n\n",
				p.TaskSuccessDelta*100, p.SuccessDeltaCI95.Lower*100, p.SuccessDeltaCI95.Upper*100, p.SuccessDeltaCI95.Method,
				p.RegressionRate*100, p.RegressionRateCI95.Lower*100, p.RegressionRateCI95.Upper*100)
		}
		if len(p.ByScenario) > 0 {
			sb.WriteString("| Scenario | Paired | Both Pass | A Pass / D Fail (Regressions) | A Fail / D Pass | Both Fail | Success Δ (95% CI) |\n")
			sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
			for _, sc := range p.ByScenario {
				ciStr := "N/A"
				if sc.DeltaCI95 != nil {
					ciStr = fmt.Sprintf("%+.2f%% [%+.2f%%, %+.2f%%]", sc.SuccessDelta*100, sc.DeltaCI95.Lower*100, sc.DeltaCI95.Upper*100)
				}
				fmt.Fprintf(&sb, "| `%s` | %d | %d | %d | %d | %d | %s |\n",
					sc.Scenario, sc.PairedCases, sc.BothPass, sc.APassDFail, sc.AFailDPass, sc.BothFail, ciStr)
			}
		}
	}

	if s.ProxyE2E != nil {
		fmt.Fprintf(&sb, "\n## %d. Proxy End-to-End Summary\n\n", sectionNum)
		sectionNum++
		if s.ProxyE2E.ExperimentalCondition != "" {
			fmt.Fprintf(&sb, "- **Experimental Condition**: `%s` (`cache_isolated_between_arms=%t`)\n",
				s.ProxyE2E.ExperimentalCondition, s.ProxyE2E.CacheIsolatedBetweenArms)
		}
		fmt.Fprintf(&sb, "- **Protocols Routed**: `openai=%d`, `anthropic=%d`, `responses=%d`\n",
			s.ProxyE2E.ProtocolsRouted["openai"], s.ProxyE2E.ProtocolsRouted["anthropic"], s.ProxyE2E.ProtocolsRouted["responses"])
		fmt.Fprintf(&sb, "- **Streaming Requested**: `%t` (`stream_responses=%d`) | **Tool History Cases**: `%d` | **Cache Prefix Checks**: `%d`\n",
			s.ProxyE2E.StreamRequested, s.ProxyE2E.StreamResponses, s.ProxyE2E.ToolHistoryCases, s.ProxyE2E.CachePrefixGuardChecked)
		fmt.Fprintf(&sb, "- **HTTP Request Accounting**: `workload_http_requests=%d`, `management_http_requests=%d`, `total_http_requests=%d`\n",
			s.ProxyE2E.WorkloadHTTPRequests, s.ProxyE2E.ManagementHTTPRequests, s.ProxyE2E.TotalHTTPRequests)
		fmt.Fprintf(&sb, "- **Operating Cost Observed**: `%t` (`operating_cost_basis=%s`, `gross_upstream_savings_only=%t`)\n",
			s.ProxyE2E.OperatingCostObserved, s.ProxyE2E.OperatingCostBasis, s.ProxyE2E.GrossUpstreamSavingsOnly)
		if len(s.ProxyE2E.ArmContracts) > 0 {
			sb.WriteString("\n| Arm | Required Contract | Profile / Preset | Operating Cost Source | Observed Strategies | Comparability |\n")
			sb.WriteString("| --- | --- | --- | --- | --- | --- |\n")
			for _, arm := range s.ArmsRequested {
				c, ok := s.ProxyE2E.ArmContracts[arm]
				if !ok {
					continue
				}
				profLabel := c.ProfileRequested
				if profLabel == "" {
					profLabel = "-"
				}
				if c.ProfileStrategyPreset != "" {
					profLabel += " (" + c.ProfileStrategyPreset + ")"
				}
				stratKeys := make([]string, 0, len(c.ObservedStrategyDistribution))
				for k := range c.ObservedStrategyDistribution {
					stratKeys = append(stratKeys, k)
				}
				sort.Strings(stratKeys)
				stratParts := make([]string, 0, len(stratKeys))
				for _, k := range stratKeys {
					stratParts = append(stratParts, fmt.Sprintf("%s:%d", k, c.ObservedStrategyDistribution[k]))
				}
				stratStr := strings.Join(stratParts, ", ")
				if stratStr == "" {
					stratStr = "-"
				}
				compLabel := c.ComparabilityStatus
				if c.NonComparableReason != "" {
					compLabel += " (" + c.NonComparableReason + ")"
				}
				fmt.Fprintf(&sb, "| **%s** | `%s` | `%s` | `%s` | `%s` | %s |\n",
					c.Arm, c.RequiredContract, profLabel, c.OperatingCostSource, stratStr, compLabel)
			}
		}
	}

	if s.RegressionGates != nil {
		status := "PASS"
		if !s.RegressionGates.AllPass {
			status = "FAIL"
		}
		fmt.Fprintf(&sb, "\n## %d. Regression Gates (%s)\n\n", sectionNum, status)
		sb.WriteString("| Gate | Arm | Result | Detail |\n")
		sb.WriteString("| --- | --- | --- | --- |\n")
		for _, ch := range s.RegressionGates.Checks {
			res := "PASS"
			if !ch.Passed {
				res = "FAIL"
			}
			fmt.Fprintf(&sb, "| `%s` | %s | %s | %s |\n", ch.Name, ch.Arm, res, ch.Detail)
		}
		if len(s.RegressionGates.DisabledChecks) > 0 {
			sb.WriteString("\n- **Disabled Gates**:\n")
			for _, dc := range s.RegressionGates.DisabledChecks {
				fmt.Fprintf(&sb, "  - %s\n", dc)
			}
		}
	}
	return sb.String()
}

// FormatReviewStatusMarkdown renders a Markdown audit table for `benchmark review-status`,
// reporting both full-dataset and Golden 200 coverage honestly.
func FormatReviewStatusMarkdown(r BenchmarkReviewSummary) string {
	var sb strings.Builder
	title := r.DatasetVersion
	if r.GoldenOnly {
		title += " — Golden 200"
	}
	fmt.Fprintf(&sb, "# Babel Benchmark Human Review Audit (`%s`)\n\n", title)
	fmt.Fprintf(&sb, "- **Dataset SHA-256**: `%s`\n", r.DatasetSHA256)
	fmt.Fprintf(&sb, "- **Coverage**: `%d / %d` (`%.1f%%`) | **Sign-off Complete**: `%t`\n",
		r.HumanReviewed, r.TotalCases, r.HumanCoverageRate*100, r.HumanSignoffComplete)
	if r.Golden200 != nil {
		g := r.Golden200
		fmt.Fprintf(&sb, "- **Golden 200 Coverage**: `%d / %d` (`%.1f%%`) | **Golden Sign-off Complete**: `%t`\n",
			g.HumanReviewed, g.TotalCases, g.HumanCoverageRate*100, g.HumanSignoffComplete)
	}
	if r.MinGoldenReviewed > 0 && r.GoldenGatePassed != nil {
		fmt.Fprintf(&sb, "- **Min Golden Reviewed Gate**: `%d` (`passed=%t`)\n", r.MinGoldenReviewed, *r.GoldenGatePassed)
	}
	fmt.Fprintf(&sb, "- **Disclosure**: %s\n\n", r.HonestyDisclosure)
	sb.WriteString("| Scenario | Total | Human Reviewed | Pending Human Review | Needs Revision | Coverage |\n")
	sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, sc := range r.ByScenario {
		fmt.Fprintf(&sb, "| `%s` | %d | %d | %d | %d | %.1f%% |\n",
			sc.Scenario, sc.Total, sc.HumanReviewed, sc.PendingReview, sc.NeedsRevision, sc.CoverageRate*100)
	}
	if r.Golden200 != nil && !r.GoldenOnly {
		sb.WriteString("\n## Golden 200 Review Coverage\n\n")
		sb.WriteString("| Scenario | Golden Total | Human Reviewed | Pending Human Review | Needs Revision | Coverage |\n")
		sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, sc := range r.Golden200.ByScenario {
			fmt.Fprintf(&sb, "| `%s` | %d | %d | %d | %d | %.1f%% |\n",
				sc.Scenario, sc.Total, sc.HumanReviewed, sc.PendingReview, sc.NeedsRevision, sc.CoverageRate*100)
		}
	}
	return sb.String()
}

func benchmarkCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "review-status":
			return benchmarkReviewStatusCLI(args[1:], stdout, stderr)
		case "review-update":
			return benchmarkReviewUpdateCLI(args[1:], stdout, stderr)
		case "validate":
			return benchmarkMainCLI(append([]string{"--verify-only"}, args[1:]...), stdout, stderr)
		case "generate":
			return benchmarkGenerateCLI(args[1:], stdout, stderr)
		}
	}
	return benchmarkMainCLI(args, stdout, stderr)
}

func benchmarkGenerateCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel-eval benchmark generate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	output := fs.String("output", "", "destination JSONL file path (required)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "benchmark generate error:", err)
		return 1
	}
	if fs.NArg() != 0 || strings.TrimSpace(*output) == "" {
		return fail(fmt.Errorf("requires --output <path>"))
	}
	cases := GenerateBenchmarkV1()
	if err := WriteBenchmarkDatasetJSONL(*output, cases); err != nil {
		return fail(err)
	}
	_, sha, err := LoadBenchmarkCases(*output)
	if err != nil {
		return fail(err)
	}
	resp := Record{
		"operation":       "benchmark_generate",
		"dataset_version": BenchmarkDatasetVersion,
		"cases_total":     len(cases),
		"dataset_sha256":  sha,
		"output":          *output,
	}
	if err := writeRecord(stdout, resp); err != nil {
		return fail(err)
	}
	return 0
}

func benchmarkReviewStatusCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel-eval benchmark review-status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataset := fs.String("dataset", "", "optional benchmark JSONL path; default uses embedded benchmark_v1.jsonl")
	format := fs.String("format", "json", "output format: json or markdown")
	goldenOnly := fs.Bool("golden-only", false, "report coverage strictly over the stratified 200-case Golden Set")
	minGoldenReviewed := fs.Int("min-golden-reviewed", 0, "optional minimum human_reviewed cases required in Golden 200 (0 = informational only; >0 exits 2 if unmet)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "benchmark review-status error:", err)
		return 1
	}
	if fs.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments"))
	}
	if *format != "json" && *format != "markdown" {
		return fail(fmt.Errorf("--format must be json or markdown"))
	}
	if *minGoldenReviewed < 0 {
		return fail(fmt.Errorf("--min-golden-reviewed must be >= 0"))
	}
	cases, sha, err := LoadBenchmarkCases(*dataset)
	if err != nil {
		return fail(err)
	}
	if *goldenOnly {
		cases, _, err = FilterGolden200Cases(cases)
		if err != nil {
			return fail(err)
		}
	}
	summary := ComputeReviewStatus(cases, sha)
	summary.GoldenOnly = *goldenOnly

	exitCode := 0
	if *minGoldenReviewed > 0 {
		summary.MinGoldenReviewed = *minGoldenReviewed
		passed := summary.Golden200 != nil && summary.Golden200.HumanReviewed >= *minGoldenReviewed
		summary.GoldenGatePassed = &passed
		if !passed {
			exitCode = 2
		}
	}

	if *format == "markdown" {
		_, err = io.WriteString(stdout, FormatReviewStatusMarkdown(summary))
		if err != nil {
			return fail(err)
		}
		return exitCode
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(summary); err != nil {
		return fail(err)
	}
	return exitCode
}

func benchmarkReviewUpdateCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel-eval benchmark review-update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataset := fs.String("dataset", "", "input benchmark JSONL path; default uses embedded benchmark_v1.jsonl")
	output := fs.String("output", "", "new JSONL output file (required; never overwrites)")
	reviewer := fs.String("reviewer", "", "human reviewer handle (required)")
	status := fs.String("status", ReviewStatusHumanReviewed, "review status: human_reviewed or needs_revision")
	scenario := fs.String("scenario", "", "optional scenario to update in batch")
	var ids repeatedIDs
	fs.Var(&ids, "case-id", "case ID to update (repeatable)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "benchmark review-update error:", err)
		return 1
	}
	if fs.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments"))
	}
	if strings.TrimSpace(*output) == "" {
		return fail(fmt.Errorf("--output is required"))
	}
	cases, _, err := LoadBenchmarkCases(*dataset)
	if err != nil {
		return fail(err)
	}
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	updated, err := UpdateBenchmarkReviewStatus(cases, idSet, *scenario, *reviewer, *status, time.Now().UTC(), *output)
	if err != nil {
		return fail(err)
	}
	resp := Record{
		"operation":     "benchmark_review_update",
		"updated_cases": updated,
		"reviewer":      strings.TrimSpace(*reviewer),
		"status":        *status,
		"output":        *output,
	}
	if err := writeRecord(stdout, resp); err != nil {
		return fail(err)
	}
	return 0
}

func benchmarkMainCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel-eval benchmark", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := benchmarkOptions{
		pricing: DefaultBenchmarkPricing(),
	}
	fs.StringVar(&o.dataset, "dataset", "", "optional benchmark JSONL file; default uses embedded benchmark_v1.jsonl (1,000 cases)")
	fs.StringVar(&o.mode, "mode", BenchmarkModeCompiler, "benchmark execution mode: compiler or proxy-e2e")
	fs.BoolVar(&o.goldenOnly, "golden-only", false, "evaluate strictly over the deterministic stratified 200-case Golden Set")
	fs.StringVar(&o.armsRaw, "arms", "A,B,C,D", "comma-separated arms to evaluate: A,B,C,D")
	fs.Var(&o.scenarios, "scenario", "filter by scenario name (repeatable)")
	fs.Var(&o.caseIDs, "case-id", "filter by case ID (repeatable)")
	fs.IntVar(&o.limit, "limit", 0, "optional max cases (0 = all matching in offline mode; default 10 in --live mode)")
	fs.StringVar(&o.tokenEncoding, "token-encoding", "o200k_base", "token encoding: o200k_base, cl100k_base, or estimate")
	fs.StringVar(&o.format, "format", "json", "stdout format: json, markdown, or both")
	fs.StringVar(&o.output, "output", "", "optional fresh JSONL output file (required for --live)")
	fs.StringVar(&o.markdownOut, "markdown-out", "", "optional fresh Markdown report file")
	fs.BoolVar(&o.verifyOnly, "verify-only", false, "only validate benchmark schema, distribution, and rubric integrity (0 compression runs)")
	fs.BoolVar(&o.enforceGates, "enforce-gates", false, "enforce paired coverage, latency, compression, fallback, zero-regression, and net-cost gates (exit 2 on failure)")
	fs.Float64Var(&o.pricing.ConsumerInputUSDPer1M, "consumer-input-price", o.pricing.ConsumerInputUSDPer1M, "consumer input USD / 1M tokens")
	fs.Float64Var(&o.pricing.CompilerInputUSDPer1M, "compiler-input-price", o.pricing.CompilerInputUSDPer1M, "compiler input USD / 1M tokens")
	fs.Float64Var(&o.pricing.CompilerOutputUSDPer1M, "compiler-output-price", o.pricing.CompilerOutputUSDPer1M, "compiler output USD / 1M tokens")
	fs.Float64Var(&o.pricing.ValidatorInputUSDPer1M, "validator-input-price", o.pricing.ValidatorInputUSDPer1M, "validator input USD / 1M tokens")
	fs.Float64Var(&o.pricing.ValidatorOutputUSDPer1M, "validator-output-price", o.pricing.ValidatorOutputUSDPer1M, "validator output USD / 1M tokens")

	// Live evaluation flags (strictly gated behind --live).
	fs.BoolVar(&o.live, "live", false, "enable live HTTP A/B/C/D evaluation against Babel + upstream consumer model")
	fs.StringVar(&o.endpoint, "endpoint", "", "Babel base URL (required for --live)")
	fs.StringVar(&o.profile, "profile", "", "saved Babel compiler profile (required for --live --mode compiler)")
	fs.StringVar(&o.localProfile, "local-profile", "", "dedicated saved Babel local_only profile for Arm B in --mode proxy-e2e (required when Arm B is requested)")
	fs.StringVar(&o.validationProfile, "validation-profile", "", "optional Babel comparator profile for Arm C (defaults to --profile)")
	fs.StringVar(&o.readerProfile, "reader-profile", "", "optional Babel blind reader profile for Arm C")
	fs.StringVar(&o.validationMode, "validation-mode", "compare", "Arm C validation mode: compare or blind")
	fs.StringVar(&o.consumerEndpoint, "consumer-endpoint", "", "upstream consumer model URL (required for --live)")
	fs.StringVar(&o.consumerModel, "consumer-model", "", "upstream target model name (required for --live)")
	fs.StringVar(&o.consumerKeyEnv, "consumer-key-env", "", "env var name holding upstream API key (required for --live)")
	fs.StringVar(&o.proxyProtocol, "proxy-protocol", "auto", "proxy-e2e wire protocol: auto, openai, anthropic, or responses")
	fs.BoolVar(&o.stream, "stream", false, "enable SSE streaming requests in --mode proxy-e2e")
	fs.BoolVar(&o.allowRuntimePolicyMutation, "allow-runtime-policy-mutation", false, "explicitly opt in to mutating live Babel global runtime policy (async_warmup/local_fast_path) during proxy-e2e Arm C/D isolation; refused by default to protect shared instances")
	fs.BoolVar(&o.isolateArmCache, "isolate-arm-cache", false, "clear Babel runtime caches via POST /api/config clear_cache before arms B/C/D for cold_isolated comparison (mutates server cache; use only on dedicated benchmark instances)")
	fs.IntVar(&o.concurrency, "concurrency", 1, "concurrent case workers for --live (1..8)")
	fs.IntVar(&o.maxRequests, "max-requests", 0, "explicit workload HTTP request budget for benchmark proxy/model calls (required for --live; excludes management /healthz, /api/config, /api/logs, /api/ledger polls and downstream model calls)")
	seconds := fs.Float64("timeout", 60, "HTTP request timeout in seconds")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "benchmark error:", err)
		return 1
	}
	if fs.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments"))
	}
	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })

	o.mode = strings.ToLower(strings.TrimSpace(o.mode))
	if o.mode != BenchmarkModeCompiler && o.mode != BenchmarkModeProxyE2E {
		return fail(fmt.Errorf("--mode must be %q or %q", BenchmarkModeCompiler, BenchmarkModeProxyE2E))
	}
	o.proxyProtocol = strings.ToLower(strings.TrimSpace(o.proxyProtocol))
	if o.proxyProtocol != "auto" && o.proxyProtocol != "openai" && o.proxyProtocol != "anthropic" && o.proxyProtocol != "responses" {
		return fail(fmt.Errorf("--proxy-protocol must be auto, openai, anthropic, or responses"))
	}
	if o.format != "json" && o.format != "markdown" && o.format != "both" {
		return fail(fmt.Errorf("--format must be json, markdown, or both"))
	}
	if o.limit < 0 {
		return fail(fmt.Errorf("--limit must be >= 0"))
	}
	if *seconds <= 0 || math.IsNaN(*seconds) || math.IsInf(*seconds, 0) ||
		*seconds >= float64(int64(^uint64(0)>>1))/float64(time.Second) {
		return fail(fmt.Errorf("--timeout must be positive and finite"))
	}
	o.timeout = time.Duration(*seconds * float64(time.Second))
	if o.timeout <= 0 {
		return fail(fmt.Errorf("--timeout must be at least one nanosecond"))
	}
	if o.concurrency < 1 || o.concurrency > 8 {
		return fail(fmt.Errorf("--concurrency must be between 1 and 8"))
	}
	if o.validationMode != "compare" && o.validationMode != "blind" {
		return fail(fmt.Errorf("--validation-mode must be compare or blind"))
	}
	for _, p := range []float64{
		o.pricing.ConsumerInputUSDPer1M, o.pricing.CompilerInputUSDPer1M,
		o.pricing.CompilerOutputUSDPer1M, o.pricing.ValidatorInputUSDPer1M,
		o.pricing.ValidatorOutputUSDPer1M,
	} {
		if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
			return fail(fmt.Errorf("pricing values must be finite and >= 0"))
		}
	}

	arms, err := parseArmsFlag(o.armsRaw)
	if err != nil {
		return fail(err)
	}

	cases, datasetSHA, err := LoadBenchmarkCases(o.dataset)
	if err != nil {
		return fail(err)
	}

	// Enforce exact 1,000-case distribution when using the bundled dataset.
	if o.dataset == "" {
		if err := VerifyBenchmarkDistribution(cases); err != nil {
			return fail(err)
		}
	}

	// Apply stratified Golden 200 subset when --golden-only is requested.
	if o.goldenOnly {
		cases, _, err = FilterGolden200Cases(cases)
		if err != nil {
			return fail(err)
		}
	}

	// Validate scenario & case-id filters.
	scenarioFilter := make(map[string]bool, len(o.scenarios))
	for _, sc := range o.scenarios {
		if !validBenchmarkScenarios[sc] {
			return fail(fmt.Errorf("unknown --scenario %q", sc))
		}
		scenarioFilter[sc] = true
	}
	knownIDs := make(map[string]bool, len(cases))
	for _, c := range cases {
		knownIDs[c.ID] = true
	}
	idFilter := make(map[string]bool, len(o.caseIDs))
	for _, id := range o.caseIDs {
		if !knownIDs[id] {
			return fail(fmt.Errorf("unknown --case-id %q", id))
		}
		idFilter[id] = true
	}

	if o.verifyOnly {
		if o.live {
			return fail(fmt.Errorf("--verify-only cannot be combined with --live"))
		}
		dist := make(map[string]int, len(BenchmarkScenarios))
		refPass := 0
		for _, c := range cases {
			dist[c.Scenario]++
			if GradeBenchmarkResponseLive(c, c.Rubric.ReferenceResponse, nil).TaskSuccess {
				refPass++
			}
		}
		if refPass != len(cases) {
			return fail(fmt.Errorf("reference response self-check failed on %d/%d cases", len(cases)-refPass, len(cases)))
		}
		review := ComputeReviewStatus(cases, datasetSHA)
		review.GoldenOnly = o.goldenOnly
		summary := Record{
			"operation":               "benchmark_verify_only",
			"benchmark_mode":          o.mode,
			"golden_only":             o.goldenOnly,
			"structure_checks":        "passed",
			"reference_rubric_checks": "passed",
			"dataset_version":         review.DatasetVersion,
			"dataset_sha256":          datasetSHA,
			"cases_total":             len(cases),
			"scenario_distribution":   dist,
			"human_review_coverage":   review,
			"semantic_fidelity_mode":  SemanticModeOfflineRubricOnly,
			"network_requests":        0,
		}
		if err := writeRecord(stdout, summary); err != nil {
			return fail(err)
		}
		return 0
	}

	// Select cases according to filters & limit.
	effectiveLimit := o.limit
	if o.live && !provided["limit"] {
		effectiveLimit = 10
	}
	selected := make([]BenchmarkCase, 0, len(cases))
	for _, c := range cases {
		if len(scenarioFilter) > 0 && !scenarioFilter[c.Scenario] {
			continue
		}
		if len(idFilter) > 0 && !idFilter[c.ID] {
			continue
		}
		selected = append(selected, c)
		if effectiveLimit > 0 && len(selected) >= effectiveLimit {
			break
		}
	}
	if len(selected) == 0 {
		return fail(fmt.Errorf("no benchmark cases matched the provided filters"))
	}

	var summary BenchmarkRunSummary
	var outFile *os.File
	cleanupOutFile := func() {
		if outFile != nil {
			_ = outFile.Close()
			outFile = nil
		}
		if o.output != "" {
			_ = os.Remove(o.output)
		}
	}
	if !o.live {
		for _, k := range []string{"endpoint", "profile", "local-profile", "validation-profile", "reader-profile", "consumer-endpoint", "consumer-model", "consumer-key-env", "max-requests", "allow-runtime-policy-mutation", "isolate-arm-cache"} {
			if provided[k] {
				return fail(fmt.Errorf("network/model option --%s requires explicit --live", k))
			}
		}
		var outWriter io.Writer
		if o.output != "" {
			file, err := createOutput(o.output)
			if err != nil {
				return fail(err)
			}
			outFile = file
			outWriter = file
		}
		if o.mode == BenchmarkModeProxyE2E {
			summary, err = runBenchmarkProxyE2EOfflineInternal(selected, datasetSHA, arms, o.tokenEncoding, o.pricing, o.proxyProtocol, o.stream, o.goldenOnly, outWriter, false)
		} else {
			summary, err = runBenchmarkOfflineInternal(selected, datasetSHA, arms, o.tokenEncoding, o.pricing, "benchmark_offline_abcd", o.goldenOnly, outWriter, false)
		}
		if err != nil {
			cleanupOutFile()
			return fail(err)
		}
	} else {
		if strings.TrimSpace(o.endpoint) == "" {
			return fail(fmt.Errorf("--live requires --endpoint"))
		}
		if o.mode == BenchmarkModeCompiler && strings.TrimSpace(o.profile) == "" {
			return fail(fmt.Errorf("--live requires --endpoint and --profile"))
		}
		if o.mode == BenchmarkModeProxyE2E {
			hasArmB, hasArmCorD := false, false
			for _, arm := range arms {
				if arm == "B" {
					hasArmB = true
				}
				if arm == "C" || arm == "D" {
					hasArmCorD = true
				}
			}
			if hasArmB && strings.TrimSpace(o.localProfile) == "" {
				return fail(fmt.Errorf("--live --mode proxy-e2e with Arm B requires a dedicated --local-profile (strategy_preset=local_only); Arm B never reuses --profile"))
			}
			if hasArmB && hasArmCorD && strings.TrimSpace(o.profile) != "" && strings.TrimSpace(o.localProfile) == strings.TrimSpace(o.profile) {
				return fail(fmt.Errorf("--live --mode proxy-e2e requires distinct --local-profile (Arm B) and --profile (Arms C/D)"))
			}
		}
		if strings.TrimSpace(o.consumerEndpoint) == "" || strings.TrimSpace(o.consumerModel) == "" || strings.TrimSpace(o.consumerKeyEnv) == "" {
			return fail(fmt.Errorf("--live requires --consumer-endpoint, --consumer-model, and --consumer-key-env"))
		}
		if o.maxRequests <= 0 {
			return fail(fmt.Errorf("--live requires positive --max-requests"))
		}
		if strings.TrimSpace(o.output) == "" {
			return fail(fmt.Errorf("--live requires --output"))
		}
		o.endpoint, err = validateEndpoint(o.endpoint)
		if err != nil {
			return fail(err)
		}
		consumerKey := strings.TrimSpace(os.Getenv(o.consumerKeyEnv))
		if consumerKey == "" {
			return fail(fmt.Errorf("environment variable %s is unset or empty", o.consumerKeyEnv))
		}
		file, err := createOutput(o.output)
		if err != nil {
			return fail(err)
		}
		outFile = file
		if o.mode == BenchmarkModeProxyE2E {
			upstreamBase, upErr := validateEndpoint(o.consumerEndpoint)
			if upErr != nil {
				cleanupOutFile()
				return fail(fmt.Errorf("--consumer-endpoint invalid: %w", upErr))
			}
			upstreamBase = normalizeUpstreamBaseForProxy(upstreamBase)
			summary, err = runBenchmarkProxyE2EInternal(o, upstreamBase, consumerKey, selected, datasetSHA, arms, outFile, false)
		} else {
			consumerChatURL, chatErr := validateConsumerChatEndpoint(o.consumerEndpoint)
			if chatErr != nil {
				cleanupOutFile()
				return fail(chatErr)
			}
			summary, err = runBenchmarkLiveInternal(o, consumerChatURL, consumerKey, selected, datasetSHA, arms, outFile, false)
		}
		if err != nil {
			cleanupOutFile()
			return fail(err)
		}
	}

	if o.goldenOnly {
		summary.GoldenOnly = true
		summary.HumanReviewCoverage.GoldenOnly = true
	}

	if o.enforceGates {
		gateReport := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
		summary.RegressionGates = &gateReport
	}

	// R5-P2-09: Emit the single canonical finalized summary to JSONL AFTER mode-specific
	// enrichment, golden-subset classification, and gate evaluation so JSONL and CLI match 100%.
	if outFile != nil {
		enc := json.NewEncoder(outFile)
		enc.SetEscapeHTML(false)
		wErr := enc.Encode(summary)
		cErr := outFile.Close()
		outFile = nil
		if wErr != nil || cErr != nil {
			_ = os.Remove(o.output)
			if wErr != nil {
				return fail(wErr)
			}
			return fail(cErr)
		}
	}

	if o.markdownOut != "" {
		md := FormatBenchmarkMarkdown(summary)
		f, err := createOutput(o.markdownOut)
		if err != nil {
			return fail(err)
		}
		_, wErr := io.WriteString(f, md)
		cErr := f.Close()
		if wErr != nil || cErr != nil {
			_ = os.Remove(o.markdownOut)
			if wErr != nil {
				return fail(wErr)
			}
			return fail(cErr)
		}
	}

	switch o.format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(summary); err != nil {
			return fail(err)
		}
	case "markdown":
		if _, err := io.WriteString(stdout, FormatBenchmarkMarkdown(summary)); err != nil {
			return fail(err)
		}
	case "both":
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(summary); err != nil {
			return fail(err)
		}
		if _, err := io.WriteString(stdout, "\n"+FormatBenchmarkMarkdown(summary)); err != nil {
			return fail(err)
		}
	}

	// Exit code 2 if enforced regression gates fail or live run encountered HTTP errors.
	if summary.RegressionGates != nil && !summary.RegressionGates.AllPass {
		return 2
	}
	if o.live {
		for _, arm := range arms {
			if summary.Arms[arm].Errors > 0 || summary.Arms[arm].InfrastructureErrorCases > 0 {
				return 2
			}
		}
	}
	return 0
}
