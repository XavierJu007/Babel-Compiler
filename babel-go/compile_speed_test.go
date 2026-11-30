package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 默认请求体必须与改造前一致：只有显式开启时才注入思考控制字段。
func TestCallLLMInjectsThinkingControlsOnlyWhenConfigured(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		writeModelContent(w, "ok")
	}))
	defer server.Close()

	defaultProfile := Profile{Name: "plain", APIKey: "k", BaseURL: server.URL, Model: "m"}
	if _, err := callLLMContext(context.Background(), defaultProfile, "sys", "user", 0); err != nil {
		t.Fatal(err)
	}
	tuned := defaultProfile
	tuned.DisableThinking = true
	tuned.ReasoningEffort = "low"
	if _, err := callLLMContext(context.Background(), tuned, "sys", "user", 0); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(bodies))
	}
	for _, forbidden := range []string{"reasoning_effort", "enable_thinking", "chat_template_kwargs", "max_tokens"} {
		if _, exists := bodies[0][forbidden]; exists {
			t.Fatalf("default request injected %q: %+v", forbidden, bodies[0])
		}
	}
	if got := bodies[1]["reasoning_effort"]; got != "low" {
		t.Errorf("reasoning_effort=%v; want low", got)
	}
	if got, _ := bodies[1]["enable_thinking"].(bool); got {
		t.Errorf("enable_thinking=%v; want false", bodies[1]["enable_thinking"])
	}
	kwargs, _ := bodies[1]["chat_template_kwargs"].(map[string]any)
	if enabled, _ := kwargs["enable_thinking"].(bool); enabled {
		t.Errorf("chat_template_kwargs=%v; want enable_thinking=false", kwargs)
	}
	for _, unsupported := range []string{"high", "medium", "bogus"} {
		if err := validateReasoningEffort(unsupported); err == nil {
			t.Errorf("validateReasoningEffort(%q) accepted an unsupported value", unsupported)
		}
	}
}

// 生成打向编译端点，compare 校验打向独立校验端点并限制 max_tokens；
// 被引用的校验方案不允许删除。
func TestAuditProfileSeparatesValidationFromCompilerAndBlocksDelete(t *testing.T) {
	isolateCompilerState(t)

	var genCalls, auditCalls atomic.Int32
	var auditBody map[string]any
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		genCalls.Add(1)
		writeModelContent(w, "状态=待审 ⇒ 主管批准")
	}))
	defer compiler.Close()
	auditor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		auditCalls.Add(1)
		auditBody = body
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer auditor.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen-model", AuditProfile: "auditor"},
		"auditor":  {Name: "auditor", APIKey: "audit-key", BaseURL: auditor.URL, Model: "audit-model"},
	}}); err != nil {
		t.Fatal(err)
	}

	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:    "compiler",
		Text:       "订单处于待审核状态时，必须由主管批准后才能继续处理。",
		StrictGate: true,
	})
	if err != nil {
		t.Fatalf("compile failed: %v (compiled=%q)", err, out.Compiled)
	}
	if genCalls.Load() != 1 {
		t.Errorf("generation calls=%d; want 1", genCalls.Load())
	}
	if auditCalls.Load() != 1 {
		t.Fatalf("audit calls=%d; want 1 on the dedicated audit endpoint", auditCalls.Load())
	}
	if got := auditBody["model"]; got != "audit-model" {
		t.Errorf("audit model=%v; want audit-model", got)
	}
	if got, _ := auditBody["max_tokens"].(float64); got != 2048 {
		t.Errorf("audit max_tokens=%v; want 2048", auditBody["max_tokens"])
	}

	// 被引用的校验方案不可删除，且错误信息要指出是「校验方案」引用。
	payload, _ := json.Marshal(map[string]string{"action": "delete", "profile_name": "auditor"})
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(payload)))
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "校验方案") {
		t.Fatalf("delete guard failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// 候选不比原文短时，代理直接保留原文，不再调用校验端点。
func TestProxyEarlySkipsAuditWhenCandidateNotShorter(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	source := "请审阅这段操作说明并概括其中的审批要求与例外条件，确保下游模型能够正确执行。"
	longer := "请审阅这段操作说明并概括其中的审批要求与例外条件，确保下游模型能够正确执行，同时保留所有细节与原始表述以便逐字复核。"
	var auditCalls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			http.Error(w, "audit must not run", http.StatusTeapot)
			return
		}
		writeModelContent(w, longer)
	}))
	defer compiler.Close()
	auditor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auditCalls.Add(1)
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer auditor.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: compiler.URL, Model: "gen", AuditProfile: "auditor"},
		"auditor":  {Name: "auditor", APIKey: "audit-key", BaseURL: auditor.URL, Model: "audit"},
	}}); err != nil {
		t.Fatal(err)
	}

	cfg := loadConfig()
	profile := getActiveProfile(cfg, "compiler")
	out, logID, before, after := translateMessageBlock("openai", "user", source, profile, getDialect(defaultDialectName), nil, nil)
	if out != source || before != after {
		t.Fatalf("non-shorter candidate was adopted: out=%q before=%d after=%d", out, before, after)
	}
	if auditCalls.Load() != 0 {
		t.Fatalf("audit ran %d times even though the candidate was not shorter", auditCalls.Load())
	}
	logsMutex.RLock()
	var entry ProxyLog
	for _, candidate := range proxyLogs {
		if candidate.ID == logID {
			entry = candidate
			break
		}
	}
	logsMutex.RUnlock()
	if entry.Decision != "kept_original" || !strings.Contains(entry.Reason, "候选未减少") {
		t.Fatalf("unexpected fallback log: %+v", entry)
	}
}

