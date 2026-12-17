package evalrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func babelBinaryForTest(t *testing.T) string {
	t.Helper()
	binary := strings.TrimSpace(os.Getenv("BABEL_TEST_BINARY"))
	if binary == "" {
		t.Skip("set BABEL_TEST_BINARY to a built Babel binary for CLI E2E")
	}
	abs, err := filepath.Abs(binary)
	if err != nil {
		t.Fatalf("resolve BABEL_TEST_BINARY %q: %v", binary, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatalf("stat BABEL_TEST_BINARY %q: %v", abs, err)
	}
	if info.IsDir() {
		t.Fatalf("BABEL_TEST_BINARY %q is a directory", abs)
	}
	return abs
}

func isolatedE2EEnv(home string, extra ...string) []string {
	var env []string
	for _, setting := range os.Environ() {
		key, _, _ := strings.Cut(setting, "=")
		upper := strings.ToUpper(key)
		switch {
		case upper == "HOME",
			upper == "USERPROFILE",
			strings.HasPrefix(upper, "BABEL_"),
			upper == "HTTP_PROXY",
			upper == "HTTPS_PROXY",
			upper == "NO_PROXY",
			upper == "ANTHROPIC_BASE_URL",
			upper == "OPENAI_BASE_URL",
			upper == "GOOGLE_GEMINI_BASE_URL":
			continue
		}
		env = append(env, setting)
	}
	env = append(env, "HOME="+home, "USERPROFILE="+home)
	env = append(env, extra...)
	return env
}

func startManagedBabelServe(t *testing.T, binary, home, workdir, authToken string) (addr string, cmd *exec.Cmd, waitDone chan error, logs func() string) {
	t.Helper()
	cmd = exec.Command(binary, "-serve", "127.0.0.1:0")
	cmd.Dir = workdir
	cmd.Env = isolatedE2EEnv(home, "BABEL_AUTH_TOKEN="+authToken)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		t.Fatalf("start babel -serve: %v", err)
	}

	started := make(chan string, 1)
	readDone := make(chan struct{})
	waitDone = make(chan error, 1)

	var logMu sync.Mutex
	var logBuf strings.Builder
	addrRe := regexp.MustCompile(`http://(127\.0\.0\.1:[1-9][0-9]*)`)

	go func() {
		defer close(readDone)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			logMu.Lock()
			if logBuf.Len() < 64*1024 {
				logBuf.WriteString(line)
				logBuf.WriteByte('\n')
			}
			logMu.Unlock()
			if m := addrRe.FindStringSubmatch(line); len(m) == 2 {
				select {
				case started <- m[1]:
				default:
				}
			}
		}
	}()

	go func() {
		waitDone <- cmd.Wait()
		close(waitDone)
	}()

	logs = func() string {
		logMu.Lock()
		defer logMu.Unlock()
		return logBuf.String()
	}

	var stoppedByTest bool
	t.Cleanup(func() {
		if !stoppedByTest && cmd.Process != nil {
			_ = cmd.Process.Kill()
			select {
			case <-waitDone:
			case <-time.After(3 * time.Second):
			}
		}
		_ = stdout.Close()
		select {
		case <-readDone:
		case <-time.After(time.Second):
		}
	})

	select {
	case addr = <-started:
		// Confirm /healthz is responsive before returning.
		client := &http.Client{Timeout: time.Second}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := client.Get("http://" + addr + "/healthz")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return addr, cmd, waitDone, logs
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("babel -serve at %s did not pass /healthz:\n%s", addr, logs())
	case waitErr := <-waitDone:
		stoppedByTest = true
		t.Fatalf("babel -serve exited early: %v\n%s", waitErr, logs())
	case <-time.After(10 * time.Second):
		t.Fatalf("babel -serve did not report listening address:\n%s", logs())
	}
	return "", nil, nil, nil
}

