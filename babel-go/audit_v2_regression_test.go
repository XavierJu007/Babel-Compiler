package main

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestAuditV2_P101_TelemetryTruthPricingSnapshotAndBreakdown(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxySkipCacheControl = false
	proxyPolicyMu.Unlock()

	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusOK)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(upstreamStatus.Load())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code >= 200 && code < 300 {
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":4,"total_tokens":124}}`))
		} else {
			_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
		}
	}))
	defer upstream.Close()

	// Configure explicit upstream + initial pricing ($10/1M consumer) + no compiler needed for local_fast.
	if err := writeConfigFile(Config{
		ActiveProfile: "truth",
		Profiles: map[string]Profile{
			"truth": {
				Name:                   "truth",
				BaseURL:                "https://compiler.example/chat/completions",
				Model:                  "deepseek-chat",
				UpstreamOpenAI:         upstream.URL,
				TokenEncoding:          "o200k_base",
				ConsumerInputUSDPer1M:  10.0,
				CompilerInputUSDPer1M:  0.5,
				CompilerOutputUSDPer1M: 1.0,
				CacheReadDiscount:      0.9,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	sendChat := func(prompt, ua string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []map[string]string{{"role": "system", "content": prompt}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Compressible prompt via local_fast (adopted + upstream 200).
	verbosePrompt := strings.Repeat("Please make sure that you carefully review all of the following details in order to verify everything.   \n\n\n", 8)
	if rec := sendChat(verbosePrompt, "codex-cli/0.5"); rec.Code != http.StatusOK {
		t.Fatalf("adopted request failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Short zero-saving passthrough request (upstream 200) MUST enter denominator!
	if rec := sendChat("hi", "codex-cli/0.5"); rec.Code != http.StatusOK {
		t.Fatalf("passthrough request failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Failed upstream request (502) MUST NOT count as realized savings!
	upstreamStatus.Store(http.StatusBadGateway)
	if rec := sendChat(verbosePrompt, "codex-cli/0.5"); rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 from failing upstream, got %d", rec.Code)
	}
	upstreamStatus.Store(http.StatusOK)

	// 4. Manual compiler workbench savings MUST stay isolated from proxy_actual!
	telemetryBus.EmitCompileCompleted(telemetry.CompileCompleted{
		Timestamp:      time.Now(),
		Profile:        "truth",
		Model:          "deepseek-chat",
		OriginalTokens: 10000,
		CompiledTokens: 4000,
		ReducedTokens:  6000,
	})

	// 5. Mutate profile pricing AFTER requests completed -> ledger USD MUST preserve request-time snapshot ($10/1M), NOT recalculate at $500/1M!
	if err := writeConfigFile(Config{
		ActiveProfile: "truth",
		Profiles: map[string]Profile{
			"truth": {
				Name:                  "truth",
				BaseURL:               "https://compiler.example/chat/completions",
				Model:                 "deepseek-chat",
				UpstreamOpenAI:        upstream.URL,
				TokenEncoding:         "o200k_base",
				ConsumerInputUSDPer1M: 500.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Query /api/savings?range=1h
	savReq := httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil)
	savRec := httptest.NewRecorder()
	mux.ServeHTTP(savRec, savReq)
	if savRec.Code != http.StatusOK {
		t.Fatalf("GET /api/savings failed: %d %s", savRec.Code, savRec.Body.String())
	}
	var series savingsSeries
	if err := json.Unmarshal(savRec.Body.Bytes(), &series); err != nil {
		t.Fatalf("unmarshal /api/savings: %v", err)
	}

	// ProxyActual must have 2 succeeded requests (1 adopted + 1 passthrough), NEVER including the 502 or the 6000-token manual compile!
	if series.ProxyActual.Requests != 2 || series.ProxyActual.AdoptedRequests != 1 || series.ProxyActual.PassthroughRequests != 1 {
		t.Fatalf("unexpected proxy_actual counts: %+v", series.ProxyActual)
	}
	if series.ProxyActual.SavedTokens == 0 || series.ProxyActual.SavedTokens >= 6000 {
		t.Fatalf("proxy_actual saved_tokens contaminated or empty: %+v", series.ProxyActual)
	}
	if series.ProxyActual.FullTrafficSavingsRatePct >= series.ProxyActual.HitOnlyCompressionRatePct {
		t.Fatalf("expected full_traffic_savings_rate_pct (%.2f) < hit_only_compression_rate_pct (%.2f)",
			series.ProxyActual.FullTrafficSavingsRatePct, series.ProxyActual.HitOnlyCompressionRatePct)
	}
	if series.CompilerWorkbench.ReducedTokens != 6000 || series.CompilerWorkbench.Events != 1 {
		t.Fatalf("unexpected compiler_workbench: %+v", series.CompilerWorkbench)
	}
	// Verify pricing snapshot immutability: gross saved USD was booked at $10/1M, NOT $500/1M!
	wantGrossUSD := telemetry.RoundUSD(float64(series.ProxyActual.SavedTokens) * 10.0 / 1e6)
	if math.Abs(series.NetSavings.ProxyGrossSavedUSD-wantGrossUSD) > 1e-6 {
		t.Fatalf("ledger recalculated USD after price change: got %f, want %f (at $10/1M)", series.NetSavings.ProxyGrossSavedUSD, wantGrossUSD)
	}
	if len(series.WhyNotCompressed) == 0 {
		t.Fatalf("expected non-empty why_not_compressed distribution")
	}

	// Verify /api/ledger endpoint returns consistent data.
	ledRec := httptest.NewRecorder()
	mux.ServeHTTP(ledRec, httptest.NewRequest(http.MethodGet, "/api/ledger?range=1h&limit=10", nil))
	if ledRec.Code != http.StatusOK {
		t.Fatalf("GET /api/ledger failed: %d %s", ledRec.Code, ledRec.Body.String())
	}
	var ledgerResp map[string]any
	if err := json.Unmarshal(ledRec.Body.Bytes(), &ledgerResp); err != nil {
		t.Fatalf("unmarshal /api/ledger: %v", err)
	}
	entries, _ := ledgerResp["recent_entries"].([]any)
	if len(entries) < 3 {
		t.Fatalf("expected >=3 recent ledger entries, got %d", len(entries))
	}
}

func TestAuditV2_P103_DecoupledTestEndpointsNeverLeakCompilerKey(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	const compilerSecret = "sk-compiler-secret-must-never-reach-upstream"
	var upstreamSawCompilerKey atomic.Bool
	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if strings.Contains(r.Header.Get("Authorization"), compilerSecret) || strings.Contains(r.Header.Get("x-api-key"), compilerSecret) {
			upstreamSawCompilerKey.Store(true)
		}
		if r.Header.Get("x-api-key") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"authentication_error","message":"missing x-api-key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":20,"output_tokens":2}}`))
	}))
	defer upstreamSrv.Close()

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply := "ok"
		if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
			reply = `{"pass":true,"missing":[]}`
		} else if len(req.Messages) > 1 && strings.Contains(req.Messages[1].Content, "--json") {
			reply = "Senior dev assistant: carefully review changes; always preserve `--json`, `/api/config`, timeout <= 30s, retries >= 3; never drop error handling."
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "c1",
			"model": "deepseek-chat",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 50, "completion_tokens": 20},
		})
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "decoupled",
		Profiles: map[string]Profile{
			"decoupled": {
				Name:              "decoupled",
				BaseURL:           compilerSrv.URL + "/chat/completions",
				APIKey:            compilerSecret,
				Model:             "deepseek-chat",
				UpstreamAnthropic: upstreamSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. POST /api/test/compiler
	compRec := httptest.NewRecorder()
	mux.ServeHTTP(compRec, httptest.NewRequest(http.MethodPost, "/api/test/compiler", strings.NewReader(`{}`)))
	if compRec.Code != http.StatusOK {
		t.Fatalf("/api/test/compiler failed: %d %s", compRec.Code, compRec.Body.String())
	}
	var compResp compilerTestResponse
	if err := json.Unmarshal(compRec.Body.Bytes(), &compResp); err != nil || !compResp.OK || compResp.TestKind != "compiler" {
		t.Fatalf("unexpected /api/test/compiler response: %+v err=%v", compResp, err)
	}

	// 2. POST /api/test/upstream for anthropic (without user key -> checks reachability without leaking compiler key!)
	upRec := httptest.NewRecorder()
	mux.ServeHTTP(upRec, httptest.NewRequest(http.MethodPost, "/api/test/upstream", strings.NewReader(`{"protocol":"anthropic"}`)))
	var upResp upstreamTestResponse
	if err := json.Unmarshal(upRec.Body.Bytes(), &upResp); err != nil || !upResp.OK || !upResp.Reachable || upResp.AuthChecked {
		t.Fatalf("unexpected /api/test/upstream reachability response: %+v err=%v", upResp, err)
	}
	if upstreamSawCompilerKey.Load() {
		t.Fatal("SECURITY VIOLATION: compiler API key was leaked to upstream test endpoint")
	}

	// 3. POST /api/test/upstream for unconfigured openai -> reports configured=false (NO silent fallback to compiler!)
	oaRec := httptest.NewRecorder()
	mux.ServeHTTP(oaRec, httptest.NewRequest(http.MethodPost, "/api/test/upstream", strings.NewReader(`{"protocol":"openai"}`)))
	var oaResp upstreamTestResponse
	if err := json.Unmarshal(oaRec.Body.Bytes(), &oaResp); err != nil || oaResp.OK || oaResp.Configured {
		t.Fatalf("expected unconfigured openai upstream test to return ok=false configured=false, got %+v", oaResp)
	}

	// 4. POST /api/test/proxy end-to-end with caller-supplied upstream key
	proxyRec := httptest.NewRecorder()
	mux.ServeHTTP(proxyRec, httptest.NewRequest(http.MethodPost, "/api/test/proxy", strings.NewReader(`{"protocol":"anthropic","upstream_api_key":"caller-anth-key"}`)))
	var proxyResp proxyChainTestResponse
	if err := json.Unmarshal(proxyRec.Body.Bytes(), &proxyResp); err != nil || !proxyResp.OK || !proxyResp.UpstreamForwarded || proxyResp.UpstreamStatus != 200 || len(proxyResp.Stages) < 4 {
		t.Fatalf("unexpected /api/test/proxy response: %+v err=%v", proxyResp, err)
	}
	if upstreamSawCompilerKey.Load() {
		t.Fatal("SECURITY VIOLATION: compiler API key leaked during /api/test/proxy")
	}
}

func TestAuditV2_P104_CustomPortHealthzContext(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	actualAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	resp, err := http.Get("http://" + actualAddr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	defer resp.Body.Close()

	var body struct {
		ServerTimeUnix  int64          `json:"server_time_unix"`
		CompilerStatus  string         `json:"compiler_status"`
		PolicyMode      string         `json:"policy_mode"`
		StrategyPreset  string         `json:"strategy_preset"`
		UpstreamProfile map[string]any `json:"upstream_profile"`
		CompilerProfile map[string]any `json:"compiler_profile"`
		Listen          struct {
			Addr                  string `json:"addr"`
			Mode                  string `json:"mode"`
			Port                  string `json:"port"`
			PublicURL             string `json:"public_url"`
			IsCustomPort          bool   `json:"is_custom_port"`
			RecommendedWrapPrefix string `json:"recommended_wrap_prefix"`
			RecommendedDoctorCmd  string `json:"recommended_doctor_cmd"`
		} `json:"listen"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if !body.Listen.IsCustomPort {
		t.Fatalf("expected is_custom_port=true for ephemeral port %s", actualAddr)
	}
	if body.Listen.RecommendedWrapPrefix != "babel wrap -serve "+actualAddr {
		t.Fatalf("recommended_wrap_prefix=%q, want %q", body.Listen.RecommendedWrapPrefix, "babel wrap -serve "+actualAddr)
	}
	if body.Listen.RecommendedDoctorCmd != "babel doctor -serve "+actualAddr {
		t.Fatalf("recommended_doctor_cmd=%q, want %q", body.Listen.RecommendedDoctorCmd, "babel doctor -serve "+actualAddr)
	}
	if body.Listen.PublicURL != "http://"+actualAddr {
		t.Fatalf("public_url=%q, want http://%s", body.Listen.PublicURL, actualAddr)
	}
	if body.ServerTimeUnix <= 0 || body.CompilerStatus == "" || body.PolicyMode == "" || body.UpstreamProfile == nil || body.CompilerProfile == nil {
		t.Fatalf("missing required /healthz v2 fields: %+v", body)
	}

	// Verify default port 8080 context does not emit -serve.
	defaultCtx := buildListenContext(nil, "127.0.0.1:8080")
	if defaultCtx["is_custom_port"] != false || defaultCtx["recommended_wrap_prefix"] != "babel wrap" || defaultCtx["recommended_doctor_cmd"] != "babel doctor" {
		t.Fatalf("unexpected default-port listen context: %+v", defaultCtx)
	}
}

func TestAuditV2_P201_ServerSideProtocolFilterBeforePagination(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	clearAuditHistory()

	// Seed 9 logs interleaved across openai, anthropic, gemini.
	protos := []string{"openai", "anthropic", "gemini", "anthropic", "openai", "anthropic", "gemini", "anthropic", "anthropic"}
	for i, proto := range protos {
		appendProxyLog(ProxyLog{
			ID:       "log-p-" + string(rune('a'+i)),
			Protocol: proto,
			Role:     "system",
			Decision: "kept_original",
			Reason:   "文本太短",
			Original: "sample " + proto,
			Compiled: "sample " + proto,
		})
	}

	mux := newServerMux()

	// Page 1 of anthropic (5 total anthropic logs, page_size=2 -> 3 pages: 2, 2, 1)
	for _, tc := range []struct {
		page      string
		wantCount int
	}{
		{"1", 2},
		{"2", 2},
		{"3", 1},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic&page="+tc.page+"&page_size=2", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/logs page=%s failed: %d", tc.page, rec.Code)
		}
		var out struct {
			Logs       []ProxyLog `json:"logs"`
			Pagination struct {
				FilteredTotal int `json:"filtered_total"`
				TotalPages    int `json:"total_pages"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode /api/logs: %v", err)
		}
		if out.Pagination.FilteredTotal != 5 || out.Pagination.TotalPages != 3 || len(out.Logs) != tc.wantCount {
			t.Fatalf("logs page=%s mismatch: filtered_total=%d total_pages=%d len=%d (want 5/3/%d)",
				tc.page, out.Pagination.FilteredTotal, out.Pagination.TotalPages, len(out.Logs), tc.wantCount)
		}
		for _, item := range out.Logs {
			if item.Protocol != "anthropic" {
				t.Fatalf("non-anthropic item leaked into protocol=anthropic page: %+v", item)
			}
		}

		// Same exact pagination truth on /api/history!
		hReq := httptest.NewRequest(http.MethodGet, "/api/history?protocol=anthropic&page="+tc.page+"&page_size=2", nil)
		hRec := httptest.NewRecorder()
		mux.ServeHTTP(hRec, hReq)
		var hOut struct {
			Entries    []AuditHistoryEntry `json:"entries"`
			Pagination struct {
				FilteredTotal int `json:"filtered_total"`
				TotalPages    int `json:"total_pages"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(hRec.Body.Bytes(), &hOut); err != nil {
			t.Fatalf("decode /api/history: %v", err)
		}
		if hOut.Pagination.FilteredTotal != 5 || hOut.Pagination.TotalPages != 3 || len(hOut.Entries) != tc.wantCount {
			t.Fatalf("history page=%s mismatch: filtered_total=%d total_pages=%d len=%d (want 5/3/%d)",
				tc.page, hOut.Pagination.FilteredTotal, hOut.Pagination.TotalPages, len(hOut.Entries), tc.wantCount)
		}
	}
}

func TestAuditV2_DryRunLabInspectorAndStrategyPresets(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_dr","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":90,"output_tokens":3}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "lab",
		Profiles: map[string]Profile{
			"lab": {
				Name:                  "lab",
				BaseURL:               "https://compiler.example/chat/completions",
				Model:                 "deepseek-chat",
				UpstreamAnthropic:     upstream.URL,
				TokenEncoding:         "o200k_base",
				ConsumerInputUSDPer1M: 15.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Apply local_only preset via POST /api/config
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"save","profile_name":"lab","strategy_preset":"local_only"}`)))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("save strategy_preset failed: %d %s", cfgRec.Code, cfgRec.Body.String())
	}
	getCfgRec := httptest.NewRecorder()
	mux.ServeHTTP(getCfgRec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var cfgResp struct {
		Profiles        map[string]map[string]any `json:"profiles"`
		StrategyPresets []StrategyPresetSpec      `json:"strategy_presets"`
	}
	if err := json.Unmarshal(getCfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode /api/config: %v", err)
	}
	if cfgResp.Profiles["lab"]["strategy_preset"] != "local_only" || len(cfgResp.StrategyPresets) != 4 {
		t.Fatalf("unexpected strategy presets config: %+v", cfgResp)
	}

	// 2. Start Dry-Run Lab via POST /api/dry-run/lab
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start dry-run lab failed: %d %s", startRec.Code, startRec.Body.String())
	}
	if !snapshotProxyPolicy().DryRun {
		t.Fatal("expected dry_run policy enabled after starting Dry-Run Lab")
	}

	// 3. Send Anthropic request while Dry-Run Lab is active
	verbose := strings.Repeat("Please make sure that you carefully review all of the following details in order to verify everything.   \n\n\n", 8)
	reqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     verbose,
		"messages":   []map[string]string{{"role": "user", "content": "check"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	req.Header.Set("User-Agent", "claude-cli/1.0.24")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run anthropic request failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Inspect Dry-Run Lab snapshot
	labRec := httptest.NewRecorder()
	mux.ServeHTTP(labRec, httptest.NewRequest(http.MethodGet, "/api/dry-run/lab", nil))
	var labState telemetry.DryRunLabState
	if err := json.Unmarshal(labRec.Body.Bytes(), &labState); err != nil {
		t.Fatalf("decode /api/dry-run/lab: %v", err)
	}
	if !labState.Active || labState.ObservedRequests != 1 || labState.PotentialSavedTokens <= 0 || len(labState.StrategyComparison) != 3 || len(labState.RecentSamples) != 1 {
		t.Fatalf("unexpected DryRunLabState: %+v", labState)
	}

	// 5. Inspect live log Inspector fields (client_name, upstream_model, stages, reason_code, metering, why_adopted)
	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsOut struct {
		Logs []ProxyLog `json:"logs"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsOut); err != nil || len(logsOut.Logs) == 0 {
		t.Fatalf("decode /api/logs failed: len=%d err=%v", len(logsOut.Logs), err)
	}
	gotLog := logsOut.Logs[0]
	if gotLog.ClientName != "Claude Code" || gotLog.UpstreamModel != "claude-sonnet-4-5" || len(gotLog.Stages) < 5 || gotLog.Metering == nil || len(gotLog.WhyAdopted) == 0 {
		t.Fatalf("missing Inspector fields on live log: %+v", gotLog)
	}

	// 6. Enable live compression from Dry-Run Lab
	enRec := httptest.NewRecorder()
	mux.ServeHTTP(enRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"enable_compression"}`)))
	if enRec.Code != http.StatusOK || snapshotProxyPolicy().DryRun {
		t.Fatalf("enable_compression did not turn off dry_run: code=%d dryRun=%v", enRec.Code, snapshotProxyPolicy().DryRun)
	}
}

func TestAuditV2_Verifier15_PersistedLedgerRestartConsistency(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	now := time.Now()
	pricing := telemetry.PricingSnapshot{
		ConsumerInputUSDPer1M:  10.0,
		CompilerInputUSDPer1M:  1.0,
		CompilerOutputUSDPer1M: 2.0,
		CacheReadDiscount:      0.9,
		Configured:             true,
	}
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:             "req-restart-1",
		Timestamp:             now,
		Protocol:              "openai",
		ClientName:            "Codex CLI",
		UpstreamModel:         "gpt-4o",
		UpstreamStatus:        200,
		UpstreamOK:            true,
		Outcome:               "adopted",
		Mode:                  "live",
		OriginalTokens:        1000,
		SentTokens:            600,
		SavedTokens:           400,
		CompilerInputTokens:   50,
		CompilerOutputTokens:  20,
		ValidatorInputTokens:  30,
		ValidatorOutputTokens: 10,
		PricingSnapshot:       pricing,
		ExactMetering:         true,
	})
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:       "req-restart-2",
		Timestamp:       now.Add(time.Second),
		Protocol:        "openai",
		ClientName:      "Codex CLI",
		UpstreamModel:   "gpt-4o",
		UpstreamStatus:  200,
		UpstreamOK:      true,
		Outcome:         "passthrough",
		Mode:            "live",
		OriginalTokens:  500,
		SentTokens:      500,
		SavedTokens:     0,
		PricingSnapshot: pricing,
		ExactMetering:   true,
	})
	saveCostLedger()

	// Simulate process restart: zero in-memory proxyMetrics and reload persisted ledger from disk.
	proxyMetrics.adoptedSavedTokensTotal.Store(0)
	proxyMetrics.adoptedOrigTokensTotal.Store(0)
	proxyMetrics.totalOrigTokensTotal.Store(0)
	proxyMetrics.totalSentTokensTotal.Store(0)
	proxyMetrics.compilerPromptTokensTotal.Store(0)
	proxyMetrics.compilerCompletionTokensTotal.Store(0)
	proxyMetrics.validatorPromptTokensTotal.Store(0)
	proxyMetrics.validatorCompletionTokensTotal.Store(0)
	proxyMetrics.adoptedTotal.Store(0)
	proxyMetrics.passthroughTotal.Store(0)
	_ = costLedger.Reset()
	loadCostLedger()

	// Query ROI with mutated profile pricing ($500/1M) to verify ledger numerator/denominator/USD stay consistent.
	roi := proxyROISummaryForProfile(Profile{
		Name:                  "restart",
		TokenEncoding:         "o200k_base",
		ConsumerInputUSDPer1M: 500.0,
	})

	if got := roi["adopted_saved_tokens"]; got != uint64(400) {
		t.Fatalf("adopted_saved_tokens=%v, want 400", got)
	}
	if got := roi["proxy_full_orig_tokens"]; got != uint64(1500) {
		t.Fatalf("proxy_full_orig_tokens=%v, want 1500", got)
	}
	if got := roi["proxy_full_sent_tokens"]; got != uint64(1100) {
		t.Fatalf("proxy_full_sent_tokens=%v, want 1100", got)
	}
	if got := roi["proxy_adopted_orig_tokens"]; got != uint64(1000) {
		t.Fatalf("proxy_adopted_orig_tokens=%v, want 1000", got)
	}
	if got, _ := roi["full_traffic_savings_rate_pct"].(float64); math.Abs(got-26.67) > 0.02 {
		t.Fatalf("full_traffic_savings_rate_pct=%v, want ~26.67", got)
	}
	if got, _ := roi["hit_only_compression_rate_pct"].(float64); math.Abs(got-40.0) > 0.01 {
		t.Fatalf("hit_only_compression_rate_pct=%v, want 40.0", got)
	}
	if got, _ := roi["passthrough_ratio_pct"].(float64); math.Abs(got-50.0) > 0.01 {
		t.Fatalf("passthrough_ratio_pct=%v, want 50.0", got)
	}
	if got := roi["compiler_input_tokens"]; got != uint64(80) {
		t.Fatalf("compiler_input_tokens=%v, want 80", got)
	}
	if got := roi["validator_input_tokens"]; got != uint64(30) {
		t.Fatalf("validator_input_tokens=%v, want 30", got)
	}
	if got := roi["pricing_snapshot_basis"]; got != "request_time_ledger" {
		t.Fatalf("pricing_snapshot_basis=%v, want request_time_ledger", got)
	}
	if got, _ := roi["consumer_gross_saved_usd"].(float64); math.Abs(got-0.004) > 1e-6 {
		t.Fatalf("consumer_gross_saved_usd=%v, want 0.004 (request-time $10/1M)", got)
	}
}

func TestAuditV2_Verifier15_StartupStrategyPresetSyncAndPrecedence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	if err := writeConfigFile(Config{
		ActiveProfile: "preset-boot",
		Profiles: map[string]Profile{
			"preset-boot": {
				Name:           "preset-boot",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Saved local_only preset must apply on server startup.
	_, shutdown1, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(1): %v", err)
	}
	pol1 := snapshotProxyPolicy()
	shutdown1()
	if pol1.AsyncWarmup || pol1.ToolResultDistill != "off" {
		t.Fatalf("saved local_only preset not synced at startup: async_warmup=%v tool_result_distill=%q", pol1.AsyncWarmup, pol1.ToolResultDistill)
	}

	// 2. Explicit env var must override saved strategy preset.
	t.Setenv("BABEL_PROXY_ASYNC_WARMUP", "1")
	_, shutdown2, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(2): %v", err)
	}
	pol2 := snapshotProxyPolicy()
	shutdown2()
	if !pol2.AsyncWarmup {
		t.Fatalf("expected BABEL_PROXY_ASYNC_WARMUP=1 to override saved local_only preset")
	}

	// 3. Explicit CLI option must override both env var and saved preset.
	falseVal := false
	_, shutdown3, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		AsyncWarmup:   &falseVal,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(3): %v", err)
	}
	pol3 := snapshotProxyPolicy()
	shutdown3()
	if pol3.AsyncWarmup {
		t.Fatalf("expected explicit CLI AsyncWarmup=false to override env var and saved preset")
	}
}

func TestAuditV2_Verifier15_HistoryDryRunFilterMatchesBothDecisions(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	clearAuditHistory()

	appendProxyLog(ProxyLog{
		ID:       "dr-1",
		Protocol: "openai",
		Role:     "system",
		Decision: "dry_run",
		Reason:   "Dry-Run 观察",
		Original: "dry run sample 1",
		Compiled: "dry run sample 1",
	})
	appendProxyLog(ProxyLog{
		ID:       "dr-2",
		Protocol: "anthropic",
		Role:     "system",
		Decision: "dry_run_would_adopt",
		Reason:   "Dry-Run 预计节省",
		Original: "dry run sample 2",
		Compiled: "dry run sample 2",
	})
	appendProxyLog(ProxyLog{
		ID:       "ad-3",
		Protocol: "openai",
		Role:     "system",
		Decision: "adopted",
		Reason:   "已采纳",
		Original: "adopted sample",
		Compiled: "adopted",
	})

	mux := newServerMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history?decision=dry_run", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/history?decision=dry_run failed: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Entries    []AuditHistoryEntry `json:"entries"`
		Pagination struct {
			FilteredTotal int `json:"filtered_total"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode /api/history: %v", err)
	}
	if out.Pagination.FilteredTotal != 2 || len(out.Entries) != 2 {
		t.Fatalf("expected 2 dry_run entries (dry_run + dry_run_would_adopt), got filtered_total=%d len=%d entries=%+v",
			out.Pagination.FilteredTotal, len(out.Entries), out.Entries)
	}
}

func TestAuditV2_Verifier15_TestProxyRejectsEnvSecretRef(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var upstreamHits atomic.Int32
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "envref",
		Profiles: map[string]Profile{
			"envref": {
				Name:              "envref",
				UpstreamAnthropic: upstreamSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/test/proxy", strings.NewReader(`{"protocol":"anthropic","upstream_api_key":"env:SOME_SECRET"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/test/proxy unexpected HTTP code: %d %s", rec.Code, rec.Body.String())
	}
	var resp proxyChainTestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/test/proxy: %v", err)
	}
	if resp.OK || !strings.Contains(resp.Detail, "env:VAR") {
		t.Fatalf("expected ok=false rejecting env:VAR reference, got %+v", resp)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("expected zero upstream calls when env:VAR is rejected, got %d", upstreamHits.Load())
	}
}

func TestAuditV2_LiveQA_LocalFastWhyAdoptedAndDryRunLabComparison(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxySkipNonProse = true
	proxyPolicyMu.Unlock()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_qa","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":120,"output_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "qa",
		Profiles: map[string]Profile{
			"qa": {
				Name:                  "qa",
				UpstreamAnthropic:     upstreamSrv.URL,
				TokenEncoding:         "cl100k_base",
				ConsumerInputUSDPer1M: 3.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Pretty-printed pure JSON triggers the isNonProsePayload -> tryProxyLocalFastCompress path.
	var jb strings.Builder
	jb.WriteString("{\n")
	for i := 0; i < 8; i++ {
		jb.WriteString("    \"endpoint_configuration_item_")
		jb.WriteByte(byte('0' + i))
		jb.WriteString("\": {\n        \"status\": \"active\",\n        \"region\": \"us-west-2\",\n        \"retries\": 3\n    },\n")
	}
	jb.WriteString("    \"version\": \"2.1.0\"\n}")
	prettyJSON := jb.String()

	mux := newServerMux()

	// 1. Live local_fast request: WhyAdopted must truthfully describe deterministic local compression (NOT LLM).
	liveBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     prettyJSON,
		"messages":   []map[string]string{{"role": "user", "content": "summarize"}},
	})
	liveReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(liveBody))
	liveReq.Header.Set("Content-Type", "application/json")
	liveReq.Header.Set("x-api-key", "anth-key")
	liveReq.Header.Set("User-Agent", "claude-cli/1.0.24")
	liveRec := httptest.NewRecorder()
	mux.ServeHTTP(liveRec, liveReq)
	if liveRec.Code != http.StatusOK {
		t.Fatalf("live local_fast request failed: %d %s", liveRec.Code, liveRec.Body.String())
	}
	if got := liveRec.Header().Get("X-Babel-Status"); got != "adopted" {
		t.Fatalf("expected X-Babel-Status=adopted, got %q", got)
	}

	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsOut struct {
		Logs []ProxyLog `json:"logs"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsOut); err != nil || len(logsOut.Logs) == 0 {
		t.Fatalf("decode live /api/logs failed: len=%d err=%v", len(logsOut.Logs), err)
	}
	liveLog := logsOut.Logs[0]
	if liveLog.Decision != "local_fast" {
		t.Fatalf("expected live log Decision=local_fast, got %q", liveLog.Decision)
	}
	if liveLog.ReasonCode != telemetry.ReasonAdoptedLocal {
		t.Fatalf("expected live local_fast ReasonCode=%q, got %q", telemetry.ReasonAdoptedLocal, liveLog.ReasonCode)
	}
	if len(liveLog.WhyAdopted) == 0 || !strings.Contains(liveLog.WhyAdopted[0], "本地无损压缩") || strings.Contains(liveLog.WhyAdopted[0], "编译模型完成高密度语义压缩") {
		t.Fatalf("live local_fast WhyAdopted[0] inaccurate: %+v", liveLog.WhyAdopted)
	}
	foundLocalStageOK := false
	for _, st := range liveLog.Stages {
		if st.Name == "local_compress" && st.Status == "passed" {
			foundLocalStageOK = true
			break
		}
	}
	if !foundLocalStageOK {
		t.Fatalf("expected local_compress stage status=passed for live local_fast, got %+v", liveLog.Stages)
	}

	// Capture live realized savings before Dry-Run to prove Dry-Run never contaminates realized totals.
	beforeBreakRec := httptest.NewRecorder()
	mux.ServeHTTP(beforeBreakRec, httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil))
	if beforeBreakRec.Code != http.StatusOK {
		t.Fatalf("GET /api/savings failed: %d %s", beforeBreakRec.Code, beforeBreakRec.Body.String())
	}
	var beforeBreak telemetry.LedgerReport
	if err := json.Unmarshal(beforeBreakRec.Body.Bytes(), &beforeBreak); err != nil {
		t.Fatalf("decode pre-dry-run breakdown: %v", err)
	}
	if beforeBreak.ProxyActual.SavedTokens <= 0 {
		t.Fatalf("expected positive live local_fast realized savings, got %+v", beforeBreak.ProxyActual)
	}

	// 2. Dry-Run Lab with local_fast request: local_only strategy row must report accurate >0% savings,
	// while realized ProxyActual savings stay strictly unchanged.
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start dry-run lab failed: %d %s", startRec.Code, startRec.Body.String())
	}

	dryReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(liveBody))
	dryReq.Header.Set("Content-Type", "application/json")
	dryReq.Header.Set("x-api-key", "anth-key")
	dryReq.Header.Set("User-Agent", "claude-cli/1.0.24")
	dryRec := httptest.NewRecorder()
	mux.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dry-run local_fast request failed: %d %s", dryRec.Code, dryRec.Body.String())
	}

	labRec := httptest.NewRecorder()
	mux.ServeHTTP(labRec, httptest.NewRequest(http.MethodGet, "/api/dry-run/lab", nil))
	var labState telemetry.DryRunLabState
	if err := json.Unmarshal(labRec.Body.Bytes(), &labState); err != nil {
		t.Fatalf("decode /api/dry-run/lab: %v", err)
	}
	if labState.ObservedRequests != 1 || labState.PotentialSavedTokens <= 0 || len(labState.StrategyComparison) < 1 {
		t.Fatalf("unexpected DryRunLabState: %+v", labState)
	}
	localRow := labState.StrategyComparison[0]
	if localRow.Strategy != "local_only" || localRow.PotentialSavedTokens != labState.PotentialSavedTokens || localRow.PotentialSavingsRatePct <= 0 {
		t.Fatalf("expected Dry-Run Lab local_only row to reflect local_fast dry-run savings (want=%d, >0%%), got %+v",
			labState.PotentialSavedTokens, localRow)
	}
	if len(labState.RecentSamples) != 1 || labState.RecentSamples[0].LocalSavedTokens != labState.PotentialSavedTokens {
		t.Fatalf("expected Dry-Run Lab sample LocalSavedTokens=%d, got %+v", labState.PotentialSavedTokens, labState.RecentSamples)
	}

	afterBreakRec := httptest.NewRecorder()
	mux.ServeHTTP(afterBreakRec, httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil))
	if afterBreakRec.Code != http.StatusOK {
		t.Fatalf("GET /api/savings post-dry-run failed: %d %s", afterBreakRec.Code, afterBreakRec.Body.String())
	}
	var afterBreak telemetry.LedgerReport
	if err := json.Unmarshal(afterBreakRec.Body.Bytes(), &afterBreak); err != nil {
		t.Fatalf("decode post-dry-run breakdown: %v", err)
	}
	if afterBreak.ProxyActual.SavedTokens != beforeBreak.ProxyActual.SavedTokens {
		t.Fatalf("dry-run local_fast contaminated realized ProxyActual savings: before=%d after=%d",
			beforeBreak.ProxyActual.SavedTokens, afterBreak.ProxyActual.SavedTokens)
	}
	if afterBreak.DryRunPotential.PotentialSavedTokens != labState.PotentialSavedTokens {
		t.Fatalf("expected DryRunPotential.PotentialSavedTokens=%d, got %d",
			labState.PotentialSavedTokens, afterBreak.DryRunPotential.PotentialSavedTokens)
	}
}
