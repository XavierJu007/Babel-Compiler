package telemetry

import (
	"testing"
	"time"
)

// TestR5_P204_ConsumerOnlyPricingNeverMarksCompilerCostKnown verifies that consumer-only
// pricing NEVER marks unpriced compiler or validator calls as known-$0, while explicit $0.00
// local compiler rates and paid compiler rates continue to report CompilerCostKnown=true.
func TestR5_P204_ConsumerOnlyPricingNeverMarksCompilerCostKnown(t *testing.T) {
	store := NewMemoryLedgerStore(100)
	session := NewSessionLedgerStore()
	now := time.Now()

	// 1. Paid compiler rate -> CompilerCostKnown=true, CompilerCostUSD > 0.
	paidCall := ModelCallCompleted{
		CallID:       "r5-paid-call",
		RequestID:    "r5-req-paid",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  100_000,
		OutputTokens: 20_000,
		Pricing: PricingSnapshot{
			ConsumerInputUSDPer1M:  15.0,
			CompilerInputUSDPer1M:  0.28,
			CompilerOutputUSDPer1M: 0.42,
			Configured:             true,
			ConsumerConfigured:     true,
			CompilerConfigured:     true,
		},
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	}
	_ = store.AppendModelCall(paidCall)
	paidLookup := store.QueryByRequestID("r5-req-paid")
	if !paidLookup.Found || !paidLookup.OperatingCost.CompilerCostKnown || paidLookup.OperatingCost.CompilerCostUSD <= 0 {
		t.Fatalf("expected paid compiler call to report CompilerCostKnown=true and cost>0, got %+v", paidLookup.OperatingCost)
	}

	// 2. Explicit $0.00 local compiler rate alongside paid consumer rate -> CompilerCostKnown=true, CostUSD=0.
	freeLocalCall := ModelCallCompleted{
		CallID:       "r5-free-local-call",
		RequestID:    "r5-req-free-local",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  50_000,
		OutputTokens: 10_000,
		Pricing: PricingSnapshot{
			ConsumerInputUSDPer1M:  15.0,
			CompilerInputUSDPer1M:  0,
			CompilerOutputUSDPer1M: 0,
			Configured:             true,
			ConsumerConfigured:     true,
			CompilerConfigured:     true,
		},
		CostUSD:      0,
		PricingBasis: PricingBasisModelSnapshot,
		Timestamp:    now,
	}
	_ = store.AppendModelCall(freeLocalCall)
	freeLookup := store.QueryByRequestID("r5-req-free-local")
	if !freeLookup.Found || !freeLookup.OperatingCost.CompilerCostKnown || freeLookup.OperatingCost.CompilerCostUSD != 0 {
		t.Fatalf("expected explicit $0.00 local compiler to report CompilerCostKnown=true & CostUSD=0, got %+v", freeLookup.OperatingCost)
	}

	// 3. Consumer-only profile with unconfigured compiler rate -> MUST report CompilerCostKnown=false
	//    and PricingBasis=unknown (even if legacy Configured=true is populated).
	consumerOnlyCall := ModelCallCompleted{
		CallID:       "r5-consumer-only-call",
		RequestID:    "r5-req-consumer-only",
		Purpose:      PurposeProxySyncCompile,
		InputTokens:  50_000,
		OutputTokens: 10_000,
		Pricing: PricingSnapshot{
			ConsumerInputUSDPer1M: 15.0,
			Configured:            true,
			ConsumerConfigured:    true,
			CompilerConfigured:    false,
		},
		CostUSD:   0,
		Timestamp: now,
	}
	normalized := consumerOnlyCall
	normalized.Normalize()
	if normalized.PricingBasis != PricingBasisUnknown {
		t.Fatalf("R5-P2-04 violation: Normalize() must assign PricingBasisUnknown to consumer-only model call, got %q", normalized.PricingBasis)
	}
	if normalized.Pricing.HasCompilerPricing() {
		t.Fatalf("R5-P2-04 violation: consumer-only PricingSnapshot must report HasCompilerPricing()=false, got %+v", normalized.Pricing)
	}
	_ = store.AppendModelCall(consumerOnlyCall)
	session.OnModelCallCompleted(consumerOnlyCall)
	consumerOnlyLookup := store.QueryByRequestID("r5-req-consumer-only")
	if !consumerOnlyLookup.Found || consumerOnlyLookup.OperatingCost.CompilerCostKnown {
		t.Fatalf("R5-P2-04 violation: consumer-only model call falsely reported CompilerCostKnown=true: %+v", consumerOnlyLookup.OperatingCost)
	}
	sessTotals := session.TotalsStructSnapshot()
	if sessTotals.AnyCompilerPricing || !sessTotals.AnyUnknownCompilerPricing {
		t.Fatalf("R5-P2-04 violation: session ledger should flag AnyUnknownCompilerPricing=true and AnyCompilerPricing=false, got %+v", sessTotals)
	}

	// 4. Entry-level fallback (no ModelCalls retained, consumer-only pricing on RequestCompleted):
	//    must NOT treat consumer PricingAvailable=true as evidence of known compiler/validator cost.
	_ = store.AppendRequest(RequestCompleted{
		RequestID:            "r5-req-entry-fallback",
		Timestamp:            now,
		Protocol:             "openai",
		Mode:                 "live",
		UpstreamOK:           true,
		UpstreamStatus:       200,
		OriginalTokens:       5000,
		SentTokens:           3000,
		SavedTokens:          2000,
		CompilerInputTokens:  4000,
		CompilerOutputTokens: 1000,
		ValidatorInputTokens: 2000,
		ValidatorOutputTokens: 200,
		PricingSnapshot: PricingSnapshot{
			ConsumerInputUSDPer1M: 15.0,
			Configured:            true,
			ConsumerConfigured:    true,
			CompilerConfigured:    false,
		},
		PricingBasis: PricingBasisProfileEstimate,
	})
	entryFallbackLookup := store.QueryByRequestID("r5-req-entry-fallback")
	if !entryFallbackLookup.Found {
		t.Fatalf("expected entry fallback request to be found")
	}
	if entryFallbackLookup.OperatingCost.CompilerCostKnown || entryFallbackLookup.OperatingCost.ValidatorCostKnown {
		t.Fatalf("R5-P2-04 violation: entry fallback treated consumer-only pricing as known compiler/validator cost: %+v", entryFallbackLookup.OperatingCost)
	}
}