func TestRealCLIE2EDoctorWrapMCPAndGracefulShutdown(t *testing.T) {
	binary := babelBinaryForTest(t)

	home := t.TempDir()
	workdir := filepath.Join(home, "workspace")
	if err := os.MkdirAll(workdir, 0755); err != nil {
		t.Fatal(err)
	}

	const (
		authToken         = "w31-e2e-admin-secret-token"
		compilerSecretKey = "sk-e2e-compiler-secret-key"
		clientAnthropicID = "sk-ant-client-upstream-key"
	)

	var (
		upstreamMu        sync.Mutex
		anthropicCalls    int
		receivedAnthropic []string
	)
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/messages"):
			// Ensure Babel forwarded the client's own upstream key, never compiler or admin tokens.
			if got := r.Header.Get("x-api-key"); got != clientAnthropicID {
				http.Error(w, fmt.Sprintf("unexpected x-api-key %q", got), http.StatusUnauthorized)
				return
			}
			upstreamMu.Lock()
			anthropicCalls++
			receivedAnthropic = append(receivedAnthropic, string(bodyBytes))
			upstreamMu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			events := []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_e2e_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":42,\"output_tokens\":0}}}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"SSE proxy OK\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for _, ev := range events {
				_, _ = io.WriteString(w, ev)
				if flusher != nil {
					flusher.Flush()
				}
			}
		case strings.HasPrefix(r.URL.Path, "/v1/chat/completions"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(Record{
				"choices": []Record{{"finish_reason": "stop", "message": Record{"content": "ok"}}},
				"usage":   Record{"prompt_tokens": 10, "completion_tokens": 2},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockUpstream.Close()

	// Save isolated configuration into HOME/.babel_config.json via real CLI.
	{
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		saveCmd := exec.CommandContext(ctx, binary,
			"-profile", "e2e",
			"-base-url", mockUpstream.URL+"/v1/chat/completions",
			"-api-key", compilerSecretKey,
			"-model", "mock-compiler",
			"-upstream-anthropic", mockUpstream.URL,
			"-upstream-openai", mockUpstream.URL+"/v1",
			"-upstream-gemini", mockUpstream.URL,
			"-save-config",
		)
		saveCmd.Dir = workdir
		saveCmd.Env = isolatedE2EEnv(home)
		out, err := saveCmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("save-config failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(home, ".babel_config.json")); err != nil {
			t.Fatalf("expected ~/.babel_config.json to be created: %v", err)
		}
	}

	// Start live babel -serve with BABEL_AUTH_TOKEN on an ephemeral port.
	serveAddr, serveCmd, serveWaitDone, serveLogs := startManagedBabelServe(t, binary, home, workdir, authToken)
	serveURL := "http://" + serveAddr

	// 1. babel doctor -serve 127.0.0.1:<port> -json
	t.Run("doctor", func(t *testing.T) {
		auditPath := filepath.Join(home, ".babel_audit_history.json")
		savingsPath := filepath.Join(home, ".babel_savings.json")
		if _, err := os.Stat(auditPath); !os.IsNotExist(err) {
			t.Fatalf("precondition: audit history should not exist before traffic: %v", err)
		}
		if _, err := os.Stat(savingsPath); !os.IsNotExist(err) {
			t.Fatalf("precondition: savings history should not exist before traffic: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "doctor", "-serve", serveAddr, "-json")
		cmd.Dir = workdir
		cmd.Env = isolatedE2EEnv(home, "BABEL_AUTH_TOKEN="+authToken)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("babel doctor failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
		}

		combined := stdout.String() + stderr.String()
		for _, secret := range []string{authToken, compilerSecretKey} {
			if strings.Contains(combined, secret) {
				t.Fatalf("doctor output leaked secret")
			}
		}

		var report struct {
			OK     bool `json:"ok"`
			Checks []struct {
				Name    string `json:"name"`
				Status  string `json:"status"`
				Summary string `json:"summary"`
				Detail  string `json:"detail"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("decode doctor JSON: %v\nraw=%s", err, stdout.String())
		}
		if !report.OK {
			t.Fatalf("expected doctor ok=true, got false: %s", stdout.String())
		}
		byName := make(map[string]struct {
			Status, Summary, Detail string
		}, len(report.Checks))
		for _, chk := range report.Checks {
			byName[chk.Name] = struct{ Status, Summary, Detail string }{chk.Status, chk.Summary, chk.Detail}
		}

		for _, name := range []string{"proxy", "proxy_auth", "upstreams", "state_files"} {
			chk, ok := byName[name]
			if !ok {
				t.Fatalf("missing doctor check %q in %s", name, stdout.String())
			}
			if chk.Status != "pass" {
				t.Fatalf("doctor check %q expected pass, got %q (summary=%q detail=%q)", name, chk.Status, chk.Summary, chk.Detail)
			}
		}
		if !strings.Contains(byName["proxy"].Summary, serveAddr) {
			t.Fatalf("doctor proxy check should mention %s, got %q", serveAddr, byName["proxy"].Summary)
		}
		upDetail := byName["upstreams"].Detail
		for _, want := range []string{"anthropic=显式配置(", "openai-chat=显式配置(", "gemini=显式配置("} {
			if !strings.Contains(upDetail, want) {
				t.Fatalf("doctor upstreams detail missing %q: %q", want, upDetail)
			}
		}

		// Verify read-only state_files: doctor did not create history/savings files.
		if _, err := os.Stat(auditPath); !os.IsNotExist(err) {
			t.Fatalf("doctor created audit history file %s unexpectedly", auditPath)
		}
		if _, err := os.Stat(savingsPath); !os.IsNotExist(err) {
			t.Fatalf("doctor created savings file %s unexpectedly", savingsPath)
		}
	})

	// 2. babel wrap -serve 127.0.0.1:<port> -- /bin/sh -c 'echo "$ANTHROPIC_BASE_URL|$NO_PROXY"'
	t.Run("wrap", func(t *testing.T) {
		runtimeDir := filepath.Join(home, ".babel_runtime")
		beforeRuntime, err := os.ReadDir(runtimeDir)
		if err != nil {
			t.Fatalf("read runtime dir %s: %v", runtimeDir, err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary,
			"wrap", "-serve", serveAddr, "--",
			"/bin/sh", "-c", `echo "$ANTHROPIC_BASE_URL|$NO_PROXY"`,
		)
		cmd.Dir = workdir
		// Provide HTTP_PROXY so wrap injects loopback bypasses into NO_PROXY.
		cmd.Env = isolatedE2EEnv(home, "HTTP_PROXY=http://127.0.0.1:19999")
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("babel wrap failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
		}

		wantLine := serveURL + "|127.0.0.1,localhost"
		if strings.TrimSpace(stdout.String()) != wantLine {
			t.Fatalf("wrap child env mismatch: got %q, want %q (stderr=%s)", strings.TrimSpace(stdout.String()), wantLine, stderr.String())
		}
		if !strings.Contains(stderr.String(), "复用运行中代理") && !strings.Contains(stderr.String(), "reusing proxy") {
			t.Fatalf("expected wrap to reuse running proxy, stderr=%s", stderr.String())
		}

		workEntries, err := os.ReadDir(workdir)
		if err != nil {
			t.Fatalf("read workdir: %v", err)
		}
		if len(workEntries) != 0 {
			t.Fatalf("wrap left unexpected files in workdir: %v", workEntries)
		}
		afterRuntime, err := os.ReadDir(runtimeDir)
		if err != nil {
			t.Fatalf("read runtime dir after wrap: %v", err)
		}
		if len(afterRuntime) != len(beforeRuntime) {
			t.Fatalf("wrap changed runtime proof file count: before=%d after=%d", len(beforeRuntime), len(afterRuntime))
		}
	})

	// 3. babel mcp -timeout 5s over real stdin/stdout pipes
	t.Run("mcp", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "mcp", "-timeout", "5s")
		cmd.Dir = workdir
		cmd.Env = isolatedE2EEnv(home)

		stdinPipe, err := cmd.StdinPipe()
		if err != nil {
			t.Fatalf("StdinPipe: %v", err)
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("StdoutPipe: %v", err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		if err := cmd.Start(); err != nil {
			t.Fatalf("start babel mcp: %v", err)
		}

		reader := bufio.NewReader(stdoutPipe)
		sendLine := func(v any) {
			t.Helper()
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stdinPipe.Write(append(data, '\n')); err != nil {
				t.Fatalf("write MCP request: %v", err)
			}
		}
		readResp := func() map[string]any {
			t.Helper()
			lineCh := make(chan string, 1)
			errCh := make(chan error, 1)
			go func() {
				line, err := reader.ReadString('\n')
				if err != nil {
					errCh <- err
					return
				}
				lineCh <- line
			}()
			select {
			case err := <-errCh:
				t.Fatalf("read MCP response: %v (stderr=%s)", err, stderr.String())
			case line := <-lineCh:
				var out map[string]any
				if err := json.Unmarshal([]byte(line), &out); err != nil {
					t.Fatalf("decode MCP JSON line %q: %v", line, err)
				}
				return out
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for MCP response (stderr=%s)", stderr.String())
			}
			return nil
		}

		// initialize
		sendLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params":  map[string]any{"protocolVersion": "2024-11-05", "clientInfo": map[string]any{"name": "w31-e2e"}},
		})
		initResp := readResp()
		initRes := object(initResp["result"])
		if initResp["error"] != nil || textValue(object(initRes["serverInfo"])["name"]) != "babel-compiler" {
			t.Fatalf("unexpected MCP initialize response: %v", initResp)
		}

		// notifications/initialized must emit no response line
		sendLine(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

		// tools/list
		sendLine(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
		listResp := readResp()
		tools := array(object(listResp["result"])["tools"])
		toolNames := make(map[string]bool, len(tools))
		for _, item := range tools {
			toolNames[textValue(object(item)["name"])] = true
		}
		for _, want := range []string{"babel_compile", "babel_analyze", "babel_validate", "babel_proxy_status"} {
			if !toolNames[want] {
				t.Fatalf("tools/list missing %q: %v", want, listResp)
			}
		}

		// tools/call babel_compile local strategy
		prettyJSON := "{\n  \"service\": \"babel-proxy\",\n  \"listen\": \"127.0.0.1\",\n  \"port\": 8080,\n  \"strict_gate\": true,\n  \"features\": [\n    \"tool-compaction\",\n    \"mcp-stdio\",\n    \"roi-ledger\"\n  ]\n}"
		sendLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":           prettyJSON,
					"strategy":       "local",
					"token_encoding": "o200k_base",
				},
			},
		})
		compileResp := readResp()
		if compileResp["error"] != nil {
			t.Fatalf("local babel_compile returned RPC error: %v", compileResp)
		}
		compileResult := object(compileResp["result"])
		if isErr, _ := compileResult["isError"].(bool); isErr {
			t.Fatalf("local babel_compile returned isError=true: %v", compileResult)
		}
		content := array(compileResult["content"])
		if len(content) == 0 {
			t.Fatalf("local babel_compile missing content: %v", compileResult)
		}
		var compilePayload map[string]any
		if err := json.Unmarshal([]byte(textValue(object(content[0])["text"])), &compilePayload); err != nil {
			t.Fatalf("decode babel_compile tool payload: %v", err)
		}
		if strings.TrimSpace(textValue(compilePayload["compiled"])) == "" {
			t.Fatalf("expected non-empty compiled text in %v", compilePayload)
		}
		stats := object(compilePayload["stats"])
		origTok, _ := stats["original_tokens"].(float64)
		compTok, _ := stats["compiled_tokens"].(float64)
		if origTok <= compTok {
			t.Fatalf("expected local compaction savings (orig=%.0f, comp=%.0f)", origTok, compTok)
		}

		// tools/call invalid arg error handling (-32602)
		sendLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     "hello world",
					"strategy": "invalid-strategy-e2e",
				},
			},
		})
		invalidResp := readResp()
		rpcErr := object(invalidResp["error"])
		if rpcErr == nil {
			t.Fatalf("expected JSON-RPC error for invalid strategy, got %v", invalidResp)
		}
		if code, _ := rpcErr["code"].(float64); int(code) != -32602 {
			t.Fatalf("expected -32602 error code, got %v", rpcErr)
		}

		// Shutdown cleanly on stdin EOF.
		if err := stdinPipe.Close(); err != nil {
			t.Fatalf("close MCP stdin: %v", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("babel mcp exited with error after EOF: %v\nstderr=%s", err, stderr.String())
		}
	})

	// 4. Full HTTP lifecycle with BABEL_AUTH_TOKEN + SIGTERM graceful shutdown + persisted files verification
	t.Run("http_lifecycle_and_sigterm_persistence", func(t *testing.T) {
		httpClient := &http.Client{Timeout: 5 * time.Second}

		// 4a. Unauthenticated /api/config -> 401
		unauthResp, err := httpClient.Get(serveURL + "/api/config")
		if err != nil {
			t.Fatalf("GET /api/config: %v", err)
		}
		_ = unauthResp.Body.Close()
		if unauthResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 on unauthenticated /api/config, got %d", unauthResp.StatusCode)
		}

		// 4b. /v1/messages Anthropic SSE proxy request -> 200 (BABEL_AUTH_TOKEN does NOT block /v1/*)
		oldToolOutput := "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"service\": \"e2e-check\",\n  \"items\": [\n    {\"id\": \"row-1\", \"note\": \"historical output that should compact cleanly\"},\n    {\"id\": \"row-2\", \"note\": \"second row for guaranteed synchronous token savings\"}\n  ]\n}\n"
		anthBody := map[string]any{
			"model":      "claude-sonnet-4",
			"max_tokens": 64,
			"stream":     true,
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_1", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": oldToolOutput}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_2", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_2", "content": "ok step 2"}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_3", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_3", "content": "ok step 3"}}},
				map[string]any{"role": "user", "content": "Summarize the tool outputs."},
			},
		}
		rawBody, err := json.Marshal(anthBody)
		if err != nil {
			t.Fatal(err)
		}
		proxyReq, err := http.NewRequest(http.MethodPost, serveURL+"/v1/messages", bytes.NewReader(rawBody))
		if err != nil {
			t.Fatal(err)
		}
		proxyReq.Header.Set("Content-Type", "application/json")
		proxyReq.Header.Set("x-api-key", clientAnthropicID)
		proxyReq.Header.Set("anthropic-version", "2023-06-01")

		proxyResp, err := httpClient.Do(proxyReq)
		if err != nil {
			t.Fatalf("POST /v1/messages: %v", err)
		}
		sseBytes, readErr := io.ReadAll(proxyResp.Body)
		_ = proxyResp.Body.Close()
		if readErr != nil {
			t.Fatalf("read /v1/messages SSE body: %v", readErr)
		}
		if proxyResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on /v1/messages, got %d: %s", proxyResp.StatusCode, sseBytes)
		}
		if !strings.Contains(string(sseBytes), "SSE proxy OK") {
			t.Fatalf("expected SSE body to contain upstream delta, got: %s", sseBytes)
		}

		upstreamMu.Lock()
		gotCalls := anthropicCalls
		upstreamMu.Unlock()
		if gotCalls != 1 {
			t.Fatalf("expected 1 upstream /v1/messages call, got %d", gotCalls)
		}

		// 4c. /api/history with X-Babel-Auth-Token -> 200 containing the recorded request
		var foundHistory bool
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			histReq, err := http.NewRequest(http.MethodGet, serveURL+"/api/history?page_size=20", nil)
			if err != nil {
				t.Fatal(err)
			}
			histReq.Header.Set("X-Babel-Auth-Token", authToken)
			histResp, err := httpClient.Do(histReq)
			if err != nil {
				t.Fatalf("GET /api/history: %v", err)
			}
			histBody, _ := io.ReadAll(histResp.Body)
			_ = histResp.Body.Close()
			if histResp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200 on authenticated /api/history, got %d: %s", histResp.StatusCode, histBody)
			}
			var parsed struct {
				Entries []struct {
					ID             string `json:"id"`
					Protocol       string `json:"protocol"`
					Decision       string `json:"decision"`
					UpstreamStatus int    `json:"upstream_status"`
					SavedTokens    int    `json:"saved_tokens"`
				} `json:"entries"`
			}
			if err := json.Unmarshal(histBody, &parsed); err != nil {
				t.Fatalf("decode /api/history: %v", err)
			}
			for _, e := range parsed.Entries {
				if e.Protocol == "anthropic" && e.UpstreamStatus == http.StatusOK && e.SavedTokens > 0 {
					foundHistory = true
					break
				}
			}
			if foundHistory {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if !foundHistory {
			t.Fatalf("recorded anthropic request not found in /api/history")
		}

		// 4d. Send SIGTERM for graceful shutdown and verify clean exit + flushed files on disk
		if err := serveCmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("send SIGTERM to babel -serve: %v", err)
		}
		select {
		case waitErr := <-serveWaitDone:
			if waitErr != nil {
				t.Fatalf("babel -serve did not exit cleanly on SIGTERM: %v\n%s", waitErr, serveLogs())
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for babel -serve SIGTERM graceful shutdown:\n%s", serveLogs())
		}

		// Verify no orphan wrap instance proof files remain after graceful shutdown.
		runtimeDir := filepath.Join(home, ".babel_runtime")
		runtimeEntries, err := os.ReadDir(runtimeDir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read runtime dir after shutdown: %v", err)
		}
		for _, entry := range runtimeEntries {
			if strings.HasPrefix(entry.Name(), "instance-") {
				t.Fatalf("orphan instance proof file left after shutdown: %s", entry.Name())
			}
		}

		// Verify persisted audit_history JSON on disk loads cleanly with saved record intact.
		auditBytes, err := os.ReadFile(filepath.Join(home, ".babel_audit_history.json"))
		if err != nil {
			t.Fatalf("read persisted audit history: %v", err)
		}
		var auditDoc struct {
			SchemaVersion string            `json:"schema_version"`
			Blobs         map[string]string `json:"blobs"`
			Entries       []struct {
				ID             string `json:"id"`
				Protocol       string `json:"protocol"`
				Decision       string `json:"decision"`
				UpstreamStatus int    `json:"upstream_status"`
				SavedTokens    int    `json:"saved_tokens"`
				OrigHash       string `json:"orig_hash"`
				CompHash       string `json:"comp_hash"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(auditBytes, &auditDoc); err != nil {
			t.Fatalf("decode persisted audit history JSON: %v", err)
		}
		if auditDoc.SchemaVersion != "audit-history-v1" || len(auditDoc.Entries) == 0 {
			t.Fatalf("unexpected persisted audit history header/entries: schema=%q count=%d", auditDoc.SchemaVersion, len(auditDoc.Entries))
		}
		var persistedOK bool
		for _, e := range auditDoc.Entries {
			if e.Protocol == "anthropic" && e.UpstreamStatus == http.StatusOK && e.SavedTokens > 0 {
				if e.OrigHash != "" && auditDoc.Blobs[e.OrigHash] != "" {
					persistedOK = true
					break
				}
			}
		}
		if !persistedOK {
			t.Fatalf("persisted audit history missing expected anthropic record with blob: %s", auditBytes)
		}

		// Verify persisted savings_history JSON on disk loads cleanly with saved bucket intact.
		savingsBytes, err := os.ReadFile(filepath.Join(home, ".babel_savings.json"))
		if err != nil {
			t.Fatalf("read persisted savings history: %v", err)
		}
		var savingsDoc struct {
			SchemaVersion string `json:"schema_version"`
			Buckets       map[string]struct {
				ProxyOrig   int64 `json:"proxy_orig"`
				ProxySaved  int64 `json:"proxy_saved"`
				ProxyEvents int64 `json:"proxy_events"`
			} `json:"buckets"`
		}
		if err := json.Unmarshal(savingsBytes, &savingsDoc); err != nil {
			t.Fatalf("decode persisted savings history JSON: %v", err)
		}
		if savingsDoc.SchemaVersion != "savings-v2" || len(savingsDoc.Buckets) == 0 {
			t.Fatalf("unexpected persisted savings file: schema=%q buckets=%d", savingsDoc.SchemaVersion, len(savingsDoc.Buckets))
		}
		var totalProxySaved, totalProxyEvents int64
		for _, b := range savingsDoc.Buckets {
			totalProxySaved += b.ProxySaved
			totalProxyEvents += b.ProxyEvents
		}
		if totalProxyEvents < 1 || totalProxySaved <= 0 {
			t.Fatalf("expected persisted savings proxy events >= 1 and saved > 0, got events=%d saved=%d", totalProxyEvents, totalProxySaved)
		}
	})
}

func TestRealCLIE2EV23Subcommands(t *testing.T) {
	binary := babelBinaryForTest(t)
	home := t.TempDir()
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0755); err != nil {
		t.Fatal(err)
	}

	runCLI := func(t *testing.T, extraEnv []string, args ...string) (string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = workdir
		cmd.Env = isolatedE2EEnv(home, extraEnv...)
		cmd.Stdin = bytes.NewReader(nil)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("babel %v failed: %v\nstdout=%s\nstderr=%s", args, err, stdout.String(), stderr.String())
		}
		return stdout.String(), stderr.String()
	}

	t.Run("bare_babel_prints_help_and_exits_0", func(t *testing.T) {
		stdout, stderr := runCLI(t, nil)
		if stderr != "" {
			t.Fatalf("bare babel unexpected stderr: %q", stderr)
		}
		for _, want := range []string{"Usage:", "init", "serve", "status", "config", "cache", "version"} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("bare babel help missing %q:\n%s", want, stdout)
			}
		}
	})

	t.Run("version", func(t *testing.T) {
		stdout, _ := runCLI(t, nil, "version")
		if !strings.Contains(strings.ToLower(stdout), "babel") {
			t.Fatalf("babel version unexpected output: %q", stdout)
		}
		jsonOut, _ := runCLI(t, nil, "version", "--json")
		doc, err := DecodeRecord([]byte(strings.TrimSpace(jsonOut)))
		if err != nil {
			t.Fatalf("decode babel version --json: %v\n%s", err, jsonOut)
		}
		for _, field := range []string{"version", "goos", "goarch", "go_version"} {
			if !nonempty(doc[field]) {
				t.Fatalf("babel version --json missing %q: %v", field, doc)
			}
		}
	})

	t.Run("init_yes_local_only", func(t *testing.T) {
		jsonOut, _ := runCLI(t, nil,
			"init", "--yes", "--preset", "local_only", "--skip-probe",
			"--upstream-anthropic", "https://api.anthropic.com",
			"--upstream-openai", "https://api.openai.com/v1",
			"--upstream-gemini", "https://generativelanguage.googleapis.com",
			"--json",
		)
		doc, err := DecodeRecord([]byte(strings.TrimSpace(jsonOut)))
		if err != nil {
			t.Fatalf("decode babel init --json: %v\n%s", err, jsonOut)
		}
		if textValue(doc["strategy_preset"]) != "local_only" && textValue(doc["preset"]) != "local_only" {
			// Verify directly in persisted config file as well.
			t.Logf("init JSON output: %s", jsonOut)
		}
		cfgBytes, err := os.ReadFile(filepath.Join(home, ".babel_config.json"))
		if err != nil {
			t.Fatalf("expected ~/.babel_config.json after babel init: %v", err)
		}
		cfgDoc, err := DecodeRecord(cfgBytes)
		if err != nil {
			t.Fatalf("decode ~/.babel_config.json: %v", err)
		}
		active := textValue(cfgDoc["active_profile"])
		profiles := object(cfgDoc["profiles"])
		prof := object(profiles[active])
		if textValue(prof["strategy_preset"]) != "local_only" {
			t.Fatalf("expected active profile %q strategy_preset=local_only, got %v", active, prof)
		}
	})

	t.Run("config", func(t *testing.T) {
		pathOut, _ := runCLI(t, nil, "config", "path", "--json")
		pathDoc, err := DecodeRecord([]byte(strings.TrimSpace(pathOut)))
		if err != nil {
			t.Fatalf("decode babel config path --json: %v\n%s", err, pathOut)
		}
		if !strings.Contains(textValue(pathDoc["config_path"])+textValue(pathDoc["path"]), ".babel_config.json") {
			t.Fatalf("unexpected babel config path output: %s", pathOut)
		}

		showOut, _ := runCLI(t, nil, "config", "show", "--json")
		if _, err := DecodeRecord([]byte(strings.TrimSpace(showOut))); err != nil {
			t.Fatalf("decode babel config show --json: %v\n%s", err, showOut)
		}

		profilesOut, _ := runCLI(t, nil, "config", "profiles", "--json")
		if _, err := DecodeRecord([]byte(strings.TrimSpace(profilesOut))); err != nil {
			t.Fatalf("decode babel config profiles --json: %v\n%s", err, profilesOut)
		}

		domainsOut, _ := runCLI(t, nil, "config", "domains", "--json")
		if _, err := DecodeRecord([]byte(strings.TrimSpace(domainsOut))); err != nil {
			t.Fatalf("decode babel config domains --json: %v\n%s", err, domainsOut)
		}

		_, _ = runCLI(t, nil, "config", "set", "--profile", "v23-test", "--preset", "instant", "--upstream-openai", "https://api.openai.com/v1")
		showUpdated, _ := runCLI(t, nil, "config", "show", "--profile", "v23-test", "--json")
		if !strings.Contains(showUpdated, "instant") {
			t.Fatalf("expected babel config show to reflect preset=instant after config set, got:\n%s", showUpdated)
		}
	})

	t.Run("cache", func(t *testing.T) {
		statsOut, _ := runCLI(t, nil, "cache", "stats", "--json")
		if _, err := DecodeRecord([]byte(strings.TrimSpace(statsOut))); err != nil {
			t.Fatalf("decode babel cache stats --json: %v\n%s", err, statsOut)
		}
		clearOut, _ := runCLI(t, nil, "cache", "clear", "--json")
		if _, err := DecodeRecord([]byte(strings.TrimSpace(clearOut))); err != nil {
			t.Fatalf("decode babel cache clear --json: %v\n%s", err, clearOut)
		}
	})

	t.Run("status_against_running_server", func(t *testing.T) {
		const authToken = "v23-status-auth-token"
		serveAddr, serveCmd, serveWaitDone, serveLogs := startManagedBabelServe(t, binary, home, workdir, authToken)

		statusOut, _ := runCLI(t, []string{"BABEL_AUTH_TOKEN=" + authToken}, "status", "-serve", serveAddr, "--json")
		statusDoc, err := DecodeRecord([]byte(strings.TrimSpace(statusOut)))
		if err != nil {
			t.Fatalf("decode babel status --json: %v\n%s", err, statusOut)
		}
		if strings.Contains(statusOut, authToken) {
			t.Fatalf("babel status output leaked auth token")
		}
		if !strings.Contains(statusOut, serveAddr) {
			t.Fatalf("babel status --json expected target address %s, got: %v", serveAddr, statusDoc)
		}

		if err := serveCmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("SIGTERM babel -serve: %v", err)
		}
		select {
		case waitErr := <-serveWaitDone:
			if waitErr != nil {
				t.Fatalf("babel -serve exited with error on SIGTERM: %v\n%s", waitErr, serveLogs())
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for babel -serve shutdown:\n%s", serveLogs())
		}
	})
}
