package telemetry

import (
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestR2_ACC01_ModelCallDeduplicationByCallID(t *testing.T) {
	store := NewMemoryLedgerStore(100)
	now := time.Now()
	pricing := PricingSnapshot{
		CompilerInputUSDPer1M:  1.0,
		CompilerOutputUSDPer1M: 2.0,
		Configured:             true,
	}
	evt := ModelCallCompleted{
		CallID:       "call-dup-1",
		RequestID:    "req-1",
		Purpose:      PurposeProxySyncCompile,
		Profile:      "primary",
		Model:        "deepseek-chat",
		InputTokens:  1_000_000,
		OutputTokens: 500_000, // $1.0 + $1.0 = $2.0
		Pricing:      pricing,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	}
	if err := store.AppendModelCall(evt); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendModelCall(evt); err != nil {
		t.Fatal(err)
	}

	rep, err := store.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.NetSavings.CompilerCostUSD-2.0) > 1e-6 {
		t.Fatalf("duplicate CallID double-counted: CompilerCostUSD=%.6f want=2.0", rep.NetSavings.CompilerCostUSD)
	}
	if store.ModelCallCount() != 1 {
		t.Fatalf("ModelCallCount = %d, want 1", store.ModelCallCount())
	}

	// Same dedup invariant holds in DryRunLab.
	lab := NewDryRunLab()
	lab.Start(now)
	drEvt := evt
	drEvt.CallID = "call-dr-dup"
	drEvt.DryRunExperimentID = lab.ActiveExperimentID()
	drEvt.Purpose = PurposeDryRunCompile
	lab.OnModelCallCompleted(drEvt)
	lab.OnModelCallCompleted(drEvt)
	snap := lab.Snapshot(now)
	if math.Abs(snap.EstimatedCompilerCostUSD-2.0) > 1e-6 {
		t.Fatalf("DryRunLab duplicate CallID double-counted: %.6f want 2.0", snap.EstimatedCompilerCostUSD)
	}
}