func TestDeepSeekThinkingControlsAndProbeForwarding(t *testing.T) {
	isolateCompilerState(t)

	// 1) Official DeepSeek endpoint uses thinking:{"type":"disabled"} exclusively without mixing reasoning_effort.
	dsBody := map[string]any{}
	applyThinkingControls(dsBody, Profile{
		BaseURL:         "https://api.deepseek.com/chat/completions",
		Model:           "deepseek-flash",
		DisableThinking: true,
		ReasoningEffort: "low",
	})
	if len(dsBody) != 1 {
		t.Fatalf("expected only thinking field for official DeepSeek no-thinking, got %+v", dsBody)
	}
	thinkingObj, ok := dsBody["thinking"].(map[string]any)
	if !ok || thinkingObj["type"] != "disabled" {
		t.Fatalf("unexpected official DeepSeek thinking payload: %+v", dsBody)
	}

	// reasoning_effort="none" on official DeepSeek endpoint also maps cleanly to thinking.type=disabled.
	dsNone := map[string]any{}
	applyThinkingControls(dsNone, Profile{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-v4.1-flash", ReasoningEffort: "none"})
	if len(dsNone) != 1 || dsNone["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("expected reasoning_effort=none on official DeepSeek host to emit thinking.type=disabled: %+v", dsNone)
	}

	// Non-none effort on official DeepSeek endpoint without disable_thinking keeps reasoning_effort only.
	dsLow := map[string]any{}
	applyThinkingControls(dsLow, Profile{BaseURL: "https://api.deepseek.com/chat/completions", Model: "deepseek-flash", ReasoningEffort: "low"})
	if dsLow["reasoning_effort"] != "low" || dsLow["thinking"] != nil {
		t.Fatalf("expected reasoning_effort=low only on official DeepSeek host: %+v", dsLow)
	}

	// Third-party/local gateway serving DeepSeek includes reasoning_effort="none" + thinking.type="disabled",
	// and omits enable_thinking / chat_template_kwargs so strict DeepSeek upstreams do not HTTP 400.
	gwBody := map[string]any{}
	applyThinkingControls(gwBody, Profile{BaseURL: "http://127.0.0.1:18080/v1/chat/completions", Model: "auto-deepseek-v4-1-flash", DisableThinking: true})
	if gwBody["reasoning_effort"] != "none" ||
		gwBody["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("expected reasoning_effort=none and thinking.type=disabled for DeepSeek gateway: %+v", gwBody)
	}
	if _, hasEnable := gwBody["enable_thinking"]; hasEnable {
		t.Fatalf("did not expect enable_thinking on DeepSeek gateway model: %+v", gwBody)
	}
	if _, hasKwargs := gwBody["chat_template_kwargs"]; hasKwargs {
		t.Fatalf("did not expect chat_template_kwargs on DeepSeek gateway model: %+v", gwBody)
	}

	// Generic endpoint with DisableThinking=true and empty ReasoningEffort includes reasoning_effort=none & thinking.type=disabled.
	genericBody := map[string]any{}
	applyThinkingControls(genericBody, Profile{BaseURL: "https://gateway.example/v1/chat/completions", Model: "qwen3-flash", DisableThinking: true})
	if genericBody["reasoning_effort"] != "none" || genericBody["enable_thinking"] != false || genericBody["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("expected generic disable_thinking flags: %+v", genericBody)
	}

	// 2) BABEL_DISABLE_THINKING env var propagates into defaultProfile and configEnvFingerprint.
	beforeFP := configEnvFingerprint()
	t.Setenv("BABEL_DISABLE_THINKING", "true")
	afterFP := configEnvFingerprint()
	if beforeFP == afterFP {
		t.Fatalf("configEnvFingerprint did not include BABEL_DISABLE_THINKING")
	}
	if def := defaultProfile(); !def.DisableThinking {
		t.Fatalf("expected defaultProfile().DisableThinking=true when BABEL_DISABLE_THINKING=true")
	}

	// 3) /api/config/test forwards disable_thinking and reasoning_effort and rejects invalid effort.
	var probeBody map[string]any
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &probeBody)
		writeModelContent(w, "pong")
	}))
	defer probeSrv.Close()

	mux := newServerMux()
	reqPayload, _ := json.Marshal(map[string]any{
		"profile_name":     "ds-probe",
		"api_key":          "sk-test-key",
		"base_url":         probeSrv.URL,
		"model":            "deepseek-flash",
		"disable_thinking": true,
		"reasoning_effort": "none",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/config/test", strings.NewReader(string(reqPayload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var probeRes ProbeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &probeRes); err != nil || !probeRes.OK {
		t.Fatalf("probe failed: res=%+v err=%v", probeRes, err)
	}
	if tk, _ := probeBody["thinking"].(map[string]any); tk["type"] != "disabled" {
		t.Fatalf("probe did not forward DeepSeek thinking.type=disabled: %+v", probeBody)
	}
	if probeBody["reasoning_effort"] != "none" {
		t.Fatalf("probe to loopback gateway did not forward reasoning_effort=none: %+v", probeBody)
	}

	badPayload, _ := json.Marshal(map[string]any{
		"profile_name":     "ds-probe",
		"api_key":          "sk-test-key",
		"base_url":         probeSrv.URL,
		"model":            "deepseek-flash",
		"reasoning_effort": "bogus",
	})
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/api/config/test", strings.NewReader(string(badPayload)))
	badReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(badRec, badReq)
	var badRes ProbeResult
	_ = json.Unmarshal(badRec.Body.Bytes(), &badRes)
	if badRes.OK || !strings.Contains(badRes.Detail, "reasoning_effort") {
		t.Fatalf("expected invalid reasoning_effort probe rejection, got %+v", badRes)
	}
}

