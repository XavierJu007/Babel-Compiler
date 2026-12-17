package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestS1_CHAOS1_CLI2_SessionPresetSingleSourceOfTruth(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	var compilerHits atomic.Int32
	compilerSlowBlock := make(chan struct{})
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerHits.Add(1)
		select {
		case <-compilerSlowBlock:
		case <-r.Context().Done():
			return
		}
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "short")
	}))
	defer func() {
		close(compilerSlowBlock)
		compiler.Close()
	}()

	var forwardedSystem atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if m0, ok := msgs[0].(map[string]any); ok {
				if content, ok := m0["content"].(string); ok {
					forwardedSystem.Store(content)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-s1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":2,"total_tokens":42}}`)
	}))
	defer upstream.Close()

	// Seed disk profile with compiler configured & unset StrategyPreset (compat_default).
	const cachedPrompt = "You are a kernel verification specialist analyzing memory ordering semantics across lock-free ring buffers and atomic compare-and-swap loops in Go runtime code."
	const fakeLLMCompiled = "Kernel specialist: verify memory ordering in lock-free ring buffers & CAS loops."
	profCompat := Profile{
		Name:           "main",
		APIKey:         "sk-comp-test",
		BaseURL:        compiler.URL,
		Model:          "deepseek-chat",
		UpstreamOpenAI: upstream.URL + "/v1",
		TokenEncoding:  "o200k_base",
		StrategyPreset: "",
	}
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles:      map[string]Profile{"main": profCompat},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed an LLM compile cache entry that local_only MUST bypass.
	dialect, _ := composeDialect(defaultDialectName, nil, cachedPrompt)
	cacheKey := makeCacheKey(dialect, profCompat, cachedPrompt)
	cacheMutex.Lock()
	setDiskCacheEntryLocked(cacheKey, CacheEntry{
		Compiled:  fakeLLMCompiled,
		Model:     profCompat.Model,
		Mode:      dialect.Name,
		CreatedAt: time.Now().Format(time.RFC3339),
	})
	cacheMutex.Unlock()
	valKey := makeValidationCacheKey(CompileReq{Text: cachedPrompt, Mode: dialect.Name}, profCompat.ValidationMode, profCompat, profCompat, fakeLLMCompiled)
	validationCache.Put(valKey, newValidation("passed", "llm_compare"), 10*time.Minute)

	// (a) Simulate `babel serve --preset local_only` on a compat_default profile with compiler configured.
	configureProxySpeedDefaults()
	if err := applyServeRuntimePolicy(StrategyPresetLocalOnly, false); err != nil {
		t.Fatalf("applyServeRuntimePolicy(local_only): %v", err)
	}
	mux := newServerMux()

	reqBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"messages": []map[string]any{
			{"role": "system", "content": cachedPrompt},
			{"role": "user", "content": "hi"},
		},
	})
	pReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	pReq.Header.Set("Content-Type", "application/json")
	pReq.Header.Set("Authorization", "Bearer user-key")
	pRec := httptest.NewRecorder()
	mux.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("local_only request failed: %d %s", pRec.Code, pRec.Body.String())
	}
	if compilerHits.Load() != 0 {
		t.Fatalf("CHAOS-1 violation: --preset local_only invoked compiler %d times", compilerHits.Load())
	}
	if got, _ := forwardedSystem.Load().(string); got == fakeLLMCompiled {
		t.Fatalf("CHAOS-1 violation: --preset local_only reused cached LLM rewrite")
	}

	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hz map[string]any
	if err := json.Unmarshal(hRec.Body.Bytes(), &hz); err != nil {
		t.Fatal(err)
	}
	if hz["compiler_status"] != "local_only" || hz["strategy_preset"] != "local_only" || hz["effective_preset"] != "local_only" || hz["configured_preset"] != "compat_default" {
		t.Fatalf("CHAOS-1 /healthz mismatch: compiler_status=%v strategy_preset=%v effective_preset=%v configured_preset=%v overrides=%v",
			hz["compiler_status"], hz["strategy_preset"], hz["effective_preset"], hz["configured_preset"], hz["override_sources"])
	}

	// (b) Saved profile is "balanced", then `--preset local_only` overrides it cleanly (no stale preset:balanced leak).
	profBal := profCompat
	profBal.StrategyPreset = StrategyPresetBalanced
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles:      map[string]Profile{"main": profBal},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetOnStartup(StrategyPresetBalanced)
	if err := applyServeRuntimePolicy(StrategyPresetLocalOnly, false); err != nil {
		t.Fatalf("applyServeRuntimePolicy(local_only over balanced): %v", err)
	}
	hRec2 := httptest.NewRecorder()
	mux.ServeHTTP(hRec2, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hz2 map[string]any
	_ = json.Unmarshal(hRec2.Body.Bytes(), &hz2)
	if hz2["compiler_status"] != "local_only" || hz2["strategy_preset"] != "local_only" || hz2["effective_preset"] != "local_only" || hz2["configured_preset"] != "balanced" {
		t.Fatalf("CHAOS-1 balanced->local_only /healthz mismatch: compiler_status=%v strategy_preset=%v effective_preset=%v configured_preset=%v overrides=%v",
			hz2["compiler_status"], hz2["strategy_preset"], hz2["effective_preset"], hz2["configured_preset"], hz2["override_sources"])
	}

	// (c) CLI-2: Saved profile is "local_only", then `--preset balanced --passthrough` takes full runtime effect.
	profLoc := profCompat
	profLoc.StrategyPreset = StrategyPresetLocalOnly
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles:      map[string]Profile{"main": profLoc},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetOnStartup(StrategyPresetLocalOnly)
	if err := applyServeRuntimePolicy(StrategyPresetBalanced, true); err != nil {
		t.Fatalf("applyServeRuntimePolicy(balanced, passthrough): %v", err)
	}
	hRec3 := httptest.NewRecorder()
	mux.ServeHTTP(hRec3, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hz3 map[string]any
	_ = json.Unmarshal(hRec3.Body.Bytes(), &hz3)
	if hz3["configured_preset"] != "local_only" || hz3["effective_preset"] != "balanced" || hz3["strategy_preset"] != "balanced" || hz3["proxy_mode"] != "passthrough" || hz3["compiler_status"] != "ready" {
		t.Fatalf("CLI-2 /healthz mismatch: configured=%v effective=%v strategy=%v mode=%v compiler_status=%v",
			hz3["configured_preset"], hz3["effective_preset"], hz3["strategy_preset"], hz3["proxy_mode"], hz3["compiler_status"])
	}
	lRec := httptest.NewRecorder()
	mux.ServeHTTP(lRec, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	var lg map[string]any
	_ = json.Unmarshal(lRec.Body.Bytes(), &lg)
	if lg["configured_preset"] != "local_only" || lg["effective_preset"] != "balanced" || lg["strategy_preset"] != "balanced" {
		t.Fatalf("CLI-2 /api/logs mismatch: configured=%v effective=%v strategy=%v",
			lg["configured_preset"], lg["effective_preset"], lg["strategy_preset"])
	}

	// (d) Saved profile is "local_only", then `--preset instant` activates instant preset (non-blocking foreground).
	configureProxySpeedDefaults()
	_ = applyStrategyPresetOnStartup(StrategyPresetLocalOnly)
	if err := applyServeRuntimePolicy(StrategyPresetInstant, false); err != nil {
		t.Fatalf("applyServeRuntimePolicy(instant): %v", err)
	}
	// Disable async_warmup to verify instant preset alone prevents blocking sync LLM compile!
	f := false
	_ = updateProxyPolicyWithSource(proxyPolicyPatch{AsyncWarmup: &f}, "runtime_api")
	uncachedPrompt := strings.Repeat("Analyze lock-free queue invariants and memory barriers carefully before deployment. ", 4)
	instBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"messages": []map[string]any{
			{"role": "system", "content": uncachedPrompt},
			{"role": "user", "content": "ok"},
		},
	})
	instStart := time.Now()
	instReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(instBody))
	instReq.Header.Set("Content-Type", "application/json")
	instReq.Header.Set("Authorization", "Bearer user-key")
	instRec := httptest.NewRecorder()
	mux.ServeHTTP(instRec, instReq)
	if instRec.Code != http.StatusOK {
		t.Fatalf("instant request failed: %d", instRec.Code)
	}
	if time.Since(instStart) > 500*time.Millisecond || compilerHits.Load() != 0 {
		t.Fatalf("CHAOS-1 instant preset blocked or called sync compiler: elapsed=%v compilerHits=%d", time.Since(instStart), compilerHits.Load())
	}
}

