package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProxyLatencyTrackerPercentilesAndRingWrap(t *testing.T) {
	var tracker proxyLatencyTracker

	if count, p50, p95, maxMS := tracker.Percentiles(); count != 0 || p50 != 0 || p95 != 0 || maxMS != 0 {
		t.Fatalf("expected all zeros on empty tracker, got count=%d p50=%d p95=%d max=%d", count, p50, p95, maxMS)
	}

	for _, ms := range []int64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100} {
		tracker.Record(ms)
	}
	count, p50, p95, maxMS := tracker.Percentiles()
	if count != 10 || p50 != 50 || p95 != 100 || maxMS != 100 {
		t.Fatalf("unexpected percentiles: count=%d p50=%d p95=%d max=%d; want 10/50/100/100", count, p50, p95, maxMS)
	}

	var clampTracker proxyLatencyTracker
	clampTracker.Record(-25)
	c2, p50_2, p95_2, max2 := clampTracker.Percentiles()
	if c2 != 1 || p50_2 != 0 || p95_2 != 0 || max2 != 0 {
		t.Fatalf("negative sample did not clamp to 0: count=%d p50=%d p95=%d max=%d", c2, p50_2, p95_2, max2)
	}

	var ringTracker proxyLatencyTracker
	for i := 1; i <= 300; i++ {
		ringTracker.Record(int64(i))
	}
	rc, rp50, rp95, rmax := ringTracker.Percentiles()
	if rc != proxyLatencyWindowSize {
		t.Fatalf("ring window count=%d; want %d", rc, proxyLatencyWindowSize)
	}
	// Remaining window is [45..300] (256 samples): p50 index 127 => 172, p95 index 243 => 288, max => 300.
	if rp50 != 172 || rp95 != 288 || rmax != 300 {
		t.Fatalf("unexpected wrapped percentiles: p50=%d p95=%d max=%d; want 172/288/300", rp50, rp95, rmax)
	}
}

