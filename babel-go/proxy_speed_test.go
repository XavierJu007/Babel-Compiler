package main

import (
	"bytes"
	"context"
	"crypto/sha256"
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
		time.Sleep(600 * time.Millisecond)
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
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("cold proxy request blocked for %v; want原文直通 < 300ms (mock compiler sleeps 600ms)", elapsed)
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
	if elapsed := time.Duration(slowest.Load()); elapsed > 300*time.Millisecond {
		t.Fatalf("deduplicated warmup request blocked for %v; want 原文直通 < 300ms (mock compiler sleeps 600ms)", elapsed)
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
	keyBefore := negativeCacheKey(dialect, profile, transient)
	failNext.Store(true)
	translateMessageBlock("openai", "user", transient, profile, dialect, nil, nil)
	keyAfter := negativeCacheKey(dialect, profile, transient)
	if keyAfter != keyBefore {
		t.Fatalf("negative cache key drifted across transient error: %q -> %q", keyBefore, keyAfter)
	}
	if negativeCache.Get(keyAfter) {
		t.Fatal("transient 502 was written to negative cache")
	}
	firstFail := genCalls.Load()
	failNext.Store(false)
	translateMessageBlock("openai", "user", transient, profile, dialect, nil, nil)
	if got := genCalls.Load(); got != firstFail+1 {
		t.Fatalf("transient 502 was cached: generation calls %d -> %d", firstFail, got)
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
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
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

func TestCircuitOpenLocalFastPathBehavior(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var compilerCalls atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerCalls.Add(1)
		http.Error(w, "compiler down", http.StatusServiceUnavailable)
	}))
	defer compilerSrv.Close()

	var upstreamBody atomic.Value
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Errorf("decode upstream: %v", err)
		}
		upstreamBody.Store(doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`)
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary":  {Name: "primary", APIKey: "k", BaseURL: compilerSrv.URL, UpstreamOpenAI: upstreamSrv.URL + "/v1", Model: "m", FallbackProfile: "fallback", TokenEncoding: "estimate"},
			"fallback": {Name: "fallback", APIKey: "k2", BaseURL: compilerSrv.URL, Model: "m2", TokenEncoding: "estimate"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Open both primary and fallback circuit breakers.
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailure()
	fallbackCompilerCB = newCircuitBreaker(1, time.Minute)
	fallbackCompilerCB.RecordFailure()

	// Redundant spaces/filler prose that localCompressDeterministic compresses deterministically in <1ms.
	redundantPrompt := strings.Repeat("Please   note   that   in   order   to   verify   this   configuration   correctly,   we   should   always   preserve   every   exact   flag   and   check   the   output   carefully.   ", 2)

	sendReq := func(dryRun bool) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "user", "content": redundantPrompt},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		if dryRun {
			req.Header.Set("X-Babel-Dry-Run", "true")
		}
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		return rec
	}

	// 1) LocalFastPath enabled -> deterministic <1ms savings active even when both CBs are open.
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxyAsyncWarmup = true
	proxyPolicyMu.Unlock()

	start := time.Now()
	recOn := sendReq(false)
	elapsed := time.Since(start)
	if recOn.Code != http.StatusOK {
		t.Fatalf("cb-open local_fast status=%d body=%s", recOn.Code, recOn.Body.String())
	}
	if recOn.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected X-Babel-Status=adopted with LocalFastPath=true and CBs open, got %q", recOn.Header().Get("X-Babel-Status"))
	}
	if recOn.Header().Get("X-Babel-Saved-Tokens") == "" {
		t.Fatalf("expected X-Babel-Saved-Tokens header set")
	}
	gotMsg := upstreamBody.Load().(map[string]any)["messages"].([]any)[0].(map[string]any)["content"].(string)
	if gotMsg == redundantPrompt || len(gotMsg) >= len(redundantPrompt) {
		t.Fatalf("expected compacted prompt sent upstream, got len=%d (orig=%d)", len(gotMsg), len(redundantPrompt))
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("cb-open local_fast took too long: %v", elapsed)
	}
	if compilerCalls.Load() != 0 {
		t.Fatalf("expected 0 compiler LLM calls while CBs open, got %d", compilerCalls.Load())
	}

	// 2) DryRun with LocalFastPath enabled & CBs open -> dry-run-hit, original text sent upstream.
	recDry := sendReq(true)
	if recDry.Code != http.StatusOK || recDry.Header().Get("X-Babel-Status") != "dry-run-hit" {
		t.Fatalf("expected dry-run-hit, got code=%d status=%q", recDry.Code, recDry.Header().Get("X-Babel-Status"))
	}
	if upstreamBody.Load().(map[string]any)["messages"].([]any)[0].(map[string]any)["content"] != redundantPrompt {
		t.Fatalf("dry-run mutated prompt sent upstream")
	}
	if compilerCalls.Load() != 0 {
		t.Fatalf("expected 0 compiler LLM calls in dry-run while CBs open, got %d", compilerCalls.Load())
	}

	// 3) LocalFastPath disabled -> passthrough when both CBs are open.
	proxyPolicyMu.Lock()
	proxyLocalFastPath = false
	proxyPolicyMu.Unlock()

	recOff := sendReq(false)
	if recOff.Code != http.StatusOK {
		t.Fatalf("cb-open passthrough status=%d", recOff.Code)
	}
	if recOff.Header().Get("X-Babel-Status") != "fallback" {
		t.Fatalf("expected X-Babel-Status=fallback when LocalFastPath=false and CBs open, got %q", recOff.Header().Get("X-Babel-Status"))
	}
	if upstreamBody.Load().(map[string]any)["messages"].([]any)[0].(map[string]any)["content"] != redundantPrompt {
		t.Fatalf("expected original prompt forwarded unchanged when LocalFastPath=false")
	}
	if compilerCalls.Load() != 0 {
		t.Fatalf("expected 0 compiler LLM calls when LocalFastPath=false and CBs open, got %d", compilerCalls.Load())
	}
}

func TestShadowWarmupPriorityQueueMemoryHygiene(t *testing.T) {
	q := newShadowWarmupPriorityQueue(4, 1024*1024)

	largeCfg := &Config{ActiveProfile: "test"}
	job1 := shadowWarmupJob{
		role:          "system",
		text:          strings.Repeat("payload-1 ", 32),
		cacheKey:      "k1",
		cfg:           largeCfg,
		keywords:      []string{"kw1"},
		domains:       []string{"code"},
		reservedBytes: 512,
	}
	job2 := shadowWarmupJob{
		role:          "system",
		text:          strings.Repeat("payload-2 ", 32),
		cacheKey:      "k2",
		cfg:           largeCfg,
		keywords:      []string{"kw2"},
		domains:       []string{"sql"},
		reservedBytes: 512,
	}
	if ok, _ := q.Enqueue(job1); !ok {
		t.Fatal("failed to enqueue job1")
	}
	if ok, _ := q.Enqueue(job2); !ok {
		t.Fatal("failed to enqueue job2")
	}

	// Capture backing slice for tier 0 before popping.
	q.mu.Lock()
	backing0 := q.buckets[0][:cap(q.buckets[0])]
	q.mu.Unlock()

	got1 := q.Pop()
	if got1.cacheKey != "k1" {
		t.Fatalf("expected k1 popped first, got %q", got1.cacheKey)
	}
	q.mu.Lock()
	if backing0[0].text != "" || backing0[0].cfg != nil || backing0[0].keywords != nil || backing0[0].domains != nil || backing0[0].cacheKey != "" {
		q.mu.Unlock()
		t.Fatalf("popped slice element was not zeroed: %+v", backing0[0])
	}
	if len(q.buckets[0]) != 1 {
		q.mu.Unlock()
		t.Fatalf("expected 1 remaining element in tier 0, got %d", len(q.buckets[0]))
	}
	q.mu.Unlock()

	got2 := q.Pop()
	if got2.cacheKey != "k2" {
		t.Fatalf("expected k2 popped second, got %q", got2.cacheKey)
	}
	q.mu.Lock()
	if backing0[1].text != "" || backing0[1].cfg != nil {
		q.mu.Unlock()
		t.Fatalf("second popped slice element was not zeroed: %+v", backing0[1])
	}
	if q.buckets[0] != nil {
		q.mu.Unlock()
		t.Fatalf("expected empty bucket slice to be nil, got len=%d cap=%d", len(q.buckets[0]), cap(q.buckets[0]))
	}
	q.mu.Unlock()

	// Verify priority shedding in Enqueue also zeroes popped victim slots and nils empty tier slices.
	q2 := newShadowWarmupPriorityQueue(1, 1024*1024)
	lowJob := shadowWarmupJob{
		role:          "user",
		text:          strings.Repeat("low-prio ", 32),
		cacheKey:      "low-1",
		cfg:           largeCfg,
		reservedBytes: 256,
	}
	if ok, _ := q2.Enqueue(lowJob); !ok {
		t.Fatal("failed to enqueue lowJob")
	}
	q2.mu.Lock()
	backingLow := q2.buckets[2][:cap(q2.buckets[2])]
	q2.mu.Unlock()

	highJob := shadowWarmupJob{
		role:          "system",
		text:          "high-1",
		cacheKey:      "high-1",
		reservedBytes: 128,
	}
	ok, evicted := q2.Enqueue(highJob)
	if !ok || len(evicted) != 1 || evicted[0].cacheKey != "low-1" {
		t.Fatalf("expected lowJob evicted on highJob enqueue, ok=%v evicted=%+v", ok, evicted)
	}
	q2.mu.Lock()
	if backingLow[0].text != "" || backingLow[0].cfg != nil || backingLow[0].cacheKey != "" {
		q2.mu.Unlock()
		t.Fatalf("shed slice element was not zeroed: %+v", backingLow[0])
	}
	if q2.buckets[2] != nil {
		q2.mu.Unlock()
		t.Fatalf("expected shed empty bucket slice to be nil, got cap=%d", cap(q2.buckets[2]))
	}
	q2.mu.Unlock()
}

func TestProxyLocalFastPrecomputedParity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	proxyPolicyMu.Lock()
	oldSkipNonProse := proxySkipNonProse
	oldLocalFast := proxyLocalFastPath
	oldAsyncWarmup := proxyAsyncWarmup
	oldMinRunes := proxyMinRunes
	proxySkipNonProse = true
	proxyLocalFastPath = true
	proxyAsyncWarmup = false
	proxyMinRunes = 35
	proxyPolicyMu.Unlock()
	oldCB := compilerCB
	oldFallbackCB := fallbackCompilerCB
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxySkipNonProse = oldSkipNonProse
		proxyLocalFastPath = oldLocalFast
		proxyAsyncWarmup = oldAsyncWarmup
		proxyMinRunes = oldMinRunes
		proxyPolicyMu.Unlock()
		compilerCB = oldCB
		fallbackCompilerCB = oldFallbackCB
		clearProxyLogs()
	})

	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailure()
	fallbackCompilerCB = newCircuitBreaker(1, time.Minute)
	fallbackCompilerCB.RecordFailure()

	prof := Profile{Name: "p", Model: "gpt-4o-mini", TokenEncoding: "o200k_base"}
	cfg := Config{ActiveProfile: "p", Profiles: map[string]Profile{"p": prof}}
	dialect := getDialect(defaultDialectName)

	samples := []struct {
		name     string
		text     string
		keywords []string
	}{
		{
			name: "prose_with_frontmatter_comment_fence_inline_json",
			text: strings.Join([]string{
				"---",
				"owner:   platform-ops",
				"version: 2",
				"---",
				"<!--   do not mutate   this directive   -->",
				"Please note that   every request must check `verifySig(req)`   in order to   avoid errors.",
				"",
				"```go",
				"func ok() bool { return true }",
				"```",
				"",
				`{"service": "orders", "max_retries": 3, "strict": true}`,
			}, "\n"),
			keywords: []string{"verifySig", "orders"},
		},
		{
			name: "literal_dominated_with_compactable_json",
			text: strings.Join([]string{
				"Check https://api.example.com/v1/orders and `AUTH_TOKEN`.",
				`{"service": "orders", "max_retries": 3, "strict": true, "region": "us-east-1"}`,
				`{"timeout_ms": 450, "retry_budget": 2, "fail_open": false, "mode": "strict"}`,
			}, "\n"),
		},
		{
			name: "pure_json",
			text: "{\n  \"service\": \"orders\",\n  \"max_retries\": 3,\n  \"strict\": true,\n  \"notes\": \"please preserve\"\n}",
		},
		{
			name: "invalid_utf8_fallback",
			text: strings.Repeat("Please   note   that   in   order   to   verify   correctly. ", 3) + string([]byte{0xff, 0xfe}),
		},
	}

	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			gotComp, _, gotOrigTok, gotCompTok := translateMessageBlockWithPolicy(
				context.Background(), "openai", "system", tc.text, prof, dialect, tc.keywords, nil, &cfg, false, false, 0,
			)
			wantComp, wantOrigTok, wantCompTok, wantChanged := localCompressDeterministic(tc.text, prof.TokenEncoding, tc.keywords)
			if !wantChanged || wantCompTok >= wantOrigTok {
				if gotComp != tc.text || gotCompTok != gotOrigTok {
					t.Fatalf("expected unchanged passthrough when deterministic didn't shrink: got=%q (%d->%d)", gotComp, gotOrigTok, gotCompTok)
				}
				return
			}
			if gotComp != wantComp {
				t.Fatalf("compiled mismatch:\ngot:  %q\nwant: %q", gotComp, wantComp)
			}
			if gotOrigTok != wantOrigTok || gotCompTok != wantCompTok {
				t.Fatalf("token count mismatch: got=(%d->%d) want=(%d->%d)", gotOrigTok, gotCompTok, wantOrigTok, wantCompTok)
			}
		})
	}
}

func TestProxyPreloadedConfigSkipsDiskLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// Disk config has no fallback profile; preloadedCfg provides one.
	if err := writeConfigFile(Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary": {Name: "primary", APIKey: "k1", BaseURL: "http://127.0.0.1:1/v1", Model: "m1", TokenEncoding: "estimate"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	primary := Profile{
		Name:            "primary",
		APIKey:          "k1",
		BaseURL:         "http://127.0.0.1:1/v1",
		Model:           "m1",
		FallbackProfile: "fallback",
		ValidationMode:  "structure",
		TokenEncoding:   "estimate",
	}
	fallback := Profile{
		Name:           "fallback",
		APIKey:         "k2",
		BaseURL:        "http://127.0.0.1:1/v1",
		Model:          "m2",
		ValidationMode: "structure",
		TokenEncoding:  "estimate",
	}
	preloadedCfg := Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary":  primary,
			"fallback": fallback,
		},
	}

	dialect := getDialect(defaultDialectName)
	text := strings.Repeat("Please carefully verify every deployment check and configuration rule before rollout. ", 4)
	blockDialect, err := composeDialect(dialect.Name, nil, text)
	if err != nil {
		t.Fatal(err)
	}
	fbKey := makeCacheKey(blockDialect, fallback, text)
	compiled := "Verify all deployment checks and config rules before rollout."

	cacheMutex.Lock()
	diskCache[fbKey] = CacheEntry{Compiled: compiled}
	cacheMutex.Unlock()
	auditor, err := resolveAuditProfile(preloadedCfg, fallback, "")
	if err != nil {
		t.Fatal(err)
	}
	valKey := makeValidationCacheKey(CompileReq{Text: text}, fallback.ValidationMode, auditor, fallback, compiled)
	validationCache.Put(valKey, ValidationResult{Status: "passed", Method: "structure"}, 5*time.Minute)

	proxyPolicyMu.Lock()
	oldTTL := proxyValidationCacheTTL
	oldSkipNonProse := proxySkipNonProse
	proxyValidationCacheTTL = 5 * time.Minute
	proxySkipNonProse = false
	proxyPolicyMu.Unlock()
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyValidationCacheTTL = oldTTL
		proxySkipNonProse = oldSkipNonProse
		proxyPolicyMu.Unlock()
		cacheMutex.Lock()
		delete(diskCache, fbKey)
		cacheMutex.Unlock()
		validationCache.Reset()
		clearProxyLogs()
	})

	got, _, _, _ := translateMessageBlockWithPolicy(
		context.Background(), "openai", "system", text, primary, dialect, nil, nil, &preloadedCfg, false, false, 0,
	)
	if got != compiled {
		t.Fatalf("expected fallback candidate via preloadedCfg %q, got %q", compiled, got)
	}
}

