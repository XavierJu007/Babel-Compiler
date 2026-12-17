package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCLIEnvSecretIndirection(t *testing.T) {
	isolateDomainIntegration(t)

	const secretToken = "sk-test-env-indirection-secret-42"
	var seenAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		writeModelContent(w, "R[auth] -> token_ok")
	}))
	defer upstream.Close()

	// Reject malformed env: reference.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-save-config",
		"-profile", "badenv",
		"-base-url", upstream.URL + "/v1",
		"-model", "mock-model",
		"-api-key", "env:123INVALID",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected invalid env: ref to fail")
	}

	// Save valid env: reference; disk config and -list-profiles must keep literal ref, never secret value.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-save-config",
		"-profile", "envdemo",
		"-base-url", upstream.URL + "/v1",
		"-model", "mock-model",
		"-api-key", "env:BABEL_TEST_API_KEY",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("save-config failed: code=%d stderr=%s", code, stderr.String())
	}

	rawCfg, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(rawCfg), `"api_key": "env:BABEL_TEST_API_KEY"`) {
		t.Fatalf("expected config to store raw env: ref, got:\n%s", string(rawCfg))
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"-list-profiles"}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "env:BABEL_TEST_API_KEY") {
		t.Fatalf("expected -list-profiles to display raw env ref, code=%d stdout=%s", code, stdout.String())
	}

	// Missing env var must fail cleanly at compile time.
	t.Setenv("BABEL_TEST_API_KEY", "")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "envdemo",
		"-strategy", "deep",
		"-no-cache",
		"Authentication tokens must rotate every 24 hours with zero downtime.",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "BABEL_TEST_API_KEY") {
		t.Fatalf("expected unset env var error, code=%d stderr=%s", code, stderr.String())
	}

	// Valid env var resolves into outbound Bearer auth and never leaks to disk or output.
	t.Setenv("BABEL_TEST_API_KEY", secretToken)
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "envdemo",
		"-strategy", "deep",
		"-no-cache",
		"Authentication tokens must rotate every 24 hours with zero downtime.",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected compile with env secret to succeed, code=%d stderr=%s", code, stderr.String())
	}
	if seenAuth != "Bearer "+secretToken {
		t.Fatalf("expected upstream Authorization header with resolved secret, got %q", seenAuth)
	}
	for _, leakedIn := range []string{stdout.String(), stderr.String(), string(rawCfg)} {
		if strings.Contains(leakedIn, secretToken) {
			t.Fatalf("secret token leaked into config/stdout/stderr")
		}
	}
}

