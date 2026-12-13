package telemetry

import (
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"
)

// TestR4_P201_BoundedCallIDSetRingO1EvictionAndOutOfOrderPrune verifies circular-ring O(1)
// eviction at capacity, expiry re-acceptance, and out-of-order Prune correctness.
func TestR4_P201_BoundedCallIDSetRingO1EvictionAndOutOfOrderPrune(t *testing.T) {
	set := newBoundedCallIDSet(2*time.Minute, 5)
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).Unix()

	for i := 0; i < 5; i++ {
		if !set.Accept(fmt.Sprintf("c-%d", i), base+int64(i)) {
			t.Fatalf("expected c-%d accepted", i)
		}
	}
	if set.Len() != 5 {
		t.Fatalf("len=%d want 5", set.Len())
	}
	// Duplicate within window must be rejected.
	if set.Accept("c-2", base+10) {
		t.Fatalf("expected duplicate c-2 rejected")
	}
	// Inserting 3 more unique IDs evicts oldest 3 (c-0, c-1, c-2) while keeping len==5.
	for i := 5; i < 8; i++ {
		if !set.Accept(fmt.Sprintf("c-%d", i), base+int64(i)) {
			t.Fatalf("expected c-%d accepted", i)
		}
		if set.Len() != 5 {
			t.Fatalf("post-cap len=%d want 5", set.Len())
		}
	}
	// c-3..c-7 must still be rejected as duplicates; c-0 was evicted so can be re-accepted.
	if set.Accept("c-3", base+20) || set.Accept("c-7", base+20) {
		t.Fatalf("expected retained c-3 and c-7 to remain deduplicated")
	}
	if !set.Accept("c-0", base+21) {
		t.Fatalf("expected evicted c-0 to be accepted again")
	}

	// Out-of-order older timestamp inserted, then explicit Prune clears expired entries.
	if !set.Accept("old-ooo", base-500) {
		t.Fatalf("expected old-ooo accepted")
	}
	set.Prune(base + 30)
	if !set.Accept("old-ooo", base+31) {
		t.Fatalf("expected expired out-of-order entry to be pruned and re-accepted")
	}

	// Re-acceptance after retention window expires must succeed.
	if !set.Accept("c-7", base+300) {
		t.Fatalf("expected expired c-7 to be accepted after retention window")
	}
}

