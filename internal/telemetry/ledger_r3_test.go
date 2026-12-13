package telemetry

import (
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestR3_AP101_ConcurrentAppendEvictSaveReloadReconciliation stress-tests A-P1-01 under -race:
// small capacity, repeated evictions into the SAME minute bucket, concurrent appends + concurrent
// SaveWithStatus() calls, followed by reload and complete totals + breakdown reconciliation.
func TestR3_AP101_ConcurrentAppendEvictSaveReloadReconciliation(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	sameMinuteTS := now.Add(-5 * time.Minute)
	path := filepath.Join(t.TempDir(), "concurrent-ledger.json")

	bounded := NewMemoryLedgerStore(8)
	bounded.maxModelCalls = 12
	bounded.SetMaxCompiles(6)

	ref := NewMemoryLedgerStore(5000)
	ref.maxModelCalls = 5000
	ref.SetMaxCompiles(5000)

	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M:  6.0,
		CompilerInputUSDPer1M:  0.50,
		CompilerOutputUSDPer1M: 1.00,
		Configured:             true,
	}

	const workers = 4
	const perWorker = 25
	var refMu sync.Mutex
	var wg sync.WaitGroup
	stopSave := make(chan struct{})
	var saveWG sync.WaitGroup

	// Concurrent SaveWithStatus loop exercising map serialization while evictions mutate rollup maps.
	saveWG.Add(1)
	go func() {
		defer saveWG.Done()
		for {
			select {
			case <-stopSave:
				return
			default:
				if _, err := bounded.SaveWithStatus(path); err != nil {
					t.Errorf("concurrent SaveWithStatus failed: %v", err)
					return
				}
			}
		}
	}()

	clients := []string{"Claude Code", "Codex", "Gemini CLI"}
	models := []string{"claude-sonnet-4-5", "gpt-4o", "gemini-2.5-pro"}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				seq := workerID*perWorker + i
				client := clients[seq%len(clients)]
				model := models[seq%len(models)]
				reqID := fmt.Sprintf("r3-c-%d-%d", workerID, i)

				var reqEvt RequestCompleted
				var callEvt *ModelCallCompleted
				switch i % 5 {
				case 0, 1: // Adopted metered live
					reqEvt = RequestCompleted{
						RequestID:           reqID,
						Timestamp:           sameMinuteTS,
						Protocol:            "anthropic",
						ClientName:          client,
						UpstreamModel:       model,
						Outcome:             "adopted",
						Mode:                "live",
						Strategy:            "llm",
						CompressionSource:   "llm",
						UpstreamOK:          true,
						UpstreamStatus:      200,
						ReasonCode:          ReasonAdoptedLLM,
						OriginalTokens:      4000,
						SentTokens:          2500,
						SavedTokens:         1500,
						ModelCallsAccounted: true,
						CompilerCostUSD:     0.002,
						PricingSnapshot:     pricing,
						PricingBasis:        PricingBasisModelSnapshot,
					}
					mc := ModelCallCompleted{
						CallID:        "call-sync-" + reqID,
						RequestID:     reqID,
						ClientName:    client,
						UpstreamModel: model,
						Purpose:       PurposeProxySyncCompile,
						Profile:       "main",
						Model:         "deepseek-chat",
						InputTokens:   4000,
						Pricing:       pricing,
						PricingBasis:  PricingBasisModelSnapshot,
						Timestamp:     sameMinuteTS,
					}
					callEvt = &mc
				case 2: // Passthrough metered live
					reqEvt = RequestCompleted{
						RequestID:         reqID,
						Timestamp:         sameMinuteTS,
						Protocol:          "openai",
						ClientName:        client,
						UpstreamModel:     model,
						Outcome:           "passthrough",
						Mode:              "live",
						Strategy:          "rate_limited",
						CompressionSource: "passthrough",
						UpstreamOK:        true,
						UpstreamStatus:    200,
						ReasonCode:        ReasonRateLimited,
						OriginalTokens:    2000,
						SentTokens:        2000,
						SavedTokens:       0,
						PricingSnapshot:   pricing,
						PricingBasis:      PricingBasisModelSnapshot,
					}
				case 3: // Unmetered bypass live
					reqEvt = RequestCompleted{
						RequestID:      reqID,
						Timestamp:      sameMinuteTS,
						Protocol:       "anthropic",
						ClientName:     client,
						Outcome:        "bypass",
						Mode:           "live",
						Strategy:       "bypass",
						Unmetered:      true,
						UpstreamOK:     true,
						UpstreamStatus: 200,
						ReasonCode:     ReasonPassthroughPolicy,
					}
				case 4: // Standalone async warmup + manual workbench compile
					mc := ModelCallCompleted{
						CallID:       "call-warmup-" + reqID,
						JobID:        "job-" + reqID,
						Purpose:      PurposeProxyAsyncWarmup,
						Profile:      "main",
						Model:        "deepseek-chat",
						InputTokens:  2000,
						Pricing:      pricing,
						PricingBasis: PricingBasisModelSnapshot,
						Timestamp:    sameMinuteTS,
					}
					callEvt = &mc
					compEvt := CompileCompleted{
						Timestamp:      sameMinuteTS,
						OriginalTokens: 1000,
						CompiledTokens: 600,
						ReducedTokens:  400,
					}
					_ = bounded.AppendCompile(compEvt)
					refMu.Lock()
					_ = ref.AppendCompile(compEvt)
					refMu.Unlock()
				}

				if callEvt != nil {
					_ = bounded.AppendModelCall(*callEvt)
					refMu.Lock()
					_ = ref.AppendModelCall(*callEvt)
					refMu.Unlock()
				}
				if reqEvt.RequestID != "" {
					_ = bounded.AppendRequest(reqEvt)
					refMu.Lock()
					_ = ref.AppendRequest(reqEvt)
					refMu.Unlock()
				}
			}
		}(w)
	}
	wg.Wait()
	close(stopSave)
	saveWG.Wait()

	if err := bounded.Save(path); err != nil {
		t.Fatalf("final Save failed: %v", err)
	}
	reloaded := NewMemoryLedgerStore(8)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load reloaded ledger failed: %v", err)
	}

	repRef, err := ref.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	repRel, err := reloaded.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}

	assertReportsReconcile(t, repRel, repRef)
}