func TestS1_CHAOS4_UnifiedCodeBlockDedupPolicy(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	if err := writeConfigFile(Config{
		ActiveProfile: "bal",
		Profiles: map[string]Profile{
			"bal": {
				Name:           "bal",
				UpstreamOpenAI: "http://127.0.0.1:19999/v1",
				StrategyPreset: StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// (a) Startup with balanced preset sets enable_code_block_dedup source to preset:balanced (not "default").
	configureProxySpeedDefaults()
	_ = applyStrategyPresetOnStartup(StrategyPresetBalanced)
	mux := newServerMux()

	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hz map[string]any
	_ = json.Unmarshal(hRec.Body.Bytes(), &hz)
	ov := hz["override_sources"].(map[string]any)
	ep := hz["effective_policy"].(map[string]any)
	if ov["enable_code_block_dedup"] != "preset:balanced" || ep["enable_code_block_dedup"] != true || hz["effective_preset"] != "balanced" {
		t.Fatalf("CHAOS-4(a) failed: override=%v effective=%v effective_preset=%v", ov["enable_code_block_dedup"], ep["enable_code_block_dedup"], hz["effective_preset"])
	}
	if _, leaked := ov[policySessionPresetInternalKey]; leaked {
		t.Fatalf("internal session preset key leaked in override_sources: %+v", ov)
	}

	// (b) Explicit POST /api/logs update_policy for enable_code_block_dedup bumps revision and digest atomically.
	revBefore := snapshotProxyPolicy().Revision
	digestBefore := effectivePolicyDigest(snapshotProxyPolicy())
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","enable_code_block_dedup":false}`)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("update_policy enable_code_block_dedup=false failed: %d %s", updRec.Code, updRec.Body.String())
	}
	var updResp map[string]any
	_ = json.Unmarshal(updRec.Body.Bytes(), &updResp)
	if updResp["effective_preset"] != "custom" || updResp["effective_policy"].(map[string]any)["enable_code_block_dedup"] != false || updResp["override_sources"].(map[string]any)["enable_code_block_dedup"] != "runtime_api" {
		t.Fatalf("CHAOS-4 explicit toggle response mismatch: %+v", updResp)
	}
	if snapshotProxyPolicy().Revision != revBefore+1 {
		t.Fatalf("expected revision bump on enable_code_block_dedup update: before=%d after=%d", revBefore, snapshotProxyPolicy().Revision)
	}
	if effectivePolicyDigest(snapshotProxyPolicy()) == digestBefore {
		t.Fatalf("expected effectivePolicyDigest to change when enable_code_block_dedup flips")
	}

	// (c) POST /api/dry-run/lab includes enable_code_block_dedup in proxy_speed.
	labRec := httptest.NewRecorder()
	mux.ServeHTTP(labRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if labRec.Code != http.StatusOK {
		t.Fatalf("dry-run start failed: %d %s", labRec.Code, labRec.Body.String())
	}
	var labResp map[string]any
	_ = json.Unmarshal(labRec.Body.Bytes(), &labResp)
	labSpeed := labResp["proxy_speed"].(map[string]any)
	if val, exists := labSpeed["enable_code_block_dedup"]; !exists || val != false {
		t.Fatalf("CHAOS-4(c) dry-run/lab proxy_speed missing enable_code_block_dedup=false: %+v", labSpeed)
	}

	// (d) With BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP=0, POST /api/logs update_policy balanced must agree 1:1 with /healthz.
	t.Setenv(envProxyEnableCodeBlockDedup, "0")
	configureProxySpeedDefaults()
	updEnvRec := httptest.NewRecorder()
	mux.ServeHTTP(updEnvRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","strategy_preset":"balanced"}`)))
	if updEnvRec.Code != http.StatusOK {
		t.Fatalf("update_policy balanced under env failed: %d %s", updEnvRec.Code, updEnvRec.Body.String())
	}
	var updEnv map[string]any
	_ = json.Unmarshal(updEnvRec.Body.Bytes(), &updEnv)
	hEnvRec := httptest.NewRecorder()
	mux.ServeHTTP(hEnvRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hEnv map[string]any
	_ = json.Unmarshal(hEnvRec.Body.Bytes(), &hEnv)

	if updEnv["effective_preset"] != "custom" || hEnv["effective_preset"] != "custom" {
		t.Fatalf("CHAOS-4(b) mismatch: POST /api/logs effective_preset=%v vs /healthz=%v", updEnv["effective_preset"], hEnv["effective_preset"])
	}
	if updEnv["effective_policy"].(map[string]any)["enable_code_block_dedup"] != false ||
		updEnv["override_sources"].(map[string]any)["enable_code_block_dedup"] != "env:"+envProxyEnableCodeBlockDedup {
		t.Fatalf("CHAOS-4(b) POST /api/logs missing env code_block_dedup: policy=%v overrides=%v", updEnv["effective_policy"], updEnv["override_sources"])
	}
}

func TestS1_CHAOS5_MidStreamErrorAndPreHeaderCancelAccounting(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	preHeaderStarted := make(chan struct{})
	preHeaderRelease := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Test-Mode") {
		case "truncated_sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"id\":\"chat-1\",\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n")
			// EOF without [DONE]
		case "slow_headers":
			close(preHeaderStarted)
			select {
			case <-preHeaderRelease:
			case <-r.Context().Done():
			}
		}
	}))
	defer func() {
		close(preHeaderRelease)
		upstream.Close()
	}()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstream.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hello"}]}`

	// (a) Truncated SSE (failMidStream) must NOT increment passthroughTotal.
	beforePass := proxyMetrics.passthroughTotal.Load()
	beforeErr := proxyMetrics.upstreamErrorTotal.Load()
	reqTrunc := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	reqTrunc.Header.Set("Content-Type", "application/json")
	reqTrunc.Header.Set("Authorization", "Bearer k")
	reqTrunc.Header.Set("X-Test-Mode", "truncated_sse")
	recTrunc := httptest.NewRecorder()
	mux.ServeHTTP(recTrunc, reqTrunc)

	if proxyMetrics.passthroughTotal.Load() != beforePass {
		t.Fatalf("CHAOS-5(a) regression: failMidStream incremented passthroughTotal by %d", proxyMetrics.passthroughTotal.Load()-beforePass)
	}
	if proxyMetrics.upstreamErrorTotal.Load() != beforeErr+1 {
		t.Fatalf("CHAOS-5(a) expected upstreamErrorTotal +1, got delta=%d", proxyMetrics.upstreamErrorTotal.Load()-beforeErr)
	}

	// (b) Pre-header client disconnect must finalize as "canceled" without bumping upstreamErrorTotal or passthroughTotal.
	beforePass = proxyMetrics.passthroughTotal.Load()
	beforeErr = proxyMetrics.upstreamErrorTotal.Load()
	ctx, cancel := context.WithCancel(context.Background())
	reqSlow := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	reqSlow.Header.Set("Content-Type", "application/json")
	reqSlow.Header.Set("Authorization", "Bearer k")
	reqSlow.Header.Set("X-Test-Mode", "slow_headers")
	recSlow := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(recSlow, reqSlow)
	}()
	select {
	case <-preHeaderStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("slow_headers upstream was never reached")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not return after client cancel")
	}

	if proxyMetrics.upstreamErrorTotal.Load() != beforeErr {
		t.Fatalf("CHAOS-5(b) regression: pre-header client cancel bumped upstreamErrorTotal by %d", proxyMetrics.upstreamErrorTotal.Load()-beforeErr)
	}
	if proxyMetrics.passthroughTotal.Load() != beforePass {
		t.Fatalf("CHAOS-5(b) regression: pre-header client cancel bumped passthroughTotal by %d", proxyMetrics.passthroughTotal.Load()-beforePass)
	}
}

