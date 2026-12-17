package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	LedgerSchemaVersion      = "ledger-v2"
	LedgerSchemaVersionV1    = "ledger-v1"
	DefaultLedgerRetention   = 7*24*time.Hour + time.Hour
	DefaultMaxLedgerEntries  = 100000
	DefaultMaxModelCalls     = 200000
	DefaultMaxCompileEntries = 20000
	maxRollupMinutes         = 10240
	// Matches audit history's 256 MiB ceiling so max-capacity (100k entries + 200k calls)
	// ledgers still reload cleanly while blocking unbounded reads / OOM.
	maxLedgerFileBytes int64 = 256 << 20
)

// LedgerEntry is a single immutable cost-accounting record with request-time pricing snapshot.
type LedgerEntry struct {
	RequestID              string          `json:"request_id"`
	DryRunExperimentID     string          `json:"dry_run_experiment_id,omitempty"`
	UnixTS                 int64           `json:"unix_ts"`
	Protocol               string          `json:"protocol"`
	ClientName             string          `json:"client_name"`
	Profile                string          `json:"profile,omitempty"`
	UpstreamModel          string          `json:"upstream_model"`
	Outcome                string          `json:"outcome"`
	Mode                   string          `json:"mode"` // live | dry_run
	Strategy               string          `json:"strategy"`
	CompressionSource      string          `json:"compression_source"` // local | llm | passthrough
	CacheHit               bool            `json:"cache_hit,omitempty"`
	Unmetered              bool            `json:"unmetered,omitempty"`
	UpstreamOK             bool            `json:"upstream_ok"`
	ReasonCode             ReasonCode      `json:"reason_code"`
	ReasonLabel            string          `json:"reason_label,omitempty"`
	OriginalTokens         int64           `json:"original_tokens"`
	SentTokens             int64           `json:"sent_tokens"`
	SavedTokens            int64           `json:"saved_tokens"`
	UpstreamCachedTokens   int64           `json:"upstream_cached_tokens,omitempty"`
	CompilerInputTokens    int64           `json:"compiler_input_tokens,omitempty"`
	CompilerOutputTokens   int64           `json:"compiler_output_tokens,omitempty"`
	ValidatorInputTokens   int64           `json:"validator_input_tokens,omitempty"`
	ValidatorOutputTokens  int64           `json:"validator_output_tokens,omitempty"`
	ModelCallsAccounted    bool            `json:"model_calls_accounted,omitempty"`
	ExactMetering          bool            `json:"exact_metering,omitempty"`
	MeteringQuality        MeteringQuality `json:"metering_quality,omitempty"`
	PricingBasis           string          `json:"pricing_basis,omitempty"`
	PricingSnapshot        PricingSnapshot `json:"pricing_snapshot"`
	PricingAvailable       bool            `json:"pricing_available,omitempty"`
	OriginalCostUSD        float64         `json:"original_cost_usd,omitempty"`
	GrossSavedUSD          float64         `json:"gross_saved_usd,omitempty"`
	CompilerCostUSD        float64         `json:"compiler_cost_usd,omitempty"`
	ValidatorCostUSD       float64         `json:"validator_cost_usd,omitempty"`
	UpstreamCacheSavedUSD  float64         `json:"upstream_cache_saved_usd,omitempty"`
	NetSavedUSD            float64         `json:"net_saved_usd,omitempty"`
	PotentialGrossSavedUSD *float64        `json:"potential_gross_saved_usd,omitempty"`
	PotentialNetSavedUSD   *float64        `json:"potential_net_saved_usd,omitempty"`
}

// ModelCallEntry persists an independent Babel-side model invocation cost record.
type ModelCallEntry struct {
	CallID             string           `json:"call_id"`
	RequestID          string           `json:"request_id,omitempty"`
	JobID              string           `json:"job_id,omitempty"`
	DryRunExperimentID string           `json:"dry_run_experiment_id,omitempty"`
	ClientName         string           `json:"client_name,omitempty"`
	UpstreamModel      string           `json:"upstream_model,omitempty"`
	UnixTS             int64            `json:"unix_ts"`
	Purpose            ModelCallPurpose `json:"purpose"`
	Profile            string           `json:"profile,omitempty"`
	Model              string           `json:"model,omitempty"`
	InputTokens        int64            `json:"input_tokens"`
	OutputTokens       int64            `json:"output_tokens"`
	Pricing            PricingSnapshot  `json:"pricing"`
	CostUSD            float64          `json:"cost_usd"`
	PricingBasis       string           `json:"pricing_basis,omitempty"`
}

// CompileLedgerEntry stores manual workbench runs separately from proxy traffic.
type CompileLedgerEntry struct {
	UnixTS         int64 `json:"unix_ts"`
	OriginalTokens int64 `json:"original_tokens"`
	CompiledTokens int64 `json:"compiled_tokens"`
	ReducedTokens  int64 `json:"reduced_tokens"`
	ExactMetering  bool  `json:"exact_metering,omitempty"`
}

// LedgerCoverage exposes explicit completeness and metering coverage metadata for a window.
type LedgerCoverage struct {
	RequestedStart         int64   `json:"requested_start"`
	EffectiveStart         int64   `json:"effective_start"`
	EffectiveEnd           int64   `json:"effective_end"`
	Complete               bool    `json:"complete"`
	AggregateComplete      bool    `json:"aggregate_complete"`
	DroppedEntries         int64   `json:"dropped_entries"`
	RequestDetailDropped   int64   `json:"request_detail_dropped"`
	ModelCallDetailDropped int64   `json:"model_call_detail_dropped"`
	WorkbenchDetailDropped int64   `json:"workbench_detail_dropped"`
	TotalProxyRequests     int64   `json:"total_proxy_requests"`
	MeteredRequests        int64   `json:"metered_requests"`
	UnmeteredRequests      int64   `json:"unmetered_requests"`
	MeteringCoveragePct    float64 `json:"metering_coverage_pct"`
	ContainsLegacyV1Data   bool    `json:"contains_legacy_v1_data"`
}

// ProxyActualMetrics represents strictly realized proxy savings across ALL metered completed requests.
type ProxyActualMetrics struct {
	Requests                  int64   `json:"requests"`
	AdoptedRequests           int64   `json:"adopted_requests"`
	PassthroughRequests       int64   `json:"passthrough_requests"`
	TotalOrigTokens           int64   `json:"total_orig_tokens"`
	TotalSentTokens           int64   `json:"total_sent_tokens"`
	AdoptedOrigTokens         int64   `json:"adopted_orig_tokens"`
	SavedTokens               int64   `json:"saved_tokens"`
	FullTrafficSavingsRatePct float64 `json:"full_traffic_savings_rate_pct"`
	HitOnlyCompressionRatePct float64 `json:"hit_only_compression_rate_pct"`
	PassthroughRatioPct       float64 `json:"passthrough_ratio_pct"`
}

// CompilerWorkbenchMetrics represents manual prompt compiler runs (not realized proxy spend).
type CompilerWorkbenchMetrics struct {
	Events          int64   `json:"events"`
	OrigTokens      int64   `json:"orig_tokens"`
	CompiledTokens  int64   `json:"compiled_tokens"`
	ReducedTokens   int64   `json:"reduced_tokens"`
	AvgReductionPct float64 `json:"avg_reduction_pct"`
}

// DryRunPotentialMetrics represents observed dry-run opportunities without request rewriting.
type DryRunPotentialMetrics struct {
	Requests                 int64   `json:"requests"`
	WouldAdoptRequests       int64   `json:"would_adopt_requests"`
	OrigTokens               int64   `json:"orig_tokens"`
	PotentialSavedTokens     int64   `json:"potential_saved_tokens"`
	PotentialSavingsRatePct  float64 `json:"potential_savings_rate_pct"`
	EstimatedCompilerCostUSD float64 `json:"estimated_compiler_cost_usd"`
}

// NetSavingsMetrics is the USD cost waterfall built strictly from request-time & model-call snapshots.
type NetSavingsMetrics struct {
	OriginalEstimatedCostUSD float64                `json:"original_estimated_cost_usd"`
	ProxyGrossSavedUSD       float64                `json:"proxy_gross_saved_usd"`
	CompilerCostUSD          float64                `json:"compiler_cost_usd"`
	ValidatorCostUSD         float64                `json:"validator_cost_usd"`
	TotalOperatingCostUSD    float64                `json:"total_operating_cost_usd"`
	CostBreakdown            OperatingCostBreakdown `json:"cost_breakdown"`
	NetSavedUSD              float64                `json:"net_saved_usd"`
	NetCostReductionPct      float64                `json:"net_cost_reduction_pct"`
	CompilerCostRatioPct     float64                `json:"compiler_cost_ratio_pct"`
	UpstreamCacheSavedUSD    float64                `json:"upstream_cache_saved_usd"`
	MeteringPrecision         string                 `json:"metering_precision"` // exact | estimated | mixed
	MeteringQuality           MeteringQuality        `json:"metering_quality"`
	PricingBasis              string                 `json:"pricing_basis"` // model_snapshot | profile_estimate | mixed | partial_unknown | unknown
	PricingSnapshotApplied    bool                   `json:"pricing_snapshot_applied"`
	PricingConfigured         bool                   `json:"pricing_configured"`
	ConsumerPricingConfigured bool                   `json:"consumer_pricing_configured"`
	CompilerPricingConfigured bool                   `json:"compiler_pricing_configured"`
	OperatingCostComplete     bool                   `json:"operating_cost_complete"`
	UnknownOperatingCostCalls int64                  `json:"unknown_operating_cost_calls"`
	Currency                  string                 `json:"currency"`
}

// ClientBreakdownRow summarizes savings per detected client.
type ClientBreakdownRow struct {
	Key             string  `json:"key"`
	Requests        int64   `json:"requests"`
	AdoptedRequests int64   `json:"adopted_requests"`
	OrigTokens      int64   `json:"orig_tokens"`
	SavedTokens     int64   `json:"saved_tokens"`
	SavingsRatePct  float64 `json:"savings_rate_pct"`
	NetSavedUSD     float64 `json:"net_saved_usd"`
}

// ModelBreakdownRow summarizes cost & savings per upstream model.
type ModelBreakdownRow struct {
	Key              string  `json:"key"`
	Requests         int64   `json:"requests"`
	AdoptedRequests  int64   `json:"adopted_requests"`
	OrigTokens       int64   `json:"orig_tokens"`
	SavedTokens      int64   `json:"saved_tokens"`
	SavingsRatePct   float64 `json:"savings_rate_pct"`
	GrossSavedUSD    float64 `json:"gross_saved_usd"`
	CompilerCostUSD  float64 `json:"compiler_cost_usd"`
	ValidatorCostUSD float64 `json:"validator_cost_usd"`
	NetSavedUSD      float64 `json:"net_saved_usd"`
}

// StrategyBreakdownRow summarizes savings by compression strategy.
type StrategyBreakdownRow struct {
	Key            string  `json:"key"`
	Requests       int64   `json:"requests"`
	OrigTokens     int64   `json:"orig_tokens"`
	SavedTokens    int64   `json:"saved_tokens"`
	SavingsRatePct float64 `json:"savings_rate_pct"`
}

// BucketCounter aggregates token counts for a dimension slice.
type BucketCounter struct {
	Requests    int64 `json:"requests"`
	OrigTokens  int64 `json:"orig_tokens"`
	SavedTokens int64 `json:"saved_tokens"`
}

// CompressionSourceBreakdown separates local deterministic vs LLM vs passthrough.
type CompressionSourceBreakdown struct {
	Local       BucketCounter `json:"local"`
	LLM         BucketCounter `json:"llm"`
	Passthrough BucketCounter `json:"passthrough"`
}

// CacheStatusBreakdown separates cache hits from freshly compiled requests.
type CacheStatusBreakdown struct {
	CacheHit   BucketCounter `json:"cache_hit"`
	Recompiled BucketCounter `json:"recompiled"`
}

// MeteringBreakdown counts exact vs estimated requests and independent sent-dimension provenance.
type MeteringBreakdown struct {
	ExactRequests         int64 `json:"exact_requests"`
	EstimatedRequests     int64 `json:"estimated_requests"`
	SentProviderRequests  int64 `json:"sent_provider_requests"`
	SentEstimatedRequests int64 `json:"sent_estimated_requests"`
}

// LedgerBreakdowns contains all Insights cost/token slices.
type LedgerBreakdowns struct {
	ByClient                   []ClientBreakdownRow       `json:"by_client"`
	ByUpstreamModel            []ModelBreakdownRow        `json:"by_upstream_model"`
	ByStrategy                 []StrategyBreakdownRow     `json:"by_strategy"`
	ByCompressionSource        CompressionSourceBreakdown `json:"by_compression_source"`
	ByCacheStatus              CacheStatusBreakdown       `json:"by_cache_status"`
	ByMetering                 MeteringBreakdown          `json:"by_metering"`
	UnattributedOperatingCostUSD float64                  `json:"unattributed_operating_cost_usd"`
}

// ReasonDistributionRow explains why requests were not compressed.
type ReasonDistributionRow struct {
	Code       ReasonCode `json:"code"`
	Label      string     `json:"label"`
	Count      int64      `json:"count"`
	SharePct   float64    `json:"share_pct"`
	OrigTokens int64      `json:"orig_tokens"`
}

// SeriesPoint is one time bucket in a savings trend series.
type SeriesPoint struct {
	T                        int64   `json:"t"`
	ProxyOrig                int64   `json:"proxy_orig"`
	ProxySaved               int64   `json:"proxy_saved"`
	ProxyTotalOrig           int64   `json:"proxy_total_orig"`
	ProxyTotalSent           int64   `json:"proxy_total_sent"`
	ProxyAdoptedOrig         int64   `json:"proxy_adopted_orig"`
	ProxyRequests            int64   `json:"proxy_requests"`
	ProxyAdoptedRequests     int64   `json:"proxy_adopted_requests"`
	ProxyPassthroughRequests int64   `json:"proxy_passthrough_requests"`
	CompileOrig              int64   `json:"compile_orig"`
	CompileSaved             int64   `json:"compile_saved"`
	DryRunOrig               int64   `json:"dry_run_orig"`
	DryRunSaved              int64   `json:"dry_run_saved"`
	Events                   int64   `json:"events"`
	GrossSavedUSD            float64 `json:"gross_saved_usd"`
	CompilerCostUSD          float64 `json:"compiler_cost_usd"`
	ValidatorCostUSD         float64 `json:"validator_cost_usd"`
	NetSavedUSD              float64 `json:"net_saved_usd"`
}

// LedgerReport aggregates the 4 independent metrics, time series, breakdowns, coverage, and reason distribution.
type LedgerReport struct {
	Range             string                   `json:"range"`
	StepSeconds       int64                    `json:"step_seconds"`
	Start             int64                    `json:"start"`
	End               int64                    `json:"end"`
	Coverage          LedgerCoverage           `json:"coverage"`
	Points            []SeriesPoint            `json:"points"`
	ProxyActual       ProxyActualMetrics       `json:"proxy_actual"`
	CompilerWorkbench CompilerWorkbenchMetrics `json:"compiler_workbench"`
	DryRunPotential   DryRunPotentialMetrics   `json:"dry_run_potential"`
	NetSavings        NetSavingsMetrics        `json:"net_savings"`
	Breakdowns        LedgerBreakdowns         `json:"breakdowns"`
	WhyNotCompressed  []ReasonDistributionRow  `json:"why_not_compressed"`
	RecentEntries     []LedgerEntry            `json:"recent_entries,omitempty"`
}

// LedgerTotals holds reconciled all-time ledger totals (including rolled-up buckets & ModelCallCompleted).
type LedgerTotals struct {
	FullOrigTokens        int64
	FullSentTokens        int64
	AdoptedOrigTokens     int64
	AdoptedSavedTokens    int64
	ProxyRequests         int64 // metered succeeded live requests
	AdoptedRequests       int64
	PassthroughRequests   int64
	UnmeteredRequests     int64 // unmetered succeeded live requests (bypass/oversize)
	FailedRequests        int64 // live requests with !UpstreamOK
	DryRunRequests        int64 // dry-run requests observed (excluded from live savings/cost)
	CompilerCalls         int64
	ValidatorCalls        int64
	CompilerIn            int64
	CompilerOut           int64
	ValidatorIn           int64
	ValidatorOut          int64
	GrossSavedUSD         float64
	CompilerCostUSD       float64
	ValidatorCostUSD      float64
	UpstreamCacheSavedUSD float64
	CostBreakdown         OperatingCostBreakdown
	ExactCount            int64
	EstimatedCount        int64
	MeteringQuality           MeteringQuality
	PricingBasis              string
	AnyPricing                bool
	AnyConsumerPricing        bool
	AnyCompilerPricing        bool
	AnyUnknownCompilerPricing bool
	KnownOperatingCostCalls   int64
	UnknownOperatingCostCalls int64
	HasData                   bool
}