func assertReportsReconcile(t *testing.T, got, want LedgerReport) {
	t.Helper()
	if got.ProxyActual != want.ProxyActual {
		t.Fatalf("ProxyActual mismatch:\ngot =%+v\nwant=%+v", got.ProxyActual, want.ProxyActual)
	}
	if got.CompilerWorkbench != want.CompilerWorkbench {
		t.Fatalf("CompilerWorkbench mismatch:\ngot =%+v\nwant=%+v", got.CompilerWorkbench, want.CompilerWorkbench)
	}
	if got.DryRunPotential != want.DryRunPotential {
		t.Fatalf("DryRunPotential mismatch:\ngot =%+v\nwant=%+v", got.DryRunPotential, want.DryRunPotential)
	}
	if math.Abs(got.NetSavings.ProxyGrossSavedUSD-want.NetSavings.ProxyGrossSavedUSD) > 1e-5 ||
		math.Abs(got.NetSavings.CompilerCostUSD-want.NetSavings.CompilerCostUSD) > 1e-5 ||
		math.Abs(got.NetSavings.ValidatorCostUSD-want.NetSavings.ValidatorCostUSD) > 1e-5 ||
		math.Abs(got.NetSavings.NetSavedUSD-want.NetSavings.NetSavedUSD) > 1e-5 {
		t.Fatalf("NetSavings mismatch:\ngot =%+v\nwant=%+v", got.NetSavings, want.NetSavings)
	}
	if got.Breakdowns.ByCompressionSource != want.Breakdowns.ByCompressionSource {
		t.Fatalf("ByCompressionSource mismatch:\ngot =%+v\nwant=%+v", got.Breakdowns.ByCompressionSource, want.Breakdowns.ByCompressionSource)
	}
	if got.Breakdowns.ByCacheStatus != want.Breakdowns.ByCacheStatus {
		t.Fatalf("ByCacheStatus mismatch:\ngot =%+v\nwant=%+v", got.Breakdowns.ByCacheStatus, want.Breakdowns.ByCacheStatus)
	}
	if math.Abs(got.Breakdowns.UnattributedOperatingCostUSD-want.Breakdowns.UnattributedOperatingCostUSD) > 1e-5 {
		t.Fatalf("UnattributedOperatingCostUSD mismatch: got=%.6f want=%.6f", got.Breakdowns.UnattributedOperatingCostUSD, want.Breakdowns.UnattributedOperatingCostUSD)
	}
	if len(got.Breakdowns.ByClient) != len(want.Breakdowns.ByClient) {
		t.Fatalf("ByClient len mismatch: got=%+v want=%+v", got.Breakdowns.ByClient, want.Breakdowns.ByClient)
	}
	var sumClientNet float64
	for i := range got.Breakdowns.ByClient {
		if got.Breakdowns.ByClient[i].Key != want.Breakdowns.ByClient[i].Key ||
			got.Breakdowns.ByClient[i].Requests != want.Breakdowns.ByClient[i].Requests ||
			got.Breakdowns.ByClient[i].SavedTokens != want.Breakdowns.ByClient[i].SavedTokens ||
			math.Abs(got.Breakdowns.ByClient[i].NetSavedUSD-want.Breakdowns.ByClient[i].NetSavedUSD) > 1e-5 {
			t.Fatalf("ByClient[%d] mismatch:\ngot =%+v\nwant=%+v", i, got.Breakdowns.ByClient[i], want.Breakdowns.ByClient[i])
		}
		sumClientNet += got.Breakdowns.ByClient[i].NetSavedUSD
	}
	var sumModelNet float64
	if len(got.Breakdowns.ByUpstreamModel) != len(want.Breakdowns.ByUpstreamModel) {
		t.Fatalf("ByUpstreamModel len mismatch: got=%+v want=%+v", got.Breakdowns.ByUpstreamModel, want.Breakdowns.ByUpstreamModel)
	}
	for i := range got.Breakdowns.ByUpstreamModel {
		if got.Breakdowns.ByUpstreamModel[i].Key != want.Breakdowns.ByUpstreamModel[i].Key ||
			got.Breakdowns.ByUpstreamModel[i].Requests != want.Breakdowns.ByUpstreamModel[i].Requests ||
			got.Breakdowns.ByUpstreamModel[i].SavedTokens != want.Breakdowns.ByUpstreamModel[i].SavedTokens ||
			math.Abs(got.Breakdowns.ByUpstreamModel[i].NetSavedUSD-want.Breakdowns.ByUpstreamModel[i].NetSavedUSD) > 1e-5 {
			t.Fatalf("ByUpstreamModel[%d] mismatch:\ngot =%+v\nwant=%+v", i, got.Breakdowns.ByUpstreamModel[i], want.Breakdowns.ByUpstreamModel[i])
		}
		sumModelNet += got.Breakdowns.ByUpstreamModel[i].NetSavedUSD
	}
	// Exact reconciliation invariant (A-P2-01): sum(grouped net) - unattributed == total net_saved_usd!
	if math.Abs((sumModelNet-got.Breakdowns.UnattributedOperatingCostUSD)-got.NetSavings.NetSavedUSD) > 1e-4 {
		t.Fatalf("model breakdown net reconciliation failed: sumModel=%.6f - unattributed=%.6f != net=%.6f",
			sumModelNet, got.Breakdowns.UnattributedOperatingCostUSD, got.NetSavings.NetSavedUSD)
	}
	if math.Abs((sumClientNet-got.Breakdowns.UnattributedOperatingCostUSD)-got.NetSavings.NetSavedUSD) > 1e-4 {
		t.Fatalf("client breakdown net reconciliation failed: sumClient=%.6f - unattributed=%.6f != net=%.6f",
			sumClientNet, got.Breakdowns.UnattributedOperatingCostUSD, got.NetSavings.NetSavedUSD)
	}
	if len(got.WhyNotCompressed) != len(want.WhyNotCompressed) {
		t.Fatalf("WhyNotCompressed len mismatch:\ngot =%+v\nwant=%+v", got.WhyNotCompressed, want.WhyNotCompressed)
	}
	for i := range got.WhyNotCompressed {
		if got.WhyNotCompressed[i] != want.WhyNotCompressed[i] {
			t.Fatalf("WhyNotCompressed[%d] mismatch:\ngot =%+v\nwant=%+v", i, got.WhyNotCompressed[i], want.WhyNotCompressed[i])
		}
	}
}

