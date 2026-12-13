package telemetry

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const maxDryRunLabSamples = 30

// DryRunSample captures one recent request observed during a Dry-Run experiment.
type DryRunSample struct {
	ID                   string     `json:"id"`
	Timestamp            string     `json:"timestamp"`
	Protocol             string     `json:"protocol"`
	ClientName           string     `json:"client_name,omitempty"`
	Model                string     `json:"model,omitempty"`
	OrigTokens           int64      `json:"orig_tokens"`
	CandidateTokens      int64      `json:"candidate_tokens"`
	PotentialSavedTokens int64      `json:"potential_saved_tokens"`
	SavingsPct           float64    `json:"savings_pct"`
	LocalSavedTokens     int64      `json:"local_saved_tokens"`
	ReasonCode           ReasonCode `json:"reason_code"`
	ReasonLabel          string     `json:"reason_label"`
}

// DryRunStrategyComparison compares local_only vs active/balanced vs projected deep on observed traffic.
type DryRunStrategyComparison struct {
	Strategy                 string  `json:"strategy"` // local_only | balanced | deep
	Label                    string  `json:"label"`
	Basis                    string  `json:"basis,omitempty"`            // measured_local | measured_dry_run | projected_deep_estimate
	Comparability            string  `json:"comparability,omitempty"`    // partial_measured | measured | projected
	SourceLabel              string  `json:"source_label,omitempty"`     // human-readable provenance label
	EffectivePreset          string  `json:"effective_preset,omitempty"` // actual configured preset for the observed Dry-Run row
	PotentialSavedTokens     int64   `json:"potential_saved_tokens"`
	PotentialSavingsRatePct  float64 `json:"potential_savings_rate_pct"`
	EstimatedOverhead        string  `json:"estimated_overhead"` // low | medium | high
	EstimatedCompilerCostUSD float64 `json:"estimated_compiler_cost_usd"`
}

// DryRunLabSummary is the compact status embedded in /healthz and /api/logs.
type DryRunLabSummary struct {
	Active                   bool            `json:"active"`
	ProxyMode                ProxyMode       `json:"proxy_mode"`
	ExperimentState          ExperimentState `json:"experiment_state"`
	ActivePreset             string          `json:"active_preset,omitempty"`
	SessionID                string          `json:"session_id,omitempty"`
	StartedAt                string          `json:"started_at,omitempty"`
	ElapsedSec               int64           `json:"elapsed_sec"`
	ObservedRequests         int64           `json:"observed_requests"`
	WouldAdoptRequests       int64           `json:"would_adopt_requests"`
	TotalOrigTokens          int64           `json:"total_orig_tokens"`
	PotentialSavedTokens     int64           `json:"potential_saved_tokens"`
	PotentialSavingsRatePct  float64         `json:"potential_savings_rate_pct"`
	EstimatedCompilerCostUSD float64         `json:"estimated_compiler_cost_usd"`
	EstimatedNetSavedUSD     float64         `json:"estimated_net_saved_usd"`
}

// DryRunLabState is the full payload returned by GET/POST /api/dry-run/lab (and /api/dry-run/session).
type DryRunLabState struct {
	DryRunLabSummary
	Note               string                     `json:"note"`
	StrategyComparison []DryRunStrategyComparison `json:"strategy_comparison"`
	RecentSamples      []DryRunSample             `json:"recent_samples"`
}

// DryRunLab manages the active Dry-Run experiment session and offline strategy comparisons.
type DryRunLab struct {
	mu                       sync.RWMutex
	seq                      atomic.Uint64
	active                   bool
	proxyMode                ProxyMode
	experimentState          ExperimentState
	activePreset             string
	sessionID                string
	startedAt                time.Time
	stoppedAt                time.Time
	observedRequests         int64
	wouldAdoptRequests       int64
	totalOrigTokens          int64
	potentialSavedTokens     int64
	localSavedTokens         int64
	deepSavedTokens          int64
	estimatedCompilerCostUSD float64
	estimatedGrossSavedUSD   float64
	samples                  []DryRunSample
	seenDryRunCallIDs        *boundedCallIDSet
}

// NewDryRunLab initializes a DryRunLab instance.
func NewDryRunLab() *DryRunLab {
	return &DryRunLab{
		proxyMode:         ProxyModeActive,
		experimentState:   ExperimentIdle,
		activePreset:      "balanced",
		samples:           make([]DryRunSample, 0, maxDryRunLabSamples),
		seenDryRunCallIDs: newBoundedCallIDSet(DefaultLedgerRetention, DefaultMaxModelCalls),
	}
}