// TestR4_P202_DurableCallIDDedupAcrossRollupAndRestartAndBoundedLabSet verifies:
// 1. AcceptedCallIDs persist independently of raw ModelCalls eviction and survive restart.
// 2. Both reloaded MemoryLedgerStore and seeded EventBus reject rolled-up CallIDs after restart.
// 3. DryRunLab uses boundedCallIDSet instead of an unbounded map.
func TestR4_P202_DurableCallIDDedupAcrossRollupAndRestartAndBoundedLabSet(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	path := filepath.Join(t.TempDir(), "durable-dedup-ledger.json")

	store := NewMemoryLedgerStore(50)
	store.SetMaxModelCalls(4) // Force rollup of older raw ModelCalls while keeping durable CallIDs!

	pricing := PricingSnapshot{
		CompilerInputUSDPer1M: 1.0,
		Configured:            true,
	}

	for i := 0; i < 12; i++ {
		if err := store.AppendModelCall(ModelCallCompleted{
			CallID:        fmt.Sprintf("durable-call-%d", i),
			RequestID:     fmt.Sprintf("req-%d", i),
			ClientName:    "Claude Code",
			UpstreamModel: "claude-sonnet-4-5",
			Purpose:       PurposeProxySyncCompile,
			InputTokens:   1_000_000, // $1.00 each
			Pricing:       pricing,
			PricingBasis:  PricingBasisModelSnapshot,
			Timestamp:     now.Add(-time.Duration(20-i) * time.Minute),
		}); err != nil {
			t.Fatalf("AppendModelCall %d: %v", i, err)
		}
	}
	if store.ModelCallCount() > 4 {
		t.Fatalf("expected raw ModelCalls capped at <=4 after rollup, got %d", store.ModelCallCount())
	}
	if store.DedupSize() != 12 {
		t.Fatalf("expected durable dedup set to retain all 12 accepted CallIDs independently of raw rollup, got %d", store.DedupSize())
	}

	if err := store.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// Simulate fresh process restart: reload ledger with small raw cap AND seed EventBus.
	reloaded := NewMemoryLedgerStore(50)
	reloaded.SetMaxModelCalls(4)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if reloaded.DedupSize() != 12 {
		t.Fatalf("expected reloaded dedup set to restore all 12 CallIDs (including rolled-up), got %d", reloaded.DedupSize())
	}

	bus := NewEventBus()
	sess := NewSessionLedgerStore()
	statelessHits := 0
	bus.Subscribe(reloaded)
	bus.Subscribe(sess)
	bus.Subscribe(funcEventSink{onModelCall: func(ModelCallCompleted) { statelessHits++ }})
	bus.SeedCallIDs(reloaded.AcceptedCallIDs())

	// Replay a ROLLED-UP CallID (durable-call-0 was evicted from raw ModelCalls before restart!).
	replayed := ModelCallCompleted{
		CallID:        "durable-call-0",
		RequestID:     "req-0",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4-5",
		Purpose:       PurposeProxySyncCompile,
		InputTokens:   1_000_000,
		Pricing:       pricing,
		PricingBasis:  PricingBasisModelSnapshot,
		Timestamp:     now.Add(-20 * time.Minute),
	}
	bus.EmitModelCallCompleted(replayed)
	_ = reloaded.AppendModelCall(replayed)

	if statelessHits != 0 {
		t.Fatalf("seeded EventBus failed to reject rolled-up CallID after restart: statelessHits=%d", statelessHits)
	}
	if st := sess.TotalsStructSnapshot(); st.CompilerCalls != 0 || st.CompilerCostUSD != 0 {
		t.Fatalf("sessionLedger unexpectedly accepted replayed rolled-up CallID: %+v", st)
	}
	rep, err := reloaded.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.NetSavings.CompilerCostUSD-12.0) > 1e-6 {
		t.Fatalf("replayed rolled-up CallID double-counted after restart: got %.6f want 12.0", rep.NetSavings.CompilerCostUSD)
	}

	// Verify DryRunLab CallID set is bounded via boundedCallIDSet.
	lab := NewDryRunLab()
	lab.Start(now)
	lab.seenDryRunCallIDs.Configure(DefaultLedgerRetention, 5)
	expID := lab.ActiveExperimentID()
	for i := 0; i < 15; i++ {
		lab.OnModelCallCompleted(ModelCallCompleted{
			CallID:             fmt.Sprintf("dr-call-%d", i),
			DryRunExperimentID: expID,
			Purpose:            PurposeDryRunCompile,
			InputTokens:        100_000,
			Pricing:            pricing,
			PricingBasis:       PricingBasisModelSnapshot,
			Timestamp:          now.Add(time.Duration(i) * time.Second),
		})
	}
	if got := lab.seenDryRunCallIDs.Len(); got > 5 {
		t.Fatalf("DryRunLab seenDryRunCallIDs exceeded bound 5: got %d", got)
	}
}

