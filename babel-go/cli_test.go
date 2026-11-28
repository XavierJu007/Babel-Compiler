package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCLIStrategyLocalAndJSONOutput(t *testing.T) {
	isolateDomainIntegration(t)

	prettyJSON := "{\n  \"service\": \"refund-engine\",\n  \"max_amount\": 500,\n  \"strict\": true,\n  \"rules\": [\n    \"never_delete_ledger\",\n    \"require_audit_id\"\n  ]\n}"
	jsonFile := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(jsonFile, []byte(prettyJSON), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-f", jsonFile,
		"-strategy", "local",
		"-token-encoding", "o200k_base",
		"-json",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI exit=%d, stderr=%s, stdout=%s", code, stderr.String(), stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr under -json, got %q", stderr.String())
	}
	var resp CompileResp
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout.String())
	}
	if resp.Strategy != "local_fast" {
		t.Fatalf("strategy=%q; want local_fast", resp.Strategy)
	}
	if resp.Validation.Status != "passed" || resp.Validation.Method != "local_fast" {
		t.Fatalf("unexpected validation: %+v", resp.Validation)
	}
	if resp.Stats.CompiledTokens >= resp.Stats.OriginalTokens {
		t.Fatalf("expected token reduction, got %d -> %d", resp.Stats.OriginalTokens, resp.Stats.CompiledTokens)
	}
	if !json.Valid([]byte(resp.Compiled)) {
		t.Fatalf("expected valid compiled JSON, got %q", resp.Compiled)
	}

	verboseMD := strings.Join([]string{
		"<!-- decorative comment -->",
		"",
		"# Title   #",
		"",
		"Please note that   refund requests >= 500 CNY require `audit_id`.",
		"",
		"---",
		"",
		"In order to preserve   traceability, keep   `X-Request-ID`   intact.",
	}, "\n")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-strategy", "local",
		"-token-encoding", "o200k_base",
		"-json",
	}, strings.NewReader(verboseMD), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("stdin local compile exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr under -json, got %q", stderr.String())
	}
	var mdResp CompileResp
	if err := json.Unmarshal(stdout.Bytes(), &mdResp); err != nil {
		t.Fatalf("invalid markdown JSON output: %v", err)
	}
	if mdResp.Strategy != "local_fast" || mdResp.Stats.CompiledTokens >= mdResp.Stats.OriginalTokens {
		t.Fatalf("expected local_fast reduction on markdown, got strategy=%q %d->%d", mdResp.Strategy, mdResp.Stats.OriginalTokens, mdResp.Stats.CompiledTokens)
	}
}

func TestCLIStrategyAutoShortPassthroughAndInvalidStrategy(t *testing.T) {
	isolateDomainIntegration(t)

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		http.Error(w, "unexpected LLM call", http.StatusInternalServerError)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	shortPrompt := "禁止删除线上订单，金额 >= 500 元必须由财务复核。"
	code := runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "test-key",
		"-model", "deepseek-flash",
		"-strategy", "auto",
		"-token-encoding", "o200k_base",
		shortPrompt,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("auto short prompt exit=%d stderr=%s", code, stderr.String())
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls on short auto prompt, got %d", llmCalls.Load())
	}
	if strings.TrimSpace(stdout.String()) != shortPrompt {
		t.Fatalf("compiled=%q; want %q", stdout.String(), shortPrompt)
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "passthrough") || !strings.Contains(errOut, "ms]") {
		t.Fatalf("expected strategy & elapsed ms in stderr summary, got %q", errOut)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "test-key",
		"-model", "deepseek-flash",
		"-strategy", "bogus",
		"测试非法策略是否在调用模型前直接报错拦截。",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on bogus strategy, got %d", code)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls on invalid strategy, got %d", llmCalls.Load())
	}
	if !strings.Contains(stderr.String(), "未知编译策略") {
		t.Fatalf("expected unknown strategy error, got %q", stderr.String())
	}
}

