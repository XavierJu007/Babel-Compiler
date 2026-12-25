package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPolicyPresetsAndEnvPrecedenceForM12M13(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: "http://127.0.0.1:19999/v1",
				StrategyPreset: StrategyPresetBalanced,
			},
			"legacy": {
				Name:           "legacy",
				UpstreamOpenAI: "http://127.0.0.1:19999/v1",
				StrategyPreset: "",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	configureProxySpeedDefaults()
	if err := applyStrategyPresetOnStartup(StrategyPresetBalanced); err != nil {
		t.Fatalf("apply balanced preset: %v", err)
	}
	snap := snapshotProxyPolicy()
	if !snap.SlimToolDescriptions || snap.AdaptiveBudgetTokens != defaultAdaptiveBudgetTokens || snap.BypassPrefixCacheGuard {
		t.Fatalf("balanced preset mismatch: slim=%v budget=%d bypass=%v", snap.SlimToolDescriptions, snap.AdaptiveBudgetTokens, snap.BypassPrefixCacheGuard)
	}

	if err := applyStrategyPresetToRuntime(StrategyPresetInstant); err != nil {
		t.Fatalf("apply instant preset: %v", err)
	}
	snap = snapshotProxyPolicy()
	if !snap.SlimToolDescriptions || snap.AdaptiveBudgetTokens != defaultAdaptiveBudgetTokens || snap.BypassPrefixCacheGuard {
		t.Fatalf("instant preset mismatch: slim=%v budget=%d bypass=%v", snap.SlimToolDescriptions, snap.AdaptiveBudgetTokens, snap.BypassPrefixCacheGuard)
	}

	if err := applyStrategyPresetToRuntime(StrategyPresetLocalOnly); err != nil {
		t.Fatalf("apply local_only preset: %v", err)
	}
	snap = snapshotProxyPolicy()
	if snap.SlimToolDescriptions || snap.AdaptiveBudgetTokens != 0 || snap.BypassPrefixCacheGuard {
		t.Fatalf("local_only preset mismatch: slim=%v budget=%d bypass=%v", snap.SlimToolDescriptions, snap.AdaptiveBudgetTokens, snap.BypassPrefixCacheGuard)
	}

	mux := newServerMux()

	// Validation: reject invalid adaptive_budget_tokens values with HTTP 400.
	for _, bad := range []int{-1, 1, 7999, 1000001} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(fmt.Sprintf(`{"action":"update_policy","adaptive_budget_tokens":%d}`, bad))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for adaptive_budget_tokens=%d, got %d %s", bad, rec.Code, rec.Body.String())
		}
	}

	// Valid update_policy bumps revision, changes digest, and surfaces in /healthz and /api/config.
	revBefore := snapshotProxyPolicy().Revision
	digestBefore := effectivePolicyDigest(snapshotProxyPolicy())
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","slim_tool_descriptions":true,"adaptive_budget_tokens":16000,"bypass_prefix_cache_guard":true}`)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("update_policy failed: %d %s", updRec.Code, updRec.Body.String())
	}
	snapAfter := snapshotProxyPolicy()
	if snapAfter.Revision != revBefore+1 {
		t.Fatalf("expected revision %d -> %d, got %d", revBefore, revBefore+1, snapAfter.Revision)
	}
	if effectivePolicyDigest(snapAfter) == digestBefore {
		t.Fatalf("expected effectivePolicyDigest change after policy mutation")
	}
	if !snapAfter.SlimToolDescriptions || snapAfter.AdaptiveBudgetTokens != 16000 || !snapAfter.BypassPrefixCacheGuard {
		t.Fatalf("unexpected updated policy snapshot: %+v", snapAfter)
	}

	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/config failed: %d", cfgRec.Code)
	}
	var cfgResp map[string]any
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	effPol := cfgResp["effective_policy"].(map[string]any)
	ovSrc := cfgResp["override_sources"].(map[string]any)
	if effPol["slim_tool_descriptions"] != true || int(effPol["adaptive_budget_tokens"].(float64)) != 16000 || effPol["bypass_prefix_cache_guard"] != true {
		t.Fatalf("GET /api/config effective_policy mismatch: %+v", effPol)
	}
	if ovSrc["slim_tool_descriptions"] != "runtime_api" || ovSrc["adaptive_budget_tokens"] != "runtime_api" || ovSrc["bypass_prefix_cache_guard"] != "runtime_api" {
		t.Fatalf("GET /api/config override_sources mismatch: %+v", ovSrc)
	}

	// Env var precedence over preset!
	t.Setenv(envProxySlimToolDescriptions, "0")
	t.Setenv(envProxyAdaptiveBudgetTokens, "32000")
	t.Setenv(envProxyBypassPrefixCacheGuard, "1")
	configureProxySpeedDefaults()
	if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
		t.Fatalf("apply balanced under env failed: %v", err)
	}
	envSnap, envOv := snapshotProxyPolicyWithOverrides()
	if envSnap.SlimToolDescriptions || envSnap.AdaptiveBudgetTokens != 32000 || !envSnap.BypassPrefixCacheGuard {
		t.Fatalf("env precedence violated under balanced preset: %+v", envSnap)
	}
	if envOv["slim_tool_descriptions"] != "env:"+envProxySlimToolDescriptions ||
		envOv["adaptive_budget_tokens"] != "env:"+envProxyAdaptiveBudgetTokens ||
		envOv["bypass_prefix_cache_guard"] != "env:"+envProxyBypassPrefixCacheGuard {
		t.Fatalf("unexpected env override sources: %+v", envOv)
	}

	// Switching to legacy compat_default profile must clear stale preset:* overrides cleanly.
	swRec := httptest.NewRecorder()
	mux.ServeHTTP(swRec, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"legacy"}`)))
	if swRec.Code != http.StatusOK {
		t.Fatalf("switch to legacy failed: %d %s", swRec.Code, swRec.Body.String())
	}
	_, legacyOv := snapshotProxyPolicyWithOverrides()
	for k, v := range legacyOv {
		if strings.HasPrefix(v, "preset:") {
			t.Fatalf("stale preset override leaked on %q: %q", k, v)
		}
	}
}

func TestFastPayloadTokenEstimateLatencyAndBase64Exclusion(t *testing.T) {
	// 200KB English/code payload should estimate ~50k tokens in <0.5ms.
	chunk := `{"role":"user","content":"Analyze the routing middleware, verify timeout handling, and inspect request metrics across handlers."},`
	bigEN := []byte(`{"model":"gpt-4o","messages":[` + strings.Repeat(chunk, 1750) + `{"role":"user","content":"done"}]}`)
	start := time.Now()
	estEN := estimateProxyPayloadTokensFast(bigEN)
	elapsed := time.Since(start)
	if estEN < 48000 {
		t.Fatalf("expected ~200KB English payload estimate >= 48000, got %d (bytes=%d)", estEN, len(bigEN))
	}
	if elapsed >= 5*time.Millisecond {
		// Generous CI margin under -race; log actual timing as well.
		t.Fatalf("estimateProxyPayloadTokensFast too slow: %v for %d bytes", elapsed, len(bigEN))
	}

	// 110KB Chinese payload (~36k Han chars) should also cross 48k threshold.
	bigZH := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("检查服务路由配置并验证上下文压缩预算策略是否按预期生效。", 1250) + `"}]}`)
	estZH := estimateProxyPayloadTokensFast(bigZH)
	if estZH < 48000 {
		t.Fatalf("expected ~110KB Chinese payload estimate >= 48000, got %d (bytes=%d)", estZH, len(bigZH))
	}

	// Large base64 image payload (250KB image + tiny text) must NOT trigger 48k text budget.
	b64 := strings.Repeat("ABCD1234abcd5678", 16000) // 256KB base64
	imgPayload := []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64 + `"}},{"type":"text","text":"What is in this screenshot?"}]}]}`)
	estImg := estimateProxyPayloadTokensFast(imgPayload)
	if estImg >= 1000 {
		t.Fatalf("base64 image payload falsely inflated text token estimate: got %d", estImg)
	}
	dec := evaluateAdaptiveBudget(imgPayload, 48000, "epoch", 4, false, false)
	if dec.Active {
		t.Fatalf("base64 image payload must not activate adaptive text budget: %+v", dec)
	}
}