// TestR4_P203_CrossWindowGroupedNetReconciliation reproduces the exact cross-window scenario
// (11:59:59 compiler call + 12:00:02 request completion) and verifies exact grouped reconciliation
// in BOTH windows (and across rollup + restart) without negative clamping.
func TestR4_P203_CrossWindowGroupedNetReconciliation(t *testing.T) {
	boundary := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	callTS := boundary.Add(-1 * time.Second) // 11:59:59
	reqTS := boundary.Add(2 * time.Second)   // 12:00:02

	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M: 5.0,
		CompilerInputUSDPer1M: 2.0,
		Configured:            true,
	}

	verifyStore := func(label string, st *MemoryLedgerStore) {
		t.Helper()
		// Window 1: [12:00:00, 13:00:00) -> call at 11:59:59 is BEFORE window; request at 12:00:02 is IN window.
		// ResolveRangeWindow("1h", 12:59:00) aligns end=13:00:00, start=12:00:00.
		repNew, err := st.QueryReport("1h", boundary.Add(59*time.Minute))
		if err != nil {
			t.Fatalf("%s QueryReport(new): %v", label, err)
		}
		if repNew.Start != boundary.Unix() {
			t.Fatalf("%s expected new window start=%d, got %d", label, boundary.Unix(), repNew.Start)
		}
		if math.Abs(repNew.NetSavings.ProxyGrossSavedUSD-0.05) > 1e-6 ||
			math.Abs(repNew.NetSavings.CompilerCostUSD-0.0) > 1e-6 ||
			math.Abs(repNew.NetSavings.NetSavedUSD-0.05) > 1e-6 {
			t.Fatalf("%s new window NetSavings mismatch: %+v", label, repNew.NetSavings)
		}
		if math.Abs(repNew.Breakdowns.UnattributedOperatingCostUSD) > 1e-6 {
			t.Fatalf("%s new window unattributed=%.6f want 0", label, repNew.Breakdowns.UnattributedOperatingCostUSD)
		}
		var sumModelNew, sumClientNew float64
		for _, r := range repNew.Breakdowns.ByUpstreamModel {
			sumModelNew += r.NetSavedUSD
		}
		for _, r := range repNew.Breakdowns.ByClient {
			sumClientNew += r.NetSavedUSD
		}
		if math.Abs((sumModelNew-repNew.Breakdowns.UnattributedOperatingCostUSD)-repNew.NetSavings.NetSavedUSD) > 1e-5 {
			t.Fatalf("%s new window model reconciliation broken: sumModel=%.6f - unattr=%.6f != net=%.6f",
				label, sumModelNew, repNew.Breakdowns.UnattributedOperatingCostUSD, repNew.NetSavings.NetSavedUSD)
		}
		if math.Abs((sumClientNew-repNew.Breakdowns.UnattributedOperatingCostUSD)-repNew.NetSavings.NetSavedUSD) > 1e-5 {
			t.Fatalf("%s new window client reconciliation broken: sumClient=%.6f - unattr=%.6f != net=%.6f",
				label, sumClientNew, repNew.Breakdowns.UnattributedOperatingCostUSD, repNew.NetSavings.NetSavedUSD)
		}

		// Window 2: [11:00:00, 12:00:00) -> call at 11:59:59 is IN window; request at 12:00:02 is AFTER window.
		// ResolveRangeWindow("1h", 11:59:00) aligns end=12:00:00, start=11:00:00.
		repPrev, err := st.QueryReport("1h", boundary.Add(-1*time.Minute))
		if err != nil {
			t.Fatalf("%s QueryReport(prev): %v", label, err)
		}
		if repPrev.End != boundary.Unix() {
			t.Fatalf("%s expected prev window end=%d, got %d", label, boundary.Unix(), repPrev.End)
		}
		if math.Abs(repPrev.NetSavings.CompilerCostUSD-0.02) > 1e-6 ||
			math.Abs(repPrev.NetSavings.NetSavedUSD-(-0.02)) > 1e-6 {
			t.Fatalf("%s prev window NetSavings mismatch: %+v", label, repPrev.NetSavings)
		}
		var sumModelPrev, sumClientPrev float64
		for _, r := range repPrev.Breakdowns.ByUpstreamModel {
			sumModelPrev += r.NetSavedUSD
		}
		for _, r := range repPrev.Breakdowns.ByClient {
			sumClientPrev += r.NetSavedUSD
		}
		if math.Abs((sumModelPrev-repPrev.Breakdowns.UnattributedOperatingCostUSD)-repPrev.NetSavings.NetSavedUSD) > 1e-5 {
			t.Fatalf("%s prev window model reconciliation broken: sumModel=%.6f - unattr=%.6f != net=%.6f",
				label, sumModelPrev, repPrev.Breakdowns.UnattributedOperatingCostUSD, repPrev.NetSavings.NetSavedUSD)
		}
		if math.Abs((sumClientPrev-repPrev.Breakdowns.UnattributedOperatingCostUSD)-repPrev.NetSavings.NetSavedUSD) > 1e-5 {
			t.Fatalf("%s prev window client reconciliation broken: sumClient=%.6f - unattr=%.6f != net=%.6f",
				label, sumClientPrev, repPrev.Breakdowns.UnattributedOperatingCostUSD, repPrev.NetSavings.NetSavedUSD)
		}
	}

	rawStore := NewMemoryLedgerStore(100)
	_ = rawStore.AppendModelCall(ModelCallCompleted{
		CallID:        "cross-call-1",
		RequestID:     "cross-req-1",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4-5",
		Purpose:       PurposeProxySyncCompile,
		InputTokens:   10_000, // 10k * $2/1M = $0.02
		Pricing:       pricing,
		PricingBasis:  PricingBasisModelSnapshot,
		Timestamp:     callTS,
	})
	_ = rawStore.AppendRequest(RequestCompleted{
		RequestID:           "cross-req-1",
		Timestamp:           reqTS,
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
		OriginalTokens:      20_000,
		SentTokens:          10_000,
		SavedTokens:         10_000, // 10k * $5/1M = $0.05 gross
		ModelCallsAccounted: true,
		CompilerCostUSD:     0.02,
		PricingSnapshot:     pricing,
		PricingBasis:        PricingBasisModelSnapshot,
	})
	verifyStore("raw", rawStore)

	// Also verify when both events are rolled up into minute buckets!
	rolledStore := NewMemoryLedgerStore(1)
	rolledStore.SetMaxModelCalls(1)
	_ = rolledStore.AppendModelCall(ModelCallCompleted{
		CallID:        "cross-call-1",
		RequestID:     "cross-req-1",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4-5",
		Purpose:       PurposeProxySyncCompile,
		InputTokens:   10_000,
		Pricing:       pricing,
		PricingBasis:  PricingBasisModelSnapshot,
		Timestamp:     callTS,
	})
	// Push 1 later call outside both windows to force eviction of cross-call-1 into rollup!
	_ = rolledStore.AppendModelCall(ModelCallCompleted{
		CallID:        "cross-call-filler",
		Purpose:       PurposeProxyAsyncWarmup,
		InputTokens:   1_000,
		Pricing:       pricing,
		PricingBasis:  PricingBasisModelSnapshot,
		Timestamp:     boundary.Add(2 * time.Hour),
	})
	_ = rolledStore.AppendRequest(RequestCompleted{
		RequestID:           "cross-req-1",
		Timestamp:           reqTS,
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
		OriginalTokens:      20_000,
		SentTokens:          10_000,
		SavedTokens:         10_000,
		ModelCallsAccounted: true,
		CompilerCostUSD:     0.02,
		PricingSnapshot:     pricing,
		PricingBasis:        PricingBasisModelSnapshot,
	})
	_ = rolledStore.AppendRequest(RequestCompleted{
		RequestID:      "cross-req-filler",
		Timestamp:      boundary.Add(2 * time.Hour),
		Protocol:       "anthropic",
		ClientName:     "Claude Code",
		UpstreamModel:  "claude-sonnet-4-5",
		Outcome:        "passthrough",
		Mode:           "live",
		UpstreamOK:     true,
		OriginalTokens: 100,
		SentTokens:     100,
	})
	verifyStore("rolled", rolledStore)
}