func TestProxyToolResultTrackerRecordHashParity(t *testing.T) {
	tracker := newProxyToolResultTracker(true)
	samples := []string{
		strings.Repeat("stdout line ok\n", 10),
		strings.Repeat("中文日志输出：校验通过 ✅\n", 10),
	}
	for i, s := range samples {
		tracker.record(s, i+1, 0, "call_1", "shell", "off", i)
		if tracker.occurs[i].hasSHA256 {
			t.Fatalf("sample %d unexpectedly computed SHA-256 eagerly during record()", i)
		}
		got := tracker.occurs[i].getSHA256()
		want := sha256.Sum256([]byte(s))
		if got != want {
			t.Fatalf("sample %d hash mismatch: got=%x want=%x", i, got, want)
		}
		if !tracker.occurs[i].hasSHA256 {
			t.Fatalf("sample %d expected lazy SHA-256 to be cached after getSHA256()", i)
		}
	}
}

func TestShadowWarmupShutdownCancelsActiveAndDrainsQueuedWithoutLeaks(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	oldWorkers := proxyWarmupWorkers
	proxyWarmupWorkers = 1
	t.Cleanup(func() { proxyWarmupWorkers = oldWorkers })

	activeStarted := make(chan struct{})
	activeCanceled := make(chan struct{})
	activeExited := make(chan struct{})
	var allowComplete atomic.Bool
	var startOnce sync.Once
	var cancelOnce sync.Once

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if allowComplete.Load() {
			writeModelContent(w, "状态=待审 ⇒ 主管批准")
			return
		}
		defer close(activeExited)
		startOnce.Do(func() { close(activeStarted) })
		select {
		case <-r.Context().Done():
			cancelOnce.Do(func() { close(activeCanceled) })
		case <-time.After(10 * time.Second):
		}
	}))
	defer compiler.Close()

	prof := Profile{Name: "main", APIKey: "k-test", BaseURL: compiler.URL, Model: "gen"}
	cfg := Config{ActiveProfile: "main", Profiles: map[string]Profile{"main": prof}}
	dialect := getDialect(defaultDialectName)

	st1 := enqueueShadowWarmupWithOptions("openai", "system", strings.Repeat("First warmup item to occupy single worker. ", 3), prof, &cfg, dialect, nil, nil, "k-1", false)
	if st1 != warmupEnqueued {
		t.Fatalf("first enqueue status=%v; want warmupEnqueued", st1)
	}
	select {
	case <-activeStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for active warmup job")
	}

	st2 := enqueueShadowWarmupWithOptions("openai", "system", strings.Repeat("Queued warmup item that should be drained on shutdown. ", 3), prof, &cfg, dialect, nil, nil, "k-2", false)
	if st2 != warmupEnqueued {
		t.Fatalf("second enqueue status=%v; want warmupEnqueued", st2)
	}

	done := make(chan struct{})
	go func() {
		shutdownShadowWarmup()
		close(done)
	}()

	select {
	case <-activeCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdownShadowWarmup did not cancel active warmup job context")
	}
	select {
	case <-activeExited:
	case <-time.After(3 * time.Second):
		t.Fatal("active warmup HTTP handler did not exit")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdownShadowWarmup did not return cleanly")
	}

	if total, _, _, _, _ := shadowWarmupPQ.Depth(); total != 0 {
		t.Fatalf("expected empty warmup PQ after shutdown, got total=%d", total)
	}
	if _, loaded := shadowWarmupFlight.Load("k-1"); loaded {
		t.Fatal("expected active flight key k-1 cleared after shutdown")
	}
	if _, loaded := shadowWarmupFlight.Load("k-2"); loaded {
		t.Fatal("expected drained flight key k-2 cleared after shutdown")
	}

	// Ensure warmup pool can restart cleanly in subsequent runs after shutdown.
	allowComplete.Store(true)
	restarted := enqueueShadowWarmupWithOptions("openai", "system", strings.Repeat("Post-shutdown item to verify worker restart. ", 3), prof, &cfg, dialect, nil, nil, "k-3", false)
	if restarted != warmupEnqueued {
		t.Fatalf("expected enqueue after shutdown to succeed, got %v", restarted)
	}
	drainShadowWarmup(3 * time.Second)
	shutdownShadowWarmup()
}
