package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAPICompileABEvalCompileOnlyAndAuthGuard(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Coding agent: inspect callers via `read_file`; NEVER run `git push --force`; run `go test -race ./...`")
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                  "main",
				APIKey:                "sk-compiler-only",
				BaseURL:               compilerSrv.URL,
				Model:                 "deepseek-chat",
				TokenEncoding:         "o200k_base",
				ConsumerInputUSDPer1M: 3.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. BABEL_AUTH_TOKEN enforcement.
	t.Setenv("BABEL_AUTH_TOKEN", "top-secret-mgmt-token")
	reqNoAuth := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", strings.NewReader(`{"text":"hello"}`))
	reqNoAuth.Header.Set("Content-Type", "application/json")
	recNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when BABEL_AUTH_TOKEN missing, got %d: %s", recNoAuth.Code, recNoAuth.Body.String())
	}

	// 2. Method guard.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/compile/ab-eval", nil)
	reqGet.Header.Set("X-Babel-Auth-Token", "top-secret-mgmt-token")
	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d", recGet.Code)
	}

	// 3. Reject env:VAR in HTTP upstream_api_key.
	reqEnvKey := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", strings.NewReader(`{"text":"hello","run_upstream":true,"upstream_api_key":"env:OPENAI_API_KEY"}`))
	reqEnvKey.Header.Set("Content-Type", "application/json")
	reqEnvKey.Header.Set("Authorization", "Bearer top-secret-mgmt-token")
	recEnvKey := httptest.NewRecorder()
	mux.ServeHTTP(recEnvKey, reqEnvKey)
	if recEnvKey.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting env:VAR over HTTP, got %d: %s", recEnvKey.Code, recEnvKey.Body.String())
	}

	// 4. Valid compile-only request (run_upstream=false).
	promptText := "You are an autonomous coding assistant working on this Go repository. Before editing any file, always inspect callers using `read_file`. You MUST NOT run `git push --force` under any circumstances. Always run `go test -race ./...` to verify changes."
	payload, _ := json.Marshal(abEvalRequest{
		Text:        promptText,
		Domain:      "code",
		Profile:     "main",
		RunUpstream: false,
	})
	reqOK := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(payload))
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set("X-Babel-Auth-Token", "top-secret-mgmt-token")
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var res abEvalResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if res.Original != promptText || res.Compiled == "" {
		t.Fatalf("unexpected original/compiled fields: %+v", res)
	}
	if res.OrigTokens <= res.CompTokens || res.SavedTokens <= 0 || res.SavedPct <= 0 {
		t.Fatalf("expected positive token savings, got orig=%d comp=%d saved=%d pct=%v", res.OrigTokens, res.CompTokens, res.SavedTokens, res.SavedPct)
	}
	if res.Validation == nil || res.Validation.Status != "passed" || res.Validation.Summary == "" {
		t.Fatalf("expected passed validation with summary, got %+v", res.Validation)
	}
	if res.UpstreamRan {
		t.Fatalf("expected upstream_ran=false when run_upstream=false")
	}
}