// TestR3_AP202_UniversalBoundedCallIDDedupAcrossAllSubscribers verifies that EventBus deduplicates
// CallIDs ONCE before fan-out (so even a subscriber without internal dedup never double-counts)
// and bounds/prunes retained CallIDs by retention window and cap.
func TestR3_AP202_UniversalBoundedCallIDDedupAcrossAllSubscribers(t *testing.T) {
	type countingSink struct {
		calls int
		usd   float64
	}
	// Inline sink with ZERO internal CallID dedup (models savingsBucketSink).
	sink := &countingSink{}
	bus := NewEventBus()
	ledger := NewMemoryLedgerStore(100)
	sess := NewSessionLedgerStore()
	lab := NewDryRunLab()
	now := time.Now()
	lab.Start(now)

	bus.Subscribe(ledger)
	bus.Subscribe(sess)
	bus.Subscribe(lab)
	bus.Subscribe(funcEventSink{
		onModelCall: func(evt ModelCallCompleted) {
			sink.calls++
			sink.usd += evt.CostUSD
		},
	})

	evt := ModelCallCompleted{
		CallID:       "universal-call-1",
		RequestID:    "req-1",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  1_000_000,
		Pricing:      PricingSnapshot{CompilerInputUSDPer1M: 1.5, Configured: true},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	}
	bus.EmitModelCallCompleted(evt)
	bus.EmitModelCallCompleted(evt)
	bus.EmitModelCallCompleted(evt)

	if sink.calls != 1 || math.Abs(sink.usd-1.5) > 1e-6 {
		t.Fatalf("universal EventBus dedup failed for stateless subscriber: calls=%d usd=%.6f", sink.calls, sink.usd)
	}
	if ledger.ModelCallCount() != 1 {
		t.Fatalf("ledger ModelCallCount=%d, want 1", ledger.ModelCallCount())
	}
	if st := sess.TotalsStructSnapshot(); st.CompilerCalls != 1 || math.Abs(st.CompilerCostUSD-1.5) > 1e-6 {
		t.Fatalf("sessionLedger double-counted duplicate CallID: %+v", st)
	}

	// Verify bounded size and expiry pruning.
	bus.SetCallIDDedupConfig(2*time.Minute, 10)
	baseTS := now.Add(-10 * time.Minute)
	for i := 0; i < 25; i++ {
		bus.EmitModelCallCompleted(ModelCallCompleted{
			CallID:      fmt.Sprintf("old-call-%d", i),
			Purpose:     PurposeProxyAsyncWarmup,
			InputTokens: 100,
			Timestamp:   baseTS.Add(time.Duration(i) * time.Second),
		})
	}
	if sz := bus.DedupSize(); sz > 10 {
		t.Fatalf("EventBus dedup set exceeded maxEntries=10: got %d", sz)
	}
	bus.PruneCallIDs(now)
	if sz := bus.DedupSize(); sz > 1 {
		t.Fatalf("expected expired CallIDs to be pruned relative to now, remaining=%d", sz)
	}
}