// LedgerRollupBucket preserves full reconciled totals and breakdowns for evicted raw entries
// when raw ledger capacity is exceeded, so 7d tokens, USD, and breakdowns never diverge.
type LedgerRollupBucket struct {
	DroppedEntries              int64                                `json:"dropped_entries,omitempty"`
	DroppedModelCalls           int64                                `json:"dropped_model_calls,omitempty"`
	DroppedCompiles             int64                                `json:"dropped_compiles,omitempty"`
	ProxyRequests               int64                                `json:"proxy_requests,omitempty"`
	AdoptedRequests             int64                                `json:"adopted_requests,omitempty"`
	PassthroughRequests         int64                                `json:"passthrough_requests,omitempty"`
	UnmeteredRequests           int64                                `json:"unmetered_requests,omitempty"`
	FailedRequests              int64                                `json:"failed_requests,omitempty"`
	TotalOrigTokens             int64                                `json:"total_orig_tokens,omitempty"`
	TotalSentTokens             int64                                `json:"total_sent_tokens,omitempty"`
	AdoptedOrigTokens           int64                                `json:"adopted_orig_tokens,omitempty"`
	SavedTokens                 int64                                `json:"saved_tokens,omitempty"`
	CompileEvents               int64                                `json:"compile_events,omitempty"`
	CompileOrigTokens           int64                                `json:"compile_orig_tokens,omitempty"`
	CompileCompiledTokens       int64                                `json:"compile_compiled_tokens,omitempty"`
	CompileReducedTokens        int64                                `json:"compile_reduced_tokens,omitempty"`
	DryRunRequests              int64                                `json:"dry_run_requests,omitempty"`
	DryRunWouldAdopt            int64                                `json:"dry_run_would_adopt,omitempty"`
	DryRunOrigTokens            int64                                `json:"dry_run_orig_tokens,omitempty"`
	DryRunSavedTokens           int64                                `json:"dry_run_saved_tokens,omitempty"`
	DryRunCostUSD               float64                              `json:"dry_run_cost_usd,omitempty"`
	CompilerCalls               int64                                `json:"compiler_calls,omitempty"`
	ValidatorCalls              int64                                `json:"validator_calls,omitempty"`
	CompilerIn                  int64                                `json:"compiler_in,omitempty"`
	CompilerOut                 int64                                `json:"compiler_out,omitempty"`
	ValidatorIn                 int64                                `json:"validator_in,omitempty"`
	ValidatorOut                int64                                `json:"validator_out,omitempty"`
	OrigCostUSD                 float64                              `json:"orig_cost_usd,omitempty"`
	GrossSavedUSD               float64                              `json:"gross_saved_usd,omitempty"`
	CompilerCostUSD             float64                              `json:"compiler_cost_usd,omitempty"`
	ValidatorCostUSD            float64                              `json:"validator_cost_usd,omitempty"`
	UpstreamCacheSavedUSD       float64                              `json:"upstream_cache_saved_usd,omitempty"`
	CostBreakdown               OperatingCostBreakdown               `json:"cost_breakdown,omitempty"`
	AnyPricing                  bool                                 `json:"any_pricing,omitempty"`
	AnyConsumerPricing          bool                                 `json:"any_consumer_pricing,omitempty"`
	AnyCompilerPricing          bool                                 `json:"any_compiler_pricing,omitempty"`
	AnyUnknownCompilerPricing   bool                                 `json:"any_unknown_compiler_pricing,omitempty"`
	KnownOperatingCostCalls     int64                                `json:"known_operating_cost_calls,omitempty"`
	UnknownOperatingCostCalls   int64                                `json:"unknown_operating_cost_calls,omitempty"`
	ExactRequests               int64                                `json:"exact_requests,omitempty"`
	EstimatedRequests           int64                                `json:"estimated_requests,omitempty"`
	OrigProviderCount           int64                                `json:"orig_provider_count,omitempty"`
	OrigTokenizerCount          int64                                `json:"orig_tokenizer_count,omitempty"`
	OrigHeuristicCount          int64                                `json:"orig_heuristic_count,omitempty"`
	SentProviderCount           int64                                `json:"sent_provider_count,omitempty"`
	SentEstimatedCount          int64                                `json:"sent_estimated_count,omitempty"`
	SentTokenizerCount          int64                                `json:"sent_tokenizer_count,omitempty"`
	SentHeuristicCount          int64                                `json:"sent_heuristic_count,omitempty"`
	PricingModelSnapshotCount   int64                                `json:"pricing_model_snapshot_count,omitempty"`
	PricingProfileEstimateCount int64                                `json:"pricing_profile_estimate_count,omitempty"`
	ByClient                    map[string]ClientBreakdownRow        `json:"by_client,omitempty"`
	ByUpstreamModel             map[string]ModelBreakdownRow         `json:"by_upstream_model,omitempty"`
	ByStrategy                  map[string]StrategyBreakdownRow      `json:"by_strategy,omitempty"`
	ByCompressionSource         CompressionSourceBreakdown           `json:"by_compression_source,omitempty"`
	ByCacheStatus               CacheStatusBreakdown                 `json:"by_cache_status,omitempty"`
	WhyNotCompressed            map[ReasonCode]ReasonDistributionRow `json:"why_not_compressed,omitempty"`
	NotCompressedTotal          int64                                `json:"not_compressed_total,omitempty"`
}

// cloneRollupBucket deep-copies a LedgerRollupBucket and all mutable nested maps so
// persistence serialization can safely marshal outside the ledger mutex (A-P1-01).
func cloneRollupBucket(rb *LedgerRollupBucket) LedgerRollupBucket {
	if rb == nil {
		return LedgerRollupBucket{}
	}
	cp := *rb
	cp.ByClient = maps.Clone(rb.ByClient)
	cp.ByUpstreamModel = maps.Clone(rb.ByUpstreamModel)
	cp.ByStrategy = maps.Clone(rb.ByStrategy)
	cp.WhyNotCompressed = maps.Clone(rb.WhyNotCompressed)
	return cp
}

// RequestOperatingCostSummary aggregates Babel-side compiler/validator expenditure for one request.
type RequestOperatingCostSummary struct {
	CompilerInputTokens   int64                  `json:"compiler_input_tokens"`
	CompilerOutputTokens  int64                  `json:"compiler_output_tokens"`
	ValidatorInputTokens  int64                  `json:"validator_input_tokens"`
	ValidatorOutputTokens int64                  `json:"validator_output_tokens"`
	CompilerCostUSD       float64                `json:"compiler_cost_usd"`
	ValidatorCostUSD      float64                `json:"validator_cost_usd"`
	TotalOperatingCostUSD float64                `json:"total_operating_cost_usd"`
	CompilerCostKnown     bool                   `json:"compiler_cost_known"`
	ValidatorCostKnown    bool                   `json:"validator_cost_known"`
	CostBreakdown         OperatingCostBreakdown `json:"cost_breakdown"`
}

// RequestLedgerLookup is the response payload for GET /api/ledger?request_id=<id> (A-P2-09).
type RequestLedgerLookup struct {
	RequestID     string                      `json:"request_id"`
	Found         bool                        `json:"found"`
	Entry         *LedgerEntry                `json:"entry,omitempty"`
	ModelCalls    []ModelCallEntry            `json:"model_calls"`
	OperatingCost RequestOperatingCostSummary `json:"operating_cost"`
}

type persistedLedgerDoc struct {
	SchemaVersion   string                        `json:"schema_version"`
	Entries         []LedgerEntry                 `json:"entries"`
	ModelCalls      []ModelCallEntry              `json:"model_calls,omitempty"`
	Compiles        []CompileLedgerEntry          `json:"compiles,omitempty"`
	Rollups         map[string]LedgerRollupBucket `json:"rollups,omitempty"`
	AcceptedCallIDs []AcceptedCallID              `json:"accepted_call_ids,omitempty"`
}

type cachedLedgerReportSlot struct {
	rev      uint64
	rangeKey string
	start    int64
	end      int64
	report   LedgerReport
}

const maxCachedLedgerReports = 6

func cloneLedgerReport(r LedgerReport) LedgerReport {
	out := r
	out.Points = slices.Clone(r.Points)
	out.Breakdowns.ByClient = slices.Clone(r.Breakdowns.ByClient)
	out.Breakdowns.ByUpstreamModel = slices.Clone(r.Breakdowns.ByUpstreamModel)
	out.Breakdowns.ByStrategy = slices.Clone(r.Breakdowns.ByStrategy)
	out.WhyNotCompressed = slices.Clone(r.WhyNotCompressed)
	return out
}

type totalsAccumulatorState struct {
	totals    LedgerTotals
	origProv  int64
	origTok   int64
	origHeur  int64
	sentProv  int64
	sentTok   int64
	sentHeur  int64
	modelSnap int64
	profEst   int64
	valid     bool
}

func (a *totalsAccumulatorState) reset(valid bool) {
	*a = totalsAccumulatorState{valid: valid}
}

func (a *totalsAccumulatorState) applyRollupBucket(rb *LedgerRollupBucket) {
	if rb == nil {
		return
	}
	if rb.ProxyRequests > 0 || rb.UnmeteredRequests > 0 || rb.FailedRequests > 0 || rb.CompilerCalls > 0 || rb.ValidatorCalls > 0 || rb.CompilerCostUSD > 0 || rb.ValidatorCostUSD > 0 {
		a.totals.HasData = true
	}
	if rb.AnyPricing {
		a.totals.AnyPricing = true
	}
	if rb.AnyConsumerPricing || rb.GrossSavedUSD > 0 {
		a.totals.AnyConsumerPricing = true
	}
	if rb.AnyCompilerPricing || rb.CompilerCostUSD > 0 || rb.ValidatorCostUSD > 0 {
		a.totals.AnyCompilerPricing = true
	}
	if rbUnknown := rollupUnknownOperatingCalls(rb); rbUnknown > 0 {
		a.totals.AnyUnknownCompilerPricing = true
		a.totals.UnknownOperatingCostCalls += rbUnknown
	}
	a.totals.KnownOperatingCostCalls += rb.KnownOperatingCostCalls
	a.totals.ProxyRequests += rb.ProxyRequests
	a.totals.AdoptedRequests += rb.AdoptedRequests
	a.totals.PassthroughRequests += rb.PassthroughRequests
	a.totals.UnmeteredRequests += rb.UnmeteredRequests
	a.totals.FailedRequests += rb.FailedRequests
	a.totals.DryRunRequests += rb.DryRunRequests
	a.totals.FullOrigTokens += rb.TotalOrigTokens
	a.totals.FullSentTokens += rb.TotalSentTokens
	a.totals.AdoptedOrigTokens += rb.AdoptedOrigTokens
	a.totals.AdoptedSavedTokens += rb.SavedTokens
	a.totals.CompilerCalls += rb.CompilerCalls
	a.totals.ValidatorCalls += rb.ValidatorCalls
	a.totals.CompilerIn += rb.CompilerIn
	a.totals.CompilerOut += rb.CompilerOut
	a.totals.ValidatorIn += rb.ValidatorIn
	a.totals.ValidatorOut += rb.ValidatorOut
	a.totals.GrossSavedUSD += rb.GrossSavedUSD
	a.totals.CompilerCostUSD += rb.CompilerCostUSD
	a.totals.ValidatorCostUSD += rb.ValidatorCostUSD
	a.totals.UpstreamCacheSavedUSD += rb.UpstreamCacheSavedUSD
	a.totals.CostBreakdown.SyncCompileUSD += rb.CostBreakdown.SyncCompileUSD
	a.totals.CostBreakdown.AsyncWarmupUSD += rb.CostBreakdown.AsyncWarmupUSD
	a.totals.CostBreakdown.FallbackCompileUSD += rb.CostBreakdown.FallbackCompileUSD
	a.totals.CostBreakdown.ValidatorUSD += rb.CostBreakdown.ValidatorUSD
	a.totals.CostBreakdown.ReaderUSD += rb.CostBreakdown.ReaderUSD
	a.totals.CostBreakdown.ManualWorkbenchUSD += rb.CostBreakdown.ManualWorkbenchUSD
	a.totals.CostBreakdown.DryRunUSD += rb.CostBreakdown.DryRunUSD
	a.totals.ExactCount += rb.ExactRequests
	a.totals.EstimatedCount += rb.EstimatedRequests
	a.origProv += rb.OrigProviderCount
	a.origTok += rb.OrigTokenizerCount
	a.origHeur += rb.OrigHeuristicCount
	a.sentProv += rb.SentProviderCount
	a.sentTok += rb.SentTokenizerCount
	a.sentHeur += rb.SentHeuristicCount
	a.modelSnap += rb.PricingModelSnapshotCount
	a.profEst += rb.PricingProfileEstimateCount
}

func (a *totalsAccumulatorState) applyEntry(e *LedgerEntry) {
	if e == nil {
		return
	}
	if e.PricingSnapshot.HasConsumerPricing() || e.GrossSavedUSD > 0 {
		a.totals.AnyConsumerPricing = true
	}
	if e.PricingSnapshot.HasCompilerPricing() || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 {
		a.totals.AnyCompilerPricing = true
	}
	if e.PricingSnapshot.HasPricing() || e.GrossSavedUSD > 0 || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 {
		a.totals.AnyPricing = true
	}
	if e.Mode == "dry_run" {
		a.totals.DryRunRequests++
		if !e.ModelCallsAccounted {
			a.totals.CostBreakdown.DryRunUSD += e.CompilerCostUSD + e.ValidatorCostUSD
		}
		return
	}
	a.totals.HasData = true
	if e.PricingBasis == PricingBasisModelSnapshot {
		a.modelSnap++
	} else if e.PricingBasis == PricingBasisProfileEstimate {
		a.profEst++
	}
	if !e.ModelCallsAccounted {
		a.totals.CompilerIn += e.CompilerInputTokens
		a.totals.CompilerOut += e.CompilerOutputTokens
		a.totals.ValidatorIn += e.ValidatorInputTokens
		a.totals.ValidatorOut += e.ValidatorOutputTokens
		a.totals.CompilerCostUSD += e.CompilerCostUSD
		a.totals.ValidatorCostUSD += e.ValidatorCostUSD
		a.totals.CostBreakdown.SyncCompileUSD += e.CompilerCostUSD
		a.totals.CostBreakdown.ValidatorUSD += e.ValidatorCostUSD
		if knownLeg, unknownLeg := legacyEntryOperatingCallCounts(
			e.ModelCallsAccounted, e.Mode,
			e.CompilerInputTokens, e.CompilerOutputTokens,
			e.ValidatorInputTokens, e.ValidatorOutputTokens,
			e.PricingSnapshot, e.CompilerCostUSD, e.ValidatorCostUSD,
		); knownLeg > 0 || unknownLeg > 0 {
			a.totals.KnownOperatingCostCalls += knownLeg
			a.totals.UnknownOperatingCostCalls += unknownLeg
			if unknownLeg > 0 {
				a.totals.AnyUnknownCompilerPricing = true
			}
		}
	}
	if !e.UpstreamOK {
		a.totals.FailedRequests++
		return
	}
	if e.Unmetered || (e.OriginalTokens <= 0 && (e.Outcome == "bypass" || e.Outcome == "oversize")) {
		a.totals.UnmeteredRequests++
		return
	}
	a.totals.ProxyRequests++
	a.totals.FullOrigTokens += e.OriginalTokens
	a.totals.FullSentTokens += e.SentTokens
	if e.SavedTokens > 0 {
		a.totals.AdoptedRequests++
		a.totals.AdoptedOrigTokens += e.OriginalTokens
		a.totals.AdoptedSavedTokens += e.SavedTokens
	} else {
		a.totals.PassthroughRequests++
	}
	a.totals.GrossSavedUSD += e.GrossSavedUSD
	a.totals.UpstreamCacheSavedUSD += e.UpstreamCacheSavedUSD
	if e.ExactMetering {
		a.totals.ExactCount++
	} else {
		a.totals.EstimatedCount++
	}
	switch e.MeteringQuality.Original {
	case "provider":
		a.origProv++
	case "tokenizer":
		a.origTok++
	case "heuristic":
		a.origHeur++
	}
	switch e.MeteringQuality.Sent {
	case "provider":
		a.sentProv++
	case "tokenizer":
		a.sentTok++
	case "heuristic":
		a.sentHeur++
	}
}

func (a *totalsAccumulatorState) applyModelCall(mc *ModelCallEntry) {
	if mc == nil {
		return
	}
	callPriced := isModelCallPricingKnown(mc.Pricing, mc.PricingBasis, mc.CostUSD)
	if callPriced {
		a.totals.AnyPricing = true
		a.totals.AnyCompilerPricing = true
		if mc.Purpose.IsLiveOperatingCost() {
			a.totals.KnownOperatingCostCalls++
		}
	} else if mc.Purpose.IsLiveOperatingCost() {
		a.totals.AnyUnknownCompilerPricing = true
		a.totals.UnknownOperatingCostCalls++
	}
	if mc.PricingBasis == PricingBasisModelSnapshot {
		a.modelSnap++
	} else if mc.PricingBasis == PricingBasisProfileEstimate {
		a.profEst++
	}
	compDelta, valDelta, _ := applyModelCallCost(&a.totals.CostBreakdown, mc.Purpose, mc.CostUSD)
	a.totals.CompilerCostUSD += compDelta
	a.totals.ValidatorCostUSD += valDelta
	if mc.Purpose.IsLiveOperatingCost() {
		a.totals.HasData = true
		if mc.Purpose == PurposeValidator || mc.Purpose == PurposeReader {
			a.totals.ValidatorCalls++
			a.totals.ValidatorIn += mc.InputTokens
			a.totals.ValidatorOut += mc.OutputTokens
		} else {
			a.totals.CompilerCalls++
			a.totals.CompilerIn += mc.InputTokens
			a.totals.CompilerOut += mc.OutputTokens
		}
	}
}

func (a *totalsAccumulatorState) finalize() LedgerTotals {
	out := a.totals
	out.MeteringQuality, out.PricingBasis = aggregateMeteringQuality(a.origProv, a.origTok, a.origHeur, a.sentProv, a.sentTok, a.sentHeur, a.modelSnap, a.profEst)
	if (out.UnknownOperatingCostCalls > 0 || out.AnyUnknownCompilerPricing) && (out.AnyPricing || out.AnyConsumerPricing || out.AnyCompilerPricing) {
		out.PricingBasis = PricingBasisPartialUnknown
		out.MeteringQuality.Pricing = PricingBasisPartialUnknown
	}
	return out
}

// MemoryLedgerStore is the default zero-daemon in-memory + compact JSON LedgerStore.
type MemoryLedgerStore struct {
	mu                   sync.RWMutex
	entries              []LedgerEntry
	entriesHead          int // physical start index in entries ring (0 when non-wrapped)
	entriesLen           int // number of live entries in entries ring
	modelCalls           []ModelCallEntry
	callDedup            *boundedCallIDSet
	compiles             []CompileLedgerEntry
	rollups              map[int64]*LedgerRollupBucket // minute -> rolled-up evicted entries
	maxEntries           int
	maxModelCalls        int
	maxDedupCallIDs      int
	maxCompiles          int
	retentionSeconds     int64
	dirty                bool
	pendingEvents        int
	seq                  uint64
	cacheRev             atomic.Uint64
	totalsRecomputeCount atomic.Uint64
	reportRecomputeCount atomic.Uint64
	totalsAcc            totalsAccumulatorState
	reqIndexValid        bool
	entryByReqID         map[string]int
	callsByReqID         map[string][]int
	cachedReports        []cachedLedgerReportSlot

	// Guarded exclusively by saveMu (strict lock order: saveMu OUTER -> mu INNER).
	saveMu             sync.Mutex
	saveEntriesSnap    []LedgerEntry
	saveModelCallsSnap []ModelCallEntry
	saveCompilesSnap   []CompileLedgerEntry
	saveJSONBuf        []byte
	saveBufWriter      *bufio.Writer
}

// entriesSlicesLocked returns all live entries in chronological (oldest -> newest)
// order as at most two contiguous sub-slices of s.entries. Caller must hold s.mu.
func (s *MemoryLedgerStore) entriesSlicesLocked() (first, second []LedgerEntry) {
	if s.entriesLen == 0 {
		return nil, nil
	}
	end := s.entriesHead + s.entriesLen
	if end <= len(s.entries) {
		return s.entries[s.entriesHead:end], nil
	}
	return s.entries[s.entriesHead:], s.entries[:end-len(s.entries)]
}

// Revision returns the monotonic mutation revision of the ledger store (PERF-07).
func (s *MemoryLedgerStore) Revision() uint64 {
	return s.cacheRev.Load()
}

// TotalsRecomputeCount returns the number of full TotalsStructSnapshot scans performed.
func (s *MemoryLedgerStore) TotalsRecomputeCount() uint64 {
	return s.totalsRecomputeCount.Load()
}

// ReportRecomputeCount returns the number of full QueryReport scans performed.
func (s *MemoryLedgerStore) ReportRecomputeCount() uint64 {
	return s.reportRecomputeCount.Load()
}

func (s *MemoryLedgerStore) bumpCacheRevisionLocked() {
	s.cacheRev.Add(1)
	s.cachedReports = nil
}

func (s *MemoryLedgerStore) invalidateRequestIndexLocked() {
	s.reqIndexValid = false
	s.entryByReqID = nil
	s.callsByReqID = nil
}

func (s *MemoryLedgerStore) rebuildRequestIndexLocked() {
	entryIdx := make(map[string]int, min(s.entriesLen, 1024))
	p1, p2 := s.entriesSlicesLocked()
	for i := range p1 {
		if id := p1[i].RequestID; id != "" {
			entryIdx[id] = s.entriesHead + i
		}
	}
	for i := range p2 {
		if id := p2[i].RequestID; id != "" {
			entryIdx[id] = i
		}
	}
	callsIdx := make(map[string][]int, min(len(s.modelCalls), 1024))
	for i := range s.modelCalls {
		if id := s.modelCalls[i].RequestID; id != "" {
			callsIdx[id] = append(callsIdx[id], i)
		}
	}
	s.entryByReqID = entryIdx
	s.callsByReqID = callsIdx
	s.reqIndexValid = true
}

