package telemetry

import (
	"path/filepath"
	"testing"
	"time"
)

// TestR6_P201_DurablePricingCompletenessThroughRollupsAndSaveLoad verifies:
// 1. Live unpriced compiler/validator model calls mark OperatingCostComplete=false,
//    UnknownOperatingCostCalls=N, CompilerPricingConfigured=false, and PricingBasis="partial_unknown"
//    when consumer pricing is configured (never masquerading as complete verified net ROI).
// 2. Evicting raw entries & model calls into LedgerRollupBucket AND persisting/reloading via
//    Save/Load preserves OperatingCostComplete=false, UnknownOperatingCostCalls, and
//    ConsumerPricingConfigured / CompilerPricingConfigured identically across QueryReport and TotalsStructSnapshot.
// 3. Dry-run and manual workbench unpriced calls NEVER taint live OperatingCostComplete.
func TestR6_P201_DurablePricingCompletenessThroughRollupsAndSaveLoad(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	// Tiny capacities force eviction into minute rollups immediately.
	store := NewMemoryLedgerStore(2)
	store.SetMaxModelCalls(2)
	session := NewSessionLedgerStore()

	consumerOnlySnap := PricingSnapshot{
		ConsumerInputUSDPer1M: 15.0,
		ConsumerConfigured:    true,
		CompilerConfigured:    false,
	}

	// Emit 4 live requests (with consumer pricing) + 4 unpriced live compiler calls so oldest 2 evict into rollups.
	for i := 0; i < 4; i++ {
		ts := now.Add(-time.Duration(10-i) * time.Minute)
		reqID := "r6-p201-req-" + string(rune('a'+i))
		reqEvt := RequestCompleted{
			RequestID:           reqID,
			Timestamp:           ts,
			Protocol:            "openai",
			ClientName:          "Codex",
			UpstreamModel:       "gpt-5",
			Outcome:             "adopted",
			Mode:                "live",
			UpstreamOK:          true,
			UpstreamStatus:      200,
			OriginalTokens:      4000,
			SentTokens:          2000,
			SavedTokens:         2000,
			ModelCallsAccounted: true,
			PricingSnapshot:     consumerOnlySnap,
			PricingBasis:        PricingBasisModelSnapshot,
		}
		if err := store.AppendRequest(reqEvt); err != nil {
			t.Fatalf("AppendRequest: %v", err)
		}
		session.OnRequestCompleted(reqEvt)

		callEvt := ModelCallCompleted{
			CallID:        "r6-p201-call-" + string(rune('a'+i)),
			RequestID:     reqID,
			ClientName:    "Codex",
			UpstreamModel: "gpt-5",
			Purpose:       PurposeProxySyncCompile,
			InputTokens:   5000,
			OutputTokens:  1000,
			Pricing:       consumerOnlySnap,
			PricingBasis:  PricingBasisUnknown,
			Timestamp:     ts,
		}
		if err := store.AppendModelCall(callEvt); err != nil {
			t.Fatalf("AppendModelCall: %v", err)
		}
		session.OnModelCallCompleted(callEvt)
	}

	// Also append an unpriced dry-run call: must NOT increase live UnknownOperatingCostCalls beyond 4.
	dryCall := ModelCallCompleted{
		CallID:       "r6-p201-dry-call",
		Purpose:      PurposeDryRunCompile,
		InputTokens:  3000,
		OutputTokens: 500,
		Pricing:      consumerOnlySnap,
		PricingBasis: PricingBasisUnknown,
		Timestamp:    now,
	}
	if err := store.AppendModelCall(dryCall); err != nil {
		t.Fatalf("AppendModelCall dry: %v", err)
	}
	session.OnModelCallCompleted(dryCall)

	verifyLedger := func(label string, s *MemoryLedgerStore) {
		t.Helper()
		rep, err := s.QueryReport("1h", now.Add(time.Minute))
		if err != nil {
			t.Fatalf("%s QueryReport: %v", label, err)
		}
		if rep.Coverage.RequestDetailDropped == 0 || rep.Coverage.ModelCallDetailDropped == 0 {
			t.Fatalf("%s expected rollups to have evicted raw details, coverage=%+v", label, rep.Coverage)
		}
		if rep.NetSavings.OperatingCostComplete {
			t.Fatalf("%s expected OperatingCostComplete=false, got %+v", label, rep.NetSavings)
		}
		if rep.NetSavings.UnknownOperatingCostCalls != 4 {
			t.Fatalf("%s UnknownOperatingCostCalls=%d want 4 (net=%+v)", label, rep.NetSavings.UnknownOperatingCostCalls, rep.NetSavings)
		}
		if !rep.NetSavings.ConsumerPricingConfigured || rep.NetSavings.CompilerPricingConfigured {
			t.Fatalf("%s expected ConsumerPricingConfigured=true CompilerPricingConfigured=false, got %+v", label, rep.NetSavings)
		}
		if rep.NetSavings.PricingBasis != PricingBasisPartialUnknown || rep.NetSavings.MeteringQuality.Pricing != PricingBasisPartialUnknown {
			t.Fatalf("%s expected partial_unknown pricing basis, got basis=%q mq=%+v", label, rep.NetSavings.PricingBasis, rep.NetSavings.MeteringQuality)
		}
		if rep.NetSavings.ProxyGrossSavedUSD <= 0 {
			t.Fatalf("%s expected positive gross saved USD, got %+v", label, rep.NetSavings)
		}

		tot := s.TotalsStructSnapshot()
		if !tot.AnyConsumerPricing || tot.AnyCompilerPricing || !tot.AnyUnknownCompilerPricing {
			t.Fatalf("%s TotalsStructSnapshot pricing flags wrong: %+v", label, tot)
		}
		if tot.UnknownOperatingCostCalls != 4 {
			t.Fatalf("%s TotalsStructSnapshot UnknownOperatingCostCalls=%d want 4", label, tot.UnknownOperatingCostCalls)
		}
		if tot.PricingBasis != PricingBasisPartialUnknown {
			t.Fatalf("%s TotalsStructSnapshot PricingBasis=%q want %q", label, tot.PricingBasis, PricingBasisPartialUnknown)
		}
	}

	verifyLedger("in_memory_with_rollups", store)

	// Persist and reload into a fresh store to prove rollup pricing completeness is durable on disk.
	ledgerPath := filepath.Join(t.TempDir(), "ledger.json")
	if err := store.Save(ledgerPath); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded := NewMemoryLedgerStore(2)
	reloaded.SetMaxModelCalls(2)
	if err := reloaded.Load(ledgerPath); err != nil {
		t.Fatalf("Load: %v", err)
	}
	verifyLedger("reloaded_from_disk", reloaded)

	// SessionLedgerStore must report the exact same completeness counters.
	sessTot := session.TotalsStructSnapshot()
	if !sessTot.AnyConsumerPricing || sessTot.AnyCompilerPricing || !sessTot.AnyUnknownCompilerPricing ||
		sessTot.UnknownOperatingCostCalls != 4 || sessTot.PricingBasis != PricingBasisPartialUnknown {
		t.Fatalf("SessionLedgerStore mismatch: %+v", sessTot)
	}

	// Control: fully priced live calls (paid + free local $0.00) must report OperatingCostComplete=true.
	cleanStore := NewMemoryLedgerStore(1)
	cleanStore.SetMaxModelCalls(1)
	for i := 0; i < 2; i++ {
		ts := now.Add(-time.Duration(5-i) * time.Minute)
		_ = cleanStore.AppendModelCall(ModelCallCompleted{
			CallID:       "r6-clean-" + string(rune('0'+i)),
			Purpose:      PurposeProxySyncCompile,
			InputTokens:  1000,
			OutputTokens: 200,
			Pricing: PricingSnapshot{
				ConsumerInputUSDPer1M: 15.0,
				ConsumerConfigured:    true,
				CompilerConfigured:    true,
				Configured:            true,
			},
			PricingBasis: PricingBasisModelSnapshot,
			Timestamp:    ts,
		})
	}
	cleanRep, err := cleanStore.QueryReport("1h", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("clean QueryReport: %v", err)
	}
	if !cleanRep.NetSavings.OperatingCostComplete || cleanRep.NetSavings.UnknownOperatingCostCalls != 0 || !cleanRep.NetSavings.CompilerPricingConfigured {
		t.Fatalf("expected clean store OperatingCostComplete=true & CompilerPricingConfigured=true, got %+v", cleanRep.NetSavings)
	}
}