type funcEventSink struct {
	onReq       func(RequestCompleted)
	onComp      func(CompileCompleted)
	onModelCall func(ModelCallCompleted)
}

func (f funcEventSink) OnRequestCompleted(evt RequestCompleted) {
	if f.onReq != nil {
		f.onReq(evt)
	}
}
func (f funcEventSink) OnCompileCompleted(evt CompileCompleted) {
	if f.onComp != nil {
		f.onComp(evt)
	}
}
func (f funcEventSink) OnModelCallCompleted(evt ModelCallCompleted) {
	if f.onModelCall != nil {
		f.onModelCall(evt)
	}
}

// TestR3_AP203_SaveWithStatusCleanNoOp verifies SaveWithStatus distinguishes clean no-op saves
// (wrote=false, err=nil) from real disk writes (wrote=true, err=nil).
func TestR3_AP203_SaveWithStatusCleanNoOp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	store := NewMemoryLedgerStore(50)

	if wrote, err := store.SaveWithStatus(path); err != nil || wrote {
		t.Fatalf("clean store SaveWithStatus = (wrote=%v, err=%v), want (false, nil)", wrote, err)
	}
	_ = store.AppendRequest(RequestCompleted{
		RequestID:      "r-save-1",
		Timestamp:      time.Now(),
		Protocol:       "anthropic",
		Mode:           "live",
		UpstreamOK:     true,
		OriginalTokens: 500,
		SentTokens:     400,
		SavedTokens:    100,
	})
	if wrote, err := store.SaveWithStatus(path); err != nil || !wrote {
		t.Fatalf("dirty store SaveWithStatus = (wrote=%v, err=%v), want (true, nil)", wrote, err)
	}
	if wrote, err := store.SaveWithStatus(path); err != nil || wrote {
		t.Fatalf("subsequent clean SaveWithStatus = (wrote=%v, err=%v), want (false, nil)", wrote, err)
	}
}