// TestR4_P204_GranularLedgerCoverageDetailEvictionCounts verifies LedgerCoverage distinguishes
// aggregate completeness from request, model-call, and workbench raw detail eviction.
func TestR4_P204_GranularLedgerCoverageDetailEvictionCounts(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	pricing := PricingSnapshot{CompilerInputUSDPer1M: 1.0, Configured: true}

	// 1. Model-call-only eviction MUST flip complete=false while aggregate_complete=true & request_detail_dropped=0.
	mcStore := NewMemoryLedgerStore(100)
	mcStore.SetMaxModelCalls(3)
	for i := 0; i < 6; i++ {
		_ = mcStore.AppendModelCall(ModelCallCompleted{
			CallID:       fmt.Sprintf("mc-evict-%d", i),
			Purpose:      PurposeProxyAsyncWarmup,
			InputTokens:  1000,
			Pricing:      pricing,
			PricingBasis: PricingBasisModelSnapshot,
			Timestamp:    now.Add(-time.Duration(10-i) * time.Minute),
		})
	}
	repMC, err := mcStore.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if repMC.Coverage.Complete || !repMC.Coverage.AggregateComplete {
		t.Fatalf("model-call eviction coverage flags wrong: complete=%v aggregate_complete=%v", repMC.Coverage.Complete, repMC.Coverage.AggregateComplete)
	}
	if repMC.Coverage.RequestDetailDropped != 0 || repMC.Coverage.ModelCallDetailDropped != 3 || repMC.Coverage.WorkbenchDetailDropped != 0 {
		t.Fatalf("unexpected model-call eviction dropped counts: %+v", repMC.Coverage)
	}

	// 2. Workbench-only eviction MUST flip complete=false while aggregate_complete=true & workbench_detail_dropped>0.
	wbStore := NewMemoryLedgerStore(100)
	wbStore.SetMaxCompiles(2)
	for i := 0; i < 5; i++ {
		_ = wbStore.AppendCompile(CompileCompleted{
			Timestamp:      now.Add(-time.Duration(10-i) * time.Minute),
			OriginalTokens: 500,
			CompiledTokens: 300,
			ReducedTokens:  200,
		})
	}
	repWB, err := wbStore.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if repWB.Coverage.Complete || !repWB.Coverage.AggregateComplete {
		t.Fatalf("workbench eviction coverage flags wrong: complete=%v aggregate_complete=%v", repWB.Coverage.Complete, repWB.Coverage.AggregateComplete)
	}
	if repWB.Coverage.RequestDetailDropped != 0 || repWB.Coverage.ModelCallDetailDropped != 0 || repWB.Coverage.WorkbenchDetailDropped != 3 {
		t.Fatalf("unexpected workbench eviction dropped counts: %+v", repWB.Coverage)
	}
	if repWB.CompilerWorkbench.Events != 5 || repWB.CompilerWorkbench.ReducedTokens != 1000 {
		t.Fatalf("workbench aggregate totals lost entries: %+v", repWB.CompilerWorkbench)
	}
}

