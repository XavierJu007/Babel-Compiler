package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestCLITopOnceLiveFullMetricsZombieAndGuardrailAlerts(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const authToken = "top-secret-auth-token-v4"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("BABEL_ASCII", "")
	t.Setenv("COLUMNS", "100")
	t.Setenv("LINES", "30")

	var (
		srvAddr         string
		guardrailsMode  atomic.Int32 // 0 = active alert, 1 = healthy 0 alerts, 2 = 404 older server
		gotLogsLimit    atomic.Value
		gotLedgerRanges sync.Map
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
		_, _ = w.Write([]byte(`{
			"status":"ok",
			"version":"4.0.0",
			"proxy_mode":"active",
			"effective_preset":"balanced",
			"proxy_speed":{"dry_run":false,"proxy_mode":"active"},
			"circuit":{"state":"closed"},
			"metrics":{"requests_total":148,"adopted_total":122,"adopted_orig_tokens_total":110200,"adopted_saved_tokens_total":42100,"compile_ms_p50":12,"compile_ms_p95":48},
			"perf":{"proxy_added_latency_ms":{"samples":64,"avg":14,"p50":12,"p95":48,"p99":72,"max":95}}
		}`))
	})
	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotLedgerRanges.Store(r.URL.Query().Get("range"), true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"range":"24h",
			"summary":{"net_saved_usd":0.1420,"pricing_configured":true,"net_cost_reduction_pct":38.2},
			"proxy_actual":{"requests":148,"adopted_requests":122,"total_orig_tokens":110209,"saved_tokens":42100,"full_traffic_savings_rate_pct":38.2}
		}`))
	})
	mux.HandleFunc("/api/xray", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"range":"24h",
			"requests_analyzed":148,
			"total_tokens":110209,
			"saved_tokens":42100,
			"mcp_servers":[
				{"server":"builtin","defined_tools":8,"called_tools":6,"unused_tools":2,"avg_tokens_per_turn":600,"wasted_tokens":0,"is_zombie":false},
				{"server":"mcp__playwright","defined_tools":12,"called_tools":0,"unused_tools":12,"avg_tokens_per_turn":4820,"wasted_tokens":57840,"is_zombie":true},
				{"server":"mcp__github","defined_tools":8,"called_tools":0,"unused_tools":8,"avg_tokens_per_turn":2150,"wasted_tokens":25800,"is_zombie":true},
				{"server":"mcp__slack","defined_tools":5,"called_tools":0,"unused_tools":5,"avg_tokens_per_turn":1200,"wasted_tokens":9600,"is_zombie":true},
				{"server":"mcp__jira","defined_tools":4,"called_tools":0,"unused_tools":4,"avg_tokens_per_turn":900,"wasted_tokens":4500,"is_zombie":true},
				{"server":"mcp__notion_fifth","defined_tools":3,"called_tools":0,"unused_tools":3,"avg_tokens_per_turn":400,"wasted_tokens":1200,"is_zombie":true}
			]
		}`))
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotLogsLimit.Store(r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"logs":[
				{
					"id":"req-1",
					"timestamp":"2026-12-25T14:22:05Z",
					"protocol":"anthropic",
					"upstream_model":"claude-sonnet-4-5",
					"translated_protocol":"anthropic->openai",
					"decision":"adopted",
					"upstream_status":200,
					"elapsed_ms":15,
					"metering":{"original_tokens":4200,"sent_tokens":2960,"saved_tokens":1240}
				},
				{
					"id":"req-2",
					"timestamp":"2026-12-25T14:21:58Z",
					"protocol":"openai",
					"upstream_model":"gpt-4o",
					"tier_routed":"gpt-4o->gpt-4o-mini",
					"decision":"adopted",
					"upstream_status":200,
					"elapsed_ms":9,
					"metering":{"original_tokens":900,"sent_tokens":490,"saved_tokens":410}
				},
				{
					"id":"req-3",
					"timestamp":"2026-12-25T14:21:44Z",
					"protocol":"anthropic",
					"upstream_model":"claude-sonnet-4-5",
					"guard_alert":"loop_detected",
					"decision":"blocked",
					"upstream_status":429,
					"elapsed_ms":3
				}
			]
		}`))
	})
	mux.HandleFunc("/api/guardrails", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch guardrailsMode.Load() {
		case 2:
			w.WriteHeader(http.StatusNotFound)
			return
		case 1:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"hourly_spend_usd":0.18,"daily_spend_usd":1.42,"alerts_total":0,"recent_alerts":[]}`))
			return
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"hourly_spend_usd":0.42,
				"daily_spend_usd":2.85,
				"alerts_total":3,
				"recent_alerts":[
					{"id":"al-1","timestamp":"2026-12-25T14:21:44Z","kind":"loop_detected","severity":"blocked","model":"claude-sonnet-4-5","detail":"Repeated tool error 5x in 120s"}
				]
			}`))
		}
	})

	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	// 1. --once --no-color with active guardrail alert (even if FORCE_COLOR=1).
	t.Setenv("FORCE_COLOR", "1")
	var stdout, stderr bytes.Buffer
	code := runCLITop([]string{"--serve", srvAddr, "--range", "24h", "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	out := stdout.String()
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("--no-color leaked ANSI escape sequences:\n%q", out)
	}
	if got, _ := gotLogsLimit.Load().(string); got != "8" {
		t.Fatalf("expected /api/logs?limit=8, got limit=%q", got)
	}

	wants := []string{
		"BABEL TOP · v4.0.0 · " + srvAddr + " · [ACTIVE] · Preset: balanced · Range: [24h]",
		"Requests: 148",
		"Adopted: 82.4% (122)",
		"Saved: -42.1k tok (38.2%)",
		"Net ROI: $+0.1420",
		"Avg/P95: 14ms / 48ms",
		"Guard Spend: $0.42/1h · $2.85/24h",
		"护栏告警 (3)",
		"[BLOCKED] loop_detected",
		"Repeated tool error 5x in 120s",
		"mcp__playwright",
		"12/12",
		"4,820 tok",
		"mcp__github",
		"mcp__slack",
		"mcp__jira",
		"anthropic→openai",
		"tier:gpt-4o-mini",
		"guard:loop_detected",
		"-1,240",
		"429 blocked",
		"[1/2/3] 窗口  [m] 切换模式  [r] 刷新  [q] 退出",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("babel top --once output missing %q:\n%s", want, out)
		}
	}
	// Top 4 zombie limit enforced & non-zombie excluded.
	if strings.Contains(out, "mcp__notion_fifth") {
		t.Fatalf("expected top 4 zombie MCP cap, but 5th zombie appeared:\n%s", out)
	}
	if strings.Contains(out, "builtin") {
		t.Fatalf("expected non-zombie builtin excluded from zombie MCP list:\n%s", out)
	}

	// 2. Color mode enabled with FORCE_COLOR=1 (no --no-color) emits ANSI color codes cleanly.
	stdout.Reset()
	stderr.Reset()
	code = runCLITop([]string{"--serve", srvAddr, "--once"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once (color) exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "\x1b[1;31m") {
		t.Fatalf("expected red ANSI highlight for blocked guardrail alert:\n%q", stdout.String())
	}

	// 3. Zero alerts -> clean green status strip.
	guardrailsMode.Store(1)
	stdout.Reset()
	code = runCLITop([]string{"--serve", srvAddr, "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once healthy exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "护栏正常 · 无死循环/超预算告警") {
		t.Fatalf("expected healthy guardrail line:\n%s", stdout.String())
	}

	// 4. Older server missing /api/guardrails (HTTP 404) -> tolerated gracefully.
	guardrailsMode.Store(2)
	stdout.Reset()
	code = runCLITop([]string{"--serve", srvAddr, "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once older server exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "护栏正常 · 无死循环/超预算告警") || !strings.Contains(stdout.String(), "Guard Spend: --") {
		t.Fatalf("expected graceful degradation on missing /api/guardrails:\n%s", stdout.String())
	}
}

func TestCLITopOfflineAndUnverifiedSecurityFallback(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	t.Setenv("COLUMNS", "100")
	t.Setenv("LINES", "30")

	// Seed offline persisted ledger + offline X-Ray snapshot so offline mode displays historical data.
	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	reqs, _ := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs {
		store.OnRequestCompleted(r)
	}
	if err := store.Save(ledgerFilePath()); err != nil {
		t.Fatalf("save offline ledger: %v", err)
	}
	recordProxyXRaySnapshot("anthropic", "claude-sonnet-4-5", map[string]any{
		"tools": []any{
			map[string]any{"name": "mcp__offline_zombie__ping", "description": strings.Repeat("Ping tool description ", 80)},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
		},
	}, 6000, 1200, false, nil)
	if err := flushProxyXRaySnapshot(); err != nil {
		t.Fatalf("flushProxyXRaySnapshot: %v", err)
	}

	// 1. Offline proxy -> renders [OFFLINE] + persisted ledger & X-Ray snapshot, exits 0.
	var stdout, stderr bytes.Buffer
	code := runCLITop([]string{"--serve", "127.0.0.1:59987", "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline babel top exit=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"[OFFLINE]", "离线模式", "已加载本地离线账本快照", "mcp__offline_zombie", "800 tok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("offline babel top missing %q:\n%s", want, out)
		}
	}

	// 2. Unverified local listener (missing/bad HMAC proof) must NEVER receive BABEL_AUTH_TOKEN or /api/* calls!
	const leakedToken = "must-never-leak-to-unverified-listener"
	t.Setenv("BABEL_AUTH_TOKEN", leakedToken)

	var (
		apiTouched atomic.Bool
		tokenSeen  atomic.Bool
	)
	rogueSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("X-Babel-Auth-Token"), leakedToken) ||
			strings.Contains(r.Header.Get("Authorization"), leakedToken) {
			tokenSeen.Store(true)
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiTouched.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		w.Header().Set("X-Babel-Instance-Proof", "0000000000000000000000000000000000000000000000000000000000000000")
		_, _ = w.Write([]byte(`{"status":"ok","version":"9.9.9","proxy_speed":{"dry_run":false}}`))
	}))
	defer rogueSrv.Close()

	stdout.Reset()
	stderr.Reset()
	code = runCLITop([]string{"--serve", rogueSrv.Listener.Addr().String(), "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("unverified babel top exit=%d stderr=%q", code, stderr.String())
	}
	if tokenSeen.Load() {
		t.Fatalf("SECURITY VIOLATION: BABEL_AUTH_TOKEN was sent to an unverified listener!")
	}
	if apiTouched.Load() {
		t.Fatalf("SECURITY VIOLATION: /api/* was called on an unverified listener!")
	}
	if !strings.Contains(stdout.String(), "[UNVERIFIED]") {
		t.Fatalf("expected [UNVERIFIED] badge for rogue listener:\n%s", stdout.String())
	}

	// 3. Invalid CLI arguments (remote --serve SSRF, bad --range, bad --interval, extra positional) exit 2.
	badArgCases := [][]string{
		{"--serve", "192.168.1.50:8080", "--once"},
		{"--serve", "http://evil.example:8080", "--once"},
		{"--range", "30d", "--once"},
		{"--interval", "0s", "--once"},
		{"--once", "extra-arg"},
	}
	for _, args := range badArgCases {
		stdout.Reset()
		stderr.Reset()
		if c := runCLITop(args, nil, &stdout, &stderr); c != 2 {
			t.Fatalf("runCLITop(%v) exit=%d, want 2 (stderr=%q)", args, c, stderr.String())
		}
	}
}

func TestCLITopNarrowTerminalClampingAndANSISanitization(t *testing.T) {
	snap := topSnapshot{
		FetchedAt:         time.Date(2026, 12, 25, 14, 22, 5, 0, time.UTC),
		Addr:              "127.0.0.1:8080",
		Range:             "24h",
		Online:            true,
		Version:           "4.0.0",
		ProxyMode:         "active",
		Preset:            "balanced",
		Requests:          999999,
		AdoptedRequests:   888888,
		AdoptedPct:        88.9,
		OrigTokens:        5000000,
		SavedTokens:       2500000,
		SavingsRatePct:    50.0,
		PricingConfigured: true,
		NetSavedUSD:       12.3456,
		AvgLatencyMs:      19,
		HasAvgLatency:     true,
		P95LatencyMs:      82,
		HasP95Latency:     true,
		HourlySpendUSD:    1.25,
		DailySpendUSD:     9.99,
		HasGuardSpend:     true,
		GuardrailAlerts:   4,
		LatestAlert: &topGuardrailAlert{
			Kind:     "loop_detected",
			Severity: "blocked",
			Model:    "claude-sonnet-4-5-\x1b]0;INJECTED_TITLE\x07-very-long-model-name",
			Detail:   "连续死循环超限告警\x1b[31mINJECTED_ANSI\x1b[0m: " + strings.Repeat("非常长的中文告警详情内容", 8),
		},
		XRayAvailable: true,
		ZombieMCPs: []telemetry.XRayMCPServer{
			{
				Server:           "mcp__super_long_unnecessary_zombie_server_namespace_for_testing",
				DefinedTools:     42,
				CalledTools:      0,
				UnusedTools:      42,
				AvgTokensPerTurn: 12345,
				WastedTokens:     987654,
				IsZombie:         true,
			},
		},
		RecentLogs: []topLogEntry{
			{
				ID:                 "1",
				Timestamp:          "2026-12-25T14:22:05Z",
				Protocol:           "anthropic",
				UpstreamModel:      "claude-sonnet-4-5-20250929-super-verbose",
				TranslatedProtocol: "anthropic->openai",
				Decision:           "adopted",
				UpstreamStatus:     200,
				Metering:           &telemetry.MeteringDetail{SavedTokens: 12345},
			},
		},
	}

	for _, width := range []int{48, 60, 72, 80, 100} {
		for _, color := range []bool{false, true} {
			frame := renderTopFrame(snap, topRenderOpts{
				Width:  width,
				Height: 30,
				Color:  color,
				Once:   true,
			})
			if strings.Contains(frame, "INJECTED_TITLE") {
				t.Fatalf("OSC title injection was not stripped (width=%d color=%v):\n%q", width, color, frame)
			}
			if !color && strings.Contains(frame, "\x1b") {
				t.Fatalf("non-color frame leaked escape byte (width=%d):\n%q", width, frame)
			}
			for idx, line := range strings.Split(strings.TrimSuffix(frame, "\n"), "\n") {
				if w := displayWidth(line); w > width {
					t.Fatalf("line %d exceeded width=%d (got displayWidth=%d, color=%v): %q", idx+1, width, w, color, line)
				}
			}
		}
	}
}

func TestCLITopKeyboardHandlerDispatchAndLiveModeCycle(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// Part A: Direct controller keyboard dispatch unit tests ('1'/'2'/'3'/'m'/'r'/'q'/Ctrl+C).
	var (
		fetchedRanges []string
		modeHistory   []string
		currentMode   = "active"
	)
	ctrl := &topController{
		listenAddr: "127.0.0.1:8080",
		rng:        "24h",
		interval:   time.Second,
		fetchFn: func(addr, rng string) topSnapshot {
			fetchedRanges = append(fetchedRanges, rng)
			return topSnapshot{
				Addr:      addr,
				Range:     rng,
				Online:    true,
				ProxyMode: currentMode,
			}
		},
		setModeFn: func(addr, mode string) (string, error) {
			currentMode = mode
			modeHistory = append(modeHistory, mode)
			return mode, nil
		},
	}
	ctrl.refresh()

	if quit, redraw := ctrl.handleKey('x'); quit || redraw {
		t.Fatalf("unknown key 'x' returned (%v, %v), want (false, false)", quit, redraw)
	}
	if quit, redraw := ctrl.handleKey('1'); quit || !redraw || ctrl.rng != "1h" {
		t.Fatalf("key '1' failed: quit=%v redraw=%v rng=%q", quit, redraw, ctrl.rng)
	}
	if quit, redraw := ctrl.handleKey('3'); quit || !redraw || ctrl.rng != "7d" {
		t.Fatalf("key '3' failed: quit=%v redraw=%v rng=%q", quit, redraw, ctrl.rng)
	}
	if quit, redraw := ctrl.handleKey('2'); quit || !redraw || ctrl.rng != "24h" {
		t.Fatalf("key '2' failed: quit=%v redraw=%v rng=%q", quit, redraw, ctrl.rng)
	}
	// Cycle mode: active -> dry_run -> passthrough -> active
	for _, wantMode := range []string{"dry_run", "passthrough", "active"} {
		if quit, redraw := ctrl.handleKey('m'); quit || !redraw || ctrl.snap.ProxyMode != wantMode {
			t.Fatalf("key 'm' want mode=%q, got quit=%v redraw=%v mode=%q", wantMode, quit, redraw, ctrl.snap.ProxyMode)
		}
	}
	if quit, redraw := ctrl.handleKey('r'); quit || !redraw {
		t.Fatalf("key 'r' failed: quit=%v redraw=%v", quit, redraw)
	}
	if quit, _ := ctrl.handleKey('q'); !quit {
		t.Fatalf("key 'q' did not quit")
	}
	if quit, _ := ctrl.handleKey(0x03); !quit {
		t.Fatalf("Ctrl+C (0x03) did not quit")
	}
	if len(modeHistory) != 3 || modeHistory[0] != "dry_run" || modeHistory[1] != "passthrough" || modeHistory[2] != "active" {
		t.Fatalf("unexpected mode cycle history: %v", modeHistory)
	}

	// Part B: End-to-end interactive runCLITop over httptest mock server with piped keystrokes "1m3rq".
	const authToken = "interactive-top-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("COLUMNS", "100")

	var (
		mu          sync.Mutex
		srvAddr     string
		srvMode     = "active"
		seenRanges  []string
		postedModes []string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		m := srvMode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":           "ok",
			"version":          "4.0.0",
			"proxy_mode":       m,
			"effective_preset": "balanced",
			"proxy_speed":      map[string]any{"dry_run": m == "dry_run", "proxy_mode": m},
		})
	})
	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		seenRanges = append(seenRanges, r.URL.Query().Get("range"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"` + r.URL.Query().Get("range") + `","summary":{"pricing_configured":false},"proxy_actual":{"requests":1,"adopted_requests":1,"total_orig_tokens":1000,"saved_tokens":300}}`))
	})
	mux.HandleFunc("/api/xray", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"` + r.URL.Query().Get("range") + `","requests_analyzed":1,"mcp_servers":[]}`))
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			var req struct {
				Action    string `json:"action"`
				ProxyMode string `json:"proxy_mode"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action != "update_policy" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			srvMode = req.ProxyMode
			postedModes = append(postedModes, req.ProxyMode)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "proxy_mode": req.ProxyMode})
			return
		}
		_, _ = w.Write([]byte(`{"logs":[]}`))
	})
	mux.HandleFunc("/api/guardrails", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hourly_spend_usd":0.05,"daily_spend_usd":0.25,"alerts_total":0,"recent_alerts":[]}`))
	})

	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	var stdout, stderr bytes.Buffer
	// Pass --interval 100ms to verify sub-250ms clamping works cleanly without error.
	code := runCLITop([]string{"--serve", srvAddr, "--interval", "100ms", "--no-color"}, strings.NewReader("1m3rq"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("interactive babel top exit=%d stderr=%q", code, stderr.String())
	}
	mu.Lock()
	gotModes := append([]string(nil), postedModes...)
	gotRanges := append([]string(nil), seenRanges...)
	mu.Unlock()

	if len(gotModes) != 1 || gotModes[0] != "dry_run" {
		t.Fatalf("expected POST /api/logs update_policy proxy_mode=dry_run, got %v", gotModes)
	}
	hasRange := func(want string) bool {
		for _, r := range gotRanges {
			if r == want {
				return true
			}
		}
		return false
	}
	if !hasRange("24h") || !hasRange("1h") || !hasRange("7d") {
		t.Fatalf("expected 24h, 1h, and 7d ledger queries during key sequence 1m3rq, got %v", gotRanges)
	}
	if !strings.Contains(stdout.String(), "[DRY-RUN]") || !strings.Contains(stdout.String(), "Range: [7d]") {
		t.Fatalf("expected updated [DRY-RUN] and Range: [7d] in interactive output:\n%s", stdout.String())
	}
}