func TestProxyLatencyMetricsAndBlockLogsExposedOnHealthzAndLogs(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyCompileLatency.Reset()
	t.Cleanup(proxyCompileLatency.Reset)

	proxyValidationCacheTTL = 10 * time.Minute
	proxySkipNonProse = true
	proxyLocalFastPath = true

	var genCalls, auditCalls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		time.Sleep(25 * time.Millisecond)
		writeModelContent(w, "∀req: check sig+order_id; state=pending→update; else reject.")
	}))
	defer compiler.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-telemetry","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":18}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "fixture",
		Profiles: map[string]Profile{
			"fixture": {
				Name:          "fixture",
				APIKey:        "compiler-key",
				BaseURL:       compiler.URL,
				UpstreamURL:   upstream.URL,
				Model:         "deepseek-flash",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	proxy := httptest.NewServer(mux)
	defer proxy.Close()

	before := proxyMetricsSnapshot()

	sendChat := func(content string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"model":    "consumer-model",
			"messages": []map[string]string{{"role": "user", "content": content}},
		})
		req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer consumer-key")
		resp, err := proxy.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("proxy returned status %d", resp.StatusCode)
		}
	}

	prosePrompt := "Please inspect every inbound customer refund request carefully, verify the cryptographic signature and order identifier, confirm the current order status is pending before changing state, and return a concise JSON audit result."
	prettyJSON := "{\n  \"service\": \"billing-worker\",\n  \"timeout_ms\": 1500,\n  \"retries\": 3,\n  \"strict\": true,\n  \"rules\": [\n    \"never_delete_ledger\"\n  ]\n}"

	// 1) Cache miss -> llm_compile (elapsed > 0).
	sendChat(prosePrompt)
	// 2) Warm hit -> validation + candidate cached fast path.
	sendChat(prosePrompt)
	// 3) Pretty JSON -> local_fast without hitting compiler.
	sendChat(prettyJSON)

	if genCalls.Load() != 1 || auditCalls.Load() != 1 {
		t.Fatalf("unexpected compiler/audit calls: gen=%d audit=%d; want 1/1", genCalls.Load(), auditCalls.Load())
	}

	after := proxyMetricsSnapshot()
	if got := after["compile_samples_total"] - before["compile_samples_total"]; got != 3 {
		t.Fatalf("compile_samples_total delta=%d; want 3", got)
	}
	if got := after["compile_under_2s_total"] - before["compile_under_2s_total"]; got != 3 {
		t.Fatalf("compile_under_2s_total delta=%d; want 3", got)
	}
	if got := after["cache_miss_total"] - before["cache_miss_total"]; got != 1 {
		t.Fatalf("cache_miss_total delta=%d; want 1", got)
	}
	if got := after["cache_hit_total"] - before["cache_hit_total"]; got != 1 {
		t.Fatalf("cache_hit_total delta=%d; want 1", got)
	}
	if got := after["fast_path_hit_total"] - before["fast_path_hit_total"]; got != 1 {
		t.Fatalf("fast_path_hit_total delta=%d; want 1", got)
	}
	if got := after["local_fast_total"] - before["local_fast_total"]; got != 1 {
		t.Fatalf("local_fast_total delta=%d; want 1", got)
	}

	// Verify /healthz exposes latency percentiles + cache occupancy.
	healthResp, err := http.Get(proxy.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer healthResp.Body.Close()
	var health struct {
		Status  string            `json:"status"`
		Metrics map[string]uint64 `json:"metrics"`
		Cache   struct {
			Entries int   `json:"entries"`
			Bytes   int64 `json:"bytes"`
		} `json:"cache"`
	}
	if err := json.NewDecoder(healthResp.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "ok" {
		t.Fatalf("health status=%q; want ok", health.Status)
	}
	if health.Cache.Entries < 1 || health.Cache.Bytes <= 0 {
		t.Fatalf("expected non-empty cache occupancy in /healthz, got %+v", health.Cache)
	}
	if health.Metrics["compile_ms_window_count"] != 3 {
		t.Fatalf("compile_ms_window_count=%d; want 3", health.Metrics["compile_ms_window_count"])
	}
	if !(health.Metrics["compile_ms_max"] >= health.Metrics["compile_ms_p95"] &&
		health.Metrics["compile_ms_p95"] >= health.Metrics["compile_ms_p50"] &&
		health.Metrics["compile_ms_max"] >= 10) {
		t.Fatalf("unexpected latency percentiles in /healthz: %+v", health.Metrics)
	}

	// Verify /api/logs records per-block strategy and elapsed_ms.
	logsResp, err := http.Get(proxy.URL + "/api/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer logsResp.Body.Close()
	var logsPayload struct {
		Metrics map[string]uint64 `json:"metrics"`
		Logs    []ProxyLog        `json:"logs"`
	}
	if err := json.NewDecoder(logsResp.Body).Decode(&logsPayload); err != nil {
		t.Fatal(err)
	}
	if len(logsPayload.Logs) != 3 {
		t.Fatalf("expected 3 proxy logs, got %d", len(logsPayload.Logs))
	}
	seenStrategies := make(map[string]ProxyLog)
	for _, entry := range logsPayload.Logs {
		seenStrategies[entry.Strategy] = entry
	}
	if entry, ok := seenStrategies["llm_compile"]; !ok || entry.ElapsedMs <= 0 {
		t.Fatalf("expected llm_compile log with positive elapsed_ms, got %+v (all=%+v)", entry, seenStrategies)
	}
	if _, ok := seenStrategies["cached"]; !ok {
		t.Fatalf("expected cached strategy log, got %+v", seenStrategies)
	}
	if entry, ok := seenStrategies["local_fast"]; !ok || entry.Decision != "local_fast" {
		t.Fatalf("expected local_fast strategy log, got %+v", seenStrategies)
	}
}

func TestConfigClearCacheActionResetsAllCachesWithoutTouchingConfig(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const origCfgJSON = "{\n  \"active_profile\": \"fixture\",\n  \"profiles\": {\n    \"fixture\": {\n      \"name\": \"fixture\",\n      \"api_key\": \"secret-key\",\n      \"base_url\": \"https://api.deepseek.com/chat/completions\",\n      \"model\": \"deepseek-flash\"\n    }\n  }\n}\n"
	if err := os.WriteFile(configPath(), []byte(origCfgJSON), 0600); err != nil {
		t.Fatal(err)
	}

	valKey := validationCacheKey{SourceSHA256: "src", CandidateSHA256: "cand"}
	validationCache.Put(valKey, newValidation("passed", "compare"), 10*time.Minute)
	negativeCache.Put("neg-key", 10*time.Minute)
	cacheMutex.Lock()
	diskCache["cand-key"] = CacheEntry{Compiled: "ok", Model: "deepseek-flash", Mode: "mixed", LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	saveDiskCache()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"clear_cache"}`))
	req.Header.Set("Content-Type", "application/json")
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear_cache status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Status         string `json:"status"`
		ClearedEntries int    `json:"cleared_entries"`
		CacheCount     int    `json:"cache_count"`
		CacheBytes     int64  `json:"cache_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "ok" || resp.ClearedEntries != 1 || resp.CacheCount != 0 || resp.CacheBytes != 0 {
		t.Fatalf("unexpected clear_cache response: %+v", resp)
	}
	cacheMutex.RLock()
	remaining := len(diskCache)
	cacheMutex.RUnlock()
	if remaining != 0 {
		t.Fatalf("diskCache still has %d entries after clear_cache", remaining)
	}
	if _, hit := validationCache.Get(valKey); hit {
		t.Fatal("validationCache still hit after clear_cache")
	}
	if negativeCache.Get("neg-key") {
		t.Fatal("negativeCache still hit after clear_cache")
	}
	diskBytes, err := os.ReadFile(cacheFilePath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(diskBytes)) != "{}" {
		t.Fatalf("expected persisted cache file to equal {}, got %q", string(diskBytes))
	}
	cfgBytes, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(cfgBytes) != origCfgJSON {
		t.Fatalf("clear_cache mutated config file! got=%s want=%s", string(cfgBytes), origCfgJSON)
	}

	// Verify X-Babel-Dry-Run header is included in default CORS preflight allow-list when origin is explicitly allowed.
	t.Setenv("BABEL_PROXY_ALLOWED_ORIGINS", "http://localhost:3000")
	guard, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatal(err)
	}
	corsReq := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:18080/v1/chat/completions", nil)
	corsReq.Host = "127.0.0.1:18080"
	corsReq.Header.Set("Origin", "http://localhost:3000")
	corsRec := httptest.NewRecorder()
	guard.ServeHTTP(corsRec, corsReq)
	if corsRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 preflight status, got %d body=%s", corsRec.Code, corsRec.Body.String())
	}
	if !strings.Contains(corsRec.Header().Get("Access-Control-Allow-Headers"), "X-Babel-Dry-Run") {
		t.Fatalf("expected X-Babel-Dry-Run in CORS Allow-Headers, got %q", corsRec.Header().Get("Access-Control-Allow-Headers"))
	}
}