func TestS1_CHAOS6_CHAOS7_ProfileSwitchCompatDefaultAndHealthzConsistency(t *testing.T) {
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
				StrategyPreset: "",
			},
			"p_local": {
				Name:           "p_local",
				UpstreamOpenAI: "http://127.0.0.1:19999/v1",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	mux := newServerMux()

	// CHAOS-7: Legacy profile with empty strategy_preset must agree across /healthz top-level, /healthz profile, and /api/config.
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hz map[string]any
	_ = json.Unmarshal(hRec.Body.Bytes(), &hz)
	profMap := hz["profile"].(map[string]any)
	if hz["configured_preset"] != StrategyPresetCompatDefault ||
		hz["effective_preset"] != StrategyPresetCompatDefault ||
		hz["strategy_preset"] != StrategyPresetCompatDefault ||
		profMap["strategy_preset"] != StrategyPresetCompatDefault {
		t.Fatalf("CHAOS-7 /healthz inconsistency: configured=%v effective=%v strategy=%v profile.strategy_preset=%v",
			hz["configured_preset"], hz["effective_preset"], hz["strategy_preset"], profMap["strategy_preset"])
	}
	cRec := httptest.NewRecorder()
	mux.ServeHTTP(cRec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var cfgResp map[string]any
	_ = json.Unmarshal(cRec.Body.Bytes(), &cfgResp)
	mainCfg := cfgResp["profiles"].(map[string]any)["main"].(map[string]any)
	if mainCfg["strategy_preset"] != StrategyPresetCompatDefault {
		t.Fatalf("CHAOS-7 /api/config profiles.main.strategy_preset=%v, want compat_default", mainCfg["strategy_preset"])
	}

	// CHAOS-6: Switch to p_local (async_warmup=false, preset:local_only), then switch back to main (compat_default).
	sw1 := httptest.NewRecorder()
	mux.ServeHTTP(sw1, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"p_local"}`)))
	if sw1.Code != http.StatusOK || snapshotProxyPolicy().AsyncWarmup {
		t.Fatalf("switch to p_local failed: code=%d async=%v", sw1.Code, snapshotProxyPolicy().AsyncWarmup)
	}
	sw2 := httptest.NewRecorder()
	mux.ServeHTTP(sw2, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"main"}`)))
	if sw2.Code != http.StatusOK {
		t.Fatalf("switch back to main failed: %d %s", sw2.Code, sw2.Body.String())
	}
	var sw2Resp map[string]any
	_ = json.Unmarshal(sw2.Body.Bytes(), &sw2Resp)
	if !snapshotProxyPolicy().AsyncWarmup {
		t.Fatalf("CHAOS-6 violation: stale AsyncWarmup=false from p_local leaked onto compat_default profile main")
	}
	if sw2Resp["configured_preset"] != StrategyPresetCompatDefault || sw2Resp["effective_preset"] != StrategyPresetCompatDefault {
		t.Fatalf("CHAOS-6 violation: expected compat_default after switching back, got configured=%v effective=%v overrides=%v",
			sw2Resp["configured_preset"], sw2Resp["effective_preset"], sw2Resp["override_sources"])
	}
	for k, v := range sw2Resp["override_sources"].(map[string]any) {
		if strings.HasPrefix(v.(string), "preset:") {
			t.Fatalf("CHAOS-6 violation: stale preset override leaked on %q: %v", k, v)
		}
	}

	// CHAOS-6 with env override: env BABEL_PROXY_COMPILE_BUDGET=9s must still be honored after reset!
	t.Setenv("BABEL_PROXY_COMPILE_BUDGET", "9s")
	sw3 := httptest.NewRecorder()
	mux.ServeHTTP(sw3, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"p_local"}`)))
	sw4 := httptest.NewRecorder()
	mux.ServeHTTP(sw4, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"main"}`)))
	if sw3.Code != http.StatusOK || sw4.Code != http.StatusOK {
		t.Fatalf("switch with env failed: %d / %d", sw3.Code, sw4.Code)
	}
	if snapshotProxyPolicy().CompileBudget != 9*time.Second {
		t.Fatalf("CHAOS-6 env precedence violated: CompileBudget=%v, want 9s", snapshotProxyPolicy().CompileBudget)
	}
}