func (s *MemoryLedgerStore) rebuildTotalsAccumulatorLocked() {
	s.totalsAcc.reset(true)
	for _, rb := range s.rollups {
		s.totalsAcc.applyRollupBucket(rb)
	}
	p1, p2 := s.entriesSlicesLocked()
	for i := range p1 {
		s.totalsAcc.applyEntry(&p1[i])
	}
	for i := range p2 {
		s.totalsAcc.applyEntry(&p2[i])
	}
	for i := range s.modelCalls {
		s.totalsAcc.applyModelCall(&s.modelCalls[i])
	}
}

// NewMemoryLedgerStore creates a bounded ledger store with default retention (7d + 1h).
func NewMemoryLedgerStore(maxEntries int) *MemoryLedgerStore {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxLedgerEntries
	}
	maxCalls := DefaultMaxModelCalls
	if maxEntries*2 > maxCalls {
		maxCalls = maxEntries * 2
	}
	return &MemoryLedgerStore{
		entries:          make([]LedgerEntry, 0, min(maxEntries, 1024)),
		modelCalls:       make([]ModelCallEntry, 0, 256),
		callDedup:        newBoundedCallIDSet(DefaultLedgerRetention, maxCalls),
		compiles:         make([]CompileLedgerEntry, 0, 128),
		rollups:          make(map[int64]*LedgerRollupBucket),
		maxEntries:       maxEntries,
		maxModelCalls:    maxCalls,
		maxDedupCallIDs:  maxCalls,
		maxCompiles:      DefaultMaxCompileEntries,
		retentionSeconds: int64(DefaultLedgerRetention / time.Second),
		totalsAcc:        totalsAccumulatorState{valid: true},
		reqIndexValid:    true,
		entryByReqID:     make(map[string]int),
		callsByReqID:     make(map[string][]int),
	}
}

// SetMaxModelCalls adjusts raw model-call retention before rollup without shrinking durable CallID dedup capacity.
func (s *MemoryLedgerStore) SetMaxModelCalls(maxCalls int) {
	if maxCalls <= 0 {
		return
	}
	s.mu.Lock()
	s.maxModelCalls = maxCalls
	s.mu.Unlock()
}

// AcceptedCallIDs returns a snapshot of bounded accepted CallIDs for initializing EventBus dedup on load (R4-P2-02).
func (s *MemoryLedgerStore) AcceptedCallIDs() []AcceptedCallID {
	s.mu.RLock()
	cd := s.callDedup
	s.mu.RUnlock()
	if cd == nil {
		return nil
	}
	return cd.Snapshot()
}

// SetMaxCompiles adjusts the raw manual-compile entry retention cap before rollup (primarily for testing).
func (s *MemoryLedgerStore) SetMaxCompiles(maxCompiles int) {
	if maxCompiles <= 0 {
		return
	}
	s.mu.Lock()
	s.maxCompiles = maxCompiles
	s.mu.Unlock()
}

func (s *MemoryLedgerStore) OnRequestCompleted(evt RequestCompleted) {
	_ = s.AppendRequest(evt)
}

func (s *MemoryLedgerStore) OnCompileCompleted(evt CompileCompleted) {
	_ = s.AppendCompile(evt)
}

func (s *MemoryLedgerStore) OnModelCallCompleted(evt ModelCallCompleted) {
	_ = s.AppendModelCall(evt)
}

func (s *MemoryLedgerStore) ensureRollupLocked(unixTS int64) *LedgerRollupBucket {
	minute := floorDiv64(unixTS, 60)
	if s.rollups == nil {
		s.rollups = make(map[int64]*LedgerRollupBucket)
	}
	b := s.rollups[minute]
	if b == nil {
		b = &LedgerRollupBucket{}
		s.rollups[minute] = b
	}
	return b
}

func recordRollupNotCompressedReason(b *LedgerRollupBucket, code ReasonCode, label string, origTokens int64) {
	if !IsNotCompressedReason(code) {
		return
	}
	b.NotCompressedTotal++
	if b.WhyNotCompressed == nil {
		b.WhyNotCompressed = make(map[ReasonCode]ReasonDistributionRow)
	}
	row := b.WhyNotCompressed[code]
	row.Code = code
	if row.Label == "" {
		row.Label = label
		if row.Label == "" {
			row.Label, _ = ReasonMeta(code)
		}
	}
	row.Count++
	row.OrigTokens += origTokens
	b.WhyNotCompressed[code] = row
}

func rollupCompileIntoBucket(b *LedgerRollupBucket, c *CompileLedgerEntry) {
	b.DroppedCompiles++
	b.CompileEvents++
	b.CompileOrigTokens += c.OriginalTokens
	b.CompileCompiledTokens += c.CompiledTokens
	b.CompileReducedTokens += c.ReducedTokens
}

func isModelCallPricingKnown(pricing PricingSnapshot, pricingBasis string, costUSD float64) bool {
	if pricingBasis == PricingBasisUnknown {
		return false
	}
	if pricing.HasCompilerPricing() || costUSD > 0 {
		return true
	}
	// Only treat a non-unknown PricingBasis as compiler pricing when not contaminated by consumer-only pricing.
	return pricingBasis != "" && !pricing.ConsumerConfigured && pricing.ConsumerInputUSDPer1M <= 0
}

func legacyEntryOperatingCallCounts(modelCallsAccounted bool, mode string, compIn, compOut, valIn, valOut int64, pricing PricingSnapshot, compCost, valCost float64) (knownCalls, unknownCalls int64) {
	if modelCallsAccounted || mode == "dry_run" {
		return 0, 0
	}
	hasComp := compIn > 0 || compOut > 0
	hasVal := valIn > 0 || valOut > 0
	if !hasComp && !hasVal {
		return 0, 0
	}
	compPriced := pricing.HasCompilerPricing() || compCost > 0
	valPriced := pricing.HasCompilerPricing() || valCost > 0
	if hasComp {
		if compPriced {
			knownCalls++
		} else {
			unknownCalls++
		}
	}
	if hasVal {
		if valPriced {
			knownCalls++
		} else {
			unknownCalls++
		}
	}
	return knownCalls, unknownCalls
}

func rollupSentEstimatedCount(rb *LedgerRollupBucket) int64 {
	if rb == nil {
		return 0
	}
	if rb.SentEstimatedCount > 0 {
		return rb.SentEstimatedCount
	}
	est := rb.SentTokenizerCount + rb.SentHeuristicCount
	if expected := rb.ExactRequests + rb.EstimatedRequests - rb.SentProviderCount; expected > est {
		est = expected
	}
	return est
}

func rollupUnknownOperatingCalls(rb *LedgerRollupBucket) int64 {
	if rb == nil {
		return 0
	}
	if rb.UnknownOperatingCostCalls > 0 {
		return rb.UnknownOperatingCostCalls
	}
	if rb.AnyUnknownCompilerPricing || (!rb.AnyPricing && (rb.CompilerCalls > 0 || rb.ValidatorCalls > 0)) {
		return max(int64(1), rb.CompilerCalls+rb.ValidatorCalls)
	}
	return 0
}

func rollupEntryIntoBucket(b *LedgerRollupBucket, e *LedgerEntry) {
	b.DroppedEntries++
	if e.PricingSnapshot.HasConsumerPricing() || e.GrossSavedUSD > 0 {
		b.AnyConsumerPricing = true
	}
	if e.PricingSnapshot.HasCompilerPricing() || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 {
		b.AnyCompilerPricing = true
	}
	if e.PricingSnapshot.HasPricing() || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 || e.GrossSavedUSD > 0 {
		b.AnyPricing = true
	}
	if knownLeg, unknownLeg := legacyEntryOperatingCallCounts(
		e.ModelCallsAccounted, e.Mode,
		e.CompilerInputTokens, e.CompilerOutputTokens,
		e.ValidatorInputTokens, e.ValidatorOutputTokens,
		e.PricingSnapshot, e.CompilerCostUSD, e.ValidatorCostUSD,
	); knownLeg > 0 || unknownLeg > 0 {
		b.KnownOperatingCostCalls += knownLeg
		b.UnknownOperatingCostCalls += unknownLeg
		if unknownLeg > 0 {
			b.AnyUnknownCompilerPricing = true
		}
	}
	if e.Mode == "dry_run" {
		b.DryRunRequests++
		b.DryRunOrigTokens += e.OriginalTokens
		if !e.ModelCallsAccounted {
			b.DryRunCostUSD += e.CompilerCostUSD + e.ValidatorCostUSD
			b.CostBreakdown.DryRunUSD += e.CompilerCostUSD + e.ValidatorCostUSD
		}
		if e.SavedTokens > 0 {
			b.DryRunWouldAdopt++
			b.DryRunSavedTokens += e.SavedTokens
		}
		return
	}
	if e.PricingBasis == PricingBasisModelSnapshot {
		b.PricingModelSnapshotCount++
	} else if e.PricingBasis == PricingBasisProfileEstimate {
		b.PricingProfileEstimateCount++
	}
	if !e.ModelCallsAccounted {
		b.CompilerIn += e.CompilerInputTokens
		b.CompilerOut += e.CompilerOutputTokens
		b.ValidatorIn += e.ValidatorInputTokens
		b.ValidatorOut += e.ValidatorOutputTokens
		b.CompilerCostUSD += e.CompilerCostUSD
		b.ValidatorCostUSD += e.ValidatorCostUSD
		b.CostBreakdown.SyncCompileUSD += e.CompilerCostUSD
		b.CostBreakdown.ValidatorUSD += e.ValidatorCostUSD
	}
	if !e.UpstreamOK {
		b.FailedRequests++
		recordRollupNotCompressedReason(b, e.ReasonCode, e.ReasonLabel, e.OriginalTokens)
		return
	}
	if e.Unmetered || (e.OriginalTokens <= 0 && (e.Outcome == "bypass" || e.Outcome == "oversize")) {
		b.UnmeteredRequests++
		recordRollupNotCompressedReason(b, e.ReasonCode, e.ReasonLabel, 0)
		return
	}

	b.ProxyRequests++
	b.TotalOrigTokens += e.OriginalTokens
	b.TotalSentTokens += e.SentTokens
	adopted := e.SavedTokens > 0
	if adopted {
		b.AdoptedRequests++
		b.AdoptedOrigTokens += e.OriginalTokens
		b.SavedTokens += e.SavedTokens
	} else {
		b.PassthroughRequests++
	}
	b.OrigCostUSD += e.OriginalCostUSD
	b.GrossSavedUSD += e.GrossSavedUSD
	b.UpstreamCacheSavedUSD += e.UpstreamCacheSavedUSD
	if e.ExactMetering {
		b.ExactRequests++
	} else {
		b.EstimatedRequests++
	}
	switch e.MeteringQuality.Original {
	case "provider":
		b.OrigProviderCount++
	case "tokenizer":
		b.OrigTokenizerCount++
	case "heuristic":
		b.OrigHeuristicCount++
	}
	switch e.MeteringQuality.Sent {
	case "provider":
		b.SentProviderCount++
	case "tokenizer":
		b.SentTokenizerCount++
		b.SentEstimatedCount++
	case "heuristic":
		b.SentHeuristicCount++
		b.SentEstimatedCount++
	default:
		b.SentEstimatedCount++
	}

	cKey := e.ClientName
	if cKey == "" {
		cKey = "Unknown"
	}
	if b.ByClient == nil {
		b.ByClient = make(map[string]ClientBreakdownRow)
	}
	cRow := b.ByClient[cKey]
	cRow.Key = cKey
	cRow.Requests++
	if adopted {
		cRow.AdoptedRequests++
	}
	cRow.OrigTokens += e.OriginalTokens
	cRow.SavedTokens += e.SavedTokens
	cRow.NetSavedUSD += e.GrossSavedUSD
	if !e.ModelCallsAccounted {
		cRow.NetSavedUSD -= e.CompilerCostUSD + e.ValidatorCostUSD
	}
	b.ByClient[cKey] = cRow

	mKey := e.UpstreamModel
	if mKey == "" {
		mKey = "unknown"
	}
	if b.ByUpstreamModel == nil {
		b.ByUpstreamModel = make(map[string]ModelBreakdownRow)
	}
	mRow := b.ByUpstreamModel[mKey]
	mRow.Key = mKey
	mRow.Requests++
	if adopted {
		mRow.AdoptedRequests++
	}
	mRow.OrigTokens += e.OriginalTokens
	mRow.SavedTokens += e.SavedTokens
	mRow.GrossSavedUSD += e.GrossSavedUSD
	mRow.NetSavedUSD += e.GrossSavedUSD
	if !e.ModelCallsAccounted {
		mRow.CompilerCostUSD += e.CompilerCostUSD
		mRow.ValidatorCostUSD += e.ValidatorCostUSD
		mRow.NetSavedUSD -= e.CompilerCostUSD + e.ValidatorCostUSD
	}
	b.ByUpstreamModel[mKey] = mRow

	sKey := e.Strategy
	if sKey == "" {
		sKey = "passthrough"
	}
	if b.ByStrategy == nil {
		b.ByStrategy = make(map[string]StrategyBreakdownRow)
	}
	sRow := b.ByStrategy[sKey]
	sRow.Key = sKey
	sRow.Requests++
	sRow.OrigTokens += e.OriginalTokens
	sRow.SavedTokens += e.SavedTokens
	b.ByStrategy[sKey] = sRow

	switch e.CompressionSource {
	case "local":
		b.ByCompressionSource.Local.Requests++
		b.ByCompressionSource.Local.OrigTokens += e.OriginalTokens
		b.ByCompressionSource.Local.SavedTokens += e.SavedTokens
	case "llm":
		b.ByCompressionSource.LLM.Requests++
		b.ByCompressionSource.LLM.OrigTokens += e.OriginalTokens
		b.ByCompressionSource.LLM.SavedTokens += e.SavedTokens
	default:
		b.ByCompressionSource.Passthrough.Requests++
		b.ByCompressionSource.Passthrough.OrigTokens += e.OriginalTokens
		b.ByCompressionSource.Passthrough.SavedTokens += e.SavedTokens
	}
	if adopted {
		if e.CacheHit {
			b.ByCacheStatus.CacheHit.Requests++
			b.ByCacheStatus.CacheHit.OrigTokens += e.OriginalTokens
			b.ByCacheStatus.CacheHit.SavedTokens += e.SavedTokens
		} else {
			b.ByCacheStatus.Recompiled.Requests++
			b.ByCacheStatus.Recompiled.OrigTokens += e.OriginalTokens
			b.ByCacheStatus.Recompiled.SavedTokens += e.SavedTokens
		}
	}
	if !adopted {
		recordRollupNotCompressedReason(b, e.ReasonCode, e.ReasonLabel, e.OriginalTokens)
	}
}

func applyModelCallCost(bd *OperatingCostBreakdown, purpose ModelCallPurpose, costUSD float64) (compDelta, valDelta, dryRunDelta float64) {
	switch purpose {
	case PurposeProxySyncCompile:
		bd.SyncCompileUSD += costUSD
		return costUSD, 0, 0
	case PurposeProxyAsyncWarmup:
		bd.AsyncWarmupUSD += costUSD
		return costUSD, 0, 0
	case PurposeFallbackCompile:
		bd.FallbackCompileUSD += costUSD
		return costUSD, 0, 0
	case PurposeValidator:
		bd.ValidatorUSD += costUSD
		return 0, costUSD, 0
	case PurposeReader:
		bd.ReaderUSD += costUSD
		return 0, costUSD, 0
	case PurposeManualWorkbench:
		bd.ManualWorkbenchUSD += costUSD
		return 0, 0, 0
	case PurposeDryRunCompile:
		bd.DryRunUSD += costUSD
		return 0, 0, costUSD
	default:
		bd.SyncCompileUSD += costUSD
		return costUSD, 0, 0
	}
}

func rollupModelCallIntoBucket(b *LedgerRollupBucket, mc *ModelCallEntry) {
	b.DroppedModelCalls++
	callPriced := isModelCallPricingKnown(mc.Pricing, mc.PricingBasis, mc.CostUSD)
	if callPriced {
		b.AnyPricing = true
		b.AnyCompilerPricing = true
		if mc.Purpose.IsLiveOperatingCost() {
			b.KnownOperatingCostCalls++
		}
	} else if mc.Purpose.IsLiveOperatingCost() {
		b.AnyUnknownCompilerPricing = true
		b.UnknownOperatingCostCalls++
	}
	if mc.PricingBasis == PricingBasisModelSnapshot {
		b.PricingModelSnapshotCount++
	} else if mc.PricingBasis == PricingBasisProfileEstimate {
		b.PricingProfileEstimateCount++
	}
	compDelta, valDelta, dryDelta := applyModelCallCost(&b.CostBreakdown, mc.Purpose, mc.CostUSD)
	b.CompilerCostUSD += compDelta
	b.ValidatorCostUSD += valDelta
	b.DryRunCostUSD += dryDelta
	if (compDelta > 0 || valDelta > 0) && (mc.ClientName != "" || mc.UpstreamModel != "") {
		cKey := mc.ClientName
		if cKey == "" {
			cKey = "Unknown"
		}
		if b.ByClient == nil {
			b.ByClient = make(map[string]ClientBreakdownRow)
		}
		cRow := b.ByClient[cKey]
		cRow.Key = cKey
		cRow.NetSavedUSD -= compDelta + valDelta
		b.ByClient[cKey] = cRow

		mKey := mc.UpstreamModel
		if mKey == "" {
			mKey = "unknown"
		}
		if b.ByUpstreamModel == nil {
			b.ByUpstreamModel = make(map[string]ModelBreakdownRow)
		}
		mRow := b.ByUpstreamModel[mKey]
		mRow.Key = mKey
		mRow.CompilerCostUSD += compDelta
		mRow.ValidatorCostUSD += valDelta
		mRow.NetSavedUSD -= compDelta + valDelta
		b.ByUpstreamModel[mKey] = mRow
	}
	if mc.Purpose.IsLiveOperatingCost() {
		if mc.Purpose == PurposeValidator || mc.Purpose == PurposeReader {
			b.ValidatorCalls++
			b.ValidatorIn += mc.InputTokens
			b.ValidatorOut += mc.OutputTokens
		} else {
			b.CompilerCalls++
			b.CompilerIn += mc.InputTokens
			b.CompilerOut += mc.OutputTokens
		}
	}
}

