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

// DryRunStrategyComparison compares local_only vs balanced vs deep on observed traffic.
type DryRunStrategyComparison struct {
	Strategy                 string  `json:"strategy"` // local_only | balanced | deep
	Label                    string  `json:"label"`
	Basis                    string  `json:"basis,omitempty"` // measured_local | measured_dry_run | projected_deep_estimate
	PotentialSavedTokens     int64   `json:"potential_saved_tokens"`
	PotentialSavingsRatePct  float64 `json:"potential_savings_rate_pct"`
	EstimatedOverhead        string  `json:"estimated_overhead"` // low | medium | high
	EstimatedCompilerCostUSD float64 `json:"estimated_compiler_cost_usd"`
}

// DryRunLabSummary is the compact status embedded in /healthz and /api/logs.
type DryRunLabSummary struct {
	Active                   bool    `json:"active"`
	SessionID                string  `json:"session_id,omitempty"`
	StartedAt                string  `json:"started_at,omitempty"`
	ElapsedSec               int64   `json:"elapsed_sec"`
	ObservedRequests         int64   `json:"observed_requests"`
	WouldAdoptRequests       int64   `json:"would_adopt_requests"`
	TotalOrigTokens          int64   `json:"total_orig_tokens"`
	PotentialSavedTokens     int64   `json:"potential_saved_tokens"`
	PotentialSavingsRatePct  float64 `json:"potential_savings_rate_pct"`
	EstimatedCompilerCostUSD float64 `json:"estimated_compiler_cost_usd"`
	EstimatedNetSavedUSD     float64 `json:"estimated_net_saved_usd"`
}

// DryRunLabState is the full payload returned by GET/POST /api/dry-run/lab.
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
}

// NewDryRunLab initializes a DryRunLab instance.
func NewDryRunLab() *DryRunLab {
	return &DryRunLab{
		samples: make([]DryRunSample, 0, maxDryRunLabSamples),
	}
}

// SyncActive aligns the lab session state with the runtime dry_run policy toggle.
func (l *DryRunLab) SyncActive(dryRun bool, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if dryRun && !l.active {
		l.active = true
		if l.sessionID == "" {
			l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
			l.startedAt = now
		} else if l.startedAt.IsZero() {
			l.startedAt = now
		}
		l.stoppedAt = time.Time{}
	} else if !dryRun && l.active {
		l.active = false
		l.stoppedAt = now
	}
}

// Start begins a fresh active Dry-Run experiment session.
func (l *DryRunLab) Start(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	l.active = true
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
	l.mu.Unlock()
}

// Reset clears collected samples/counters while preserving whether dry-run is active.
func (l *DryRunLab) Reset(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
	if l.active {
		l.startedAt = now
		l.stoppedAt = time.Time{}
	} else {
		l.startedAt = time.Time{}
		l.stoppedAt = time.Time{}
	}
	l.observedRequests = 0
	l.wouldAdoptRequests = 0
	l.totalOrigTokens = 0
	l.potentialSavedTokens = 0
	l.localSavedTokens = 0
	l.deepSavedTokens = 0
	l.estimatedCompilerCostUSD = 0
	l.estimatedGrossSavedUSD = 0
	l.samples = l.samples[:0]
	l.mu.Unlock()
}

// Stop ends the active Dry-Run experiment while keeping the final snapshot inspectable.
func (l *DryRunLab) Stop(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.mu.Lock()
	if l.active {
		l.active = false
		l.stoppedAt = now
	}
	l.mu.Unlock()
}

func (l *DryRunLab) OnCompileCompleted(_ CompileCompleted) {}

// OnRequestCompleted records dry-run observations into the experiment session.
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
	if l.sessionID == "" {
		l.sessionID = fmt.Sprintf("dr-%d-%d", now.Unix(), l.seq.Add(1))
		l.startedAt = now
	}
	if !l.active && l.stoppedAt.IsZero() {
		l.active = true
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
	return DryRunLabSummary{
		Active:                   l.active,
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
			PotentialSavedTokens:     l.localSavedTokens,
			PotentialSavingsRatePct:  localRate,
			EstimatedOverhead:        "low",
			EstimatedCompilerCostUSD: 0,
		},
		{
			Strategy:                 "balanced",
			Label:                    "平衡模式",
			Basis:                    "measured_dry_run",
			PotentialSavedTokens:     l.potentialSavedTokens,
			PotentialSavingsRatePct:  sum.PotentialSavingsRatePct,
			EstimatedOverhead:        "medium",
			EstimatedCompilerCostUSD: sum.EstimatedCompilerCostUSD,
		},
		{
			Strategy:                 "deep",
			Label:                    "深度压缩",
			Basis:                    "projected_deep_estimate",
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
		Note:               "实验测算数据，仅用于评估不同压缩策略的潜在收益与成本，不计入已实现节省。",
		StrategyComparison: comparison,
		RecentSamples:      samplesCopy,
	}
}
