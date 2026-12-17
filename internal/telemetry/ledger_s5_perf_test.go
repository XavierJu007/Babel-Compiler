package telemetry

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLedgerStreamSaveByteIdenticalToJSONEncoder(t *testing.T) {
	// Reflection schema-drift guard: fail loudly if fields are added/removed without
	// updating appendLedgerEntryJSON / appendPricingSnapshotJSON.
	if got := reflect.TypeOf(LedgerEntry{}).NumField(); got != 38 {
		t.Fatalf("LedgerEntry field count changed to %d (expected 38); update appendLedgerEntryJSON", got)
	}
	if got := reflect.TypeOf(PricingSnapshot{}).NumField(); got != 7 {
		t.Fatalf("PricingSnapshot field count changed to %d (expected 7); update appendPricingSnapshotJSON", got)
	}
	if got := reflect.TypeOf(MeteringQuality{}).NumField(); got != 4 {
		t.Fatalf("MeteringQuality field count changed to %d (expected 4); update appendLedgerEntryJSON", got)
	}

	now := time.Now().Truncate(time.Second)
	zeroFloat := 0.0
	tinyFloat := 1.25e-9
	hugeFloat := 1.5e21
	negFloat := -0.0042

	entries := []LedgerEntry{
		{
			RequestID:             "req-1-<>&\"\\\n\r\t\x00\x08\x0c\x1f\u2028\u2029\xff中文",
			DryRunExperimentID:    "exp-42",
			UnixTS:                now.Unix(),
			Protocol:              "anthropic",
			ClientName:            "Claude Code <v2>",
			Profile:               "main",
			UpstreamModel:         "claude-sonnet-4-5",
			Outcome:               "adopted",
			Mode:                  "dry_run",
			Strategy:              "llm_compile",
			CompressionSource:     "llm",
			CacheHit:              true,
			Unmetered:             true,
			UpstreamOK:            true,
			ReasonCode:            ReasonAdoptedLLM,
			ReasonLabel:           "LLM 编译 & 校验",
			OriginalTokens:        4000,
			SentTokens:            2500,
			SavedTokens:           1500,
			UpstreamCachedTokens:  300,
			CompilerInputTokens:   900,
			CompilerOutputTokens:  250,
			ValidatorInputTokens:  400,
			ValidatorOutputTokens: 50,
			ModelCallsAccounted:   true,
			ExactMetering:         true,
			MeteringQuality: MeteringQuality{
				Original: "provider",
				Sent:     "provider",
				Savings:  "derived",
				Pricing:  PricingBasisModelSnapshot,
			},
			PricingBasis: PricingBasisModelSnapshot,
			PricingSnapshot: PricingSnapshot{
				ConsumerInputUSDPer1M:  5.25,
				CompilerInputUSDPer1M:  1e-7,
				CompilerOutputUSDPer1M: 1e-6,
				CacheReadDiscount:      0.9,
				Configured:             true,
				ConsumerConfigured:     true,
				CompilerConfigured:     true,
			},
			PricingAvailable:       true,
			OriginalCostUSD:        0.021,
			GrossSavedUSD:          tinyFloat,
			CompilerCostUSD:        hugeFloat,
			ValidatorCostUSD:       1e-8,
			UpstreamCacheSavedUSD:  0.00135,
			NetSavedUSD:            negFloat,
			PotentialGrossSavedUSD: &zeroFloat,
			PotentialNetSavedUSD:   &tinyFloat,
		},
		{
			RequestID:         "req-2-minimal",
			UnixTS:            now.Add(-time.Minute).Unix(),
			Protocol:          "openai",
			ClientName:        "Codex",
			UpstreamModel:     "gpt-4o",
			Outcome:           "passthrough",
			Mode:              "live",
			Strategy:          "too_short",
			CompressionSource: "passthrough",
			UpstreamOK:        false,
			ReasonCode:        ReasonTooShort,
			OriginalTokens:    100,
			SentTokens:        100,
			SavedTokens:       0,
			OriginalCostUSD:   math.Copysign(0, -1), // -0.0 must be omitted just like encoding/json
		},
	}

	modelCalls := []ModelCallEntry{
		{
			CallID:       "mc-1",
			RequestID:    "req-1",
			UnixTS:       now.Unix(),
			Purpose:      PurposeProxySyncCompile,
			Profile:      "main",
			Model:        "deepseek-chat",
			InputTokens:  900,
			OutputTokens: 250,
			Pricing: PricingSnapshot{
				CompilerInputUSDPer1M:  0.28,
				CompilerOutputUSDPer1M: 0.42,
				Configured:             true,
				CompilerConfigured:     true,
			},
			CostUSD:      0.000357,
			PricingBasis: PricingBasisModelSnapshot,
		},
	}
	compiles := []CompileLedgerEntry{
		{
			UnixTS:         now.Unix(),
			OriginalTokens: 500,
			CompiledTokens: 300,
			ReducedTokens:  200,
			ExactMetering:  true,
		},
	}

	store := NewMemoryLedgerStore(100)
	store.mu.Lock()
	store.entries = append([]LedgerEntry(nil), entries...)
	store.modelCalls = append([]ModelCallEntry(nil), modelCalls...)
	store.compiles = append([]CompileLedgerEntry(nil), compiles...)
	m1 := floorDiv64(now.Add(-2*time.Minute).Unix(), 60)
	m2 := floorDiv64(now.Add(-10*time.Minute).Unix(), 60)
	store.rollups[m1] = &LedgerRollupBucket{
		DroppedEntries: 3,
		ProxyRequests:  3,
		SavedTokens:    900,
		ByClient: map[string]ClientBreakdownRow{
			"Claude Code": {Key: "Claude Code", Requests: 3, SavedTokens: 900},
		},
	}
	store.rollups[m2] = &LedgerRollupBucket{
		DroppedEntries: 1,
		ProxyRequests:  1,
		SavedTokens:    200,
	}
	store.callDedup.Accept("mc-1", now.Unix())
	store.dirty = true
	store.mu.Unlock()

	path := filepath.Join(t.TempDir(), "ledger-stream.json")
	wrote, err := store.SaveWithStatus(path)
	if err != nil || !wrote {
		t.Fatalf("SaveWithStatus failed: wrote=%v err=%v", wrote, err)
	}
	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// Build expected doc identically to legacy json.NewEncoder(bw).Encode(doc).
	rollupsMap := map[string]LedgerRollupBucket{
		jsonInt64Key(m1): *store.rollups[m1],
		jsonInt64Key(m2): *store.rollups[m2],
	}
	expectedDoc := persistedLedgerDoc{
		SchemaVersion:   LedgerSchemaVersion,
		Entries:         entries,
		ModelCalls:      modelCalls,
		Compiles:        compiles,
		Rollups:         rollupsMap,
		AcceptedCallIDs: store.AcceptedCallIDs(),
	}
	var wantBuf bytes.Buffer
	if err := json.NewEncoder(&wantBuf).Encode(expectedDoc); err != nil {
		t.Fatalf("expected json.Encoder.Encode: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBuf.Bytes()) {
		t.Fatalf("streamed ledger JSON differs from encoding/json:\nGOT:\n%s\nWANT:\n%s", string(gotBytes), wantBuf.String())
	}

	// Verify round-trip Load preserves everything, including in-place filtering of expired entries.
	reloaded := NewMemoryLedgerStore(100)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if reloaded.Count() != 2 {
		t.Fatalf("reloaded count=%d, want 2", reloaded.Count())
	}
	reloaded.mu.RLock()
	defer reloaded.mu.RUnlock()
	if len(reloaded.modelCalls) != 1 || len(reloaded.compiles) != 1 || len(reloaded.rollups) != 2 {
		t.Fatalf("unexpected reloaded slices: calls=%d compiles=%d rollups=%d",
			len(reloaded.modelCalls), len(reloaded.compiles), len(reloaded.rollups))
	}
	wantReqID := "req-1-<>&\"\\\n\r\t\x00\x08\x0c\x1f\u2028\u2029\ufffd中文"
	if reloaded.entries[0].RequestID != wantReqID ||
		reloaded.entries[0].PotentialGrossSavedUSD == nil || *reloaded.entries[0].PotentialGrossSavedUSD != 0 {
		t.Fatalf("entry 0 mismatch after reload: %+v", reloaded.entries[0])
	}
}

func TestLedgerSaveEmptyEntriesAndNaNRejection(t *testing.T) {
	store := NewMemoryLedgerStore(10)
	store.mu.Lock()
	store.dirty = true
	store.mu.Unlock()

	path := filepath.Join(t.TempDir(), "empty-ledger.json")
	if wrote, err := store.SaveWithStatus(path); err != nil || !wrote {
		t.Fatalf("SaveWithStatus empty store: wrote=%v err=%v", wrote, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	_ = json.NewEncoder(&want).Encode(persistedLedgerDoc{SchemaVersion: LedgerSchemaVersion})
	if !bytes.Equal(raw, want.Bytes()) {
		t.Fatalf("empty ledger mismatch:\ngot:  %q\nwant: %q", string(raw), want.String())
	}

	if _, err := appendJSONFloat64(nil, math.NaN()); err == nil {
		t.Fatal("expected error encoding NaN")
	}
	if _, err := appendJSONFloat64(nil, math.Inf(1)); err == nil {
		t.Fatal("expected error encoding +Inf")
	}
}

func TestLedgerInPlaceLoadFiltersExpiredAndNegativeEntries(t *testing.T) {
	now := time.Now().Unix()
	doc := persistedLedgerDoc{
		SchemaVersion: LedgerSchemaVersion,
		Entries: []LedgerEntry{
			{RequestID: "expired", UnixTS: now - int64(DefaultLedgerRetention/time.Second) - 100, OriginalTokens: 100},
			{RequestID: "valid-1", UnixTS: now - 60, OriginalTokens: 200, SavedTokens: 50, UpstreamOK: true, Mode: "live"},
			{RequestID: "neg-tok", UnixTS: now - 30, OriginalTokens: -5},
			{RequestID: "future", UnixTS: now + 7200, OriginalTokens: 100},
			{RequestID: "valid-2", UnixTS: now - 10, OriginalTokens: 300, SavedTokens: 100, UpstreamOK: true, Mode: "live"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mixed-ledger.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	store := NewMemoryLedgerStore(100)
	if err := store.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if store.Count() != 2 {
		t.Fatalf("Count=%d, want 2", store.Count())
	}
	recent := store.QueryRecent(10)
	if len(recent) != 2 || recent[0].RequestID != "valid-2" || recent[1].RequestID != "valid-1" {
		t.Fatalf("unexpected filtered entries: %+v", recent)
	}
}

func jsonInt64Key(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