func TestProxySessionOverridesParallelChunkingAndTerminalLog(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyValidationCacheTTL = 10 * time.Minute
	proxyAsyncWarmup = false
	proxyCompileBudget = 0

	var chunkGenCalls atomic.Int32
	var auditCalls atomic.Int32
	var sawNoThinking atomic.Bool
	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)["content"].(string)
		if sys == verifyGatePrompt {
			auditCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if body["reasoning_effort"] == "none" {
			if tk, ok := body["thinking"].(map[string]any); ok && tk["type"] == "disabled" {
				sawNoThinking.Store(true)
			}
		}
		n := chunkGenCalls.Add(1)
		writeModelContent(w, "├规则段"+string(rune('0'+n))+":仅执行已批准变更\n└边界:禁未批放款")
	}))
	defer compSrv.Close()

	var upstreamHits atomic.Int32
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp-1","choices":[{"finish_reason":"stop","message":{"content":"OK"}}],"usage":{"prompt_tokens":180,"completion_tokens":2,"total_tokens":182}}`)
	}))
	defer upSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "sk-default-key", BaseURL: "https://unused.example.invalid/v1", Model: "gpt-4o-mini"},
			"sess":    {Name: "sess", APIKey: "sk-sess-secret-key", BaseURL: compSrv.URL, Model: "deepseek-v4.1-flash", DisableThinking: false},
			"hdr":     {Name: "hdr", APIKey: "sk-hdr-key", BaseURL: compSrv.URL, Model: "gpt-4o-mini"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	sessionUpstream := upSrv.URL + "/v1"
	disableTrue := true
	effortNone := "none"
	setServerRuntimeOverrides("sess", &sessionUpstream, &disableTrue, &effortNone)
	defer resetServerRuntimeOverrides()

	var logBuf bytes.Buffer
	proxyTerminalLogMu.Lock()
	oldWriter := proxyTerminalLogWriter
	proxyTerminalLogWriter = &logBuf
	proxyTerminalLogMu.Unlock()
	proxyTerminalLogEnabled.Store(true)
	t.Cleanup(func() {
		proxyTerminalLogEnabled.Store(false)
		proxyTerminalLogMu.Lock()
		proxyTerminalLogWriter = oldWriter
		proxyTerminalLogMu.Unlock()
	})

	longSectionDoc := "## 第一章 审批准入条件\n" +
		strings.Repeat("所有生产退款请求在进入自动化执行环节之前，必须严格校验订单签收时间窗口、实付金额上限及历史并发锁定记录，确保账务一致性并留下可追溯操作凭证。", 8) +
		"\n\n## 第二章 异常回滚与风控\n" +
		strings.Repeat("遇到库存服务不可用或对账金额差异超出允许阈值时，必须立即挂起流程并转交人工与财务联合复核，严禁跳过校验环节直接自动放款。", 8)

	reqPayload, _ := json.Marshal(map[string]any{
		"model": "auto-deepseek-v4-1-flash",
		"messages": []map[string]string{
			{"role": "system", "content": longSectionDoc},
			{"role": "user", "content": "请只回复 OK"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer caller-upstream-secret-token")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("proxy HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("X-Babel-Status=%q; want adopted", rec.Header().Get("X-Babel-Status"))
	}
	if chunkGenCalls.Load() < 2 {
		t.Fatalf("expected >= 2 parallel chunk generation calls inside proxy, got %d", chunkGenCalls.Load())
	}
	if auditCalls.Load() != chunkGenCalls.Load() {
		t.Fatalf("expected 1 pipelined audit call per chunk (%d), got %d", chunkGenCalls.Load(), auditCalls.Load())
	}
	if !sawNoThinking.Load() {
		t.Fatal("expected CLI session override -disable-thinking/-reasoning-effort to propagate into proxy compiler calls")
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected 1 upstream call using session upstream URL override, got %d", upstreamHits.Load())
	}

	proxyTerminalLogMu.Lock()
	logged := logBuf.String()
	proxyTerminalLogMu.Unlock()
	if !strings.Contains(logged, "PROXY openai status=adopted") || !strings.Contains(logged, "upstream=200") || !strings.Contains(logged, "saved=") {
		t.Fatalf("unexpected proxy terminal log: %q", logged)
	}
	if strings.Contains(logged, "生产退款请求") || strings.Contains(logged, "sk-sess") || strings.Contains(logged, "caller-upstream") {
		t.Fatalf("proxy terminal log exposed prompt content or secret: %q", logged)
	}

	// Verify explicit request headers take precedence over session overrides.
	hdrReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	hdrReq.Header.Set("X-Babel-Profile", "hdr")
	resolved, err := resolveProxyProfile(hdrReq, loadConfig())
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Name != "hdr" || resolved.UpstreamURL != sessionUpstream {
		t.Fatalf("unexpected header precedence profile: %+v", resolved)
	}
}

func TestProxyROIAccountingAndCachedTokens(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyValidationCacheTTL = 10 * time.Minute
	proxyAsyncWarmup = false

	longSource := "All deployment changes must pass full staging verification, preserve audit trail records for at least 180 days, and require manager approval before rollout."
	shortCand := "Deploy⇒pass staging∧audit>=180d∧manager approval."

	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":15,"completion_tokens":5}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"`+shortCand+`"}}],"usage":{"prompt_tokens":18,"completion_tokens":8}}`)
	}))
	defer compSrv.Close()

	var reqCount atomic.Int32
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/v1/messages") {
			_, _ = io.WriteString(w, `{"id":"msg1","type":"message","usage":{"input_tokens":40,"cache_creation_input_tokens":120,"cache_read_input_tokens":300}}`)
			return
		}
		cached := 0
		if n >= 2 {
			cached = 80
		}
		_, _ = io.WriteString(w, `{"id":"oa1","choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":110,"prompt_tokens_details":{"cached_tokens":`+string(rune('0'+cached/10))+`0}}}`)
	}))
	defer upSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "roi",
		Profiles: map[string]Profile{
			"roi": {
				Name:              "roi",
				APIKey:            "k-comp",
				BaseURL:           compSrv.URL,
				Model:             "m-comp",
				UpstreamOpenAI:    upSrv.URL + "/v1",
				UpstreamAnthropic: upSrv.URL,
				TokenEncoding:     "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	beforeMetrics := proxyMetricsSnapshot()
	mux := newServerMux()

	for i := 0; i < 4; i++ {
		reqBody, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []map[string]string{{"role": "user", "content": longSource}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-k")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("OpenAI request %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}

	anthReqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet",
		"max_tokens": 16,
		"messages":   []map[string]string{{"role": "user", "content": longSource}},
	})
	anthReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthReqBody))
	anthReq.Header.Set("Content-Type", "application/json")
	anthReq.Header.Set("x-api-key", "anth-k")
	anthRec := httptest.NewRecorder()
	mux.ServeHTTP(anthRec, anthReq)
	if anthRec.Code != http.StatusOK {
		t.Fatalf("Anthropic request failed: %d %s", anthRec.Code, anthRec.Body.String())
	}

	afterMetrics := proxyMetricsSnapshot()
	// Compiler called only once for generate (18+8=26) + once for audit (15+5=20) = 2 calls, 46 tokens!
	if gotCalls := afterMetrics["compiler_calls_total"] - beforeMetrics["compiler_calls_total"]; gotCalls != 2 {
		t.Fatalf("expected 2 compiler calls across 5 requests, got %d", gotCalls)
	}
	if gotCompIn := afterMetrics["compiler_prompt_tokens_total"] - beforeMetrics["compiler_prompt_tokens_total"]; gotCompIn != 33 {
		t.Fatalf("compiler_prompt_tokens_total delta=%d; want 33", gotCompIn)
	}
	if gotCompOut := afterMetrics["compiler_completion_tokens_total"] - beforeMetrics["compiler_completion_tokens_total"]; gotCompOut != 13 {
		t.Fatalf("compiler_completion_tokens_total delta=%d; want 13", gotCompOut)
	}
	if gotCached := afterMetrics["upstream_cached_tokens_total"] - beforeMetrics["upstream_cached_tokens_total"]; gotCached != 3*80+300 {
		t.Fatalf("upstream_cached_tokens_total delta=%d; want 540", gotCached)
	}
	if gotCacheCreate := afterMetrics["upstream_cache_creation_tokens_total"] - beforeMetrics["upstream_cache_creation_tokens_total"]; gotCacheCreate != 120 {
		t.Fatalf("upstream_cache_creation_tokens_total delta=%d; want 120", gotCacheCreate)
	}

	// Verify /healthz roi summary and -proxy-status display.
	liveProxy := httptest.NewServer(mux)
	defer liveProxy.Close()
	addr := strings.TrimPrefix(liveProxy.URL, "http://")

	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"-proxy-status", "-serve", addr}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-proxy-status failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ROI 账本:") || !strings.Contains(stdout.String(), "协议路由:") {
		t.Fatalf("expected ROI 账本 and 协议路由 in -proxy-status output:\n%s", stdout.String())
	}
}