func TestR2_ACC02_ACC04_ACC05_ACC06_IndependentModelCallCostAccounting(t *testing.T) {
	store := NewMemoryLedgerStore(200)
	now := time.Now()

	// 1. Background async warmup call with NO subsequent cache hit (ACC-02).
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-warmup-1",
		JobID:        "warmup-job-1",
		Purpose:      PurposeProxyAsyncWarmup,
		Profile:      "primary",
		Model:        "deepseek-chat",
		InputTokens:  1_000_000,
		OutputTokens: 0,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 0.50, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})

	// 2. Fallback compile + Reader + Validator calls each at independent per-model rates (ACC-03).
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-fallback-1",
		RequestID:    "req-fail",
		Purpose:      PurposeFallbackCompile,
		Profile:      "fallback",
		Model:        "gpt-4o-mini",
		InputTokens:  1_000_000,
		OutputTokens: 0,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 0.15, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-reader-1",
		RequestID:    "req-fail",
		Purpose:      PurposeReader,
		Profile:      "reader",
		Model:        "reader-model",
		InputTokens:  1_000_000,
		OutputTokens: 0,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 0.40, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-validator-1",
		RequestID:    "req-fail",
		Purpose:      PurposeValidator,
		Profile:      "auditor",
		Model:        "auditor-model",
		InputTokens:  1_000_000,
		OutputTokens: 0,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 0.80, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})

	// 3. Upstream failure RequestCompleted with ModelCallsAccounted=true (ACC-04/05):
	// MUST book $0 realized savings, MUST preserve the above $1.85 operating spend, and MUST NOT double-count!
	_ = store.AppendRequest(RequestCompleted{
		RequestID:           "req-fail",
		Timestamp:           now,
		Protocol:            "anthropic",
		ClientName:          "Claude Code",
		UpstreamModel:       "claude-sonnet-4-5",
		Outcome:             "upstream_error",
		Mode:                "live",
		UpstreamStatus:      500,
		UpstreamOK:          false,
		OriginalTokens:      10_000,
		SavedTokens:         4_000, // Normalize MUST zero this out!
		ModelCallsAccounted: true,
		CompilerCostUSD:     0.15,
		ValidatorCostUSD:    1.20,
		PricingSnapshot:     PricingSnapshot{ConsumerInputUSDPer1M: 3.0, Configured: true},
	})

	// 4. Manual workbench & Dry-Run spend (ACC-06): MUST stay separate from live TotalOperatingCostUSD!
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-workbench-1",
		Purpose:      PurposeManualWorkbench,
		Profile:      "primary",
		Model:        "deepseek-chat",
		InputTokens:  1_000_000,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 3.00, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-dryrun-1",
		RequestID:    "req-dry",
		Purpose:      PurposeDryRunCompile,
		Profile:      "primary",
		Model:        "deepseek-chat",
		InputTokens:  1_000_000,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 2.00, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})

	rep, err := store.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ProxyActual.SavedTokens != 0 || rep.NetSavings.ProxyGrossSavedUSD != 0 {
		t.Fatalf("failed upstream booked savings: saved=%d gross=%.6f", rep.ProxyActual.SavedTokens, rep.NetSavings.ProxyGrossSavedUSD)
	}
	// Live operating cost = warmup (0.50) + fallback (0.15) + reader (0.40) + validator (0.80) = $1.85.
	wantCompiler := 0.65
	wantValidator := 1.20
	wantTotalOp := 1.85
	if math.Abs(rep.NetSavings.CompilerCostUSD-wantCompiler) > 1e-6 {
		t.Fatalf("CompilerCostUSD = %.6f, want %.6f (breakdown=%+v)", rep.NetSavings.CompilerCostUSD, wantCompiler, rep.NetSavings.CostBreakdown)
	}
	if math.Abs(rep.NetSavings.ValidatorCostUSD-wantValidator) > 1e-6 {
		t.Fatalf("ValidatorCostUSD = %.6f, want %.6f", rep.NetSavings.ValidatorCostUSD, wantValidator)
	}
	if math.Abs(rep.NetSavings.TotalOperatingCostUSD-wantTotalOp) > 1e-6 {
		t.Fatalf("TotalOperatingCostUSD = %.6f, want %.6f", rep.NetSavings.TotalOperatingCostUSD, wantTotalOp)
	}
	if math.Abs(rep.NetSavings.NetSavedUSD-(-wantTotalOp)) > 1e-6 {
		t.Fatalf("NetSavedUSD = %.6f, want %.6f", rep.NetSavings.NetSavedUSD, -wantTotalOp)
	}
	if math.Abs(rep.NetSavings.CostBreakdown.ManualWorkbenchUSD-3.0) > 1e-6 {
		t.Fatalf("ManualWorkbenchUSD = %.6f, want 3.0", rep.NetSavings.CostBreakdown.ManualWorkbenchUSD)
	}
	if math.Abs(rep.NetSavings.CostBreakdown.DryRunUSD-2.0) > 1e-6 {
		t.Fatalf("DryRunUSD = %.6f, want 2.0", rep.NetSavings.CostBreakdown.DryRunUSD)
	}
}