// SyncActive aligns the lab session state with a boolean dry_run toggle (backwards-compatible wrapper).
func (l *DryRunLab) SyncActive(dryRun bool, now time.Time) {
	mode := ProxyModeActive
	if dryRun {
		mode = ProxyModeDryRun
	}
	l.SyncMode(mode, now)
}

// SyncMode aligns the lab session with an explicit ProxyMode while preserving independent ExperimentState.
func (l *DryRunLab) SyncMode(mode ProxyMode, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	if mode == "" {
		mode = ProxyModeActive
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	prevMode := l.proxyMode
	l.proxyMode = mode
	if prevMode == mode {
		return
	}
	dryRun := mode == ProxyModeDryRun
	if dryRun && !l.active {
		l.active = true
		wasCompleted := l.experimentState == ExperimentCompleted
		l.experimentState = ExperimentRunning
		if l.sessionID == "" || wasCompleted {
			l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
			l.startedAt = now
			if wasCompleted {
				l.observedRequests = 0
				l.wouldAdoptRequests = 0
				l.totalOrigTokens = 0
				l.potentialSavedTokens = 0
				l.localSavedTokens = 0
				l.deepSavedTokens = 0
				l.estimatedCompilerCostUSD = 0
				l.estimatedGrossSavedUSD = 0
				l.samples = l.samples[:0]
				if l.seenDryRunCallIDs != nil {
					l.seenDryRunCallIDs.Reset()
				}
			}
		} else if l.startedAt.IsZero() {
			l.startedAt = now
		}
		l.stoppedAt = time.Time{}
	} else if !dryRun && l.active {
		l.active = false
		l.experimentState = ExperimentCompleted
		l.stoppedAt = now
	}
}

// SyncPreset records the currently active strategy preset so Dry-Run comparison labels stay truthful.
func (l *DryRunLab) SyncPreset(preset string) {
	if preset == "" {
		preset = "balanced"
	}
	l.mu.Lock()
	l.activePreset = preset
	l.mu.Unlock()
}

// Start begins a fresh active Dry-Run experiment session.
func (l *DryRunLab) Start(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	l.active = true
	l.proxyMode = ProxyModeDryRun
	l.experimentState = ExperimentRunning
	l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
	l.startedAt = now
	l.stoppedAt = time.Time{}
	l.observedRequests = 0
	l.wouldAdoptRequests = 0
	l.totalOrigTokens = 0
	l.potentialSavedTokens = 0
	l.localSavedTokens = 0
	l.deepSavedTokens = 0
	l.estimatedCompilerCostUSD = 0
	l.estimatedGrossSavedUSD = 0
	l.samples = l.samples[:0]
	if l.seenDryRunCallIDs != nil {
		l.seenDryRunCallIDs.Reset()
	}
	l.mu.Unlock()
}

// Reset clears collected samples/counters while preserving current ProxyMode and setting ExperimentState to idle.
func (l *DryRunLab) Reset(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
	l.experimentState = ExperimentIdle
	l.active = false
	l.startedAt = time.Time{}
	l.stoppedAt = time.Time{}
	l.observedRequests = 0
	l.wouldAdoptRequests = 0
	l.totalOrigTokens = 0
	l.potentialSavedTokens = 0
	l.localSavedTokens = 0
	l.deepSavedTokens = 0
	l.estimatedCompilerCostUSD = 0
	l.estimatedGrossSavedUSD = 0
	l.samples = l.samples[:0]
	if l.seenDryRunCallIDs != nil {
		l.seenDryRunCallIDs.Reset()
	}
	l.mu.Unlock()
}

// ActiveExperimentID returns the current running Dry-Run experiment session ID,
// or empty string when no experiment is actively running.
func (l *DryRunLab) ActiveExperimentID() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if !l.active || l.experimentState != ExperimentRunning {
		return ""
	}
	return l.sessionID
}

// Stop ends the active Dry-Run experiment while keeping the final snapshot inspectable
// and transitions experiment_state to completed (caller sets ProxyMode to passthrough or active).
func (l *DryRunLab) Stop(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	if l.active {
		l.active = false
		l.stoppedAt = now
	}
	l.experimentState = ExperimentCompleted
	l.mu.Unlock()
}

func (l *DryRunLab) OnCompileCompleted(_ CompileCompleted) {}