func TestProxyRoleBreakdownAndSchemaSavingsAccounting(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyAsyncWarmup = false
	proxyMinRunes = 40

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if len(body.Messages) > 1 && strings.Contains(body.Messages[1].Content, `"original"`) {
			writeModelContent(w, "Billing actions require audit logging across all regions pre-settlement.")
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-bd","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "bd",
		Profiles: map[string]Profile{
			"bd": {Name: "bd", BaseURL: upstream.URL + "/v1", Model: "mock-model", APIKey: "mock-key", TokenEncoding: "o200k_base", UpstreamOpenAI: upstream.URL},
		},
	}); err != nil {
		t.Fatal(err)
	}

	reqBody := `{
		"model": "mock-model",
		"messages": [
			{"role": "system", "content": "<!-- strip comment -->\n---\nPlease note that all billing actions require audit logging across every single region before settlement."},
			{"role": "tool", "tool_call_id": "t1", "content": "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"records\": [\n    {\n      \"id\": \"r-101\",\n      \"amount\": 250\n    }\n  ]\n}\n"},
			{"role": "user", "content": "step 2"},
			{"role": "assistant", "content": "ok"},
			{"role": "tool", "tool_call_id": "t2", "content": "latest tool kept"}
		],
		"tools": [{
			"type": "function",
			"function": {
				"name": "lookup_order",
				"description": "Fetch order metadata",
				"parameters": {
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"$comment": "internal schema comment that adds bloat",
					"type": "object",
					"required": [],
					"additionalProperties": false,
					"properties": {
						"order_id": {"type": "string", "title": "order_id", "deprecated": false, "description": ""}
					}
				}
			}
		}]
	}`

	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer downstream-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected adopted status, got %q", rec.Header().Get("X-Babel-Status"))
	}
	if savedHdr := rec.Header().Get("X-Babel-Saved-Tokens"); savedHdr == "" || savedHdr == "0" {
		t.Fatalf("expected positive X-Babel-Saved-Tokens reflecting role + schema savings, got %q", savedHdr)
	}

	drainAsyncLogRedaction(time.Second)
	snap := proxyBreakdownSnapshot()
	byRole := snap["by_role"].(map[string]map[string]uint64)
	if byRole["system"]["saved_tokens"] == 0 || byRole["tools"]["saved_tokens"] == 0 || byRole["tool_result"]["saved_tokens"] == 0 {
		t.Fatalf("expected positive system, tools, and tool_result saved_tokens, got %+v", byRole)
	}
	byProto := snap["by_protocol"].(map[string]map[string]uint64)
	if byProto["openai"]["requests"] != 1 || byProto["openai"]["saved_tokens"] == 0 {
		t.Fatalf("expected openai protocol stats recorded, got %+v", byProto)
	}

	// Verify /healthz & -proxy-status expose breakdown cleanly
	liveSrv := httptest.NewServer(mux)
	defer liveSrv.Close()
	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-proxy-status", "-serve", strings.TrimPrefix(liveSrv.URL, "http://")}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("-proxy-status failed: code=%d err=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "分角色节省:") || !strings.Contains(stdout.String(), "tools=-") {
		t.Fatalf("expected 分角色节省 in -proxy-status, got:\n%s", stdout.String())
	}
}

