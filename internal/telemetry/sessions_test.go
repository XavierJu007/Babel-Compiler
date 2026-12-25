package telemetry

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEstimateModelContextWindow(t *testing.T) {
	cases := []struct {
		model string
		want  int64
	}{
		{"claude-sonnet-4-5", 200000},
		{"claude-opus-4-1-20250805", 200000},
		{"anthropic/claude-3-7-sonnet", 200000},
		{"us.anthropic.claude-sonnet-4-v1:0", 200000},
		{"gpt-5", 272000},
		{"gpt-5.2-codex", 272000},
		{"openai/gpt-5-mini", 272000},
		{"gpt-4.1", 1047576},
		{"gpt-4.1-mini", 1047576},
		{"o1", 200000},
		{"o1-preview", 200000},
		{"o3-mini", 200000},
		{"o4-mini", 200000},
		{"gpt-4o", 128000},
		{"gpt-4o-mini", 128000},
		{"gemini-2.5-pro", 1048576},
		{"gemini-2.0-flash", 1048576},
		{"models/gemini-1.5-pro", 1048576},
		{"deepseek-chat", 128000},
		{"deepseek-reasoner", 128000},
		{"qwen2.5:7b", 128000},
		{"", 128000},
	}
	for _, tc := range cases {
		if got := EstimateModelContextWindow(tc.model); got != tc.want {
			t.Errorf("EstimateModelContextWindow(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}
}

func TestSessionTrackerGrowthWatermarksAndJSONContract(t *testing.T) {
	tracker := NewSessionTracker()
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	// Empty report: sessions must serialize as [] (never null).
	emptyRep, err := tracker.QueryReport("24h", now)
	if err != nil {
		t.Fatalf("empty QueryReport: %v", err)
	}
	if emptyRep.Sessions == nil || len(emptyRep.Sessions) != 0 || emptyRep.SessionsTotal != 0 {
		t.Fatalf("unexpected empty report: %+v", emptyRep)
	}
	rawEmpty, err := json.Marshal(emptyRep)
	if err != nil {
		t.Fatalf("marshal empty report: %v", err)
	}
	if !strings.Contains(string(rawEmpty), `"sessions":[]`) {
		t.Fatalf("expected non-null empty sessions array, got: %s", string(rawEmpty))
	}

	// Invalid range returns error.
	if _, err := tracker.QueryReport("30d", now); err == nil {
		t.Fatalf("expected error for invalid range 30d")
	}

	// Session A (critical: >= 85% utilization on 200k Claude window, seen 2m ago -> active)
	fpA := sha256.Sum256([]byte("session-a"))
	idA := FormatSessionID(fpA)
	for i := 0; i < 4; i++ {
		sent := int64(115000 + i*20000) // 115k -> 135k -> 155k -> 175k (87.5%, +20k/turn, ~1 turn left)
		orig := sent + 10000
		tracker.RecordTurn(SessionTurnInput{
			SessionID:    idA,
			ClientName:   "Claude Code",
			Protocol:     "anthropic",
			Model:        "claude-sonnet-4-5",
			Timestamp:    now.Add(-time.Duration(10-i*2) * time.Minute),
			OrigTokens:   orig,
			SentTokens:   sent,
			SavedTokens:  10000,
			CachedTokens: 80000,
			NetSavedUSD:  0.03,
			FastTier:     i == 3, // fast-tier on turn 4 must NOT overwrite primary model
			GuardAlert:   i == 2,
			Outcome:      "adopted",
		})
	}
	// Verify fast-tier with different model does not corrupt session primary model.
	tracker.RecordTurn(SessionTurnInput{
		SessionID:    idA,
		ClientName:   "Claude Code",
		Protocol:     "anthropic",
		Model:        "gpt-4o-mini",
		Timestamp:    now.Add(-1 * time.Minute),
		OrigTokens:   185000,
		SentTokens:   175000,
		SavedTokens:  10000,
		CachedTokens: 0,
		NetSavedUSD:  0.02,
		FastTier:     true,
		GuardAlert:   false,
		Outcome:      "adopted",
	})

	// Session B (warn: ~75% utilization on 128k gpt-4o window, seen 20m ago -> inactive)
	fpB := sha256.Sum256([]byte("session-b"))
	idB := FormatSessionID(fpB)
	for i := 0; i < 3; i++ {
		sent := int64(80000 + i*8000) // 80k -> 88k -> 96k (75%, +8k/turn, 32k/8k = 4 turns left -> warn)
		tracker.RecordTurn(SessionTurnInput{
			SessionID:   idB,
			ClientName:  "Codex",
			Protocol:    "responses",
			Model:       "gpt-4o",
			Timestamp:   now.Add(-time.Duration(30-i*5) * time.Minute),
			OrigTokens:  sent + 4000,
			SentTokens:  sent,
			SavedTokens: 4000,
			NetSavedUSD: 0.01,
			Outcome:     "adopted",
		})
	}

	// Session C (ok: 30% utilization, shrinking -> estimated_turns_remaining = -1, seen 5m ago -> active)
	fpC := sha256.Sum256([]byte("session-c"))
	idC := FormatSessionID(fpC)
	tracker.RecordTurn(SessionTurnInput{
		SessionID:   idC,
		ClientName:  "Gemini CLI",
		Protocol:    "gemini",
		Model:       "gemini-2.5-pro",
		Timestamp:   now.Add(-8 * time.Minute),
		OrigTokens:  350000,
		SentTokens:  350000,
		SavedTokens: 0,
		Outcome:     "passthrough",
	})
	tracker.RecordTurn(SessionTurnInput{
		SessionID:   idC,
		ClientName:  "Gemini CLI",
		Protocol:    "gemini",
		Model:       "gemini-2.5-pro",
		Timestamp:   now.Add(-5 * time.Minute),
		OrigTokens:  320000,
		SentTokens:  314573, // ~30% of 1048576, shrinking
		SavedTokens: 5427,
		Outcome:     "adopted",
	})

	// Session D (seen 2 hours ago -> included in 24h, excluded from 1h)
	fpD := sha256.Sum256([]byte("session-d"))
	idD := FormatSessionID(fpD)
	tracker.RecordTurn(SessionTurnInput{
		SessionID:   idD,
		ClientName:  "OpenAI SDK",
		Protocol:    "openai",
		Model:       "gpt-5",
		Timestamp:   now.Add(-2 * time.Hour),
		OrigTokens:  50000,
		SentTokens:  40000,
		SavedTokens: 10000,
		Outcome:     "adopted",
	})

	rep24h, err := tracker.QueryReport("24h", now)
	if err != nil {
		t.Fatalf("QueryReport(24h): %v", err)
	}
	if rep24h.SessionsTotal != 4 {
		t.Fatalf("24h SessionsTotal = %d, want 4", rep24h.SessionsTotal)
	}
	if rep24h.ActiveSessions != 2 {
		t.Fatalf("24h ActiveSessions = %d, want 2 (A and C within 15m)", rep24h.ActiveSessions)
	}
	if rep24h.WatermarkAlerts != 2 {
		t.Fatalf("24h WatermarkAlerts = %d, want 2 (A critical + B warn)", rep24h.WatermarkAlerts)
	}
	// Sorted by last_seen_at desc: A (-1m), C (-5m), B (-20m), D (-2h)
	wantOrder := []string{idA, idC, idB, idD}
	for i, wantID := range wantOrder {
		if rep24h.Sessions[i].SessionID != wantID {
			t.Fatalf("session[%d].SessionID = %s, want %s", i, rep24h.Sessions[i].SessionID, wantID)
		}
	}

	sA := rep24h.Sessions[0]
	if sA.Model != "claude-sonnet-4-5" || sA.ContextWindowTokens != 200000 {
		t.Fatalf("Session A model/window corrupted by fast-tier: model=%q win=%d", sA.Model, sA.ContextWindowTokens)
	}
	if sA.Turns != 5 || sA.WatermarkLevel != WatermarkCritical {
		t.Fatalf("Session A turns=%d watermark=%q, want 5 / critical", sA.Turns, sA.WatermarkLevel)
	}
	if sA.WindowUtilizationPct != 87.5 {
		t.Fatalf("Session A util=%.2f, want 87.5", sA.WindowUtilizationPct)
	}
	if sA.AvgTokensPerTurn != 15000 || sA.EstimatedTurnsRemaining != 1 {
		t.Fatalf("Session A avg=%d estRem=%d, want 15000 / 1", sA.AvgTokensPerTurn, sA.EstimatedTurnsRemaining)
	}
	if sA.CacheHitTurns != 4 || sA.CacheHitRatePct != 80.0 {
		t.Fatalf("Session A cache=%d (%.2f%%), want 4 (80%%)", sA.CacheHitTurns, sA.CacheHitRatePct)
	}
	if sA.FastTierTurns != 2 || sA.FastTierRatePct != 40.0 {
		t.Fatalf("Session A fastTier=%d (%.2f%%), want 2 (40%%)", sA.FastTierTurns, sA.FastTierRatePct)
	}
	if sA.GuardAlertTurns != 1 {
		t.Fatalf("Session A guardAlertTurns=%d, want 1", sA.GuardAlertTurns)
	}
	if sA.NetSavedUSD != 0.14 {
		t.Fatalf("Session A netSavedUSD=%.6f, want 0.14", sA.NetSavedUSD)
	}

	sC := rep24h.Sessions[1]
	if sC.EstimatedTurnsRemaining != -1 || sC.WatermarkLevel != WatermarkOK {
		t.Fatalf("Session C estRem=%d watermark=%q, want -1 / ok", sC.EstimatedTurnsRemaining, sC.WatermarkLevel)
	}

	sB := rep24h.Sessions[2]
	if sB.WatermarkLevel != WatermarkWarn || sB.EstimatedTurnsRemaining != 4 {
		t.Fatalf("Session B watermark=%q estRem=%d, want warn / 4", sB.WatermarkLevel, sB.EstimatedTurnsRemaining)
	}

	// Range 1h excludes Session D (-2h).
	rep1h, err := tracker.QueryReport("1h", now)
	if err != nil {
		t.Fatalf("QueryReport(1h): %v", err)
	}
	if rep1h.SessionsTotal != 3 {
		t.Fatalf("1h SessionsTotal = %d, want 3", rep1h.SessionsTotal)
	}

	// Verify exact JSON keys on SessionReport / SessionSummary / SessionTurnPoint.
	raw, err := json.Marshal(rep24h)
	if err != nil {
		t.Fatalf("json.Marshal(rep24h): %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	for _, k := range []string{"range", "sessions_total", "active_sessions", "watermark_alerts", "sessions", "updated_at"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("SessionReport missing JSON key %q", k)
		}
	}
	sessList := doc["sessions"].([]any)
	firstSess := sessList[0].(map[string]any)
	for _, k := range []string{
		"session_id", "client_name", "protocol", "model", "context_window_tokens",
		"started_at", "last_seen_at", "turns", "latest_context_tokens", "peak_context_tokens",
		"window_utilization_pct", "avg_tokens_per_turn", "estimated_turns_remaining", "watermark_level",
		"cache_hit_turns", "cache_hit_rate_pct", "fast_tier_turns", "fast_tier_rate_pct",
		"guard_alert_turns", "total_original_tokens", "total_saved_tokens", "savings_rate_pct",
		"net_saved_usd", "points",
	} {
		if _, ok := firstSess[k]; !ok {
			t.Errorf("SessionSummary missing JSON key %q", k)
		}
	}
	firstPt := firstSess["points"].([]any)[0].(map[string]any)
	for _, k := range []string{
		"turn", "timestamp", "orig_tokens", "sent_tokens", "saved_tokens",
		"cached_tokens", "fast_tier", "guard_alert", "outcome",
	} {
		if _, ok := firstPt[k]; !ok {
			t.Errorf("SessionTurnPoint missing JSON key %q", k)
		}
	}
}

func TestSessionTrackerWatermarkThresholdsAndPostCompactionRunway(t *testing.T) {
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)

	t.Run("turns_remaining_triggers_warn_and_critical_even_below_util_threshold", func(t *testing.T) {
		tr := NewSessionTracker()
		// 128k window: 50k -> 70k (54.7% util, +20k/turn, remaining=58k -> 2 turns -> critical!)
		tr.RecordTurn(SessionTurnInput{SessionID: "aaaaaaaaaaaa", Model: "gpt-4o", Timestamp: now.Add(-2 * time.Minute), OrigTokens: 50000, SentTokens: 50000})
		tr.RecordTurn(SessionTurnInput{SessionID: "aaaaaaaaaaaa", Model: "gpt-4o", Timestamp: now.Add(-1 * time.Minute), OrigTokens: 70000, SentTokens: 70000})

		// 128k window: 50k -> 62k (48.4% util, +12k/turn, remaining=66k -> 5 turns -> warn!)
		tr.RecordTurn(SessionTurnInput{SessionID: "bbbbbbbbbbbb", Model: "gpt-4o", Timestamp: now.Add(-2 * time.Minute), OrigTokens: 50000, SentTokens: 50000})
		tr.RecordTurn(SessionTurnInput{SessionID: "bbbbbbbbbbbb", Model: "gpt-4o", Timestamp: now.Add(-1 * time.Minute), OrigTokens: 62000, SentTokens: 62000})

		rep, err := tr.QueryReport("1h", now)
		if err != nil {
			t.Fatalf("QueryReport: %v", err)
		}
		byID := map[string]SessionSummary{}
		for _, s := range rep.Sessions {
			byID[s.SessionID] = s
		}
		if s := byID["aaaaaaaaaaaa"]; s.EstimatedTurnsRemaining != 2 || s.WatermarkLevel != WatermarkCritical {
			t.Fatalf("expected critical at 2 turns left, got %+v", s)
		}
		if s := byID["bbbbbbbbbbbb"]; s.EstimatedTurnsRemaining != 5 || s.WatermarkLevel != WatermarkWarn {
			t.Fatalf("expected warn at 5 turns left, got %+v", s)
		}
	})

	t.Run("post_compaction_growth_recomputes_runway", func(t *testing.T) {
		tr := NewSessionTracker()
		// Grew to 160k, then compacted to 30k, then grew to 50k (+20k/turn -> (200k-50k)/20k = 7 turns left -> ok)
		vals := []int64{120000, 160000, 30000, 50000}
		for i, v := range vals {
			tr.RecordTurn(SessionTurnInput{
				SessionID:  "cccccccccccc",
				Model:      "claude-sonnet-4-5",
				Timestamp:  now.Add(-time.Duration(4-i) * time.Minute),
				OrigTokens: v,
				SentTokens: v,
			})
		}
		rep, err := tr.QueryReport("1h", now)
		if err != nil {
			t.Fatalf("QueryReport: %v", err)
		}
		s := rep.Sessions[0]
		if s.AvgTokensPerTurn != 20000 || s.EstimatedTurnsRemaining != 7 || s.WatermarkLevel != WatermarkOK {
			t.Fatalf("post-compaction runway mismatch: avg=%d rem=%d level=%s", s.AvgTokensPerTurn, s.EstimatedTurnsRemaining, s.WatermarkLevel)
		}
		if s.PeakContextTokens != 160000 {
			t.Fatalf("expected peak=160000 preserved across compaction, got %d", s.PeakContextTokens)
		}
	})
}

func TestSessionTrackerLRUBoundsPointCapPrivacyAndConcurrency(t *testing.T) {
	tracker := NewSessionTracker()
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)

	// 1. Privacy: raw secret or prompt passed as SessionID is NEVER stored verbatim; always 12 lowercase hex.
	rawSecret := "sk-ant-api03-SUPERSECRET-RAW-PROMPT-CONTENT"
	tracker.RecordTurn(SessionTurnInput{
		SessionID:  rawSecret,
		ClientName: "Claude\x1b]0;HACK\x07Code",
		Protocol:   "anthropic",
		Model:      "claude-sonnet-4-5\x1b[31m",
		Timestamp:  now,
		OrigTokens: 1000,
		SentTokens: 800,
	})
	rep, err := tracker.QueryReport("1h", now)
	if err != nil {
		t.Fatalf("QueryReport: %v", err)
	}
	if len(rep.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(rep.Sessions))
	}
	got := rep.Sessions[0]
	if len(got.SessionID) != 12 || !isASCIIHex(got.SessionID) || strings.Contains(got.SessionID, "sk-") {
		t.Fatalf("SessionID violated 12-hex privacy invariant: %q", got.SessionID)
	}
	if strings.Contains(got.ClientName, "HACK") || strings.Contains(got.ClientName, "\x1b") || strings.Contains(got.Model, "\x1b") {
		t.Fatalf("ANSI escape leaked into sanitized labels: client=%q model=%q", got.ClientName, got.Model)
	}

	// 2. Bounded 128 LRU sessions & 64 points per session.
	tracker.Reset()
	for i := 0; i < DefaultMaxSessions+25; i++ {
		fp := sha256.Sum256([]byte(fmt.Sprintf("lru-session-%03d", i)))
		tracker.RecordTurn(SessionTurnInput{
			SessionID:  FormatSessionID(fp),
			ClientName: "Claude Code",
			Protocol:   "anthropic",
			Model:      "claude-sonnet-4-5",
			Timestamp:  now.Add(-time.Duration(200-i) * time.Second),
			OrigTokens: 2000,
			SentTokens: 1500,
		})
	}
	if tracker.Len() != DefaultMaxSessions {
		t.Fatalf("expected bounded %d sessions, got %d", DefaultMaxSessions, tracker.Len())
	}
	// Record 80 turns on one session -> points capped at 64, total turns = 80, latest turn = 80.
	hotFP := sha256.Sum256([]byte("lru-session-152"))
	hotID := FormatSessionID(hotFP)
	for turn := 0; turn < 79; turn++ {
		tracker.RecordTurn(SessionTurnInput{
			SessionID:   hotID,
			ClientName:  "Claude Code",
			Protocol:    "anthropic",
			Model:       "claude-sonnet-4-5",
			Timestamp:   now.Add(-time.Duration(79-turn) * time.Second),
			OrigTokens:  2000,
			SentTokens:  1500,
			SavedTokens: 500,
		})
	}
	rep, err = tracker.QueryReport("1h", now)
	if err != nil {
		t.Fatalf("QueryReport after cap: %v", err)
	}
	var hot *SessionSummary
	for i := range rep.Sessions {
		if rep.Sessions[i].SessionID == hotID {
			hot = &rep.Sessions[i]
			break
		}
	}
	if hot == nil {
		t.Fatalf("hot session %s missing from report", hotID)
	}
	if len(hot.Points) != DefaultMaxSessionPoints {
		t.Fatalf("expected points capped at %d, got %d", DefaultMaxSessionPoints, len(hot.Points))
	}
	if hot.Turns != 80 || hot.Points[0].Turn != 17 || hot.Points[len(hot.Points)-1].Turn != 80 {
		t.Fatalf("unexpected turns/window after cap: turns=%d first=%d last=%d", hot.Turns, hot.Points[0].Turn, hot.Points[len(hot.Points)-1].Turn)
	}

	// 3. Concurrency race test (writers + readers + reset).
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				fp := sha256.Sum256([]byte(fmt.Sprintf("conc-%d-%d", id, i%10)))
				tracker.RecordTurn(SessionTurnInput{
					SessionID:   FormatSessionID(fp),
					ClientName:  "Codex",
					Protocol:    "openai",
					Model:       "gpt-5",
					Timestamp:   now,
					OrigTokens:  int64(1000 * (i + 1)),
					SentTokens:  int64(800 * (i + 1)),
					SavedTokens: int64(200 * (i + 1)),
				})
				if i%5 == 0 {
					_, _ = tracker.QueryReport("24h", now)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestSessionTrackerIgnoresBlockedFailedZeroTokenAndSanitizesBidi(t *testing.T) {
	now := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)

	t.Run("blocked_failed_and_zero_turns_preserve_watermark_runway_and_rates", func(t *testing.T) {
		tr := NewSessionTracker()
		sid := "1234567890ab"

		// Turn 1 & Turn 2: effective growing turns on 200k Claude window (155k -> 175k, +20k/turn, 87.5% critical).
		tr.RecordTurn(SessionTurnInput{
			SessionID:    sid,
			ClientName:   "Claude Code",
			Protocol:     "anthropic",
			Model:        "claude-sonnet-4-5",
			Timestamp:    now.Add(-10 * time.Minute),
			OrigTokens:   170000,
			SentTokens:   155000,
			SavedTokens:  15000,
			CachedTokens: 100000,
			NetSavedUSD:  0.045,
			Outcome:      "adopted",
		})
		tr.RecordTurn(SessionTurnInput{
			SessionID:    sid,
			ClientName:   "Claude Code",
			Protocol:     "anthropic",
			Model:        "claude-sonnet-4-5",
			Timestamp:    now.Add(-8 * time.Minute),
			OrigTokens:   190000,
			SentTokens:   175000,
			SavedTokens:  15000,
			CachedTokens: 120000,
			NetSavedUSD:  0.045,
			Outcome:      "adopted",
		})

		// Intervening non-effective turns: guardrail_blocked (429), upstream_error (500), canceled, and 0-token turn.
		tr.RecordTurn(SessionTurnInput{
			SessionID:  sid,
			ClientName: "Claude Code",
			Protocol:   "anthropic",
			Model:      "claude-sonnet-4-5",
			Timestamp:  now.Add(-6 * time.Minute),
			GuardAlert: true,
			Outcome:    "guardrail_blocked",
		})
		tr.RecordTurn(SessionTurnInput{
			SessionID:   sid,
			ClientName:  "Claude Code",
			Protocol:    "anthropic",
			Model:       "claude-sonnet-4-5",
			Timestamp:   now.Add(-5 * time.Minute),
			OrigTokens:  195000,
			SentTokens:  195000,
			SavedTokens: 0,
			Outcome:     "upstream_error",
		})
		tr.RecordTurn(SessionTurnInput{
			SessionID:  sid,
			ClientName: "Claude Code",
			Protocol:   "anthropic",
			Model:      "claude-sonnet-4-5",
			Timestamp:  now.Add(-4 * time.Minute),
			OrigTokens: 195000,
			SentTokens: 195000,
			Outcome:    "canceled",
		})
		tr.RecordTurn(SessionTurnInput{
			SessionID:   sid,
			ClientName:  "Claude Code",
			Protocol:    "anthropic",
			Model:       "claude-sonnet-4-5",
			Timestamp:   now.Add(-3 * time.Minute),
			OrigTokens:  0,
			SentTokens:  0,
			SavedTokens: 9999, // P2-3: must be clamped to 0 when OrigTokens == 0
			Outcome:     "passthrough",
		})

		rep, err := tr.QueryReport("1h", now)
		if err != nil {
			t.Fatalf("QueryReport: %v", err)
		}
		if len(rep.Sessions) != 1 {
			t.Fatalf("expected 1 session, got %d", len(rep.Sessions))
		}
		s := rep.Sessions[0]
		if s.GuardAlertTurns != 1 {
			t.Fatalf("GuardAlertTurns = %d, want 1", s.GuardAlertTurns)
		}
		if len(s.Points) != 6 || s.Points[2].Outcome != "guardrail_blocked" || !s.Points[2].GuardAlert {
			t.Fatalf("expected 6 recorded points including guardrail_blocked, got %+v", s.Points)
		}
		if s.Points[5].SavedTokens != 0 {
			t.Fatalf("expected SavedTokens clamped to 0 when OrigTokens==0, got %d", s.Points[5].SavedTokens)
		}
		if s.LatestContextTokens != 175000 || s.PeakContextTokens != 175000 {
			t.Fatalf("watermark context skewed by failed/blocked turns: latest=%d peak=%d", s.LatestContextTokens, s.PeakContextTokens)
		}
		if s.WindowUtilizationPct != 87.5 || s.WatermarkLevel != WatermarkCritical {
			t.Fatalf("watermark alert masked: util=%.2f level=%s", s.WindowUtilizationPct, s.WatermarkLevel)
		}
		if s.AvgTokensPerTurn != 20000 || s.EstimatedTurnsRemaining != 1 {
			t.Fatalf("runway skewed: avg=%d rem=%d, want 20000 / 1", s.AvgTokensPerTurn, s.EstimatedTurnsRemaining)
		}
		if s.CacheHitTurns != 2 || s.CacheHitRatePct != 100.0 {
			t.Fatalf("cache hit rate depressed: turns=%d pct=%.2f", s.CacheHitTurns, s.CacheHitRatePct)
		}
		if s.TotalOriginalTokens != 360000 || s.TotalSavedTokens != 30000 {
			t.Fatalf("token totals skewed by failed turns: orig=%d saved=%d", s.TotalOriginalTokens, s.TotalSavedTokens)
		}

		// Subsequent effective turn (+20k from 175k -> 195k) must compute growth over effective turn span (not raw Turn delta).
		tr.RecordTurn(SessionTurnInput{
			SessionID:    sid,
			ClientName:   "Claude Code",
			Protocol:     "anthropic",
			Model:        "claude-sonnet-4-5",
			Timestamp:    now.Add(-1 * time.Minute),
			OrigTokens:   205000,
			SentTokens:   195000,
			SavedTokens:  10000,
			CachedTokens: 130000,
			NetSavedUSD:  0.03,
			Outcome:      "adopted",
		})
		rep2, err := tr.QueryReport("1h", now)
		if err != nil {
			t.Fatalf("QueryReport after 3rd effective turn: %v", err)
		}
		s2 := rep2.Sessions[0]
		if s2.AvgTokensPerTurn != 20000 {
			t.Fatalf("AvgTokensPerTurn diluted by intervening non-effective turns: got %d, want 20000", s2.AvgTokensPerTurn)
		}
		if s2.EstimatedTurnsRemaining != 0 || s2.WatermarkLevel != WatermarkCritical {
			t.Fatalf("unexpected runway after 195k turn: rem=%d level=%s", s2.EstimatedTurnsRemaining, s2.WatermarkLevel)
		}
		if s2.CacheHitRatePct != 100.0 {
			t.Fatalf("CacheHitRatePct = %.2f, want 100.0", s2.CacheHitRatePct)
		}
	})

	t.Run("partial_window_and_bidi_line_sep_sanitization", func(t *testing.T) {
		tr := NewSessionTracker()
		sid := "abcdef123456"
		// Turn outside 1h window (triggers !fullSessionInWindow path on 1h query).
		tr.RecordTurn(SessionTurnInput{
			SessionID:  sid,
			ClientName: "Claude\u202e\u2066Code\u2028Line\u2029End\u200e\u200f",
			Protocol:   "anthropic",
			Model:      "claude-sonnet-4-5\u202a\u2069",
			Timestamp:  now.Add(-2 * time.Hour),
			OrigTokens: 100000,
			SentTokens: 100000,
			Outcome:    "adopted",
		})
		// Inside 1h window: 1 effective + 1 guardrail_blocked.
		tr.RecordTurn(SessionTurnInput{
			SessionID:    sid,
			ClientName:   "Claude\u202eCode",
			Protocol:     "anthropic",
			Model:        "claude-sonnet-4-5",
			Timestamp:    now.Add(-10 * time.Minute),
			OrigTokens:   180000,
			SentTokens:   172000,
			SavedTokens:  8000,
			CachedTokens: 90000,
			Outcome:      "adopted",
		})
		tr.RecordTurn(SessionTurnInput{
			SessionID:  sid,
			ClientName: "Claude Code",
			Protocol:   "anthropic",
			Model:      "claude-sonnet-4-5",
			Timestamp:  now.Add(-2 * time.Minute),
			GuardAlert: true,
			Outcome:    "guardrail_blocked",
		})

		rep1h, err := tr.QueryReport("1h", now)
		if err != nil {
			t.Fatalf("QueryReport(1h): %v", err)
		}
		s := rep1h.Sessions[0]
		if s.LatestContextTokens != 172000 || s.WatermarkLevel != WatermarkCritical || s.GuardAlertTurns != 1 || s.CacheHitRatePct != 100.0 {
			t.Fatalf("partial window summary skewed: %+v", s)
		}

		// Verify Bidi & line-sep runes stripped cleanly by sanitizeSessionLabel.
		cleaned := sanitizeSessionLabel("A\u202aB\u202bC\u202cD\u202dE\u202eF\u2066G\u2067H\u2068I\u2069J\u200eK\u200fL\u2028M\u2029N", 64)
		if cleaned != "ABCDEFGHIJKLMN" {
			t.Fatalf("sanitizeSessionLabel failed to strip Bidi/line-sep runes: got %q", cleaned)
		}
	})
}
