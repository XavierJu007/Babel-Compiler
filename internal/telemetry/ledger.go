package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	LedgerSchemaVersion      = "ledger-v1"
	DefaultLedgerRetention   = 7*24*time.Hour + time.Hour
	DefaultMaxLedgerEntries  = 100000
	DefaultMaxCompileEntries = 20000
)

// LedgerEntry is a single immutable cost-accounting record with request-time pricing snapshot.
type LedgerEntry struct {
	RequestID                   string          `json:"request_id"`
	UnixTS                      int64           `json:"unix_ts"`
	Protocol                    string          `json:"protocol"`
	ClientName                  string          `json:"client_name"`
	Profile                     string          `json:"profile,omitempty"`
	UpstreamModel               string          `json:"upstream_model"`
	Outcome                     string          `json:"outcome"`
	Mode                        string          `json:"mode"` // live | dry_run
	Strategy                    string          `json:"strategy"`
	CompressionSource           string          `json:"compression_source"` // local | llm | passthrough
	CacheHit                    bool            `json:"cache_hit,omitempty"`
	UpstreamOK                  bool            `json:"upstream_ok"`
	ReasonCode                  ReasonCode      `json:"reason_code"`
	ReasonLabel                 string          `json:"reason_label"`
	OriginalTokens              int64           `json:"original_tokens"`
	SentTokens                  int64           `json:"sent_tokens"`
	SavedTokens                 int64           `json:"saved_tokens"`
	UpstreamCachedTokens        int64           `json:"upstream_cached_tokens,omitempty"`
	CompilerInputTokens         int64           `json:"compiler_input_tokens,omitempty"`
	CompilerOutputTokens        int64           `json:"compiler_output_tokens,omitempty"`
	ValidatorInputTokens        int64           `json:"validator_input_tokens,omitempty"`
	ValidatorOutputTokens       int64           `json:"validator_output_tokens,omitempty"`
	ExactMetering               bool            `json:"exact_metering"`
	PricingSnapshot             PricingSnapshot `json:"pricing_snapshot"`
	OriginalCostUSD             float64         `json:"original_cost_usd"`
	GrossSavedUSD               float64         `json:"gross_saved_usd"`
	CompilerCostUSD             float64         `json:"compiler_cost_usd"`
	ValidatorCostUSD            float64         `json:"validator_cost_usd"`
	UpstreamCacheSavedUSD       float64         `json:"upstream_cache_saved_usd"`
	NetSavedUSD                 float64         `json:"net_saved_usd"`
}

// CompileLedgerEntry stores manual workbench runs separately from proxy traffic.
type CompileLedgerEntry struct {
	UnixTS         int64 `json:"unix_ts"`
	OriginalTokens int64 `json:"original_tokens"`
	CompiledTokens int64 `json:"compiled_tokens"`
	ReducedTokens  int64 `json:"reduced_tokens"`
	ExactMetering  bool  `json:"exact_metering,omitempty"`
}

// ProxyActualMetrics represents strictly realized proxy savings across ALL completed requests.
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