func TestProxyLiteralDominatedPreFlightSkipAndInlineJSONLocalFast(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxySkipNonProse = true
	proxyLocalFastPath = true
	proxyAsyncWarmup = false
	proxyMinRunes = 40

	var compilerCalls atomic.Int32
	var forwardedBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 1 {
			if m1, ok := msgs[1].(map[string]any); ok {
				if c, _ := m1["content"].(string); strings.Contains(c, `"original"`) {
					compilerCalls.Add(1)
					writeModelContent(w, "should never run")
					return
				}
			}
		}
		raw, _ := json.Marshal(body)
		forwardedBodies = append(forwardedBodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-lit","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "lit",
		Profiles: map[string]Profile{
			"lit": {Name: "lit", BaseURL: upstream.URL + "/v1", Model: "mock-model", APIKey: "mock-key", TokenEncoding: "o200k_base", UpstreamOpenAI: upstream.URL},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Compact literal-dominated deploy-canary-gate -> literal_skip, 0 LLM calls
	compactGate := `Release Pipeline Gatekeeper: Deployment sequence is strictly staging -> canary -> production. Canary phase routes exactly 5% traffic for 20 minutes; automatic promotion to production requires HTTP 5xx error rate < 0.5% and p99 <= 450ms. If p99 > 450ms or error rate >= 0.5%, execute immediate rollback. Return JSON only: {"sequence":["staging","canary","production"],"canary_traffic_pct":5,"canary_minutes":20,"max_error_pct":0.5,"rollback_p99_ms":450}.`
	req1Body, _ := json.Marshal(map[string]any{
		"model":    "mock-model",
		"messages": []map[string]string{{"role": "system", "content": compactGate}, {"role": "user", "content": "status?"}},
	})
	r1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req1Body))
	r1.Header.Set("Content-Type", "application/json")
	r1.Header.Set("Authorization", "Bearer downstream-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("r1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// 2. Spaced inline JSON in literal-dominated prompt -> local_fast, 0 LLM calls
	spacedGate := `Release Pipeline Gatekeeper: Deployment sequence is strictly staging -> canary -> production. Canary phase routes exactly 5% traffic for 20 minutes; automatic promotion to production requires HTTP 5xx error rate < 0.5% and p99 <= 450ms. If p99 > 450ms or error rate >= 0.5%, execute immediate rollback. Return JSON only: { "sequence": [ "staging", "canary", "production" ], "canary_traffic_pct": 5, "canary_minutes": 20, "max_error_pct": 0.5, "rollback_p99_ms": 450 }.`
	req2Body, _ := json.Marshal(map[string]any{
		"model":    "mock-model",
		"messages": []map[string]string{{"role": "system", "content": spacedGate}, {"role": "user", "content": "status?"}},
	})
	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(req2Body))
	r2.Header.Set("Content-Type", "application/json")
	r2.Header.Set("Authorization", "Bearer downstream-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected spaced inline JSON local_fast adoption, status=%d X-Babel-Status=%q", rec2.Code, rec2.Header().Get("X-Babel-Status"))
	}
	if compilerCalls.Load() != 0 {
		t.Fatalf("expected 0 compiler LLM calls, got %d", compilerCalls.Load())
	}

	drainAsyncLogRedaction(time.Second)
	logsMutex.RLock()
	var seenLiteralSkip, seenLocalFast bool
	for _, entry := range proxyLogs {
		if entry.Strategy == "literal_skip" && entry.Decision == "kept_original" {
			seenLiteralSkip = true
		}
		if entry.Strategy == "local_fast" && entry.Decision == "local_fast" {
			seenLocalFast = true
		}
	}
	logsMutex.RUnlock()
	if !seenLiteralSkip || !seenLocalFast {
		t.Fatalf("expected both literal_skip and local_fast logs, got literal_skip=%v local_fast=%v", seenLiteralSkip, seenLocalFast)
	}
}

