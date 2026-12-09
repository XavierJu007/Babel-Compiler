package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// unsetProxySpeedEnv 真正删除环境变量（t.Setenv("") 仍算显式设置，会覆盖默认值）。
func unsetProxySpeedEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"BABEL_PROXY_DRY_RUN",
		"BABEL_PROXY_VALIDATION_CACHE_TTL",
		"BABEL_PROXY_NEGATIVE_CACHE_TTL",
		"BABEL_PROXY_ASYNC_WARMUP",
		"BABEL_PROXY_MIN_RUNES",
		"BABEL_PROXY_SKIP_NON_PROSE",
		"BABEL_PROXY_LOCAL_FAST",
		"BABEL_PROXY_SKIP_CACHE_CONTROL",
		"BABEL_PROXY_VALIDATION_CACHE_PERSIST",
		"BABEL_PROXY_COMPRESS_TOOL_RESULTS",
		"BABEL_PROXY_DOMAINS",
		"BABEL_PROXY_TOOL_RESULT_KEEP_RECENT",
		"BABEL_PROXY_AUTO_REPAIR_LITERALS",
		"BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS",
		"BABEL_PROXY_TOOL_RESULT_DISTILL",
	} {
		old, existed := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(name, old)
				return
			}
			_ = os.Unsetenv(name)
		})
	}
}

// 恢复包级保守默认，避免用例之间互相污染。
func resetProxySpeedVars(t *testing.T) {
	t.Helper()
	proxyPolicyMu.Lock()
	proxyDryRun = false
	proxyValidationCacheTTL = 0
	proxyNegativeCacheTTL = 0
	proxyCompileBudget = 0
	proxyAsyncWarmup = false
	proxySkipCacheControl = false
	proxyValidationCachePersist = false
	proxyCompressDeveloper = false
	proxyCompressToolResults = false
	proxyAutoRepairLiterals = false
	proxyCompressToolDescriptions = false
	proxyToolResultDistill = "off"
	proxyWarmupUserMinHits = 1
	proxyMinRunes = 35
	proxySkipNonProse = false
	proxyLocalFastPath = false
	proxyDefaultDomains = nil
	proxyToolResultKeepRecent = 2
	proxyPolicyMu.Unlock()
	validationCache.Reset()
	negativeCache.Reset()
	resetWarmupAdmissionCache()
	resetWarmupAdmissionCache()
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyDryRun = false
		proxyValidationCacheTTL = 0
		proxyNegativeCacheTTL = 0
		proxyCompileBudget = 0
		proxyAsyncWarmup = false
		proxySkipCacheControl = false
		proxyValidationCachePersist = false
		proxyCompressDeveloper = false
		proxyCompressToolResults = false
		proxyAutoRepairLiterals = false
		proxyCompressToolDescriptions = false
		proxyToolResultDistill = "off"
		proxyWarmupUserMinHits = 1
		proxyMinRunes = 35
		proxySkipNonProse = false
		proxyLocalFastPath = false
		proxyDefaultDomains = nil
		proxyToolResultKeepRecent = 2
		proxyPolicyMu.Unlock()
		validationCache.Reset()
		negativeCache.Reset()
		resetWarmupAdmissionCache()
	})
}