// NetSavingsMetrics is the USD cost waterfall built strictly from request-time pricing snapshots.
type NetSavingsMetrics struct {
	OriginalEstimatedCostUSD float64 `json:"original_estimated_cost_usd"`
	ProxyGrossSavedUSD       float64 `json:"proxy_gross_saved_usd"`
	CompilerCostUSD          float64 `json:"compiler_cost_usd"`
	ValidatorCostUSD         float64 `json:"validator_cost_usd"`
	NetSavedUSD              float64 `json:"net_saved_usd"`
	NetCostReductionPct      float64 `json:"net_cost_reduction_pct"`
	CompilerCostRatioPct     float64 `json:"compiler_cost_ratio_pct"`
	UpstreamCacheSavedUSD    float64 `json:"upstream_cache_saved_usd"`
	MeteringPrecision        string  `json:"metering_precision"` // exact | estimated | mixed
	PricingSnapshotApplied   bool    `json:"pricing_snapshot_applied"`
	PricingConfigured        bool    `json:"pricing_configured"`
	Currency                 string  `json:"currency"`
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

// MeteringBreakdown counts exact vs estimated requests.
type MeteringBreakdown struct {
	ExactRequests     int64 `json:"exact_requests"`
	EstimatedRequests int64 `json:"estimated_requests"`
}

// LedgerBreakdowns contains all Insights cost/token slices.
type LedgerBreakdowns struct {
	ByClient            []ClientBreakdownRow       `json:"by_client"`
	ByUpstreamModel     []ModelBreakdownRow        `json:"by_upstream_model"`
	ByStrategy          []StrategyBreakdownRow     `json:"by_strategy"`
	ByCompressionSource CompressionSourceBreakdown `json:"by_compression_source"`
	ByCacheStatus       CacheStatusBreakdown       `json:"by_cache_status"`
	ByMetering          MeteringBreakdown          `json:"by_metering"`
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

// LedgerReport aggregates the 4 independent metrics, time series, breakdowns, and reason distribution.
type LedgerReport struct {
	Range             string                   `json:"range"`
	StepSeconds       int64                    `json:"step_seconds"`
	Start             int64                    `json:"start"`
	End               int64                    `json:"end"`
	Points            []SeriesPoint            `json:"points"`
	ProxyActual       ProxyActualMetrics       `json:"proxy_actual"`
	CompilerWorkbench CompilerWorkbenchMetrics `json:"compiler_workbench"`
	DryRunPotential   DryRunPotentialMetrics   `json:"dry_run_potential"`
	NetSavings        NetSavingsMetrics        `json:"net_savings"`
	Breakdowns        LedgerBreakdowns         `json:"breakdowns"`
	WhyNotCompressed  []ReasonDistributionRow  `json:"why_not_compressed"`
	RecentEntries     []LedgerEntry            `json:"recent_entries,omitempty"`
}

type persistedLedgerDoc struct {
	SchemaVersion string               `json:"schema_version"`
	Entries       []LedgerEntry        `json:"entries"`
	Compiles      []CompileLedgerEntry `json:"compiles,omitempty"`
}

// MemoryLedgerStore is the default zero-daemon in-memory + compact JSON LedgerStore.
type MemoryLedgerStore struct {
	mu               sync.RWMutex
	entries          []LedgerEntry
	compiles         []CompileLedgerEntry
	maxEntries       int
	maxCompiles      int
	retentionSeconds int64
	dirty            bool
	seq              uint64
}

// NewMemoryLedgerStore creates a bounded ledger store with default retention (7d + 1h).
func NewMemoryLedgerStore(maxEntries int) *MemoryLedgerStore {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxLedgerEntries
	}
	return &MemoryLedgerStore{
		entries:          make([]LedgerEntry, 0, min(maxEntries, 1024)),
		compiles:         make([]CompileLedgerEntry, 0, 128),
		maxEntries:       maxEntries,
		maxCompiles:      DefaultMaxCompileEntries,
		retentionSeconds: int64(DefaultLedgerRetention / time.Second),
	}
}

func (s *MemoryLedgerStore) OnRequestCompleted(evt RequestCompleted) {
	_ = s.AppendRequest(evt)
}

func (s *MemoryLedgerStore) OnCompileCompleted(evt CompileCompleted) {
	_ = s.AppendCompile(evt)
}

func (s *MemoryLedgerStore) AppendRequest(evt RequestCompleted) error {
	evt.Normalize()
	origCost, grossSaved, compCost, valCost, cacheSaved, netSaved := evt.ComputeCosts()
	entry := LedgerEntry{
		RequestID:             evt.RequestID,
		UnixTS:                evt.Timestamp.Unix(),
		Protocol:              strings.ToLower(strings.TrimSpace(evt.Protocol)),
		ClientName:            evt.ClientName,
		Profile:               evt.Profile,
		UpstreamModel:         evt.UpstreamModel,
		Outcome:               evt.Outcome,
		Mode:                  evt.Mode,
		Strategy:              evt.Strategy,
		CompressionSource:     evt.CompressionSource,
		CacheHit:              evt.CacheHit,
		UpstreamOK:            evt.UpstreamOK,
		ReasonCode:            evt.ReasonCode,
		ReasonLabel:           evt.ReasonLabel,
		OriginalTokens:        evt.OriginalTokens,
		SentTokens:            evt.SentTokens,
		SavedTokens:           evt.SavedTokens,
		UpstreamCachedTokens:  evt.UpstreamCachedTokens,
		CompilerInputTokens:   evt.CompilerInputTokens,
		CompilerOutputTokens:  evt.CompilerOutputTokens,
		ValidatorInputTokens:  evt.ValidatorInputTokens,
		ValidatorOutputTokens: evt.ValidatorOutputTokens,
		ExactMetering:         evt.ExactMetering,
		PricingSnapshot:       evt.PricingSnapshot,
		OriginalCostUSD:       origCost,
		GrossSavedUSD:         grossSaved,
		CompilerCostUSD:       compCost,
		ValidatorCostUSD:      valCost,
		UpstreamCacheSavedUSD: cacheSaved,
		NetSavedUSD:           netSaved,
	}

	s.mu.Lock()
	s.entries = append(s.entries, entry)
	if s.maxEntries > 0 && len(s.entries) > s.maxEntries {
		// Drop oldest 10% in one shift to amortize slice compaction to O(1).
		drop := len(s.entries) - s.maxEntries
		if extra := s.maxEntries / 10; extra > drop && len(s.entries)-extra > 0 {
			drop = extra
		}
		copy(s.entries, s.entries[drop:])
		s.entries = s.entries[:len(s.entries)-drop]
	}
	s.dirty = true
	s.seq++
	s.mu.Unlock()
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
		copy(s.compiles, s.compiles[drop:])
		s.compiles = s.compiles[:len(s.compiles)-drop]
	}
	s.dirty = true
	s.seq++
	s.mu.Unlock()
	return nil
}