func TestCompilerPromptsProtectFrontmatterFencesAndCamelCaseTechNames(t *testing.T) {
	for _, want := range []string{"YAML frontmatter", "```...```", "TypeScript", "timeout <= 3s"} {
		if !strings.Contains(composedCompilerPrompt, want) {
			t.Errorf("composedCompilerPrompt missing %q", want)
		}
		if !strings.Contains(composedEnglishCompilerPrompt, want) {
			t.Errorf("composedEnglishCompilerPrompt missing %q", want)
		}
	}
	if !strings.Contains(composedEnglishCompilerPrompt, "short whole words") {
		t.Errorf("composedEnglishCompilerPrompt missing whole-word BPE guidance")
	}
}

func TestParallelChunkWorkersRunUpToSixConcurrent(t *testing.T) {
	isolateCompilerState(t)

	var inFlight, maxInFlight, totalCalls atomic.Int32
	fourEntered := make(chan struct{})
	var closeOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		totalCalls.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 4 {
			closeOnce.Do(func() { close(fourEntered) })
		}
		defer inFlight.Add(-1)
		select {
		case <-fourEntered:
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		writeModelContent(w, "├段:约束保持;禁越界操作")
	}))
	defer srv.Close()

	// Five ~900-rune Chinese paragraphs (>= softTarget 750) -> 5 chunks -> should fan out > 3 workers concurrently.
	sec := strings.Repeat("核心链路写入请求必须校验幂等键与递增锁令牌，禁止未批越权放款并留存完整审计凭证。", 22)
	longDoc := strings.Join([]string{sec + "\n", sec + "\n", sec + "\n", sec + "\n", sec}, "\n")
	p := Profile{Name: "p6", BaseURL: srv.URL, APIKey: "k", Model: "m", TokenEncoding: "o200k_base"}
	res, err := doCompileContext(context.Background(), CompileReq{
		APIKey:         p.APIKey,
		BaseURL:        p.BaseURL,
		Model:          p.Model,
		TokenEncoding:  p.TokenEncoding,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     false,
		NoCache:        true,
		Text:           longDoc,
	})
	if err != nil {
		t.Fatalf("doCompileContext parallel 5 chunks failed: %v", err)
	}
	if totalCalls.Load() < 5 {
		t.Fatalf("expected >= 5 chunk calls, got %d", totalCalls.Load())
	}
	if peak := maxInFlight.Load(); peak < 4 || peak > parallelChunkWorkers {
		t.Fatalf("expected peak concurrent chunk workers between 4 and %d, got %d (compiled=%q)", parallelChunkWorkers, peak, res.Compiled)
	}
}