// TestR4_P205_DryRunLabStrictExperimentIsolationUntaggedAndStandalone verifies empty or
// standalone DryRunExperimentIDs can never attach to a managed Dry-Run experiment, and
// generic SyncMode reactivation after Stop generates a fresh experiment ID.
func TestR4_P205_DryRunLabStrictExperimentIsolationUntaggedAndStandalone(t *testing.T) {
	lab := NewDryRunLab()
	now := time.Now()
	pricing := PricingSnapshot{ConsumerInputUSDPer1M: 5.0, CompilerInputUSDPer1M: 1.0, Configured: true}

	// Start Experiment B.
	lab.Start(now)
	expB := lab.ActiveExperimentID()
	if expB == "" {
		t.Fatalf("expected non-empty Experiment B session ID")
	}

	// Untagged ("") and standalone ("standalone-1") events MUST be rejected!
	for _, badID := range []string{"", "standalone-1", "dr-other-99"} {
		lab.OnModelCallCompleted(ModelCallCompleted{
			CallID:             "bad-call-" + badID,
			DryRunExperimentID: badID,
			Purpose:            PurposeDryRunCompile,
			InputTokens:        1_000_000,
			Pricing:            pricing,
			PricingBasis:       PricingBasisModelSnapshot,
			Timestamp:          now,
		})
		lab.OnRequestCompleted(RequestCompleted{
			RequestID:          "bad-req-" + badID,
			DryRunExperimentID: badID,
			Mode:               "dry_run",
			UpstreamOK:         true,
			OriginalTokens:     5000,
			SavedTokens:        2000,
			PricingSnapshot:    pricing,
			Timestamp:          now,
		})
	}
	snap := lab.Snapshot(now)
	if snap.ObservedRequests != 0 || snap.EstimatedCompilerCostUSD != 0 {
		t.Fatalf("R4-P2-05 violation: untagged/standalone events leaked into Experiment B: %+v", snap)
	}

	// Matching Experiment B event is accepted.
	lab.OnRequestCompleted(RequestCompleted{
		RequestID:          "good-req-b",
		DryRunExperimentID: expB,
		Mode:               "dry_run",
		UpstreamOK:         true,
		OriginalTokens:     4000,
		SavedTokens:        1000,
		PricingSnapshot:    pricing,
		Timestamp:          now,
	})
	if snap := lab.Snapshot(now); snap.ObservedRequests != 1 || snap.PotentialSavedTokens != 1000 {
		t.Fatalf("expected Experiment B to accept matching event: %+v", snap)
	}

	// Stop -> generic SyncMode(passthrough) -> SyncMode(dry_run) MUST mint a fresh experiment ID!
	lab.Stop(now.Add(time.Second))
	lab.SyncMode(ProxyModePassthrough, now.Add(2*time.Second))
	lab.SyncMode(ProxyModeDryRun, now.Add(3*time.Second))
	expC := lab.ActiveExperimentID()
	if expC == "" || expC == expB {
		t.Fatalf("expected SyncMode reactivation after Stop to mint new experiment ID: expB=%q expC=%q", expB, expC)
	}
	if snap := lab.Snapshot(now.Add(4 * time.Second)); snap.ObservedRequests != 0 {
		t.Fatalf("expected reactivated experiment to start with clean counters, got %+v", snap)
	}
}