func TestProxyDefaultAutoDomainsAndDryRunSchemaSavings(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	configureProxySpeedDefaults()

	proxyPolicyMu.Lock()
	proxyAsyncWarmup = false
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyMinRunes = 40
	proxyPolicyMu.Unlock()

	var seenDomains []string
	var upstreamBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		if len(msgs) > 1 {
			if m0, ok := msgs[0].(map[string]any); ok {
				if sys, _ := m0["content"].(string); sys == verifyGatePrompt {
					writeModelContent(w, `{"pass":true,"missing":[]}`)
					return
				}
			}
			if m1, ok := msgs[1].(map[string]any); ok {
				if content, _ := m1["content"].(string); strings.Contains(content, `"original"`) {
					input := decodeCompilerInput(t, content)
					if (strings.Contains(input.DomainGuidance, `"canonical":"read-before-edit"`) || strings.Contains(input.DomainGuidance, `"canonical":"destructive-guards"`)) && !containsHanScript(input.DomainGuidance) {
						seenDomains = append(seenDomains, "matched-domain")
					} else {
						seenDomains = append(seenDomains, "no-domain")
					}
					writeModelContent(w, "R[agent]: inspect callers & tests before edit; forbid git push --force; keep edits minimal; pass unit tests")
					return
				}
			}
		}
		upstreamBodies = append(upstreamBodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-dom","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":30,"completion_tokens":2}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "dom",
		Profiles: map[string]Profile{
			"dom": {Name: "dom", BaseURL: upstream.URL + "/v1", Model: "mock-model", APIKey: "mock-key", TokenEncoding: "o200k_base", UpstreamOpenAI: upstream.URL},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Dry-run without X-Babel-Domains: applies default auto domains & counts schema pruning savings without mutating body.
	agentPayload := map[string]any{
		"model": "mock-model",
		"messages": []map[string]string{
			{"role": "system", "content": "You are an autonomous coding agent. Inspect relevant source signature and existing callers before editing, preserve docstring comments, never invoke git reset --hard or push --force without confirmation, never leak secret tokens or API key values, and run the full unit test suite before reporting completion."},
			{"role": "user", "content": "check"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "edit_file",
					"parameters": map[string]any{
						"$schema":  "https://json-schema.org/draft/2020-12/schema",
						"$comment": "generated bloat comment",
						"type":     "object",
						"required": []any{},
						"properties": map[string]any{
							"path": map[string]any{"type": "string", "title": "path", "deprecated": false, "examples": []any{}},
						},
					},
				},
			},
		},
	}
	rawAgent, _ := json.Marshal(agentPayload)

	dryReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawAgent))
	dryReq.Header.Set("Content-Type", "application/json")
	dryReq.Header.Set("Authorization", "Bearer downstream-key")
	dryReq.Header.Set("X-Babel-Dry-Run", "true")
	dryRec := httptest.NewRecorder()
	mux.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dryReq status=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
	if dryRec.Header().Get("X-Babel-Status") != "dry-run-hit" {
		t.Fatalf("expected X-Babel-Status=dry-run-hit, got %q", dryRec.Header().Get("X-Babel-Status"))
	}
	if len(upstreamBodies) == 0 || upstreamBodies[0] != string(rawAgent) {
		t.Fatalf("dry-run mutated forwarded request body")
	}
	if len(seenDomains) == 0 || seenDomains[0] != "matched-domain" {
		t.Fatalf("expected default auto domains to inject coding-agent domain guidance, got %v", seenDomains)
	}
	if pot := proxyMetrics.dryRunPotentialSavedTokensTotal.Load(); pot == 0 {
		t.Fatalf("expected dry_run_potential_saved_tokens_total > 0 including schema savings")
	}

	// Schema-only Dry-Run request (no long prose messages): must still report schema pruning savings.
	schemaOnlyPayload := map[string]any{
		"model":    "mock-model",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
		"tools":    agentPayload["tools"],
	}
	rawSchemaOnly, _ := json.Marshal(schemaOnlyPayload)
	schemaDryReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawSchemaOnly))
	schemaDryReq.Header.Set("Content-Type", "application/json")
	schemaDryReq.Header.Set("Authorization", "Bearer downstream-key")
	schemaDryReq.Header.Set("X-Babel-Dry-Run", "true")
	schemaDryRec := httptest.NewRecorder()
	mux.ServeHTTP(schemaDryRec, schemaDryReq)
	if schemaDryRec.Header().Get("X-Babel-Status") != "dry-run-hit" || schemaDryRec.Header().Get("X-Babel-Dry-Run-Saved-Tokens") == "" {
		t.Fatalf("expected schema-only dry-run to report dry-run-hit and saved tokens, headers=%v", schemaDryRec.Header())
	}
	if len(upstreamBodies) < 2 || upstreamBodies[1] != string(rawSchemaOnly) {
		t.Fatalf("schema-only dry-run mutated forwarded request body")
	}

	// Explicit X-Babel-Domains: off suppresses default auto domains cleanly.
	offReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawAgent))
	offReq.Header.Set("Content-Type", "application/json")
	offReq.Header.Set("Authorization", "Bearer downstream-key")
	offReq.Header.Set("X-Babel-Domains", "off")
	offRec := httptest.NewRecorder()
	mux.ServeHTTP(offRec, offReq)
	if offRec.Code != http.StatusOK {
		t.Fatalf("offReq status=%d", offRec.Code)
	}
	if len(seenDomains) < 2 || seenDomains[1] != "no-domain" {
		t.Fatalf("expected X-Babel-Domains: off to suppress default auto domains, got %v", seenDomains)
	}
}

