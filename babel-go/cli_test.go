package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
	effort := capturedBody["reasoning_effort"]
	_, hasEnableThinking := capturedBody["enable_thinking"]
	_, hasKwargs := capturedBody["chat_template_kwargs"]
	mu.Unlock()
	if thinking == nil || thinking["type"] != "disabled" || effort != "none" ||
		hasEnableThinking || hasKwargs {
		t.Fatalf("expected reasoning_effort=none + thinking=disabled without enable_thinking for DeepSeek gateway model, got %+v", capturedBody)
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
		"-strategy", "deep",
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

func TestCLIDefaultAutoStrategyAndOutputFile(t *testing.T) {
	isolateDomainIntegration(t)

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":false,"missing":["缺少阈值500与24h"]}`)
			return
		}
		// Candidate intentionally drops numeric threshold so deterministic or audit gate rejects.
		writeModelContent(w, "必须先经过审批流程，且任何情况下都不能删除线上交易记录，违者须升级处理。")
	}))
	defer srv.Close()

	dir := t.TempDir()
	shortOut := filepath.Join(dir, "nested", "short.babel.txt")
	shortPrompt := "禁止删除线上账务流水，单笔 >= 500 元须双签审批。"
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "k",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-o", shortOut,
		shortPrompt,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("default auto short exit=%d stderr=%s", code, stderr.String())
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls under default auto strategy on short prompt, got %d", llmCalls.Load())
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "已写入") {
		t.Fatalf("expected empty stdout and write confirmation on stderr, stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	rawShort, err := os.ReadFile(shortOut)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(rawShort, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("output file contains UTF-8 BOM")
	}
	if string(rawShort) != shortPrompt {
		t.Fatalf("output file=%q; want %q", string(rawShort), shortPrompt)
	}

	jsonIn := filepath.Join(dir, "pretty.json")
	jsonOut := filepath.Join(dir, "min.json")
	if err := os.WriteFile(jsonIn, []byte("{\n  \"service\": \"babel\",\n  \"ok\": true,\n  \"limit\": 120\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "k",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-f", jsonIn,
		"-o", jsonOut,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("default auto JSON exit=%d stderr=%s", code, stderr.String())
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls on JSON payload, got %d", llmCalls.Load())
	}
	rawJSON, err := os.ReadFile(jsonOut)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(rawJSON) || strings.Contains(string(rawJSON), "\n  ") {
		t.Fatalf("expected minified valid JSON in -o file, got %q", string(rawJSON))
	}

	// Gate failure must keep existing -o file completely untouched and surface diagnostics on stderr.
	failOut := filepath.Join(dir, "gate-fail.txt")
	if err := os.WriteFile(failOut, []byte("ORIGINAL_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	longPrompt := strings.Repeat("生产环境部署变更前必须在预发环境完成全量回归测试并保留灰度记录，", 4) +
		"任何情况下必须先经过金额 >= 500 元的审批流程，且不得删除线上交易记录，违者须在 24 小时内升级处理。"
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "k",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-gate",
		"-no-cache",
		"-o", failOut,
		longPrompt,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on strict gate failure, got %d", code)
	}
	afterFail, _ := os.ReadFile(failOut)
	if string(afterFail) != "ORIGINAL_SENTINEL" {
		t.Fatalf("gate failure overwrote -o sentinel: %q", string(afterFail))
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "计量") || !strings.Contains(stderr.String(), "门禁") {
		t.Fatalf("expected empty stdout and gate/metrics diagnostics on stderr, stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestCLIListProfilesClearCacheAndProxyStatus(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const secretAlpha = "sk-secret-alpha-should-never-appear-999"
	const secretBeta = "sk-secret-beta-should-never-appear-888"
	seed := Config{
		ActiveProfile: "alpha",
		Profiles: map[string]Profile{
			"alpha": {
				Name:            "alpha",
				APIKey:          secretAlpha,
				BaseURL:         "https://alpha.example.invalid/v1/chat/completions",
				UpstreamURL:     "https://upstream.example.invalid/v1",
				Model:           "deepseek-flash",
				TokenEncoding:   "o200k_base",
				DisableThinking: true,
				ReasoningEffort: "none",
			},
			"beta": {
				Name:   "beta",
				APIKey: secretBeta,
				BaseURL: "https://beta.example.invalid/v1",
				Model:  "gpt-4o-mini",
			},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}
	cfgBefore, _ := os.ReadFile(configPath())

	// 1) -list-profiles human & JSON (never leaks plaintext secret).
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"-list-profiles"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-list-profiles exit=%d stderr=%s", code, stderr.String())
	}
	outText := stdout.String()
	if strings.Contains(outText, secretAlpha) || strings.Contains(outText, secretBeta) {
		t.Fatal("-list-profiles leaked plaintext API key")
	}
	if !strings.Contains(outText, "* alpha") || !strings.Contains(outText, "beta") || !strings.Contains(outText, "deepseek-flash") {
		t.Fatalf("unexpected -list-profiles output:\n%s", outText)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-list-profiles", "-json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-list-profiles -json exit=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), secretAlpha) || strings.Contains(stdout.String(), secretBeta) {
		t.Fatal("-list-profiles -json leaked plaintext API key")
	}
	var profPayload struct {
		ActiveProfile string           `json:"active_profile"`
		Profiles      []cliProfileInfo `json:"profiles"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &profPayload); err != nil {
		t.Fatal(err)
	}
	if profPayload.ActiveProfile != "alpha" || len(profPayload.Profiles) != 2 || profPayload.Profiles[0].Name != "alpha" || !profPayload.Profiles[0].Active {
		t.Fatalf("unexpected -list-profiles JSON payload: %+v", profPayload)
	}

	// 2) -clear-cache clears disk & runtime caches without touching babel.config.json.
	validationCache.Put(validationCacheKey{SourceSHA256: "a", CandidateSHA256: "b"}, newValidation("passed", "compare"), 5*time.Minute)
	negativeCache.Put("neg", 5*time.Minute)
	cacheMutex.Lock()
	diskCache["cli-cache-entry"] = CacheEntry{Compiled: "ok", Model: "deepseek-flash", LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	saveDiskCache()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-clear-cache", "-json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-clear-cache exit=%d stderr=%s", code, stderr.String())
	}
	var clrPayload struct {
		Status         string `json:"status"`
		ClearedEntries int    `json:"cleared_entries"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &clrPayload); err != nil || clrPayload.Status != "ok" || clrPayload.ClearedEntries != 1 {
		t.Fatalf("unexpected -clear-cache payload: err=%v out=%s", err, stdout.String())
	}
	cfgAfter, _ := os.ReadFile(configPath())
	if !bytes.Equal(cfgBefore, cfgAfter) {
		t.Fatal("-clear-cache modified babel.config.json")
	}

	// 3) -proxy-status live, offline, and remote rejection.
	srv := httptest.NewServer(newServerMux())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", addr}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-proxy-status exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "[OK]") || !strings.Contains(stdout.String(), "alpha") || strings.Contains(stdout.String(), secretAlpha) {
		t.Fatalf("unexpected -proxy-status human output:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", addr, "-json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("-proxy-status -json exit=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), secretAlpha) {
		t.Fatal("-proxy-status -json leaked API key")
	}
	var hzMap map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &hzMap); err != nil || hzMap["status"] != "ok" {
		t.Fatalf("unexpected -proxy-status JSON: err=%v out=%s", err, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", "127.0.0.1:1"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "OFFLINE") {
		t.Fatalf("expected offline error exit 1, code=%d stderr=%s", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", "8.8.8.8:8080"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "仅允许") {
		t.Fatalf("expected remote host rejection, code=%d stderr=%s", code, stderr.String())
	}
}

func TestCLIStrictGateRecoversFromStaleFailedCache(t *testing.T) {
	isolateDomainIntegration(t)

	var generations atomic.Int32
	var audits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			audits.Add(1)
			if strings.Contains(body.Messages[1].Content, "BAD_STALE_DRAFT") {
				writeModelContent(w, `{"pass":false,"missing":["stale draft invalid"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		generations.Add(1)
		writeModelContent(w, "GOOD_HEALED_DRAFT <= 500")
	}))
	defer srv.Close()

	source := "Every refund request exceeding threshold must preserve limit <= 500 CNY explicitly."
	seedReq := CompileReq{
		Text:          source,
		Strategy:      "deep",
		APIKey:        "test-key",
		BaseURL:       srv.URL,
		Model:         "deepseek-flash",
		TokenEncoding: "o200k_base",
	}
	dialect, err := composeDialect("", nil, source)
	if err != nil {
		t.Fatal(err)
	}
	prof, err := resolveCompileProfile(loadConfig(), seedReq)
	if err != nil {
		t.Fatal(err)
	}
	cacheKey := makeCacheKey(dialect, prof, source)
	cacheMutex.Lock()
	diskCache[cacheKey] = CacheEntry{
		Compiled:   "BAD_STALE_DRAFT <= 500",
		Model:      prof.Model,
		Mode:       dialect.Name,
		CreatedAt:  time.Now().Format(time.RFC3339),
		LastAccess: time.Now().Unix(),
	}
	cacheMutex.Unlock()
	saveDiskCache()

	// Run 1: stale cache fails -gate -> CLI auto-recovers via NoCache retry and heals diskCache.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "test-key",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-strategy", "deep",
		"-gate",
		source,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CLI stale cache recovery exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if strings.TrimSpace(stdout.String()) != "GOOD_HEALED_DRAFT <= 500" {
		t.Fatalf("stdout=%q; want GOOD_HEALED_DRAFT <= 500", stdout.String())
	}
	if !strings.Contains(stderr.String(), "跳过旧缓存重新编译") {
		t.Fatalf("expected stale cache recovery notice on stderr, got %q", stderr.String())
	}
	if generations.Load() != 1 || audits.Load() != 2 {
		t.Fatalf("expected generations=1 audits=2 on recovery, got gen=%d audit=%d", generations.Load(), audits.Load())
	}

	// Run 2: hits the healed diskCache without regenerating (generations stays 1, audits == 3, Cache: HIT).
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-base-url", srv.URL,
		"-api-key", "test-key",
		"-model", "deepseek-flash",
		"-token-encoding", "o200k_base",
		"-strategy", "deep",
		"-gate",
		source,
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CLI second run exit=%d stderr=%s", code, stderr.String())
	}
	if generations.Load() != 1 || audits.Load() != 3 {
		t.Fatalf("expected healed cache hit on second run (gen=1, audit=3), got gen=%d audit=%d", generations.Load(), audits.Load())
	}
	if !strings.Contains(stderr.String(), "[Cache: HIT]") {
		t.Fatalf("expected [Cache: HIT] on healed run, got %q", stderr.String())
	}
}

func TestCLISaveConfigRejectsUnsafeUpstreamURL(t *testing.T) {
	isolateDomainIntegration(t)

	seed := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "k-def", BaseURL: "https://api.example.invalid/v1", Model: "m-def", UpstreamURL: "https://safe.example.invalid/v1"},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}

	for _, badURL := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://remote.example.invalid/v1",
		"file:///etc/passwd",
	} {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-profile", "default",
			"-upstream-url", badURL,
			"-save-config",
		}, strings.NewReader(""), true, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("expected save-config to reject %q, got code=%d stderr=%s", badURL, code, stderr.String())
		}
	}
	after, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("rejected -upstream-url mutated config file")
	}

	// Partial save without -upstream-url preserves pre-existing UpstreamURL.
	legacyCfg := Config{
		ActiveProfile: "legacy",
		Profiles: map[string]Profile{
			"legacy": {Name: "legacy", APIKey: "k-leg", BaseURL: "https://api.example.invalid/v1", Model: "m-old", UpstreamURL: "http://consumer.invalid/v1"},
		},
	}
	if err := writeConfigFile(legacyCfg); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-profile", "legacy", "-model", "m-new", "-save-config"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("partial save without -upstream-url failed: code=%d stderr=%s", code, stderr.String())
	}
	if got := loadConfig().Profiles["legacy"]; got.Model != "m-new" || got.UpstreamURL != "http://consumer.invalid/v1" {
		t.Fatalf("partial save unexpected profile state: %+v", got)
	}
}

func TestCLIListProfilesSanitizesURLCredentials(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const (
		userSecret   = "userinfo-secret-999"
		baseKey      = "AIzaBaseSecretQuery111"
		upURLKey     = "tok-upstream-url-222"
		openAIKey    = "sk-openai-query-333"
		anthropicKey = "ant-query-444"
		geminiKey    = "AIzaGeminiQuery555"
	)
	seed := Config{
		ActiveProfile: "credprof",
		Profiles: map[string]Profile{
			"credprof": {
				Name:              "credprof",
				APIKey:            "env:BABEL_UNUSED_KEY",
				BaseURL:           "https://alice:" + userSecret + "@compiler.example.invalid/openai/v1?api-version=2024-02-01&key=" + baseKey,
				UpstreamURL:       "https://bob:" + userSecret + "@up.example.invalid/v1?token=" + upURLKey,
				UpstreamOpenAI:    "https://openai.example.invalid/v1?api_key=" + openAIKey,
				UpstreamAnthropic: "https://anthropic.example.invalid?x-api-key=" + anthropicKey,
				UpstreamGemini:    "https://generativelanguage.googleapis.com?key=" + geminiKey,
				Model:             "gpt-4o-mini",
			},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"-list-profiles"}, {"-list-profiles", "-json"}} {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("%v exit=%d stderr=%s", args, code, stderr.String())
		}
		out := stdout.String()
		for _, leaked := range []string{userSecret, baseKey, upURLKey, openAIKey, anthropicKey, geminiKey} {
			if strings.Contains(out, leaked) {
				t.Fatalf("%v leaked URL credential %q in output:\n%s", args, leaked, out)
			}
		}
		if !strings.Contains(out, "api-version=2024-02-01") {
			t.Fatalf("%v stripped benign query param api-version:\n%s", args, out)
		}
	}
}

func TestCLILanFlagIgnoresEnvServeAddrFallback(t *testing.T) {
	t.Setenv("BABEL_SERVE_ADDR", "127.0.0.1:8080")
	if got := resolveCLIServePreferredAddr("", false, true); got != "" {
		t.Fatalf("resolveCLIServePreferredAddr with -lan and BABEL_SERVE_ADDR = %q; want empty", got)
	}
	if got := resolveCLIServePreferredAddr("", false, false); got != "127.0.0.1:8080" {
		t.Fatalf("resolveCLIServePreferredAddr without -lan = %q; want 127.0.0.1:8080", got)
	}
	if got := resolveCLIServePreferredAddr("0.0.0.0:18080", true, true); got != "0.0.0.0:18080" {
		t.Fatalf("explicit -serve with -lan = %q; want 0.0.0.0:18080", got)
	}
}

func TestCLIFileInputsRejectSymlinksAndOversizedFiles(t *testing.T) {
	isolateDomainIntegration(t)

	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realFile, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "link.txt")
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Skipf("symlink unsupported in test environment: %v", err)
	}
	bigFile := filepath.Join(dir, "oversized.txt")
	if err := os.WriteFile(bigFile, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(bigFile, maxCLIGlobFileBytes+1); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"-f symlink", []string{"-f", linkFile, "-strategy", "local"}},
		{"-f oversized", []string{"-f", bigFile, "-strategy", "local"}},
		{"-validate-candidate symlink", []string{"-validate-candidate", linkFile, "original prompt text"}},
		{"-validate-candidate oversized", []string{"-validate-candidate", bigFile, "original prompt text"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %s, got 0 (stdout=%s stderr=%s)", tc.name, stdout.String(), stderr.String())
			}
		})
	}
}

func TestCLICompletionFlagParity(t *testing.T) {
	expectedFlags := []string{
		"-version", "-serve", "-lan", "-app", "-profile", "-domains", "-list-domains",
		"-list-profiles", "-clear-cache", "-proxy-status", "-v", "-gate", "-no-cache",
		"-q", "-f", "-o", "-glob", "-out-dir", "-diff", "-api-key", "-base-url", "-model",
		"-strategy", "-parallel-chunks", "-disable-thinking", "-reasoning-effort",
		"-token-encoding", "-encoding", "-validation-mode", "-reader-profile", "-audit-profile",
		"-fallback-profile", "-upstream-url", "-upstream-openai", "-upstream-anthropic",
		"-upstream-gemini", "-dry-run", "-compile-budget", "-timeout", "-async-warmup", "-local-fast",
		"-skip-cache-control", "-compress-developer", "-compress-tool-results",
		"-proxy-domains", "-tool-result-keep",
		"-compiler-input-price", "-compiler-output-price", "-consumer-input-price",
		"-cache-read-discount", "-json", "-probe",
		"-validate-candidate", "-save-config", "-completion",
		"-os", "-bin", "-home",
	}
	expectedSubcommands := []string{"wrap", "mcp", "service", "doctor", "analyze"}

	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		script, err := renderCLICompletion(shell)
		if err != nil {
			t.Fatalf("renderCLICompletion(%s): %v", shell, err)
		}
		for _, sub := range expectedSubcommands {
			if !strings.Contains(script, sub) {
				t.Fatalf("%s completion missing subcommand %q", shell, sub)
			}
		}
		for _, flagName := range expectedFlags {
			needle := flagName
			if shell == "fish" {
				needle = strings.TrimPrefix(flagName, "-")
			}
			if !strings.Contains(script, needle) {
				t.Fatalf("%s completion missing flag %q", shell, flagName)
			}
		}
	}

	if _, err := renderCLICompletion("tcsh"); err == nil {
		t.Fatalf("expected error for unsupported shell")
	}

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-h"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("runCLI(-h) exit=%d; want 0", code)
	}
	if !strings.Contains(stderr.String(), "bash | zsh | fish | powershell") {
		t.Fatalf("-completion usage missing fish in help output:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "local / local_fast") {
		t.Fatalf("-strategy usage missing local_fast in help output:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "babel mcp [-profile P] [-strategy auto|local|local_fast|deep]") {
		t.Fatalf("mcp usage line missing local_fast in help output:\n%s", stderr.String())
	}
}

func TestCLIProxyStatusExplicitLANIPAndRemoteLANRejection(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var trapHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()
	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)

	var remoteLAN string
	for _, candidate := range []string{"10.254.254.254", "172.31.254.254", "192.168.254.254", "100.127.254.254"} {
		if ip := net.ParseIP(candidate); ip != nil && !isLocalInterfaceNetIP(ip) {
			remoteLAN = candidate
			break
		}
	}
	if remoteLAN == "" {
		t.Fatal("could not find unused private IP")
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"-proxy-status", "-serve", remoteLAN + ":18080"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected -proxy-status -serve %s:18080 to fail with exit 1, got %d out=%s err=%s", remoteLAN, code, stdout.String(), stderr.String())
	}
	if trapHits.Load() != 0 {
		t.Fatalf("remote LAN -proxy-status unexpectedly hit HTTP_PROXY (%d hits)", trapHits.Load())
	}

	lanIPs := discoverLANIPv4s()
	if len(lanIPs) == 0 {
		t.Skip("no non-loopback local LAN interface IP available in this environment")
	}
	proxyAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: net.JoinHostPort(lanIPs[0], "0"),
		AutoOpen:      false,
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(%s:0): %v", lanIPs[0], err)
	}
	defer shutdown()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-proxy-status", "-serve", proxyAddr}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "[OK]") {
		t.Fatalf("-proxy-status -serve %s failed code=%d out=%s err=%s", proxyAddr, code, stdout.String(), stderr.String())
	}
	if trapHits.Load() != 0 {
		t.Fatalf("local LAN -proxy-status unexpectedly hit HTTP_PROXY (%d hits)", trapHits.Load())
	}
}