func (s *MemoryLedgerStore) AppendRequest(evt RequestCompleted) error {
	evt.Normalize()
	origCost, grossSaved, compCost, valCost, cacheSaved, netSaved := evt.ComputeCosts()
	pricingAvail, potGross, potNet := evt.ComputePotentialCosts()
	var potGrossPtr, potNetPtr *float64
	if evt.Mode == "dry_run" && pricingAvail {
		pg := RoundUSD(potGross)
		pn := RoundUSD(potNet)
		potGrossPtr = &pg
		potNetPtr = &pn
	}
	entry := LedgerEntry{
		RequestID:              evt.RequestID,
		DryRunExperimentID:     evt.DryRunExperimentID,
		UnixTS:                 evt.Timestamp.Unix(),
		Protocol:               strings.ToLower(strings.TrimSpace(evt.Protocol)),
		ClientName:             evt.ClientName,
		Profile:                evt.Profile,
		UpstreamModel:          evt.UpstreamModel,
		Outcome:                evt.Outcome,
		Mode:                   evt.Mode,
		Strategy:               evt.Strategy,
		CompressionSource:      evt.CompressionSource,
		CacheHit:               evt.CacheHit,
		Unmetered:              evt.Unmetered,
		UpstreamOK:             evt.UpstreamOK,
		ReasonCode:             evt.ReasonCode,
		ReasonLabel:            evt.ReasonLabel,
		OriginalTokens:         evt.OriginalTokens,
		SentTokens:             evt.SentTokens,
		SavedTokens:            evt.SavedTokens,
		UpstreamCachedTokens:   evt.UpstreamCachedTokens,
		CompilerInputTokens:    evt.CompilerInputTokens,
		CompilerOutputTokens:   evt.CompilerOutputTokens,
		ValidatorInputTokens:   evt.ValidatorInputTokens,
		ValidatorOutputTokens:  evt.ValidatorOutputTokens,
		ModelCallsAccounted:    evt.ModelCallsAccounted,
		ExactMetering:          evt.ExactMetering,
		MeteringQuality:        evt.MeteringQuality,
		PricingBasis:           evt.PricingBasis,
		PricingSnapshot:        evt.PricingSnapshot,
		PricingAvailable:       pricingAvail,
		OriginalCostUSD:        origCost,
		GrossSavedUSD:          grossSaved,
		CompilerCostUSD:        compCost,
		ValidatorCostUSD:       valCost,
		UpstreamCacheSavedUSD:  cacheSaved,
		NetSavedUSD:            netSaved,
		PotentialGrossSavedUSD: potGrossPtr,
		PotentialNetSavedUSD:   potNetPtr,
	}

	s.mu.Lock()
	evicted := false
	var writeSlot int
	if s.maxEntries <= 0 {
		s.entries = append(s.entries, entry)
		writeSlot = len(s.entries) - 1
		s.entriesLen = len(s.entries)
	} else if len(s.entries) < s.maxEntries {
		// Growing phase before the ring reaches maxEntries (entriesHead == 0).
		// Clamp the final growth step to s.maxEntries to avoid over-allocating past capacity.
		if len(s.entries) == cap(s.entries) && cap(s.entries)*2 > s.maxEntries {
			grown := make([]LedgerEntry, len(s.entries), s.maxEntries)
			copy(grown, s.entries)
			s.entries = grown
		}
		s.entries = append(s.entries, entry)
		writeSlot = len(s.entries) - 1
		s.entriesLen = len(s.entries)
	} else {
		// Ring-buffer steady state: len(s.entries) == s.maxEntries; evict oldest batch
		// by advancing entriesHead in O(1) with zero memmove of surviving entries.
		capLen := len(s.entries)
		if s.entriesLen >= capLen {
			drop := 1
			if extra := s.maxEntries / 10; extra > drop && s.entriesLen-extra >= 0 {
				drop = extra
			}
			firstDrop := capLen - s.entriesHead
			if firstDrop > drop {
				firstDrop = drop
			}
			for i := s.entriesHead; i < s.entriesHead+firstDrop; i++ {
				b := s.ensureRollupLocked(s.entries[i].UnixTS)
				rollupEntryIntoBucket(b, &s.entries[i])
			}
			clear(s.entries[s.entriesHead : s.entriesHead+firstDrop])
			if rem := drop - firstDrop; rem > 0 {
				for i := 0; i < rem; i++ {
					b := s.ensureRollupLocked(s.entries[i].UnixTS)
					rollupEntryIntoBucket(b, &s.entries[i])
				}
				clear(s.entries[:rem])
			}
			s.entriesHead += drop
			if s.entriesHead >= capLen {
				s.entriesHead -= capLen
			}
			s.entriesLen -= drop
			evicted = true
		}
		writeSlot = s.entriesHead + s.entriesLen
		if writeSlot >= capLen {
			writeSlot -= capLen
		}
		s.entries[writeSlot] = entry
		s.entriesLen++
	}
	if evicted {
		s.totalsAcc.valid = false
		s.invalidateRequestIndexLocked()
	} else {
		if s.totalsAcc.valid {
			s.totalsAcc.applyEntry(&entry)
		}
		if s.reqIndexValid && entry.RequestID != "" {
			if s.entryByReqID == nil {
				s.entryByReqID = make(map[string]int)
			}
			s.entryByReqID[entry.RequestID] = writeSlot
		}
	}
	s.dirty = true
	s.pendingEvents++
	s.seq++
	s.bumpCacheRevisionLocked()
	s.mu.Unlock()
	return nil
}

// AppendModelCall appends an independent Babel-side model call cost event, strictly deduplicated by CallID (ACC-01/A-P2-02).
func (s *MemoryLedgerStore) AppendModelCall(evt ModelCallCompleted) error {
	evt.Normalize()
	entry := ModelCallEntry{
		CallID:             strings.TrimSpace(evt.CallID),
		RequestID:          evt.RequestID,
		JobID:              evt.JobID,
		DryRunExperimentID: evt.DryRunExperimentID,
		ClientName:         evt.ClientName,
		UpstreamModel:      evt.UpstreamModel,
		UnixTS:             evt.Timestamp.Unix(),
		Purpose:            evt.Purpose,
		Profile:            evt.Profile,
		Model:              evt.Model,
		InputTokens:        evt.InputTokens,
		OutputTokens:       evt.OutputTokens,
		Pricing:            evt.Pricing,
		CostUSD:            evt.CostUSD,
		PricingBasis:       evt.PricingBasis,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.callDedup == nil {
		dedupCap := s.maxDedupCallIDs
		if dedupCap <= 0 {
			dedupCap = max(DefaultMaxModelCalls, s.maxModelCalls)
		}
		s.callDedup = newBoundedCallIDSet(time.Duration(s.retentionSeconds)*time.Second, dedupCap)
	}
	if entry.CallID != "" && !s.callDedup.Accept(entry.CallID, entry.UnixTS) {
		return nil
	}
	s.modelCalls = append(s.modelCalls, entry)
	if s.maxModelCalls > 0 && len(s.modelCalls) > s.maxModelCalls {
		drop := len(s.modelCalls) - s.maxModelCalls
		if extra := s.maxModelCalls / 10; extra > drop && len(s.modelCalls)-extra > 0 {
			drop = extra
		}
		for i := 0; i < drop; i++ {
			b := s.ensureRollupLocked(s.modelCalls[i].UnixTS)
			rollupModelCallIntoBucket(b, &s.modelCalls[i])
		}
		copy(s.modelCalls, s.modelCalls[drop:])
		s.modelCalls = s.modelCalls[:len(s.modelCalls)-drop]
		s.totalsAcc.valid = false
		s.invalidateRequestIndexLocked()
	} else {
		if s.totalsAcc.valid {
			s.totalsAcc.applyModelCall(&entry)
		}
		if s.reqIndexValid && entry.RequestID != "" {
			if s.callsByReqID == nil {
				s.callsByReqID = make(map[string][]int)
			}
			s.callsByReqID[entry.RequestID] = append(s.callsByReqID[entry.RequestID], len(s.modelCalls)-1)
		}
	}
	s.dirty = true
	s.pendingEvents++
	s.seq++
	s.bumpCacheRevisionLocked()
	return nil
}

func (s *MemoryLedgerStore) AppendCompile(evt CompileCompleted) error {
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now()
	}
	if evt.OriginalTokens <= 0 {
		return nil
	}
	reduced := evt.ReducedTokens
	if reduced <= 0 && evt.OriginalTokens > evt.CompiledTokens {
		reduced = evt.OriginalTokens - evt.CompiledTokens
	}
	if reduced < 0 {
		reduced = 0
	}
	entry := CompileLedgerEntry{
		UnixTS:         evt.Timestamp.Unix(),
		OriginalTokens: evt.OriginalTokens,
		CompiledTokens: evt.CompiledTokens,
		ReducedTokens:  reduced,
		ExactMetering:  evt.ExactMetering,
	}
	s.mu.Lock()
	s.compiles = append(s.compiles, entry)
	if s.maxCompiles > 0 && len(s.compiles) > s.maxCompiles {
		drop := len(s.compiles) - s.maxCompiles
		if extra := s.maxCompiles / 10; extra > drop && len(s.compiles)-extra > 0 {
			drop = extra
		}
		for i := 0; i < drop; i++ {
			b := s.ensureRollupLocked(s.compiles[i].UnixTS)
			rollupCompileIntoBucket(b, &s.compiles[i])
		}
		copy(s.compiles, s.compiles[drop:])
		s.compiles = s.compiles[:len(s.compiles)-drop]
	}
	s.dirty = true
	s.pendingEvents++
	s.seq++
	s.bumpCacheRevisionLocked()
	s.mu.Unlock()
	return nil
}

func (s *MemoryLedgerStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.entriesLen
}

func (s *MemoryLedgerStore) ModelCallCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.modelCalls)
}

func (s *MemoryLedgerStore) PendingEvents() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pendingEvents
}

func (s *MemoryLedgerStore) DedupSize() int {
	s.mu.RLock()
	cd := s.callDedup
	s.mu.RUnlock()
	if cd == nil {
		return 0
	}
	return cd.Len()
}

func (s *MemoryLedgerStore) Reset() error {
	s.mu.Lock()
	clear(s.entries)
	s.entries = s.entries[:0]
	s.entriesHead = 0
	s.entriesLen = 0
	clear(s.modelCalls)
	s.modelCalls = s.modelCalls[:0]
	if s.callDedup != nil {
		s.callDedup.Reset()
	}
	s.compiles = s.compiles[:0]
	clear(s.rollups)
	s.dirty = false
	s.pendingEvents = 0
	s.seq++
	s.totalsAcc.reset(true)
	s.entryByReqID = make(map[string]int)
	s.callsByReqID = make(map[string][]int)
	s.reqIndexValid = true
	s.bumpCacheRevisionLocked()
	s.mu.Unlock()
	return nil
}

// QueryByRequestID returns the exact ledger entry and all associated Babel-side model calls
// for a given X-Babel-Request-Id (A-P2-09), backed by a lazy O(1) reverse index.
func (s *MemoryLedgerStore) QueryByRequestID(requestID string) RequestLedgerLookup {
	id := strings.TrimSpace(requestID)
	out := RequestLedgerLookup{
		RequestID:  id,
		ModelCalls: []ModelCallEntry{},
	}
	if id == "" {
		return out
	}
	var foundEntry LedgerEntry
	var hasEntry bool
	var matchedCalls []ModelCallEntry

	copyLocked := func() {
		if eIdx, idxOK := s.entryByReqID[id]; idxOK && eIdx >= 0 && eIdx < len(s.entries) {
			foundEntry = s.entries[eIdx]
			hasEntry = true
		}
		if idxs := s.callsByReqID[id]; len(idxs) > 0 {
			matchedCalls = make([]ModelCallEntry, 0, len(idxs))
			for _, cIdx := range idxs {
				if cIdx >= 0 && cIdx < len(s.modelCalls) {
					matchedCalls = append(matchedCalls, s.modelCalls[cIdx])
				}
			}
		}
	}

	s.mu.RLock()
	if s.reqIndexValid {
		copyLocked()
		s.mu.RUnlock()
	} else {
		s.mu.RUnlock()
		s.mu.Lock()
		if !s.reqIndexValid {
			s.rebuildRequestIndexLocked()
		}
		copyLocked()
		s.mu.Unlock()
	}

	if hasEntry {
		eCopy := foundEntry
		out.Entry = &eCopy
		out.Found = true
	}
	var compIn, compOut, valIn, valOut int64
	var compUSD, valUSD float64
	var bd OperatingCostBreakdown
	compKnown, valKnown := true, true
	for i := range matchedCalls {
		mc := matchedCalls[i]
		out.ModelCalls = append(out.ModelCalls, mc)
		out.Found = true
		cDelta, vDelta, _ := applyModelCallCost(&bd, mc.Purpose, mc.CostUSD)
		compUSD += cDelta
		valUSD += vDelta
		if mc.Purpose == PurposeValidator || mc.Purpose == PurposeReader {
			valIn += mc.InputTokens
			valOut += mc.OutputTokens
			if !isModelCallPricingKnown(mc.Pricing, mc.PricingBasis, mc.CostUSD) {
				valKnown = false
			}
		} else if mc.Purpose.IsLiveOperatingCost() || mc.Purpose == PurposeDryRunCompile {
			compIn += mc.InputTokens
			compOut += mc.OutputTokens
			if !isModelCallPricingKnown(mc.Pricing, mc.PricingBasis, mc.CostUSD) {
				compKnown = false
			}
		}
	}
	if len(out.ModelCalls) == 0 && out.Entry != nil {
		compIn = out.Entry.CompilerInputTokens
		compOut = out.Entry.CompilerOutputTokens
		valIn = out.Entry.ValidatorInputTokens
		valOut = out.Entry.ValidatorOutputTokens
		compUSD = out.Entry.CompilerCostUSD
		valUSD = out.Entry.ValidatorCostUSD
		bd.SyncCompileUSD = compUSD
		bd.ValidatorUSD = valUSD
		compEntryPriced := out.Entry.PricingSnapshot.HasCompilerPricing() || out.Entry.CompilerCostUSD > 0
		valEntryPriced := out.Entry.PricingSnapshot.HasCompilerPricing() || out.Entry.ValidatorCostUSD > 0
		if (compIn > 0 || compOut > 0) && !compEntryPriced {
			compKnown = false
		}
		if (valIn > 0 || valOut > 0) && !valEntryPriced {
			valKnown = false
		}
	}
	out.OperatingCost = RequestOperatingCostSummary{
		CompilerInputTokens:   compIn,
		CompilerOutputTokens:  compOut,
		ValidatorInputTokens:  valIn,
		ValidatorOutputTokens: valOut,
		CompilerCostUSD:       RoundUSD(compUSD),
		ValidatorCostUSD:      RoundUSD(valUSD),
		TotalOperatingCostUSD: RoundUSD(compUSD + valUSD),
		CompilerCostKnown:     compKnown,
		ValidatorCostKnown:    valKnown,
		CostBreakdown:         bd.Rounded(),
	}
	return out
}

// QueryRecent returns up to limit most recent ledger entries (newest first).
func (s *MemoryLedgerStore) QueryRecent(limit int) []LedgerEntry {
	if limit <= 0 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := s.entriesLen
	if n == 0 {
		return []LedgerEntry{}
	}
	if limit > n {
		limit = n
	}
	p1, p2 := s.entriesSlicesLocked()
	out := make([]LedgerEntry, 0, limit)
	for i := len(p2) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, p2[i])
	}
	for i := len(p1) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, p1[i])
	}
	return out
}

