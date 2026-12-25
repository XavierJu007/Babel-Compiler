package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestCLISessionsLiveTableAndJSON(t *testing.T) {
	isolateProxyState(t)
	resetProxySessionTracker()
	t.Cleanup(resetProxySessionTracker)

	const authToken = "cli-sessions-secret-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("NO_COLOR", "1")

	var (
		srvAddr   string
		lastRange atomic.Value
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"4.2.0","proxy_speed":{"dry_run":false}}`))
	})
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		lastRange.Store(r.URL.Query().Get("range"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(telemetry.SessionReport{
			Range:           r.URL.Query().Get("range"),
			SessionsTotal:   3,
			ActiveSessions:  2,
			WatermarkAlerts: 2,
			UpdatedAt:       "2026-12-25T15:00:00Z",
			Sessions: []telemetry.SessionSummary{
				{
					SessionID:               "a1b2c3d4e5f6",
					ClientName:              "Claude Code",
					Protocol:                "anthropic",
					Model:                   "claude-sonnet-4-5",
					ContextWindowTokens:     200000,
					StartedAt:               "2026-12-25T14:30:00Z",
					LastSeenAt:              "2026-12-25T14:59:00Z",
					Turns:                   14,
					LatestContextTokens:     176000,
					PeakContextTokens:       176000,
					WindowUtilizationPct:    88.0,
					AvgTokensPerTurn:        12000,
					EstimatedTurnsRemaining: 2,
					WatermarkLevel:          telemetry.WatermarkCritical,
					CacheHitTurns:           11,
					CacheHitRatePct:         78.57,
					FastTierTurns:           2,
					FastTierRatePct:         14.29,
					TotalOriginalTokens:     1800000,
					TotalSavedTokens:        425000,
					SavingsRatePct:          23.61,
					NetSavedUSD:             1.25,
					Points:                  []telemetry.SessionTurnPoint{},
				},
				{
					SessionID:               "112233445566",
					ClientName:              "Codex",
					Protocol:                "responses",
					Model:                   "gpt-5",
					ContextWindowTokens:     272000,
					StartedAt:               "2026-12-25T14:40:00Z",
					LastSeenAt:              "2026-12-25T14:58:00Z",
					Turns:                   8,
					LatestContextTokens:     195840,
					PeakContextTokens:       195840,
					WindowUtilizationPct:    72.0,
					AvgTokensPerTurn:        15000,
					EstimatedTurnsRemaining: 5,
					WatermarkLevel:          telemetry.WatermarkWarn,
					CacheHitTurns:           4,
					CacheHitRatePct:         50.0,
					FastTierTurns:           0,
					FastTierRatePct:         0,
					TotalOriginalTokens:     600000,
					TotalSavedTokens:        120000,
					SavingsRatePct:          20.0,
					Points:                  []telemetry.SessionTurnPoint{},
				},
				{
					SessionID:               "deadbeefcafe",
					ClientName:              "Gemini CLI",
					Protocol:                "gemini",
					Model:                   "gemini-2.5-pro",
					ContextWindowTokens:     1048576,
					Turns:                   3,
					LatestContextTokens:     90000,
					PeakContextTokens:       90000,
					WindowUtilizationPct:    8.58,
					EstimatedTurnsRemaining: -1,
					WatermarkLevel:          telemetry.WatermarkOK,
					CacheHitRatePct:         0,
					FastTierRatePct:         33.33,
					TotalOriginalTokens:     200000,
					TotalSavedTokens:        15000,
					Points:                  []telemetry.SessionTurnPoint{},
				},
			},
		})
	})

	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	// 1. Human table output with --range 1h.
	var stdout, stderr bytes.Buffer
	code := runCLISessions([]string{"--serve", srvAddr, "--range", "1h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLISessions human exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	if got, _ := lastRange.Load().(string); got != "1h" {
		t.Fatalf("expected range=1h query, got %q", got)
	}
	out := stdout.String()
	wants := []string{
		"a1b2c3d4e5f6",
		"Claude Code",
		"claude-sonnet-4-5",
		"88.0%",
		"CRIT",
		"~2t",
		"-425.0k",
		"112233445566",
		"WARN",
		"~5t",
		"deadbeefcafe",
		"OK",
		"--",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("babel sessions output missing %q:\n%s", want, out)
		}
	}

	// 2. JSON output matches SessionReport contract.
	stdout.Reset()
	stderr.Reset()
	code = runCLISessions([]string{"--serve", srvAddr, "--range", "7d", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLISessions --json exit=%d stderr=%q", code, stderr.String())
	}
	var payload cliSessionsPayload
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("decode cliSessionsPayload: %v\nraw=%s", err, stdout.String())
	}
	if payload.Source != "live_proxy" || !payload.Online || payload.Range != "7d" || payload.SessionsTotal != 3 || payload.WatermarkAlerts != 2 {
		t.Fatalf("unexpected JSON payload: %+v", payload)
	}

	// 3. Wrong BABEL_AUTH_TOKEN -> HTTP 401 exits 1 with clear auth guidance.
	t.Setenv("BABEL_AUTH_TOKEN", "wrong-token")
	stdout.Reset()
	stderr.Reset()
	code = runCLISessions([]string{"--serve", srvAddr}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "401") {
		t.Fatalf("expected exit=1 with 401 hint on auth failure, got code=%d stderr=%q", code, stderr.String())
	}
}

func TestCLISessionsOfflineUnverifiedAndValidationGuards(t *testing.T) {
	isolateProxyState(t)

	// 1. Offline proxy -> graceful exit 0 in both human and --json mode.
	var stdout, stderr bytes.Buffer
	code := runCLISessions([]string{"--serve", "127.0.0.1:59983"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline babel sessions exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "127.0.0.1:59983") {
		t.Fatalf("expected offline hint mentioning address, got:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLISessions([]string{"--serve", "127.0.0.1:59983", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline babel sessions --json exit=%d stderr=%q", code, stderr.String())
	}
	var offlineDoc cliSessionsPayload
	if err := json.Unmarshal(stdout.Bytes(), &offlineDoc); err != nil {
		t.Fatalf("decode offline JSON: %v", err)
	}
	if offlineDoc.Source != "offline" || offlineDoc.Online || offlineDoc.Sessions == nil || len(offlineDoc.Sessions) != 0 {
		t.Fatalf("unexpected offline JSON payload: %+v", offlineDoc)
	}

	// 2. Unverified rogue listener MUST NEVER receive BABEL_AUTH_TOKEN or /api/sessions call.
	const leakedTok = "sessions-never-leak-token"
	t.Setenv("BABEL_AUTH_TOKEN", leakedTok)
	var tokenLeaked, apiCalled atomic.Bool
	rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("X-Babel-Auth-Token"), leakedTok) ||
			strings.Contains(r.Header.Get("Authorization"), leakedTok) {
			tokenLeaked.Store(true)
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiCalled.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		w.Header().Set("X-Babel-Instance-Proof", "deadbeef")
		_, _ = w.Write([]byte(`{"status":"ok","version":"9.9.9"}`))
	}))
	defer rogue.Close()

	stdout.Reset()
	stderr.Reset()
	code = runCLISessions([]string{"--serve", rogue.Listener.Addr().String(), "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("unverified babel sessions exit=%d stderr=%q", code, stderr.String())
	}
	if tokenLeaked.Load() {
		t.Fatalf("SECURITY VIOLATION: BABEL_AUTH_TOKEN sent to unverified listener")
	}
	if apiCalled.Load() {
		t.Fatalf("SECURITY VIOLATION: /api/sessions called on unverified listener")
	}
	var unvDoc cliSessionsPayload
	if err := json.Unmarshal(stdout.Bytes(), &unvDoc); err != nil {
		t.Fatalf("decode unverified JSON: %v", err)
	}
	if unvDoc.Source != "unverified" || unvDoc.Online {
		t.Fatalf("expected source=unverified online=false, got %+v", unvDoc)
	}

	// 3. Invalid CLI arguments (SSRF remote --serve, bad --range, extra positional) exit 2.
	badArgs := [][]string{
		{"--serve", "192.168.1.10:8080"},
		{"--serve", "http://evil.example:8080"},
		{"--range", "30d"},
		{"extra-positional"},
	}
	for _, args := range badArgs {
		stdout.Reset()
		stderr.Reset()
		if c := runCLISessions(args, &stdout, &stderr); c != 2 {
			t.Fatalf("runCLISessions(%v) exit=%d, want 2 (stderr=%q)", args, c, stderr.String())
		}
	}

	// 4. --help exits 0.
	stdout.Reset()
	stderr.Reset()
	if c := runCLISessions([]string{"--help"}, &stdout, &stderr); c != 0 {
		t.Fatalf("runCLISessions(--help) exit=%d, want 0", c)
	}
}