// startServer() 的默认值只在环境变量“未设置”时生效；显式 =0/=false 必须覆盖。
func TestProxySpeedProductionDefaultsAndExplicitOverrides(t *testing.T) {
	resetProxySpeedVars(t)

	unsetProxySpeedEnv(t)
	configureProxySpeedDefaults()
	if proxyValidationCacheTTL != 10*time.Minute || proxyNegativeCacheTTL != 10*time.Minute ||
		!proxyAsyncWarmup || proxyMinRunes != 150 || !proxySkipNonProse || !proxyLocalFastPath ||
		!proxySkipCacheControl || !proxyValidationCachePersist || proxyToolResultKeepRecent != 2 ||
		len(proxyDefaultDomains) != 1 || proxyDefaultDomains[0] != "auto" {
		t.Fatalf("production defaults not applied: ttl=%v/%v warmup=%t minRunes=%d skipNonProse=%t localFast=%t skipCacheCtrl=%t valPersist=%t keepRecent=%d domains=%v",
			proxyValidationCacheTTL, proxyNegativeCacheTTL, proxyAsyncWarmup, proxyMinRunes, proxySkipNonProse, proxyLocalFastPath, proxySkipCacheControl, proxyValidationCachePersist, proxyToolResultKeepRecent, proxyDefaultDomains)
	}

	t.Setenv("BABEL_PROXY_VALIDATION_CACHE_TTL", "0")
	t.Setenv("BABEL_PROXY_NEGATIVE_CACHE_TTL", "0")
	t.Setenv("BABEL_PROXY_ASYNC_WARMUP", "false")
	t.Setenv("BABEL_PROXY_MIN_RUNES", "35")
	t.Setenv("BABEL_PROXY_SKIP_NON_PROSE", "false")
	t.Setenv("BABEL_PROXY_LOCAL_FAST", "false")
	t.Setenv("BABEL_PROXY_SKIP_CACHE_CONTROL", "false")
	t.Setenv("BABEL_PROXY_VALIDATION_CACHE_PERSIST", "false")
	t.Setenv("BABEL_PROXY_DOMAINS", "off")
	t.Setenv("BABEL_PROXY_TOOL_RESULT_KEEP_RECENT", "4")
	configureProxySpeedDefaults()
	if proxyValidationCacheTTL != 0 || proxyNegativeCacheTTL != 0 ||
		proxyAsyncWarmup || proxyMinRunes != 35 || proxySkipNonProse || proxyLocalFastPath ||
		proxySkipCacheControl || proxyValidationCachePersist || len(proxyDefaultDomains) != 0 || proxyToolResultKeepRecent != 4 {
		t.Fatalf("explicit overrides ignored: ttl=%v/%v warmup=%t minRunes=%d skipNonProse=%t localFast=%t skipCacheCtrl=%t valPersist=%t keepRecent=%d domains=%v",
			proxyValidationCacheTTL, proxyNegativeCacheTTL, proxyAsyncWarmup, proxyMinRunes, proxySkipNonProse, proxyLocalFastPath, proxySkipCacheControl, proxyValidationCachePersist, proxyToolResultKeepRecent, proxyDefaultDomains)
	}

	t.Setenv("BABEL_PROXY_VALIDATION_CACHE_TTL", "90s")
	configureProxySpeedDefaults()
	if proxyValidationCacheTTL != 90*time.Second {
		t.Fatalf("explicit duration ignored: %v", proxyValidationCacheTTL)
	}
}

// 相同的候选与策略只审计一次；换校验模型或加必含关键词必须失效重验。
func TestValidationCacheReusesPassAndInvalidatesOnPolicyOrModelChange(t *testing.T) {
	isolateCompilerState(t)
	resetProxySpeedVars(t)
	proxyValidationCacheTTL = 10 * time.Minute

	var auditCalls atomic.Int32
	auditor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auditCalls.Add(1)
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer auditor.Close()
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeModelContent(w, "状态=待审 ⇒ 主管批准")
	}))
	defer compiler.Close()

	writeAuditorConfig := func(model string) {
		t.Helper()
		if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
			"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen", AuditProfile: "auditor"},
			"auditor":  {Name: "auditor", APIKey: "audit-key", BaseURL: auditor.URL, Model: model},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	compile := func(keywords []string) {
		t.Helper()
		if _, err := doCompileContext(context.Background(), CompileReq{
			Profile:               "compiler",
			Text:                  "订单处于待审核状态时，必须由主管批准后才能继续处理。",
			StrictGate:            true,
			RequiredKeywords:      keywords,
			SkipAuditIfNotShorter: true,
			proxyPath:             true,
		}); err != nil {
			t.Fatalf("compile failed: %v", err)
		}
	}

	writeAuditorConfig("audit-model")
	compile(nil)
	compile(nil)
	if got := auditCalls.Load(); got != 1 {
		t.Fatalf("identical policy audited %d times; want 1", got)
	}

	writeAuditorConfig("audit-model-2")
	compile(nil)
	if got := auditCalls.Load(); got != 2 {
		t.Fatalf("audit model change did not invalidate cache: %d calls", got)
	}

	compile([]string{"主管批准"})
	if got := auditCalls.Load(); got != 3 {
		t.Fatalf("required keywords change did not invalidate cache: %d calls", got)
	}

	// Web/CLI 路径（未标记 proxyPath）永远不得复用代理缓存。
	validationCache.Reset()
	compile(nil) // proxyPath=true 写入缓存
	before := auditCalls.Load()
	if _, err := doCompileContext(context.Background(), CompileReq{
		Profile:    "compiler",
		Text:       "订单处于待审核状态时，必须由主管批准后才能继续处理。",
		StrictGate: true,
	}); err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if got := auditCalls.Load(); got != before+1 {
		t.Fatalf("non-proxy compile reused proxy validation cache: %d -> %d", before, got)
	}
}