func TestS1_UI7_CodeBlockDedupMethodIdentity(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	prof := Profile{Name: "p", TokenEncoding: "o200k_base"}
	orig := strings.Repeat("func VerifyToken(tok string) error { return nil }\n", 20)
	ref := "[babel-ref: duplicate code block (auth.go:1-20, 20 lines, sha256:abcdef01) — shown verbatim in turn 3 — do not re-read]"

	resCode := translatePrecompiledToolResultBlockContext(context.Background(), "openai", proxyTextBlock{
		role:                 "tool_result",
		text:                 orig,
		precompiled:          ref,
		precompiledDistilled: false,
		precompiledStrategy:  "code_block_dedup",
	}, prof, getDialect(defaultDialectName), nil, false)
	if resCode.strategy != "code_block_dedup" || resCode.toolDistilled || resCode.reasonCode != telemetry.ReasonAdoptedLocal || resCode.validationMethod != "duplicate_backref" {
		t.Fatalf("UI-7 code_block_dedup identity mismatch: %+v", resCode)
	}

	resWhole := translatePrecompiledToolResultBlockContext(context.Background(), "openai", proxyTextBlock{
		role:                 "tool_result",
		text:                 orig,
		precompiled:          "[Babel 历史工具输出蒸馏：与较新 call_id=e4 turn=4 完全重复，已折叠为引用]",
		precompiledDistilled: true,
		precompiledStrategy:  "tool_result_dedup",
	}, prof, getDialect(defaultDialectName), nil, false)
	if resWhole.strategy != "tool_result_dedup" || !resWhole.toolDistilled || resWhole.validationMethod != "duplicate_backref" {
		t.Fatalf("UI-7 tool_result_dedup identity mismatch: %+v", resWhole)
	}
}