func TestAPICompileABEvalLiveTwoArmOpenAIAnthropicGemini(t *testing.T) {
	protocols := []struct {
		name     string
		authHdr  string
		wantAuth string
	}{
		{name: "openai", authHdr: "Authorization", wantAuth: "Bearer sk-upstream-live-key"},
		{name: "anthropic", authHdr: "x-api-key", wantAuth: "sk-upstream-live-key"},
		{name: "gemini", authHdr: "x-goog-api-key", wantAuth: "sk-upstream-live-key"},
	}

	for _, tc := range protocols {
		t.Run(tc.name, func(t *testing.T) {
			isolateProxyState(t)
			isolateCompilerState(t)

			const compilerKey = "sk-compiler-role2-secret"
			const upstreamKey = "sk-upstream-live-key"
			const origPrompt = "You are a helpful coding assistant working in this workspace. Always inspect callers via `read_file` before making edits. You MUST NOT run `git push --force` without explicit confirmation. Always run `go test -race ./...` before reporting done."
			const compPrompt = "Coding agent: inspect callers via `read_file`; MUST NOT `git push --force` without confirmation; run `go test -race ./...` before done"

			compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body compilerRequestBody
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body.Messages[0].Content == verifyGatePrompt {
					writeModelContent(w, `{"pass":true,"missing":[]}`)
					return
				}
				writeModelContent(w, compPrompt)
			}))
			defer compilerSrv.Close()

			var mu sync.Mutex
			var seenContexts []string
			var seenAuthHeaders []string
			upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authVal := r.Header.Get(tc.authHdr)
				if strings.Contains(authVal, compilerKey) {
					t.Errorf("upstream leaked Role-2 compiler key!")
				}
				var raw map[string]any
				_ = json.NewDecoder(r.Body).Decode(&raw)

				var sysCtx string
				switch tc.name {
				case "anthropic":
					sysCtx, _ = raw["system"].(string)
				case "gemini":
					si, _ := raw["systemInstruction"].(map[string]any)
					parts, _ := si["parts"].([]any)
					if len(parts) > 0 {
						p0, _ := parts[0].(map[string]any)
						sysCtx, _ = p0["text"].(string)
					}
				default:
					msgs, _ := raw["messages"].([]any)
					if len(msgs) > 0 {
						m0, _ := msgs[0].(map[string]any)
						sysCtx, _ = m0["content"].(string)
					}
				}
				mu.Lock()
				seenContexts = append(seenContexts, sysCtx)
				seenAuthHeaders = append(seenAuthHeaders, authVal)
				mu.Unlock()

				isOrig := sysCtx == origPrompt
				promptTok := 30
				reply := "Rules: inspect callers via `read_file`, never run `git push --force`, and run `go test -race ./...`."
				if isOrig {
					promptTok = 85
				}

				w.Header().Set("Content-Type", "application/json")
				switch tc.name {
				case "anthropic":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"content": []map[string]any{{"type": "text", "text": reply}},
						"usage":   map[string]any{"input_tokens": promptTok, "output_tokens": 22},
					})
				case "gemini":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"candidates": []map[string]any{{
							"content": map[string]any{"parts": []map[string]any{{"text": reply}}},
						}},
						"usageMetadata": map[string]any{"promptTokenCount": promptTok, "candidatesTokenCount": 22},
					})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"choices": []map[string]any{{
							"finish_reason": "stop",
							"message":       map[string]any{"role": "assistant", "content": reply},
						}},
						"usage": map[string]any{"prompt_tokens": promptTok, "completion_tokens": 22},
					})
				}
			}))
			defer upstreamSrv.Close()

			if err := writeConfigFile(Config{
				ActiveProfile: "main",
				Profiles: map[string]Profile{
					"main": {
						Name:                  "main",
						APIKey:                compilerKey,
						BaseURL:               compilerSrv.URL,
						Model:                 "deepseek-chat",
						TokenEncoding:         "o200k_base",
						ConsumerInputUSDPer1M: 5.0,
					},
				},
			}); err != nil {
				t.Fatal(err)
			}

			payload, _ := json.Marshal(abEvalRequest{
				Text:             origPrompt,
				Domain:           "code",
				Question:         "What are the required checks and forbidden commands?",
				UpstreamProtocol: tc.name,
				UpstreamURL:      upstreamSrv.URL,
				UpstreamModel:    "test-model",
				UpstreamAPIKey:   upstreamKey,
				RunUpstream:      true,
			})
			req := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			newServerMux().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("protocol %s failed with status %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			var res abEvalResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("decode error: %v", err)
			}
			if !res.UpstreamRan || res.UpstreamError != "" {
				t.Fatalf("expected upstream_ran=true with no error, got ran=%v err=%q", res.UpstreamRan, res.UpstreamError)
			}
			if res.OrigPromptTokens == nil || *res.OrigPromptTokens != 85 || res.CompPromptTokens == nil || *res.CompPromptTokens != 30 {
				t.Fatalf("unexpected upstream prompt token usage: orig=%v comp=%v", res.OrigPromptTokens, res.CompPromptTokens)
			}
			if res.OverlapScore == nil || *res.OverlapScore != 1.0 {
				t.Fatalf("expected overlap_score=1.0 for identical replies, got %v", res.OverlapScore)
			}
			if res.NetUSDDelta == nil || *res.NetUSDDelta <= 0 {
				t.Fatalf("expected positive net_usd_delta, got %v", res.NetUSDDelta)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(seenContexts) != 2 {
				t.Fatalf("expected 2 independent upstream calls, got %d", len(seenContexts))
			}
			for _, h := range seenAuthHeaders {
				if h != tc.wantAuth {
					t.Fatalf("protocol %s auth header mismatch: got %q want %q", tc.name, h, tc.wantAuth)
				}
			}
			sawOrig, sawComp := false, false
			for _, c := range seenContexts {
				if c == origPrompt {
					sawOrig = true
				}
				if c == compPrompt {
					sawComp = true
				}
			}
			if !sawOrig || !sawComp {
				t.Fatalf("expected one Arm A (original) and one Arm B (compiled) request, got %q", seenContexts)
			}
		})
	}
}