// 异步预热：首轮原文直通、相同文本只触发一次后台编译、预热完成后正常压缩。
func TestProxyShadowWarmupNonBlockingAndDeduplicated(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyAsyncWarmup = true

	var genCalls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		time.Sleep(250 * time.Millisecond)
		writeModelContent(w, "状态=待审 ⇒ 主管批准")
	}))
	defer compiler.Close()
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}
	profile := getActiveProfile(loadConfig(), "compiler")
	dialect := getDialect(defaultDialectName)
	source := "订单处于待审核状态时，必须由主管批准后才能继续处理，并记录审批人与时间。"

	start := time.Now()
	out, _, _, _ := translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("cold proxy request blocked for %v; want原文直通 < 100ms", elapsed)
	}
	if out != source {
		t.Fatalf("warmup request returned %q; want original", out)
	}

	var wg sync.WaitGroup
	var slowest atomic.Int64
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started := time.Now()
			translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
			if elapsed := time.Since(started).Nanoseconds(); elapsed > slowest.Load() {
				slowest.Store(elapsed)
			}
		}()
	}
	wg.Wait()
	// 命中「已在预热」也必须直通：任何一次并发请求都不许跌穿到同步编译。
	if elapsed := time.Duration(slowest.Load()); elapsed > 100*time.Millisecond {
		t.Fatalf("deduplicated warmup request blocked for %v; want 原文直通 < 100ms", elapsed)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		if genCalls.Load() > 1 {
			t.Fatalf("identical text triggered %d background compiles; want 1", genCalls.Load())
		}
		compiled, _, _, _ := translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
		if compiled != source {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background warmup never populated the cache")
		}
		time.Sleep(50 * time.Millisecond)
	}
	drainShadowWarmup(2 * time.Second)
	if genCalls.Load() != 1 {
		t.Fatalf("generation calls=%d; want exactly 1", genCalls.Load())
	}
}

// 负缓存只记录确定性低收益；502 这类瞬时错误必须允许下次重试。
func TestNegativeCacheSkipsUncompressibleAndNeverCachesTransientErrors(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyNegativeCacheTTL = 10 * time.Minute

	var genCalls atomic.Int32
	failNext := atomic.Bool{}
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		if failNext.Load() {
			http.Error(w, "upstream exploded", http.StatusBadGateway)
			return
		}
		// 故意返回更长的候选：确定性低收益。
		writeModelContent(w, body.Messages[1].Content+"（补充说明：本条候选刻意保持更长，用于验证负缓存与早停路径。）")
	}))
	defer compiler.Close()
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}
	profile := getActiveProfile(loadConfig(), "compiler")
	dialect := getDialect(defaultDialectName)
	source := "订单处于待审核状态时，必须由主管批准后才能继续处理，并记录审批人与时间。"

	translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
	if got := genCalls.Load(); got != 1 {
		t.Fatalf("first call generation=%d; want 1", got)
	}
	translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
	if got := genCalls.Load(); got != 1 {
		t.Fatalf("negative cache did not skip the second compile: %d calls", got)
	}

	transient := "另一段需要重新尝试的说明文本，长度超过最小阈值，用于确认上游故障不会被写进负缓存而必须下次重试。"
	failNext.Store(true)
	translateMessageBlock("openai", "user", transient, profile, dialect, nil, nil)
	firstFail := genCalls.Load()
	failNext.Store(false)
	translateMessageBlock("openai", "user", transient, profile, dialect, nil, nil)
	if got := genCalls.Load(); got != firstFail+1 {
		t.Fatalf("transient 502 was cached: generation calls %d -> %d", firstFail, got)
	}
	if strings.Contains(negativeCacheKey(dialect, profile, transient), "502") {
		t.Fatal("negative cache key must not embed error text")
	}
}