func TestAdaptiveContextBudgetEscalationAndCacheSafety(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	var lastForwardedBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastForwardedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1200,"output_tokens":10}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamOpenAI:    upstream.URL + "/v1",
				UpstreamAnthropic: upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)
	// Configure adaptive threshold at 8000 tokens and keep_recent=5 so we can verify:
	// 1) below 8k -> inactive (epoch holds back <4 batches),
	// 2) above 8k -> active (keep_recent capped to <=2 and stale older batch distilled!),
	// 3) cache_control prefix stays 100% verbatim while bypass_prefix_cache_guard=false!
	if err := updateProxyPolicy(proxyPolicyPatch{
		AdaptiveBudgetTokens: intPtrForTest(8000),
		ToolResultKeepRecent: intPtrForTest(5),
		ToolResultDistill:    strPtrForTest("epoch"),
		SlimToolDescriptions: boolPtrForTest(false),
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// Build repetitive large test-runner tool output (>4KB, easily distillable).
	makeToolOutput := func(tag string, lines int) string {
		var sb strings.Builder
		sb.WriteString("=== RUN TestSuite_" + tag + "\n")
		for i := 1; i <= lines; i++ {
			sb.WriteString(fmt.Sprintf("PASS internal/pkg/module_%03d_test.go:%d TestWorkerCase_%s_%03d (0.01s) ok\n", i%40, i*7, tag, i))
		}
		sb.WriteString("FAIL internal/pkg/module_099_test.go:420 TestCritical_" + tag + " expected 200 got 500\n")
		return sb.String()
	}

	// (1) Small request (<8k tokens): adaptive budget must stay inactive.
	smallReqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	reqSmall := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(smallReqBody))
	reqSmall.Header.Set("Content-Type", "application/json")
	reqSmall.Header.Set("Authorization", "Bearer test-key")
	recSmall := httptest.NewRecorder()
	mux.ServeHTTP(recSmall, reqSmall)
	if recSmall.Code != http.StatusOK {
		t.Fatalf("small request failed: %d %s", recSmall.Code, recSmall.Body.String())
	}
	if got := recSmall.Header().Get("X-Babel-Adaptive-Budget"); got != "" {
		t.Fatalf("expected no X-Babel-Adaptive-Budget on small payload, got %q", got)
	}

	// (2) Large OpenAI request (>8k tokens, ~40KB) with 3 tool batches (fewer than epoch=4!) + keep_recent=5.
	// Without adaptive budget escalation, epoch mode would distill 0 batches (3 < 4 and keep_recent=5).
	// With adaptive budget active, keep_recent caps to 2 and epoch escalates to aggressive, distilling batch 1!
	oldOutput := makeToolOutput("OLD_BATCH", 260)
	midOutput := makeToolOutput("MID_BATCH", 260)
	recentOutput := makeToolOutput("RECENT_BATCH", 260)
	largePayload := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "user", "content": "Run full test suite step 1"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "run_tests", "arguments": "{}"}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": oldOutput},
			map[string]any{"role": "user", "content": "Run full test suite step 2"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "run_tests", "arguments": "{}"}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_2", "content": midOutput},
			map[string]any{"role": "user", "content": "Run full test suite step 3"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_3", "type": "function", "function": map[string]any{"name": "run_tests", "arguments": "{}"}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_3", "content": recentOutput},
		},
	}
	largeBytes, _ := json.Marshal(largePayload)
	if estimateProxyPayloadTokensFast(largeBytes) < 8000 {
		t.Fatalf("test fixture must exceed 8000 est tokens, got %d", estimateProxyPayloadTokensFast(largeBytes))
	}

	reqLarge := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(largeBytes)))
	reqLarge.Header.Set("Content-Type", "application/json")
	reqLarge.Header.Set("Authorization", "Bearer test-key")
	recLarge := httptest.NewRecorder()
	mux.ServeHTTP(recLarge, reqLarge)
	if recLarge.Code != http.StatusOK {
		t.Fatalf("large request failed: %d %s", recLarge.Code, recLarge.Body.String())
	}
	if got := recLarge.Header().Get("X-Babel-Adaptive-Budget"); got != "active" {
		t.Fatalf("expected X-Babel-Adaptive-Budget: active, got %q", got)
	}
	var forwarded map[string]any
	if err := json.Unmarshal(lastForwardedBody, &forwarded); err != nil {
		t.Fatalf("forwarded JSON invalid: %v", err)
	}
	fwdMsgs := forwarded["messages"].([]any)
	fwdOld := fwdMsgs[2].(map[string]any)["content"].(string)
	fwdRecent := fwdMsgs[8].(map[string]any)["content"].(string)
	if len(fwdOld) >= len(oldOutput) {
		t.Fatalf("expected stale batch 1 distilled under adaptive budget, orig=%d fwd=%d", len(oldOutput), len(fwdOld))
	}
	if fwdRecent != recentOutput {
		t.Fatalf("expected most recent tool batch preserved verbatim under adaptive budget")
	}

	// Verify Inspector logs record the adaptive budget telemetry note in StageExtractBlocks.
	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	if !strings.Contains(logsRec.Body.String(), "adaptive_budget=active") {
		t.Fatalf("expected adaptive_budget=active telemetry note in /api/logs stages")
	}

	// (3) Strict cache_control prefix preservation under adaptive budget on Anthropic!
	cachedToolOut := makeToolOutput("CACHED_PREFIX", 260)
	postCacheOldOut := makeToolOutput("POST_CACHE_OLD", 260)
	postCacheRecentOut := makeToolOutput("POST_CACHE_RECENT", 260)
	anthPayload := map[string]any{
		"model":      "claude-sonnet-4",
		"max_tokens": 512,
		"system":     []any{map[string]any{"type": "text", "text": "You are a coding assistant.", "cache_control": map[string]any{"type": "ephemeral"}}},
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_1", "name": "bash", "input": map[string]any{"cmd": "go test"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": cachedToolOut, "cache_control": map[string]any{"type": "ephemeral"}}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_2", "name": "bash", "input": map[string]any{"cmd": "go test"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_2", "content": postCacheOldOut}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_3", "name": "bash", "input": map[string]any{"cmd": "go test"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_3", "content": postCacheRecentOut}}},
		},
	}
	anthBytes, _ := json.Marshal(anthPayload)
	reqAnth := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(anthBytes)))
	reqAnth.Header.Set("Content-Type", "application/json")
	reqAnth.Header.Set("x-api-key", "sk-ant-test")
	recAnth := httptest.NewRecorder()
	mux.ServeHTTP(recAnth, reqAnth)
	if recAnth.Code != http.StatusOK {
		t.Fatalf("anthropic adaptive budget request failed: %d %s", recAnth.Code, recAnth.Body.String())
	}
	if recAnth.Header().Get("X-Babel-Adaptive-Budget") != "active" {
		t.Fatalf("expected X-Babel-Adaptive-Budget: active on Anthropic large payload")
	}
	if recAnth.Header().Get("X-Babel-Cache-Guard") != "" {
		t.Fatalf("expected NO X-Babel-Cache-Guard header when bypass_prefix_cache_guard=false")
	}
	var anthFwd map[string]any
	if err := json.Unmarshal(lastForwardedBody, &anthFwd); err != nil {
		t.Fatal(err)
	}
	anthMsgs := anthFwd["messages"].([]any)
	fwdCached := anthMsgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	fwdPostOld := anthMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	fwdPostRecent := anthMsgs[5].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	if fwdCached != cachedToolOut {
		t.Fatalf("cache_control prefix was mutated under adaptive budget with bypass_prefix_cache_guard=false!")
	}
	if len(fwdPostOld) >= len(postCacheOldOut) {
		t.Fatalf("expected post-cache stale batch distilled under adaptive budget, orig=%d fwd=%d", len(postCacheOldOut), len(fwdPostOld))
	}
	if fwdPostRecent != postCacheRecentOut {
		t.Fatalf("expected most recent post-cache batch kept verbatim")
	}

	// (4) local_only, passthrough, and tool_result_distill=off must NEVER trigger adaptive budget.
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	reqLoc := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(largeBytes)))
	reqLoc.Header.Set("Content-Type", "application/json")
	reqLoc.Header.Set("Authorization", "Bearer test-key")
	reqLoc.Header.Set("X-Babel-Adaptive-Budget-Tokens", "8000")
	recLoc := httptest.NewRecorder()
	mux.ServeHTTP(recLoc, reqLoc)
	if recLoc.Header().Get("X-Babel-Adaptive-Budget") != "" {
		t.Fatalf("adaptive budget must not activate under local_only preset")
	}

	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)
	_ = updateProxyPolicy(proxyPolicyPatch{
		AdaptiveBudgetTokens: intPtrForTest(8000),
		ToolResultDistill:    strPtrForTest("off"),
	})
	reqOff := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(largeBytes)))
	reqOff.Header.Set("Content-Type", "application/json")
	reqOff.Header.Set("Authorization", "Bearer test-key")
	recOff := httptest.NewRecorder()
	mux.ServeHTTP(recOff, reqOff)
	if recOff.Header().Get("X-Babel-Adaptive-Budget") != "" {
		t.Fatalf("adaptive budget must not activate when tool_result_distill=off")
	}

	_ = updateProxyPolicy(proxyPolicyPatch{
		ToolResultDistill: strPtrForTest("epoch"),
		ProxyMode:         strPtrForTest("passthrough"),
	})
	reqPass := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(largeBytes)))
	reqPass.Header.Set("Content-Type", "application/json")
	reqPass.Header.Set("Authorization", "Bearer test-key")
	recPass := httptest.NewRecorder()
	mux.ServeHTTP(recPass, reqPass)
	if recPass.Header().Get("X-Babel-Adaptive-Budget") != "" {
		t.Fatalf("adaptive budget must not activate in passthrough mode")
	}
}