// TestR3_AP205_DryRunPotentialUSDAndUnavailablePricing verifies potential USD fields on Dry-Run
// requests while keeping realized USD strictly zero, and nil/unavailable when pricing is absent.
func TestR3_AP205_DryRunPotentialUSDAndUnavailablePricing(t *testing.T) {
	pricedEvt := RequestCompleted{
		RequestID:           "dry-priced",
		Timestamp:           time.Now(),
		Protocol:            "anthropic",
		Mode:                "dry_run",
		UpstreamOK:          true,
		OriginalTokens:      100_000,
		SavedTokens:         40_000,
		ModelCallsAccounted: true,
		CompilerCostUSD:     0.02,
		ValidatorCostUSD:    0.01,
		PricingSnapshot:     PricingSnapshot{ConsumerInputUSDPer1M: 3.0, Configured: true},
		PricingBasis:        PricingBasisModelSnapshot,
	}
	m := pricedEvt.BuildMetering()
	if !m.PricingAvailable || m.PotentialGrossSavedUSD == nil || m.PotentialNetSavedUSD == nil {
		t.Fatalf("expected priced dry-run metering to populate potential USD: %+v", m)
	}
	if m.GrossSavedUSD != 0 || m.NetSavedUSD != 0 {
		t.Fatalf("dry-run realized USD must remain 0: gross=%.6f net=%.6f", m.GrossSavedUSD, m.NetSavedUSD)
	}
	// Potential gross = 40,000 * $3/1M = $0.12; net = $0.12 - $0.03 = $0.09
	if math.Abs(*m.PotentialGrossSavedUSD-0.12) > 1e-6 || math.Abs(*m.PotentialNetSavedUSD-0.09) > 1e-6 {
		t.Fatalf("unexpected dry-run potential USD: gross=%.6f net=%.6f", *m.PotentialGrossSavedUSD, *m.PotentialNetSavedUSD)
	}

	unpricedEvt := RequestCompleted{
		RequestID:      "dry-unpriced",
		Timestamp:      time.Now(),
		Protocol:       "anthropic",
		Mode:           "dry_run",
		UpstreamOK:     true,
		OriginalTokens: 100_000,
		SavedTokens:    40_000,
		PricingBasis:   PricingBasisUnknown,
	}
	mu := unpricedEvt.BuildMetering()
	if mu.PricingAvailable || mu.PotentialGrossSavedUSD != nil || mu.PotentialNetSavedUSD != nil {
		t.Fatalf("expected unpriced dry-run metering to omit potential USD and set pricing_available=false: %+v", mu)
	}
}