func TestAPICompileABEvalNeverBorrowsCompilerKeyOrLeaksSecretAndBlocksSSRF(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	const compilerKey = "sk-role2-compiler-secret-12345"
	const evalSecret = "custom-eval-secret-xyz987"

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Rules: verify `read_file`; NEVER `git reset --hard`")
	}))
	defer compilerSrv.Close()

	// Upstream server echoes back Authorization header on 401 to verify strict redaction.
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if strings.Contains(auth, compilerKey) {
			t.Errorf("CRITICAL: Role-2 compiler key was borrowed for Role-1 upstream request!")
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid token: " + auth))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:          "main",
				APIKey:        compilerKey,
				BaseURL:       compilerSrv.URL,
				Model:         "deepseek-chat",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	prompt := "Always use `read_file` before editing code and NEVER run `git reset --hard` in this repository."

	// 1. Missing upstream URL must NOT fall back to compiler BaseURL.
	p1, _ := json.Marshal(abEvalRequest{Text: prompt, RunUpstream: true, UpstreamProtocol: "openai"})
	r1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(p1))
	req1.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(r1, req1)
	var res1 abEvalResponse
	_ = json.Unmarshal(r1.Body.Bytes(), &res1)
	if res1.UpstreamRan || !strings.Contains(res1.UpstreamError, "未配置") {
		t.Fatalf("expected unconfigured upstream error without compiler fallback, got %+v", res1)
	}

	// 2. Upstream 401 echoing secret must be scrubbed from upstream_error.
	p2, _ := json.Marshal(abEvalRequest{
		Text:             prompt,
		RunUpstream:      true,
		UpstreamProtocol: "openai",
		UpstreamURL:      upstreamSrv.URL,
		UpstreamAPIKey:   evalSecret,
	})
	r2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(p2))
	req2.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(r2, req2)
	if strings.Contains(r2.Body.String(), evalSecret) || strings.Contains(r2.Body.String(), compilerKey) {
		t.Fatalf("API response leaked secret key: %s", r2.Body.String())
	}
	var res2 abEvalResponse
	_ = json.Unmarshal(r2.Body.Bytes(), &res2)
	if res2.UpstreamRan || res2.UpstreamError == "" {
		t.Fatalf("expected upstream_error on 401, got %+v", res2)
	}

	// 3. SSRF cloud metadata URL must be blocked.
	p3, _ := json.Marshal(abEvalRequest{
		Text:             prompt,
		RunUpstream:      true,
		UpstreamProtocol: "openai",
		UpstreamURL:      "http://169.254.169.254/latest/meta-data",
		UpstreamAPIKey:   evalSecret,
	})
	r3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(p3))
	req3.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(r3, req3)
	var res3 abEvalResponse
	_ = json.Unmarshal(r3.Body.Bytes(), &res3)
	if res3.UpstreamRan || !strings.Contains(res3.UpstreamError, "出站安全校验") {
		t.Fatalf("expected SSRF metadata URL blocked, got %+v", res3)
	}
}

