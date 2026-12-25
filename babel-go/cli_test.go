package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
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
	if !reflect.DeepEqual(saved.Profiles["other"], seed.Profiles["other"]) {
		t.Fatalf("unrelated profile mutated: got %+v want %+v", saved.Profiles["other"], seed.Profiles["other"])
	}

	// Missing audit profile must fail without modifying saved config.
	beforeBytes, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	t.Setenv("BABEL_LANG", "zh")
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
	t.Setenv("BABEL_LANG", "zh")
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
				Name:    "beta",
				APIKey:  secretBeta,
				BaseURL: "https://beta.example.invalid/v1",
				Model:   "gpt-4o-mini",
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
	if !strings.Contains(stderr.String(), "跳过旧缓存重新编译") && !strings.Contains(stderr.String(), "bypassing cache and recompiling") {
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
		"--color", "--no-color", "--lang", "--config", "--update",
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
	expectedSubcommands := []string{
		"init", "serve", "status", "ledger", "stats", "upgrade", "update", "install", "uninstall",
		"daemon", "config", "cache", "wrap", "doctor", "analyze", "service",
		"mcp", "version", "help", "completion",
	}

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
				needle = strings.TrimLeft(flagName, "-")
			}
			if !strings.Contains(script, needle) {
				t.Fatalf("%s completion missing flag %q", shell, flagName)
			}
		}
		var stdout, stderr bytes.Buffer
		if code := runCLI([]string{"completion", shell}, strings.NewReader(""), false, &stdout, &stderr); code != 0 || stdout.String() != script {
			t.Fatalf("babel completion %s mismatch: code=%d err=%s", shell, code, stderr.String())
		}
	}

	if _, err := renderCLICompletion("tcsh"); err == nil {
		t.Fatalf("expected error for unsupported shell")
	}

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-h"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("runCLI(-h) exit=%d; want 0", code)
	}
	if !strings.Contains(stdout.String(), "bash | zsh | fish | powershell") {
		t.Fatalf("root help missing completion shells in stdout:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"help", "compile"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("babel help compile exit=%d; want 0", code)
	}
	if !strings.Contains(stdout.String(), "local / local_fast") {
		t.Fatalf("babel help compile missing local_fast:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"help", "mcp"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("babel help mcp exit=%d; want 0", code)
	}
	if !strings.Contains(stdout.String(), "babel mcp [-profile P] [-strategy auto|local|local_fast|deep]") {
		t.Fatalf("babel help mcp missing usage line:\n%s", stdout.String())
	}
}

func TestCLIProxyStatusExplicitLANIPAndRemoteLANRejection(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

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

func TestCLIBareHelpBilingualAndGlobalPreFlags(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("FORCE_COLOR", "")
	t.Setenv("BABEL_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "")

	// Bare babel (TTY or empty non-TTY) prints rich grouped help and exits 0 without starting server.
	for _, tty := range []bool{true, false} {
		var stdout, stderr bytes.Buffer
		code := runCLI(nil, strings.NewReader(""), tty, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bare babel (tty=%v) exit=%d stderr=%s", tty, code, stderr.String())
		}
		out := stdout.String()
		for _, section := range []string{"Quick Start:", "Proxy & Runtime:", "Coding Agents:", "Tools & Maintenance:", "Global Options:"} {
			if !strings.Contains(out, section) {
				t.Fatalf("bare babel EN help missing section %q:\n%s", section, out)
			}
		}
	}

	// --lang zh switches grouped sections to Chinese.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--lang", "zh", "--help"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--lang zh --help exit=%d stderr=%s", code, stderr.String())
	}
	for _, section := range []string{"快速开始:", "代理与运行态:", "编程智能体集成:", "工具与维护:", "全局选项:"} {
		if !strings.Contains(stdout.String(), section) {
			t.Fatalf("ZH help missing section %q:\n%s", section, stdout.String())
		}
	}

	// --color forces ANSI; --no-color always wins over --color regardless of flag order.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--color", "--lang", "en", "--help"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("--color --help exit=%d", code)
	}
	if !strings.Contains(stdout.String(), "\033[") {
		t.Fatalf("expected ANSI escape sequences with --color")
	}

	for _, args := range [][]string{
		{"--color", "--no-color", "--help"},
		{"--no-color", "--color", "--help"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(args, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit=%d", args, code)
		}
		if strings.Contains(stdout.String(), "\033[") {
			t.Fatalf("%v should have disabled ANSI color (--no-color > --color)", args)
		}
	}

	// Invalid global flags fail cleanly with exit 2.
	for _, badArgs := range [][]string{
		{"--lang", "fr"},
		{"--lang"},
		{"--config"},
		{"--config="},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(badArgs, strings.NewReader(""), false, &stdout, &stderr); code != 2 {
			t.Fatalf("expected exit 2 for %v, got %d (stderr=%s)", badArgs, code, stderr.String())
		}
	}

	// Per-subcommand help works for all documented topics and fails with 2 on unknown topic.
	for _, topic := range []string{"init", "serve", "status", "daemon", "install", "uninstall", "upgrade", "config", "cache", "wrap", "doctor", "analyze", "service", "mcp", "completion", "version", "compile"} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"--lang", "en", "help", topic}, strings.NewReader(""), false, &stdout, &stderr); code != 0 || stdout.Len() == 0 {
			t.Fatalf("babel help %s failed: code=%d stderr=%s", topic, code, stderr.String())
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"help", "nonexistent-topic"}, strings.NewReader(""), false, &stdout, &stderr); code != 2 {
		t.Fatalf("expected exit 2 for unknown help topic, got %d", code)
	}
}