// OnModelCallCompleted captures Dry-Run compiler/validator spend directly from actual model calls,
// strictly isolating active experiments from standalone or late async spend (R4-P2-05, R4-P2-02).
func (l *DryRunLab) OnModelCallCompleted(evt ModelCallCompleted) {
	if evt.Purpose != PurposeDryRunCompile {
		return
	}
	evt.Normalize()
	if evt.CostUSD <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || l.experimentState != ExperimentRunning || l.sessionID == "" {
		return
	}
	if evt.DryRunExperimentID == "" || evt.DryRunExperimentID != l.sessionID {
		return
	}
	if evt.CallID != "" {
		if l.seenDryRunCallIDs == nil {
			l.seenDryRunCallIDs = newBoundedCallIDSet(DefaultLedgerRetention, DefaultMaxModelCalls)
		}
		if !l.seenDryRunCallIDs.Accept(evt.CallID, evt.Timestamp.Unix()) {
			return
		}
	}
	l.estimatedCompilerCostUSD += evt.CostUSD
}

// OnRequestCompleted records dry-run observations into the active experiment session,
// rejecting untagged, standalone, mismatched, or post-completion events (R4-P2-05).
func (l *DryRunLab) OnRequestCompleted(evt RequestCompleted) {
	if evt.Mode != "dry_run" {
		return
	}
	evt.Normalize()
	now := evt.Timestamp
	if now.IsZero() {
		now = time.Now()
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || l.experimentState != ExperimentRunning || l.sessionID == "" {
		return
	}
	if evt.DryRunExperimentID == "" || evt.DryRunExperimentID != l.sessionID {
		return
	}

	l.observedRequests++
	l.totalOrigTokens += evt.OriginalTokens
	if evt.SavedTokens > 0 {
		l.wouldAdoptRequests++
		l.potentialSavedTokens += evt.SavedTokens
	}

	localSaved := evt.LocalFastSavedTokens
	if localSaved == 0 && evt.CompressionSource == "local" {
		localSaved = evt.SavedTokens
	}
	if localSaved > evt.OriginalTokens {
		localSaved = evt.OriginalTokens
	}
	l.localSavedTokens += localSaved

	// Deep comparison estimate: observed savings plus conservative extra LLM compression headroom
	// on remaining uncompressed prose when only local compression ran, capped at 55% of original.
	deepSaved := evt.SavedTokens
	if deepSaved < localSaved {
		deepSaved = localSaved
	}
	if evt.OriginalTokens > 0 {
		if evt.SavedTokens == localSaved && evt.OriginalTokens >= 80 {
			extra := int64(float64(evt.OriginalTokens-localSaved) * 0.25)
			deepSaved = localSaved + extra
		} else if evt.SavedTokens > 0 {
			extra := int64(float64(evt.OriginalTokens-evt.SavedTokens) * 0.15)
			deepSaved = evt.SavedTokens + extra
		}
		maxDeep := int64(float64(evt.OriginalTokens) * 0.55)
		if deepSaved > maxDeep {
			deepSaved = maxDeep
		}
	}
	l.deepSavedTokens += deepSaved

	_, _, compCost, valCost, _, _ := evt.ComputeCosts()
	if evt.PricingSnapshot.HasPricing() {
		l.estimatedGrossSavedUSD += float64(evt.SavedTokens) * evt.PricingSnapshot.ConsumerInputUSDPer1M / 1e6
	}
	// Avoid double-counting when individual ModelCallCompleted events already booked dry-run spend.
	if !evt.ModelCallsAccounted {
		l.estimatedCompilerCostUSD += compCost + valCost
	}

	candTokens := evt.OriginalTokens - evt.SavedTokens
	if candTokens < 0 {
		candTokens = 0
	}
	pct := 0.0
	if evt.OriginalTokens > 0 {
		pct = RoundPct(float64(evt.SavedTokens) / float64(evt.OriginalTokens) * 100)
	}
	sample := DryRunSample{
		ID:                   evt.RequestID,
		Timestamp:            now.Format("15:04:05"),
		Protocol:             evt.Protocol,
		ClientName:           evt.ClientName,
		Model:                evt.UpstreamModel,
		OrigTokens:           evt.OriginalTokens,
		CandidateTokens:      candTokens,
		PotentialSavedTokens: evt.SavedTokens,
		SavingsPct:           pct,
		LocalSavedTokens:     localSaved,
		ReasonCode:           evt.ReasonCode,
		ReasonLabel:          evt.ReasonLabel,
	}
	// Keep newest first.
	l.samples = append([]DryRunSample{sample}, l.samples...)
	if len(l.samples) > maxDryRunLabSamples {
		l.samples = l.samples[:maxDryRunLabSamples]
	}
}

func (l *DryRunLab) summaryLocked(now time.Time) DryRunLabSummary {
	if now.IsZero() {
		now = time.Now()
	}
	var elapsed int64
	if !l.startedAt.IsZero() {
		end := now
		if !l.active && !l.stoppedAt.IsZero() {
			end = l.stoppedAt
		}
		if d := int64(end.Sub(l.startedAt).Seconds()); d > 0 {
			elapsed = d
		}
	}
	rate := 0.0
	if l.totalOrigTokens > 0 {
		rate = RoundPct(float64(l.potentialSavedTokens) / float64(l.totalOrigTokens) * 100)
	}
	startedStr := ""
	if !l.startedAt.IsZero() {
		startedStr = l.startedAt.UTC().Format(time.RFC3339)
	}
	mode := l.proxyMode
	if mode == "" {
		if l.active {
			mode = ProxyModeDryRun
		} else {
			mode = ProxyModeActive
		}
	}
	expState := l.experimentState
	if expState == "" {
		if l.active {
			expState = ExperimentRunning
		} else {
			expState = ExperimentIdle
		}
	}
	preset := l.activePreset
	if preset == "" {
		preset = "balanced"
	}
	return DryRunLabSummary{
		Active:                   l.active,
		ProxyMode:                mode,
		ExperimentState:          expState,
		ActivePreset:             preset,
		SessionID:                l.sessionID,
		StartedAt:                startedStr,
		ElapsedSec:               elapsed,
		ObservedRequests:         l.observedRequests,
		WouldAdoptRequests:       l.wouldAdoptRequests,
		TotalOrigTokens:          l.totalOrigTokens,
		PotentialSavedTokens:     l.potentialSavedTokens,
		PotentialSavingsRatePct:  rate,
		EstimatedCompilerCostUSD: RoundUSD(l.estimatedCompilerCostUSD),
		EstimatedNetSavedUSD:     RoundUSD(l.estimatedGrossSavedUSD - l.estimatedCompilerCostUSD),
	}
}

// Summary returns the compact Dry-Run Lab status for /healthz and /api/logs.
func (l *DryRunLab) Summary(now time.Time) DryRunLabSummary {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.summaryLocked(now)
}

func currentPresetRowLabel(preset string) string {
	switch preset {
	case "local_only":
		return "当前策略（仅本地压缩）"
	case "custom":
		return "当前策略（自定义）"
	default:
		return "平衡模式"
	}
}

// Snapshot returns the complete Dry-Run Lab view including strategy comparisons and recent samples.
func (l *DryRunLab) Snapshot(now time.Time) DryRunLabState {
	l.mu.RLock()
	defer l.mu.RUnlock()
	sum := l.summaryLocked(now)

	localRate := 0.0
	deepRate := 0.0
	if l.totalOrigTokens > 0 {
		localRate = RoundPct(float64(l.localSavedTokens) / float64(l.totalOrigTokens) * 100)
		deepRate = RoundPct(float64(l.deepSavedTokens) / float64(l.totalOrigTokens) * 100)
	}
	deepCost := RoundUSD(l.estimatedCompilerCostUSD * 2.2)

	comparison := []DryRunStrategyComparison{
		{
			Strategy:                 "local_only",
			Label:                    "本地压缩",
			Basis:                    "measured_local",
			Comparability:            "partial_measured",
			SourceLabel:              "观察到的本地缩减",
			PotentialSavedTokens:     l.localSavedTokens,
			PotentialSavingsRatePct:  localRate,
			EstimatedOverhead:        "low",
			EstimatedCompilerCostUSD: 0,
		},
		{
			Strategy:                 "balanced",
			Label:                    currentPresetRowLabel(sum.ActivePreset),
			Basis:                    "measured_dry_run",
			Comparability:            "measured",
			SourceLabel:              "Dry-Run 实测",
			EffectivePreset:          sum.ActivePreset,
			PotentialSavedTokens:     l.potentialSavedTokens,
			PotentialSavingsRatePct:  sum.PotentialSavingsRatePct,
			EstimatedOverhead:        "medium",
			EstimatedCompilerCostUSD: sum.EstimatedCompilerCostUSD,
		},
		{
			Strategy:                 "deep",
			Label:                    "深度压缩",
			Basis:                    "projected_deep_estimate",
			Comparability:            "projected",
			SourceLabel:              "启发式外推",
			PotentialSavedTokens:     l.deepSavedTokens,
			PotentialSavingsRatePct:  deepRate,
			EstimatedOverhead:        "high",
			EstimatedCompilerCostUSD: deepCost,
		},
	}

	samplesCopy := make([]DryRunSample, len(l.samples))
	copy(samplesCopy, l.samples)

	return DryRunLabState{
		DryRunLabSummary:   sum,
		Note:               "实验测算数据，仅用于评估不同压缩策略的潜在收益与成本，不计入已实现节省；深度压缩行为启发式外推预测，不等同于独立重放实测。",
		StrategyComparison: comparison,
		RecentSamples:      samplesCopy,
	}
}