// TestR6_P202_SentDimensionMeteringBreakdownPreservedAcrossRollups verifies that
// MeteringBreakdown separates sent_provider_requests and sent_estimated_requests independently
// from whole-request exact_requests / estimated_requests, including across rollup eviction.
func TestR6_P202_SentDimensionMeteringBreakdownPreservedAcrossRollups(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	store := NewMemoryLedgerStore(2)

	// 2 compressed requests with tokenizer counterfactual original + provider-reported sent
	// (ExactMetering=false, MeteringQuality={Original: "tokenizer", Sent: "provider"}).
	for i := 0; i < 2; i++ {
		_ = store.AppendRequest(RequestCompleted{
			RequestID:            "r6-p202-prov-comp-" + string(rune('a'+i)),
			Timestamp:            now.Add(-time.Duration(10-i) * time.Minute),
			Protocol:             "openai",
			Mode:                 "live",
			UpstreamOK:           true,
			UpstreamStatus:       200,
			OriginalTokens:       1000,
			SentTokens:           600,
			SavedTokens:          400,
			UpstreamPromptTokens: 600,
			ExactMetering:        false,
			MeteringQuality: MeteringQuality{
				Original: "tokenizer",
				Sent:     "provider",
				Savings:  "estimated",
				Pricing:  PricingBasisModelSnapshot,
			},
		})
	}

	// Verify pure-provider sent even though whole-request ExactRequests == 0 and EstimatedRequests == 2.
	repPure, err := store.QueryReport("1h", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("QueryReport pure: %v", err)
	}
	bmPure := repPure.Breakdowns.ByMetering
	if bmPure.ExactRequests != 0 || bmPure.EstimatedRequests != 2 ||
		bmPure.SentProviderRequests != 2 || bmPure.SentEstimatedRequests != 0 {
		t.Fatalf("R6-P2-02 pure provider-sent mismatch: %+v", bmPure)
	}
	if repPure.NetSavings.MeteringQuality.Sent != "provider" || repPure.NetSavings.MeteringQuality.Original != "tokenizer" {
		t.Fatalf("R6-P2-02 metering quality mismatch: %+v", repPure.NetSavings.MeteringQuality)
	}

	// Add 2 more requests (1 provider passthrough exact + 1 local tokenizer-only sent) to trigger rollup eviction.
	_ = store.AppendRequest(RequestCompleted{
		RequestID:            "r6-p202-prov-pass",
		Timestamp:            now.Add(-4 * time.Minute),
		Protocol:             "openai",
		Mode:                 "live",
		UpstreamOK:           true,
		UpstreamStatus:       200,
		OriginalTokens:       500,
		SentTokens:           500,
		SavedTokens:          0,
		UpstreamPromptTokens: 500,
		ExactMetering:        true,
		MeteringQuality: MeteringQuality{
			Original: "provider",
			Sent:     "provider",
			Savings:  "derived",
			Pricing:  PricingBasisModelSnapshot,
		},
	})
	_ = store.AppendRequest(RequestCompleted{
		RequestID:      "r6-p202-local-only",
		Timestamp:      now.Add(-2 * time.Minute),
		Protocol:       "openai",
		Mode:           "live",
		UpstreamOK:     true,
		UpstreamStatus: 200,
		OriginalTokens: 800,
		SentTokens:     500,
		SavedTokens:    300,
		ExactMetering:  false,
		MeteringQuality: MeteringQuality{
			Original: "tokenizer",
			Sent:     "tokenizer",
			Savings:  "estimated",
			Pricing:  PricingBasisModelSnapshot,
		},
	})

	repMixed, err := store.QueryReport("1h", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("QueryReport mixed: %v", err)
	}
	if repMixed.Coverage.RequestDetailDropped == 0 {
		t.Fatalf("expected rollup eviction in mixed test, coverage=%+v", repMixed.Coverage)
	}
	bmMixed := repMixed.Breakdowns.ByMetering
	if bmMixed.ExactRequests != 1 || bmMixed.EstimatedRequests != 3 ||
		bmMixed.SentProviderRequests != 3 || bmMixed.SentEstimatedRequests != 1 {
		t.Fatalf("R6-P2-02 mixed post-eviction ByMetering mismatch: %+v", bmMixed)
	}
	if bmMixed.SentProviderRequests+bmMixed.SentEstimatedRequests != bmMixed.ExactRequests+bmMixed.EstimatedRequests {
		t.Fatalf("R6-P2-02 invariant violated: sent(%d+%d) != total(%d+%d)",
			bmMixed.SentProviderRequests, bmMixed.SentEstimatedRequests, bmMixed.ExactRequests, bmMixed.EstimatedRequests)
	}
}