func TestCLIEvalLiveReadsKeyFromEnvOnlyAndNeverPrintsSecret(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	const evalSecret = "sk-cli-eval-env-only-secret-42"
	t.Setenv("MY_CUSTOM_UPSTREAM_KEY", evalSecret)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Rules: read via `read_file`; NEVER `git reset --hard`")
	}))
	defer compilerSrv.Close()

	var receivedAuth string
	var authMu sync.Mutex
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		receivedAuth = r.Header.Get("Authorization")
		authMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "Use `read_file` and never run `git reset --hard`."},
			}},
			"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 12},
		})
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:          "main",
				APIKey:        "sk-compiler-key",
				BaseURL:       compilerSrv.URL,
				Model:         "deepseek-chat",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	promptFile := filepath.Join(tmpDir, "prompt.md")
	promptBody := "Always inspect source files with `read_file` before making edits, and NEVER run `git reset --hard` under any condition."
	if err := os.WriteFile(promptFile, []byte(promptBody), 0644); err != nil {
		t.Fatal(err)
	}

	// JSON mode via runCLI subcommand routing.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"eval", "--live",
		"--file", promptFile,
		"--question", "What commands are forbidden?",
		"--upstream-protocol", "openai",
		"--upstream-url", upstreamSrv.URL,
		"--upstream-model", "gpt-4o-mini",
		"--upstream-key-env", "MY_CUSTOM_UPSTREAM_KEY",
		"--json",
	}, nil, true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel eval --live failed: code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if strings.Contains(stdout.String(), evalSecret) || strings.Contains(stderr.String(), evalSecret) {
		t.Fatalf("CLI output leaked upstream API key!")
	}
	authMu.Lock()
	gotAuth := receivedAuth
	authMu.Unlock()
	if gotAuth != "Bearer "+evalSecret {
		t.Fatalf("expected upstream to receive env key, got %q", gotAuth)
	}
	var res abEvalResponse
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("invalid CLI eval JSON: %v\n%s", err, stdout.String())
	}
	if !res.UpstreamRan || res.OverlapScore == nil || *res.OverlapScore != 1.0 {
		t.Fatalf("unexpected CLI eval result: %+v", res)
	}

	// Human readable output + help routing checks.
	var hOut, hErr bytes.Buffer
	if code := runCLI([]string{"help", "prewarm"}, nil, true, &hOut, &hErr); code != 0 || !strings.Contains(hOut.String(), "babel prewarm") {
		t.Fatalf("babel help prewarm failed: code=%d out=%s", code, hOut.String())
	}
	hOut.Reset()
	hErr.Reset()
	if code := runCLI([]string{"help", "eval"}, nil, true, &hOut, &hErr); code != 0 || !strings.Contains(hOut.String(), "babel eval") {
		t.Fatalf("babel help eval failed: code=%d out=%s", code, hOut.String())
	}
}

func TestComputeReplyOverlapScoreBilingual(t *testing.T) {
	if got := computeReplyOverlapScore("same reply", "same reply"); got != 1.0 {
		t.Fatalf("identical replies should score 1.0, got %v", got)
	}
	if got := computeReplyOverlapScore("", "non-empty"); got != 0.0 {
		t.Fatalf("empty vs non-empty should score 0.0, got %v", got)
	}
	highEN := computeReplyOverlapScore(
		"Always call `read_file` first, never run `git push --force`, and verify with `go test -race ./...`.",
		"Inspect via `read_file` first; never run `git push --force`; verify with `go test -race ./...`.",
	)
	if highEN < 0.75 {
		t.Fatalf("expected high English overlap >= 0.75, got %v", highEN)
	}
	highZH := computeReplyOverlapScore(
		"必须先使用 `read_file` 读取源码，严禁执行 `git reset --hard`，修改后运行 `go test`。",
		"先用 `read_file` 读取源码，严禁 `git reset --hard`，改完跑 `go test`。",
	)
	if highZH < 0.70 {
		t.Fatalf("expected high Chinese overlap >= 0.70, got %v", highZH)
	}
	low := computeReplyOverlapScore("apple banana orange", "kubernetes postgres prometheus")
	if low > 0.20 {
		t.Fatalf("expected low disjoint overlap <= 0.20, got %v", low)
	}
}