// TestWrapChildProcessHelper runs inside a child subprocess spawned by babel wrap.
func TestWrapChildProcessHelper(t *testing.T) {
	if os.Getenv("BABEL_TEST_WRAP_CHILD") != "1" {
		return
	}
	proxyURL := os.Getenv("BABEL_PROXY_URL")
	openaiBase := os.Getenv("OPENAI_BASE_URL")
	anthropicBase := os.Getenv("ANTHROPIC_BASE_URL")
	geminiBase := os.Getenv("GOOGLE_GEMINI_BASE_URL")
	if proxyURL == "" || openaiBase != proxyURL+"/v1" || anthropicBase != proxyURL || geminiBase != proxyURL {
		fmt.Fprintf(os.Stderr, "unexpected proxy env vars: proxy=%q openai=%q anthropic=%q gemini=%q\n",
			proxyURL, openaiBase, anthropicBase, geminiBase)
		os.Exit(9)
	}

	reqBody := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"ping"}]}`
	httpReq, err := http.NewRequest(http.MethodPost, openaiBase+"/chat/completions", strings.NewReader(reqBody))
	if err != nil {
		fmt.Fprintf(os.Stderr, "build proxy request failed: %v\n", err)
		os.Exit(8)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer child-upstream-key")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		fmt.Fprintf(os.Stderr, "proxy call failed: %v\n", err)
		os.Exit(8)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "wrapped-pong") {
		fmt.Fprintf(os.Stderr, "unexpected proxy response status=%d body=%s\n", resp.StatusCode, string(body))
		os.Exit(7)
	}
	os.Exit(3)
}

func TestCLIWrapInjectsProxyEnvReusesServerAndForwardsExitCode(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-wrap",
			"model": "gpt-4o-mini",
			"choices": []map[string]any{
				{"index": 0, "message": map[string]any{"role": "assistant", "content": "wrapped-pong"}},
			},
			"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 3},
		})
	}))
	defer upstream.Close()

	exePath, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("BABEL_TEST_WRAP_CHILD", "1")

	// Mode A: ephemeral built-in proxy started automatically and closed after child exit (forwarding exit code 3).
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"wrap",
		"-upstream-url", upstream.URL,
		"-q",
		"--",
		exePath,
		"-test.run=^TestWrapChildProcessHelper$",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected child exit code 3 (ephemeral proxy), got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if upstreamCalls.Load() < 1 {
		t.Fatalf("expected wrapped child request to reach upstream via Babel proxy")
	}

	// Mode B: reuse an explicitly running Babel proxy via -serve.
	existingAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
		UpstreamURL:   &upstream.URL,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	stdout.Reset()
	stderr.Reset()
	t.Setenv("BABEL_LANG", "zh")
	beforeCalls := upstreamCalls.Load()
	code = runCLI([]string{
		"wrap",
		"-serve", existingAddr,
		"--",
		exePath,
		"-test.run=^TestWrapChildProcessHelper$",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected child exit code 3 (reused proxy), got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "复用运行中代理") || !strings.Contains(stderr.String(), existingAddr) {
		t.Fatalf("expected wrap stderr to note reused proxy %s, got:\n%s", existingAddr, stderr.String())
	}
	if upstreamCalls.Load() <= beforeCalls {
		t.Fatalf("expected wrapped child request through reused proxy to reach upstream")
	}
}

func TestCLIWrapStatsHelperProcess(t *testing.T) {
	if os.Getenv("BABEL_WRAP_STATS_HELPER") != "1" {
		return
	}
	proxyURL := os.Getenv("BABEL_PROXY_URL")
	if proxyURL == "" {
		os.Exit(2)
	}
	payload := `{"model":"mock-model","messages":[{"role":"system","content":"<!-- verbose -->\n---\nPlease always verify user permissions before refunds across all regions and ensure audit trail logging is preserved cleanly.\n---"},{"role":"user","content":"ping"}]}`
	req, err := http.NewRequest(http.MethodPost, proxyURL+"/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		os.Exit(3)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		os.Exit(4)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "helper unexpected status=%d body=%s\n", resp.StatusCode, string(bodyBytes))
		os.Exit(5)
	}
	os.Exit(0)
}

func TestCLIWrapAutoReusesDefaultProxyAndPrintsSessionStats(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":2,"total_tokens":14}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "wrap-roi",
		Profiles: map[string]Profile{
			"wrap-roi": {
				Name:                   "wrap-roi",
				BaseURL:                upstream.URL + "/v1",
				Model:                  "mock-model",
				APIKey:                 "mock-key",
				TokenEncoding:          "o200k_base",
				CompilerInputUSDPer1M:  0.14,
				CompilerOutputUSDPer1M: 0.28,
				ConsumerInputUSDPer1M:  3.0,
				CacheReadDiscount:      0.9,
				UpstreamOpenAI:         upstream.URL,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	upstreamAddr := upstream.URL
	runningAddr, shutdownRunning, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "wrap-roi",
		UpstreamOpenAI: &upstreamAddr,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownRunning()

	prevDefault := defaultWrapReuseAddr
	defaultWrapReuseAddr = runningAddr
	t.Cleanup(func() { defaultWrapReuseAddr = prevDefault })

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("BABEL_WRAP_STATS_HELPER", "1")
	t.Setenv("BABEL_LANG", "zh")

	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"--", exe, "-test.run=^TestCLIWrapStatsHelperProcess$"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected auto-reused wrap exit 0, got %d stderr=%s", code, stderr.String())
	}
	outErr := stderr.String()
	if !strings.Contains(outErr, "复用运行中代理 http://"+runningAddr) {
		t.Fatalf("expected auto-reuse of default proxy %s, got stderr:\n%s", runningAddr, outErr)
	}
	if !strings.Contains(outErr, "[babel wrap] 会话统计: 请求 1 |") || !strings.Contains(outErr, "净 ROI $") {
		t.Fatalf("expected wrap session stats with USD ROI, got stderr:\n%s", outErr)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLIWrap([]string{"-dry-run", "-profile", "wrap-roi", "--", exe, "-test.run=^TestCLIWrapStatsHelperProcess$"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected session-override wrap exit 0, got %d stderr=%s", code, stderr.String())
	}
	overrideErr := stderr.String()
	if !strings.Contains(overrideErr, "临时内置代理") || strings.Contains(overrideErr, "复用运行中代理") {
		t.Fatalf("expected session override flags to skip default proxy reuse, got stderr:\n%s", overrideErr)
	}
	if !strings.Contains(overrideErr, "[babel wrap] 会话统计: 请求 1 |") {
		t.Fatalf("expected session stats after ephemeral wrap run, got stderr:\n%s", overrideErr)
	}
}

func TestCLIWrapQuietReusesRunningProxy(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-q","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "wrap-q",
		Profiles: map[string]Profile{
			"wrap-q": {Name: "wrap-q", BaseURL: upstream.URL + "/v1", Model: "mock-model", APIKey: "mock-key"},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	upstreamAddr := upstream.URL
	runningAddr, shutdownRunning, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "wrap-q",
		UpstreamOpenAI: &upstreamAddr,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdownRunning()

	prevDefault := defaultWrapReuseAddr
	defaultWrapReuseAddr = runningAddr
	t.Cleanup(func() { defaultWrapReuseAddr = prevDefault })

	beforeStats, ok := fetchWrapProxyStats(runningAddr)
	if !ok {
		t.Fatalf("expected running proxy /healthz reachable")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("BABEL_WRAP_STATS_HELPER", "1")

	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"-q", "--", exe, "-test.run=^TestCLIWrapStatsHelperProcess$"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected wrap -q exit 0, got %d stderr=%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected wrap -q to keep stderr quiet, got:\n%s", stderr.String())
	}
	afterStats, ok := fetchWrapProxyStats(runningAddr)
	if !ok || afterStats.Metrics.RequestsTotal <= beforeStats.Metrics.RequestsTotal {
		t.Fatalf("expected wrap -q to reuse running proxy %s instead of starting an ephemeral proxy: before=%d after=%d",
			runningAddr, beforeStats.Metrics.RequestsTotal, afterStats.Metrics.RequestsTotal)
	}
}

func TestCLIWrapDisplaysDryRunStatusWhenReusingProxy(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-dry","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "wrap-mode",
		Profiles: map[string]Profile{
			"wrap-mode": {Name: "wrap-mode", BaseURL: upstream.URL + "/v1", Model: "mock-model", APIKey: "mock-key"},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	upstreamAddr := upstream.URL
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv("BABEL_WRAP_STATS_HELPER", "1")
	t.Setenv("BABEL_LANG", "zh")

	dryTrue := true
	dryAddr, shutdownDry, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "wrap-mode",
		UpstreamOpenAI: &upstreamAddr,
		DryRun:         &dryTrue,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer dry-run: %v", err)
	}
	prevDefault := defaultWrapReuseAddr
	defaultWrapReuseAddr = dryAddr
	t.Cleanup(func() { defaultWrapReuseAddr = prevDefault })

	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"--", exe, "-test.run=^TestCLIWrapStatsHelperProcess$"}, strings.NewReader(""), &stdout, &stderr)
	shutdownDry()
	if code != 0 {
		t.Fatalf("expected wrap exit 0 for dry-run proxy, got %d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "复用运行中代理 http://"+dryAddr) || !strings.Contains(stderr.String(), "[DRY-RUN 观察模式]") {
		t.Fatalf("expected wrap startup banner to show [DRY-RUN 观察模式], got:\n%s", stderr.String())
	}

	liveFalse := false
	liveAddr, shutdownLive, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr:  "127.0.0.1:0",
		AutoOpen:       false,
		Quiet:          true,
		DefaultProfile: "wrap-mode",
		UpstreamOpenAI: &upstreamAddr,
		DryRun:         &liveFalse,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer live: %v", err)
	}
	defer shutdownLive()
	defaultWrapReuseAddr = liveAddr

	stdout.Reset()
	stderr.Reset()
	code = runCLIWrap([]string{"--", exe, "-test.run=^TestCLIWrapStatsHelperProcess$"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected wrap exit 0 for live proxy, got %d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "复用运行中代理 http://"+liveAddr) || !strings.Contains(stderr.String(), "[LIVE]") {
		t.Fatalf("expected wrap startup banner to show [LIVE], got:\n%s", stderr.String())
	}
}

func TestCLIGlobBatchDiffAndCompletions(t *testing.T) {
	isolateDomainIntegration(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		allText := ""
		userText := ""
		for i, m := range body.Messages {
			allText += m.Content + "\n"
			if i == len(body.Messages)-1 {
				userText = m.Content
			}
		}
		if strings.Contains(userText, `"candidate":`) || strings.Contains(allText, `"pass"`) && strings.Contains(allText, `"missing"`) {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(userText, "DROP_LITERAL_TRIGGER") {
			// Deliberately omit numeric literal 999 CNY so strict -gate rejects this file.
			writeModelContent(w, "R[refund] -> reject_broken")
			return
		}
		writeModelContent(w, "refund: 14 days, 500 CNY -> eligible")
	}))
	defer upstream.Close()

	workDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir temp: %v", err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-save-config",
		"-profile", "batchmock",
		"-base-url", upstream.URL + "/v1",
		"-model", "mock-model",
		"-api-key", "mock-key",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("save-config failed: %s", stderr.String())
	}

	if err := os.MkdirAll(filepath.Join("prompts", "sub"), 0755); err != nil {
		t.Fatalf("mkdir prompts: %v", err)
	}
	okFile1 := filepath.Join("prompts", "ok.md")
	okFile2 := filepath.Join("prompts", "sub", "nested.md")
	badFile := filepath.Join("prompts", "bad.md")
	if err := os.WriteFile(okFile1, []byte("Customer refund requests submitted within 14 days and for 500 CNY are eligible."), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(okFile2, []byte("Nested policy for returns submitted within 14 days up to 500 CNY threshold."), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badFile, []byte("DROP_LITERAL_TRIGGER within 999 CNY strictly disallowed."), 0644); err != nil {
		t.Fatal(err)
	}

	// Mixed pass + strict-gate fail batch: failed file must NOT be written, exit code must be 1.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "batchmock",
		"-strategy", "deep",
		"-gate",
		"-no-cache",
		"-glob", "prompts/**/*.md",
		"-out-dir", "compiled_mixed",
		"-json",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit when one batch file fails -gate")
	}
	var batchDoc struct {
		Total     int `json:"total"`
		Succeeded int `json:"succeeded"`
		Failed    int `json:"failed"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &batchDoc); err != nil {
		t.Fatalf("unmarshal mixed batch JSON: %v\nraw=%s", err, stdout.String())
	}
	if batchDoc.Total != 3 || batchDoc.Succeeded != 2 || batchDoc.Failed != 1 {
		t.Fatalf("unexpected mixed batch counts: %+v raw=%s stderr=%s", batchDoc, stdout.String(), stderr.String())
	}
	if _, statErr := os.Stat(filepath.Join("compiled_mixed", "ok.md")); statErr != nil {
		t.Fatalf("expected passing ok.md written, err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join("compiled_mixed", "sub", "nested.md")); statErr != nil {
		t.Fatalf("expected passing sub/nested.md written, err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join("compiled_mixed", "bad.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed bad.md NOT to be written, statErr=%v", statErr)
	}

	// Remove bad.md and verify clean all-pass exit 0 with preserved relative tree.
	_ = os.Remove(badFile)
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-profile", "batchmock",
		"-strategy", "deep",
		"-gate",
		"-no-cache",
		"-glob", "prompts/**/*.md",
		"-out-dir", "compiled_clean",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected clean batch exit 0, got %d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[OK]") {
		t.Fatalf("expected [OK] lines in text batch stdout, got %s", stdout.String())
	}

	// Verify -diff prints unified line diff on stderr while keeping stdout purely compiled output.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{
		"-strategy", "local",
		"-diff",
		"{\n  \"service\": \"babel\",\n  \"strict\": true\n}",
	}, strings.NewReader(""), false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("diff run failed: code=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "--- original") {
		t.Fatalf("diff output polluted stdout: %s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "--- original") || !strings.Contains(stderr.String(), "+++ compiled") {
		t.Fatalf("expected unified diff on stderr, got:\n%s", stderr.String())
	}

	// Verify shell completions (bash, zsh, powershell succeed; unknown shell exits 1).
	for _, shell := range []string{"bash", "zsh", "powershell"} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI([]string{"-completion", shell}, strings.NewReader(""), false, &stdout, &stderr); code != 0 || stdout.Len() == 0 {
			t.Fatalf("-completion %s failed: code=%d len=%d stderr=%s", shell, code, stdout.Len(), stderr.String())
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"-completion", "unknownshell"}, strings.NewReader(""), false, &stdout, &stderr); code != 1 {
		t.Fatalf("expected -completion unknownshell exit 1, got %d", code)
	}
}