func TestBypassPrefixCacheGuardOptInOnly(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	var lastForwardedBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastForwardedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":500,"output_tokens":10}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamAnthropic: upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)
	_ = updateProxyPolicy(proxyPolicyPatch{
		ToolResultDistill:    strPtrForTest("aggressive"),
		ToolResultKeepRecent: intPtrForTest(1),
		SlimToolDescriptions: boolPtrForTest(false),
	})

	var sb strings.Builder
	for i := 1; i <= 220; i++ {
		sb.WriteString(fmt.Sprintf("PASS pkg/service_%02d_test.go:%d TestCachePrefixCase_%03d (0.01s)\n", i%20, i*5, i))
	}
	cachedOldOut := sb.String()

	payload := map[string]any{
		"model":      "claude-sonnet-4",
		"max_tokens": 256,
		"messages": []any{
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_1", "name": "bash", "input": map[string]any{"cmd": "go test"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": cachedOldOut, "cache_control": map[string]any{"type": "ephemeral"}}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Tests passed."}}},
			map[string]any{"role": "user", "content": "Summarize the test output."},
		},
	}
	bodyBytes, _ := json.Marshal(payload)
	mux := newServerMux()

	// (a) Default bypass_prefix_cache_guard=false -> cache_control prefix MUST remain 100% intact.
	reqDefault := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(bodyBytes)))
	reqDefault.Header.Set("Content-Type", "application/json")
	reqDefault.Header.Set("x-api-key", "sk-ant-test")
	recDefault := httptest.NewRecorder()
	mux.ServeHTTP(recDefault, reqDefault)
	if recDefault.Code != http.StatusOK {
		t.Fatalf("default request failed: %d %s", recDefault.Code, recDefault.Body.String())
	}
	if recDefault.Header().Get("X-Babel-Cache-Guard") != "" {
		t.Fatalf("expected no X-Babel-Cache-Guard header by default, got %q", recDefault.Header().Get("X-Babel-Cache-Guard"))
	}
	var fwdDef map[string]any
	_ = json.Unmarshal(lastForwardedBody, &fwdDef)
	defToolContent := fwdDef["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	if defToolContent != cachedOldOut {
		t.Fatalf("cache_control protected turn was unexpectedly mutated with bypass_prefix_cache_guard=false")
	}

	// (b) Explicitly opt in via POST /api/logs update_policy -> cache_control guard bypassed + header emitted!
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","bypass_prefix_cache_guard":true}`)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("enable bypass_prefix_cache_guard failed: %d %s", updRec.Code, updRec.Body.String())
	}
	reqBypass := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(bodyBytes)))
	reqBypass.Header.Set("Content-Type", "application/json")
	reqBypass.Header.Set("x-api-key", "sk-ant-test")
	recBypass := httptest.NewRecorder()
	mux.ServeHTTP(recBypass, reqBypass)
	if recBypass.Code != http.StatusOK {
		t.Fatalf("bypass request failed: %d %s", recBypass.Code, recBypass.Body.String())
	}
	if got := recBypass.Header().Get("X-Babel-Cache-Guard"); got != "bypassed" {
		t.Fatalf("expected X-Babel-Cache-Guard: bypassed, got %q", got)
	}
	var fwdByp map[string]any
	_ = json.Unmarshal(lastForwardedBody, &fwdByp)
	bypToolContent := fwdByp["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	if len(bypToolContent) >= len(cachedOldOut) {
		t.Fatalf("expected cached turn distilled when bypass_prefix_cache_guard=true, orig=%d fwd=%d", len(cachedOldOut), len(bypToolContent))
	}

	// (c) Under local_only preset, bypass_prefix_cache_guard MUST NOT bypass cache_control even if env=1.
	t.Setenv(envProxyBypassPrefixCacheGuard, "1")
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	reqLoc := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(bodyBytes)))
	reqLoc.Header.Set("Content-Type", "application/json")
	reqLoc.Header.Set("x-api-key", "sk-ant-test")
	recLoc := httptest.NewRecorder()
	mux.ServeHTTP(recLoc, reqLoc)
	if recLoc.Header().Get("X-Babel-Cache-Guard") != "" {
		t.Fatalf("local_only must never emit X-Babel-Cache-Guard: bypassed")
	}
	var fwdLoc map[string]any
	_ = json.Unmarshal(lastForwardedBody, &fwdLoc)
	locToolContent := fwdLoc["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	if locToolContent != cachedOldOut {
		t.Fatalf("local_only must preserve cache_control prefix verbatim")
	}
}

