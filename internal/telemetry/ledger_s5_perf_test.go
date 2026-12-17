package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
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
	store.entriesHead = 0
	store.entriesLen = len(store.entries)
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

func TestS9RingBufferEvictionOrderingPruneAndSnapshotReuse(t *testing.T) {
	now := time.Now().Truncate(time.Second)

	// 1. Multi-wrap eviction parity against unbounded reference store (maxEntries = 10 and maxEntries = 1).
	for _, maxCap := range []int{1, 2, 10, 25} {
		t.Run(fmt.Sprintf("wrap_cap_%d", maxCap), func(t *testing.T) {
			bounded := NewMemoryLedgerStore(maxCap)
			ref := NewMemoryLedgerStore(1000)
			const total = 55
			for i := 0; i < total; i++ {
				evt := RequestCompleted{
					RequestID:      fmt.Sprintf("ring-%d-%d", maxCap, i),
					Timestamp:      now.Add(-time.Duration(total-i) * time.Second),
					Protocol:       "openai",
					ClientName:     "Codex",
					UpstreamModel:  "gpt-4o",
					Outcome:        "adopted",
					Mode:           "live",
					Strategy:       "cached",
					UpstreamOK:     true,
					OriginalTokens: 1000 + int64(i),
					SentTokens:     600,
					SavedTokens:    400 + int64(i),
				}
				if err := bounded.AppendRequest(evt); err != nil {
					t.Fatalf("bounded AppendRequest %d: %v", i, err)
				}
				if err := ref.AppendRequest(evt); err != nil {
					t.Fatalf("ref AppendRequest %d: %v", i, err)
				}
			}

			// Verify QueryRecent order is strictly newest-first and matches the exact tail of ref.
			gotCount := bounded.Count()
			if gotCount <= 0 || gotCount > maxCap {
				t.Fatalf("unexpected bounded count %d (maxCap=%d)", gotCount, maxCap)
			}
			gotRecent := bounded.QueryRecent(gotCount)
			wantRecent := ref.QueryRecent(gotCount)
			if len(gotRecent) != gotCount {
				t.Fatalf("QueryRecent len=%d, want %d", len(gotRecent), gotCount)
			}
			for i := range gotRecent {
				if gotRecent[i].RequestID != wantRecent[i].RequestID {
					t.Fatalf("QueryRecent[%d]=%s, want %s", i, gotRecent[i].RequestID, wantRecent[i].RequestID)
				}
			}

			// Verify QueryByRequestID finds the newest live entry and misses evicted entries.
			newestID := fmt.Sprintf("ring-%d-%d", maxCap, total-1)
			if lookup := bounded.QueryByRequestID(newestID); !lookup.Found || lookup.Entry == nil || lookup.Entry.RequestID != newestID {
				t.Fatalf("QueryByRequestID(%s) failed: %+v", newestID, lookup)
			}
			oldestEvictedID := fmt.Sprintf("ring-%d-0", maxCap)
			if lookup := bounded.QueryByRequestID(oldestEvictedID); lookup.Found {
				t.Fatalf("evicted entry %s unexpectedly found in index: %+v", oldestEvictedID, lookup)
			}

			// Verify Totals & QueryReport match unbounded reference (raw + rollups conserve totals).
			gotTot := bounded.TotalsStructSnapshot()
			wantTot := ref.TotalsStructSnapshot()
			if gotTot.ProxyRequests != wantTot.ProxyRequests || gotTot.AdoptedSavedTokens != wantTot.AdoptedSavedTokens {
				t.Fatalf("totals mismatch: got=(%d,%d) want=(%d,%d)",
					gotTot.ProxyRequests, gotTot.AdoptedSavedTokens, wantTot.ProxyRequests, wantTot.AdoptedSavedTokens)
			}
			gotRep, err := bounded.QueryReport("24h", now)
			if err != nil {
				t.Fatalf("bounded QueryReport: %v", err)
			}
			wantRep, err := ref.QueryReport("24h", now)
			if err != nil {
				t.Fatalf("ref QueryReport: %v", err)
			}
			if gotRep.ProxyActual.Requests != wantRep.ProxyActual.Requests || gotRep.ProxyActual.SavedTokens != wantRep.ProxyActual.SavedTokens {
				t.Fatalf("report mismatch: got=%+v want=%+v", gotRep.ProxyActual, wantRep.ProxyActual)
			}

			// Verify SaveWithStatus -> Load preserves exact chronological order and reuses snapshot scratch.
			path := filepath.Join(t.TempDir(), "ring-ledger.json")
			if wrote, err := bounded.SaveWithStatus(path); err != nil || !wrote {
				t.Fatalf("SaveWithStatus #1: wrote=%v err=%v", wrote, err)
			}
			// After SaveWithStatus, scratch slice elements must be cleared (no retained string refs).
			bounded.saveMu.Lock()
			firstPtr := &bounded.saveEntriesSnap[0]
			if bounded.saveEntriesSnap[0].RequestID != "" {
				bounded.saveMu.Unlock()
				t.Fatalf("expected saveEntriesSnap to be cleared after save, got RequestID=%q", bounded.saveEntriesSnap[0].RequestID)
			}
			bounded.saveMu.Unlock()

			// Second save at same size must reuse the exact same backing array.
			bounded.mu.Lock()
			bounded.dirty = true
			bounded.mu.Unlock()
			if wrote, err := bounded.SaveWithStatus(path); err != nil || !wrote {
				t.Fatalf("SaveWithStatus #2: wrote=%v err=%v", wrote, err)
			}
			bounded.saveMu.Lock()
			secondPtr := &bounded.saveEntriesSnap[0]
			bounded.saveMu.Unlock()
			if firstPtr != secondPtr {
				t.Fatalf("expected saveEntriesSnap backing array to be reused across saves")
			}

			reloaded := NewMemoryLedgerStore(maxCap)
			if err := reloaded.Load(path); err != nil {
				t.Fatalf("Load: %v", err)
			}
			if reloaded.Count() != gotCount {
				t.Fatalf("reloaded count=%d, want %d", reloaded.Count(), gotCount)
			}
			relRecent := reloaded.QueryRecent(gotCount)
			for i := range gotRecent {
				if relRecent[i].RequestID != gotRecent[i].RequestID {
					t.Fatalf("reloaded QueryRecent[%d]=%s, want %s", i, relRecent[i].RequestID, gotRecent[i].RequestID)
				}
			}
		})
	}

	// 2. Wrapped-ring expiration pruning preserves chronological order of surviving entries.
	store := NewMemoryLedgerStore(10)
	expiredTS := now.Add(-DefaultLedgerRetention - time.Hour)
	for i := 0; i < 16; i++ {
		ts := expiredTS.Add(time.Duration(i) * time.Second)
		if i >= 12 {
			ts = now.Add(-time.Duration(20-i) * time.Second)
		}
		_ = store.AppendRequest(RequestCompleted{
			RequestID:      fmt.Sprintf("exp-%d", i),
			Timestamp:      ts,
			Protocol:       "anthropic",
			Outcome:        "adopted",
			Mode:           "live",
			UpstreamOK:     true,
			OriginalTokens: 100,
			SentTokens:     50,
			SavedTokens:    50,
		})
	}
	store.mu.RLock()
	wrappedHead := store.entriesHead
	store.mu.RUnlock()
	if wrappedHead == 0 {
		t.Fatalf("expected ring to have wrapped (entriesHead > 0), got 0")
	}
	prunePath := filepath.Join(t.TempDir(), "pruned-ring.json")
	if wrote, err := store.SaveWithStatus(prunePath); err != nil || !wrote {
		t.Fatalf("SaveWithStatus prune: wrote=%v err=%v", wrote, err)
	}
	if store.Count() != 4 {
		t.Fatalf("expected 4 surviving non-expired entries, got %d", store.Count())
	}
	recent := store.QueryRecent(10)
	for idx, wantID := range []string{"exp-15", "exp-14", "exp-13", "exp-12"} {
		if recent[idx].RequestID != wantID {
			t.Fatalf("post-prune recent[%d]=%s, want %s", idx, recent[idx].RequestID, wantID)
		}
	}

	// 3. Concurrent SaveWithStatus + AppendRequest + QueryReport + QueryRecent + QueryByRequestID under -race.
	raceStore := NewMemoryLedgerStore(64)
	racePath := filepath.Join(t.TempDir(), "race-ring.json")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				_ = raceStore.AppendRequest(RequestCompleted{
					RequestID:      fmt.Sprintf("w%d-%d", worker, i),
					Timestamp:      now,
					Protocol:       "openai",
					Outcome:        "adopted",
					Mode:           "live",
					UpstreamOK:     true,
					OriginalTokens: 200,
					SentTokens:     120,
					SavedTokens:    80,
				})
			}
		}(w)
	}
	for s := 0; s < 2; s++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if _, err := raceStore.SaveWithStatus(racePath); err != nil {
						t.Errorf("concurrent SaveWithStatus: %v", err)
						return
					}
					_ = raceStore.QueryRecent(10)
					_ = raceStore.QueryByRequestID("w0-100")
					_, _ = raceStore.QueryReport("24h", now)
				}
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
}