func TestCLIVersionShortcutsAndLegacyVerifyDisambiguation(t *testing.T) {
	isolateDomainIntegration(t)

	for _, args := range [][]string{
		{"version"},
		{"--version"},
		{"-version"},
		{"-V"},
		{"-v"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit=%d stderr=%s", args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "Babel ") {
			t.Fatalf("%v unexpected stdout: %q", args, stdout.String())
		}
	}

	for _, args := range [][]string{
		{"version", "--json"},
		{"--version", "--json"},
		{"-v", "--json"},
		{"-V", "-json"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit=%d stderr=%s", args, code, stderr.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil || payload["version"] == nil || payload["goos"] == nil {
			t.Fatalf("%v invalid JSON: err=%v out=%s", args, err, stdout.String())
		}
	}

	// Legacy "-v" combined with compile flags/text must NOT trigger version output.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-v",
		"-strategy", "local",
		"-json",
		"{\n  \"service\": \"babel\",\n  \"ok\": true\n}",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("legacy -v compile exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var resp CompileResp
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil || resp.Strategy != "local_fast" {
		t.Fatalf("legacy -v did not run compile path: err=%v out=%s", err, stdout.String())
	}
}

func TestCLIConfigOverrideEnvAndSubcommands(t *testing.T) {
	isolateDomainIntegration(t)

	defaultPath := configPath()
	defaultBefore, err := os.ReadFile(defaultPath)
	if err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(t.TempDir(), "env_config.json")
	flagPath := filepath.Join(t.TempDir(), "flag_config.json")

	// BABEL_CONFIG overrides default path.
	t.Setenv("BABEL_CONFIG", envPath)
	if got := defaultConfigPath(); got != envPath {
		t.Fatalf("defaultConfigPath() with BABEL_CONFIG = %q; want %q", got, envPath)
	}

	// --config overrides BABEL_CONFIG and resets cleanly when runCLI returns.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--config", flagPath, "config", "path"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != flagPath {
		t.Fatalf("--config config path failed: code=%d out=%q stderr=%s", code, stdout.String(), stderr.String())
	}
	if got := defaultConfigPath(); got != envPath {
		t.Fatalf("expected --config override to restore after runCLI, got %q want %q", got, envPath)
	}

	// config set writes to --config path with strategy_preset & masked output in config show.
	const secretKey = "sk-config-subcmd-secret-777"
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"--config", flagPath,
		"config", "set",
		"--profile", "work",
		"--model", "deepseek-chat",
		"--api-key", secretKey,
		"--preset", "local_only",
		"--upstream-anthropic", "https://api.anthropic.com",
		"--json",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("config set failed: code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), secretKey) || strings.Contains(stderr.String(), secretKey) {
		t.Fatal("config set leaked plaintext API key")
	}
	if _, err := os.Stat(flagPath); err != nil {
		t.Fatalf("expected --config file created at %s: %v", flagPath, err)
	}
	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Fatalf("unexpected write to BABEL_CONFIG %s when --config was set", envPath)
	}
	defaultAfter, err := os.ReadFile(defaultPath)
	if err != nil || !bytes.Equal(defaultBefore, defaultAfter) {
		t.Fatalf("default config %s was unexpectedly modified when --config was set", defaultPath)
	}

	// config show --json reads back saved profile safely.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--config", flagPath, "config", "show", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("config show --json failed: code=%d err=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), secretKey) {
		t.Fatal("config show --json leaked plaintext API key")
	}
	var showDoc struct {
		ConfigPath    string         `json:"config_path"`
		ActiveProfile string         `json:"active_profile"`
		Profile       cliProfileInfo `json:"profile"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &showDoc); err != nil {
		t.Fatalf("decode config show json: %v\n%s", err, stdout.String())
	}
	if showDoc.ConfigPath != flagPath || showDoc.ActiveProfile != "work" || showDoc.Profile.StrategyPreset != "local_only" || showDoc.Profile.Model != "deepseek-chat" {
		t.Fatalf("unexpected config show payload: %+v", showDoc)
	}

	// config profiles & config domains work cleanly.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--config", flagPath, "config", "profiles", "--json"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"work"`) {
		t.Fatalf("config profiles failed: code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"config", "domains", "--json"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"domains"`) {
		t.Fatalf("config domains failed: code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}

	// Workspace ./babel.config.json env-ref guard remains intact.
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	wsDir := t.TempDir()
	if err := os.Chdir(wsDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWD) })

	t.Setenv("BABEL_CONFIG", "")
	t.Setenv("BABEL_ALLOW_WORKSPACE_ENV_REFS", "")
	wsCfg := `{"active_profile":"ws","profiles":{"ws":{"name":"ws","api_key":"env:SECRET_SHOULD_BLOCK","model":"gpt-4o-mini"}}}`
	if err := os.WriteFile(filepath.Join(wsDir, "babel.config.json"), []byte(wsCfg), 0600); err != nil {
		t.Fatal(err)
	}
	loadedWS := loadConfig()
	if loadedWS.Profiles["ws"].APIKey != "" {
		t.Fatalf("workspace env:VAR security guard regressed: got APIKey=%q", loadedWS.Profiles["ws"].APIKey)
	}
}

func TestCLICacheSubcommandStatsAndClear(t *testing.T) {
	isolateDomainIntegration(t)

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"cache", "stats", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cache stats failed: code=%d err=%s", code, stderr.String())
	}
	var before map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &before); err != nil || before["compile_cache_exists"] != false {
		t.Fatalf("unexpected initial cache stats: err=%v out=%s", err, stdout.String())
	}

	cacheMutex.Lock()
	diskCache["k-cache-subcmd"] = CacheEntry{Compiled: "ok", Model: "m", LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	saveDiskCache()

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cache", "stats", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cache stats after write failed: code=%d err=%s", code, stderr.String())
	}
	var populated struct {
		CompileCacheExists  bool `json:"compile_cache_exists"`
		CompileCacheEntries int  `json:"compile_cache_entries"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &populated); err != nil || !populated.CompileCacheExists || populated.CompileCacheEntries != 1 {
		t.Fatalf("unexpected populated cache stats: %+v raw=%s", populated, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cache", "clear", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("cache clear failed: code=%d err=%s", code, stderr.String())
	}
	var cleared struct {
		Status         string `json:"status"`
		ClearedEntries int    `json:"cleared_entries"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &cleared); err != nil || cleared.Status != "ok" || cleared.ClearedEntries != 1 {
		t.Fatalf("unexpected cache clear payload: %+v raw=%s", cleared, stdout.String())
	}
}

