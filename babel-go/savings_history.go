package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	savingsSchemaVersion    = "savings-v2"
	savingsSchemaVersionV1  = "savings-v1"
	savingsRetention        = 7*24*time.Hour + time.Hour
	savingsRetentionMinutes = int64(savingsRetention / time.Minute)
	maxSavingsBuckets       = 10240
	savingsHistoryNote      = "代理实际节省仅统计已采用且上游成功完成的请求，全量节省率分母包含所有零节省透传请求；编译台文本缩减与 Dry-Run 潜在节省独立计量，互不混算；净成本节省按请求发生时的价格快照扣减编译与校验开销。"
)

type savingsBucket struct {
	ProxyOrig             int64   `json:"proxy_orig"`
	ProxyAdoptedOrig      int64   `json:"proxy_adopted_orig,omitempty"`
	ProxySaved            int64   `json:"proxy_saved"`
	ProxyEvents           int64   `json:"proxy_events"`
	ProxyAdoptedEvents    int64   `json:"proxy_adopted_events,omitempty"`
	ProxyPassthroughEvents int64  `json:"proxy_passthrough_events,omitempty"`
	CompileOrig           int64   `json:"compile_orig"`
	CompileSaved          int64   `json:"compile_saved"`
	CompileEvents         int64   `json:"compile_events"`
	DryRunOrig            int64   `json:"dry_run_orig"`
	DryRunSaved           int64   `json:"dry_run_saved"`
	DryRunEvents          int64   `json:"dry_run_events"`
	GrossSavedUSD         float64 `json:"gross_saved_usd,omitempty"`
	CompilerCostUSD       float64 `json:"compiler_cost_usd,omitempty"`
	ValidatorCostUSD      float64 `json:"validator_cost_usd,omitempty"`
	NetSavedUSD           float64 `json:"net_saved_usd,omitempty"`
	LegacyV1              bool    `json:"legacy_v1,omitempty"`
}

type savingsStore struct {
	mu               sync.Mutex
	buckets          map[int64]*savingsBucket // key = unix minute (floorDiv(t.Unix(), 60))
	dirty            bool
	pendingEvents    int
	containsLegacyV1 bool
	seq              uint64
	atomicRev        atomic.Uint64
	maxMinute        int64
	lastPruneMinute  int64
}

func (s *savingsStore) bumpRevisionLocked() {
	s.seq++
	s.atomicRev.Add(1)
}

func (s *savingsStore) revision() uint64 {
	return s.atomicRev.Load()
}