func (s *MemoryLedgerStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

func (s *MemoryLedgerStore) Reset() error {
	s.mu.Lock()
	s.entries = s.entries[:0]
	s.compiles = s.compiles[:0]
	s.dirty = false
	s.seq++
	s.mu.Unlock()
	return nil
}

// QueryRecent returns up to limit most recent ledger entries (newest first).
func (s *MemoryLedgerStore) QueryRecent(limit int) []LedgerEntry {
	if limit <= 0 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.entries)
	if n == 0 {
		return []LedgerEntry{}
	}
	if limit > n {
		limit = n
	}
	out := make([]LedgerEntry, limit)
	for i := 0; i < limit; i++ {
		out[i] = s.entries[n-1-i]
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

// QueryReport aggregates the full 4-metric truth, breakdowns, time series, and why-not-compressed distribution.
func (s *MemoryLedgerStore) QueryReport(rangeKey string, now time.Time) (LedgerReport, error) {
	if rangeKey == "" {
		rangeKey = "24h"
	}
	stepSec, count, start, end, err := ResolveRangeWindow(rangeKey, now)
	if err != nil {
		return LedgerReport{}, err
	}

	report := LedgerReport{
		Range:       rangeKey,
		StepSeconds: stepSec,
		Start:       start,
		End:         end,
		Points:      make([]SeriesPoint, count),
		NetSavings: NetSavingsMetrics{
			Currency:               "USD",
			MeteringPrecision:      "estimated",
			PricingSnapshotApplied: true,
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
		rawOrigCostUSD   float64
		rawGrossSavedUSD float64
		rawCompilerUSD   float64
		rawValidatorUSD  float64
		rawCacheSavedUSD float64
		rawDryRunCompUSD float64
		anyPricing       bool
		notCompressedTot int64
	)

	s.mu.RLock()
	for i := range s.entries {
		e := &s.entries[i]
		if e.UnixTS < start || e.UnixTS >= end {
			continue
		}
		idx := int((e.UnixTS - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		pt := &report.Points[idx]

		if e.PricingSnapshot.HasPricing() {
			anyPricing = true
		}

		// Dry-Run requests are accounted strictly in DryRunPotential, NEVER in ProxyActual.
		if e.Mode == "dry_run" {
			report.DryRunPotential.Requests++
			report.DryRunPotential.OrigTokens += e.OriginalTokens
			rawDryRunCompUSD += e.CompilerCostUSD + e.ValidatorCostUSD
			pt.DryRunOrig += e.OriginalTokens
			if e.SavedTokens > 0 {
				report.DryRunPotential.WouldAdoptRequests++
				report.DryRunPotential.PotentialSavedTokens += e.SavedTokens
				pt.DryRunSaved += e.SavedTokens
			}
			continue
		}

		// Failed upstream requests NEVER enter realized proxy savings, but still record
		// overhead cost and appear in WhyNotCompressed if applicable.
		if !e.UpstreamOK {
			rawCompilerUSD += e.CompilerCostUSD
			rawValidatorUSD += e.ValidatorCostUSD
			pt.CompilerCostUSD += e.CompilerCostUSD
			pt.ValidatorCostUSD += e.ValidatorCostUSD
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
			continue
		}

		// Succeeded live proxy request (including zero-saving passthrough!).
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
		rawCompilerUSD += e.CompilerCostUSD
		rawValidatorUSD += e.ValidatorCostUSD
		rawCacheSavedUSD += e.UpstreamCacheSavedUSD
		pt.GrossSavedUSD += e.GrossSavedUSD
		pt.CompilerCostUSD += e.CompilerCostUSD
		pt.ValidatorCostUSD += e.ValidatorCostUSD
		pt.NetSavedUSD += e.NetSavedUSD

		if e.ExactMetering {
			report.Breakdowns.ByMetering.ExactRequests++
		} else {
			report.Breakdowns.ByMetering.EstimatedRequests++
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
		cRow.NetSavedUSD += e.NetSavedUSD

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
		mRow.CompilerCostUSD += e.CompilerCostUSD
		mRow.ValidatorCostUSD += e.ValidatorCostUSD
		mRow.NetSavedUSD += e.NetSavedUSD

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

		// ByCacheStatus (only meaningful when compression was attempted or adopted)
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

	// Manual compiler workbench events (strictly isolated from ProxyActual).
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

	// Finalize ratios and rounding.
	for i := range report.Points {
		report.Points[i].GrossSavedUSD = RoundUSD(report.Points[i].GrossSavedUSD)
		report.Points[i].CompilerCostUSD = RoundUSD(report.Points[i].CompilerCostUSD)
		report.Points[i].ValidatorCostUSD = RoundUSD(report.Points[i].ValidatorCostUSD)
		report.Points[i].NetSavedUSD = RoundUSD(report.Points[i].NetSavedUSD)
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

	rawNetUSD := rawGrossSavedUSD - rawCompilerUSD - rawValidatorUSD
	report.NetSavings.PricingConfigured = anyPricing
	report.NetSavings.OriginalEstimatedCostUSD = RoundUSD(rawOrigCostUSD)
	report.NetSavings.ProxyGrossSavedUSD = RoundUSD(rawGrossSavedUSD)
	report.NetSavings.CompilerCostUSD = RoundUSD(rawCompilerUSD)
	report.NetSavings.ValidatorCostUSD = RoundUSD(rawValidatorUSD)
	report.NetSavings.UpstreamCacheSavedUSD = RoundUSD(rawCacheSavedUSD)
	report.NetSavings.NetSavedUSD = RoundUSD(rawNetUSD)
	if rawOrigCostUSD > 0 {
		report.NetSavings.NetCostReductionPct = RoundPct(rawNetUSD / rawOrigCostUSD * 100)
	}
	if rawGrossSavedUSD > 0 {
		report.NetSavings.CompilerCostRatioPct = RoundPct((rawCompilerUSD + rawValidatorUSD) / rawGrossSavedUSD * 100)
	}
	switch {
	case report.Breakdowns.ByMetering.ExactRequests > 0 && report.Breakdowns.ByMetering.EstimatedRequests == 0:
		report.NetSavings.MeteringPrecision = "exact"
	case report.Breakdowns.ByMetering.ExactRequests > 0 && report.Breakdowns.ByMetering.EstimatedRequests > 0:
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

	for _, row := range modelMap {
		if row.OrigTokens > 0 {
			row.SavingsRatePct = RoundPct(float64(row.SavedTokens) / float64(row.OrigTokens) * 100)
		}
		row.GrossSavedUSD = RoundUSD(row.GrossSavedUSD)
		row.CompilerCostUSD = RoundUSD(row.CompilerCostUSD)
		row.ValidatorCostUSD = RoundUSD(row.ValidatorCostUSD)
		row.NetSavedUSD = RoundUSD(row.NetSavedUSD)
		report.Breakdowns.ByUpstreamModel = append(report.Breakdowns.ByUpstreamModel, *row)
	}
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

	return report, nil
}

// TotalsSnapshot returns all-time in-memory ledger totals (for /healthz and /api/logs ROI fields).
func (s *MemoryLedgerStore) TotalsSnapshot() (
	fullOrigTokens, fullSentTokens, adoptedOrigTokens, adoptedSavedTokens int64,
	proxyRequests, passthroughRequests int64,
	compilerIn, compilerOut, validatorIn, validatorOut int64,
	grossSavedUSD, compilerCostUSD, validatorCostUSD, cacheSavedUSD float64,
	exactCount, estimatedCount int64,
	anyPricing bool,
) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.entries {
		e := &s.entries[i]
		if e.PricingSnapshot.HasPricing() {
			anyPricing = true
		}
		if e.Mode == "dry_run" {
			continue
		}
		compilerIn += e.CompilerInputTokens
		compilerOut += e.CompilerOutputTokens
		validatorIn += e.ValidatorInputTokens
		validatorOut += e.ValidatorOutputTokens
		compilerCostUSD += e.CompilerCostUSD
		validatorCostUSD += e.ValidatorCostUSD
		if !e.UpstreamOK {
			continue
		}
		proxyRequests++
		fullOrigTokens += e.OriginalTokens
		fullSentTokens += e.SentTokens
		if e.SavedTokens > 0 {
			adoptedOrigTokens += e.OriginalTokens
			adoptedSavedTokens += e.SavedTokens
		} else {
			passthroughRequests++
		}
		grossSavedUSD += e.GrossSavedUSD
		cacheSavedUSD += e.UpstreamCacheSavedUSD
		if e.ExactMetering {
			exactCount++
		} else {
			estimatedCount++
		}
	}
	return
}

// Save atomically persists the compact JSON ledger file.
func (s *MemoryLedgerStore) Save(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	cutoff := time.Now().Unix() - s.retentionSeconds

	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	pruned := make([]LedgerEntry, 0, len(s.entries))
	for _, e := range s.entries {
		if e.UnixTS >= cutoff {
			pruned = append(pruned, e)
		}
	}
	s.entries = pruned
	prunedCompiles := make([]CompileLedgerEntry, 0, len(s.compiles))
	for _, c := range s.compiles {
		if c.UnixTS >= cutoff {
			prunedCompiles = append(prunedCompiles, c)
		}
	}
	s.compiles = prunedCompiles
	doc := persistedLedgerDoc{
		SchemaVersion: LedgerSchemaVersion,
		Entries:       append([]LedgerEntry(nil), s.entries...),
		Compiles:      append([]CompileLedgerEntry(nil), s.compiles...),
	}
	snapSeq := s.seq
	s.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-ledger-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	s.mu.Lock()
	if s.seq == snapSeq {
		s.dirty = false
	}
	s.mu.Unlock()
	return nil
}

// Load reads a compact JSON ledger file into memory, pruning expired entries.
func (s *MemoryLedgerStore) Load(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var doc persistedLedgerDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if doc.SchemaVersion != LedgerSchemaVersion {
		return fmt.Errorf("unsupported ledger schema: %s", doc.SchemaVersion)
	}
	nowUnix := time.Now().Unix()
	cutoff := nowUnix - s.retentionSeconds
	maxFuture := nowUnix + 3600

	s.mu.Lock()
	s.entries = s.entries[:0]
	for _, e := range doc.Entries {
		if e.UnixTS < cutoff || e.UnixTS > maxFuture || e.OriginalTokens < 0 || e.SavedTokens < 0 {
			continue
		}
		s.entries = append(s.entries, e)
	}
	if s.maxEntries > 0 && len(s.entries) > s.maxEntries {
		s.entries = s.entries[len(s.entries)-s.maxEntries:]
	}
	s.compiles = s.compiles[:0]
	for _, c := range doc.Compiles {
		if c.UnixTS < cutoff || c.UnixTS > maxFuture || c.OriginalTokens < 0 || c.ReducedTokens < 0 {
			continue
		}
		s.compiles = append(s.compiles, c)
	}
	s.dirty = false
	s.seq++
	s.mu.Unlock()
	return nil
}