func TestR2_ACC07_ACC08_CapacityOverflowRollupsAndUnmeteredCoverage(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	// Small capacity store (maxEntries = 10, maxCompiles = 5) vs unbounded reference store.
	bounded := NewMemoryLedgerStore(10)
	bounded.SetMaxCompiles(5)
	ref := NewMemoryLedgerStore(1000)

	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M:  5.0,
		CompilerInputUSDPer1M:  0.50,
		CompilerOutputUSDPer1M: 1.00,
		Configured:             true,
	}

	// Insert 5 unmetered bypass requests FIRST so they are evicted into rollups (A-P2-01),
	// followed by 30 metered live requests, 15 manual workbench compiles, and 1 standalone async warmup call.
	for i := 0; i < 5; i++ {
		ts := now.Add(-time.Duration(45-i) * time.Minute)
		bypassEvt := RequestCompleted{
			RequestID:      "bypass-" + time.Duration(i).String(),
			Timestamp:      ts,
			Protocol:       "anthropic",
			ClientName:     "Claude Code",
			Outcome:        "bypass",
			Mode:           "live",
			Strategy:       "bypass",
			Unmetered:      true,
			UpstreamOK:     true,
			UpstreamStatus: 200,
			ReasonCode:     ReasonPassthroughPolicy,
		}
		_ = bounded.AppendRequest(bypassEvt)
		_ = ref.AppendRequest(bypassEvt)
	}
	for i := 0; i < 15; i++ {
		ts := now.Add(-time.Duration(40-i) * time.Minute)
		compEvt := CompileCompleted{
			Timestamp:      ts,
			OriginalTokens: 1000,
			CompiledTokens: 700,
			ReducedTokens:  300,
		}
		_ = bounded.AppendCompile(compEvt)
		_ = ref.AppendCompile(compEvt)
	}
	warmupEvt := ModelCallCompleted{
		CallID:       "call-roll-unattributed-warmup",
		JobID:        "warmup-unattributed",
		Purpose:      PurposeProxyAsyncWarmup,
		Profile:      "main",
		Model:        "deepseek-chat",
		InputTokens:  100_000, // $0.05 unattributed async spend
		Pricing:      pricing,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now.Add(-36 * time.Minute),
	}
	_ = bounded.AppendModelCall(warmupEvt)
	_ = ref.AppendModelCall(warmupEvt)

	for i := 0; i < 30; i++ {
		ts := now.Add(-time.Duration(35-i) * time.Minute)
		reqEvt := RequestCompleted{
			RequestID:           "req-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String(),
			Timestamp:           ts,
			Protocol:            "anthropic",
			ClientName:          "Claude Code",
			UpstreamModel:       "claude-sonnet-4-5",
			Outcome:             "adopted",
			Mode:                "live",
			Strategy:            "llm",
			CompressionSource:   "llm",
			UpstreamOK:          true,
			UpstreamStatus:      200,
			ReasonCode:          ReasonAdoptedLLM,
			OriginalTokens:      10_000,
			SavedTokens:         4_000,
			ModelCallsAccounted: true,
			CompilerCostUSD:     0.005,
			PricingSnapshot:     pricing,
			PricingBasis:        PricingBasisModelSnapshot,
		}
		callEvt := ModelCallCompleted{
			CallID:        "call-roll-" + time.Duration(i).String(),
			RequestID:     reqEvt.RequestID,
			ClientName:    reqEvt.ClientName,
			UpstreamModel: reqEvt.UpstreamModel,
			Purpose:       PurposeProxySyncCompile,
			Profile:       "main",
			Model:         "deepseek-chat",
			InputTokens:   10_000,
			OutputTokens:  0,
			Pricing:       pricing,
			PricingBasis:  PricingBasisModelSnapshot,
			Timestamp:     ts,
		}
		_ = bounded.AppendModelCall(callEvt)
		_ = ref.AppendModelCall(callEvt)
		_ = bounded.AppendRequest(reqEvt)
		_ = ref.AppendRequest(reqEvt)
	}

	// Persist and reload bounded store (verifying ledger-v2 rollup serialization!).
	path := filepath.Join(t.TempDir(), "ledger-v2.json")
	if err := bounded.Save(path); err != nil {
		t.Fatalf("Save bounded ledger failed: %v", err)
	}
	reloaded := NewMemoryLedgerStore(10)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load bounded ledger failed: %v", err)
	}

	repRef, err := ref.QueryReport("7d", now)
	if err != nil {
		t.Fatal(err)
	}
	repRel, err := reloaded.QueryReport("7d", now)
	if err != nil {
		t.Fatal(err)
	}

	// Reconciled rollup totals AND ALL breakdowns (ByClient, ByUpstreamModel, ByStrategy,
	// ByCompressionSource, ByCacheStatus, CompilerWorkbench, WhyNotCompressed, UnattributedOperatingCostUSD)
	// MUST match the full un-evicted reference store 100% (A-P2-01)!
	assertReportsReconcile(t, repRel, repRef)
	if math.Abs(repRel.Breakdowns.UnattributedOperatingCostUSD-0.05) > 1e-6 {
		t.Fatalf("UnattributedOperatingCostUSD = %.6f, want 0.05", repRel.Breakdowns.UnattributedOperatingCostUSD)
	}
	if repRel.CompilerWorkbench.Events != 15 || repRel.CompilerWorkbench.ReducedTokens != 4500 {
		t.Fatalf("evicted workbench rollups lost entries: %+v", repRel.CompilerWorkbench)
	}
	if len(repRel.WhyNotCompressed) != 1 || repRel.WhyNotCompressed[0].Code != ReasonPassthroughPolicy || repRel.WhyNotCompressed[0].Count != 5 {
		t.Fatalf("evicted unmetered reasons lost in WhyNotCompressed: %+v", repRel.WhyNotCompressed)
	}

	// Coverage MUST disclose dropped raw entries AND honest unmetered bypass requests!
	if repRel.Coverage.DroppedEntries == 0 || repRel.Coverage.Complete {
		t.Fatalf("expected Coverage to report dropped entries and complete=false, got %+v", repRel.Coverage)
	}
	if repRel.Coverage.MeteredRequests != 30 || repRel.Coverage.UnmeteredRequests != 5 || repRel.Coverage.TotalProxyRequests != 35 {
		t.Fatalf("unexpected Coverage counts: %+v", repRel.Coverage)
	}
	wantCovPct := RoundPct(30.0 * 100.0 / 35.0)
	if math.Abs(repRel.Coverage.MeteringCoveragePct-wantCovPct) > 0.02 {
		t.Fatalf("MeteringCoveragePct = %.2f, want %.2f", repRel.Coverage.MeteringCoveragePct, wantCovPct)
	}
}