func TestCLITopRealEmbeddedServerEndToEnd(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)

	t.Setenv("BABEL_AUTH_TOKEN", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLUMNS", "100")

	realAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	reqs, _ := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs {
		telemetryBus.EmitRequestCompleted(r)
	}

	var stdout, stderr bytes.Buffer
	// Verify --once works cleanly against the real server (/healthz + /api/ledger + /api/xray + /api/logs?limit=8, tolerating 404 /api/guardrails).
	if code := runCLITop([]string{"--serve", realAddr, "--range", "24h", "--once", "--no-color"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("real server babel top --once exit=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"BABEL TOP", realAddr, "[ACTIVE]", "800 tok", "护栏正常 · 无死循环/超预算告警"} {
		if !strings.Contains(out, want) {
			t.Fatalf("real server babel top --once missing %q:\n%s", want, out)
		}
	}

	// Verify interactive 'm' toggles real server proxy_mode via POST /api/logs update_policy, then 'q' exits cleanly.
	stdout.Reset()
	stderr.Reset()
	if code := runCLITop([]string{"--serve", realAddr, "--no-color"}, strings.NewReader("mq"), &stdout, &stderr); code != 0 {
		t.Fatalf("real server interactive 'mq' exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[DRY-RUN]") {
		t.Fatalf("expected real server mode switch to [DRY-RUN]:\n%s", stdout.String())
	}
}

func TestCLITopEscapeSequenceFilteringAndPolish(t *testing.T) {
	t.Run("escape_sequence_filter_discards_csi_ss3_osc_and_mouse", func(t *testing.T) {
		var filter topEscapeKeyFilter
		feedAll := func(in string) string {
			var out []byte
			for i := 0; i < len(in); i++ {
				if k, ok := filter.Feed(in[i]); ok {
					out = append(out, k)
				}
			}
			return string(out)
		}

		// Home (\x1b[1~), Insert (\x1b[2~), Delete (\x1b[3~), Arrows, F1-F4 SS3 (\x1bOP..\x1bOS),
		// F5-F12 CSI, SGR mouse scroll (\x1b[<64;10;20m/M), OSC BEL and OSC ST must emit ZERO bytes.
		noisy := "\x1b[1~" + // Home (contains '1')
			"\x1b[2~" + // Insert (contains '2')
			"\x1b[3~" + // Delete (contains '3')
			"\x1b[A\x1b[B\x1b[C\x1b[D\x1b[1;5C" + // Arrows & Ctrl+Right
			"\x1bOP\x1bOQ\x1bOR\x1bOS" + // F1..F4 SS3 (contains 'Q' and 'R'!)
			"\x1b[15~\x1b[24~" + // F5 / F12
			"\x1b[<64;10;20M\x1b[<64;10;20m" + // SGR mouse scroll (contains 'M' and 'm'!)
			"\x1b]0;title-123mrq\x07" + // OSC terminated by BEL
			"\x1b]11;rgb:1234/5678/9abc\x1b\\" // OSC terminated by ST
		if got := feedAll(noisy); got != "" {
			t.Fatalf("escape sequences leaked command bytes: %q", got)
		}

		// Regular commands right after escape sequences still fire cleanly.
		if got := feedAll("\x1b[1~1\x1b[<64;1;1m2\x1bOQ\x1b]0;q\x07r\x1bq"); got != "12rq" {
			t.Fatalf("expected 12rq after filtering escape sequences, got %q", got)
		}

		// Ctrl+C (0x03) inside an incomplete escape sequence always passes through immediately.
		if got := feedAll("\x1b[12\x03"); got != "\x03" {
			t.Fatalf("Ctrl+C inside partial CSI should pass through, got %q", got)
		}
	})

	t.Run("interactive_loop_ignores_escape_sequences_before_quit", func(t *testing.T) {
		var (
			fetchCount int
			modeCalls  int
			ranges     []string
		)
		ctrl := &topController{
			listenAddr: "127.0.0.1:8080",
			rng:        "24h",
			interval:   time.Hour,
			fetchFn: func(addr, rng string) topSnapshot {
				fetchCount++
				ranges = append(ranges, rng)
				return topSnapshot{
					Addr:      addr,
					Range:     rng,
					Online:    true,
					ProxyMode: "active",
				}
			},
			setModeFn: func(addr, mode string) (string, error) {
				modeCalls++
				return mode, nil
			},
			sizeFn: func() (int, int) { return 100, 30 },
		}

		var out bytes.Buffer
		seq := "\x1b[1~\x1b[2~\x1b[3~\x1b[A\x1bOQ\x1bOR\x1b[<64;10;20M\x1b[<64;10;20m\x1b]0;123mq\x07q"
		code := ctrl.runInteractive(strings.NewReader(seq), &out, false)
		if code != 0 {
			t.Fatalf("runInteractive exit=%d, want 0", code)
		}
		if fetchCount != 1 || len(ranges) != 1 || ranges[0] != "24h" {
			t.Fatalf("escape sequences triggered unintended range/refresh actions: fetchCount=%d ranges=%v", fetchCount, ranges)
		}
		if modeCalls != 0 {
			t.Fatalf("mouse/escape sequences triggered %d unintended mode toggles", modeCalls)
		}
	})

	t.Run("healthz_ledger_roi_zero_adopted_overrides_metrics_and_ascii_truncation", func(t *testing.T) {
		isolateProxyState(t)
		resetProxySpeedVars(t)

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
			_, _ = w.Write([]byte(`{
				"status":"ok",
				"version":"4.0.0",
				"proxy_mode":"active",
				"effective_preset":"balanced",
				"metrics":{"requests_total":9,"adopted_total":7,"adopted_orig_tokens_total":5000,"adopted_saved_tokens_total":2000},
				"ledger_roi":{"requests":4,"adopted_requests":0,"proxy_full_orig_tokens":4000,"adopted_saved_tokens":0,"full_traffic_savings_rate_pct":0,"net_saved_usd":0,"pricing_configured":false}
			}`))
		})
		// Return 401 on management endpoints so /healthz ledger_roi fallback is preserved verbatim.
		mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})

		srv := httptest.NewServer(mux)
		srvAddr = srv.Listener.Addr().String()
		cleanupProof := registerTestInstanceProof(t, srvAddr)
		defer func() {
			cleanupProof()
			srv.Close()
		}()

		snap := fetchTopSnapshot(srvAddr, "24h")
		if !snap.Online || snap.Requests != 4 || snap.AdoptedRequests != 0 {
			t.Fatalf("expected ledger_roi AdoptedRequests=0 to override stale metrics.adopted_total=7, got requests=%d adopted=%d", snap.Requests, snap.AdoptedRequests)
		}

		// ASCIIOnly truncation uses "..." instead of "…" and stays within maxWidth.
		if got := truncateDisplayWidth("mcp__super_long_server_name", 12, true); got != "mcp__supe..." || displayWidth(got) > 12 {
			t.Fatalf("ASCIIOnly truncateDisplayWidth mismatch: got %q (width=%d)", got, displayWidth(got))
		}
		if got := truncateDisplayWidth("abcdef", 3, true); got != "abc" || displayWidth(got) > 3 {
			t.Fatalf("ASCIIOnly tiny-width truncateDisplayWidth mismatch: got %q", got)
		}
		if got := truncateDisplayWidth("mcp__super_long_server_name", 12, false); !strings.HasSuffix(got, "…") || displayWidth(got) > 12 {
			t.Fatalf("Unicode truncateDisplayWidth mismatch: got %q (width=%d)", got, displayWidth(got))
		}
		frame := renderTopFrame(topSnapshot{
			Online:        true,
			Addr:          "127.0.0.1:8080",
			Range:         "24h",
			ProxyMode:     "active",
			Preset:        "balanced",
			XRayAvailable: true,
			ZombieMCPs: []telemetry.XRayMCPServer{
				{Server: "mcp__very_long_zombie_mcp_server_name_exceeding_col", DefinedTools: 10, UnusedTools: 10, AvgTokensPerTurn: 1000, WastedTokens: 5000, IsZombie: true},
			},
			RecentLogs: []topLogEntry{
				{Timestamp: "2026-12-25T14:22:05Z", Protocol: "anthropic", UpstreamModel: "claude-sonnet-4-5-20250929-super-long-model", Decision: "adopted", UpstreamStatus: 200},
			},
		}, topRenderOpts{Width: 72, Height: 24, Color: false, ASCIIOnly: true, Once: true})
		if strings.Contains(frame, "…") {
			t.Fatalf("ASCIIOnly frame emitted non-ASCII ellipsis:\n%s", frame)
		}
		if !strings.Contains(frame, "...") {
			t.Fatalf("ASCIIOnly frame expected '...' truncation:\n%s", frame)
		}
	})
}