func TestS1_UI8_HealthzReadOnlyUpdateCheckCache(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	prevVer := version
	version = "v2.3.0"
	t.Cleanup(func() { version = prevVer })

	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("BABEL_NO_UPDATE_CHECK", "")

	mux := newServerMux()

	// 1. No cache file -> update_check omitted (zero network calls).
	h1 := httptest.NewRecorder()
	mux.ServeHTTP(h1, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var b1 map[string]any
	_ = json.Unmarshal(h1.Body.Bytes(), &b1)
	if _, exists := b1["update_check"]; exists {
		t.Fatalf("expected update_check omitted when cache absent, got %+v", b1["update_check"])
	}

	// 2. Write local update-check.json with newer release -> surfaced read-only in /healthz.
	cachePath, err := updateCheckCachePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0700); err != nil {
		t.Fatal(err)
	}
	checkedAt := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	entryBytes, _ := json.Marshal(updateCheckCacheEntry{
		CheckedAt:     checkedAt,
		LatestVersion: "v2.4.0",
	})
	if err := os.WriteFile(cachePath, entryBytes, 0600); err != nil {
		t.Fatal(err)
	}

	h2 := httptest.NewRecorder()
	mux.ServeHTTP(h2, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var b2 map[string]any
	_ = json.Unmarshal(h2.Body.Bytes(), &b2)
	uc, ok := b2["update_check"].(map[string]any)
	if !ok {
		t.Fatalf("expected update_check in /healthz, got %+v", b2["update_check"])
	}
	if uc["latest_version"] != "v2.4.0" || uc["update_available"] != true || uc["checked_at"] != checkedAt.Format(time.RFC3339) {
		t.Fatalf("unexpected update_check payload: %+v", uc)
	}

	// 3. DO_NOT_TRACK=1 and BABEL_NO_UPDATE_CHECK=1 suppress update_check completely.
	t.Run("do_not_track", func(t *testing.T) {
		t.Setenv("DO_NOT_TRACK", "1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		if _, exists := b["update_check"]; exists {
			t.Fatalf("DO_NOT_TRACK=1 must omit update_check, got %+v", b["update_check"])
		}
	})
	t.Run("no_update_check_env", func(t *testing.T) {
		t.Setenv("BABEL_NO_UPDATE_CHECK", "1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		if _, exists := b["update_check"]; exists {
			t.Fatalf("BABEL_NO_UPDATE_CHECK=1 must omit update_check, got %+v", b["update_check"])
		}
	})
}

func TestS1_CLI5_CLI11a_StartupBannerLocaleAndPortConflictHint(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// CLI-5: English startup banner must have zero Han characters and use modern `babel status`.
	t.Run("banner_english", func(t *testing.T) {
		t.Setenv("BABEL_LANG", "en")
		var buf bytes.Buffer
		writeServerStartupBanner(
			&buf,
			"127.0.0.1:8080",
			"http://127.0.0.1:8080",
			"http://127.0.0.1:8080",
			"127.0.0.1:8080",
			nil,
			false,
			"8080",
			Profile{Name: "default", Model: "deepseek-chat"},
			"",
			snapshotProxyPolicy(),
			true,
		)
		out := buf.String()
		for _, r := range out {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("CLI-5 violation: Chinese character %q leaked in English server startup banner:\n%s", r, out)
			}
		}
		if strings.Contains(out, "-proxy-status") {
			t.Fatalf("CLI-5 violation: legacy -proxy-status still present in banner:\n%s", out)
		}
		if !strings.Contains(out, "babel status") {
			t.Fatalf("expected modern `babel status` hint in banner:\n%s", out)
		}
	})

	t.Run("banner_chinese_custom_port", func(t *testing.T) {
		t.Setenv("BABEL_LANG", "zh")
		var buf bytes.Buffer
		writeServerStartupBanner(
			&buf,
			"127.0.0.1:18080",
			"http://127.0.0.1:18080",
			"http://127.0.0.1:18080",
			"127.0.0.1:18080",
			nil,
			false,
			"18080",
			Profile{Name: "default"},
			"",
			snapshotProxyPolicy(),
			false,
		)
		out := buf.String()
		if !strings.Contains(out, "babel status --serve 127.0.0.1:18080") || strings.Contains(out, "-proxy-status") {
			t.Fatalf("expected modern custom-port `babel status --serve` hint in Chinese banner:\n%s", out)
		}
	})

	// CLI-11(a): Occupied port wraps EADDRINUSE with actionable bilingual remediation hint.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busyAddr := ln.Addr().String()

	t.Run("port_conflict_en", func(t *testing.T) {
		t.Setenv("BABEL_LANG", "en")
		_, _, bindErr := bindAvailableListenerWithLAN(busyAddr, false)
		if bindErr == nil {
			t.Fatal("expected bind error on occupied port")
		}
		if !errors.Is(bindErr, syscall.EADDRINUSE) {
			t.Fatalf("expected wrapped syscall.EADDRINUSE, got %v", bindErr)
		}
		msg := bindErr.Error()
		if !strings.Contains(msg, "babel daemon list") || !strings.Contains(msg, "babel daemon stop") || !strings.Contains(msg, "--addr 127.0.0.1:8081") {
			t.Fatalf("CLI-11(a) English port-conflict hint missing remediation commands: %q", msg)
		}
	})

	t.Run("port_conflict_zh", func(t *testing.T) {
		t.Setenv("BABEL_LANG", "zh")
		_, _, bindErr := bindAvailableListenerWithLAN(busyAddr, false)
		if bindErr == nil {
			t.Fatal("expected bind error on occupied port")
		}
		msg := bindErr.Error()
		if !strings.Contains(msg, "已被占用") || !strings.Contains(msg, "babel daemon list") || !strings.Contains(msg, "babel daemon stop") || !strings.Contains(msg, "--addr 127.0.0.1:8081") {
			t.Fatalf("CLI-11(a) Chinese port-conflict hint missing remediation commands: %q", msg)
		}
	})
}
