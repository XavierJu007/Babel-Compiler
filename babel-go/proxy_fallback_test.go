package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyKeepsOriginalWhenTokenCountingFails(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	const original = "请审阅提供的完整规范，汇总其中的运行要求，并用中文 JSON 回答，保留所有适用条件与例外。"
	const candidate = "Review spec; summarize operational requirements; 中文 JSON."
	var generations, audits atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
			t.Error("invalid compiler fixture request")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if body.Messages[0].Content == verifyGatePrompt {
			audits.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		generations.Add(1)
		writeModelContent(w, candidate)
	}))
	defer compiler.Close()

	forwarded := make(chan map[string]any, 1)
	const upstreamResponse = `{"answer":"原文已收到"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		forwarded <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamResponse))
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{ActiveProfile: "fixture", Profiles: map[string]Profile{
		"fixture": {APIKey: "fixture-key", BaseURL: compiler.URL, Model: "compiler-fixture", UpstreamURL: upstream.URL, TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	// Exercise the actual measurement error path after generation. No unknown
	// encoding/header shortcut, estimated fallback or real tokenizer failure is
	// needed; restore the shared codec before any later test runs.
	previous := tokenCodecs["o200k_base"]
	unavailable := &tokenCodecState{err: errors.New("fixture tokenizer unavailable")}
	unavailable.once.Do(func() {})
	tokenCodecs["o200k_base"] = unavailable
	t.Cleanup(func() { tokenCodecs["o200k_base"] = previous })

	payload := map[string]any{
		"model": "consumer-model", "messages": []any{map[string]any{"role": "user", "content": original}},
		"response_format": map[string]any{"type": "json_object"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	request.Header.Set("Authorization", "Bearer consumer-fixture")
	newServerMux().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != upstreamResponse {
		t.Fatalf("counting failure interrupted upstream passthrough: %d %s", response.Code, response.Body.String())
	}
	if got := <-forwarded; !reflect.DeepEqual(got, payload) {
		t.Fatalf("counting failure changed the original request: %#v", got)
	}
	if generations.Load() != 1 || audits.Load() != 0 {
		t.Fatalf("unexpected work after unavailable counting: generation=%d audit=%d", generations.Load(), audits.Load())
	}
	logsMutex.RLock()
	entries := append([]ProxyLog(nil), proxyLogs...)
	logsMutex.RUnlock()
	if len(entries) != 1 || entries[0].Decision != "kept_original" || entries[0].Compiled != original || !strings.Contains(entries[0].Reason, "计数不可用") {
		t.Fatalf("missing accurate fallback log: %+v", entries)
	}
	if status := compilerCB.Status(); status["state"] != "CLOSED" || status["failures"] != 0 {
		t.Fatalf("counting failure was classified as a model service outage: %+v", status)
	}
}

func TestFallbackRoutingUsesFallbackTokenizerNegativeCacheAndActiveCooldownKey(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	proxyPolicyMu.Lock()
	oldTTL := proxyValidationCacheTTL
	oldNegTTL := proxyNegativeCacheTTL
	oldSkipNonProse := proxySkipNonProse
	oldAsyncWarmup := proxyAsyncWarmup
	proxyValidationCacheTTL = 5 * time.Minute
	proxyNegativeCacheTTL = 5 * time.Minute
	proxySkipNonProse = false
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyValidationCacheTTL = oldTTL
		proxyNegativeCacheTTL = oldNegTTL
		proxySkipNonProse = oldSkipNonProse
		proxyAsyncWarmup = oldAsyncWarmup
		proxyPolicyMu.Unlock()
	})

	var fbCalls atomic.Int32
	fbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, "NOT VALID JSON")
			return
		}
		fbCalls.Add(1)
		writeModelContent(w, "状态=待审 ⇒ 主管批准")
	}))
	defer fbServer.Close()

	primary := Profile{
		Name:            "primary",
		APIKey:          "k-primary",
		BaseURL:         "https://primary.example.invalid/v1",
		Model:           "m-primary",
		TokenEncoding:   "estimate",
		FallbackProfile: "fallback",
	}
	fallback := Profile{
		Name:           "fallback",
		APIKey:         "k-fallback",
		BaseURL:        fbServer.URL,
		Model:          "m-fallback",
		TokenEncoding:  "cl100k_base",
		ValidationMode: "compare",
	}
	cfg := Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary":  primary,
			"fallback": fallback,
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	// Trip primary CB so routing selects fallback.
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.SyncTarget(compilerCBTargetKey(primary))
	compilerCB.RecordFailureWithReason("primary down")
	fallbackCompilerCB = newCircuitBreaker(3, time.Minute)

	dialect := getDialect(defaultDialectName)
	// Case 1: Fallback cache adoption re-measures origTok with fbProfile.TokenEncoding ("cl100k_base").
	cachedOrig := strings.Repeat("Please validate every signature and audit trace before approving this deployment request. ", 3)
	cachedComp := "Validate sig & audit trace before deploy."
	blockDialect, err := composeDialect(dialect.Name, nil, cachedOrig)
	if err != nil {
		t.Fatal(err)
	}
	fbCacheKey := makeCacheKey(blockDialect, fallback, cachedOrig)
	cacheMutex.Lock()
	setDiskCacheEntryLocked(fbCacheKey, CacheEntry{Compiled: cachedComp, Model: fallback.Model, Mode: dialect.Name})
	cacheMutex.Unlock()
	auditor, err := resolveAuditProfile(cfg, fallback, "")
	if err != nil {
		t.Fatal(err)
	}
	validationCache.Put(makeValidationCacheKey(CompileReq{Text: cachedOrig}, fallback.ValidationMode, auditor, fallback, cachedComp), newValidation("passed", "llm_compare"), 5*time.Minute)

	wantOrigCount, err := measureTokens(cachedOrig, fallback.TokenEncoding)
	if err != nil {
		t.Fatal(err)
	}
	wantCompCount, err := measureTokens(cachedComp, fallback.TokenEncoding)
	if err != nil {
		t.Fatal(err)
	}
	gotComp, _, gotOrigTok, gotCompTok := translateMessageBlockWithOptions(context.Background(), "openai", "system", cachedOrig, primary, dialect, nil, nil, &cfg, false)
	if gotComp != cachedComp {
		t.Fatalf("expected cached fallback %q, got %q", cachedComp, gotComp)
	}
	if gotOrigTok != wantOrigCount.Tokens || gotCompTok != wantCompCount.Tokens {
		t.Fatalf("fallback cache adoption mixed tokenizers: got (%d -> %d), want %s (%d -> %d)",
			gotOrigTok, gotCompTok, fallback.TokenEncoding, wantOrigCount.Tokens, wantCompCount.Tokens)
	}

	// Case 2: Fallback negative cache hit skips invoking fallback when primary is OPEN.
	negText := strings.Repeat("This specific deployment checklist has already been proven incompressible on fallback. ", 3)
	negDialect, err := composeDialect(dialect.Name, nil, negText)
	if err != nil {
		t.Fatal(err)
	}
	negFBKey := makeCacheKey(negDialect, fallback, negText)
	negativeCache.Put(negativeCacheKeyFromCandidateKey(negFBKey, fallback.TokenEncoding), 5*time.Minute)
	gotNeg, _, _, _ := translateMessageBlockWithOptions(context.Background(), "openai", "system", negText, primary, dialect, nil, nil, &cfg, false)
	if gotNeg != negText || fbCalls.Load() != 0 {
		t.Fatalf("expected fallback negative cache hit without calling fallback, got calls=%d", fbCalls.Load())
	}

	// Case 3: Fallback compilerErrModelFormat writes cooldown to activeKey (fbCacheKey), not primary cacheKey,
	// and primary's audit_format_cooldown does not block fallback.
	fmtText := strings.Repeat("Orders pending review must receive supervisor approval and keep an immutable timestamp record. ", 3)
	fmtDialect, err := composeDialect(dialect.Name, nil, fmtText)
	if err != nil {
		t.Fatal(err)
	}
	primaryFmtKey := makeCacheKey(fmtDialect, primary, fmtText)
	fbFmtKey := makeCacheKey(fmtDialect, fallback, fmtText)
	recordWarmupFailure(warmupValidationFailureKey(primaryFmtKey, &cfg, primary, nil), "审计响应格式异常: primary old noise")

	translateMessageBlockWithOptions(context.Background(), "openai", "system", fmtText, primary, dialect, nil, nil, &cfg, false)
	if fbCalls.Load() != 1 {
		t.Fatalf("expected primary cooldown not to block fallback (want 1 fb call, got %d)", fbCalls.Load())
	}
	if reason, ok := getWarmupFailureReason(warmupValidationFailureKey(fbFmtKey, &cfg, fallback, nil)); !ok || !strings.Contains(reason, "审计响应格式") {
		t.Fatalf("expected audit format cooldown recorded on fallback activeKey %q, got ok=%v reason=%q", fbFmtKey, ok, reason)
	}
	// Second attempt on fallback must hit audit_format_cooldown on fbFmtKey and skip calling fallback again.
	translateMessageBlockWithOptions(context.Background(), "openai", "system", fmtText, primary, dialect, nil, nil, &cfg, false)
	if fbCalls.Load() != 1 {
		t.Fatalf("expected second fallback attempt cooled down via activeKey, got calls=%d", fbCalls.Load())
	}
}