func TestShutdownEndpointAndMethodBoundary(t *testing.T) {
	isolateDomainIntegration(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	listenAddr := ln.Addr().String()
	_ = ln.Close()

	handler, err := newServerHandler(listenAddr)
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}

	var triggered atomic.Int32
	restore := setServerShutdownFunc(func() {
		triggered.Add(1)
	})
	defer restore()

	// GET must return 405 Method Not Allowed.
	getReq := httptest.NewRequest(http.MethodGet, "http://"+listenAddr+"/api/shutdown", nil)
	getReq.Host = listenAddr
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected GET /api/shutdown 405, got %d", getRec.Code)
	}
	if triggered.Load() != 0 {
		t.Fatalf("GET must not trigger shutdown")
	}

	// Cross-origin POST must be blocked by localHTTPGuard.
	crossReq := httptest.NewRequest(http.MethodPost, "http://"+listenAddr+"/api/shutdown", nil)
	crossReq.Host = listenAddr
	crossReq.Header.Set("Origin", "https://evil.example")
	crossRec := httptest.NewRecorder()
	handler.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected cross-origin POST /api/shutdown 403, got %d", crossRec.Code)
	}
	if triggered.Load() != 0 {
		t.Fatalf("cross-origin POST must not trigger shutdown")
	}

	// POST without application/json Content-Type must be rejected with 415.
	noTypeReq := httptest.NewRequest(http.MethodPost, "http://"+listenAddr+"/api/shutdown", nil)
	noTypeReq.Host = listenAddr
	noTypeRec := httptest.NewRecorder()
	handler.ServeHTTP(noTypeRec, noTypeReq)
	if noTypeRec.Code != http.StatusUnsupportedMediaType || triggered.Load() != 0 {
		t.Fatalf("expected missing Content-Type POST /api/shutdown 415, got %d", noTypeRec.Code)
	}

	// Valid loopback JSON POST triggers shutdown callback and returns 200 JSON.
	okReq := httptest.NewRequest(http.MethodPost, "http://"+listenAddr+"/api/shutdown", strings.NewReader("{}"))
	okReq.Host = listenAddr
	okReq.Header.Set("Content-Type", "application/json")
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || !strings.Contains(okRec.Body.String(), `"shutting_down"`) {
		t.Fatalf("expected POST /api/shutdown 200 shutting_down, got code=%d body=%s", okRec.Code, okRec.Body.String())
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for triggered.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if triggered.Load() != 1 {
		t.Fatalf("expected shutdown callback triggered once, got %d", triggered.Load())
	}
}

func TestResolveContainedOutputPathPreventsTraversal(t *testing.T) {
	outDir := t.TempDir()
	okDest, err := resolveContainedOutputPath(outDir, filepath.Join("nested", "prompt.babel.txt"))
	if err != nil || !strings.HasPrefix(okDest, outDir) {
		t.Fatalf("expected valid contained path, got dest=%q err=%v", okDest, err)
	}
	for _, bad := range []string{"..", filepath.Join("..", "escape.txt"), filepath.Join("sub", "..", "..", "escape.txt"), outDir} {
		if _, err := resolveContainedOutputPath(outDir, bad); err == nil {
			t.Fatalf("expected error for escaping path %q", bad)
		}
	}
}