func TestProxyLogsTruncateOversizedPayloadsAfterRedaction(t *testing.T) {
	isolateProxyState(t)

	// Place a Chinese multi-byte boundary and a raw secret near the end past 64 KiB.
	const rawSecret = "sk-oversized-secret-token-should-be-redacted-99999"
	bigOrig := strings.Repeat("中文日志段A", 7500) + " auth=" + rawSecret
	if len(bigOrig) <= maxProxyLogTextBytes {
		t.Fatalf("expected test string > %d bytes, got %d", maxProxyLogTextBytes, len(bigOrig))
	}

	appendProxyLog(ProxyLog{
		ID:       "oversized-1",
		Original: bigOrig,
		Compiled: bigOrig,
		Reason:   "test reason " + rawSecret,
	})

	logsMutex.RLock()
	if len(proxyLogs) != 1 {
		logsMutex.RUnlock()
		t.Fatalf("expected 1 proxy log, got %d", len(proxyLogs))
	}
	got := proxyLogs[0]
	logsMutex.RUnlock()

	if !got.Redacted || strings.Contains(got.Original, rawSecret) || strings.Contains(got.Reason, rawSecret) {
		t.Fatalf("secret leaked or Redacted flag missing: redacted=%v reason=%q", got.Redacted, got.Reason)
	}
	if len(got.Original) > maxProxyLogTextBytes+32 || !strings.HasSuffix(got.Original, "...[truncated]") || !utf8.ValidString(got.Original) {
		t.Fatalf("invalid log truncation: len=%d validUTF8=%v", len(got.Original), utf8.ValidString(got.Original))
	}
}