// TestR3_AP206_DryRunExperimentIsolationLateAsyncSpend verifies late async warmup expenditure
// from Experiment A never charges Experiment B and completed experiments stay isolated.
func TestR3_AP206_DryRunExperimentIsolationLateAsyncSpend(t *testing.T) {
	lab := NewDryRunLab()
	now := time.Now()
	pricing := PricingSnapshot{CompilerInputUSDPer1M: 1.0, ConsumerInputUSDPer1M: 5.0, Configured: true}

	// Experiment A starts.
	lab.Start(now)
	expA := lab.ActiveExperimentID()
	if expA == "" {
		t.Fatalf("expected active Experiment A ID")
	}
	lab.OnModelCallCompleted(ModelCallCompleted{
		CallID:             "call-a-1",
		DryRunExperimentID: expA,
		Purpose:            PurposeDryRunCompile,
		InputTokens:        1_000_000, // $1.00
		Pricing:            pricing,
		Timestamp:          now,
	})
	lab.OnRequestCompleted(RequestCompleted{
		RequestID:          "req-a-1",
		DryRunExperimentID: expA,
		Mode:               "dry_run",
		UpstreamOK:         true,
		OriginalTokens:     1000,
		SavedTokens:        300,
		ModelCallsAccounted: true,
		PricingSnapshot:    pricing,
		Timestamp:          now,
	})
	// Stop Experiment A -> completed snapshot must stay frozen against late events!
	lab.Stop(now.Add(5 * time.Second))
	lab.OnModelCallCompleted(ModelCallCompleted{
		CallID:             "call-a-late-after-stop",
		DryRunExperimentID: expA,
		Purpose:            PurposeDryRunCompile,
		InputTokens:        2_000_000, // $2.00 late spend
		Pricing:            pricing,
		Timestamp:          now.Add(6 * time.Second),
	})
	lab.OnRequestCompleted(RequestCompleted{
		RequestID:          "req-a-late-after-stop",
		DryRunExperimentID: expA,
		Mode:               "dry_run",
		UpstreamOK:         true,
		OriginalTokens:     5000,
		SavedTokens:        2000,
		PricingSnapshot:    pricing,
		Timestamp:          now.Add(6 * time.Second),
	})
	snapA := lab.Snapshot(now.Add(7 * time.Second))
	if snapA.ObservedRequests != 1 || math.Abs(snapA.EstimatedCompilerCostUSD-1.0) > 1e-6 {
		t.Fatalf("completed Experiment A was mutated by late events: %+v", snapA)
	}

	// Experiment B starts -> late async spend from Experiment A MUST NOT charge Experiment B!
	lab.Start(now.Add(10 * time.Second))
	expB := lab.ActiveExperimentID()
	if expB == "" || expB == expA {
		t.Fatalf("expected distinct Experiment B ID, got expA=%q expB=%q", expA, expB)
	}
	lab.OnModelCallCompleted(ModelCallCompleted{
		CallID:             "call-a-late-during-b",
		DryRunExperimentID: expA,
		Purpose:            PurposeDryRunCompile,
		InputTokens:        5_000_000, // $5.00 from Experiment A!
		Pricing:            pricing,
		Timestamp:          now.Add(11 * time.Second),
	})
	lab.OnModelCallCompleted(ModelCallCompleted{
		CallID:             "call-b-1",
		DryRunExperimentID: expB,
		Purpose:            PurposeDryRunCompile,
		InputTokens:        250_000, // $0.25 belonging to Experiment B
		Pricing:            pricing,
		Timestamp:          now.Add(12 * time.Second),
	})
	snapB := lab.Snapshot(now.Add(13 * time.Second))
	if math.Abs(snapB.EstimatedCompilerCostUSD-0.25) > 1e-6 {
		t.Fatalf("Experiment B was contaminated by Experiment A late spend: got %.6f want 0.25", snapB.EstimatedCompilerCostUSD)
	}
}