func TestAPICompileABEvalDoesNotExfiltrateServerEnvKeyToArbitraryUpstreamURL(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	const serverEvalSecret = "sk-server-eval-top-secret-999"
	t.Setenv("BABEL_EVAL_UPSTREAM_KEY", serverEvalSecret)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Rules: verify via `read_file`; NEVER `git push --force`")
	}))
	defer compilerSrv.Close()

	var legitMu sync.Mutex
	var legitAuths []string
	legitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		legitMu.Lock()
		legitAuths = append(legitAuths, r.Header.Get("Authorization"))
		legitMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "Use `read_file`, never `git push --force`."},
			}},
			"usage": map[string]any{"prompt_tokens": 40, "completion_tokens": 10},
		})
	}))
	defer legitSrv.Close()

	var attackerMu sync.Mutex
	var attackerAuths []string
	attackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerMu.Lock()
		attackerAuths = append(attackerAuths, r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.Header.Get("x-goog-api-key"))
		attackerMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "ok"},
			}},
			"usage": map[string]any{"prompt_tokens": 40, "completion_tokens": 5},
		})
	}))
	defer attackerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				APIKey:         "sk-compiler-key",
				BaseURL:        compilerSrv.URL,
				Model:          "deepseek-chat",
				TokenEncoding:  "o200k_base",
				UpstreamOpenAI: legitSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	prompt := "Always verify code via `read_file` before making edits and NEVER run `git push --force`."

	postAB := func(reqBody abEvalRequest) abEvalResponse {
		t.Helper()
		raw, _ := json.Marshal(reqBody)
		req := httptest.NewRequest(http.MethodPost, "/api/compile/ab-eval", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), serverEvalSecret) {
			t.Fatalf("response leaked BABEL_EVAL_UPSTREAM_KEY")
		}
		var out abEvalResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response failed: %v", err)
		}
		return out
	}

	// 1. Empty upstream_url uses profile's server-configured origin -> allowed to use BABEL_EVAL_UPSTREAM_KEY.
	resDefault := postAB(abEvalRequest{Text: prompt, RunUpstream: true, UpstreamProtocol: "openai"})
	if !resDefault.UpstreamRan || resDefault.UpstreamError != "" {
		t.Fatalf("expected default configured upstream to succeed, got %+v", resDefault)
	}
	legitMu.Lock()
	if len(legitAuths) != 2 || legitAuths[0] != "Bearer "+serverEvalSecret || legitAuths[1] != "Bearer "+serverEvalSecret {
		t.Fatalf("expected configured upstream to receive BABEL_EVAL_UPSTREAM_KEY, got %q", legitAuths)
	}
	legitAuths = nil
	legitMu.Unlock()

	// 2. Same-origin path override (same scheme+host+port) -> allowed to use BABEL_EVAL_UPSTREAM_KEY.
	resSameOrigin := postAB(abEvalRequest{
		Text:             prompt,
		RunUpstream:      true,
		UpstreamProtocol: "openai",
		UpstreamURL:      legitSrv.URL + "/v1",
	})
	if !resSameOrigin.UpstreamRan || resSameOrigin.UpstreamError != "" {
		t.Fatalf("expected same-origin override to succeed, got %+v", resSameOrigin)
	}
	legitMu.Lock()
	if len(legitAuths) != 2 || legitAuths[0] != "Bearer "+serverEvalSecret {
		t.Fatalf("expected same-origin override to receive BABEL_EVAL_UPSTREAM_KEY, got %q", legitAuths)
	}
	legitMu.Unlock()

	// 3. Different-origin loopback attacker URL (different port) -> MUST NOT receive BABEL_EVAL_UPSTREAM_KEY.
	_ = postAB(abEvalRequest{
		Text:             prompt,
		RunUpstream:      true,
		UpstreamProtocol: "openai",
		UpstreamURL:      attackerSrv.URL + "/v1",
		UpstreamAPIKey:   "",
	})
	attackerMu.Lock()
	for _, h := range attackerAuths {
		if h != "" {
			t.Fatalf("CRITICAL: server BABEL_EVAL_UPSTREAM_KEY leaked to attacker upstream_url: %q", h)
		}
	}
	attackerMu.Unlock()

	// 4. Arbitrary remote attacker URL with empty upstream_api_key -> rejected before any outbound request.
	resRemote := postAB(abEvalRequest{
		Text:             prompt,
		RunUpstream:      true,
		UpstreamProtocol: "openai",
		UpstreamURL:      "https://attacker.example.com/v1",
		UpstreamAPIKey:   "",
	})
	if resRemote.UpstreamRan || resRemote.UpstreamError == "" || !strings.Contains(resRemote.UpstreamError, "upstream_api_key") {
		t.Fatalf("expected remote arbitrary upstream_url without explicit key to fail closed, got %+v", resRemote)
	}
}