func TestR2_DryRunLab_StateMachineAndStrategyComparisonTruthfulness(t *testing.T) {
	lab := NewDryRunLab()
	now := time.Now()

	lab.SyncPreset("local_only")
	lab.Start(now)
	snap := lab.Snapshot(now)
	if snap.ProxyMode != ProxyModeDryRun || snap.ExperimentState != ExperimentRunning {
		t.Fatalf("after Start: mode=%q state=%q", snap.ProxyMode, snap.ExperimentState)
	}

	lab.OnRequestCompleted(RequestCompleted{
		RequestID:            "dr-1",
		DryRunExperimentID:   lab.ActiveExperimentID(),
		Timestamp:            now,
		Protocol:             "anthropic",
		Mode:                 "dry_run",
		UpstreamOK:           true,
		OriginalTokens:       1000,
		SavedTokens:          250,
		LocalFastSavedTokens: 250,
		CompressionSource:    "local",
	})

	snap = lab.Snapshot(now)
	if len(snap.StrategyComparison) != 3 {
		t.Fatalf("expected 3 strategy comparison rows, got %d", len(snap.StrategyComparison))
	}
	if snap.StrategyComparison[0].Comparability != "partial_measured" || snap.StrategyComparison[1].Comparability != "measured" || snap.StrategyComparison[2].Comparability != "projected" {
		t.Fatalf("unexpected comparability labels: %+v", snap.StrategyComparison)
	}
	if snap.StrategyComparison[1].EffectivePreset != "local_only" {
		t.Fatalf("expected middle row effective_preset=local_only, got %+v", snap.StrategyComparison[1])
	}

	// Reset must preserve proxy_mode (dry_run) and set experiment_state=idle even after SyncMode(dry_run)!
	lab.Reset(now)
	lab.SyncMode(ProxyModeDryRun, now)
	snap = lab.Snapshot(now)
	if snap.ProxyMode != ProxyModeDryRun || snap.ExperimentState != ExperimentIdle {
		t.Fatalf("after Reset + SyncMode(same): mode=%q state=%q, want dry_run/idle", snap.ProxyMode, snap.ExperimentState)
	}

	// Stop -> passthrough / completed
	lab.Stop(now)
	lab.SyncMode(ProxyModePassthrough, now)
	snap = lab.Snapshot(now)
	if snap.ProxyMode != ProxyModePassthrough || snap.ExperimentState != ExperimentCompleted {
		t.Fatalf("after Stop: mode=%q state=%q, want passthrough/completed", snap.ProxyMode, snap.ExperimentState)
	}
}