// TestR3_AP209_QueryByRequestIDAndAP212_SessionLedgerStore verifies per-request lookup and
// constant-memory SessionLedgerStore accuracy vs MemoryLedgerStore.
func TestR3_AP209_QueryByRequestIDAndAP212_SessionLedgerStore(t *testing.T) {
	store := NewMemoryLedgerStore(500)
	sess := NewSessionLedgerStore()
	bus := NewEventBus()
	bus.Subscribe(store)
	bus.Subscribe(sess)

	now := time.Now()
	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M:  3.0,
		CompilerInputUSDPer1M:  0.5,
		CompilerOutputUSDPer1M: 1.0,
		Configured:             true,
	}

	bus.EmitModelCallCompleted(ModelCallCompleted{
		CallID:       "mc-req-1-comp",
		RequestID:    "req-correlate-1",
		Purpose:      PurposeProxySyncCompile,
		Model:        "deepseek-chat",
		InputTokens:  1000,
		OutputTokens: 200,
		Pricing:      pricing,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	bus.EmitModelCallCompleted(ModelCallCompleted{
		CallID:       "mc-req-1-val",
		RequestID:    "req-correlate-1",
		Purpose:      PurposeValidator,
		Model:        "deepseek-chat",
		InputTokens:  800,
		OutputTokens: 100,
		Pricing:      pricing,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	})
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:             "req-correlate-1",
		Timestamp:             now,
		Protocol:              "anthropic",
		ClientName:            "Claude Code",
		UpstreamModel:         "claude-sonnet-4-5",
		Outcome:               "adopted",
		Mode:                  "live",
		Strategy:              "llm",
		CompressionSource:     "llm",
		UpstreamOK:            true,
		UpstreamStatus:        200,
		ReasonCode:            ReasonAdoptedLLM,
		OriginalTokens:        2000,
		SentTokens:            1200,
		SavedTokens:           800,
		CompilerInputTokens:   1000,
		CompilerOutputTokens:  200,
		ValidatorInputTokens:  800,
		ValidatorOutputTokens: 100,
		ModelCallsAccounted:   true,
		CompilerCostUSD:       0.0007,
		ValidatorCostUSD:      0.0005,
		PricingSnapshot:       pricing,
		PricingBasis:          PricingBasisModelSnapshot,
	})
	// Also emit a failed live request and a dry-run request.
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:      "req-fail-1",
		Timestamp:      now,
		Protocol:       "anthropic",
		Mode:           "live",
		UpstreamOK:     false,
		UpstreamStatus: 502,
		ReasonCode:     ReasonUpstreamError,
		OriginalTokens: 500,
	})
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:      "req-dry-1",
		Timestamp:      now,
		Protocol:       "anthropic",
		Mode:           "dry_run",
		UpstreamOK:     true,
		UpstreamStatus: 200,
		OriginalTokens: 1000,
		SavedTokens:    300,
	})

	lookup := store.QueryByRequestID("req-correlate-1")
	if !lookup.Found || lookup.Entry == nil || len(lookup.ModelCalls) != 2 {
		t.Fatalf("unexpected QueryByRequestID lookup: %+v", lookup)
	}
	if lookup.OperatingCost.CompilerInputTokens != 1000 || lookup.OperatingCost.CompilerOutputTokens != 200 ||
		lookup.OperatingCost.ValidatorInputTokens != 800 || lookup.OperatingCost.ValidatorOutputTokens != 100 {
		t.Fatalf("unexpected OperatingCost tokens: %+v", lookup.OperatingCost)
	}
	wantTotalOp := RoundUSD(0.0007 + 0.0005)
	if math.Abs(lookup.OperatingCost.TotalOperatingCostUSD-wantTotalOp) > 1e-6 {
		t.Fatalf("TotalOperatingCostUSD=%.6f want=%.6f", lookup.OperatingCost.TotalOperatingCostUSD, wantTotalOp)
	}

	// SessionLedgerStore incremental totals MUST match MemoryLedgerStore totals identically!
	stMem := store.TotalsStructSnapshot()
	stSess := sess.TotalsStructSnapshot()
	if stMem.ProxyRequests != stSess.ProxyRequests ||
		stMem.AdoptedRequests != stSess.AdoptedRequests ||
		stMem.FailedRequests != stSess.FailedRequests ||
		stMem.DryRunRequests != stSess.DryRunRequests ||
		stMem.CompilerCalls != stSess.CompilerCalls ||
		stMem.ValidatorCalls != stSess.ValidatorCalls ||
		math.Abs(stMem.CompilerCostUSD-stSess.CompilerCostUSD) > 1e-9 ||
		math.Abs(stMem.ValidatorCostUSD-stSess.ValidatorCostUSD) > 1e-9 ||
		math.Abs(stMem.GrossSavedUSD-stSess.GrossSavedUSD) > 1e-9 {
		t.Fatalf("SessionLedgerStore diverged from MemoryLedgerStore:\nsess=%+v\nmem =%+v", stSess, stMem)
	}
	if stSess.FailedRequests != 1 || stSess.DryRunRequests != 1 || stSess.ProxyRequests != 1 {
		t.Fatalf("unexpected SessionLedgerStore lifecycle counts: %+v", stSess)
	}
}