func TestCLIProbeDeepSeekNoThinkingAndJSON(t *testing.T) {
	isolateDomainIntegration(t)

	const secretKey = "secret-probe-key-12345"
	var mu sync.Mutex
	var capturedBody map[string]any
	var returnCode int32 = http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		capturedBody = body
		mu.Unlock()

		code := int(atomic.LoadInt32(&returnCode))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code != http.StatusOK {
			_, _ = io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"model":"deepseek-v4.1-flash","choices":[{"finish_reason":"stop","message":{"content":"pong"}}]}`)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-probe", "-json",
		"-base-url", srv.URL + "/v1/chat/completions",
		"-api-key", secretKey,
		"-model", "deepseek-v4.1-flash",
		"-disable-thinking",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("probe exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if strings.Contains(stdout.String(), secretKey) || strings.Contains(stderr.String(), secretKey) {
		t.Fatal("probe output leaked API key")
	}

	var res ProbeResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid probe JSON: %v\n%s", err, stdout.String())
	}
	if !res.OK || res.ProviderModel != "deepseek-v4.1-flash" {
		t.Fatalf("unexpected probe result: %+v", res)
	}

	mu.Lock()
	thinking, _ := capturedBody["thinking"].(map[string]any)
	_, hasReasoningEffort := capturedBody["reasoning_effort"]
	_, hasEnableThinking := capturedBody["enable_thinking"]
	_, hasChatTemplateKwargs := capturedBody["chat_template_kwargs"]
	mu.Unlock()
	if thinking == nil || thinking["type"] != "disabled" {
		t.Fatalf("expected thinking.type=disabled for deepseek model, got %+v", capturedBody["thinking"])
	}
	if hasReasoningEffort || hasEnableThinking || hasChatTemplateKwargs {
		t.Fatalf("unexpected non-deepseek thinking fields on deepseek target: %+v", capturedBody)
	}

	atomic.StoreInt32(&returnCode, http.StatusUnauthorized)
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-probe", "-json",
		"-base-url", srv.URL + "/v1/chat/completions",
		"-api-key", secretKey,
		"-model", "deepseek-v4.1-flash",
		"-disable-thinking",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on 401 probe failure, got %d", code)
	}
	var failRes ProbeResult
	if err := json.Unmarshal(stdout.Bytes(), &failRes); err != nil {
		t.Fatalf("invalid failed probe JSON: %v", err)
	}
	if failRes.OK || failRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unexpected 401 probe result: %+v", failRes)
	}
	if strings.Contains(stdout.String(), secretKey) || strings.Contains(stderr.String(), secretKey) {
		t.Fatal("failed probe output leaked API key")
	}
}

func TestCLIValidateCandidateFileAndJSON(t *testing.T) {
	isolateDomainIntegration(t)

	var auditCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			auditCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		http.Error(w, "unexpected generation call during validation", http.StatusTeapot)
	}))
	defer srv.Close()

	dir := t.TempDir()
	sourceText := "每小时请求次数不得超过 100 次，否则返回状态码 429 并记录 X-Request-ID。"
	badCandidateFile := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(badCandidateFile, []byte("每小时请求>=100次返回429"), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-validate-candidate", badCandidateFile,
		"-base-url", srv.URL,
		"-api-key", "val-key",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-json",
		sourceText,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 for locally rejected candidate, got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if auditCalls.Load() != 0 {
		t.Fatalf("expected 0 remote audit calls on deterministic numeric failure, got %d", auditCalls.Load())
	}
	var badOut struct {
		Validation ValidationResult `json:"validation"`
		ElapsedMs  int64            `json:"elapsed_ms"`
		Stats      struct {
			OriginalTokens int `json:"original_tokens"`
			CompiledTokens int `json:"compiled_tokens"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &badOut); err != nil {
		t.Fatalf("invalid validation JSON: %v\n%s", err, stdout.String())
	}
	if badOut.Validation.Status != "failed" || badOut.Validation.Method != "local_checks" {
		t.Fatalf("expected local_checks failure, got %+v", badOut.Validation)
	}

	goodCandidateFile := filepath.Join(dir, "good.txt")
	if err := os.WriteFile(goodCandidateFile, []byte("每h请求<=100次; 否则返回429∧记X-Request-ID"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-validate-candidate", goodCandidateFile,
		"-base-url", srv.URL,
		"-api-key", "val-key",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-json",
		sourceText,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0 for passing candidate, got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if auditCalls.Load() != 1 {
		t.Fatalf("expected 1 remote compare call, got %d", auditCalls.Load())
	}
	var goodOut struct {
		Validation ValidationResult `json:"validation"`
		Stats      struct {
			OriginalTokens int `json:"original_tokens"`
			CompiledTokens int `json:"compiled_tokens"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &goodOut); err != nil {
		t.Fatalf("invalid good validation JSON: %v", err)
	}
	if goodOut.Validation.Status != "passed" || goodOut.Stats.CompiledTokens >= goodOut.Stats.OriginalTokens || goodOut.Stats.CompiledTokens == 0 {
		t.Fatalf("unexpected passing validation payload: %+v", goodOut)
	}
}

func TestCLISaveConfigNewFieldsAndPerRunOverrides(t *testing.T) {
	isolateDomainIntegration(t)

	seed := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "k-def", BaseURL: "https://api.example.invalid/v1", Model: "m-def"},
			"auditor": {Name: "auditor", APIKey: "k-aud", BaseURL: "https://audit.example.invalid/v1", Model: "m-aud"},
			"other":   {Name: "other", APIKey: "k-oth", BaseURL: "https://other.example.invalid/v1", Model: "m-oth"},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-profile", "default",
		"-disable-thinking",
		"-reasoning-effort", "none",
		"-audit-profile", "auditor",
		"-upstream-url", "https://upstream.example.invalid/v1/chat/completions",
		"-save-config",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("save-config exit=%d stderr=%s", code, stderr.String())
	}
	saved := loadConfig()
	if !saved.Profiles["default"].DisableThinking ||
		saved.Profiles["default"].ReasoningEffort != "none" ||
		saved.Profiles["default"].AuditProfile != "auditor" ||
		saved.Profiles["default"].UpstreamURL != "https://upstream.example.invalid/v1/chat/completions" {
		t.Fatalf("saved profile missing updated fields: %+v", saved.Profiles["default"])
	}
	if saved.Profiles["other"] != seed.Profiles["other"] {
		t.Fatalf("unrelated profile mutated: got %+v want %+v", saved.Profiles["other"], seed.Profiles["other"])
	}

	// Missing audit profile must fail without modifying saved config.
	beforeBytes, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "default",
		"-audit-profile", "non-existent-auditor",
		"-save-config",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "校验配置方案不存在") {
		t.Fatalf("expected missing audit profile failure, code=%d stderr=%s", code, stderr.String())
	}
	afterBytes, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("failed save-config modified config file")
	}

	// Verify one-shot -disable-thinking override works without mutating disk config.
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		writeModelContent(w, "状态=活跃 ⇒ 允许同步")
	}))
	defer srv.Close()

	// Point plain profile with DisableThinking=false at local server.
	plainCfg := Config{
		ActiveProfile: "plain",
		Profiles: map[string]Profile{
			"plain": {Name: "plain", APIKey: "k-plain", BaseURL: srv.URL, Model: "deepseek-flash", DisableThinking: false},
		},
	}
	if err := writeConfigFile(plainCfg); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "plain",
		"-disable-thinking",
		"-no-cache",
		"当状态为活跃时允许同步数据。",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compile with one-shot disable-thinking failed: code=%d stderr=%s", code, stderr.String())
	}
	mu.Lock()
	if len(bodies) != 1 {
		t.Fatalf("expected 1 compile request, got %d", len(bodies))
	}
	thinking, _ := bodies[0]["thinking"].(map[string]any)
	mu.Unlock()
	if thinking == nil || thinking["type"] != "disabled" {
		t.Fatalf("expected one-shot -disable-thinking override to inject thinking.type=disabled, got %+v", bodies[0])
	}
	if loadConfig().Profiles["plain"].DisableThinking {
		t.Fatal("one-shot override mutated saved profile on disk")
	}
}

func TestCLICompileParallelChunksAndLatencySummary(t *testing.T) {
	isolateDomainIntegration(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		content := body.Messages[len(body.Messages)-1].Content
		switch {
		case strings.Contains(content, "Sec1"):
			writeModelContent(w, "Sec1\n└ key=A ⇒ check>10")
		case strings.Contains(content, "Sec2"):
			writeModelContent(w, "Sec2\n└ key=B ⇒ limit<=20")
		default:
			writeModelContent(w, "Root\n├ key=A ⇒ check>10\n└ key=B ⇒ limit<=20")
		}
	}))
	defer srv.Close()

	multiSection := strings.Join([]string{
		"## Sec1\n" + strings.Repeat("详细规则说明与参数约束上下文，", 36) + "\n校验条件 check > 10。",
		"",
		"## Sec2\n" + strings.Repeat("后续执行流程与配额控制说明，", 36) + "\n校验条件 limit <= 20。",
	}, "\n")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "chunk-key",
		"-model", "deepseek-flash",
		"-strategy", "deep",
		"-parallel-chunks",
		"-token-encoding", "o200k_base",
		multiSection,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("parallel compile exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	errOut := stderr.String()
	if !strings.Contains(errOut, "llm_parallel") || !strings.Contains(errOut, "ms]") {
		t.Fatalf("expected llm_parallel and elapsed ms in stderr summary, got %q", errOut)
	}
	if !strings.Contains(stdout.String(), "Sec1") || !strings.Contains(stdout.String(), "Sec2") {
		t.Fatalf("unexpected compiled output: %q", stdout.String())
	}
}
