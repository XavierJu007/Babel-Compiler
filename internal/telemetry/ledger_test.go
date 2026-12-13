package telemetry

import (
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestLedgerP101FullTrafficTruthAndMetricSeparation(t *testing.T) {
	store := NewMemoryLedgerStore(1000)
	lab := NewDryRunLab()
	bus := NewEventBus()
	bus.Subscribe(store)
	bus.Subscribe(lab)

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	pricing := PricingSnapshot{
		ConsumerInputUSDPer1M:  10.0,
		CompilerInputUSDPer1M:  1.0,
		CompilerOutputUSDPer1M: 2.0,
		CacheReadDiscount:      0.9,
		Configured:             true,
	}

	// Exact example from audit report P1-01:
	// Request A: 10,000 orig, 5,000 saved (adopted)
	// Request B: 30,000 orig, 0 saved (passthrough - too_short / cache guard)
	// Request C: 60,000 orig, 0 saved (passthrough - first_seen_warmup)
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:            "req-a",
		Timestamp:            now.Add(-10 * time.Minute),
		Protocol:             "anthropic",
		ClientName:           "Claude Code",
		UpstreamModel:        "claude-sonnet-4-5",
		Outcome:              "adopted",
		Mode:                 "live",
		Strategy:             "llm",
		CompressionSource:    "llm",
		CacheHit:             false,
		UpstreamOK:           true,
		UpstreamStatus:       200,
		ReasonCode:           ReasonAdoptedLLM,
		OriginalTokens:       10000,
		SentTokens:           5000,
		SavedTokens:          5000,
		CompilerInputTokens:  10000,
		CompilerOutputTokens: 5000,
		ValidatorInputTokens: 2000,
		ValidatorOutputTokens: 500,
		ExactMetering:        true,
		PricingSnapshot:      pricing,
	})
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:         "req-b",
		Timestamp:         now.Add(-8 * time.Minute),
		Protocol:          "anthropic",
		ClientName:        "Claude Code",
		UpstreamModel:     "claude-sonnet-4-5",
		Outcome:           "passthrough",
		Mode:              "live",
		Strategy:          "cache_protected",
		CompressionSource: "passthrough",
		UpstreamOK:        true,
		UpstreamStatus:    200,
		ReasonCode:        ReasonUpstreamCachePrefixGuard,
		OriginalTokens:    30000,
		SentTokens:        30000,
		SavedTokens:       0,
		ExactMetering:     true,
		PricingSnapshot:   pricing,
	})
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:         "req-c",
		Timestamp:         now.Add(-5 * time.Minute),
		Protocol:          "openai",
		ClientName:        "Codex",
		UpstreamModel:     "gpt-4o",
		Outcome:           "passthrough",
		Mode:              "live",
		Strategy:          "async_warmup",
		CompressionSource: "passthrough",
		UpstreamOK:        true,
		UpstreamStatus:    200,
		ReasonCode:        ReasonFirstSeenWarmup,
		OriginalTokens:    60000,
		SentTokens:        60000,
		SavedTokens:       0,
		ExactMetering:     false,
		PricingSnapshot:   pricing,
	})

	// Failed upstream request must NEVER count as realized savings even if SavedTokens was non-zero.
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:       "req-fail",
		Timestamp:       now.Add(-4 * time.Minute),
		Protocol:        "openai",
		ClientName:      "Codex",
		UpstreamModel:   "gpt-4o",
		Outcome:         "upstream_error",
		Mode:            "live",
		UpstreamOK:      false,
		UpstreamStatus:  502,
		ReasonCode:      ReasonUpstreamError,
		OriginalTokens:  20000,
		SavedTokens:     8000, // must be zeroed by Normalize()
		PricingSnapshot: pricing,
	})

	// Manual compiler workbench run must stay strictly isolated from ProxyActual!
	bus.EmitCompileCompleted(CompileCompleted{
		Timestamp:      now.Add(-3 * time.Minute),
		Profile:        "default",
		Model:          "deepseek-chat",
		OriginalTokens: 50000,
		CompiledTokens: 20000,
		ReducedTokens:  30000,
	})

	// Dry-run observation must stay strictly isolated in DryRunPotential + DryRunLab!
	lab.Start(now.Add(-3 * time.Minute))
	bus.EmitRequestCompleted(RequestCompleted{
		RequestID:            "req-dry",
		DryRunExperimentID:   lab.ActiveExperimentID(),
		Timestamp:            now.Add(-2 * time.Minute),
		Protocol:             "anthropic",
		ClientName:           "Claude Code",
		UpstreamModel:        "claude-sonnet-4-5",
		Outcome:              "dry_run",
		Mode:                 "dry_run",
		UpstreamOK:           true,
		UpstreamStatus:       200,
		ReasonCode:           ReasonDryRun,
		OriginalTokens:       20000,
		SavedTokens:          6000,
		LocalFastSavedTokens: 2400,
		CompilerInputTokens:  10000,
		CompilerOutputTokens: 2000,
		PricingSnapshot:      pricing,
	})

	rep, err := store.QueryReport("1h", now)
	if err != nil {
		t.Fatalf("QueryReport failed: %v", err)
	}

	// 1. ProxyActual: 3 succeeded requests (A, B, C); total orig=100,000, saved=5,000
	// Full-traffic savings rate = 5.0%, hit-only compression rate = 50.0%, passthrough ratio = 66.67%
	if rep.ProxyActual.Requests != 3 || rep.ProxyActual.AdoptedRequests != 1 || rep.ProxyActual.PassthroughRequests != 2 {
		t.Fatalf("unexpected ProxyActual counts: %+v", rep.ProxyActual)
	}
	if rep.ProxyActual.TotalOrigTokens != 100000 || rep.ProxyActual.SavedTokens != 5000 || rep.ProxyActual.TotalSentTokens != 95000 {
		t.Fatalf("unexpected ProxyActual tokens: %+v", rep.ProxyActual)
	}
	if math.Abs(rep.ProxyActual.FullTrafficSavingsRatePct-5.0) > 0.01 {
		t.Fatalf("full traffic savings rate = %.2f%%, want 5.00%%", rep.ProxyActual.FullTrafficSavingsRatePct)
	}
	if math.Abs(rep.ProxyActual.HitOnlyCompressionRatePct-50.0) > 0.01 {
		t.Fatalf("hit-only compression rate = %.2f%%, want 50.00%%", rep.ProxyActual.HitOnlyCompressionRatePct)
	}
	if math.Abs(rep.ProxyActual.PassthroughRatioPct-66.67) > 0.02 {
		t.Fatalf("passthrough ratio = %.2f%%, want 66.67%%", rep.ProxyActual.PassthroughRatioPct)
	}

	// 2. CompilerWorkbench strictly isolated
	if rep.CompilerWorkbench.Events != 1 || rep.CompilerWorkbench.ReducedTokens != 30000 {
		t.Fatalf("unexpected CompilerWorkbench: %+v", rep.CompilerWorkbench)
	}

	// 3. DryRunPotential strictly isolated
	if rep.DryRunPotential.Requests != 1 || rep.DryRunPotential.PotentialSavedTokens != 6000 {
		t.Fatalf("unexpected DryRunPotential: %+v", rep.DryRunPotential)
	}

	// 4. NetSavings waterfall uses request-time pricing snapshot and separates compiler vs validator USD:
	// Gross saved: 5,000 * $10/1M = $0.05
	// Compiler cost: (10,000*$1 + 5,000*$2)/1M = $0.02
	// Validator cost: (2,000*$1 + 500*$2)/1M = $0.003
	// Net saved: $0.05 - $0.02 - $0.003 = $0.027
	if math.Abs(rep.NetSavings.ProxyGrossSavedUSD-0.05) > 1e-6 {
		t.Fatalf("gross saved USD = %f, want 0.05", rep.NetSavings.ProxyGrossSavedUSD)
	}
	if math.Abs(rep.NetSavings.CompilerCostUSD-0.02) > 1e-6 {
		t.Fatalf("compiler cost USD = %f, want 0.02", rep.NetSavings.CompilerCostUSD)
	}
	if math.Abs(rep.NetSavings.ValidatorCostUSD-0.003) > 1e-6 {
		t.Fatalf("validator cost USD = %f, want 0.003", rep.NetSavings.ValidatorCostUSD)
	}
	if math.Abs(rep.NetSavings.NetSavedUSD-0.027) > 1e-6 {
		t.Fatalf("net saved USD = %f, want 0.027", rep.NetSavings.NetSavedUSD)
	}
	if rep.NetSavings.MeteringPrecision != "mixed" {
		t.Fatalf("metering precision = %s, want mixed", rep.NetSavings.MeteringPrecision)
	}

	// 5. WhyNotCompressed distribution covers req-b, req-c, and req-fail
	if len(rep.WhyNotCompressed) != 3 {
		t.Fatalf("expected 3 why_not_compressed buckets, got %+v", rep.WhyNotCompressed)
	}

	// 6. Dry-Run Lab recorded req-dry and built 3-strategy comparison
	labSnap := lab.Snapshot(now)
	if labSnap.ObservedRequests != 1 || labSnap.PotentialSavedTokens != 6000 || len(labSnap.StrategyComparison) != 3 {
		t.Fatalf("unexpected DryRunLab snapshot: %+v", labSnap)
	}
	if labSnap.StrategyComparison[0].PotentialSavedTokens != 2400 {
		t.Fatalf("expected local_only comparison = 2400, got %+v", labSnap.StrategyComparison[0])
	}
}