type savingsPoint struct {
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

type savingsSeries struct {
	Range       string         `json:"range"`
	StepSeconds int64          `json:"step_seconds"`
	Start       int64          `json:"start"`
	End         int64          `json:"end"`
	Points      []savingsPoint `json:"points"`
	Totals      struct {
		OrigTokens             int64   `json:"orig_tokens"`
		SavedTokens            int64   `json:"saved_tokens"`
		RatioPct               float64 `json:"ratio_pct"`
		HitOnlyRatioPct        float64 `json:"hit_only_ratio_pct"`
		ProxyOrig              int64   `json:"proxy_orig"`
		ProxyAdoptedOrig       int64   `json:"proxy_adopted_orig"`
		ProxySaved             int64   `json:"proxy_saved"`
		ProxyEvents            int64   `json:"proxy_events"`
		ProxyAdoptedEvents     int64   `json:"proxy_adopted_events"`
		ProxyPassthroughEvents int64   `json:"proxy_passthrough_events"`
		CompileOrig            int64   `json:"compile_orig"`
		CompileSaved           int64   `json:"compile_saved"`
		CompileEvents          int64   `json:"compile_events"`
		DryRunOrig             int64   `json:"dry_run_orig"`
		DryRunSaved            int64   `json:"dry_run_saved"`
		Events                 int64   `json:"events"`
	} `json:"totals"`
	ProxyActual       telemetry.ProxyActualMetrics       `json:"proxy_actual"`
	CompilerWorkbench telemetry.CompilerWorkbenchMetrics `json:"compiler_workbench"`
	DryRunPotential   telemetry.DryRunPotentialMetrics   `json:"dry_run_potential"`
	NetSavings        telemetry.NetSavingsMetrics        `json:"net_savings"`
	Coverage          telemetry.LedgerCoverage           `json:"coverage"`
	Breakdowns        telemetry.LedgerBreakdowns         `json:"breakdowns"`
	WhyNotCompressed  []telemetry.ReasonDistributionRow  `json:"why_not_compressed"`
	Note              string                             `json:"note"`
}

type persistedSavingsFile struct {
	SchemaVersion string                   `json:"schema_version"`
	Buckets       map[string]savingsBucket `json:"buckets"`
}

var (
	savingsHistory        = &savingsStore{buckets: map[int64]*savingsBucket{}}
	savingsPersistEnabled atomic.Bool
	savingsPersistMu      sync.Mutex
	savingsFlusherMu      sync.Mutex
	savingsFlusherStop    chan struct{}
	savingsFlusherDone    chan struct{}
)

func recordSavingsEvent(source string, orig, saved int, at time.Time) {
	savingsHistory.record(source, orig, saved, at)
}

func recordCompileSavings(out CompileResp) {
	if out.Stats.OriginalTokens <= 0 {
		return
	}
	if out.Validation.Status == "failed" || out.Validation.Status == "error" {
		return
	}
	reduced := 0
	if out.Stats.CompiledTokens > 0 && out.Stats.CompiledTokens < out.Stats.OriginalTokens {
		reduced = out.Stats.OriginalTokens - out.Stats.CompiledTokens
	}
	telemetryBus.EmitCompileCompleted(telemetry.CompileCompleted{
		Timestamp:      time.Now(),
		OriginalTokens: int64(out.Stats.OriginalTokens),
		CompiledTokens: int64(out.Stats.CompiledTokens),
		ReducedTokens:  int64(reduced),
		ExactMetering:  out.Stats.MeasurementKind == "exact",
		CacheHit:       out.CacheHit,
		LatencyMs:      out.ElapsedMs,
	})
}

func floorDiv(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

func validSavingsBucket(b savingsBucket) bool {
	if b.ProxyOrig < 0 || b.ProxyAdoptedOrig < 0 || b.ProxySaved < 0 || b.ProxyEvents < 0 ||
		b.ProxyAdoptedEvents < 0 || b.ProxyPassthroughEvents < 0 ||
		b.CompileOrig < 0 || b.CompileSaved < 0 || b.CompileEvents < 0 ||
		b.DryRunOrig < 0 || b.DryRunSaved < 0 || b.DryRunEvents < 0 {
		return false
	}
	return b != (savingsBucket{})
}

func (s *savingsStore) pruneLocked(cutoffMinute int64) {
	for k := range s.buckets {
		if k < cutoffMinute {
			delete(s.buckets, k)
		}
	}
	if len(s.buckets) > maxSavingsBuckets {
		keys := make([]int64, 0, len(s.buckets))
		for k := range s.buckets {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		excess := len(keys) - maxSavingsBuckets
		for i := 0; i < excess; i++ {
			delete(s.buckets, keys[i])
		}
	}
	hasLegacy := false
	for _, b := range s.buckets {
		if b != nil && b.LegacyV1 {
			hasLegacy = true
			break
		}
	}
	s.containsLegacyV1 = hasLegacy
}

func (s *savingsStore) ensureBucketLocked(minute int64) *savingsBucket {
	if s.buckets == nil {
		s.buckets = make(map[int64]*savingsBucket)
	}
	if len(s.buckets) == 0 || minute > s.maxMinute {
		s.maxMinute = minute
	}
	cutoffMinute := s.maxMinute - savingsRetentionMinutes
	if minute < cutoffMinute {
		return nil
	}
	b := s.buckets[minute]
	if b == nil {
		b = &savingsBucket{}
		s.buckets[minute] = b
	}
	if s.maxMinute > s.lastPruneMinute || len(s.buckets) > maxSavingsBuckets {
		s.pruneLocked(cutoffMinute)
		s.lastPruneMinute = s.maxMinute
	}
	return b
}

// record retains zero-saving/passthrough proxy traffic (orig > 0, saved == 0)
// so full-traffic savings rates never hide uncompressed traffic.
func (s *savingsStore) record(source string, orig, saved int, at time.Time) {
	if orig <= 0 || saved < 0 {
		return
	}
	if saved > orig {
		saved = orig
	}
	if source != "proxy" && source != "compile" && source != "dry_run" {
		return
	}
	// Manual compile workbench only records meaningful text reductions; proxy and dry-run record ALL observed requests.
	if source == "compile" && saved <= 0 {
		return
	}
	minute := floorDiv(at.Unix(), 60)

	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.ensureBucketLocked(minute)
	if b == nil {
		return
	}
	switch source {
	case "proxy":
		b.ProxyOrig += int64(orig)
		b.ProxyEvents++
		if saved > 0 {
			b.ProxyAdoptedOrig += int64(orig)
			b.ProxySaved += int64(saved)
			b.ProxyAdoptedEvents++
		} else {
			b.ProxyPassthroughEvents++
		}
	case "compile":
		b.CompileOrig += int64(orig)
		b.CompileSaved += int64(saved)
		b.CompileEvents++
	case "dry_run":
		b.DryRunOrig += int64(orig)
		b.DryRunSaved += int64(saved)
		b.DryRunEvents++
	}
	s.bumpRevisionLocked()
	s.dirty = true
	s.pendingEvents++
}

// recordCompletedRequest ingests a normalized RequestCompleted event into the minute buckets.
func (s *savingsStore) recordCompletedRequest(evt telemetry.RequestCompleted) {
	evt.Normalize()
	if evt.OriginalTokens <= 0 && evt.CompilerInputTokens == 0 && evt.ValidatorInputTokens == 0 {
		return
	}
	minute := floorDiv(evt.Timestamp.Unix(), 60)
	_, grossUSD, compUSD, valUSD, _, netUSD := evt.ComputeCosts()
	if evt.ModelCallsAccounted {
		// ModelCallCompleted events book compiler/validator costs independently in recordCompletedModelCall.
		compUSD = 0
		valUSD = 0
		netUSD = grossUSD
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.ensureBucketLocked(minute)
	if b == nil {
		return
	}
	if evt.Mode == "dry_run" {
		b.DryRunOrig += evt.OriginalTokens
		b.DryRunSaved += evt.SavedTokens
		b.DryRunEvents++
		s.bumpRevisionLocked()
		s.dirty = true
		s.pendingEvents++
		return
	}
	if !evt.UpstreamOK {
		// Upstream failures never book realized savings, only overhead cost if incurred.
		b.CompilerCostUSD += compUSD
		b.ValidatorCostUSD += valUSD
		b.NetSavedUSD -= compUSD + valUSD
		s.bumpRevisionLocked()
		s.dirty = true
		s.pendingEvents++
		return
	}
	b.ProxyOrig += evt.OriginalTokens
	b.ProxyEvents++
	if evt.SavedTokens > 0 {
		b.ProxyAdoptedOrig += evt.OriginalTokens
		b.ProxySaved += evt.SavedTokens
		b.ProxyAdoptedEvents++
	} else {
		b.ProxyPassthroughEvents++
	}
	b.GrossSavedUSD += grossUSD
	b.CompilerCostUSD += compUSD
	b.ValidatorCostUSD += valUSD
	b.NetSavedUSD += netUSD
	s.bumpRevisionLocked()
	s.dirty = true
	s.pendingEvents++
}

func (s *savingsStore) recordCompletedModelCall(evt telemetry.ModelCallCompleted) {
	evt.Normalize()
	if !evt.Purpose.IsLiveOperatingCost() || evt.CostUSD <= 0 {
		return
	}
	minute := floorDiv(evt.Timestamp.Unix(), 60)
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.ensureBucketLocked(minute)
	if b == nil {
		return
	}
	if evt.Purpose == telemetry.PurposeValidator || evt.Purpose == telemetry.PurposeReader {
		b.ValidatorCostUSD += evt.CostUSD
	} else {
		b.CompilerCostUSD += evt.CostUSD
	}
	b.NetSavedUSD -= evt.CostUSD
	s.bumpRevisionLocked()
	s.dirty = true
	s.pendingEvents++
}

func (s *savingsStore) recordCompletedCompile(evt telemetry.CompileCompleted) {
	if evt.OriginalTokens <= 0 {
		return
	}
	reduced := evt.ReducedTokens
	if reduced <= 0 && evt.OriginalTokens > evt.CompiledTokens {
		reduced = evt.OriginalTokens - evt.CompiledTokens
	}
	if reduced < 0 {
		reduced = 0
	}
	minute := floorDiv(evt.Timestamp.Unix(), 60)
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.ensureBucketLocked(minute)
	if b == nil {
		return
	}
	b.CompileOrig += evt.OriginalTokens
	b.CompileSaved += reduced
	b.CompileEvents++
	s.bumpRevisionLocked()
	s.dirty = true
	s.pendingEvents++
}

func (s *savingsStore) pendingEventsCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingEvents
}

func (s *savingsStore) hasLegacyV1() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.containsLegacyV1
}

func (s *savingsStore) reset() {
	s.mu.Lock()
	s.buckets = make(map[int64]*savingsBucket)
	s.dirty = false
	s.pendingEvents = 0
	s.containsLegacyV1 = false
	s.bumpRevisionLocked()
	s.maxMinute = 0
	s.lastPruneMinute = 0
	s.mu.Unlock()
}

func (s *savingsStore) query(rangeKey string, now time.Time) (savingsSeries, error) {
	return s.queryWithLedger(rangeKey, now, nil)
}

func (s *savingsStore) queryWithLedger(rangeKey string, now time.Time, ledger *telemetry.MemoryLedgerStore) (savingsSeries, error) {
	stepSec, count, start, end, err := telemetry.ResolveRangeWindow(rangeKey, now)
	if err != nil {
		return savingsSeries{}, err
	}

	out := savingsSeries{
		Range:       rangeKey,
		StepSeconds: stepSec,
		Start:       start,
		End:         end,
		Points:      make([]savingsPoint, count),
		Note:        savingsHistoryNote,
		Breakdowns: telemetry.LedgerBreakdowns{
			ByClient:        []telemetry.ClientBreakdownRow{},
			ByUpstreamModel: []telemetry.ModelBreakdownRow{},
			ByStrategy:      []telemetry.StrategyBreakdownRow{},
		},
		WhyNotCompressed: []telemetry.ReasonDistributionRow{},
	}
	out.NetSavings.Currency = "USD"
	out.NetSavings.MeteringPrecision = "estimated"
	out.NetSavings.PricingSnapshotApplied = true
	out.NetSavings.OperatingCostComplete = true

	for i := 0; i < count; i++ {
		out.Points[i].T = start + int64(i)*stepSec
	}

	var totalGrossUSD, totalCompUSD, totalValUSD, totalNetUSD float64
	var totalCompileEvents, totalDryRunEvents int64
	windowHasLegacyV1 := false

	s.mu.Lock()
	for minute, b := range s.buckets {
		sec := minute * 60
		if sec < start || sec >= end {
			continue
		}
		idx := int((sec - start) / stepSec)
		if idx < 0 || idx >= count {
			continue
		}
		if b.LegacyV1 {
			windowHasLegacyV1 = true
		}
		pt := &out.Points[idx]
		pt.ProxyOrig += b.ProxyOrig
		pt.ProxySaved += b.ProxySaved
		pt.ProxyTotalOrig += b.ProxyOrig
		pt.ProxyTotalSent += max(int64(0), b.ProxyOrig-b.ProxySaved)
		adoptedOrig := b.ProxyAdoptedOrig
		if adoptedOrig == 0 && b.ProxySaved > 0 {
			// Legacy v1 bucket compatibility: v1 only stored adopted requests in ProxyOrig.
			adoptedOrig = b.ProxyOrig
		}
		pt.ProxyAdoptedOrig += adoptedOrig
		pt.ProxyRequests += b.ProxyEvents
		adoptedEv := b.ProxyAdoptedEvents
		if adoptedEv == 0 && b.ProxySaved > 0 {
			adoptedEv = b.ProxyEvents
		}
		pt.ProxyAdoptedRequests += adoptedEv
		passEv := b.ProxyPassthroughEvents
		if passEv == 0 && b.ProxyEvents > adoptedEv {
			passEv = b.ProxyEvents - adoptedEv
		}
		pt.ProxyPassthroughRequests += passEv
		pt.CompileOrig += b.CompileOrig
		pt.CompileSaved += b.CompileSaved
		pt.DryRunOrig += b.DryRunOrig
		pt.DryRunSaved += b.DryRunSaved
		pt.Events += b.ProxyEvents
		pt.GrossSavedUSD += b.GrossSavedUSD
		pt.CompilerCostUSD += b.CompilerCostUSD
		pt.ValidatorCostUSD += b.ValidatorCostUSD
		pt.NetSavedUSD += b.NetSavedUSD
		totalGrossUSD += b.GrossSavedUSD
		totalCompUSD += b.CompilerCostUSD
		totalValUSD += b.ValidatorCostUSD
		totalNetUSD += b.NetSavedUSD
		totalCompileEvents += b.CompileEvents
		totalDryRunEvents += b.DryRunEvents
	}
	s.mu.Unlock()

	for i := range out.Points {
		pt := &out.Points[i]
		pt.GrossSavedUSD = telemetry.RoundUSD(pt.GrossSavedUSD)
		pt.CompilerCostUSD = telemetry.RoundUSD(pt.CompilerCostUSD)
		pt.ValidatorCostUSD = telemetry.RoundUSD(pt.ValidatorCostUSD)
		pt.NetSavedUSD = telemetry.RoundUSD(pt.NetSavedUSD)

		// Totals represent STRICTLY proxy actual full traffic (compile workbench NEVER mixed in!).
		out.Totals.ProxyOrig += pt.ProxyTotalOrig
		out.Totals.ProxyAdoptedOrig += pt.ProxyAdoptedOrig
		out.Totals.ProxySaved += pt.ProxySaved
		out.Totals.ProxyEvents += pt.ProxyRequests
		out.Totals.ProxyAdoptedEvents += pt.ProxyAdoptedRequests
		out.Totals.ProxyPassthroughEvents += pt.ProxyPassthroughRequests

		out.Totals.OrigTokens += pt.ProxyTotalOrig
		out.Totals.SavedTokens += pt.ProxySaved
		out.Totals.Events += pt.ProxyRequests

		out.Totals.CompileOrig += pt.CompileOrig
		out.Totals.CompileSaved += pt.CompileSaved
		out.Totals.DryRunOrig += pt.DryRunOrig
		out.Totals.DryRunSaved += pt.DryRunSaved
	}
	out.Totals.CompileEvents = totalCompileEvents

	if out.Totals.ProxyOrig > 0 {
		out.Totals.RatioPct = telemetry.RoundPct(float64(out.Totals.ProxySaved) / float64(out.Totals.ProxyOrig) * 100)
	}
	if out.Totals.ProxyAdoptedOrig > 0 {
		out.Totals.HitOnlyRatioPct = telemetry.RoundPct(float64(out.Totals.ProxySaved) / float64(out.Totals.ProxyAdoptedOrig) * 100)
	}

	// Populate the 4 independent metric objects from bucket aggregates first...
	out.ProxyActual = telemetry.ProxyActualMetrics{
		Requests:                  out.Totals.ProxyEvents,
		AdoptedRequests:           out.Totals.ProxyAdoptedEvents,
		PassthroughRequests:       out.Totals.ProxyPassthroughEvents,
		TotalOrigTokens:           out.Totals.ProxyOrig,
		TotalSentTokens:           max(int64(0), out.Totals.ProxyOrig-out.Totals.ProxySaved),
		AdoptedOrigTokens:         out.Totals.ProxyAdoptedOrig,
		SavedTokens:               out.Totals.ProxySaved,
		FullTrafficSavingsRatePct: out.Totals.RatioPct,
		HitOnlyCompressionRatePct: out.Totals.HitOnlyRatioPct,
	}
	if out.ProxyActual.Requests > 0 {
		out.ProxyActual.PassthroughRatioPct = telemetry.RoundPct(float64(out.ProxyActual.PassthroughRequests) / float64(out.ProxyActual.Requests) * 100)
	}

	out.CompilerWorkbench = telemetry.CompilerWorkbenchMetrics{
		Events:         totalCompileEvents,
		OrigTokens:     out.Totals.CompileOrig,
		CompiledTokens: max(int64(0), out.Totals.CompileOrig-out.Totals.CompileSaved),
		ReducedTokens:  out.Totals.CompileSaved,
	}
	if out.CompilerWorkbench.OrigTokens > 0 {
		out.CompilerWorkbench.AvgReductionPct = telemetry.RoundPct(float64(out.CompilerWorkbench.ReducedTokens) / float64(out.CompilerWorkbench.OrigTokens) * 100)
	}

	out.DryRunPotential = telemetry.DryRunPotentialMetrics{
		Requests:             totalDryRunEvents,
		OrigTokens:           out.Totals.DryRunOrig,
		PotentialSavedTokens: out.Totals.DryRunSaved,
	}
	if out.DryRunPotential.OrigTokens > 0 {
		out.DryRunPotential.PotentialSavingsRatePct = telemetry.RoundPct(float64(out.DryRunPotential.PotentialSavedTokens) / float64(out.DryRunPotential.OrigTokens) * 100)
	}

	out.NetSavings.ProxyGrossSavedUSD = telemetry.RoundUSD(totalGrossUSD)
	out.NetSavings.CompilerCostUSD = telemetry.RoundUSD(totalCompUSD)
	out.NetSavings.ValidatorCostUSD = telemetry.RoundUSD(totalValUSD)
	out.NetSavings.NetSavedUSD = telemetry.RoundUSD(totalNetUSD)
	if totalGrossUSD > 0 {
		out.NetSavings.CompilerCostRatioPct = telemetry.RoundPct((totalCompUSD + totalValUSD) / totalGrossUSD * 100)
	}
	out.NetSavings.PricingConfigured = totalGrossUSD > 0 || totalCompUSD > 0 || totalValUSD > 0
	out.NetSavings.ConsumerPricingConfigured = totalGrossUSD > 0
	out.NetSavings.CompilerPricingConfigured = totalCompUSD > 0 || totalValUSD > 0
	out.NetSavings.OperatingCostComplete = true
	out.NetSavings.TotalOperatingCostUSD = telemetry.RoundUSD(totalCompUSD + totalValUSD)

	hasLegacyV1 := windowHasLegacyV1
	out.Coverage = telemetry.LedgerCoverage{
		RequestedStart:       start,
		EffectiveStart:       start,
		EffectiveEnd:         end,
		Complete:             !hasLegacyV1,
		TotalProxyRequests:   out.ProxyActual.Requests,
		MeteredRequests:      out.ProxyActual.Requests,
		MeteringCoveragePct:  100,
		ContainsLegacyV1Data: hasLegacyV1,
	}

	// Reconcile tokens, USD, series points, breakdowns, and coverage from the single unified Ledger
	// (which includes rolled-up buckets for evicted raw entries) so tokens and USD NEVER diverge (ACC-07/08).
	if ledger != nil {
		if rep, lErr := ledger.QueryReport(rangeKey, now); lErr == nil {
			out.Breakdowns = rep.Breakdowns
			out.WhyNotCompressed = rep.WhyNotCompressed
			out.Coverage = rep.Coverage
			if hasLegacyV1 {
				out.Coverage.ContainsLegacyV1Data = true
				out.Coverage.Complete = false
			}
			ledgerHasActivity := rep.ProxyActual.Requests > 0 ||
				rep.Coverage.TotalProxyRequests > 0 ||
				rep.DryRunPotential.Requests > 0 ||
				rep.NetSavings.PricingConfigured ||
				rep.NetSavings.TotalOperatingCostUSD > 0 ||
				rep.NetSavings.UnknownOperatingCostCalls > 0 ||
				rep.CompilerWorkbench.Events > 0

			// Use the unified reconciled Ledger as the authoritative source whenever it covers the window
			// (i.e. all v2.2 traffic; legacy v1 pre-ledger files keep bucket totals with explicit legacy warning).
			if ledgerHasActivity && (!hasLegacyV1 || rep.ProxyActual.Requests >= out.ProxyActual.Requests) {
				out.ProxyActual = rep.ProxyActual
				out.NetSavings = rep.NetSavings
				out.DryRunPotential = rep.DryRunPotential
				if rep.CompilerWorkbench.Events > 0 || out.CompilerWorkbench.Events == 0 {
					out.CompilerWorkbench = rep.CompilerWorkbench
				}
				if len(rep.Points) == len(out.Points) {
					for i, rp := range rep.Points {
						out.Points[i] = savingsPoint{
							T:                        rp.T,
							ProxyOrig:                rp.ProxyOrig,
							ProxySaved:               rp.ProxySaved,
							ProxyTotalOrig:           rp.ProxyTotalOrig,
							ProxyTotalSent:           rp.ProxyTotalSent,
							ProxyAdoptedOrig:         rp.ProxyAdoptedOrig,
							ProxyRequests:            rp.ProxyRequests,
							ProxyAdoptedRequests:     rp.ProxyAdoptedRequests,
							ProxyPassthroughRequests: rp.ProxyPassthroughRequests,
							CompileOrig:              rp.CompileOrig,
							CompileSaved:             rp.CompileSaved,
							DryRunOrig:               rp.DryRunOrig,
							DryRunSaved:              rp.DryRunSaved,
							Events:                   rp.Events,
							GrossSavedUSD:            rp.GrossSavedUSD,
							CompilerCostUSD:          rp.CompilerCostUSD,
							ValidatorCostUSD:         rp.ValidatorCostUSD,
							NetSavedUSD:              rp.NetSavedUSD,
						}
					}
				}
				out.Totals.OrigTokens = rep.ProxyActual.TotalOrigTokens
				out.Totals.SavedTokens = rep.ProxyActual.SavedTokens
				out.Totals.RatioPct = rep.ProxyActual.FullTrafficSavingsRatePct
				out.Totals.HitOnlyRatioPct = rep.ProxyActual.HitOnlyCompressionRatePct
				out.Totals.ProxyOrig = rep.ProxyActual.TotalOrigTokens
				out.Totals.ProxyAdoptedOrig = rep.ProxyActual.AdoptedOrigTokens
				out.Totals.ProxySaved = rep.ProxyActual.SavedTokens
				out.Totals.ProxyEvents = rep.ProxyActual.Requests
				out.Totals.ProxyAdoptedEvents = rep.ProxyActual.AdoptedRequests
				out.Totals.ProxyPassthroughEvents = rep.ProxyActual.PassthroughRequests
				out.Totals.CompileOrig = rep.CompilerWorkbench.OrigTokens
				out.Totals.CompileSaved = rep.CompilerWorkbench.ReducedTokens
				out.Totals.CompileEvents = rep.CompilerWorkbench.Events
				out.Totals.DryRunOrig = rep.DryRunPotential.OrigTokens
				out.Totals.DryRunSaved = rep.DryRunPotential.PotentialSavedTokens
				out.Totals.Events = rep.ProxyActual.Requests
			} else if ledgerHasActivity {
				out.NetSavings = rep.NetSavings
				if rep.DryRunPotential.Requests > 0 {
					out.DryRunPotential = rep.DryRunPotential
				}
				if rep.CompilerWorkbench.Events > 0 && out.CompilerWorkbench.Events == 0 {
					out.CompilerWorkbench = rep.CompilerWorkbench
				}
			}
		}
	}

	return out, nil
}

func savingsFilePath() string {
	const localFile = "babel.savings.json"
	if hasLocalWorkspaceConfig() {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_savings.json")
}

func loadSavingsHistory() {
	savingsPersistMu.Lock()
	defer savingsPersistMu.Unlock()

	loadCostLedger()

	data, err := readBoundedRegularFile(savingsFilePath(), 8<<20)
	if err != nil {
		if !os.IsNotExist(err) {
			recordPersistenceRead("savings_load", err)
		}
		return
	}
	var doc persistedSavingsFile
	if err := json.Unmarshal(data, &doc); err != nil {
		recordPersistenceRead("savings_load", err)
		return
	}
	if doc.SchemaVersion != savingsSchemaVersion && doc.SchemaVersion != savingsSchemaVersionV1 {
		recordPersistenceRead("savings_load", os.ErrInvalid)
		return
	}
	nowMinute := floorDiv(time.Now().Unix(), 60)
	cutoffMinute := nowMinute - savingsRetentionMinutes
	maxFutureMinute := nowMinute + 60

	savingsHistory.mu.Lock()
	if savingsHistory.buckets == nil {
		savingsHistory.buckets = make(map[int64]*savingsBucket)
	}
	migratedFromV1 := false
	for rawKey, b := range doc.Buckets {
		minute, err := strconv.ParseInt(rawKey, 10, 64)
		if err != nil || minute < cutoffMinute || minute > maxFutureMinute || !validSavingsBucket(b) {
			continue
		}
		if doc.SchemaVersion == savingsSchemaVersionV1 {
			migratedFromV1 = true
			b.LegacyV1 = true
			if b.ProxySaved > 0 && b.ProxyAdoptedOrig == 0 {
				b.ProxyAdoptedOrig = b.ProxyOrig
				b.ProxyAdoptedEvents = b.ProxyEvents
			}
		}
		bCopy := b
		savingsHistory.buckets[minute] = &bCopy
		if len(savingsHistory.buckets) == 1 || minute > savingsHistory.maxMinute {
			savingsHistory.maxMinute = minute
		}
	}
	savingsHistory.pruneLocked(cutoffMinute)
	savingsHistory.lastPruneMinute = savingsHistory.maxMinute
	savingsHistory.dirty = migratedFromV1
	savingsHistory.pendingEvents = 0
	savingsHistory.bumpRevisionLocked()
	savingsHistory.mu.Unlock()
	recordPersistenceRead("savings_load", nil)
}

func saveSavingsHistory() {
	_ = saveSavingsHistoryErr()
	saveCostLedger()
}

func saveSavingsHistoryErr() error {
	wrote, err := saveSavingsHistoryFileErr()
	recordPersistenceWrite("savings_save", wrote, err)
	return err
}

func saveSavingsHistoryFileErr() (bool, error) {
	if !isStatePersistenceWritable() {
		return false, nil
	}
	savingsPersistMu.Lock()
	defer savingsPersistMu.Unlock()

	cutoffMinute := floorDiv(time.Now().Unix(), 60) - savingsRetentionMinutes
	savingsHistory.mu.Lock()
	if !savingsHistory.dirty {
		savingsHistory.mu.Unlock()
		return false, nil
	}
	savingsHistory.pruneLocked(cutoffMinute)
	doc := persistedSavingsFile{
		SchemaVersion: savingsSchemaVersion,
		Buckets:       make(map[string]savingsBucket, len(savingsHistory.buckets)),
	}
	for minute, b := range savingsHistory.buckets {
		doc.Buckets[strconv.FormatInt(minute, 10)] = *b
	}
	snapSeq := savingsHistory.seq
	savingsHistory.mu.Unlock()

	data, err := json.Marshal(doc)
	if err != nil {
		return false, err
	}
	path := savingsFilePath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".babel-savings-*")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Chmod(0600); err != nil {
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

	savingsHistory.mu.Lock()
	if savingsHistory.seq == snapSeq {
		savingsHistory.dirty = false
		savingsHistory.pendingEvents = 0
	}
	savingsHistory.mu.Unlock()
	return true, nil
}

func startSavingsFlusher() {
	savingsFlusherMu.Lock()
	defer savingsFlusherMu.Unlock()
	if savingsFlusherStop != nil {
		return
	}
	savingsPersistEnabled.Store(true)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	savingsFlusherStop = stopCh
	savingsFlusherDone = doneCh
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if savingsPersistEnabled.Load() {
					saveSavingsHistory()
				}
			case <-stopCh:
				return
			}
		}
	}()
}

func stopSavingsFlusher() {
	savingsFlusherMu.Lock()
	defer savingsFlusherMu.Unlock()
	savingsPersistEnabled.Store(false)
	stopCh := savingsFlusherStop
	doneCh := savingsFlusherDone
	savingsFlusherStop = nil
	savingsFlusherDone = nil

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
	saveSavingsHistory()
}