// 双缓存命中必须绕过信号量与熔断器：两者都被占满时仍要亚毫秒返回。
func TestProxyCachedAdoptionBypassesSemaphoreAndBreaker(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyValidationCacheTTL = 10 * time.Minute

	var genCalls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		writeModelContent(w, "状态=待审 ⇒ 主管批准")
	}))
	defer compiler.Close()
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen"},
	}}); err != nil {
		t.Fatal(err)
	}
	profile := getActiveProfile(loadConfig(), "compiler")
	dialect := getDialect(defaultDialectName)
	source := "订单处于待审核状态时，必须由主管批准后才能继续处理，并记录审批人与时间。"

	first, _, _, _ := translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
	if first == source || genCalls.Load() != 1 {
		t.Fatalf("fixture did not warm the caches: out=%q gen=%d", first, genCalls.Load())
	}

	// 占满唯一槽位并打开熔断器：纯缓存命中不应受任何影响。
	oldSem := proxyCompileSem
	proxyCompileSem = newCompileSemaphore(1)
	proxyCompileSem.slots <- struct{}{}
	oldBreaker := compilerCB
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailure()
	t.Cleanup(func() {
		<-proxyCompileSem.slots
		proxyCompileSem = oldSem
		compilerCB = oldBreaker
	})

	started := time.Now()
	out, logID, _, _ := translateMessageBlock("openai", "user", source, profile, dialect, nil, nil)
	if elapsed := time.Since(started); elapsed > 50*time.Millisecond {
		t.Fatalf("cached adoption waited on semaphore/breaker: %v", elapsed)
	}
	if out != first || logID == "" || genCalls.Load() != 1 {
		t.Fatalf("cached adoption did not reuse the candidate: out=%q gen=%d", out, genCalls.Load())
	}
	if status := compilerCB.Status(); status["state"] == "CLOSED" {
		t.Fatal("cached adoption wrongly reset an open circuit breaker")
	}
}

// 负缓存键必须带上目标编码：切换精确计数后应允许重新尝试。
func TestNegativeCacheKeySeparatesTokenEncodings(t *testing.T) {
	p := Profile{Name: "x", BaseURL: "https://example.com/v1/chat/completions", Model: "m"}
	dialect := getDialect(defaultDialectName)
	text := "同一段文本在两种计数口径下的负缓存必须互相独立。"
	estimated := p
	estimated.TokenEncoding = "estimate"
	exact := p
	exact.TokenEncoding = "cl100k_base"
	if negativeCacheKey(dialect, estimated, text) == negativeCacheKey(dialect, exact, text) {
		t.Fatal("negative cache key ignored token encoding")
	}
}

func TestOpenAIPromptCacheKeyPrefixProtection(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	const sysPrefix = "Static OpenAI system instructions shared across many agent turns under prompt_cache_key; must remain byte-identical."
	const toolDesc = "Static tool description shared under OpenAI prompt caching prefix; must stay untouched."
	const userTurn = "Verbose trailing user instruction asking the assistant to inspect the current repository status and summarize pending changes clearly."
	const userShort = "Inspect repo status; summarize pending changes."

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		if orig == userTurn {
			writeModelContent(w, userShort)
			return
		}
		t.Errorf("compiler unexpectedly touched protected prompt_cache_key prefix block: %q", orig)
		writeModelContent(w, orig)
	}))
	defer compiler.Close()

	var forwarded []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		forwarded = append(forwarded, doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp","usage":{"prompt_tokens":100,"input_tokens":100}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: compiler.URL, UpstreamURL: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	beforeProtected := proxyMetrics.cachePrefixProtectedTotal.Load()

	// 1) Chat Completions with prompt_cache_key
	chatPayload, _ := json.Marshal(map[string]any{
		"model":            "gpt-4o",
		"prompt_cache_key": "agent-session-42",
		"messages": []any{
			map[string]any{"role": "system", "content": sysPrefix},
			map[string]any{"role": "user", "content": userTurn},
		},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "stat", "description": toolDesc}},
		},
	})
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatPayload))
	chatReq.Header.Set("Content-Type", "application/json")
	chatReq.Header.Set("Authorization", "Bearer up-k")
	chatRec := httptest.NewRecorder()
	newServerMux().ServeHTTP(chatRec, chatReq)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("chat status=%d body=%s", chatRec.Code, chatRec.Body.String())
	}

	// 2) Responses API with prompt_cache_key
	respPayload, _ := json.Marshal(map[string]any{
		"model":            "gpt-5",
		"prompt_cache_key": "agent-session-42",
		"instructions":     sysPrefix,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": userTurn},
		},
		"tools": []any{
			map[string]any{"type": "function", "name": "stat", "description": toolDesc},
		},
	})
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respPayload))
	respReq.Header.Set("Content-Type", "application/json")
	respReq.Header.Set("Authorization", "Bearer up-k")
	respRec := httptest.NewRecorder()
	newServerMux().ServeHTTP(respRec, respReq)
	if respRec.Code != http.StatusOK {
		t.Fatalf("responses status=%d body=%s", respRec.Code, respRec.Body.String())
	}

	if len(forwarded) != 2 {
		t.Fatalf("expected 2 forwarded requests, got %d", len(forwarded))
	}
	chatMsgs := forwarded[0]["messages"].([]any)
	if chatMsgs[0].(map[string]any)["content"] != sysPrefix || chatMsgs[1].(map[string]any)["content"] != userShort {
		t.Fatalf("chat prefix/user mismatch: %+v", chatMsgs)
	}
	chatTool := forwarded[0]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"]
	if chatTool != toolDesc {
		t.Fatalf("chat tool description mutated under prompt_cache_key: %q", chatTool)
	}
	if forwarded[1]["instructions"] != sysPrefix {
		t.Fatalf("responses instructions mutated under prompt_cache_key: %v", forwarded[1]["instructions"])
	}
	respTool := forwarded[1]["tools"].([]any)[0].(map[string]any)["description"]
	if respTool != toolDesc {
		t.Fatalf("responses tool description mutated under prompt_cache_key: %q", respTool)
	}
	if got := proxyMetrics.cachePrefixProtectedTotal.Load() - beforeProtected; got != 2 {
		t.Fatalf("cache_prefix_protected_total delta=%d; want 2", got)
	}
}