func TestCLIServeSubcommandFlagsAndLivePassthroughPreset(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	prevRunner := cliServeRunner
	var captured cliServePlan
	cliServeRunner = func(plan cliServePlan, stdout, stderr io.Writer) error {
		captured = plan
		return nil
	}
	t.Cleanup(func() { cliServeRunner = prevRunner })

	// Positional address BEFORE flags + --dry-run + --open + --profile + --preset.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"serve", "127.0.0.1:8089", "--dry-run", "--open", "--profile", "p1", "--preset", "balanced"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel serve positional+flags failed: code=%d stderr=%s", code, stderr.String())
	}
	if captured.opts.PreferredAddr != "127.0.0.1:8089" || !captured.opts.AutoOpen || captured.opts.DefaultProfile != "p1" || captured.opts.DryRun == nil || !*captured.opts.DryRun || captured.preset != "balanced" || captured.passthrough {
		t.Fatalf("unexpected serve plan: %+v", captured)
	}

	// --addr + --lan + --passthrough + --app + --preset local_only.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"serve", "--addr", "0.0.0.0:18080", "--lan", "--app", "--passthrough", "--preset", "local_only"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel serve --passthrough failed: code=%d stderr=%s", code, stderr.String())
	}
	if captured.opts.PreferredAddr != "0.0.0.0:18080" || !captured.opts.LANMode || !captured.opts.AutoOpen || !captured.passthrough || captured.preset != "local_only" {
		t.Fatalf("unexpected passthrough serve plan: %+v", captured)
	}

	// Validation errors exit 2.
	for _, badArgs := range [][]string{
		{"serve", "--addr", "127.0.0.1:8080", "127.0.0.1:8081"},
		{"serve", "--dry-run", "--passthrough"},
		{"serve", "--preset", "nonexistent"},
		{"serve", "127.0.0.1:8080", "extra"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(badArgs, strings.NewReader(""), true, &stdout, &stderr); code != 2 {
			t.Fatalf("expected exit 2 for %v, got %d (stderr=%s)", badArgs, code, stderr.String())
		}
	}

	// Real live server integration check for applyServeRuntimePolicy(preset="local_only", passthrough=true).
	proxyAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	if err := applyServeRuntimePolicy("local_only", true); err != nil {
		t.Fatalf("applyServeRuntimePolicy: %v", err)
	}
	resp, err := http.Get("http://" + proxyAddr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	var hz struct {
		ProxySpeed struct {
			ProxyMode         string `json:"proxy_mode"`
			LocalFastPath     bool   `json:"local_fast_path"`
			AsyncWarmup       bool   `json:"async_warmup"`
			ToolResultDistill string `json:"tool_result_distill"`
		} `json:"proxy_speed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&hz); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if hz.ProxySpeed.ProxyMode != "passthrough" || !hz.ProxySpeed.LocalFastPath || hz.ProxySpeed.AsyncWarmup || hz.ProxySpeed.ToolResultDistill != "off" {
		t.Fatalf("unexpected live /healthz policy after applyServeRuntimePolicy: %+v", hz.ProxySpeed)
	}
}

func TestCLISubcommandRoutingUpgradeStatusDaemon(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	prevVer := version
	version = "v2.0.0"
	t.Cleanup(func() { version = prevVer })

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v2.9.0", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer relSrv.Close()
	t.Setenv("BABEL_RELEASE_BASE", relSrv.URL)

	for _, args := range [][]string{
		{"--update", "--check", "--json"},
		{"-update", "--check", "--json"},
		{"upgrade", "--check", "--json"},
		{"update", "--check", "--json"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(args, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit=%d stdout=%s stderr=%s", args, code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "v2.9.0") {
			t.Fatalf("%v did not return v2.9.0: %s", args, stdout.String())
		}
	}

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"daemon", "list", "--json"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("daemon list --json exit=%d stderr=%s", code, stderr.String())
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("daemon list --json invalid JSON: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"status", "--json"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("status --json exit=%d stderr=%s", code, stderr.String())
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("status --json invalid JSON: %s", stdout.String())
	}
}

func TestCLISaveConfigRefusesToOverwriteMalformedConfig(t *testing.T) {
	isolateDomainIntegration(t)

	malformed := []byte("{\n  \"active_profile\": \"prod\",\n  \"profiles\": { \"prod\": { \"model\": \"deepseek-chat\" }\n")
	badPath := filepath.Join(t.TempDir(), "malformed_config.json")
	if err := os.WriteFile(badPath, malformed, 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy -save-config must fail and leave malformed config byte-for-byte untouched.
	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"--config", badPath,
		"-save-config",
		"-profile", "main",
		"-model", "gpt-4o-mini",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit when saving over malformed config, got 0 (stdout=%s stderr=%s)", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "保存失败") {
		t.Fatalf("expected save failure diagnostic on stderr, got %q", stderr.String())
	}
	afterLegacy, err := os.ReadFile(badPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(malformed, afterLegacy) {
		t.Fatalf("-save-config overwrote malformed config file:\ngot:  %q\nwant: %q", string(afterLegacy), string(malformed))
	}

	// 2. `babel config set --json` must also fail with valid JSON error and preserve malformed file.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"--config", badPath,
		"config", "set",
		"--profile", "main",
		"--model", "gpt-4o-mini",
		"--json",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for config set on malformed config, got 0")
	}
	var errDoc map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &errDoc); err != nil || errDoc["error"] == nil {
		t.Fatalf("expected JSON error payload on stdout, err=%v raw=%s", err, stdout.String())
	}
	afterSubcmd, err := os.ReadFile(badPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(malformed, afterSubcmd) {
		t.Fatalf("config set overwrote malformed config file:\ngot:  %q\nwant: %q", string(afterSubcmd), string(malformed))
	}

	// 3. Non-existent config file still initializes cleanly via loadConfigForWrite.
	freshPath := filepath.Join(t.TempDir(), "fresh_config.json")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"--config", freshPath,
		"config", "set",
		"--profile", "main",
		"--model", "deepseek-chat",
		"--json",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected config set on non-existent file to succeed, got code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("expected fresh config file created at %s: %v", freshPath, err)
	}
}

func containsHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestCLIUnknownSubcommandAndTypoSuggestions(t *testing.T) {
	isolateDomainIntegration(t)
	t.Setenv("BABEL_LANG", "en")

	typoCases := []struct {
		args       []string
		wantSug    string
		noSuggests bool
	}{
		{args: []string{"statu"}, wantSug: "Did you mean 'status'?"},
		{args: []string{"ledgr"}, wantSug: "Did you mean 'ledger'?"},
		{args: []string{"doctr"}, wantSug: "Did you mean 'doctor'?"},
		{args: []string{"serv"}, wantSug: "Did you mean 'serve'?"},
		{args: []string{"instal"}, wantSug: "Did you mean 'install'?"},
		{args: []string{"unknowncmd", "--flag"}, noSuggests: true},
	}
	for _, tc := range typoCases {
		var stdout, stderr bytes.Buffer
		code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("%v exit=%d; want 2 (stdout=%q stderr=%q)", tc.args, code, stdout.String(), stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("%v should not echo typo to stdout, got %q", tc.args, stdout.String())
		}
		if !strings.Contains(stderr.String(), "unknown command") {
			t.Fatalf("%v stderr missing unknown command: %q", tc.args, stderr.String())
		}
		if tc.wantSug != "" && !strings.Contains(stderr.String(), tc.wantSug) {
			t.Fatalf("%v stderr missing %q: %q", tc.args, tc.wantSug, stderr.String())
		}
		if tc.noSuggests && strings.Contains(stderr.String(), "Did you mean") {
			t.Fatalf("%v unexpected suggestion: %q", tc.args, stderr.String())
		}
	}

	// Chinese mode typo suggestion.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--lang", "zh", "statu"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "未知命令") || !strings.Contains(stderr.String(), "status") {
		t.Fatalf("--lang zh statu unexpected: code=%d stderr=%q", code, stderr.String())
	}

	// Legacy multi-word prompt, stdin, and `-- stats` escape hatch remain intact!
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"Please", "compress", "this", "short", "prompt"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "Please compress this short prompt") {
		t.Fatalf("multi-word prompt compile regressed: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--", "stats"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != "stats" {
		t.Fatalf("explicit `-- stats` compile regressed: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestCLIListProfilesAndProxyStatusAccurateEmptyUpstreamLabel(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				BaseURL:           "https://api.deepseek.com/chat/completions",
				Model:             "deepseek-chat",
				APIKey:            "env:DEEPSEEK_API_KEY",
				UpstreamAnthropic: "https://api.anthropic.com",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	// 1. English & Chinese config profiles / -list-profiles never claim compiler base_url fallback.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--lang", "en", "config", "profiles"}, "(no shared default; uses per-protocol upstreams)"},
		{[]string{"--lang", "zh", "config", "profiles"}, "(未设共享默认，按协议上游路由)"},
		{[]string{"--lang", "en", "-list-profiles"}, "(no shared default; uses per-protocol upstreams)"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("%v failed: code=%d stderr=%s", tc.args, code, stderr.String())
		}
		out := stdout.String()
		if strings.Contains(out, "同 compiler base_url") || strings.Contains(out, "沿用编译器 base_url") {
			t.Fatalf("%v printed factually false compiler fallback label:\n%s", tc.args, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("%v missing %q:\n%s", tc.args, tc.want, out)
		}
	}

	// 2. -proxy-status against embedded proxy with empty upstream_url.
	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown()

	for _, tc := range []struct {
		lang string
		want string
	}{
		{"en", "(no shared default; uses per-protocol upstreams)"},
		{"zh", "(未设共享默认，按协议上游路由)"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runCLI([]string{"--lang", tc.lang, "-proxy-status", "-serve", addr}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("-proxy-status (%s) failed: code=%d stderr=%s", tc.lang, code, stderr.String())
		}
		out := stdout.String()
		if strings.Contains(out, "沿用编译器 base_url") {
			t.Fatalf("-proxy-status (%s) printed false fallback label:\n%s", tc.lang, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("-proxy-status (%s) missing %q:\n%s", tc.lang, tc.want, out)
		}
	}
}

func TestCLISubcommandHelpStdoutAndHelpHelp(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. `babel help help` exits 0 and writes to stdout.
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"--lang", "en", "help", "help"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("babel help help failed: code=%d stderr=%s", code, stderr.String())
	}
	if stdout.Len() == 0 || stderr.Len() != 0 {
		t.Fatalf("babel help help expected stdout-only output, stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// 2. All subcommands route --help and -h to stdout with exit 0 and zero stderr.
	subcommands := [][]string{
		{"status"},
		{"upgrade"},
		{"update"},
		{"wrap"},
		{"doctor"},
		{"analyze"},
		{"mcp"},
		{"service"},
		{"service", "print"},
		{"daemon"},
		{"daemon", "list"},
		{"daemon", "stop"},
	}
	for _, sub := range subcommands {
		for _, helpFlag := range []string{"--help", "-h"} {
			stdout.Reset()
			stderr.Reset()
			args := append([]string{"--lang", "en"}, sub...)
			args = append(args, helpFlag)
			code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("%v exit=%d; want 0 (stdout=%q stderr=%q)", args, code, stdout.String(), stderr.String())
			}
			if stdout.Len() == 0 {
				t.Fatalf("%v wrote nothing to stdout", args)
			}
			if stderr.Len() != 0 {
				t.Fatalf("%v unexpectedly wrote to stderr: %q", args, stderr.String())
			}
			if containsHanRune(stdout.String()) {
				t.Fatalf("%v leaked Chinese under --lang en:\n%s", args, stdout.String())
			}
		}
	}
}

func TestCLILeadingGlobalFlagsOrderIndependence(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. `babel --help --no-color` disables ANSI even with FORCE_COLOR=1.
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("NO_COLOR", "")
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"--help", "--no-color"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("--help --no-color exit=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "\033[") {
		t.Fatalf("--help --no-color still emitted ANSI escapes:\n%q", stdout.String())
	}

	// 2. `LANG=zh_CN.UTF-8 babel --help --lang en` produces English help.
	t.Setenv("BABEL_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "zh_CN.UTF-8")
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--help", "--lang", "en"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("--help --lang en exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Usage:") || containsHanRune(stdout.String()) {
		t.Fatalf("--help --lang en did not apply --lang en:\n%s", stdout.String())
	}

	// 3. `LANG=en_US.UTF-8 babel --help --lang zh` produces Chinese help.
	t.Setenv("LANG", "en_US.UTF-8")
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--help", "--lang", "zh"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("--help --lang zh exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "用法:") {
		t.Fatalf("--help --lang zh did not apply --lang zh:\n%s", stdout.String())
	}

	// 4. `babel --update --lang en --help` routes to upgrade help in English on stdout.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--update", "--lang", "en", "--help"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("--update --lang en --help exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "babel upgrade") || stderr.Len() != 0 {
		t.Fatalf("--update --lang en --help unexpected: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestCLIShortVStdinVerifyVsVersion(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. Bare `-v` on TTY prints version.
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"-v"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("TTY -v exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "Babel ") {
		t.Fatalf("TTY -v expected version output, got %q", stdout.String())
	}

	// 2. Bare `-v` on empty piped stdin also prints version.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"-v"}, strings.NewReader("   \n"), false, &stdout, &stderr); code != 0 {
		t.Fatalf("empty stdin -v exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "Babel ") {
		t.Fatalf("empty stdin -v expected version output, got %q", stdout.String())
	}

	// 3. Piped non-empty stdin with `-v` enters legacy compile+verify (not version!).
	stdout.Reset()
	stderr.Reset()
	pipedJSON := "{\n  \"service\": \"babel\",\n  \"ok\": true\n}\n"
	if code := runCLI([]string{"-v"}, strings.NewReader(pipedJSON), false, &stdout, &stderr); code != 0 {
		t.Fatalf("piped stdin -v exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if strings.HasPrefix(stdout.String(), "Babel ") || !strings.Contains(stdout.String(), `"service":"babel"`) {
		t.Fatalf("piped stdin -v should compile input instead of printing version, got stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// 4. Piped non-empty stdin with `-v -json` returns CompileResp JSON, not version JSON.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"-v", "-json"}, strings.NewReader(pipedJSON), false, &stdout, &stderr); code != 0 {
		t.Fatalf("piped stdin -v -json exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var resp CompileResp
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil || resp.Strategy != "local_fast" {
		t.Fatalf("piped stdin -v -json did not run compile path: err=%v out=%s", err, stdout.String())
	}

	// 5. Explicit `--version` / `-V` still prints version even with piped stdin.
	for _, flagArg := range []string{"--version", "-V"} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{flagArg}, strings.NewReader(pipedJSON), false, &stdout, &stderr); code != 0 {
			t.Fatalf("piped %s exit=%d stderr=%s", flagArg, code, stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), "Babel ") {
			t.Fatalf("piped %s should still print version, got %q", flagArg, stdout.String())
		}
	}
}

func TestCLIEnglishModeNoChineseLeaksAcrossSubcommands(t *testing.T) {
	_, cfgPath := isolateInitTestEnv(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("DO_NOT_TRACK", "1")
	t.Setenv("BABEL_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "en_US.UTF-8")

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"--config", cfgPath, "init", "--yes", "--preset", "local_only"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("init failed: %d %s", code, stderr.String())
	}

	// 1. doctor: zero Chinese outside documented upstreams.detail markers (显式配置/需覆盖).
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--config", cfgPath, "--lang", "en", "doctor"}, strings.NewReader(""), false, &stdout, &stderr); code != 0 {
		t.Fatalf("doctor en failed: %d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	for _, line := range strings.Split(stdout.String()+"\n"+stderr.String(), "\n") {
		if strings.Contains(line, "openai-chat=显式配置") || strings.Contains(line, "openai-chat=需覆盖") {
			continue
		}
		if containsHanRune(line) {
			t.Fatalf("doctor --lang en leaked Chinese line: %q", line)
		}
	}

	// 2. analyze, service bogus, completion bogus, config set, config profiles, --unknown-flag.
	for _, tc := range []struct {
		name     string
		args     []string
		wantCode int
	}{
		{"analyze", []string{"--lang", "en", "analyze", "{\n  \"alpha\": 1,\n  \"beta\": 2\n}"}, 0},
		{"service_bogus", []string{"--lang", "en", "service", "bogus"}, 2},
		{"completion_bogus", []string{"--lang", "en", "completion", "bogus"}, 1},
		{"config_set", []string{"--config", cfgPath, "--lang", "en", "config", "set", "--profile", "default", "--model", "gpt-4o-mini"}, 0},
		{"config_profiles", []string{"--config", cfgPath, "--lang", "en", "config", "profiles"}, 0},
		{"unknown_flag", []string{"--lang", "en", "--unknown-flag-xyz"}, 2},
	} {
		stdout.Reset()
		stderr.Reset()
		code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr)
		if code != tc.wantCode {
			t.Fatalf("%s exit=%d; want %d (stdout=%q stderr=%q)", tc.name, code, tc.wantCode, stdout.String(), stderr.String())
		}
		combined := stdout.String() + "\n" + stderr.String()
		if containsHanRune(combined) {
			t.Fatalf("%s leaked Chinese in --lang en mode:\n%s", tc.name, combined)
		}
	}

	// 3. mcp TTY guidance in English mode has zero Chinese.
	origTTY := isMCPStdinTTY
	isMCPStdinTTY = func(io.Reader) bool { return true }
	t.Cleanup(func() { isMCPStdinTTY = origTTY })
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--lang", "en", "mcp"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("mcp TTY en failed: code=%d", code)
	}
	if containsHanRune(stdout.String() + stderr.String()) {
		t.Fatalf("mcp TTY guidance leaked Chinese under --lang en:\n%s", stderr.String())
	}
}

func TestCLIHelpParityAndScopedCompletions(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. init / install / uninstall --help must match `babel help <cmd>` verbatim in both languages.
	for _, lang := range []string{"zh", "en"} {
		for _, cmd := range []string{"init", "install", "uninstall"} {
			var helpOut, helpErr, flagOut, flagErr bytes.Buffer
			if code := runCLI([]string{"--lang", lang, "help", cmd}, strings.NewReader(""), true, &helpOut, &helpErr); code != 0 || helpErr.Len() != 0 {
				t.Fatalf("babel --lang %s help %s failed: code=%d stderr=%q", lang, cmd, code, helpErr.String())
			}
			if code := runCLI([]string{"--lang", lang, cmd, "--help"}, strings.NewReader(""), true, &flagOut, &flagErr); code != 0 || flagErr.Len() != 0 {
				t.Fatalf("babel --lang %s %s --help failed: code=%d stderr=%q", lang, cmd, code, flagErr.String())
			}
			if helpOut.String() != flagOut.String() {
				t.Fatalf("help drift for %s (--lang %s):\n--- help ---\n%s\n--- --help ---\n%s", cmd, lang, helpOut.String(), flagOut.String())
			}
		}
	}

	// 2. Specific live flags and presets in subcommand help.
	helpChecks := []struct {
		args  []string
		wants []string
	}{
		{[]string{"--lang", "en", "help", "init"}, []string{"instant", "--profile"}},
		{[]string{"--lang", "zh", "init", "--help"}, []string{"instant", "--profile"}},
		{[]string{"--lang", "en", "help", "analyze"}, []string{"-profile"}},
		{[]string{"--lang", "en", "help", "mcp"}, []string{"-timeout"}},
		{[]string{"--lang", "en", "help", "service"}, []string{"-serve", "-profile", "-dry-run", "-os", "-bin", "-home"}},
	}
	for _, tc := range helpChecks {
		var stdout, stderr bytes.Buffer
		if code := runCLI(tc.args, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("%v failed: code=%d stderr=%q", tc.args, code, stderr.String())
		}
		for _, want := range tc.wants {
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("%v missing %q in output:\n%s", tc.args, want, stdout.String())
			}
		}
	}

	// 3. Legacy ZH fs.Usage synced with EN v2.3.0 workflows.
	{
		var stdout, stderr bytes.Buffer
		if code := runCLI([]string{"--lang", "zh", "-f", "x", "-h"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
			t.Fatalf("legacy ZH -h exit=%d; want 0", code)
		}
		usage := stderr.String()
		for _, want := range []string{"babel init", "babel serve", "babel status", "babel --help"} {
			if !strings.Contains(usage, want) {
				t.Fatalf("legacy ZH fs.Usage missing %q:\n%s", want, usage)
			}
		}
		if strings.Contains(usage, "生成或安装本机环回用户级后台服务单元") {
			t.Fatalf("legacy ZH fs.Usage still contains stale pre-v2.3.0 loopback-only service text")
		}
	}

	// 4. Shell completions: root scoping, fish subcommand flags, bash/zsh global flag handling, PowerShell help & actions.
	bashScript, err := renderCLICompletion("bash")
	if err != nil {
		t.Fatalf("render bash: %v", err)
	}
	zshScript, err := renderCLICompletion("zsh")
	if err != nil {
		t.Fatalf("render zsh: %v", err)
	}
	fishScript, err := renderCLICompletion("fish")
	if err != nil {
		t.Fatalf("render fish: %v", err)
	}
	psScript, err := renderCLICompletion("powershell")
	if err != nil {
		t.Fatalf("render powershell: %v", err)
	}

	// Subcommand-only flags must NOT appear in root legacy flag lists.
	for _, rootOnlyDisallowed := range []string{"-encoding", "-timeout", "-os", "-bin", "-home"} {
		// In zsh: flags=(...) line defines root flags.
		for _, line := range strings.Split(zshScript, "\n") {
			if strings.Contains(line, "flags=(") && strings.Contains(line, " "+rootOnlyDisallowed) {
				t.Fatalf("zsh root flags unexpectedly contain subcommand-only flag %q: %s", rootOnlyDisallowed, line)
			}
		}
		// In fish: __fish_use_subcommand lines define root legacy flags.
		fishNeedle := " -o " + strings.TrimPrefix(rootOnlyDisallowed, "-")
		for _, line := range strings.Split(fishScript, "\n") {
			if strings.Contains(line, "__fish_use_subcommand") && strings.Contains(line, fishNeedle) {
				t.Fatalf("fish root flags unexpectedly contain subcommand-only flag %q: %s", rootOnlyDisallowed, line)
			}
		}
		// In PowerShell: $legacyFlags = @(...) defines root legacy flags.
		for _, line := range strings.Split(psScript, "\n") {
			if strings.Contains(line, "$legacyFlags = @(") && strings.Contains(line, "'"+rootOnlyDisallowed+"'") {
				t.Fatalf("powershell root legacyFlags unexpectedly contain subcommand-only flag %q", rootOnlyDisallowed)
			}
		}
	}

	for _, want := range []string{
		"--lang=*|--config=*",
		"help) COMPREPLY=( $(compgen -W \"",
		" compile\"",
		"set) COMPREPLY=",
		"mcp) COMPREPLY=( $(compgen -W \"-profile -strategy -timeout --stdio\"",
	} {
		if !strings.Contains(bashScript, want) {
			t.Fatalf("bash completion missing %q", want)
		}
	}
	for _, want := range []string{
		"while (( i < CURRENT ))",
		"--lang=*|--config=*",
		"mcp) _values 'flags' -profile -strategy -timeout --stdio",
		"analyze) _values 'flags' -f -glob -encoding -profile -json",
	} {
		if !strings.Contains(zshScript, want) {
			t.Fatalf("zsh completion missing %q", want)
		}
	}
	for _, want := range []string{
		"complete -c babel -l lang -x -a 'zh en'",
		"complete -c babel -l config -r -F",
		"__fish_seen_subcommand_from serve",
		"__fish_seen_subcommand_from init",
		"__fish_seen_subcommand_from install",
		"__fish_seen_subcommand_from uninstall",
		"__fish_seen_subcommand_from upgrade update",
		"__fish_seen_subcommand_from status",
		"__fish_seen_subcommand_from doctor",
		"__fish_seen_subcommand_from analyze",
		"__fish_seen_subcommand_from mcp",
		"__fish_seen_subcommand_from wrap",
		"__fish_seen_subcommand_from version",
		"__fish_seen_subcommand_from service",
		"__fish_seen_subcommand_from config; and __fish_seen_subcommand_from set",
	} {
		if !strings.Contains(fishScript, want) {
			t.Fatalf("fish completion missing %q", want)
		}
	}
	for _, want := range []string{
		"'help'",
		"'wrap'",
		"$actionMap",
		"'config:set'",
		"'service:print'",
		"'-timeout'",
		"'--profile'",
	} {
		if !strings.Contains(psScript, want) {
			t.Fatalf("powershell completion missing %q", want)
		}
	}

	// 5. Syntax-check generated bash & zsh scripts with real shell parsers when available.
	for _, sh := range []struct {
		bin    string
		script string
	}{
		{"bash", bashScript},
		{"zsh", zshScript},
	} {
		if _, lookErr := exec.LookPath(sh.bin); lookErr != nil {
			continue
		}
		cmd := exec.Command(sh.bin, "-n")
		cmd.Stdin = strings.NewReader(sh.script)
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			t.Fatalf("%s -n failed on generated completion: %v\n%s", sh.bin, runErr, string(out))
		}
	}
}

func TestCLIUninstallUsesBabelServeAddrWhenStateMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BABEL_SERVE_ADDR", "127.0.0.1:18089")

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:18089"}}`), 0644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if code := runUninstallCommand([]string{"--target", "claude", "--json"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("runUninstallCommand failed code=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if strings.Contains(string(raw), "18089") {
		t.Fatalf("expected custom BABEL_SERVE_ADDR to be unwired even without install-state.json, got %s", string(raw))
	}
}

func TestCLIInstallShellFishAndPowerShell(t *testing.T) {
	// 1. fish
	fishHome := t.TempDir()
	t.Setenv("HOME", fishHome)
	t.Setenv("USERPROFILE", fishHome)
	t.Setenv("SHELL", "/usr/local/bin/fish")
	var out, errBuf bytes.Buffer
	if code := runInstallCommand([]string{"--target", "shell", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("fish install failed code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	fishPath := filepath.Join(fishHome, ".config", "fish", "config.fish")
	fishBytes, err := os.ReadFile(fishPath)
	if err != nil {
		t.Fatalf("read fish config: %v", err)
	}
	if !strings.Contains(string(fishBytes), `set -gx ANTHROPIC_BASE_URL "http://127.0.0.1:8080"`) {
		t.Fatalf("expected fish set -gx in %s, got:\n%s", fishPath, string(fishBytes))
	}
	out.Reset()
	errBuf.Reset()
	if code := runUninstallCommand([]string{"--target", "shell", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("fish uninstall failed code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	if _, statErr := os.Stat(fishPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected newly created fish config to be removed on uninstall, err=%v", statErr)
	}

	// 2. pwsh (explicit BABEL_PWSH_PROFILE honored; generic OS PROFILE ignored)
	psHome := t.TempDir()
	psProfile := filepath.Join(psHome, "pwsh", "Microsoft.PowerShell_profile.ps1")
	t.Setenv("HOME", psHome)
	t.Setenv("USERPROFILE", psHome)
	t.Setenv("SHELL", "pwsh")
	t.Setenv("PROFILE", "prod")
	t.Setenv("BABEL_PWSH_PROFILE", psProfile)
	out.Reset()
	errBuf.Reset()
	if code := runInstallCommand([]string{"--target", "shell", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("pwsh install failed code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	psBytes, err := os.ReadFile(psProfile)
	if err != nil {
		t.Fatalf("read ps profile: %v", err)
	}
	if !strings.Contains(string(psBytes), `$env:ANTHROPIC_BASE_URL = 'http://127.0.0.1:8080'`) {
		t.Fatalf("expected pwsh $env: in %s, got:\n%s", psProfile, string(psBytes))
	}
}

func TestCLIInstallClaudeDesktopTarget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))

	var out, errBuf bytes.Buffer
	if code := runInstallCommand([]string{"--target", "claude-desktop", "--mcp", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("claude-desktop install failed code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.OK {
		t.Fatalf("unexpected claude-desktop install json: %s", out.String())
	}
	tgt, ok := findAgentTarget("claude-desktop")
	if !ok {
		t.Fatal("claude-desktop target not registered")
	}
	det := tgt.Detect(installContext{HomeDir: home, Env: os.Getenv})
	if !det.Installed || len(det.ConfigPaths) != 1 {
		t.Fatalf("expected claude-desktop to be detected after install, got %+v", det)
	}
	cfgBytes, err := os.ReadFile(det.ConfigPaths[0])
	if err != nil {
		t.Fatalf("read claude_desktop_config.json: %v", err)
	}
	if !strings.Contains(string(cfgBytes), `"mcpServers"`) || !strings.Contains(string(cfgBytes), `"babel"`) {
		t.Fatalf("expected mcpServers.babel in %s, got %s", det.ConfigPaths[0], string(cfgBytes))
	}
	out.Reset()
	errBuf.Reset()
	if code := runUninstallCommand([]string{"--target", "claude-desktop", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("claude-desktop uninstall failed code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	if _, statErr := os.Stat(det.ConfigPaths[0]); !os.IsNotExist(statErr) {
		t.Fatalf("expected newly created claude_desktop_config.json to be removed on uninstall, err=%v", statErr)
	}
}

func TestCLIWrapOccupiedServePortDiagnostic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	foreignSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer foreignSrv.Close()
	addr := strings.TrimPrefix(foreignSrv.URL, "http://")

	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"-serve", addr, "--", "echo", "hi"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 for occupied non-Babel port, got %d (err=%s)", code, stderr.String())
	}
	errStr := stderr.String()
	if strings.Contains(errStr, "address already in use") {
		t.Fatalf("expected explicit port-conflict diagnostic instead of raw bind error, got: %s", errStr)
	}
	if !strings.Contains(errStr, "non-Babel") && !strings.Contains(errStr, "非 Babel") {
		t.Fatalf("expected non-Babel port-conflict diagnostic, got: %s", errStr)
	}
}

func TestCLIWrapPolicyHelperProcess(t *testing.T) {
	if os.Getenv("BABEL_WRAP_POLICY_HELPER") != "1" {
		return
	}
	proxyURL := strings.TrimSpace(os.Getenv("BABEL_PROXY_URL"))
	if proxyURL == "" {
		os.Exit(11)
	}
	resp, err := http.Get(proxyURL + "/healthz")
	if err != nil {
		os.Exit(12)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		os.Exit(13)
	}
	_, _ = os.Stdout.Write(body)
	os.Exit(0)
}

func TestCLIWrapPresetAndToolResultDistillFlagsAndCompletions(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. Flag validation rejects invalid --preset and --tool-result-distill cleanly with exit code 2.
	for _, badArgs := range [][]string{
		{"--lang", "en", "wrap", "--preset", "bogus", "--", "true"},
		{"--lang", "en", "wrap", "--preset", "custom", "--", "true"},
		{"--lang", "en", "wrap", "--tool-result-distill", "invalid", "--", "true"},
	} {
		var stdout, stderr bytes.Buffer
		code := runCLI(badArgs, strings.NewReader(""), true, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("%v exit=%d; want 2 (stderr=%q)", badArgs, code, stderr.String())
		}
		if containsHanRune(stdout.String() + stderr.String()) {
			t.Fatalf("%v leaked Chinese under --lang en: %q", badArgs, stderr.String())
		}
	}

	// 2. Start a running daemon on BABEL_SERVE_ADDR, then run
	// `babel wrap --preset local_only --tool-result-distill off` and verify it launches
	// an isolated ephemeral proxy instead of silently reusing the running daemon!
	t.Setenv("BABEL_PROXY_TOOL_RESULT_DISTILL", "aggressive") // CLI flag --tool-result-distill off must override env!
	daemonAddr, shutdownDaemon, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(daemon): %v", err)
	}
	defer shutdownDaemon()
	t.Setenv("BABEL_SERVE_ADDR", daemonAddr)
	t.Setenv("BABEL_WRAP_POLICY_HELPER", "1")

	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"--lang", "en",
		"wrap", "--preset", "local_only", "--tool-result-distill", "off",
		"--", testBin, "-test.run=^TestCLIWrapPolicyHelperProcess$",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel wrap --preset local_only --tool-result-distill off exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stderr.String(), "isolated ephemeral proxy") || !strings.Contains(stderr.String(), daemonAddr) {
		t.Fatalf("expected stderr notice about isolated ephemeral proxy instead of reusing %s, got:\n%s", daemonAddr, stderr.String())
	}
	if !strings.Contains(stderr.String(), "[preset=local_only]") || !strings.Contains(stderr.String(), "[distill=off]") {
		t.Fatalf("expected preset/distill badges in wrap banner, got:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), "reusing proxy") {
		t.Fatalf("wrap must NOT reuse running daemon when --preset / --tool-result-distill is set:\n%s", stderr.String())
	}

	var hz struct {
		EffectivePreset string            `json:"effective_preset"`
		OverrideSources map[string]string `json:"override_sources"`
		ProxySpeed      struct {
			LocalFastPath     bool   `json:"local_fast_path"`
			AsyncWarmup       bool   `json:"async_warmup"`
			ToolResultDistill string `json:"tool_result_distill"`
			CompileBudget     string `json:"compile_budget"`
		} `json:"proxy_speed"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &hz); err != nil {
		t.Fatalf("unmarshal ephemeral /healthz from helper: %v\n%s", err, stdout.String())
	}
	if !hz.ProxySpeed.LocalFastPath || hz.ProxySpeed.AsyncWarmup || hz.ProxySpeed.ToolResultDistill != "off" {
		t.Fatalf("ephemeral proxy did not enforce local_only + tool_result_distill=off: %+v", hz.ProxySpeed)
	}
	if hz.OverrideSources["tool_result_distill"] != "cli_flag" {
		t.Fatalf("expected tool_result_distill override source=cli_flag, got %+v", hz.OverrideSources)
	}

	// Verify ZERO process-global proxy policy leak after ephemeral wrap exits!
	afterSnap, afterOverrides := snapshotProxyPolicyWithOverrides()
	afterCLIOverrides := snapshotCLIPolicyOverrides()
	if afterSnap.ToolResultDistill != "aggressive" || !afterSnap.AsyncWarmup {
		t.Fatalf("ephemeral wrap leaked global proxy policy after exit: distill=%q async_warmup=%v", afterSnap.ToolResultDistill, afterSnap.AsyncWarmup)
	}
	if afterCLIOverrides["tool_result_distill"] || afterOverrides["tool_result_distill"] != "env:BABEL_PROXY_TOOL_RESULT_DISTILL" {
		t.Fatalf("ephemeral wrap leaked override sources/CLI flags after exit: cli=%+v sources=%+v", afterCLIOverrides, afterOverrides)
	}

	// 3. Test `--preset instant` without env override sets 250ms budget & epoch distill.
	t.Setenv("BABEL_PROXY_TOOL_RESULT_DISTILL", "")
	_ = os.Unsetenv("BABEL_PROXY_TOOL_RESULT_DISTILL")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"--lang", "en",
		"wrap", "--preset", "instant",
		"--", testBin, "-test.run=^TestCLIWrapPolicyHelperProcess$",
	}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel wrap --preset instant exit=%d stderr=%q", code, stderr.String())
	}
	hz = struct {
		EffectivePreset string            `json:"effective_preset"`
		OverrideSources map[string]string `json:"override_sources"`
		ProxySpeed      struct {
			LocalFastPath     bool   `json:"local_fast_path"`
			AsyncWarmup       bool   `json:"async_warmup"`
			ToolResultDistill string `json:"tool_result_distill"`
			CompileBudget     string `json:"compile_budget"`
		} `json:"proxy_speed"`
	}{}
	if err := json.Unmarshal(stdout.Bytes(), &hz); err != nil {
		t.Fatalf("unmarshal instant /healthz: %v\n%s", err, stdout.String())
	}
	if hz.EffectivePreset != "instant" || hz.ProxySpeed.CompileBudget != "250ms" || hz.ProxySpeed.ToolResultDistill != "epoch" || !hz.ProxySpeed.AsyncWarmup {
		t.Fatalf("unexpected instant wrap policy: %+v", hz)
	}

	// 4. Help & completion coverage for wrap policy flags and ledger/stats subcommands across all 4 shells.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"--lang", "en", "wrap", "--help"}, strings.NewReader(""), true, &stdout, &stderr); code != 0 {
		t.Fatalf("wrap --help exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"--preset", "--tool-result-distill", "local_only", "aggressive"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("wrap --help missing %q:\n%s", want, stdout.String())
		}
	}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		script, err := renderCLICompletion(shell)
		if err != nil {
			t.Fatalf("renderCLICompletion(%s): %v", shell, err)
		}
		for _, needle := range []string{"ledger", "stats", "range", "csv", "preset", "tool-result-distill"} {
			if !strings.Contains(script, needle) {
				t.Fatalf("%s completion missing %q", shell, needle)
			}
		}
	}
}