func TestCLITopSessionWatermarkStripPolling404AndSanitization(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const authToken = "top-sessions-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("COLUMNS", "100")
	t.Setenv("LINES", "30")

	var (
		srvAddr      string
		sessionsMode atomic.Int32 // 0 = 200 with 4 sessions, 1 = 404 older server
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
		_, _ = w.Write([]byte(`{"status":"ok","version":"4.2.0","proxy_mode":"active","effective_preset":"balanced","active_sessions":3,"session_watermark_alerts":2}`))
	})
	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"24h","summary":{"pricing_configured":false},"proxy_actual":{"requests":10,"adopted_requests":8,"total_orig_tokens":50000,"saved_tokens":15000}}`))
	})
	mux.HandleFunc("/api/xray", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"24h","requests_analyzed":10,"mcp_servers":[]}`))
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"logs":[]}`))
	})
	mux.HandleFunc("/api/guardrails", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hourly_spend_usd":0.10,"daily_spend_usd":0.50,"alerts_total":0,"recent_alerts":[]}`))
	})
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if sessionsMode.Load() == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(telemetry.SessionReport{
			Range:           r.URL.Query().Get("range"),
			SessionsTotal:   4,
			ActiveSessions:  3,
			WatermarkAlerts: 2,
			UpdatedAt:       "2026-12-25T15:00:00Z",
			Sessions: []telemetry.SessionSummary{
				{
					SessionID:               "111111111111",
					ClientName:              "Gemini CLI",
					Model:                   "gemini-2.5-pro",
					ContextWindowTokens:     1048576,
					LastSeenAt:              "2026-12-25T14:59:50Z",
					LatestContextTokens:     80000,
					WindowUtilizationPct:    7.63,
					EstimatedTurnsRemaining: -1,
					WatermarkLevel:          telemetry.WatermarkOK,
				},
				{
					SessionID:               "222222222222",
					ClientName:              "Codex",
					Model:                   "gpt-5",
					ContextWindowTokens:     272000,
					LastSeenAt:              "2026-12-25T14:58:00Z",
					LatestContextTokens:     198560,
					WindowUtilizationPct:    73.0,
					EstimatedTurnsRemaining: 4,
					WatermarkLevel:          telemetry.WatermarkWarn,
				},
				{
					SessionID:               "333333333333",
					ClientName:              "Claude Code",
					Model:                   "claude-sonnet-4-5",
					ContextWindowTokens:     200000,
					LastSeenAt:              "2026-12-25T14:57:00Z",
					LatestContextTokens:     178000,
					WindowUtilizationPct:    89.0,
					EstimatedTurnsRemaining: 1,
					WatermarkLevel:          telemetry.WatermarkCritical,
				},
				{
					SessionID:               "444444444444",
					ClientName:              "FourthHiddenClient",
					Model:                   "deepseek-chat",
					ContextWindowTokens:     128000,
					LastSeenAt:              "2026-12-25T14:00:00Z",
					LatestContextTokens:     12000,
					WindowUtilizationPct:    9.4,
					EstimatedTurnsRemaining: 12,
					WatermarkLevel:          telemetry.WatermarkOK,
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

	// 1. Live /api/sessions -> renders ACTIVE SESSIONS & CONTEXT WATERMARK with top 3 prioritized (CRIT/WARN/OK).
	var stdout, stderr bytes.Buffer
	code := runCLITop([]string{"--serve", srvAddr, "--range", "24h", "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once sessions exit=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"ACTIVE SESSIONS & CONTEXT WATERMARK",
		"Active: 3",
		"Alerts: 2",
		"[CRIT]",
		"Claude Code",
		"89.0%",
		"~1t left",
		"[WARN]",
		"Codex",
		"73.0%",
		"~4t left",
		"[OK]",
		"Gemini CLI",
		"-- left",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("babel top output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "FourthHiddenClient") {
		t.Fatalf("expected top 3 session cap to hide 4th session:\n%s", out)
	}

	// 2. Older server returning 404 on /api/sessions -> tolerated cleanly without AuthRequired.
	sessionsMode.Store(1)
	stdout.Reset()
	stderr.Reset()
	code = runCLITop([]string{"--serve", srvAddr, "--range", "24h", "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once 404 sessions exit=%d stderr=%q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "HTTP 401") {
		t.Fatalf("404 on /api/sessions should not trigger auth warning:\n%s", stdout.String())
	}

	// 3. Narrow terminal clamping, ANSI/OSC injection sanitization, and ASCIIOnly safety for sessions strip.
	malSnap := topSnapshot{
		FetchedAt:         time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC),
		Addr:              "127.0.0.1:8080",
		Range:             "24h",
		Online:            true,
		Version:           "4.2.0",
		ProxyMode:         "active",
		Preset:            "balanced",
		SessionsAvailable: true,
		SessionsTotal:     2,
		ActiveSessions:    2,
		WatermarkAlerts:   1,
		TopSessions: []telemetry.SessionSummary{
			{
				SessionID:               "deadbeef1234",
				ClientName:              "Evil\x1b]0;OWNED_TITLE\x07Client-SuperLongNameForClamping",
				Model:                   "claude-sonnet-4-5\x1b[31mINJECTED_SGR\x1b[0m-verbose-snapshot",
				ContextWindowTokens:     200000,
				LatestContextTokens:     180000,
				WindowUtilizationPct:    90.0,
				EstimatedTurnsRemaining: 12,
				WatermarkLevel:          telemetry.WatermarkCritical,
			},
			{
				SessionID:               "cafebabe5678",
				ClientName:              "中文客户端名称超长测试",
				Model:                   "gpt-5.2-codex",
				ContextWindowTokens:     272000,
				LatestContextTokens:     100000,
				WindowUtilizationPct:    36.8,
				EstimatedTurnsRemaining: 150,
				WatermarkLevel:          telemetry.WatermarkOK,
			},
		},
	}

	for _, width := range []int{48, 60, 72, 80, 100} {
		for _, color := range []bool{false, true} {
			for _, ascii := range []bool{false, true} {
				frame := renderTopFrame(malSnap, topRenderOpts{
					Width:     width,
					Height:    30,
					Color:     color,
					ASCIIOnly: ascii,
					Once:      true,
				})
				if strings.Contains(frame, "OWNED_TITLE") {
					t.Fatalf("OSC title injection leaked in sessions strip (w=%d color=%v ascii=%v):\n%q", width, color, ascii, frame)
				}
				if !color && strings.Contains(frame, "\x1b") {
					t.Fatalf("non-color sessions strip leaked ESC byte (w=%d ascii=%v):\n%q", width, ascii, frame)
				}
				if ascii && (strings.Contains(frame, "…") || strings.Contains(frame, "█") || strings.Contains(frame, "░")) {
					t.Fatalf("ASCIIOnly sessions strip emitted non-ASCII bar/ellipsis (w=%d color=%v):\n%s", width, color, frame)
				}
				for idx, line := range strings.Split(strings.TrimSuffix(frame, "\n"), "\n") {
					if w := displayWidth(line); w > width {
						t.Fatalf("sessions strip line %d exceeded width=%d (got %d, color=%v, ascii=%v): %q", idx+1, width, w, color, ascii, line)
					}
				}
			}
		}
	}
}

func TestCLITopSessionsLargePayloadOver512KiB(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("BABEL_AUTH_TOKEN", "")
	t.Setenv("COLUMNS", "100")
	t.Setenv("LINES", "30")

	// Build a realistic /api/sessions payload exceeding 512 KiB (~750 KiB, within 2 MiB cap).
	pts := make([]telemetry.SessionTurnPoint, 64)
	for i := range pts {
		pts[i] = telemetry.SessionTurnPoint{
			Turn:         i + 1,
			Timestamp:    "2026-12-25T14:55:00Z",
			OrigTokens:   100000 + int64(i*1000),
			SentTokens:   90000 + int64(i*1000),
			SavedTokens:  10000,
			CachedTokens: 60000,
			Outcome:      "adopted",
		}
	}
	sessions := make([]telemetry.SessionSummary, 80)
	for i := range sessions {
		sessions[i] = telemetry.SessionSummary{
			SessionID:               "deadbeef0000",
			ClientName:              "LargePayloadClient",
			Protocol:                "anthropic",
			Model:                   "claude-sonnet-4-5",
			ContextWindowTokens:     200000,
			StartedAt:               "2026-12-25T14:00:00Z",
			LastSeenAt:              "2026-12-25T14:59:00Z",
			Turns:                   64,
			LatestContextTokens:     176000,
			PeakContextTokens:       176000,
			WindowUtilizationPct:    88.0,
			EstimatedTurnsRemaining: 2,
			WatermarkLevel:          telemetry.WatermarkCritical,
			Points:                  pts,
		}
	}
	largeBody, err := json.Marshal(telemetry.SessionReport{
		Range:           "24h",
		SessionsTotal:   len(sessions),
		ActiveSessions:  len(sessions),
		WatermarkAlerts: len(sessions),
		Sessions:        sessions,
		UpdatedAt:       "2026-12-25T15:00:00Z",
	})
	if err != nil {
		t.Fatalf("marshal large sessions report: %v", err)
	}
	if len(largeBody) <= 512*1024 {
		t.Fatalf("test fixture must exceed 512 KiB, got %d bytes", len(largeBody))
	}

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
		_, _ = w.Write([]byte(`{"status":"ok","version":"4.2.0","proxy_mode":"active","effective_preset":"balanced","circuit":{"state":"closed"},"metrics":{"requests_total":10}}`))
	})
	mux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"24h","summary":{"pricing_configured":false},"proxy_actual":{"requests":10}}`))
	})
	mux.HandleFunc("/api/xray", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"range":"24h","mcp_servers":[]}`))
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"logs":[]}`))
	})
	mux.HandleFunc("/api/guardrails", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"alerts_total":0}`))
	})
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(largeBody)
	})

	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	var stdout, stderr bytes.Buffer
	code := runCLITop([]string{"--serve", srvAddr, "--range", "24h", "--once", "--no-color"}, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel top --once large sessions exit=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "ACTIVE SESSIONS & CONTEXT WATERMARK") || !strings.Contains(out, "LargePayloadClient") {
		t.Fatalf("babel top silently dropped >512KiB /api/sessions payload:\n%s", out)
	}
}