func TestValidationCachePersistsAcrossReloadAndInvalidatesOnPromptChange(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyValidationCacheTTL = 10 * time.Minute
	proxyValidationCachePersist = true

	p := Profile{Name: "p", APIKey: "k", BaseURL: "https://comp.example/v1/chat/completions", Model: "m", ValidationMode: "compare"}
	req := CompileReq{Text: "All production refunds require dual approval when amount >= 500."}
	validKey := makeValidationCacheKey(req, "compare", p, p, "∀refund>=500⇒dual_approval")
	validationCache.Put(validKey, newValidation("passed", "compare"), 10*time.Minute)
	saveValidationCache()

	// Append one expired entry and one stale-PromptHash entry on disk, then reload.
	raw, err := os.ReadFile(validationCacheFilePath())
	if err != nil {
		t.Fatal(err)
	}
	var doc persistedValidationCacheFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Entries) != 1 {
		t.Fatalf("expected 1 persisted entry, got %d", len(doc.Entries))
	}
	staleKey := validKey
	staleKey.PromptHash = "outdated-prompt-digest"
	staleKey.CandidateSHA256 = sha256Hex("stale-candidate")
	expiredKey := validKey
	expiredKey.CandidateSHA256 = sha256Hex("expired-candidate")
	doc.Entries = append(doc.Entries,
		persistedValidationEntry{Key: staleKey, Result: newValidation("passed", "compare"), ExpiresAt: time.Now().Add(5 * time.Minute).Unix()},
		persistedValidationEntry{Key: expiredKey, Result: newValidation("passed", "compare"), ExpiresAt: time.Now().Add(-1 * time.Minute).Unix()},
	)
	updatedBytes, _ := json.Marshal(doc)
	if err := os.WriteFile(validationCacheFilePath(), updatedBytes, 0600); err != nil {
		t.Fatal(err)
	}

	validationCache.Reset()
	initValidationCacheFromDisk()

	if res, ok := validationCache.Get(validKey); !ok || res.Status != "passed" {
		t.Fatalf("expected persisted valid validation entry to survive reload, ok=%t res=%+v", ok, res)
	}
	if _, ok := validationCache.Get(staleKey); ok {
		t.Fatal("stale PromptHash validation entry was wrongly reloaded")
	}
	if _, ok := validationCache.Get(expiredKey); ok {
		t.Fatal("expired validation entry was wrongly reloaded")
	}

	clearAllRuntimeCaches()
	validationCache.Reset()
	initValidationCacheFromDisk()
	if _, ok := validationCache.Get(validKey); ok {
		t.Fatal("clearAllRuntimeCaches failed to clear persisted validation cache")
	}
}