// TestR4_P210_QueryByRequestIDOperatingCostKnownZeroVsUnknown verifies QueryByRequestID
// distinguishes an observed $0.00 local model rate from unknown pricing metadata.
func TestR4_P210_QueryByRequestIDOperatingCostKnownZeroVsUnknown(t *testing.T) {
	store := NewMemoryLedgerStore(100)
	now := time.Now()

	// 1. Explicit $0.00 local compiler rate -> CompilerCostKnown=true, CostUSD=0.
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-local-zero",
		RequestID:    "req-local-zero",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  20_000,
		OutputTokens: 2_000,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 0, CompilerOutputUSDPer1M: 0, Configured: true},
		CostUSD:      0,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	lookupZero := store.QueryByRequestID("req-local-zero")
	if !lookupZero.Found || !lookupZero.OperatingCost.CompilerCostKnown || lookupZero.OperatingCost.CompilerCostUSD != 0 {
		t.Fatalf("expected explicit $0.00 local rate to report CompilerCostKnown=true & CostUSD=0, got %+v", lookupZero.OperatingCost)
	}

	// 2. Unconfigured unknown pricing -> CompilerCostKnown=false.
	_ = store.AppendModelCall(ModelCallCompleted{
		CallID:       "call-unknown-price",
		RequestID:    "req-unknown-price",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  20_000,
		OutputTokens: 2_000,
		Pricing:      PricingSnapshot{},
		CostUSD:      0,
		PricingBasis: PricingBasisUnknown,
		Timestamp:    now,
	})
	lookupUnknown := store.QueryByRequestID("req-unknown-price")
	if !lookupUnknown.Found || lookupUnknown.OperatingCost.CompilerCostKnown {
		t.Fatalf("expected unknown pricing call to report CompilerCostKnown=false, got %+v", lookupUnknown.OperatingCost)
	}
}
