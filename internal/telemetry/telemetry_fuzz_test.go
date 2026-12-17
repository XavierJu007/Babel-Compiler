package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fuzzJSONNormalizeUTF8(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

func fuzzSafeString(base string, salt byte, maxLen int) string {
	if len(base) > maxLen {
		base = base[:maxLen]
	}
	if base == "" {
		return fmt.Sprintf("v-%d", salt)
	}
	return base
}

func fuzzPickProtocol(b byte) string {
	switch b % 4 {
	case 0:
		return "openai"
	case 1:
		return "responses"
	case 2:
		return "anthropic"
	default:
		return "gemini"
	}
}

func fuzzPickClient(b byte) string {
	switch b % 5 {
	case 0:
		return "Claude Code"
	case 1:
		return "Codex"
	case 2:
		return "Gemini CLI"
	case 3:
		return "OpenAI SDK"
	default:
		return ""
	}
}

func fuzzPickModel(b byte) string {
	switch b % 4 {
	case 0:
		return "claude-sonnet-4-5"
	case 1:
		return "gpt-4o"
	case 2:
		return "gemini-2.5-pro"
	default:
		return ""
	}
}

func fuzzPickPurpose(b byte) ModelCallPurpose {
	switch b % 7 {
	case 0:
		return PurposeProxySyncCompile
	case 1:
		return PurposeProxyAsyncWarmup
	case 2:
		return PurposeFallbackCompile
	case 3:
		return PurposeValidator
	case 4:
		return PurposeReader
	case 5:
		return PurposeManualWorkbench
	default:
		return PurposeDryRunCompile
	}
}

func fuzzCheckFloatFiniteNonNeg(t *testing.T, name string, v float64) {
	t.Helper()
	if math.IsNaN(v) || math.IsInf(v, 0) {
		t.Fatalf("%s is not finite: %v", name, v)
	}
	if v < -1e-9 {
		t.Fatalf("%s is negative: %v", name, v)
	}
}

func fuzzCheckFloatFinite(t *testing.T, name string, v float64) {
	t.Helper()
	if math.IsNaN(v) || math.IsInf(v, 0) {
		t.Fatalf("%s is not finite: %v", name, v)
	}
}

func fuzzAssertRingInvariants(t *testing.T, s *MemoryLedgerStore, ringCap int) {
	t.Helper()
	s.mu.RLock()
	entriesLen := s.entriesLen
	entriesHead := s.entriesHead
	backingLen := len(s.entries)
	modelCallsLen := len(s.modelCalls)
	maxCalls := s.maxModelCalls
	compilesLen := len(s.compiles)
	maxCompiles := s.maxCompiles
	p1, p2 := s.entriesSlicesLocked()
	sliceSum := len(p1) + len(p2)
	s.mu.RUnlock()

	if entriesLen < 0 || entriesLen > ringCap {
		t.Fatalf("entriesLen=%d out of [0, %d]", entriesLen, ringCap)
	}
	if backingLen > ringCap {
		t.Fatalf("len(entries)=%d exceeds ringCap=%d", backingLen, ringCap)
	}
	if entriesLen > backingLen {
		t.Fatalf("entriesLen=%d > len(entries)=%d", entriesLen, backingLen)
	}
	if backingLen == 0 {
		if entriesHead != 0 || entriesLen != 0 {
			t.Fatalf("empty backing slice with head=%d len=%d", entriesHead, entriesLen)
		}
	} else {
		if entriesHead < 0 || entriesHead >= backingLen {
			t.Fatalf("entriesHead=%d out of [0, %d)", entriesHead, backingLen)
		}
		if backingLen < ringCap && entriesHead != 0 {
			t.Fatalf("non-full backingLen=%d < ringCap=%d must have entriesHead=0, got %d", backingLen, ringCap, entriesHead)
		}
	}
	if sliceSum != entriesLen {
		t.Fatalf("entriesSlicesLocked sum=%d != entriesLen=%d", sliceSum, entriesLen)
	}
	if maxCalls > 0 && modelCallsLen > maxCalls {
		t.Fatalf("len(modelCalls)=%d > maxModelCalls=%d", modelCallsLen, maxCalls)
	}
	if maxCompiles > 0 && compilesLen > maxCompiles {
		t.Fatalf("len(compiles)=%d > maxCompiles=%d", compilesLen, maxCompiles)
	}
}

func fuzzAssertTotalsNonNeg(t *testing.T, tot LedgerTotals, checkExactSplit bool) {
	t.Helper()
	if tot.FullOrigTokens < 0 || tot.FullSentTokens < 0 || tot.AdoptedOrigTokens < 0 || tot.AdoptedSavedTokens < 0 {
		t.Fatalf("negative token totals: %+v", tot)
	}
	if tot.ProxyRequests < 0 || tot.AdoptedRequests < 0 || tot.PassthroughRequests < 0 ||
		tot.UnmeteredRequests < 0 || tot.FailedRequests < 0 || tot.DryRunRequests < 0 {
		t.Fatalf("negative request totals: %+v", tot)
	}
	if checkExactSplit && tot.AdoptedRequests+tot.PassthroughRequests != tot.ProxyRequests {
		t.Fatalf("adopted(%d)+passthrough(%d) != proxy(%d)", tot.AdoptedRequests, tot.PassthroughRequests, tot.ProxyRequests)
	}
	if tot.CompilerCalls < 0 || tot.ValidatorCalls < 0 ||
		tot.CompilerIn < 0 || tot.CompilerOut < 0 || tot.ValidatorIn < 0 || tot.ValidatorOut < 0 {
		t.Fatalf("negative model call totals: %+v", tot)
	}
	if tot.ExactCount < 0 || tot.EstimatedCount < 0 || tot.KnownOperatingCostCalls < 0 || tot.UnknownOperatingCostCalls < 0 {
		t.Fatalf("negative quality/cost call counts: %+v", tot)
	}
	fuzzCheckFloatFiniteNonNeg(t, "GrossSavedUSD", tot.GrossSavedUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CompilerCostUSD", tot.CompilerCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "ValidatorCostUSD", tot.ValidatorCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "UpstreamCacheSavedUSD", tot.UpstreamCacheSavedUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.SyncCompileUSD", tot.CostBreakdown.SyncCompileUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.AsyncWarmupUSD", tot.CostBreakdown.AsyncWarmupUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.FallbackCompileUSD", tot.CostBreakdown.FallbackCompileUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.ValidatorUSD", tot.CostBreakdown.ValidatorUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.ReaderUSD", tot.CostBreakdown.ReaderUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.ManualWorkbenchUSD", tot.CostBreakdown.ManualWorkbenchUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CostBreakdown.DryRunUSD", tot.CostBreakdown.DryRunUSD)
}

func fuzzAssertReportNonNeg(t *testing.T, rep LedgerReport, checkExactSplit bool) {
	t.Helper()
	if rep.ProxyActual.Requests < 0 || rep.ProxyActual.AdoptedRequests < 0 || rep.ProxyActual.PassthroughRequests < 0 ||
		rep.ProxyActual.TotalOrigTokens < 0 || rep.ProxyActual.TotalSentTokens < 0 ||
		rep.ProxyActual.AdoptedOrigTokens < 0 || rep.ProxyActual.SavedTokens < 0 {
		t.Fatalf("negative ProxyActual: %+v", rep.ProxyActual)
	}
	if checkExactSplit && rep.ProxyActual.AdoptedRequests+rep.ProxyActual.PassthroughRequests != rep.ProxyActual.Requests {
		t.Fatalf("report adopted+passthrough != requests: %+v", rep.ProxyActual)
	}
	if rep.CompilerWorkbench.Events < 0 || rep.CompilerWorkbench.OrigTokens < 0 ||
		rep.CompilerWorkbench.CompiledTokens < 0 || rep.CompilerWorkbench.ReducedTokens < 0 {
		t.Fatalf("negative CompilerWorkbench: %+v", rep.CompilerWorkbench)
	}
	if rep.DryRunPotential.Requests < 0 || rep.DryRunPotential.WouldAdoptRequests < 0 ||
		rep.DryRunPotential.OrigTokens < 0 || rep.DryRunPotential.PotentialSavedTokens < 0 {
		t.Fatalf("negative DryRunPotential: %+v", rep.DryRunPotential)
	}
	fuzzCheckFloatFiniteNonNeg(t, "OriginalEstimatedCostUSD", rep.NetSavings.OriginalEstimatedCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "ProxyGrossSavedUSD", rep.NetSavings.ProxyGrossSavedUSD)
	fuzzCheckFloatFiniteNonNeg(t, "CompilerCostUSD", rep.NetSavings.CompilerCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "ValidatorCostUSD", rep.NetSavings.ValidatorCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "TotalOperatingCostUSD", rep.NetSavings.TotalOperatingCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "UpstreamCacheSavedUSD", rep.NetSavings.UpstreamCacheSavedUSD)
	fuzzCheckFloatFinite(t, "NetSavedUSD", rep.NetSavings.NetSavedUSD)
	fuzzCheckFloatFinite(t, "NetCostReductionPct", rep.NetSavings.NetCostReductionPct)
	fuzzCheckFloatFiniteNonNeg(t, "CompilerCostRatioPct", rep.NetSavings.CompilerCostRatioPct)
	fuzzCheckFloatFiniteNonNeg(t, "UnattributedOperatingCostUSD", rep.Breakdowns.UnattributedOperatingCostUSD)
	fuzzCheckFloatFiniteNonNeg(t, "EstimatedCompilerCostUSD", rep.DryRunPotential.EstimatedCompilerCostUSD)
	for i, pt := range rep.Points {
		if pt.ProxyRequests < 0 || pt.ProxyOrig < 0 || pt.ProxySaved < 0 || pt.ProxyTotalSent < 0 ||
			pt.CompileOrig < 0 || pt.CompileSaved < 0 || pt.DryRunOrig < 0 || pt.DryRunSaved < 0 {
			t.Fatalf("negative series point[%d]: %+v", i, pt)
		}
		fuzzCheckFloatFiniteNonNeg(t, "pt.GrossSavedUSD", pt.GrossSavedUSD)
		fuzzCheckFloatFiniteNonNeg(t, "pt.CompilerCostUSD", pt.CompilerCostUSD)
		fuzzCheckFloatFiniteNonNeg(t, "pt.ValidatorCostUSD", pt.ValidatorCostUSD)
		fuzzCheckFloatFinite(t, "pt.NetSavedUSD", pt.NetSavedUSD)
	}
}

func fuzzVerifyStreamJSONParity(t *testing.T, s *MemoryLedgerStore) []byte {
	t.Helper()
	s.mu.RLock()
	var entries []LedgerEntry
	if s.entriesLen > 0 {
		entries = make([]LedgerEntry, s.entriesLen)
		p1, p2 := s.entriesSlicesLocked()
		n := copy(entries, p1)
		copy(entries[n:], p2)
	}
	var calls []ModelCallEntry
	if len(s.modelCalls) > 0 {
		calls = append([]ModelCallEntry(nil), s.modelCalls...)
	}
	var compiles []CompileLedgerEntry
	if len(s.compiles) > 0 {
		compiles = append([]CompileLedgerEntry(nil), s.compiles...)
	}
	var rollupsSnap []rollupSnapshotEntry
	var rollupsMap map[string]LedgerRollupBucket
	if len(s.rollups) > 0 {
		rollupsSnap = make([]rollupSnapshotEntry, 0, len(s.rollups))
		rollupsMap = make(map[string]LedgerRollupBucket, len(s.rollups))
		for m, rb := range s.rollups {
			k := strconv.FormatInt(m, 10)
			cp := cloneRollupBucket(rb)
			rollupsSnap = append(rollupsSnap, rollupSnapshotEntry{key: k, bucket: cp})
			rollupsMap[k] = cp
		}
	}
	var accepted []AcceptedCallID
	if s.callDedup != nil {
		accepted = s.callDedup.Snapshot()
	}
	s.mu.RUnlock()

	var streamOut bytes.Buffer
	bw := bufio.NewWriterSize(&streamOut, 4096)
	if _, err := writePersistedLedgerStream(bw, entries, calls, compiles, rollupsSnap, accepted, nil); err != nil {
		t.Fatalf("writePersistedLedgerStream failed: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("bufio Flush failed: %v", err)
	}

	expectedDoc := persistedLedgerDoc{
		SchemaVersion:   LedgerSchemaVersion,
		Entries:         entries,
		ModelCalls:      calls,
		Compiles:        compiles,
		Rollups:         rollupsMap,
		AcceptedCallIDs: accepted,
	}
	var wantBuf bytes.Buffer
	if err := json.NewEncoder(&wantBuf).Encode(expectedDoc); err != nil {
		t.Fatalf("json.NewEncoder failed: %v", err)
	}
	if !bytes.Equal(streamOut.Bytes(), wantBuf.Bytes()) {
		t.Fatalf("streamed ledger JSON differs from encoding/json:\nGOT:  %s\nWANT: %s", streamOut.String(), wantBuf.String())
	}
	if !json.Valid(streamOut.Bytes()) {
		t.Fatalf("streamed ledger JSON is invalid: %s", streamOut.String())
	}
	return streamOut.Bytes()
}

func fuzzAssertTotalsParity(t *testing.T, label string, got, want LedgerTotals) {
	t.Helper()
	if got.ProxyRequests != want.ProxyRequests ||
		got.AdoptedRequests != want.AdoptedRequests ||
		got.PassthroughRequests != want.PassthroughRequests ||
		got.UnmeteredRequests != want.UnmeteredRequests ||
		got.FailedRequests != want.FailedRequests ||
		got.DryRunRequests != want.DryRunRequests ||
		got.FullOrigTokens != want.FullOrigTokens ||
		got.FullSentTokens != want.FullSentTokens ||
		got.AdoptedOrigTokens != want.AdoptedOrigTokens ||
		got.AdoptedSavedTokens != want.AdoptedSavedTokens ||
		got.CompilerCalls != want.CompilerCalls ||
		got.ValidatorCalls != want.ValidatorCalls ||
		got.CompilerIn != want.CompilerIn ||
		got.CompilerOut != want.CompilerOut ||
		got.ValidatorIn != want.ValidatorIn ||
		got.ValidatorOut != want.ValidatorOut ||
		got.ExactCount != want.ExactCount ||
		got.EstimatedCount != want.EstimatedCount ||
		got.KnownOperatingCostCalls != want.KnownOperatingCostCalls ||
		got.UnknownOperatingCostCalls != want.UnknownOperatingCostCalls ||
		got.AnyPricing != want.AnyPricing ||
		got.AnyConsumerPricing != want.AnyConsumerPricing ||
		got.AnyCompilerPricing != want.AnyCompilerPricing ||
		got.AnyUnknownCompilerPricing != want.AnyUnknownCompilerPricing ||
		got.HasData != want.HasData ||
		got.PricingBasis != want.PricingBasis ||
		got.MeteringQuality != want.MeteringQuality {
		t.Fatalf("%s totals mismatch:\ngot =%+v\nwant=%+v", label, got, want)
	}
	closeUSD := func(name string, a, b float64) {
		if math.Abs(a-b) > 1e-9*(1+math.Abs(a)+math.Abs(b)) {
			t.Fatalf("%s %s mismatch: got=%v want=%v", label, name, a, b)
		}
	}
	closeUSD("GrossSavedUSD", got.GrossSavedUSD, want.GrossSavedUSD)
	closeUSD("CompilerCostUSD", got.CompilerCostUSD, want.CompilerCostUSD)
	closeUSD("ValidatorCostUSD", got.ValidatorCostUSD, want.ValidatorCostUSD)
	closeUSD("UpstreamCacheSavedUSD", got.UpstreamCacheSavedUSD, want.UpstreamCacheSavedUSD)
	closeUSD("SyncCompileUSD", got.CostBreakdown.SyncCompileUSD, want.CostBreakdown.SyncCompileUSD)
	closeUSD("AsyncWarmupUSD", got.CostBreakdown.AsyncWarmupUSD, want.CostBreakdown.AsyncWarmupUSD)
	closeUSD("FallbackCompileUSD", got.CostBreakdown.FallbackCompileUSD, want.CostBreakdown.FallbackCompileUSD)
	closeUSD("ValidatorUSD", got.CostBreakdown.ValidatorUSD, want.CostBreakdown.ValidatorUSD)
	closeUSD("ReaderUSD", got.CostBreakdown.ReaderUSD, want.CostBreakdown.ReaderUSD)
	closeUSD("ManualWorkbenchUSD", got.CostBreakdown.ManualWorkbenchUSD, want.CostBreakdown.ManualWorkbenchUSD)
	closeUSD("DryRunUSD", got.CostBreakdown.DryRunUSD, want.CostBreakdown.DryRunUSD)
}

func fuzzHashInput(capByte uint8, ops []byte, seedStr string) uint64 {
	var h uint64 = 14695981039346656037
	h = (h ^ uint64(capByte)) * 1099511628211
	for _, b := range ops {
		h = (h ^ uint64(b)) * 1099511628211
	}
	for i := 0; i < len(seedStr); i++ {
		h = (h ^ uint64(seedStr[i])) * 1099511628211
	}
	return h
}

func FuzzLedgerRingEvictionAndPersistence(f *testing.F) {
	// Seeds covering ring wrap-around, multi-batch eviction, model-call dedup,
	// expired pruning on SaveWithStatus, Reset, and special JSON characters.
	f.Add(uint8(4), []byte{0, 10, 20, 0, 11, 21, 0, 12, 22, 0, 13, 23, 0, 14, 24, 0, 15, 25, 4, 5, 6, 7, 8, 0, 0, 0, 16, 26, 2, 3, 1, 2, 3, 5, 6}, "disk-sync-req-<>&\"\\\n\t中文")
	f.Add(uint8(0), []byte{0, 1, 2, 0, 3, 4, 0, 5, 6, 7, 8, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 1, 2}, "disk-sync-cap1-wrap")
	f.Add(uint8(10), []byte{0, 1, 2, 0, 2, 3, 0, 3, 4, 0, 4, 5, 0, 5, 6, 0, 6, 7, 0, 7, 8, 0, 8, 9, 0, 9, 10, 0, 10, 11, 0, 11, 12, 0, 12, 13, 8, 0, 0, 0, 13, 14, 7, 6}, "\x00\x08\x0c\x1f\u2028\u2029\xff")
	f.Add(uint8(20), []byte{2, 1, 0, 2, 2, 0, 0, 3, 0, 0, 4, 0, 0, 5, 0, 0, 6, 0, 0, 7, 0, 0, 8, 0, 0, 9, 0, 8, 0, 0, 5, 6, 7, 0, 10, 1}, "disk-sync-expired")
	f.Add(uint8(31), []byte{1, 1, 2, 1, 1, 3, 1, 2, 4, 2, 5, 6, 3, 7, 8, 4, 5, 6, 8, 0, 0}, "calls-and-compiles")

	tmpDir := f.TempDir()
	ledgerPath := filepath.Join(tmpDir, "fuzz-ring-ledger.json")

	f.Fuzz(func(t *testing.T, capByte uint8, ops []byte, seedStr string) {
		if len(ops) > 240 {
			ops = ops[:240]
		}
		// Cover cap=1..3 plus cap=4..32 heavily.
		var ringCap int
		if capByte < 3 {
			ringCap = int(capByte) + 1
		} else {
			ringCap = 4 + int((capByte-3)%29)
		}
		maxCalls := 4 + int(capByte%13)
		maxCompiles := 4 + int(capByte%9)

		store := NewMemoryLedgerStore(ringCap)
		store.SetMaxModelCalls(maxCalls)
		store.SetMaxCompiles(maxCompiles)

		ref := NewMemoryLedgerStore(256)
		ref.SetMaxModelCalls(256)
		ref.SetMaxCompiles(256)

		baseNow := time.Now().Truncate(time.Second)
		inputHash := fuzzHashInput(capByte, ops, seedStr)
		allowDiskSync := (inputHash & 0x7f) == 0 || strings.HasPrefix(seedStr, "disk-sync-")
		seqID := 0
		hasExpired := false
		didDiskRoundTrip := false
		// Track non-expired request IDs in exact insertion order to verify chronological order.
		var liveOrder []string

		for i := 0; i < len(ops); {
			op := ops[i] % 10
			i++
			var a, b byte
			if i < len(ops) {
				a = ops[i]
				i++
			}
			if i < len(ops) {
				b = ops[i]
				i++
			}

			switch op {
			case 0, 1, 2:
				// AppendRequest (weighted highest to drive multiple ring wraps).
				seqID++
				reqID := fmt.Sprintf("%s-%d", fuzzSafeString(seedStr, a, 24), seqID)
				if a%11 == 0 && seqID > 1 {
					// Duplicate request ID to test index overwrite semantics.
					reqID = fmt.Sprintf("%s-%d", fuzzSafeString(seedStr, a, 24), seqID-1)
				}
				tsOffsetSec := int64(a) * 45 // within last ~3h (safely inside 24h & retention)
				if op == 2 && b%7 == 0 {
					// Deliberately expired entry to exercise wrapped-ring pruning on SaveWithStatus.
					tsOffsetSec = int64(DefaultLedgerRetention/time.Second) + 7200 + int64(a)
					hasExpired = true
				}
				ts := baseNow.Add(-time.Duration(tsOffsetSec) * time.Second)

				origTok := int64(a)*17 + int64(b)
				savedTok := int64(b) * 3
				if b%5 == 0 {
					savedTok = 0
				}
				sentTok := origTok - savedTok
				if sentTok < 0 {
					sentTok = 0
				}
				mode := "live"
				outcome := "adopted"
				upstreamOK := true
				unmetered := false
				reason := ReasonAdoptedLLM
				if b%8 == 1 {
					mode = "dry_run"
					outcome = "dry_run"
					reason = ReasonDryRun
				} else if b%8 == 2 {
					upstreamOK = false
					outcome = "upstream_error"
					reason = ReasonUpstreamError
				} else if b%8 == 3 {
					unmetered = true
					outcome = "bypass"
					origTok = 0
					sentTok = 0
					savedTok = 0
					reason = ReasonPassthroughPolicy
				} else if savedTok == 0 {
					outcome = "passthrough"
					reason = ReasonTooShort
				}

				pricing := PricingSnapshot{}
				if a%3 != 0 {
					pricing = PricingSnapshot{
						ConsumerInputUSDPer1M:  float64(1+a%15) * 0.5,
						CompilerInputUSDPer1M:  float64(1+b%5) * 0.1,
						CompilerOutputUSDPer1M: float64(1+b%5) * 0.2,
						CacheReadDiscount:      float64(a%10) * 0.1,
						Configured:             true,
						ConsumerConfigured:     true,
						CompilerConfigured:     true,
					}
				}
				evt := RequestCompleted{
					RequestID:             reqID,
					DryRunExperimentID:    fmt.Sprintf("exp-%d", a%3),
					Timestamp:             ts,
					Protocol:              fuzzPickProtocol(a),
					ClientName:            fuzzPickClient(b),
					Profile:               "main",
					UpstreamModel:         fuzzPickModel(a ^ b),
					Outcome:               outcome,
					Mode:                  mode,
					Strategy:              "auto",
					CacheHit:              b%2 == 0,
					Unmetered:             unmetered,
					UpstreamOK:            upstreamOK,
					ReasonCode:            reason,
					OriginalTokens:        origTok,
					SentTokens:            sentTok,
					SavedTokens:           savedTok,
					UpstreamCachedTokens:  int64(a % 40),
					CompilerInputTokens:   int64(a%50) * 2,
					CompilerOutputTokens:  int64(b%30) * 2,
					ValidatorInputTokens:  int64(a%20) * 2,
					ValidatorOutputTokens: int64(b%15) * 2,
					ModelCallsAccounted:   a%2 == 0,
					ExactMetering:         b%3 == 0,
					PricingSnapshot:       pricing,
				}
				if err := store.AppendRequest(evt); err != nil {
					t.Fatalf("AppendRequest: %v", err)
				}
				if err := ref.AppendRequest(evt); err != nil {
					t.Fatalf("ref AppendRequest: %v", err)
				}
				if tsOffsetSec < int64(DefaultLedgerRetention/time.Second) {
					liveOrder = append(liveOrder, reqID)
				}

			case 3:
				// AppendModelCall (including duplicate CallIDs to exercise callDedup).
				seqID++
				callID := fmt.Sprintf("mc-%d", seqID)
				if a%4 == 0 && seqID > 1 {
					callID = fmt.Sprintf("mc-%d", seqID-1)
				}
				if a%9 == 0 {
					callID = ""
				}
				ts := baseNow.Add(-time.Duration(int64(b)*30) * time.Second)
				pricing := PricingSnapshot{}
				if b%2 == 0 {
					pricing = PricingSnapshot{
						CompilerInputUSDPer1M:  0.14,
						CompilerOutputUSDPer1M: 0.28,
						Configured:             true,
						CompilerConfigured:     true,
					}
				}
				mc := ModelCallCompleted{
					CallID:        callID,
					RequestID:     fmt.Sprintf("%s-%d", fuzzSafeString(seedStr, a, 24), max(1, seqID-1)),
					ClientName:    fuzzPickClient(a),
					UpstreamModel: fuzzPickModel(b),
					Purpose:       fuzzPickPurpose(a),
					Profile:       "main",
					Model:         "deepseek-chat",
					InputTokens:   int64(a) * 10,
					OutputTokens:  int64(b) * 5,
					Pricing:       pricing,
					Timestamp:     ts,
				}
				if err := store.AppendModelCall(mc); err != nil {
					t.Fatalf("AppendModelCall: %v", err)
				}
				if err := ref.AppendModelCall(mc); err != nil {
					t.Fatalf("ref AppendModelCall: %v", err)
				}

			case 4:
				// AppendCompile
				orig := int64(a)*20 + 1
				comp := int64(b) * 10
				if comp > orig {
					comp = orig
				}
				cc := CompileCompleted{
					Timestamp:      baseNow.Add(-time.Duration(int64(a)*20) * time.Second),
					OriginalTokens: orig,
					CompiledTokens: comp,
					ReducedTokens:  orig - comp,
					ExactMetering:  b%2 == 0,
				}
				if err := store.AppendCompile(cc); err != nil {
					t.Fatalf("AppendCompile: %v", err)
				}
				if err := ref.AppendCompile(cc); err != nil {
					t.Fatalf("ref AppendCompile: %v", err)
				}

			case 5:
				// QueryRecent + QueryByRequestID + order integrity.
				fuzzAssertRingInvariants(t, store, ringCap)
				cnt := store.Count()
				recent := store.QueryRecent(cnt + 5)
				if len(recent) != cnt {
					t.Fatalf("QueryRecent(%d) returned %d, want %d", cnt+5, len(recent), cnt)
				}
				if !hasExpired && cnt > 0 {
					refRecent := ref.QueryRecent(cnt)
					if len(refRecent) != cnt {
						t.Fatalf("ref QueryRecent len=%d, want %d", len(refRecent), cnt)
					}
					for k := range recent {
						if recent[k].RequestID != refRecent[k].RequestID || recent[k].UnixTS != refRecent[k].UnixTS {
							t.Fatalf("QueryRecent[%d] mismatch: got=(%q,%d) want=(%q,%d)",
								k, recent[k].RequestID, recent[k].UnixTS, refRecent[k].RequestID, refRecent[k].UnixTS)
						}
					}
					// Check QueryByRequestID finds the newest entry (when non-whitespace trimmed).
					newestID := recent[0].RequestID
					if trimmed := strings.TrimSpace(newestID); trimmed != "" && trimmed == newestID {
						lk := store.QueryByRequestID(newestID)
						if !lk.Found || lk.Entry == nil || lk.Entry.RequestID != newestID {
							t.Fatalf("QueryByRequestID(%q) failed: %+v", newestID, lk)
						}
					}
				}

			case 6:
				// QueryReport + TotalsStructSnapshot invariants & parity against unbounded ref.
				tot := store.TotalsStructSnapshot()
				fuzzAssertTotalsNonNeg(t, tot, true)
				rangeKey := []string{"1h", "24h", "7d"}[a%3]
				rep, err := store.QueryReport(rangeKey, baseNow)
				if err != nil {
					t.Fatalf("QueryReport(%s): %v", rangeKey, err)
				}
				fuzzAssertReportNonNeg(t, rep, true)
				if !hasExpired {
					refTot := ref.TotalsStructSnapshot()
					fuzzAssertTotalsParity(t, "in-memory vs ref", tot, refTot)
					refRep, err := ref.QueryReport(rangeKey, baseNow)
					if err != nil {
						t.Fatalf("ref QueryReport(%s): %v", rangeKey, err)
					}
					if rep.ProxyActual.Requests != refRep.ProxyActual.Requests ||
						rep.ProxyActual.SavedTokens != refRep.ProxyActual.SavedTokens ||
						rep.ProxyActual.TotalOrigTokens != refRep.ProxyActual.TotalOrigTokens ||
						rep.ProxyActual.TotalSentTokens != refRep.ProxyActual.TotalSentTokens ||
						rep.CompilerWorkbench.Events != refRep.CompilerWorkbench.Events ||
						rep.DryRunPotential.Requests != refRep.DryRunPotential.Requests {
						t.Fatalf("QueryReport(%s) bounded vs ref mismatch:\nbounded=%+v / %+v / %+v\nref    =%+v / %+v / %+v",
							rangeKey, rep.ProxyActual, rep.CompilerWorkbench, rep.DryRunPotential,
							refRep.ProxyActual, refRep.CompilerWorkbench, refRep.DryRunPotential)
					}
				}

			case 7:
				// Explicit callDedup Prune (including out-of-order timestamps).
				store.mu.RLock()
				cd := store.callDedup
				store.mu.RUnlock()
				if cd != nil {
					pruneAt := baseNow.Unix() + int64(a)*60
					cd.Prune(pruneAt)
					if cd.Len() > max(DefaultMaxModelCalls, maxCalls) {
						t.Fatalf("callDedup exceeded cap: %d", cd.Len())
					}
				}

			case 8:
				// Streamed JSON parity check (fast, zero-disk) + optional real disk SaveWithStatus -> Load round-trip.
				fuzzAssertRingInvariants(t, store, ringCap)
				_ = fuzzVerifyStreamJSONParity(t, store)

				// Perform at most one real fsync SaveWithStatus + Load per fuzz execution when deterministically selected
				// by inputHash (and always on seed shapes), keeping fuzz throughput high while exercising full atomic
				// disk persistence + wrapped-ring expiration prune.
				if !didDiskRoundTrip && allowDiskSync {
					didDiskRoundTrip = true
					wrote, err := store.SaveWithStatus(ledgerPath)
					if err != nil {
						t.Fatalf("SaveWithStatus: %v", err)
					}
					fuzzAssertRingInvariants(t, store, ringCap)
					// Clean no-op on immediate second save.
					if wrote2, err2 := store.SaveWithStatus(ledgerPath); err2 != nil || wrote2 {
						t.Fatalf("second SaveWithStatus expected clean no-op, got wrote=%v err=%v", wrote2, err2)
					}
					if wrote {
						// Verify persisted file matches encoding/json schema and reloads identically.
						reloaded := NewMemoryLedgerStore(ringCap)
						reloaded.SetMaxModelCalls(maxCalls)
						reloaded.SetMaxCompiles(maxCompiles)
						if err := reloaded.Load(ledgerPath); err != nil {
							t.Fatalf("Load after SaveWithStatus: %v", err)
						}
						fuzzAssertRingInvariants(t, reloaded, ringCap)
						if reloaded.Count() != store.Count() {
							t.Fatalf("reloaded Count=%d != store Count=%d", reloaded.Count(), store.Count())
						}
						if reloaded.ModelCallCount() != store.ModelCallCount() {
							t.Fatalf("reloaded ModelCallCount=%d != store ModelCallCount=%d", reloaded.ModelCallCount(), store.ModelCallCount())
						}
						origRecent := store.QueryRecent(ringCap)
						relRecent := reloaded.QueryRecent(ringCap)
						if len(origRecent) != len(relRecent) {
							t.Fatalf("reloaded QueryRecent len=%d != %d", len(relRecent), len(origRecent))
						}
						for k := range origRecent {
							// Invalid UTF-8 bytes are replaced 1-for-1 with U+FFFD by encoding/json.
							wantID := fuzzJSONNormalizeUTF8(origRecent[k].RequestID)
							if relRecent[k].RequestID != wantID || relRecent[k].UnixTS != origRecent[k].UnixTS ||
								relRecent[k].OriginalTokens != origRecent[k].OriginalTokens || relRecent[k].SavedTokens != origRecent[k].SavedTokens {
								t.Fatalf("reloaded recent[%d] mismatch:\ngot =%+v\nwant=%+v", k, relRecent[k], origRecent[k])
							}
						}
						fuzzAssertTotalsParity(t, "reloaded vs store", reloaded.TotalsStructSnapshot(), store.TotalsStructSnapshot())
						// Verify exact JSON parity on the reloaded store too.
						_ = fuzzVerifyStreamJSONParity(t, reloaded)
						// Normalize already-recorded IDs in liveOrder & ref since store just passed through JSON round-trip.
						for k := range liveOrder {
							liveOrder[k] = fuzzJSONNormalizeUTF8(liveOrder[k])
						}
						ref.mu.Lock()
						for k := range ref.entries {
							ref.entries[k].RequestID = fuzzJSONNormalizeUTF8(ref.entries[k].RequestID)
						}
						ref.invalidateRequestIndexLocked()
						ref.mu.Unlock()
						// Continue operating on reloaded store to verify post-Load ring wrap.
						store = reloaded
					}
				}

			case 9:
				// Reset only occasionally (when b == 0) so we mostly accumulate wraps & evictions.
				if b == 0 {
					if err := store.Reset(); err != nil {
						t.Fatalf("Reset: %v", err)
					}
					if err := ref.Reset(); err != nil {
						t.Fatalf("ref Reset: %v", err)
					}
					hasExpired = false
					liveOrder = liveOrder[:0]
					if store.Count() != 0 {
						t.Fatalf("Count after Reset=%d, want 0", store.Count())
					}
				}
			}
		}

		// Final end-of-sequence invariant & JSON stream parity check.
		fuzzAssertRingInvariants(t, store, ringCap)
		tot := store.TotalsStructSnapshot()
		fuzzAssertTotalsNonNeg(t, tot, true)
		rep, err := store.QueryReport("24h", baseNow)
		if err != nil {
			t.Fatalf("final QueryReport: %v", err)
		}
		fuzzAssertReportNonNeg(t, rep, true)
		_ = fuzzVerifyStreamJSONParity(t, store)

		if !hasExpired {
			fuzzAssertTotalsParity(t, "final vs ref", tot, ref.TotalsStructSnapshot())
			// Verify chronological order of live entries matches the exact tail of liveOrder.
			gotRecent := store.QueryRecent(ringCap)
			if len(gotRecent) > len(liveOrder) {
				t.Fatalf("live entries %d > total appended %d", len(gotRecent), len(liveOrder))
			}
			for k := range gotRecent {
				wantID := liveOrder[len(liveOrder)-1-k]
				if gotRecent[k].RequestID != wantID {
					t.Fatalf("final chronological order[%d]=%q, want %q", k, gotRecent[k].RequestID, wantID)
				}
			}
		}
	})
}

func FuzzLedgerJSONLoadCorrupt(f *testing.F) {
	now := time.Now().Unix()
	nowMin := floorDiv64(now, 60)

	validV2, _ := json.Marshal(persistedLedgerDoc{
		SchemaVersion: LedgerSchemaVersion,
		Entries: []LedgerEntry{
			{
				RequestID:      "ok-1",
				UnixTS:         now - 60,
				Protocol:       "openai",
				ClientName:     "Codex",
				UpstreamModel:  "gpt-4o",
				Outcome:        "adopted",
				Mode:           "live",
				UpstreamOK:     true,
				OriginalTokens: 1000,
				SentTokens:     600,
				SavedTokens:    400,
			},
		},
		ModelCalls: []ModelCallEntry{
			{
				CallID:       "c-1",
				RequestID:    "ok-1",
				UnixTS:       now - 60,
				Purpose:      PurposeProxySyncCompile,
				InputTokens:  100,
				OutputTokens: 50,
				CostUSD:      0.001,
			},
		},
		Compiles: []CompileLedgerEntry{
			{UnixTS: now - 30, OriginalTokens: 500, CompiledTokens: 300, ReducedTokens: 200},
		},
		Rollups: map[string]LedgerRollupBucket{
			strconv.FormatInt(nowMin-2, 10): {
				DroppedEntries:  2,
				ProxyRequests:   2,
				AdoptedRequests: 2,
				TotalOrigTokens: 800,
				TotalSentTokens: 500,
				SavedTokens:     300,
			},
		},
		AcceptedCallIDs: []AcceptedCallID{{CallID: "c-1", UnixTS: now - 60}},
	})

	seeds := [][]byte{
		[]byte(``),
		[]byte(`{`),
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"schema_version":"ledger-v999","entries":[]}`),
		[]byte(`{"schema_version":"ledger-v1","entries":null}`),
		validV2,
		[]byte(fmt.Sprintf(`{"schema_version":"ledger-v2","entries":[{"request_id":"neg","unix_ts":%d,"mode":"live","upstream_ok":true,"original_tokens":100,"sent_tokens":-50,"saved_tokens":20,"compiler_input_tokens":-10,"gross_saved_usd":-1.5,"compiler_cost_usd":-0.5}]}`, now-10)),
		[]byte(fmt.Sprintf(`{"schema_version":"ledger-v2","entries":[{"request_id":"huge","unix_ts":%d,"mode":"live","upstream_ok":true,"original_tokens":9223372036854775807,"sent_tokens":10,"saved_tokens":9223372036854775807}]}`, now-10)),
		[]byte(fmt.Sprintf(`{"schema_version":"ledger-v2","entries":[],"rollups":{"%d":{"dropped_entries":-5,"proxy_requests":-1,"total_orig_tokens":-100,"saved_tokens":-50,"gross_saved_usd":-2.5,"compiler_cost_usd":-1.0},"not-a-number":{"proxy_requests":1},"-9223372036854775808":{"proxy_requests":1},"9223372036854775807":{"proxy_requests":1}}}`, nowMin)),
		[]byte(fmt.Sprintf(`{"schema_version":"ledger-v2","entries":[],"model_calls":[{"call_id":"dup","unix_ts":%d,"input_tokens":-1,"output_tokens":5,"cost_usd":-0.1},{"call_id":"dup","unix_ts":%d,"input_tokens":10,"output_tokens":5,"cost_usd":0.1}],"compiles":[{"unix_ts":%d,"original_tokens":100,"compiled_tokens":-50,"reduced_tokens":50}]}`, now-5, now-5, now-5)),
		[]byte(`{"schema_version":"ledger-v2","entries":[{` + strings.Repeat(`"a":1,`, 900) + `"b":2}]}`),
		[]byte("\xff\xfe\x00\x01{\"schema_version\":\"ledger-v2\"}"),
	}
	for i, s := range seeds {
		f.Add(s, uint8(4+i%12), uint8(i%4), "ok-1")
	}

	tmpDir := f.TempDir()
	path := filepath.Join(tmpDir, "corrupt-ledger.json")

	f.Fuzz(func(t *testing.T, raw []byte, capByte uint8, rangeSel uint8, reqID string) {
		if len(raw) > 16*1024 {
			raw = raw[:16*1024]
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		ringCap := 1 + int(capByte%32)
		maxCalls := 1 + int(capByte%16)
		maxCompiles := 1 + int(capByte%16)

		store := NewMemoryLedgerStore(ringCap)
		store.SetMaxModelCalls(maxCalls)
		store.SetMaxCompiles(maxCompiles)

		loadErr := store.Load(path)

		// Store must ALWAYS remain internally consistent and panic-free regardless of loadErr.
		fuzzAssertRingInvariants(t, store, ringCap)
		_ = store.QueryRecent(int(capByte) % 25)
		_ = store.QueryByRequestID(reqID)
		tot := store.TotalsStructSnapshot()

		if loadErr != nil {
			if rangeSel&7 == 0 {
				if _, qErr := store.QueryReport("24h", time.Now()); qErr != nil {
					t.Fatalf("QueryReport after failed Load returned error: %v", qErr)
				}
			}
			return
		}

		ranges := []string{"1h", "24h", "7d", ""}
		rangeKey := ranges[int(rangeSel)%len(ranges)]
		rep, qErr := store.QueryReport(rangeKey, time.Now())
		if qErr != nil {
			t.Fatalf("QueryReport(%q) returned unexpected error: %v", rangeKey, qErr)
		}
		if rangeSel&3 == 0 {
			// Invalid range key must return an error gracefully without panicking.
			if _, badErr := store.QueryReport("invalid-range", time.Now()); badErr == nil {
				t.Fatalf("expected error for invalid range key")
			}
		}

		if loadErr == nil {
			// Verify Load rejected negative fields on every retained record and kept rollups bounded.
			store.mu.RLock()
			if len(store.rollups) > maxRollupMinutes {
				store.mu.RUnlock()
				t.Fatalf("loaded rollups exceeded maxRollupMinutes: %d", len(store.rollups))
			}
			overflowRisk := false
			const safeInt64 = int64(1) << 52
			const safeFloat = 1e100
			p1, p2 := store.entriesSlicesLocked()
			for _, slice := range [][]LedgerEntry{p1, p2} {
				for i := range slice {
					e := &slice[i]
					if e.OriginalTokens < 0 || e.SentTokens < 0 || e.SavedTokens < 0 ||
						e.CompilerInputTokens < 0 || e.CompilerOutputTokens < 0 ||
						e.ValidatorInputTokens < 0 || e.ValidatorOutputTokens < 0 ||
						e.OriginalCostUSD < 0 || e.GrossSavedUSD < 0 ||
						e.CompilerCostUSD < 0 || e.ValidatorCostUSD < 0 || e.UpstreamCacheSavedUSD < 0 {
						store.mu.RUnlock()
						t.Fatalf("Load retained negative entry fields: %+v", *e)
					}
					if e.OriginalTokens > safeInt64 || e.SentTokens > safeInt64 || e.SavedTokens > safeInt64 ||
						e.CompilerInputTokens > safeInt64 || e.CompilerOutputTokens > safeInt64 ||
						e.ValidatorInputTokens > safeInt64 || e.ValidatorOutputTokens > safeInt64 ||
						e.OriginalCostUSD > safeFloat || e.GrossSavedUSD > safeFloat ||
						e.CompilerCostUSD > safeFloat || e.ValidatorCostUSD > safeFloat || e.UpstreamCacheSavedUSD > safeFloat {
						overflowRisk = true
					}
				}
			}
			for i := range store.modelCalls {
				mc := &store.modelCalls[i]
				if mc.InputTokens < 0 || mc.OutputTokens < 0 || mc.CostUSD < 0 {
					store.mu.RUnlock()
					t.Fatalf("Load retained negative modelCall fields: %+v", *mc)
				}
				if mc.InputTokens > safeInt64 || mc.OutputTokens > safeInt64 || mc.CostUSD > safeFloat {
					overflowRisk = true
				}
			}
			for i := range store.compiles {
				c := &store.compiles[i]
				if c.OriginalTokens < 0 || c.CompiledTokens < 0 || c.ReducedTokens < 0 {
					store.mu.RUnlock()
					t.Fatalf("Load retained negative compile fields: %+v", *c)
				}
				if c.OriginalTokens > safeInt64 || c.CompiledTokens > safeInt64 || c.ReducedTokens > safeInt64 {
					overflowRisk = true
				}
			}
			for _, rb := range store.rollups {
				if !isValidRollupBucketForLoad(rb) {
					store.mu.RUnlock()
					t.Fatalf("Load retained negative rollup bucket fields: %+v", *rb)
				}
				if rb.TotalOrigTokens > safeInt64 || rb.TotalSentTokens > safeInt64 || rb.SavedTokens > safeInt64 ||
					rb.GrossSavedUSD > safeFloat || rb.CompilerCostUSD > safeFloat || rb.ValidatorCostUSD > safeFloat ||
					rb.OrigCostUSD > safeFloat || rb.UpstreamCacheSavedUSD > safeFloat {
					overflowRisk = true
				}
			}
			store.mu.RUnlock()

			if !overflowRisk {
				fuzzAssertTotalsNonNeg(t, tot, false)
				fuzzAssertReportNonNeg(t, rep, false)
			}
			// Verify valid UTF-8 / JSON output if re-streamed.
			out := fuzzVerifyStreamJSONParity(t, store)
			if !utf8.Valid(out) {
				t.Fatalf("re-streamed ledger is not valid UTF-8")
			}
		}
	})
}