func floorDiv64(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

// ResolveRangeWindow returns (stepSeconds, bucketCount, startUnix, endUnix) for 1h / 24h / 7d.
func ResolveRangeWindow(rangeKey string, now time.Time) (stepSec int64, count int, start, end int64, err error) {
	switch strings.TrimSpace(strings.ToLower(rangeKey)) {
	case "", "24h":
		stepSec = 3600
		count = 24
	case "1h":
		stepSec = 60
		count = 60
	case "7d":
		stepSec = 6 * 3600
		count = 28
	default:
		return 0, 0, 0, 0, fmt.Errorf("range 仅支持 1h / 24h / 7d")
	}
	nowSec := now.Unix()
	end = floorDiv64(nowSec, stepSec)*stepSec + stepSec
	start = end - stepSec*int64(count)
	return stepSec, count, start, end, nil
}

func aggregateMeteringQuality(origProv, origTok, origHeur, sentProv, sentTok, sentHeur, modelSnap, profEst int64) (MeteringQuality, string) {
	pickSource := func(prov, tok, heur int64) string {
		if prov > 0 && tok == 0 && heur == 0 {
			return "provider"
		}
		if tok > 0 && prov == 0 && heur == 0 {
			return "tokenizer"
		}
		if heur > 0 && prov == 0 && tok == 0 {
			return "heuristic"
		}
		if prov > 0 {
			return "tokenizer" // mixed with provider -> conservative
		}
		if tok > 0 {
			return "tokenizer"
		}
		if heur > 0 {
			return "heuristic"
		}
		return "unknown"
	}
	origSrc := pickSource(origProv, origTok, origHeur)
	sentSrc := pickSource(sentProv, sentTok, sentHeur)
	savingsSrc := "estimated"
	if origSrc == "provider" && sentSrc == "provider" {
		savingsSrc = "derived"
	}
	pricingBasis := PricingBasisUnknown
	switch {
	case modelSnap > 0 && profEst > 0:
		pricingBasis = PricingBasisMixed
	case modelSnap > 0:
		pricingBasis = PricingBasisModelSnapshot
	case profEst > 0:
		pricingBasis = PricingBasisProfileEstimate
	}
	return MeteringQuality{
		Original: origSrc,
		Sent:     sentSrc,
		Savings:  savingsSrc,
		Pricing:  pricingBasis,
	}, pricingBasis
}

// QueryReport aggregates the full 4-metric truth, breakdowns, coverage, time series, and why-not-compressed distribution.
func (s *MemoryLedgerStore) QueryReport(rangeKey string, now time.Time) (LedgerReport, error) {
	if rangeKey == "" {
		rangeKey = "24h"
	}
	stepSec, count, start, end, err := ResolveRangeWindow(rangeKey, now)
	if err != nil {
		return LedgerReport{}, err
	}

	s.mu.RLock()
	rev := s.cacheRev.Load()
	for i := range s.cachedReports {
		slot := &s.cachedReports[i]
		if slot.rev == rev && slot.rangeKey == rangeKey && slot.start == start && slot.end == end {
			cached := cloneLedgerReport(slot.report)
			s.mu.RUnlock()
			return cached, nil
		}
	}

	report := LedgerReport{
		Range:       rangeKey,
		StepSeconds: stepSec,
		Start:       start,
		End:         end,
		Coverage: LedgerCoverage{
			RequestedStart:      start,
			EffectiveStart:      start,
			EffectiveEnd:        end,
			Complete:            true,
			AggregateComplete:   true,
			MeteringCoveragePct: 100,
		},
		Points: make([]SeriesPoint, count),
		NetSavings: NetSavingsMetrics{
			Currency:               "USD",
			MeteringPrecision:      "estimated",
			PricingBasis:           PricingBasisUnknown,
			PricingSnapshotApplied: true,
			OperatingCostComplete:  true,
		},
		Breakdowns: LedgerBreakdowns{
			ByClient:        []ClientBreakdownRow{},
			ByUpstreamModel: []ModelBreakdownRow{},
			ByStrategy:      []StrategyBreakdownRow{},
		},
		WhyNotCompressed: []ReasonDistributionRow{},
	}
	for i := 0; i < count; i++ {
		report.Points[i].T = start + int64(i)*stepSec
	}

	clientMap := make(map[string]*ClientBreakdownRow)
	modelMap := make(map[string]*ModelBreakdownRow)
	strategyMap := make(map[string]*StrategyBreakdownRow)
	reasonMap := make(map[ReasonCode]*ReasonDistributionRow)

	var (
		rawOrigCostUSD       float64
		rawGrossSavedUSD     float64
		rawCompilerUSD       float64
		rawValidatorUSD      float64
		rawCacheSavedUSD     float64
		rawDryRunCompUSD     float64
		costBreakdown             OperatingCostBreakdown
		anyPricing                bool
		anyConsumerPricing        bool
		anyCompilerPricing        bool
		anyUnknownCompilerPricing bool
		knownOperatingCostCalls   int64
		unknownOperatingCostCalls int64
		notCompressedTot          int64
		droppedInWindow           int64
		droppedModelCallsInWindow int64
		droppedWorkbenchInWindow  int64
		unmeteredRequests         int64
		earliestRawInWindow       int64
		origProv, origTok, origHeur int64
		sentProv, sentTok, sentHeur int64
		modelSnapPricing, profEstPricing int64
	)

	// 1. Fold rolled-up evicted buckets in [start, end) so 7d totals, USD, and breakdowns never silently diverge.
	for minute, rb := range s.rollups {
		sec := minute * 60
		if sec < start || sec >= end {
			continue
		}
		idx := int((sec - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		pt := &report.Points[idx]
		droppedInWindow += rb.DroppedEntries
		droppedModelCallsInWindow += rb.DroppedModelCalls
		droppedWorkbenchInWindow += rb.DroppedCompiles
		if rb.AnyPricing {
			anyPricing = true
		}
		if rb.AnyConsumerPricing || rb.GrossSavedUSD > 0 {
			anyConsumerPricing = true
		}
		if rb.AnyCompilerPricing || rb.CompilerCostUSD > 0 || rb.ValidatorCostUSD > 0 {
			anyCompilerPricing = true
		}
		if rbUnknown := rollupUnknownOperatingCalls(rb); rbUnknown > 0 {
			anyUnknownCompilerPricing = true
			unknownOperatingCostCalls += rbUnknown
		}
		knownOperatingCostCalls += rb.KnownOperatingCostCalls
		origProv += rb.OrigProviderCount
		origTok += rb.OrigTokenizerCount
		origHeur += rb.OrigHeuristicCount
		sentProv += rb.SentProviderCount
		sentTok += rb.SentTokenizerCount
		sentHeur += rb.SentHeuristicCount
		modelSnapPricing += rb.PricingModelSnapshotCount
		profEstPricing += rb.PricingProfileEstimateCount

		report.DryRunPotential.Requests += rb.DryRunRequests
		report.DryRunPotential.WouldAdoptRequests += rb.DryRunWouldAdopt
		report.DryRunPotential.OrigTokens += rb.DryRunOrigTokens
		report.DryRunPotential.PotentialSavedTokens += rb.DryRunSavedTokens
		rawDryRunCompUSD += rb.DryRunCostUSD
		pt.DryRunOrig += rb.DryRunOrigTokens
		pt.DryRunSaved += rb.DryRunSavedTokens

		report.CompilerWorkbench.Events += rb.CompileEvents
		report.CompilerWorkbench.OrigTokens += rb.CompileOrigTokens
		report.CompilerWorkbench.CompiledTokens += rb.CompileCompiledTokens
		report.CompilerWorkbench.ReducedTokens += rb.CompileReducedTokens
		pt.CompileOrig += rb.CompileOrigTokens
		pt.CompileSaved += rb.CompileReducedTokens

		unmeteredRequests += rb.UnmeteredRequests
		report.ProxyActual.Requests += rb.ProxyRequests
		report.ProxyActual.AdoptedRequests += rb.AdoptedRequests
		report.ProxyActual.PassthroughRequests += rb.PassthroughRequests
		report.ProxyActual.TotalOrigTokens += rb.TotalOrigTokens
		report.ProxyActual.TotalSentTokens += rb.TotalSentTokens
		report.ProxyActual.AdoptedOrigTokens += rb.AdoptedOrigTokens
		report.ProxyActual.SavedTokens += rb.SavedTokens

		pt.ProxyOrig += rb.TotalOrigTokens
		pt.ProxyTotalOrig += rb.TotalOrigTokens
		pt.ProxyTotalSent += rb.TotalSentTokens
		pt.ProxyAdoptedOrig += rb.AdoptedOrigTokens
		pt.ProxySaved += rb.SavedTokens
		pt.ProxyRequests += rb.ProxyRequests
		pt.ProxyAdoptedRequests += rb.AdoptedRequests
		pt.ProxyPassthroughRequests += rb.PassthroughRequests
		pt.Events += rb.ProxyRequests

		rawOrigCostUSD += rb.OrigCostUSD
		rawGrossSavedUSD += rb.GrossSavedUSD
		rawCompilerUSD += rb.CompilerCostUSD
		rawValidatorUSD += rb.ValidatorCostUSD
		rawCacheSavedUSD += rb.UpstreamCacheSavedUSD
		costBreakdown.SyncCompileUSD += rb.CostBreakdown.SyncCompileUSD
		costBreakdown.AsyncWarmupUSD += rb.CostBreakdown.AsyncWarmupUSD
		costBreakdown.FallbackCompileUSD += rb.CostBreakdown.FallbackCompileUSD
		costBreakdown.ValidatorUSD += rb.CostBreakdown.ValidatorUSD
		costBreakdown.ReaderUSD += rb.CostBreakdown.ReaderUSD
		costBreakdown.ManualWorkbenchUSD += rb.CostBreakdown.ManualWorkbenchUSD
		costBreakdown.DryRunUSD += rb.CostBreakdown.DryRunUSD

		pt.GrossSavedUSD += rb.GrossSavedUSD
		pt.CompilerCostUSD += rb.CompilerCostUSD
		pt.ValidatorCostUSD += rb.ValidatorCostUSD
		pt.NetSavedUSD += rb.GrossSavedUSD - rb.CompilerCostUSD - rb.ValidatorCostUSD

		report.Breakdowns.ByMetering.ExactRequests += rb.ExactRequests
		report.Breakdowns.ByMetering.EstimatedRequests += rb.EstimatedRequests
		report.Breakdowns.ByMetering.SentProviderRequests += rb.SentProviderCount
		report.Breakdowns.ByMetering.SentEstimatedRequests += rollupSentEstimatedCount(rb)

		for k, row := range rb.ByClient {
			cRow := clientMap[k]
			if cRow == nil {
				cRow = &ClientBreakdownRow{Key: k}
				clientMap[k] = cRow
			}
			cRow.Requests += row.Requests
			cRow.AdoptedRequests += row.AdoptedRequests
			cRow.OrigTokens += row.OrigTokens
			cRow.SavedTokens += row.SavedTokens
			cRow.NetSavedUSD += row.NetSavedUSD
		}
		for k, row := range rb.ByUpstreamModel {
			mRow := modelMap[k]
			if mRow == nil {
				mRow = &ModelBreakdownRow{Key: k}
				modelMap[k] = mRow
			}
			mRow.Requests += row.Requests
			mRow.AdoptedRequests += row.AdoptedRequests
			mRow.OrigTokens += row.OrigTokens
			mRow.SavedTokens += row.SavedTokens
			mRow.GrossSavedUSD += row.GrossSavedUSD
			mRow.CompilerCostUSD += row.CompilerCostUSD
			mRow.ValidatorCostUSD += row.ValidatorCostUSD
			mRow.NetSavedUSD += row.NetSavedUSD
		}
		for k, row := range rb.ByStrategy {
			sRow := strategyMap[k]
			if sRow == nil {
				sRow = &StrategyBreakdownRow{Key: k}
				strategyMap[k] = sRow
			}
			sRow.Requests += row.Requests
			sRow.OrigTokens += row.OrigTokens
			sRow.SavedTokens += row.SavedTokens
		}
		report.Breakdowns.ByCompressionSource.Local.Requests += rb.ByCompressionSource.Local.Requests
		report.Breakdowns.ByCompressionSource.Local.OrigTokens += rb.ByCompressionSource.Local.OrigTokens
		report.Breakdowns.ByCompressionSource.Local.SavedTokens += rb.ByCompressionSource.Local.SavedTokens
		report.Breakdowns.ByCompressionSource.LLM.Requests += rb.ByCompressionSource.LLM.Requests
		report.Breakdowns.ByCompressionSource.LLM.OrigTokens += rb.ByCompressionSource.LLM.OrigTokens
		report.Breakdowns.ByCompressionSource.LLM.SavedTokens += rb.ByCompressionSource.LLM.SavedTokens
		report.Breakdowns.ByCompressionSource.Passthrough.Requests += rb.ByCompressionSource.Passthrough.Requests
		report.Breakdowns.ByCompressionSource.Passthrough.OrigTokens += rb.ByCompressionSource.Passthrough.OrigTokens
		report.Breakdowns.ByCompressionSource.Passthrough.SavedTokens += rb.ByCompressionSource.Passthrough.SavedTokens
		report.Breakdowns.ByCacheStatus.CacheHit.Requests += rb.ByCacheStatus.CacheHit.Requests
		report.Breakdowns.ByCacheStatus.CacheHit.OrigTokens += rb.ByCacheStatus.CacheHit.OrigTokens
		report.Breakdowns.ByCacheStatus.CacheHit.SavedTokens += rb.ByCacheStatus.CacheHit.SavedTokens
		report.Breakdowns.ByCacheStatus.Recompiled.Requests += rb.ByCacheStatus.Recompiled.Requests
		report.Breakdowns.ByCacheStatus.Recompiled.OrigTokens += rb.ByCacheStatus.Recompiled.OrigTokens
		report.Breakdowns.ByCacheStatus.Recompiled.SavedTokens += rb.ByCacheStatus.Recompiled.SavedTokens

		notCompressedTot += rb.NotCompressedTotal
		for code, row := range rb.WhyNotCompressed {
			rRow := reasonMap[code]
			if rRow == nil {
				rRow = &ReasonDistributionRow{Code: code, Label: row.Label}
				reasonMap[code] = rRow
			}
			rRow.Count += row.Count
			rRow.OrigTokens += row.OrigTokens
		}
	}

	// 2. Fold raw request entries in [start, end).
	foldRawEntry := func(e *LedgerEntry) {
		if e.UnixTS < start || e.UnixTS >= end {
			return
		}
		idx := int((e.UnixTS - start) / stepSec)
		if idx < 0 || idx >= count {
			return
		}
		if earliestRawInWindow == 0 || e.UnixTS < earliestRawInWindow {
			earliestRawInWindow = e.UnixTS
		}
		pt := &report.Points[idx]

		if e.PricingSnapshot.HasConsumerPricing() || e.GrossSavedUSD > 0 {
			anyConsumerPricing = true
		}
		if e.PricingSnapshot.HasCompilerPricing() || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 {
			anyCompilerPricing = true
		}
		if e.PricingSnapshot.HasPricing() || e.GrossSavedUSD > 0 || e.CompilerCostUSD > 0 || e.ValidatorCostUSD > 0 {
			anyPricing = true
		}
		if knownLeg, unknownLeg := legacyEntryOperatingCallCounts(
			e.ModelCallsAccounted, e.Mode,
			e.CompilerInputTokens, e.CompilerOutputTokens,
			e.ValidatorInputTokens, e.ValidatorOutputTokens,
			e.PricingSnapshot, e.CompilerCostUSD, e.ValidatorCostUSD,
		); knownLeg > 0 || unknownLeg > 0 {
			knownOperatingCostCalls += knownLeg
			unknownOperatingCostCalls += unknownLeg
			if unknownLeg > 0 {
				anyUnknownCompilerPricing = true
			}
		}
		if e.PricingBasis == PricingBasisModelSnapshot {
			modelSnapPricing++
		} else if e.PricingBasis == PricingBasisProfileEstimate {
			profEstPricing++
		}

		// Dry-Run requests are accounted strictly in DryRunPotential, NEVER in ProxyActual.
		if e.Mode == "dry_run" {
			report.DryRunPotential.Requests++
			report.DryRunPotential.OrigTokens += e.OriginalTokens
			if !e.ModelCallsAccounted {
				rawDryRunCompUSD += e.CompilerCostUSD + e.ValidatorCostUSD
				costBreakdown.DryRunUSD += e.CompilerCostUSD + e.ValidatorCostUSD
			}
			pt.DryRunOrig += e.OriginalTokens
			if e.SavedTokens > 0 {
				report.DryRunPotential.WouldAdoptRequests++
				report.DryRunPotential.PotentialSavedTokens += e.SavedTokens
				pt.DryRunSaved += e.SavedTokens
			}
			return
		}

		// Failed upstream requests NEVER enter realized proxy savings, but still preserve
		// any legacy non-ModelCall-accounted overhead and appear in WhyNotCompressed.
		if !e.UpstreamOK {
			if !e.ModelCallsAccounted {
				rawCompilerUSD += e.CompilerCostUSD
				rawValidatorUSD += e.ValidatorCostUSD
				costBreakdown.SyncCompileUSD += e.CompilerCostUSD
				costBreakdown.ValidatorUSD += e.ValidatorCostUSD
				pt.CompilerCostUSD += e.CompilerCostUSD
				pt.ValidatorCostUSD += e.ValidatorCostUSD
				pt.NetSavedUSD -= e.CompilerCostUSD + e.ValidatorCostUSD
			}
			if IsNotCompressedReason(e.ReasonCode) {
				notCompressedTot++
				row := reasonMap[e.ReasonCode]
				if row == nil {
					label := e.ReasonLabel
					if label == "" {
						label, _ = ReasonMeta(e.ReasonCode)
					}
					row = &ReasonDistributionRow{Code: e.ReasonCode, Label: label}
					reasonMap[e.ReasonCode] = row
				}
				row.Count++
				row.OrigTokens += e.OriginalTokens
			}
			return
		}

		// Bypass / oversize streaming passthrough without body tokens -> track honestly in coverage.
		if e.Unmetered || (e.OriginalTokens <= 0 && (e.Outcome == "bypass" || e.Outcome == "oversize")) {
			unmeteredRequests++
			if IsNotCompressedReason(e.ReasonCode) {
				notCompressedTot++
				row := reasonMap[e.ReasonCode]
				if row == nil {
					label := e.ReasonLabel
					if label == "" {
						label, _ = ReasonMeta(e.ReasonCode)
					}
					row = &ReasonDistributionRow{Code: e.ReasonCode, Label: label}
					reasonMap[e.ReasonCode] = row
				}
				row.Count++
			}
			return
		}

		// Succeeded metered live proxy request (including zero-saving passthrough!).
		report.ProxyActual.Requests++
		report.ProxyActual.TotalOrigTokens += e.OriginalTokens
		report.ProxyActual.TotalSentTokens += e.SentTokens
		pt.ProxyOrig += e.OriginalTokens
		pt.ProxyTotalOrig += e.OriginalTokens
		pt.ProxyTotalSent += e.SentTokens
		pt.ProxyRequests++
		pt.Events++

		adopted := e.SavedTokens > 0
		if adopted {
			report.ProxyActual.AdoptedRequests++
			report.ProxyActual.AdoptedOrigTokens += e.OriginalTokens
			report.ProxyActual.SavedTokens += e.SavedTokens
			pt.ProxySaved += e.SavedTokens
			pt.ProxyAdoptedOrig += e.OriginalTokens
			pt.ProxyAdoptedRequests++
		} else {
			report.ProxyActual.PassthroughRequests++
			pt.ProxyPassthroughRequests++
		}

		rawOrigCostUSD += e.OriginalCostUSD
		rawGrossSavedUSD += e.GrossSavedUSD
		rawCacheSavedUSD += e.UpstreamCacheSavedUSD
		pt.GrossSavedUSD += e.GrossSavedUSD
		if !e.ModelCallsAccounted {
			rawCompilerUSD += e.CompilerCostUSD
			rawValidatorUSD += e.ValidatorCostUSD
			costBreakdown.SyncCompileUSD += e.CompilerCostUSD
			costBreakdown.ValidatorUSD += e.ValidatorCostUSD
			pt.CompilerCostUSD += e.CompilerCostUSD
			pt.ValidatorCostUSD += e.ValidatorCostUSD
			pt.NetSavedUSD += e.NetSavedUSD
		} else {
			pt.NetSavedUSD += e.GrossSavedUSD
		}

		if e.ExactMetering {
			report.Breakdowns.ByMetering.ExactRequests++
		} else {
			report.Breakdowns.ByMetering.EstimatedRequests++
		}
		switch e.MeteringQuality.Original {
		case "provider":
			origProv++
		case "tokenizer":
			origTok++
		case "heuristic":
			origHeur++
		}
		switch e.MeteringQuality.Sent {
		case "provider":
			sentProv++
			report.Breakdowns.ByMetering.SentProviderRequests++
		case "tokenizer":
			sentTok++
			report.Breakdowns.ByMetering.SentEstimatedRequests++
		case "heuristic":
			sentHeur++
			report.Breakdowns.ByMetering.SentEstimatedRequests++
		default:
			report.Breakdowns.ByMetering.SentEstimatedRequests++
		}

		// ByClient
		cKey := e.ClientName
		if cKey == "" {
			cKey = "Unknown"
		}
		cRow := clientMap[cKey]
		if cRow == nil {
			cRow = &ClientBreakdownRow{Key: cKey}
			clientMap[cKey] = cRow
		}
		cRow.Requests++
		if adopted {
			cRow.AdoptedRequests++
		}
		cRow.OrigTokens += e.OriginalTokens
		cRow.SavedTokens += e.SavedTokens
		cRow.NetSavedUSD += e.GrossSavedUSD
		if !e.ModelCallsAccounted {
			cRow.NetSavedUSD -= e.CompilerCostUSD + e.ValidatorCostUSD
		}

		// ByUpstreamModel
		mKey := e.UpstreamModel
		if mKey == "" {
			mKey = "unknown"
		}
		mRow := modelMap[mKey]
		if mRow == nil {
			mRow = &ModelBreakdownRow{Key: mKey}
			modelMap[mKey] = mRow
		}
		mRow.Requests++
		if adopted {
			mRow.AdoptedRequests++
		}
		mRow.OrigTokens += e.OriginalTokens
		mRow.SavedTokens += e.SavedTokens
		mRow.GrossSavedUSD += e.GrossSavedUSD
		mRow.NetSavedUSD += e.GrossSavedUSD
		if !e.ModelCallsAccounted {
			mRow.CompilerCostUSD += e.CompilerCostUSD
			mRow.ValidatorCostUSD += e.ValidatorCostUSD
			mRow.NetSavedUSD -= e.CompilerCostUSD + e.ValidatorCostUSD
		}

		// ByStrategy
		sKey := e.Strategy
		if sKey == "" {
			sKey = "passthrough"
		}
		sRow := strategyMap[sKey]
		if sRow == nil {
			sRow = &StrategyBreakdownRow{Key: sKey}
			strategyMap[sKey] = sRow
		}
		sRow.Requests++
		sRow.OrigTokens += e.OriginalTokens
		sRow.SavedTokens += e.SavedTokens

		// ByCompressionSource
		switch e.CompressionSource {
		case "local":
			report.Breakdowns.ByCompressionSource.Local.Requests++
			report.Breakdowns.ByCompressionSource.Local.OrigTokens += e.OriginalTokens
			report.Breakdowns.ByCompressionSource.Local.SavedTokens += e.SavedTokens
		case "llm":
			report.Breakdowns.ByCompressionSource.LLM.Requests++
			report.Breakdowns.ByCompressionSource.LLM.OrigTokens += e.OriginalTokens
			report.Breakdowns.ByCompressionSource.LLM.SavedTokens += e.SavedTokens
		default:
			report.Breakdowns.ByCompressionSource.Passthrough.Requests++
			report.Breakdowns.ByCompressionSource.Passthrough.OrigTokens += e.OriginalTokens
			report.Breakdowns.ByCompressionSource.Passthrough.SavedTokens += e.SavedTokens
		}

		// ByCacheStatus
		if adopted {
			if e.CacheHit {
				report.Breakdowns.ByCacheStatus.CacheHit.Requests++
				report.Breakdowns.ByCacheStatus.CacheHit.OrigTokens += e.OriginalTokens
				report.Breakdowns.ByCacheStatus.CacheHit.SavedTokens += e.SavedTokens
			} else {
				report.Breakdowns.ByCacheStatus.Recompiled.Requests++
				report.Breakdowns.ByCacheStatus.Recompiled.OrigTokens += e.OriginalTokens
				report.Breakdowns.ByCacheStatus.Recompiled.SavedTokens += e.SavedTokens
			}
		}

		// WhyNotCompressed
		if !adopted && IsNotCompressedReason(e.ReasonCode) {
			notCompressedTot++
			row := reasonMap[e.ReasonCode]
			if row == nil {
				label := e.ReasonLabel
				if label == "" {
					label, _ = ReasonMeta(e.ReasonCode)
				}
				row = &ReasonDistributionRow{Code: e.ReasonCode, Label: label}
				reasonMap[e.ReasonCode] = row
			}
			row.Count++
			row.OrigTokens += e.OriginalTokens
		}
	}
	p1, p2 := s.entriesSlicesLocked()
	for i := range p1 {
		foldRawEntry(&p1[i])
	}
	for i := range p2 {
		foldRawEntry(&p2[i])
	}

	// 3. Fold independent ModelCallCompleted events in [start, end).
	// Live proxy operating purposes (sync compile, async warmup, fallback, validator, reader)
	// directly debit NetSavings & series points; manual workbench & dry-run stay strictly separate!
	for i := range s.modelCalls {
		mc := &s.modelCalls[i]
		if mc.UnixTS < start || mc.UnixTS >= end {
			continue
		}
		idx := int((mc.UnixTS - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		callPriced := isModelCallPricingKnown(mc.Pricing, mc.PricingBasis, mc.CostUSD)
		if callPriced {
			anyPricing = true
			anyCompilerPricing = true
			if mc.Purpose.IsLiveOperatingCost() {
				knownOperatingCostCalls++
			}
		} else if mc.Purpose.IsLiveOperatingCost() {
			anyUnknownCompilerPricing = true
			unknownOperatingCostCalls++
		}
		if mc.PricingBasis == PricingBasisModelSnapshot {
			modelSnapPricing++
		} else if mc.PricingBasis == PricingBasisProfileEstimate {
			profEstPricing++
		}
		compDelta, valDelta, dryDelta := applyModelCallCost(&costBreakdown, mc.Purpose, mc.CostUSD)
		rawCompilerUSD += compDelta
		rawValidatorUSD += valDelta
		rawDryRunCompUSD += dryDelta
		if compDelta > 0 || valDelta > 0 {
			pt := &report.Points[idx]
			pt.CompilerCostUSD += compDelta
			pt.ValidatorCostUSD += valDelta
			pt.NetSavedUSD -= compDelta + valDelta
			// R4-P2-03: attribute operating expenditure by call timestamp & recorded group identity
			// so grouped net breakdowns always reconcile exactly with window net across boundaries.
			if mc.ClientName != "" || mc.UpstreamModel != "" {
				cKey := mc.ClientName
				if cKey == "" {
					cKey = "Unknown"
				}
				cRow := clientMap[cKey]
				if cRow == nil {
					cRow = &ClientBreakdownRow{Key: cKey}
					clientMap[cKey] = cRow
				}
				cRow.NetSavedUSD -= compDelta + valDelta

				mKey := mc.UpstreamModel
				if mKey == "" {
					mKey = "unknown"
				}
				mRow := modelMap[mKey]
				if mRow == nil {
					mRow = &ModelBreakdownRow{Key: mKey}
					modelMap[mKey] = mRow
				}
				mRow.CompilerCostUSD += compDelta
				mRow.ValidatorCostUSD += valDelta
				mRow.NetSavedUSD -= compDelta + valDelta
			}
		}
	}

	// 4. Manual compiler workbench events (strictly isolated from ProxyActual).
	for i := range s.compiles {
		c := &s.compiles[i]
		if c.UnixTS < start || c.UnixTS >= end {
			continue
		}
		idx := int((c.UnixTS - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		pt := &report.Points[idx]
		pt.CompileOrig += c.OriginalTokens
		pt.CompileSaved += c.ReducedTokens
		report.CompilerWorkbench.Events++
		report.CompilerWorkbench.OrigTokens += c.OriginalTokens
		report.CompilerWorkbench.CompiledTokens += c.CompiledTokens
		report.CompilerWorkbench.ReducedTokens += c.ReducedTokens
	}
	s.mu.RUnlock()

	// Finalize ratios, coverage, and rounding.
	for i := range report.Points {
		report.Points[i].GrossSavedUSD = RoundUSD(report.Points[i].GrossSavedUSD)
		report.Points[i].CompilerCostUSD = RoundUSD(report.Points[i].CompilerCostUSD)
		report.Points[i].ValidatorCostUSD = RoundUSD(report.Points[i].ValidatorCostUSD)
		report.Points[i].NetSavedUSD = RoundUSD(report.Points[i].NetSavedUSD)
	}

	totalProxyReqs := report.ProxyActual.Requests + unmeteredRequests
	report.Coverage.TotalProxyRequests = totalProxyReqs
	report.Coverage.MeteredRequests = report.ProxyActual.Requests
	report.Coverage.UnmeteredRequests = unmeteredRequests
	report.Coverage.DroppedEntries = droppedInWindow
	report.Coverage.RequestDetailDropped = droppedInWindow
	report.Coverage.ModelCallDetailDropped = droppedModelCallsInWindow
	report.Coverage.WorkbenchDetailDropped = droppedWorkbenchInWindow
	report.Coverage.AggregateComplete = true
	if droppedInWindow > 0 || droppedModelCallsInWindow > 0 || droppedWorkbenchInWindow > 0 {
		report.Coverage.Complete = false
		if droppedInWindow > 0 && earliestRawInWindow > 0 {
			report.Coverage.EffectiveStart = earliestRawInWindow
		}
	}
	if totalProxyReqs > 0 {
		report.Coverage.MeteringCoveragePct = RoundPct(float64(report.ProxyActual.Requests) / float64(totalProxyReqs) * 100)
	} else {
		report.Coverage.MeteringCoveragePct = 100
	}

	if report.ProxyActual.TotalOrigTokens > 0 {
		report.ProxyActual.FullTrafficSavingsRatePct = RoundPct(float64(report.ProxyActual.SavedTokens) / float64(report.ProxyActual.TotalOrigTokens) * 100)
	}
	if report.ProxyActual.AdoptedOrigTokens > 0 {
		report.ProxyActual.HitOnlyCompressionRatePct = RoundPct(float64(report.ProxyActual.SavedTokens) / float64(report.ProxyActual.AdoptedOrigTokens) * 100)
	}
	if report.ProxyActual.Requests > 0 {
		report.ProxyActual.PassthroughRatioPct = RoundPct(float64(report.ProxyActual.PassthroughRequests) / float64(report.ProxyActual.Requests) * 100)
	}

	if report.CompilerWorkbench.OrigTokens > 0 {
		report.CompilerWorkbench.AvgReductionPct = RoundPct(float64(report.CompilerWorkbench.ReducedTokens) / float64(report.CompilerWorkbench.OrigTokens) * 100)
	}

	if report.DryRunPotential.OrigTokens > 0 {
		report.DryRunPotential.PotentialSavingsRatePct = RoundPct(float64(report.DryRunPotential.PotentialSavedTokens) / float64(report.DryRunPotential.OrigTokens) * 100)
	}
	report.DryRunPotential.EstimatedCompilerCostUSD = RoundUSD(rawDryRunCompUSD)

	rawOperatingUSD := rawCompilerUSD + rawValidatorUSD
	rawNetUSD := rawGrossSavedUSD - rawOperatingUSD
	mq, pricingBasis := aggregateMeteringQuality(origProv, origTok, origHeur, sentProv, sentTok, sentHeur, modelSnapPricing, profEstPricing)
	operatingCostComplete := unknownOperatingCostCalls == 0 && !anyUnknownCompilerPricing
	if !operatingCostComplete && anyPricing {
		pricingBasis = PricingBasisPartialUnknown
		mq.Pricing = PricingBasisPartialUnknown
	}
	_ = knownOperatingCostCalls

	report.NetSavings.PricingConfigured = anyPricing
	report.NetSavings.ConsumerPricingConfigured = anyConsumerPricing
	report.NetSavings.CompilerPricingConfigured = operatingCostComplete && anyCompilerPricing
	report.NetSavings.OperatingCostComplete = operatingCostComplete
	report.NetSavings.UnknownOperatingCostCalls = unknownOperatingCostCalls
	report.NetSavings.OriginalEstimatedCostUSD = RoundUSD(rawOrigCostUSD)
	report.NetSavings.ProxyGrossSavedUSD = RoundUSD(rawGrossSavedUSD)
	report.NetSavings.CompilerCostUSD = RoundUSD(rawCompilerUSD)
	report.NetSavings.ValidatorCostUSD = RoundUSD(rawValidatorUSD)
	report.NetSavings.TotalOperatingCostUSD = RoundUSD(rawOperatingUSD)
	report.NetSavings.CostBreakdown = costBreakdown.Rounded()
	report.NetSavings.UpstreamCacheSavedUSD = RoundUSD(rawCacheSavedUSD)
	report.NetSavings.NetSavedUSD = RoundUSD(rawNetUSD)
	report.NetSavings.MeteringQuality = mq
	report.NetSavings.PricingBasis = pricingBasis
	if rawOrigCostUSD > 0 {
		report.NetSavings.NetCostReductionPct = RoundPct(rawNetUSD / rawOrigCostUSD * 100)
	}
	if rawGrossSavedUSD > 0 {
		report.NetSavings.CompilerCostRatioPct = RoundPct(rawOperatingUSD / rawGrossSavedUSD * 100)
	}
	switch {
	case report.Breakdowns.ByMetering.ExactRequests > 0 && report.Breakdowns.ByMetering.EstimatedRequests == 0:
		report.NetSavings.MeteringPrecision = "exact"
	case report.Breakdowns.ByMetering.ExactRequests > 0 && report.Breakdowns.ByMetering.EstimatedRequests > 0:
		report.NetSavings.MeteringPrecision = "mixed"
	case sentProv > 0 || origTok > 0 || sentTok > 0:
		report.NetSavings.MeteringPrecision = "mixed"
	default:
		report.NetSavings.MeteringPrecision = "estimated"
	}

	for _, row := range clientMap {
		if row.OrigTokens > 0 {
			row.SavingsRatePct = RoundPct(float64(row.SavedTokens) / float64(row.OrigTokens) * 100)
		}
		row.NetSavedUSD = RoundUSD(row.NetSavedUSD)
		report.Breakdowns.ByClient = append(report.Breakdowns.ByClient, *row)
	}
	sort.Slice(report.Breakdowns.ByClient, func(i, j int) bool {
		if report.Breakdowns.ByClient[i].Requests != report.Breakdowns.ByClient[j].Requests {
			return report.Breakdowns.ByClient[i].Requests > report.Breakdowns.ByClient[j].Requests
		}
		return report.Breakdowns.ByClient[i].Key < report.Breakdowns.ByClient[j].Key
	})

	var attributedOperatingUSD float64
	for _, row := range modelMap {
		attributedOperatingUSD += row.CompilerCostUSD + row.ValidatorCostUSD
		if row.OrigTokens > 0 {
			row.SavingsRatePct = RoundPct(float64(row.SavedTokens) / float64(row.OrigTokens) * 100)
		}
		row.GrossSavedUSD = RoundUSD(row.GrossSavedUSD)
		row.CompilerCostUSD = RoundUSD(row.CompilerCostUSD)
		row.ValidatorCostUSD = RoundUSD(row.ValidatorCostUSD)
		row.NetSavedUSD = RoundUSD(row.NetSavedUSD)
		report.Breakdowns.ByUpstreamModel = append(report.Breakdowns.ByUpstreamModel, *row)
	}
	unattributedOpUSD := rawOperatingUSD - attributedOperatingUSD
	if unattributedOpUSD < 0 {
		unattributedOpUSD = 0
	}
	report.Breakdowns.UnattributedOperatingCostUSD = RoundUSD(unattributedOpUSD)
	sort.Slice(report.Breakdowns.ByUpstreamModel, func(i, j int) bool {
		if report.Breakdowns.ByUpstreamModel[i].Requests != report.Breakdowns.ByUpstreamModel[j].Requests {
			return report.Breakdowns.ByUpstreamModel[i].Requests > report.Breakdowns.ByUpstreamModel[j].Requests
		}
		return report.Breakdowns.ByUpstreamModel[i].Key < report.Breakdowns.ByUpstreamModel[j].Key
	})

	for _, row := range strategyMap {
		if row.OrigTokens > 0 {
			row.SavingsRatePct = RoundPct(float64(row.SavedTokens) / float64(row.OrigTokens) * 100)
		}
		report.Breakdowns.ByStrategy = append(report.Breakdowns.ByStrategy, *row)
	}
	sort.Slice(report.Breakdowns.ByStrategy, func(i, j int) bool {
		if report.Breakdowns.ByStrategy[i].Requests != report.Breakdowns.ByStrategy[j].Requests {
			return report.Breakdowns.ByStrategy[i].Requests > report.Breakdowns.ByStrategy[j].Requests
		}
		return report.Breakdowns.ByStrategy[i].Key < report.Breakdowns.ByStrategy[j].Key
	})

	for _, row := range reasonMap {
		if notCompressedTot > 0 {
			row.SharePct = RoundPct(float64(row.Count) / float64(notCompressedTot) * 100)
		}
		report.WhyNotCompressed = append(report.WhyNotCompressed, *row)
	}
	sort.Slice(report.WhyNotCompressed, func(i, j int) bool {
		if report.WhyNotCompressed[i].Count != report.WhyNotCompressed[j].Count {
			return report.WhyNotCompressed[i].Count > report.WhyNotCompressed[j].Count
		}
		return report.WhyNotCompressed[i].Code < report.WhyNotCompressed[j].Code
	})

	s.reportRecomputeCount.Add(1)
	s.mu.Lock()
	if s.cacheRev.Load() == rev {
		slot := cachedLedgerReportSlot{
			rev:      rev,
			rangeKey: rangeKey,
			start:    start,
			end:      end,
			report:   cloneLedgerReport(report),
		}
		replaced := false
		for i := range s.cachedReports {
			if s.cachedReports[i].rev != rev {
				s.cachedReports = s.cachedReports[:0]
				break
			}
			if s.cachedReports[i].rangeKey == rangeKey && s.cachedReports[i].start == start && s.cachedReports[i].end == end {
				s.cachedReports[i] = slot
				replaced = true
				break
			}
		}
		if !replaced {
			if len(s.cachedReports) >= maxCachedLedgerReports {
				copy(s.cachedReports, s.cachedReports[1:])
				s.cachedReports = s.cachedReports[:len(s.cachedReports)-1]
			}
			s.cachedReports = append(s.cachedReports, slot)
		}
	}
	s.mu.Unlock()

	return report, nil
}

// TotalsStructSnapshot returns all-time reconciled ledger totals in O(1) via the
// incrementally maintained accumulator, rebuilding only after eviction, prune, or load.
func (s *MemoryLedgerStore) TotalsStructSnapshot() LedgerTotals {
	s.mu.RLock()
	if s.totalsAcc.valid {
		out := s.totalsAcc.finalize()
		s.mu.RUnlock()
		return out
	}
	s.mu.RUnlock()

	s.mu.Lock()
	if !s.totalsAcc.valid {
		s.rebuildTotalsAccumulatorLocked()
		s.totalsRecomputeCount.Add(1)
	}
	out := s.totalsAcc.finalize()
	s.mu.Unlock()
	return out
}

// TotalsSnapshot returns all-time in-memory ledger totals (backwards-compatible positional helper).
func (s *MemoryLedgerStore) TotalsSnapshot() (
	fullOrigTokens, fullSentTokens, adoptedOrigTokens, adoptedSavedTokens int64,
	proxyRequests, passthroughRequests int64,
	compilerIn, compilerOut, validatorIn, validatorOut int64,
	grossSavedUSD, compilerCostUSD, validatorCostUSD, cacheSavedUSD float64,
	exactCount, estimatedCount int64,
	anyPricing bool,
) {
	t := s.TotalsStructSnapshot()
	return t.FullOrigTokens, t.FullSentTokens, t.AdoptedOrigTokens, t.AdoptedSavedTokens,
		t.ProxyRequests, t.PassthroughRequests,
		t.CompilerIn, t.CompilerOut, t.ValidatorIn, t.ValidatorOut,
		t.GrossSavedUSD, t.CompilerCostUSD, t.ValidatorCostUSD, t.UpstreamCacheSavedUSD,
		t.ExactCount, t.EstimatedCount, t.AnyPricing
}

type rollupSnapshotEntry struct {
	key    string
	bucket LedgerRollupBucket
}

func writeJSONSliceStream[T any](bw *bufio.Writer, scratch *bytes.Buffer, enc *json.Encoder, items []T) error {
	if items == nil {
		_, err := bw.WriteString("null")
		return err
	}
	if len(items) == 0 {
		_, err := bw.WriteString("[]")
		return err
	}
	if err := bw.WriteByte('['); err != nil {
		return err
	}
	const chunkSize = 64
	for i := 0; i < len(items); i += chunkSize {
		end := min(i+chunkSize, len(items))
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		scratch.Reset()
		if err := enc.Encode(items[i:end]); err != nil {
			return err
		}
		b := scratch.Bytes()
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		if len(b) >= 2 && b[0] == '[' && b[len(b)-1] == ']' {
			b = b[1 : len(b)-1]
		}
		if _, err := bw.Write(b); err != nil {
			return err
		}
	}
	return bw.WriteByte(']')
}

const jsonHexDigits = "0123456789abcdef"

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '\\' && b != '"' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', jsonHexDigits[b>>4], jsonHexDigits[b&0x0f])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, "\ufffd"...)
			i += size
			start = i
			continue
		}
		if c == '\u2028' || c == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\u202`...)
			dst = append(dst, jsonHexDigits[c&0x0f])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func appendJSONFloat64(dst []byte, f float64) ([]byte, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return dst, fmt.Errorf("json: unsupported float value: %v", f)
	}
	abs := math.Abs(f)
	fmtByte := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		fmtByte = 'e'
	}
	start := len(dst)
	dst = strconv.AppendFloat(dst, f, fmtByte, -1, 64)
	if fmtByte == 'e' {
		n := len(dst)
		if n-start >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst, nil
}

func appendPricingSnapshotJSON(dst []byte, p *PricingSnapshot) ([]byte, error) {
	var err error
	dst = append(dst, `{"consumer_input_usd_per_1m":`...)
	if dst, err = appendJSONFloat64(dst, p.ConsumerInputUSDPer1M); err != nil {
		return dst, err
	}
	dst = append(dst, `,"compiler_input_usd_per_1m":`...)
	if dst, err = appendJSONFloat64(dst, p.CompilerInputUSDPer1M); err != nil {
		return dst, err
	}
	dst = append(dst, `,"compiler_output_usd_per_1m":`...)
	if dst, err = appendJSONFloat64(dst, p.CompilerOutputUSDPer1M); err != nil {
		return dst, err
	}
	dst = append(dst, `,"cache_read_discount":`...)
	if dst, err = appendJSONFloat64(dst, p.CacheReadDiscount); err != nil {
		return dst, err
	}
	if p.Configured {
		dst = append(dst, `,"configured":true`...)
	}
	if p.ConsumerConfigured {
		dst = append(dst, `,"consumer_pricing_configured":true`...)
	}
	if p.CompilerConfigured {
		dst = append(dst, `,"compiler_pricing_configured":true`...)
	}
	return append(dst, '}'), nil
}

func appendLedgerEntryJSON(dst []byte, e *LedgerEntry) ([]byte, error) {
	var err error
	dst = append(dst, `{"request_id":`...)
	dst = appendJSONString(dst, e.RequestID)
	if e.DryRunExperimentID != "" {
		dst = append(dst, `,"dry_run_experiment_id":`...)
		dst = appendJSONString(dst, e.DryRunExperimentID)
	}
	dst = append(dst, `,"unix_ts":`...)
	dst = strconv.AppendInt(dst, e.UnixTS, 10)
	dst = append(dst, `,"protocol":`...)
	dst = appendJSONString(dst, e.Protocol)
	dst = append(dst, `,"client_name":`...)
	dst = appendJSONString(dst, e.ClientName)
	if e.Profile != "" {
		dst = append(dst, `,"profile":`...)
		dst = appendJSONString(dst, e.Profile)
	}
	dst = append(dst, `,"upstream_model":`...)
	dst = appendJSONString(dst, e.UpstreamModel)
	dst = append(dst, `,"outcome":`...)
	dst = appendJSONString(dst, e.Outcome)
	dst = append(dst, `,"mode":`...)
	dst = appendJSONString(dst, e.Mode)
	dst = append(dst, `,"strategy":`...)
	dst = appendJSONString(dst, e.Strategy)
	dst = append(dst, `,"compression_source":`...)
	dst = appendJSONString(dst, e.CompressionSource)
	if e.CacheHit {
		dst = append(dst, `,"cache_hit":true`...)
	}
	if e.Unmetered {
		dst = append(dst, `,"unmetered":true`...)
	}
	if e.UpstreamOK {
		dst = append(dst, `,"upstream_ok":true`...)
	} else {
		dst = append(dst, `,"upstream_ok":false`...)
	}
	dst = append(dst, `,"reason_code":`...)
	dst = appendJSONString(dst, string(e.ReasonCode))
	if e.ReasonLabel != "" {
		dst = append(dst, `,"reason_label":`...)
		dst = appendJSONString(dst, e.ReasonLabel)
	}
	dst = append(dst, `,"original_tokens":`...)
	dst = strconv.AppendInt(dst, e.OriginalTokens, 10)
	dst = append(dst, `,"sent_tokens":`...)
	dst = strconv.AppendInt(dst, e.SentTokens, 10)
	dst = append(dst, `,"saved_tokens":`...)
	dst = strconv.AppendInt(dst, e.SavedTokens, 10)
	if e.UpstreamCachedTokens != 0 {
		dst = append(dst, `,"upstream_cached_tokens":`...)
		dst = strconv.AppendInt(dst, e.UpstreamCachedTokens, 10)
	}
	if e.CompilerInputTokens != 0 {
		dst = append(dst, `,"compiler_input_tokens":`...)
		dst = strconv.AppendInt(dst, e.CompilerInputTokens, 10)
	}
	if e.CompilerOutputTokens != 0 {
		dst = append(dst, `,"compiler_output_tokens":`...)
		dst = strconv.AppendInt(dst, e.CompilerOutputTokens, 10)
	}
	if e.ValidatorInputTokens != 0 {
		dst = append(dst, `,"validator_input_tokens":`...)
		dst = strconv.AppendInt(dst, e.ValidatorInputTokens, 10)
	}
	if e.ValidatorOutputTokens != 0 {
		dst = append(dst, `,"validator_output_tokens":`...)
		dst = strconv.AppendInt(dst, e.ValidatorOutputTokens, 10)
	}
	if e.ModelCallsAccounted {
		dst = append(dst, `,"model_calls_accounted":true`...)
	}
	if e.ExactMetering {
		dst = append(dst, `,"exact_metering":true`...)
	}
	dst = append(dst, `,"metering_quality":{"original":`...)
	dst = appendJSONString(dst, e.MeteringQuality.Original)
	dst = append(dst, `,"sent":`...)
	dst = appendJSONString(dst, e.MeteringQuality.Sent)
	dst = append(dst, `,"savings":`...)
	dst = appendJSONString(dst, e.MeteringQuality.Savings)
	dst = append(dst, `,"pricing":`...)
	dst = appendJSONString(dst, e.MeteringQuality.Pricing)
	dst = append(dst, '}')
	if e.PricingBasis != "" {
		dst = append(dst, `,"pricing_basis":`...)
		dst = appendJSONString(dst, e.PricingBasis)
	}
	dst = append(dst, `,"pricing_snapshot":`...)
	if dst, err = appendPricingSnapshotJSON(dst, &e.PricingSnapshot); err != nil {
		return dst, err
	}
	if e.PricingAvailable {
		dst = append(dst, `,"pricing_available":true`...)
	}
	if e.OriginalCostUSD != 0 {
		dst = append(dst, `,"original_cost_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.OriginalCostUSD); err != nil {
			return dst, err
		}
	}
	if e.GrossSavedUSD != 0 {
		dst = append(dst, `,"gross_saved_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.GrossSavedUSD); err != nil {
			return dst, err
		}
	}
	if e.CompilerCostUSD != 0 {
		dst = append(dst, `,"compiler_cost_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.CompilerCostUSD); err != nil {
			return dst, err
		}
	}
	if e.ValidatorCostUSD != 0 {
		dst = append(dst, `,"validator_cost_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.ValidatorCostUSD); err != nil {
			return dst, err
		}
	}
	if e.UpstreamCacheSavedUSD != 0 {
		dst = append(dst, `,"upstream_cache_saved_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.UpstreamCacheSavedUSD); err != nil {
			return dst, err
		}
	}
	if e.NetSavedUSD != 0 {
		dst = append(dst, `,"net_saved_usd":`...)
		if dst, err = appendJSONFloat64(dst, e.NetSavedUSD); err != nil {
			return dst, err
		}
	}
	if e.PotentialGrossSavedUSD != nil {
		dst = append(dst, `,"potential_gross_saved_usd":`...)
		if dst, err = appendJSONFloat64(dst, *e.PotentialGrossSavedUSD); err != nil {
			return dst, err
		}
	}
	if e.PotentialNetSavedUSD != nil {
		dst = append(dst, `,"potential_net_saved_usd":`...)
		if dst, err = appendJSONFloat64(dst, *e.PotentialNetSavedUSD); err != nil {
			return dst, err
		}
	}
	return append(dst, '}'), nil
}

func writeLedgerEntriesStream(bw *bufio.Writer, entries []LedgerEntry, buf []byte) ([]byte, error) {
	if entries == nil {
		_, err := bw.WriteString("null")
		return buf, err
	}
	if len(entries) == 0 {
		_, err := bw.WriteString("[]")
		return buf, err
	}
	if cap(buf) < 64*1024 {
		buf = make([]byte, 0, 64*1024)
	} else {
		buf = buf[:0]
	}
	buf = append(buf, '[')
	var err error
	for i := range entries {
		if i > 0 {
			buf = append(buf, ',')
		}
		if buf, err = appendLedgerEntryJSON(buf, &entries[i]); err != nil {
			return buf, err
		}
		if len(buf) >= 48*1024 {
			if _, err = bw.Write(buf); err != nil {
				return buf, err
			}
			buf = buf[:0]
		}
	}
	buf = append(buf, ']')
	_, err = bw.Write(buf)
	return buf, err
}

func writePersistedLedgerStream(
	bw *bufio.Writer,
	entries []LedgerEntry,
	modelCalls []ModelCallEntry,
	compiles []CompileLedgerEntry,
	rollups []rollupSnapshotEntry,
	acceptedIDs []AcceptedCallID,
	jsonBuf []byte,
) ([]byte, error) {
	if _, err := bw.WriteString(`{"schema_version":"` + LedgerSchemaVersion + `","entries":`); err != nil {
		return jsonBuf, err
	}
	var err error
	if jsonBuf, err = writeLedgerEntriesStream(bw, entries, jsonBuf); err != nil {
		return jsonBuf, err
	}
	var scratch bytes.Buffer
	var enc *json.Encoder
	ensureEnc := func() {
		if enc == nil {
			scratch.Grow(64 * 1024)
			enc = json.NewEncoder(&scratch)
		}
	}
	if len(modelCalls) > 0 {
		ensureEnc()
		if _, err := bw.WriteString(`,"model_calls":`); err != nil {
			return jsonBuf, err
		}
		if err := writeJSONSliceStream(bw, &scratch, enc, modelCalls); err != nil {
			return jsonBuf, err
		}
	}
	if len(compiles) > 0 {
		ensureEnc()
		if _, err := bw.WriteString(`,"compiles":`); err != nil {
			return jsonBuf, err
		}
		if err := writeJSONSliceStream(bw, &scratch, enc, compiles); err != nil {
			return jsonBuf, err
		}
	}
	if len(rollups) > 0 {
		ensureEnc()
		sort.Slice(rollups, func(i, j int) bool { return rollups[i].key < rollups[j].key })
		if _, err := bw.WriteString(`,"rollups":{`); err != nil {
			return jsonBuf, err
		}
		for i := range rollups {
			if i > 0 {
				if err := bw.WriteByte(','); err != nil {
					return jsonBuf, err
				}
			}
			if err := bw.WriteByte('"'); err != nil {
				return jsonBuf, err
			}
			if _, err := bw.WriteString(rollups[i].key); err != nil {
				return jsonBuf, err
			}
			if _, err := bw.WriteString(`":`); err != nil {
				return jsonBuf, err
			}
			scratch.Reset()
			if err := enc.Encode(&rollups[i].bucket); err != nil {
				return jsonBuf, err
			}
			b := scratch.Bytes()
			if len(b) > 0 && b[len(b)-1] == '\n' {
				b = b[:len(b)-1]
			}
			if _, err := bw.Write(b); err != nil {
				return jsonBuf, err
			}
		}
		if err := bw.WriteByte('}'); err != nil {
			return jsonBuf, err
		}
	}
	if len(acceptedIDs) > 0 {
		ensureEnc()
		if _, err := bw.WriteString(`,"accepted_call_ids":`); err != nil {
			return jsonBuf, err
		}
		if err := writeJSONSliceStream(bw, &scratch, enc, acceptedIDs); err != nil {
			return jsonBuf, err
		}
	}
	_, err = bw.WriteString("}\n")
	return jsonBuf, err
}

// Save atomically persists the compact JSON ledger file.
func (s *MemoryLedgerStore) Save(path string) error {
	_, err := s.SaveWithStatus(path)
	return err
}

// SaveWithStatus atomically persists the compact JSON ledger file and reports whether a real
// disk write occurred (wrote=false, err=nil for a clean no-op when there are no dirty changes).
func (s *MemoryLedgerStore) SaveWithStatus(path string) (wrote bool, err error) {
	if strings.TrimSpace(path) == "" {
		return false, nil
	}
	s.mu.RLock()
	dirty := s.dirty
	s.mu.RUnlock()
	if !dirty {
		return false, nil
	}

	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	nowUnix := time.Now().Unix()
	cutoff := nowUnix - s.retentionSeconds
	cutoffMinute := floorDiv64(cutoff, 60)

	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return false, nil
	}
	prunedAny := false
	hasExpiredEntries := false
	p1, p2 := s.entriesSlicesLocked()
	for i := range p1 {
		if p1[i].UnixTS < cutoff {
			hasExpiredEntries = true
			break
		}
	}
	if !hasExpiredEntries {
		for i := range p2 {
			if p2[i].UnixTS < cutoff {
				hasExpiredEntries = true
				break
			}
		}
	}
	if hasExpiredEntries {
		if s.entriesHead == 0 {
			pruned := s.entries[:0]
			for i := 0; i < s.entriesLen; i++ {
				if s.entries[i].UnixTS >= cutoff {
					pruned = append(pruned, s.entries[i])
				}
			}
			clear(s.entries[len(pruned):])
			s.entries = pruned
			s.entriesLen = len(pruned)
		} else {
			pruned := make([]LedgerEntry, 0, s.entriesLen)
			for i := range p1 {
				if p1[i].UnixTS >= cutoff {
					pruned = append(pruned, p1[i])
				}
			}
			for i := range p2 {
				if p2[i].UnixTS >= cutoff {
					pruned = append(pruned, p2[i])
				}
			}
			s.entries = pruned
			s.entriesHead = 0
			s.entriesLen = len(pruned)
		}
		prunedAny = true
	}

	hasExpiredCalls := false
	for i := range s.modelCalls {
		if s.modelCalls[i].UnixTS < cutoff {
			hasExpiredCalls = true
			break
		}
	}
	if hasExpiredCalls {
		prunedCalls := s.modelCalls[:0]
		for i := range s.modelCalls {
			if s.modelCalls[i].UnixTS >= cutoff {
				prunedCalls = append(prunedCalls, s.modelCalls[i])
			}
		}
		clear(s.modelCalls[len(prunedCalls):])
		s.modelCalls = prunedCalls
		prunedAny = true
	}
	if s.callDedup != nil {
		s.callDedup.Prune(nowUnix)
	}

	hasExpiredCompiles := false
	for i := range s.compiles {
		if s.compiles[i].UnixTS < cutoff {
			hasExpiredCompiles = true
			break
		}
	}
	if hasExpiredCompiles {
		prunedCompiles := s.compiles[:0]
		for i := range s.compiles {
			if s.compiles[i].UnixTS >= cutoff {
				prunedCompiles = append(prunedCompiles, s.compiles[i])
			}
		}
		clear(s.compiles[len(prunedCompiles):])
		s.compiles = prunedCompiles
		prunedAny = true
	}

	for m := range s.rollups {
		if m < cutoffMinute {
			delete(s.rollups, m)
			prunedAny = true
		}
	}
	if len(s.rollups) > maxRollupMinutes {
		keys := make([]int64, 0, len(s.rollups))
		for k := range s.rollups {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		for i := 0; i < len(keys)-maxRollupMinutes; i++ {
			delete(s.rollups, keys[i])
			prunedAny = true
		}
	}
	if prunedAny {
		s.totalsAcc.valid = false
		s.invalidateRequestIndexLocked()
		s.bumpCacheRevisionLocked()
	}

	// A-P1-01: deep-copy every rollup bucket and all nested maps while holding s.mu.Lock()
	// before releasing the mutex and streaming JSON encoding to disk.
	var rollupsSnap []rollupSnapshotEntry
	if len(s.rollups) > 0 {
		rollupsSnap = make([]rollupSnapshotEntry, 0, len(s.rollups))
		for m, rb := range s.rollups {
			rollupsSnap = append(rollupsSnap, rollupSnapshotEntry{
				key:    strconv.FormatInt(m, 10),
				bucket: cloneRollupBucket(rb),
			})
		}
	}
	var acceptedIDs []AcceptedCallID
	if s.callDedup != nil {
		acceptedIDs = s.callDedup.Snapshot()
	}
	// Reuse scratch snapshot slices guarded by saveMu instead of allocating ~45MB per save.
	// Preserve nil when empty so persisted JSON matches encoding/json ("entries":null).
	var entriesSnap []LedgerEntry
	if s.entriesLen > 0 {
		if cap(s.saveEntriesSnap) < s.entriesLen {
			s.saveEntriesSnap = make([]LedgerEntry, s.entriesLen)
		} else {
			s.saveEntriesSnap = s.saveEntriesSnap[:s.entriesLen]
		}
		sp1, sp2 := s.entriesSlicesLocked()
		n1 := copy(s.saveEntriesSnap, sp1)
		copy(s.saveEntriesSnap[n1:], sp2)
		entriesSnap = s.saveEntriesSnap
	}
	var modelCallsSnap []ModelCallEntry
	if len(s.modelCalls) > 0 {
		if cap(s.saveModelCallsSnap) < len(s.modelCalls) {
			s.saveModelCallsSnap = make([]ModelCallEntry, len(s.modelCalls))
		} else {
			s.saveModelCallsSnap = s.saveModelCallsSnap[:len(s.modelCalls)]
		}
		copy(s.saveModelCallsSnap, s.modelCalls)
		modelCallsSnap = s.saveModelCallsSnap
	}
	var compilesSnap []CompileLedgerEntry
	if len(s.compiles) > 0 {
		if cap(s.saveCompilesSnap) < len(s.compiles) {
			s.saveCompilesSnap = make([]CompileLedgerEntry, len(s.compiles))
		} else {
			s.saveCompilesSnap = s.saveCompilesSnap[:len(s.compiles)]
		}
		copy(s.saveCompilesSnap, s.compiles)
		compilesSnap = s.saveCompilesSnap
	}
	snapSeq := s.seq
	s.mu.Unlock()

	defer func() {
		// Clear element references after streaming so evicted strings/pointers are not pinned
		// between saves, while retaining backing arrays for zero-alloc reuse on the next save.
		if len(entriesSnap) > 0 {
			clear(entriesSnap)
		}
		if len(modelCallsSnap) > 0 {
			clear(modelCallsSnap)
		}
		if len(compilesSnap) > 0 {
			clear(compilesSnap)
		}
	}()

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".babel-ledger-*")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return false, err
	}
	if s.saveBufWriter == nil {
		s.saveBufWriter = bufio.NewWriterSize(f, 64*1024)
	} else {
		s.saveBufWriter.Reset(f)
	}
	defer s.saveBufWriter.Reset(nil)
	s.saveJSONBuf, err = writePersistedLedgerStream(s.saveBufWriter, entriesSnap, modelCallsSnap, compilesSnap, rollupsSnap, acceptedIDs, s.saveJSONBuf)
	if err != nil {
		_ = f.Close()
		return false, err
	}
	if err := s.saveBufWriter.Flush(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	s.mu.Lock()
	if s.seq == snapSeq {
		s.dirty = false
		s.pendingEvents = 0
	}
	s.mu.Unlock()
	return true, nil
}

func readBoundedRegularLedgerFile(path string, maxBytes int64) ([]byte, error) {
	f, finfo, err := openRegularLedgerFileReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size := finfo.Size()
	if size > maxBytes {
		return nil, fmt.Errorf("ledger file exceeds %d byte limit: %s", maxBytes, path)
	}
	initCap := int(size) + 1
	if initCap < 512 {
		initCap = 512
	}
	buf := make([]byte, 0, initCap)
	lr := io.LimitReader(f, maxBytes+1)
	for {
		if len(buf) == cap(buf) {
			nextCap := cap(buf) * 2
			if int64(nextCap) > maxBytes+1 {
				nextCap = int(maxBytes + 1)
			}
			if nextCap <= len(buf) {
				nextCap = len(buf) + 1
			}
			next := make([]byte, len(buf), nextCap)
			copy(next, buf)
			buf = next
		}
		n, readErr := lr.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, readErr
		}
	}
	if int64(len(buf)) > maxBytes {
		return nil, fmt.Errorf("ledger file exceeds %d byte limit: %s", maxBytes, path)
	}
	return buf, nil
}

func isValidPricingSnapshotForLoad(p *PricingSnapshot) bool {
	return p.ConsumerInputUSDPer1M >= 0 &&
		p.CompilerInputUSDPer1M >= 0 &&
		p.CompilerOutputUSDPer1M >= 0 &&
		p.CacheReadDiscount >= 0
}

func isValidRollupBucketForLoad(rb *LedgerRollupBucket) bool {
	if rb.DroppedEntries < 0 || rb.DroppedModelCalls < 0 || rb.DroppedCompiles < 0 ||
		rb.ProxyRequests < 0 || rb.AdoptedRequests < 0 || rb.PassthroughRequests < 0 ||
		rb.UnmeteredRequests < 0 || rb.FailedRequests < 0 ||
		rb.TotalOrigTokens < 0 || rb.TotalSentTokens < 0 ||
		rb.AdoptedOrigTokens < 0 || rb.SavedTokens < 0 ||
		rb.CompileEvents < 0 || rb.CompileOrigTokens < 0 ||
		rb.CompileCompiledTokens < 0 || rb.CompileReducedTokens < 0 ||
		rb.DryRunRequests < 0 || rb.DryRunWouldAdopt < 0 ||
		rb.DryRunOrigTokens < 0 || rb.DryRunSavedTokens < 0 || rb.DryRunCostUSD < 0 ||
		rb.CompilerCalls < 0 || rb.ValidatorCalls < 0 ||
		rb.CompilerIn < 0 || rb.CompilerOut < 0 ||
		rb.ValidatorIn < 0 || rb.ValidatorOut < 0 ||
		rb.OrigCostUSD < 0 || rb.GrossSavedUSD < 0 ||
		rb.CompilerCostUSD < 0 || rb.ValidatorCostUSD < 0 ||
		rb.UpstreamCacheSavedUSD < 0 ||
		rb.CostBreakdown.SyncCompileUSD < 0 || rb.CostBreakdown.AsyncWarmupUSD < 0 ||
		rb.CostBreakdown.FallbackCompileUSD < 0 || rb.CostBreakdown.ValidatorUSD < 0 ||
		rb.CostBreakdown.ReaderUSD < 0 || rb.CostBreakdown.ManualWorkbenchUSD < 0 ||
		rb.CostBreakdown.DryRunUSD < 0 ||
		rb.KnownOperatingCostCalls < 0 || rb.UnknownOperatingCostCalls < 0 ||
		rb.ExactRequests < 0 || rb.EstimatedRequests < 0 ||
		rb.OrigProviderCount < 0 || rb.OrigTokenizerCount < 0 || rb.OrigHeuristicCount < 0 ||
		rb.SentProviderCount < 0 || rb.SentEstimatedCount < 0 ||
		rb.SentTokenizerCount < 0 || rb.SentHeuristicCount < 0 ||
		rb.PricingModelSnapshotCount < 0 || rb.PricingProfileEstimateCount < 0 ||
		rb.NotCompressedTotal < 0 {
		return false
	}
	for _, bc := range []BucketCounter{
		rb.ByCompressionSource.Local, rb.ByCompressionSource.LLM, rb.ByCompressionSource.Passthrough,
		rb.ByCacheStatus.CacheHit, rb.ByCacheStatus.Recompiled,
	} {
		if bc.Requests < 0 || bc.OrigTokens < 0 || bc.SavedTokens < 0 {
			return false
		}
	}
	for _, row := range rb.ByClient {
		if row.Requests < 0 || row.AdoptedRequests < 0 || row.OrigTokens < 0 || row.SavedTokens < 0 {
			return false
		}
	}
	for _, row := range rb.ByUpstreamModel {
		if row.Requests < 0 || row.AdoptedRequests < 0 || row.OrigTokens < 0 || row.SavedTokens < 0 ||
			row.GrossSavedUSD < 0 || row.CompilerCostUSD < 0 || row.ValidatorCostUSD < 0 {
			return false
		}
	}
	for _, row := range rb.ByStrategy {
		if row.Requests < 0 || row.OrigTokens < 0 || row.SavedTokens < 0 {
			return false
		}
	}
	for _, row := range rb.WhyNotCompressed {
		if row.Count < 0 || row.OrigTokens < 0 {
			return false
		}
	}
	return true
}

// Load reads a compact JSON ledger file into memory, pruning expired entries.
// Supports both ledger-v2 and legacy ledger-v1 schemas.
func (s *MemoryLedgerStore) Load(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	data, err := readBoundedRegularLedgerFile(path, maxLedgerFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var doc persistedLedgerDoc
	if len(data) >= 4096 && bytes.Contains(data[:min(len(data), 128)], []byte(`"entries":[{`)) {
		estCap := len(data) / 850
		if s.maxEntries > 0 && estCap > s.maxEntries {
			estCap = s.maxEntries
		}
		if estCap > 64 {
			doc.Entries = make([]LedgerEntry, 0, estCap)
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if doc.SchemaVersion != LedgerSchemaVersion && doc.SchemaVersion != LedgerSchemaVersionV1 {
		return fmt.Errorf("unsupported ledger schema: %s", doc.SchemaVersion)
	}
	nowUnix := time.Now().Unix()
	cutoff := nowUnix - s.retentionSeconds
	cutoffMinute := floorDiv64(cutoff, 60)
	maxFuture := nowUnix + 3600
	maxFutureMinute := floorDiv64(maxFuture, 60)

	// Filter decoded slices in-place before acquiring s.mu so Load avoids re-growing
	// undersized backing slices and minimizes mutex hold time.
	keptEntries := doc.Entries[:0]
	for i := range doc.Entries {
		e := &doc.Entries[i]
		if e.UnixTS < cutoff || e.UnixTS > maxFuture ||
			e.OriginalTokens < 0 || e.SentTokens < 0 || e.SavedTokens < 0 ||
			e.UpstreamCachedTokens < 0 ||
			e.CompilerInputTokens < 0 || e.CompilerOutputTokens < 0 ||
			e.ValidatorInputTokens < 0 || e.ValidatorOutputTokens < 0 ||
			e.OriginalCostUSD < 0 || e.GrossSavedUSD < 0 ||
			e.CompilerCostUSD < 0 || e.ValidatorCostUSD < 0 ||
			e.UpstreamCacheSavedUSD < 0 ||
			(e.PotentialGrossSavedUSD != nil && *e.PotentialGrossSavedUSD < 0) ||
			!isValidPricingSnapshotForLoad(&e.PricingSnapshot) {
			continue
		}
		keptEntries = append(keptEntries, *e)
	}
	clear(doc.Entries[len(keptEntries):])
	if len(keptEntries) == 0 {
		keptEntries = nil
	}

	keptCompiles := doc.Compiles[:0]
	for i := range doc.Compiles {
		c := &doc.Compiles[i]
		if c.UnixTS < cutoff || c.UnixTS > maxFuture ||
			c.OriginalTokens < 0 || c.CompiledTokens < 0 || c.ReducedTokens < 0 {
			continue
		}
		keptCompiles = append(keptCompiles, *c)
	}
	clear(doc.Compiles[len(keptCompiles):])
	if len(keptCompiles) == 0 {
		keptCompiles = nil
	}

	s.mu.Lock()
	s.entries = keptEntries
	s.entriesHead = 0
	s.entriesLen = len(keptEntries)
	s.rollups = make(map[int64]*LedgerRollupBucket, min(len(doc.Rollups), maxRollupMinutes))
	for rawKey, rb := range doc.Rollups {
		minute, parseErr := strconv.ParseInt(rawKey, 10, 64)
		if parseErr != nil || minute < cutoffMinute || minute > maxFutureMinute {
			continue
		}
		rbCopy := rb
		if !isValidRollupBucketForLoad(&rbCopy) {
			continue
		}
		s.rollups[minute] = &rbCopy
	}
	if s.maxEntries > 0 && s.entriesLen > s.maxEntries {
		drop := s.entriesLen - s.maxEntries
		for i := 0; i < drop; i++ {
			b := s.ensureRollupLocked(s.entries[i].UnixTS)
			rollupEntryIntoBucket(b, &s.entries[i])
		}
		copy(s.entries, s.entries[drop:])
		clear(s.entries[len(s.entries)-drop:])
		s.entries = s.entries[:len(s.entries)-drop]
		s.entriesLen = len(s.entries)
	}
	dedupCap := s.maxDedupCallIDs
	if dedupCap <= 0 {
		dedupCap = max(DefaultMaxModelCalls, s.maxModelCalls)
	}
	s.callDedup = newBoundedCallIDSet(time.Duration(s.retentionSeconds)*time.Second, dedupCap)
	keptCalls := doc.ModelCalls[:0]
	for i := range doc.ModelCalls {
		mc := &doc.ModelCalls[i]
		if mc.UnixTS < cutoff || mc.UnixTS > maxFuture ||
			mc.InputTokens < 0 || mc.OutputTokens < 0 || mc.CostUSD < 0 ||
			!isValidPricingSnapshotForLoad(&mc.Pricing) {
			continue
		}
		if mc.CallID != "" && !s.callDedup.Accept(mc.CallID, mc.UnixTS) {
			continue
		}
		keptCalls = append(keptCalls, *mc)
	}
	clear(doc.ModelCalls[len(keptCalls):])
	if len(keptCalls) == 0 {
		keptCalls = nil
	}
	s.modelCalls = keptCalls
	if s.maxModelCalls > 0 && len(s.modelCalls) > s.maxModelCalls {
		drop := len(s.modelCalls) - s.maxModelCalls
		for i := 0; i < drop; i++ {
			b := s.ensureRollupLocked(s.modelCalls[i].UnixTS)
			rollupModelCallIntoBucket(b, &s.modelCalls[i])
		}
		copy(s.modelCalls, s.modelCalls[drop:])
		clear(s.modelCalls[len(s.modelCalls)-drop:])
		s.modelCalls = s.modelCalls[:len(s.modelCalls)-drop]
	}
	// R4-P2-02: restore durable bounded CallID metadata AFTER raw modelCalls so rolled-up CallIDs survive restart.
	if len(doc.AcceptedCallIDs) > 0 {
		validAccepted := doc.AcceptedCallIDs[:0]
		for i := range doc.AcceptedCallIDs {
			ac := doc.AcceptedCallIDs[i]
			if ac.CallID == "" || ac.UnixTS < cutoff || ac.UnixTS > maxFuture {
				continue
			}
			validAccepted = append(validAccepted, ac)
		}
		s.callDedup.Seed(validAccepted, nowUnix)
	}
	s.compiles = keptCompiles
	if s.maxCompiles > 0 && len(s.compiles) > s.maxCompiles {
		drop := len(s.compiles) - s.maxCompiles
		for i := 0; i < drop; i++ {
			b := s.ensureRollupLocked(s.compiles[i].UnixTS)
			rollupCompileIntoBucket(b, &s.compiles[i])
		}
		copy(s.compiles, s.compiles[drop:])
		clear(s.compiles[len(s.compiles)-drop:])
		s.compiles = s.compiles[:len(s.compiles)-drop]
	}
	s.dirty = false
	s.pendingEvents = 0
	s.seq++
	s.totalsAcc.valid = false
	s.invalidateRequestIndexLocked()
	s.bumpCacheRevisionLocked()
	s.mu.Unlock()
	return nil
}

// SessionLedgerStore maintains bounded, O(1)-memory incremental process-lifetime KPIs for session_roi (A-P2-12).
// Unlike MemoryLedgerStore, it retains no raw event slices or per-minute rollup maps, so long-running
// processes experience constant memory usage and O(1) TotalsStructSnapshot() reads.
type SessionLedgerStore struct {
	mu               sync.RWMutex
	totals           LedgerTotals
	origProv         int64
	origTok          int64
	origHeur         int64
	sentProv         int64
	sentTok          int64
	sentHeur         int64
	modelSnapPricing int64
	profEstPricing   int64
	callDedup        *boundedCallIDSet
}

// NewSessionLedgerStore creates a constant-memory incremental process-lifetime session ledger.
func NewSessionLedgerStore() *SessionLedgerStore {
	return &SessionLedgerStore{
		callDedup: newBoundedCallIDSet(DefaultLedgerRetention, DefaultMaxModelCalls),
	}
}

func (s *SessionLedgerStore) OnCompileCompleted(_ CompileCompleted) {}

func (s *SessionLedgerStore) OnRequestCompleted(evt RequestCompleted) {
	evt.Normalize()
	_, grossSaved, compCost, valCost, cacheSaved, _ := evt.ComputeCosts()

	s.mu.Lock()
	defer s.mu.Unlock()
	if evt.PricingSnapshot.HasConsumerPricing() || grossSaved > 0 {
		s.totals.AnyConsumerPricing = true
	}
	if evt.PricingSnapshot.HasCompilerPricing() || compCost > 0 || valCost > 0 {
		s.totals.AnyCompilerPricing = true
	}
	if evt.PricingSnapshot.HasPricing() || grossSaved > 0 || compCost > 0 || valCost > 0 {
		s.totals.AnyPricing = true
	}
	if evt.Mode == "dry_run" {
		s.totals.DryRunRequests++
		return
	}
	s.totals.HasData = true
	if evt.PricingBasis == PricingBasisModelSnapshot {
		s.modelSnapPricing++
	} else if evt.PricingBasis == PricingBasisProfileEstimate {
		s.profEstPricing++
	}
	if !evt.ModelCallsAccounted {
		s.totals.CompilerIn += evt.CompilerInputTokens
		s.totals.CompilerOut += evt.CompilerOutputTokens
		s.totals.ValidatorIn += evt.ValidatorInputTokens
		s.totals.ValidatorOut += evt.ValidatorOutputTokens
		s.totals.CompilerCostUSD += compCost
		s.totals.ValidatorCostUSD += valCost
		s.totals.CostBreakdown.SyncCompileUSD += compCost
		s.totals.CostBreakdown.ValidatorUSD += valCost
		if knownLeg, unknownLeg := legacyEntryOperatingCallCounts(
			evt.ModelCallsAccounted, evt.Mode,
			evt.CompilerInputTokens, evt.CompilerOutputTokens,
			evt.ValidatorInputTokens, evt.ValidatorOutputTokens,
			evt.PricingSnapshot, compCost, valCost,
		); knownLeg > 0 || unknownLeg > 0 {
			s.totals.KnownOperatingCostCalls += knownLeg
			s.totals.UnknownOperatingCostCalls += unknownLeg
			if unknownLeg > 0 {
				s.totals.AnyUnknownCompilerPricing = true
			}
		}
	}
	if !evt.UpstreamOK {
		s.totals.FailedRequests++
		return
	}
	if evt.Unmetered || (evt.OriginalTokens <= 0 && (evt.Outcome == "bypass" || evt.Outcome == "oversize")) {
		s.totals.UnmeteredRequests++
		return
	}
	s.totals.ProxyRequests++
	s.totals.FullOrigTokens += evt.OriginalTokens
	s.totals.FullSentTokens += evt.SentTokens
	if evt.SavedTokens > 0 {
		s.totals.AdoptedRequests++
		s.totals.AdoptedOrigTokens += evt.OriginalTokens
		s.totals.AdoptedSavedTokens += evt.SavedTokens
	} else {
		s.totals.PassthroughRequests++
	}
	s.totals.GrossSavedUSD += grossSaved
	s.totals.UpstreamCacheSavedUSD += cacheSaved
	if evt.ExactMetering {
		s.totals.ExactCount++
	} else {
		s.totals.EstimatedCount++
	}
	switch evt.MeteringQuality.Original {
	case "provider":
		s.origProv++
	case "tokenizer":
		s.origTok++
	case "heuristic":
		s.origHeur++
	}
	switch evt.MeteringQuality.Sent {
	case "provider":
		s.sentProv++
	case "tokenizer":
		s.sentTok++
	case "heuristic":
		s.sentHeur++
	}
}

func (s *SessionLedgerStore) OnModelCallCompleted(evt ModelCallCompleted) {
	evt.Normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.callDedup == nil {
		s.callDedup = newBoundedCallIDSet(DefaultLedgerRetention, DefaultMaxModelCalls)
	}
	if evt.CallID != "" && !s.callDedup.Accept(evt.CallID, evt.Timestamp.Unix()) {
		return
	}
	callPriced := isModelCallPricingKnown(evt.Pricing, evt.PricingBasis, evt.CostUSD)
	if callPriced {
		s.totals.AnyPricing = true
		s.totals.AnyCompilerPricing = true
		if evt.Purpose.IsLiveOperatingCost() {
			s.totals.KnownOperatingCostCalls++
		}
	} else if evt.Purpose.IsLiveOperatingCost() {
		s.totals.AnyUnknownCompilerPricing = true
		s.totals.UnknownOperatingCostCalls++
	}
	if evt.PricingBasis == PricingBasisModelSnapshot {
		s.modelSnapPricing++
	} else if evt.PricingBasis == PricingBasisProfileEstimate {
		s.profEstPricing++
	}
	compDelta, valDelta, _ := applyModelCallCost(&s.totals.CostBreakdown, evt.Purpose, evt.CostUSD)
	s.totals.CompilerCostUSD += compDelta
	s.totals.ValidatorCostUSD += valDelta
	if evt.Purpose.IsLiveOperatingCost() {
		s.totals.HasData = true
		if evt.Purpose == PurposeValidator || evt.Purpose == PurposeReader {
			s.totals.ValidatorCalls++
			s.totals.ValidatorIn += evt.InputTokens
			s.totals.ValidatorOut += evt.OutputTokens
		} else {
			s.totals.CompilerCalls++
			s.totals.CompilerIn += evt.InputTokens
			s.totals.CompilerOut += evt.OutputTokens
		}
	}
}

func (s *SessionLedgerStore) TotalsStructSnapshot() LedgerTotals {
	s.mu.RLock()
	out := s.totals
	out.MeteringQuality, out.PricingBasis = aggregateMeteringQuality(
		s.origProv, s.origTok, s.origHeur,
		s.sentProv, s.sentTok, s.sentHeur,
		s.modelSnapPricing, s.profEstPricing,
	)
	if (out.UnknownOperatingCostCalls > 0 || out.AnyUnknownCompilerPricing) && (out.AnyPricing || out.AnyConsumerPricing || out.AnyCompilerPricing) {
		out.PricingBasis = PricingBasisPartialUnknown
		out.MeteringQuality.Pricing = PricingBasisPartialUnknown
	}
	s.mu.RUnlock()
	return out
}

func (s *SessionLedgerStore) Reset() error {
	s.mu.Lock()
	s.totals = LedgerTotals{}
	s.origProv = 0
	s.origTok = 0
	s.origHeur = 0
	s.sentProv = 0
	s.sentTok = 0
	s.sentHeur = 0
	s.modelSnapPricing = 0
	s.profEstPricing = 0
	if s.callDedup != nil {
		s.callDedup.Reset()
	}
	s.mu.Unlock()
	return nil
}