func TestLedgerPricingSnapshotImmutabilityAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")

	store := NewMemoryLedgerStore(1000)
	now := time.Now()

	// Request 1 recorded at $3/1M
	_ = store.AppendRequest(RequestCompleted{
		RequestID:      "r1",
		Timestamp:      now.Add(-10 * time.Minute),
		Protocol:       "anthropic",
		Outcome:        "adopted",
		Mode:           "live",
		UpstreamOK:     true,
		OriginalTokens: 1000000,
		SavedTokens:    500000,
		PricingSnapshot: PricingSnapshot{
			ConsumerInputUSDPer1M: 3.0,
			Configured:            true,
		},
	})
	// Request 2 recorded after user switched to $15/1M
	_ = store.AppendRequest(RequestCompleted{
		RequestID:      "r2",
		Timestamp:      now.Add(-5 * time.Minute),
		Protocol:       "anthropic",
		Outcome:        "adopted",
		Mode:           "live",
		UpstreamOK:     true,
		OriginalTokens: 1000000,
		SavedTokens:    500000,
		PricingSnapshot: PricingSnapshot{
			ConsumerInputUSDPer1M: 15.0,
			Configured:            true,
		},
	})

	if err := store.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded := NewMemoryLedgerStore(1000)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	rep, err := reloaded.QueryReport("1h", now)
	if err != nil {
		t.Fatalf("QueryReport failed: %v", err)
	}
	// Expected gross saved USD = 0.5M*$3 + 0.5M*$15 = $1.50 + $7.50 = $9.00 (NOT recalculated at $15 = $15.00!)
	if math.Abs(rep.NetSavings.ProxyGrossSavedUSD-9.0) > 1e-6 {
		t.Fatalf("pricing snapshot was recalculated: got %f, want 9.0", rep.NetSavings.ProxyGrossSavedUSD)
	}
}