func TestDeterministicToolDescSlimmingAllProtocolsStrictAndDryRun(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	verboseDesc := `Use this tool when you want to search issues in a GitHub repository.

---

Args:
    owner (str, required): The repository owner or organization name.
    repo (str, required): The repository name.
    state (str, optional): Filter by issue state ("open", "closed", "all").

**Returns:**
    dict: A JSON object containing the results.`

	toolSchema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"owner": map[string]any{"type": "string", "title": "Owner", "description": "The repository owner or organization name."},
			"repo":  map[string]any{"type": "string", "title": "Repo", "description": "The repository name."},
			"state": map[string]any{"type": "string", "enum": []any{"open", "closed", "all"}, "description": "Filter by issue state (open, closed, all)."},
		},
		"required": []any{"owner", "repo"},
	}

	// Unit check across OpenAI Chat (strict: true), OpenAI Responses, Anthropic (with cache_control), and Gemini!
	t.Run("openai_chat_strict_preserved", func(t *testing.T) {
		p := map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "github_list_issues",
						"strict":      true,
						"description": verboseDesc,
						"parameters": map[string]any{
							"type":                 "object",
							"additionalProperties": false,
							"properties": map[string]any{
								"owner": map[string]any{"type": "string", "description": "The repository owner or organization name."},
								"repo":  map[string]any{"type": "string", "description": "The repository name."},
								"state": map[string]any{"type": "string", "enum": []any{"open", "closed", "all"}, "description": "Filter by issue state (open, closed, all)."},
								"empty_obj": map[string]any{
									"type":                 "object",
									"properties":           map[string]any{},
									"required":             []any{},
									"additionalProperties": false,
								},
							},
							"required": []any{"owner", "repo", "state", "empty_obj"},
						},
					},
				},
			},
		}
		res := applyDeterministicToolDescSlimming(p, "openai", true)
		if !res.Changed || res.SlimmedCount != 1 || res.BytesSaved <= 0 || res.TokensSaved <= 0 {
			t.Fatalf("expected OpenAI Chat tool desc slimmed, got %+v", res)
		}
		fn := p["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
		if fn["strict"] != true {
			t.Fatalf("strict: true must remain untouched")
		}
		emptyObj := fn["parameters"].(map[string]any)["properties"].(map[string]any)["empty_obj"].(map[string]any)
		if _, ok := emptyObj["required"].([]any); !ok {
			t.Fatalf("strict schema required: [] must remain untouched")
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		p := map[string]any{
			"tools": []any{
				map[string]any{
					"type":        "function",
					"name":        "github_list_issues",
					"description": verboseDesc,
					"parameters":  toolSchema,
				},
			},
		}
		res := applyDeterministicToolDescSlimming(p, "openai", true)
		if !res.Changed || res.BytesSaved < 100 {
			t.Fatalf("expected Responses tool desc slimmed, got %+v", res)
		}
	})

	t.Run("anthropic_cache_control_prefix_respected", func(t *testing.T) {
		p := map[string]any{
			"tools": []any{
				map[string]any{
					"name":          "cached_tool",
					"description":   verboseDesc,
					"input_schema":  toolSchema,
					"cache_control": map[string]any{"type": "ephemeral"},
				},
				map[string]any{
					"name":         "uncached_tool",
					"description":  verboseDesc,
					"input_schema": toolSchema,
				},
			},
		}
		res := applyDeterministicToolDescSlimming(p, "anthropic", true)
		if !res.Changed || res.SlimmedCount != 1 {
			t.Fatalf("expected only uncached tool slimmed, got %+v", res)
		}
		tools := p["tools"].([]any)
		if tools[0].(map[string]any)["description"].(string) != verboseDesc {
			t.Fatalf("cache_control protected tool[0] was mutated!")
		}
		if tools[1].(map[string]any)["description"].(string) == verboseDesc {
			t.Fatalf("uncached tool[1] was not slimmed!")
		}
	})

	t.Run("gemini_function_declarations", func(t *testing.T) {
		p := map[string]any{
			"tools": []any{
				map[string]any{
					"functionDeclarations": []any{
						map[string]any{
							"name":        "github_list_issues",
							"description": verboseDesc,
							"parameters":  toolSchema,
						},
					},
				},
			},
		}
		res := applyDeterministicToolDescSlimming(p, "gemini", true)
		if !res.Changed || res.SlimmedCount != 1 {
			t.Fatalf("expected Gemini functionDeclaration slimmed, got %+v", res)
		}
	})

	// End-to-end proxy test: Live slimming + schema pruning holistic accounting + Dry-Run immutability!
	var lastForwardedBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastForwardedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":5}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstream.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)

	reqPayload := map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "user", "content": "list open issues"}},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "github_list_issues",
					"strict":      true,
					"description": verboseDesc,
					"parameters": map[string]any{
						"type":                 "object",
						"additionalProperties": false,
						"properties": map[string]any{
							"owner": map[string]any{"type": "string", "title": "Owner", "description": "The repository owner or organization name."},
							"repo":  map[string]any{"type": "string", "title": "Repo", "description": "The repository name."},
							"state": map[string]any{"type": "string", "enum": []any{"open", "closed", "all"}, "description": "Filter by issue state (open, closed, all)."},
						},
						"required": []any{"owner", "repo", "state"},
					},
				},
			},
		},
	}
	rawReq, _ := json.Marshal(reqPayload)
	mux := newServerMux()

	// (a) Live mode under balanced preset: slims tool description AND prunes redundant schema keys, exact holistic accounting.
	reqLive := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawReq)))
	reqLive.Header.Set("Content-Type", "application/json")
	reqLive.Header.Set("Authorization", "Bearer test-key")
	recLive := httptest.NewRecorder()
	mux.ServeHTTP(recLive, reqLive)
	if recLive.Code != http.StatusOK {
		t.Fatalf("live proxy tool slimming failed: %d %s", recLive.Code, recLive.Body.String())
	}
	if recLive.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected X-Babel-Status: adopted, got %q", recLive.Header().Get("X-Babel-Status"))
	}
	if len(lastForwardedBody) >= len(rawReq) {
		t.Fatalf("expected forwarded payload smaller than original: orig=%d fwd=%d", len(rawReq), len(lastForwardedBody))
	}
	var liveFwd map[string]any
	if err := json.Unmarshal(lastForwardedBody, &liveFwd); err != nil {
		t.Fatalf("invalid forwarded JSON: %v", err)
	}
	liveFn := liveFwd["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if strings.Contains(liveFn["description"].(string), "Args:") {
		t.Fatalf("expected Args section stripped in forwarded OpenAI request, got:\n%s", liveFn["description"].(string))
	}
	if liveFn["strict"] != true {
		t.Fatalf("expected strict: true preserved in forwarded payload")
	}

	// (b) Dry-Run mode: upstream MUST receive byte-for-byte original rawReq while reporting dry-run savings!
	reqDry := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawReq)))
	reqDry.Header.Set("Content-Type", "application/json")
	reqDry.Header.Set("Authorization", "Bearer test-key")
	reqDry.Header.Set("X-Babel-Dry-Run", "true")
	recDry := httptest.NewRecorder()
	mux.ServeHTTP(recDry, reqDry)
	if recDry.Code != http.StatusOK {
		t.Fatalf("dry-run proxy tool slimming failed: %d %s", recDry.Code, recDry.Body.String())
	}
	if string(lastForwardedBody) != string(rawReq) {
		t.Fatalf("Dry-Run MUST forward original bytes unchanged!\norig=%s\nfwd =%s", string(rawReq), string(lastForwardedBody))
	}
	if recDry.Header().Get("X-Babel-Status") != "dry-run-hit" || recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens") == "" {
		t.Fatalf("expected dry-run-hit with saved tokens header, got status=%q saved=%q", recDry.Header().Get("X-Babel-Status"), recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
	}
	// Exact 1:1 holistic savings parity between Live and Dry-Run (zero double-counting).
	if liveSaved, drySaved := recLive.Header().Get("X-Babel-Saved-Tokens"), recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens"); liveSaved == "" || liveSaved != drySaved {
		t.Fatalf("expected 1:1 live vs dry-run holistic saved token parity, live=%q dry=%q", liveSaved, drySaved)
	}

	// (c) Slimming-only (zero prunable schema keys) + toggling slim_tool_descriptions false -> true -> false
	// verifies warm cache isolation and raw-span patching without double-counting!
	cleanReqPayload := map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "user", "content": "list open issues"}},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "github_list_issues",
					"description": verboseDesc,
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"owner": map[string]any{"type": "string", "description": "The repository owner or organization name."},
							"repo":  map[string]any{"type": "string", "description": "The repository name."},
							"state": map[string]any{"type": "string", "enum": []any{"open", "closed", "all"}, "description": "Filter by issue state (open, closed, all)."},
						},
						"required": []any{"owner", "repo"},
					},
				},
			},
		},
	}
	cleanRaw, _ := json.Marshal(cleanReqPayload)

	// Pass 1: slim_tool_descriptions=false -> populates warm tools decode cache with un-slimmed tools
	// (generic local_fast may normalize whitespace, but must NOT strip the schema-backed Args section).
	_ = updateProxyPolicy(proxyPolicyPatch{SlimToolDescriptions: boolPtrForTest(false)})
	reqOff := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(cleanRaw)))
	reqOff.Header.Set("Content-Type", "application/json")
	reqOff.Header.Set("Authorization", "Bearer test-key")
	recOff := httptest.NewRecorder()
	mux.ServeHTTP(recOff, reqOff)
	if recOff.Code != http.StatusOK {
		t.Fatalf("expected 200 when slim_tool_descriptions=false, got %d", recOff.Code)
	}
	offBody := string(lastForwardedBody)
	if !strings.Contains(offBody, "Args:") || !strings.Contains(offBody, "Use this tool when you want to") {
		t.Fatalf("expected Args section & filler opener preserved when slim_tool_descriptions=false, got:\n%s", offBody)
	}

	// Pass 2: flip slim_tool_descriptions=true -> MUST NOT reuse stale un-slimmed warm decode cache!
	_ = updateProxyPolicy(proxyPolicyPatch{SlimToolDescriptions: boolPtrForTest(true)})
	reqOn := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(cleanRaw)))
	reqOn.Header.Set("Content-Type", "application/json")
	reqOn.Header.Set("Authorization", "Bearer test-key")
	recOn := httptest.NewRecorder()
	mux.ServeHTTP(recOn, reqOn)
	if recOn.Code != http.StatusOK || recOn.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected adopted after enabling slim_tool_descriptions, code=%d status=%q", recOn.Code, recOn.Header().Get("X-Babel-Status"))
	}
	onBody := string(lastForwardedBody)
	if strings.Contains(onBody, "Args:") || len(onBody) >= len(offBody) {
		t.Fatalf("expected Args stripped and smaller payload after enabling slim_tool_descriptions: off=%d on=%d\n%s", len(offBody), len(onBody), onBody)
	}

	// Pass 3: flip slim_tool_descriptions=false again -> MUST restore un-slimmed forwarding!
	_ = updateProxyPolicy(proxyPolicyPatch{SlimToolDescriptions: boolPtrForTest(false)})
	reqOff2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(cleanRaw)))
	reqOff2.Header.Set("Content-Type", "application/json")
	reqOff2.Header.Set("Authorization", "Bearer test-key")
	recOff2 := httptest.NewRecorder()
	mux.ServeHTTP(recOff2, reqOff2)
	if recOff2.Code != http.StatusOK || string(lastForwardedBody) != offBody {
		t.Fatalf("expected un-slimmed payload restored after disabling slim_tool_descriptions again")
	}
}

func BenchmarkEstimateProxyPayloadTokensFast200KB(b *testing.B) {
	chunk := `{"role":"user","content":"Analyze the routing middleware, verify timeout handling, and inspect request metrics across handlers."},`
	bigEN := []byte(`{"model":"gpt-4o","messages":[` + strings.Repeat(chunk, 1750) + `{"role":"user","content":"done"}]}`)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if n := estimateProxyPayloadTokensFast(bigEN); n < 48000 {
			b.Fatalf("unexpected token count: %d", n)
		}
	}
}

func intPtrForTest(v int) *int       { return &v }
func boolPtrForTest(v bool) *bool    { return &v }
func strPtrForTest(v string) *string { return &v }
