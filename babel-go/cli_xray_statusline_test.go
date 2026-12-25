package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestCLIXRayLiveHTTPAndOfflineFallback(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	const authToken = "xray-cli-token-123"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("NO_COLOR", "1")

	// Start a mock verified loopback proxy exposing /healthz (with HMAC proof) + handleAPIXRay.
	var srvAddr string
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"3.0.0-test","proxy_speed":{"dry_run":false}}`))
	})
	mux.HandleFunc("/api/xray", handleAPIXRay)

	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	// Seed realistic X-Ray data.
	for i := 0; i < 4; i++ {
		recordProxyXRaySnapshot("anthropic", "claude-sonnet-4-5", map[string]any{
			"system": strings.Repeat("System guidelines. ", 30),
			"tools": []any{
				map[string]any{"name": "mcp__playwright__navigate", "description": strings.Repeat("Navigate browser page ", 120)},
				map[string]any{"name": "mcp__playwright__click", "description": strings.Repeat("Click DOM element ", 120)},
				map[string]any{"name": "Read", "description": "Read file"},
			},
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{
					map[string]any{"type": "tool_use", "id": "r1", "name": "Read", "input": map[string]any{"file_path": "/Users/dev/project/babel-go/proxy.go"}},
				}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "r1", "content": strings.Repeat("package main\nfunc foo() {}\n", 80)},
				}},
			},
		}, 10000, 3500, i == 0, map[string]int64{
			"/Users/dev/project/babel-go/proxy.go": 600,
		})
	}
	if err := flushProxyXRaySnapshot(); err != nil {
		t.Fatalf("flushProxyXRaySnapshot: %v", err)
	}

	// 1. Live --json query.
	var stdout, stderr bytes.Buffer
	code := runCLIXRay([]string{"--serve", srvAddr, "--range", "24h", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel xray live --json exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var liveDoc cliXRayPayload
	if err := json.Unmarshal(stdout.Bytes(), &liveDoc); err != nil {
		t.Fatalf("decode xray --json: %v\n%s", err, stdout.String())
	}
	if liveDoc.Source != "live_proxy" || liveDoc.RequestsAnalyzed != 4 || liveDoc.TotalTokens != 40000 || liveDoc.SavedTokens != 14000 {
		t.Fatalf("unexpected live xray JSON: %+v", liveDoc)
	}
	if len(liveDoc.MCPServers) == 0 || liveDoc.MCPServers[0].Server != "mcp__playwright" || !liveDoc.MCPServers[0].IsZombie {
		t.Fatalf("expected zombie mcp__playwright in live xray: %+v", liveDoc.MCPServers)
	}
	if len(liveDoc.Recommendations) == 0 {
		t.Fatalf("expected actionable recommendations in live xray")
	}

	// 2. Live human output in EN mode (zero Chinese leaks).
	t.Setenv("BABEL_LANG", "en")
	stdout.Reset()
	stderr.Reset()
	code = runCLIXRay([]string{"--serve", srvAddr, "--range", "24h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel xray live EN exit=%d stderr=%q", code, stderr.String())
	}
	if containsHanRune(stdout.String() + stderr.String()) {
		t.Fatalf("babel xray EN leaked Chinese:\n%s", stdout.String())
	}
	for _, want := range []string{"Context Bloat X-Ray", "mcp__playwright", "ZOMBIE", "babel-go/proxy.go", "babel prewarm"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("babel xray EN output missing %q:\n%s", want, stdout.String())
		}
	}

	// 3. Live 401 auth mismatch returns exit 1 (never silently falls back on verified live proxy).
	var gateAddr string
	gateMux := http.NewServeMux()
	gateMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(gateAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"3.0.0-test","proxy_speed":{"dry_run":false}}`))
	})
	gateMux.HandleFunc("/api/xray", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"unauthorized"}`))
			return
		}
		handleAPIXRay(w, r)
	})
	gateSrv := httptest.NewServer(gateMux)
	gateAddr = gateSrv.Listener.Addr().String()
	cleanupGate := registerTestInstanceProof(t, gateAddr)
	t.Setenv("BABEL_AUTH_TOKEN", "wrong-token")
	stdout.Reset()
	stderr.Reset()
	code = runCLIXRay([]string{"--serve", gateAddr, "--json"}, &stdout, &stderr)
	cleanupGate()
	gateSrv.Close()
	if code == 0 {
		t.Fatalf("expected non-zero exit on 401 auth mismatch, got 0 stdout=%s", stdout.String())
	}

	// 4. Stop live proxy -> offline snapshot fallback seamlessly serves ~/.babel_runtime/xray_snapshot.json!
	cleanupProof()
	srv.Close()
	t.Setenv("BABEL_AUTH_TOKEN", "")
	stdout.Reset()
	stderr.Reset()
	code = runCLIXRay([]string{"--serve", srvAddr, "--range", "24h", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel xray offline fallback exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var offDoc cliXRayPayload
	if err := json.Unmarshal(stdout.Bytes(), &offDoc); err != nil {
		t.Fatalf("decode offline xray JSON: %v\n%s", err, stdout.String())
	}
	if offDoc.Source != "offline_snapshot" || offDoc.RequestsAnalyzed != 4 || offDoc.TotalTokens != 40000 {
		t.Fatalf("unexpected offline xray fallback: %+v", offDoc)
	}
}

func TestCLIStatuslineLiveOfflineLatencyAndClaudeStdin(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	// 1. Offline with no ledger: completes in <15ms, exits 0, prints "Babel · offline".
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := runCLIStatusline(
		[]string{"--format", "claude", "--serve", "127.0.0.1:59991"},
		strings.NewReader(`{"session_id":"sess-1","model":{"id":"claude-sonnet-4-5"}}`),
		&stdout,
		&stderr,
	)
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("offline statusline exit=%d, want 0", code)
	}
	if got := strings.TrimSpace(stdout.String()); got != "Babel · offline" {
		t.Fatalf("offline statusline = %q, want %q", got, "Babel · offline")
	}
	if elapsed > 15*time.Millisecond {
		t.Logf("offline statusline latency=%v (target <15ms; check CI load)", elapsed)
	}

	// 2. Live verified proxy with savings -> formats "Babel · -38.2% · 42.1k tok · $0.14" cleanly and fast!
	var srvAddr string
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"3.0.0","proxy_mode":"active","proxy_speed":{"dry_run":false,"proxy_mode":"active"},"circuit":{"state":"closed"}}`))
	})
	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"range":"24h",
			"summary":{"net_saved_usd":0.14,"pricing_configured":true},
			"proxy_actual":{"requests":12,"total_orig_tokens":110209,"saved_tokens":42100,"full_traffic_savings_rate_pct":38.2}
		}`))
	})
	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	stdout.Reset()
	stderr.Reset()
	start = time.Now()
	code = runCLIStatusline(
		[]string{"--format", "claude", "--serve", srvAddr, "--range", "24h"},
		strings.NewReader(`{"model":"claude-sonnet-4-5","cost":{"total_cost_usd":0.42}}`),
		&stdout,
		&stderr,
	)
	liveElapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("live statusline exit=%d, want 0", code)
	}
	got := strings.TrimSpace(stdout.String())
	if got != "Babel · -38.2% · 42.1k tok · $0.14" {
		t.Fatalf("live statusline = %q, want %q", got, "Babel · -38.2% · 42.1k tok · $0.14")
	}
	if liveElapsed > 50*time.Millisecond {
		t.Fatalf("live statusline too slow: %v", liveElapsed)
	}

	// 3. --format json returns structured JSON with online=true and matching text.
	stdout.Reset()
	code = runCLIStatusline([]string{"--format", "json", "--serve", srvAddr}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("json statusline exit=%d, want 0", code)
	}
	var jsonOut statuslineOutput
	if err := json.Unmarshal(stdout.Bytes(), &jsonOut); err != nil {
		t.Fatalf("decode statusline JSON: %v\n%s", err, stdout.String())
	}
	if !jsonOut.Online || jsonOut.Source != "live_proxy" || jsonOut.SavedTokens != 42100 || jsonOut.Text != "Babel · -38.2% · 42.1k tok · $0.14" {
		t.Fatalf("unexpected statusline JSON: %+v", jsonOut)
	}

	// 4. --format shell works cleanly.
	stdout.Reset()
	code = runCLIStatusline([]string{"--format", "shell", "--serve", srvAddr}, nil, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != "Babel · -38.2% · 42.1k tok · $0.14" {
		t.Fatalf("shell statusline = (code=%d, %q)", code, stdout.String())
	}

	// 5. Offline fallback to persisted ledger file when proxy stops.
	cleanupProof()
	srv.Close()

	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	reqs, _ := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs {
		store.OnRequestCompleted(r)
	}
	if err := store.Save(ledgerFilePath()); err != nil {
		t.Fatalf("save offline ledger: %v", err)
	}
	stdout.Reset()
	code = runCLIStatusline([]string{"--format", "claude", "--serve", srvAddr}, strings.NewReader("{}"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline ledger statusline exit=%d, want 0", code)
	}
	offText := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(offText, "Babel · offline · -") || !strings.Contains(offText, "800 tok") {
		t.Fatalf("unexpected offline ledger statusline: %q", offText)
	}

	// 6. Never stalls on an open pipe stdin (writer stays open) and always exits 0!
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pw.Close()
	defer pr.Close()
	stdout.Reset()
	pipeStart := time.Now()
	code = runCLIStatusline([]string{"--format", "claude", "--serve", "127.0.0.1:59992"}, pr, &stdout, &stderr)
	pipeDur := time.Since(pipeStart)
	if code != 0 {
		t.Fatalf("open pipe statusline exit=%d, want 0", code)
	}
	if pipeDur > 100*time.Millisecond {
		t.Fatalf("open pipe statusline stalled: %v", pipeDur)
	}

	// 7. Invalid flags / invalid serve still exit 0 so Claude Code status bar never breaks.
	stdout.Reset()
	if code := runCLIStatusline([]string{"--nonexistent-flag"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("invalid flag statusline exit=%d, want 0", code)
	}
	if strings.TrimSpace(stdout.String()) != "Babel · offline" {
		t.Fatalf("invalid flag statusline output = %q, want Babel · offline", stdout.String())
	}

	// 8. Real embedded proxy server end-to-end check: verifies real /healthz + /api/ledger wire contract.
	realAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	reqs2, _ := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs2 {
		telemetryBus.EmitRequestCompleted(r)
	}
	stdout.Reset()
	realStart := time.Now()
	code = runCLIStatusline([]string{"--format", "claude", "--serve", realAddr, "--range", "24h"}, strings.NewReader(`{"model":"claude-sonnet-4-5"}`), &stdout, &stderr)
	realDur := time.Since(realStart)
	if code != 0 {
		t.Fatalf("real server statusline exit=%d, want 0", code)
	}
	realText := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(realText, "Babel · -33.3% · 800 tok") {
		t.Fatalf("real server statusline = %q, want prefix 'Babel · -33.3%% · 800 tok'", realText)
	}
	if realDur > 50*time.Millisecond {
		t.Fatalf("real server statusline too slow: %v", realDur)
	}

	// Verify /healthz ledger_roi fallback when /api/ledger returns 401 (exact real server.go keys!).
	var authSrvAddr string
	authMux := http.NewServeMux()
	authMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(authSrvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _, ledgerROI := buildProxyROISummaries(Profile{})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      "ok",
			"version":     "3.0.0",
			"proxy_mode":  "active",
			"proxy_speed": map[string]any{"proxy_mode": "active"},
			"circuit":     map[string]any{"state": "closed"},
			"ledger_roi":  ledgerROI,
		})
	})
	authMux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"unauthorized"}`))
	})
	authSrv := httptest.NewServer(authMux)
	authSrvAddr = authSrv.Listener.Addr().String()
	unregAuth := registerTestInstanceProof(t, authSrvAddr)
	defer func() {
		unregAuth()
		authSrv.Close()
	}()
	stdout.Reset()
	code = runCLIStatusline([]string{"--format", "json", "--serve", authSrvAddr}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("healthz fallback statusline exit=%d, want 0", code)
	}
	var hzFallback statuslineOutput
	if err := json.Unmarshal(stdout.Bytes(), &hzFallback); err != nil {
		t.Fatalf("decode healthz fallback json: %v\n%s", err, stdout.String())
	}
	if !hzFallback.Online || hzFallback.Source != "live_healthz" || hzFallback.SavedTokens != 800 || !strings.Contains(hzFallback.Text, "800 tok") {
		t.Fatalf("unexpected live_healthz fallback: %+v", hzFallback)
	}
}

func registerTestInstanceProof(t *testing.T, addr string) func() {
	t.Helper()
	return registerInstanceProof(addr)
}
