package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestS7AnthropicToolResultDocumentNoTokenInflation(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 500KB base64 PDF payload (mirrors #127 repro).
	rawPDF := bytes.Repeat([]byte("%PDF-1.4 binary stream content 0123456789ABCDEF\n"), 8000)
	b64PDF := base64.StdEncoding.EncodeToString(rawPDF)
	if len(b64PDF) < 400_000 {
		t.Fatalf("expected >=400KB base64 fixture, got %d bytes", len(b64PDF))
	}

	buildPayload := func(mediaType string) map[string]any {
		mediaBlock := map[string]any{
			"type": mediaType,
			"source": map[string]any{
				"type":       "base64",
				"media_type": "application/pdf",
				"data":       b64PDF,
			},
		}
		if mediaType == "image" {
			mediaBlock["source"].(map[string]any)["media_type"] = "image/png"
		}
		// 6 turns so turn 0 tool_result is outside keepRecentTurns=2 (unprotected path).
		return map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 64,
			"messages": []any{
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "tool_use", "id": "tu_1", "name": "read_file", "input": map[string]any{"path": "spec.pdf"}},
					},
				},
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{
							"type":        "tool_result",
							"tool_use_id": "tu_1",
							"content": []any{
								map[string]any{"type": "text", "text": "Attached specification document summary."},
								mediaBlock,
							},
						},
					},
				},
				map[string]any{"role": "assistant", "content": "Noted turn 1."},
				map[string]any{"role": "user", "content": "Follow-up 1."},
				map[string]any{"role": "assistant", "content": "Noted turn 2."},
				map[string]any{"role": "user", "content": "Follow-up 2."},
				map[string]any{"role": "assistant", "content": "Noted turn 3."},
				map[string]any{"role": "user", "content": "Final question."},
			},
		}
	}

	opts := proxyCollectOptions{
		ctx:                     context.Background(),
		tokenEncoding:           "o200k_base",
		compressToolResults:     true,
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}

	var imgBlocks []proxyTextBlock
	var imgOrig, imgComp int
	anthropicProxyAdapter.collectBlocks(buildPayload("image"), opts, &imgBlocks, &imgOrig, &imgComp)

	var docBlocks []proxyTextBlock
	var docOrig, docComp int
	started := time.Now()
	anthropicProxyAdapter.collectBlocks(buildPayload("document"), opts, &docBlocks, &docOrig, &docComp)
	elapsed := time.Since(started)

	if docOrig != imgOrig || docComp != imgComp {
		t.Fatalf("Anthropic document tool_result token mismatch vs image: doc=(%d,%d) image=(%d,%d)", docOrig, docComp, imgOrig, imgComp)
	}
	if docOrig > 500 {
		t.Fatalf("Anthropic document base64 inflated estOrig to %d tokens (expected <500)", docOrig)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Anthropic document collectBlocks took %v (unexpectedly slow)", elapsed)
	}

	// End-to-end HTTP check: verify X-Babel-Request-Original-Tokens stays low and base64 document passes uncorrupted.
	var receivedBody []byte
	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_s7","type":"message","usage":{"input_tokens":50}}`)
	}))
	defer anthUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "s7-anth",
		Profiles: map[string]Profile{
			"s7-anth": {
				Name:              "s7-anth",
				TokenEncoding:     "o200k_base",
				UpstreamAnthropic: anthUp.URL,
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rawDocReq, err := json.Marshal(buildPayload("document"))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(rawDocReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-s7-key")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Anthropic proxy returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if origHdr := rec.Header().Get("X-Babel-Request-Original-Tokens"); origHdr != "" {
		gotOrig, parseErr := strconv.Atoi(origHdr)
		if parseErr != nil || gotOrig > 500 {
			t.Fatalf("X-Babel-Request-Original-Tokens=%q (expected <=500, no base64 inflation)", origHdr)
		}
	}
	if !bytes.Contains(receivedBody, []byte(b64PDF)) {
		t.Fatalf("Anthropic upstream body corrupted base64 document payload")
	}
}

func TestS7ResponsesComputerCallOutputNoTokenInflation(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	rawPNG := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0xde, 0xad, 0xbe, 0xef}, 32000)
	b64PNG := base64.StdEncoding.EncodeToString(rawPNG)
	dataURI := "data:image/png;base64," + b64PNG
	if len(dataURI) < 400_000 {
		t.Fatalf("expected >=400KB screenshot data URI, got %d bytes", len(dataURI))
	}

	opts := proxyCollectOptions{
		ctx:                     context.Background(),
		tokenEncoding:           "o200k_base",
		compressToolResults:     true,
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}

	// 1. computer_call_output with computer_screenshot map.
	screenshotPayload := map[string]any{
		"model": "computer-use-preview",
		"input": []any{
			map[string]any{
				"type":    "computer_call_output",
				"call_id": "cc_1",
				"output": map[string]any{
					"type":      "computer_screenshot",
					"image_url": dataURI,
				},
			},
			map[string]any{"type": "message", "role": "user", "content": "Click submit."},
		},
	}
	var blocks []proxyTextBlock
	var estOrig, estComp int
	openAIResponsesProxyAdapter.collectBlocks(screenshotPayload, opts, &blocks, &estOrig, &estComp)
	if estOrig > 50 {
		t.Fatalf("computer_screenshot inflated estOrig=%d (expected <=50)", estOrig)
	}

	// 2. Untyped map containing base64 image_url + text metadata: skips base64 without mutating map and counts metadata.
	untypedOut := map[string]any{
		"caption":   "login screen captured",
		"image_url": dataURI,
	}
	untypedPayload := map[string]any{
		"model": "gpt-4.1",
		"input": []any{
			map[string]any{
				"type":    "custom_tool_call_output",
				"call_id": "ct_1",
				"output":  untypedOut,
			},
		},
	}
	blocks, estOrig, estComp = nil, 0, 0
	openAIResponsesProxyAdapter.collectBlocks(untypedPayload, opts, &blocks, &estOrig, &estComp)
	if estOrig == 0 || estOrig > 50 {
		t.Fatalf("expected untyped output caption counted without base64 inflation, got estOrig=%d", estOrig)
	}
	if untypedOut["image_url"] != dataURI {
		t.Fatalf("collectBlocks mutated original output map image_url")
	}

	// 3. []any output containing input_text + computer_screenshot + input_file: counts text, skips binary.
	arrayPayload := map[string]any{
		"model": "computer-use-preview",
		"input": []any{
			map[string]any{
				"type":    "computer_call_output",
				"call_id": "cc_2",
				"output": []any{
					map[string]any{"type": "input_text", "text": "Clicked submit button successfully."},
					map[string]any{"type": "computer_screenshot", "image_url": dataURI},
					map[string]any{"type": "input_file", "file_data": "data:application/pdf;base64," + b64PNG},
				},
			},
		},
	}
	blocks, estOrig, estComp = nil, 0, 0
	openAIResponsesProxyAdapter.collectBlocks(arrayPayload, opts, &blocks, &estOrig, &estComp)
	if estOrig == 0 || estOrig > 50 {
		t.Fatalf("expected []any output text counted and binary parts skipped, got estOrig=%d", estOrig)
	}

	// 4. Plain text local_shell_call_output still counted normally.
	shellPayload := map[string]any{
		"model": "gpt-4.1",
		"input": []any{
			map[string]any{
				"type":    "local_shell_call_output",
				"call_id": "sh_1",
				"output":  "build succeeded with zero warnings",
			},
		},
	}
	blocks, estOrig, estComp = nil, 0, 0
	openAIResponsesProxyAdapter.collectBlocks(shellPayload, opts, &blocks, &estOrig, &estComp)
	if estOrig == 0 || estOrig > 50 {
		t.Fatalf("expected plain shell output counted, got estOrig=%d", estOrig)
	}

	// 5. Full HTTP E2E check on /v1/responses: no token inflation and screenshot passes uncorrupted.
	var seenUpstream []byte
	respUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUpstream, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_s7","status":"completed","usage":{"input_tokens":12}}`)
	}))
	defer respUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "s7-resp",
		Profiles: map[string]Profile{
			"s7-resp": {
				Name:           "s7-resp",
				TokenEncoding:  "o200k_base",
				UpstreamOpenAI: respUp.URL + "/v1",
				StrategyPreset: "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rawReq, _ := json.Marshal(screenshotPayload)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(rawReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer oa-s7-key")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/responses returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if origHdr := rec.Header().Get("X-Babel-Request-Original-Tokens"); origHdr != "" {
		gotOrig, parseErr := strconv.Atoi(origHdr)
		if parseErr != nil || gotOrig > 50 {
			t.Fatalf("X-Babel-Request-Original-Tokens=%q (expected <=50)", origHdr)
		}
	}
	if !bytes.Contains(seenUpstream, []byte(dataURI)) {
		t.Fatalf("/v1/responses upstream body corrupted computer_screenshot data URI")
	}
}

func TestS7GeminiSSEPromptFeedbackBlockReasonTerminalAndSnakeCaseUsage(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// Unit checks on newGeminiSSEUsageSampler.
	sCamel := newGeminiSSEUsageSampler()
	sCamel.Write([]byte("data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"},\"usageMetadata\":{\"promptTokenCount\":512}}\n\n"))
	if !sCamel.IsComplete() || sCamel.HasError() || sCamel.Usage().PromptTokens != 512 {
		t.Fatalf("camelCase promptFeedback blockReason sampler mismatch: complete=%v err=%v usage=%+v", sCamel.IsComplete(), sCamel.HasError(), sCamel.Usage())
	}

	sSnake := newGeminiSSEUsageSampler()
	sSnake.Write([]byte("data: {\"prompt_feedback\":{\"block_reason\":\"PROHIBITED_CONTENT\"},\"usage_metadata\":{\"prompt_token_count\":640,\"cached_content_token_count\":120}}\n\n"))
	if !sSnake.IsComplete() || sSnake.HasError() || sSnake.Usage().PromptTokens != 640 || sSnake.Usage().CachedTokens != 120 {
		t.Fatalf("snake_case prompt_feedback block_reason sampler mismatch: complete=%v err=%v usage=%+v", sSnake.IsComplete(), sSnake.HasError(), sSnake.Usage())
	}

	// Negative control: promptFeedback with safetyRatings only (no blockReason) must NOT be treated as terminal.
	sNonTerminal := newGeminiSSEUsageSampler()
	sNonTerminal.Write([]byte("data: {\"promptFeedback\":{\"safetyRatings\":[{\"category\":\"HARM_CATEGORY_HATE_SPEECH\",\"probability\":\"NEGLIGIBLE\"}]}}\n\n"))
	if sNonTerminal.IsComplete() {
		t.Fatalf("expected promptFeedback without blockReason not to mark SSE stream complete")
	}

	// Full HTTP E2E checks:
	// (a) SSE prompt-level safety block completes cleanly without tripping upstream_error and records promptTokenCount=512.
	// (b) Non-streaming snake_case usage_metadata records prompt_token_count=333 & cached_content_token_count=111.
	geminiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"},\"usageMetadata\":{\"promptTokenCount\":512}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usage_metadata":{"prompt_token_count":333,"cached_content_token_count":111}}`)
	}))
	defer geminiUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "s7-gem",
		Profiles: map[string]Profile{
			"s7-gem": {
				Name:           "s7-gem",
				UpstreamGemini: geminiUp.URL,
				StrategyPreset: "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	mux := newServerMux()

	beforeErr := proxyMetrics.upstreamErrorTotal.Load()
	beforePrompt := proxyMetrics.upstreamPromptTokensTotal.Load()
	sseReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"blocked prompt test"}]}]}`))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("x-goog-api-key", "gem-s7-key")
	sseRec := httptest.NewRecorder()
	mux.ServeHTTP(sseRec, sseReq)
	if sseRec.Code != http.StatusOK {
		t.Fatalf("Gemini SSE prompt block returned HTTP %d: %s", sseRec.Code, sseRec.Body.String())
	}
	if deltaErr := proxyMetrics.upstreamErrorTotal.Load() - beforeErr; deltaErr != 0 {
		t.Fatalf("Gemini SSE promptFeedback.blockReason falsely bumped upstreamErrorTotal by %d", deltaErr)
	}
	if deltaPrompt := proxyMetrics.upstreamPromptTokensTotal.Load() - beforePrompt; deltaPrompt != 512 {
		t.Fatalf("Gemini SSE promptFeedback.blockReason prompt tokens delta=%d, want 512", deltaPrompt)
	}

	beforePrompt = proxyMetrics.upstreamPromptTokensTotal.Load()
	beforeCached := proxyMetrics.upstreamCachedTokensTotal.Load()
	nonStreamReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}]}`))
	nonStreamReq.Header.Set("Content-Type", "application/json")
	nonStreamReq.Header.Set("x-goog-api-key", "gem-s7-key")
	nonStreamRec := httptest.NewRecorder()
	mux.ServeHTTP(nonStreamRec, nonStreamReq)
	if nonStreamRec.Code != http.StatusOK {
		t.Fatalf("Gemini generateContent returned HTTP %d: %s", nonStreamRec.Code, nonStreamRec.Body.String())
	}
	if deltaPrompt := proxyMetrics.upstreamPromptTokensTotal.Load() - beforePrompt; deltaPrompt != 333 {
		t.Fatalf("Gemini non-streaming snake_case usage_metadata prompt tokens delta=%d, want 333", deltaPrompt)
	}
	if deltaCached := proxyMetrics.upstreamCachedTokensTotal.Load() - beforeCached; deltaCached != 111 {
		t.Fatalf("Gemini non-streaming snake_case usage_metadata cached tokens delta=%d, want 111", deltaCached)
	}
}

func TestS7WrapStripsAuthTokenAndPOSIXSignalExitCodes(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. Unit test: buildWrapChildEnv strips BABEL_AUTH_TOKEN (case-insensitive) while keeping other vars.
	env := buildWrapChildEnv([]string{
		"PATH=/usr/bin",
		"BABEL_AUTH_TOKEN=super-secret-admin-token",
		"babel_auth_token=lowercase-secret-token",
		"KEEP_ME=ok",
	}, "http://127.0.0.1:8080")
	envMap := envSliceToMap(env)
	for k, v := range envMap {
		if strings.EqualFold(k, "BABEL_AUTH_TOKEN") || strings.Contains(v, "secret-admin-token") || strings.Contains(v, "lowercase-secret-token") {
			t.Fatalf("buildWrapChildEnv leaked auth token: %s=%q", k, v)
		}
	}
	if envMap["KEEP_ME"] != "ok" || envMap["BABEL_PROXY_URL"] != "http://127.0.0.1:8080" {
		t.Fatalf("buildWrapChildEnv corrupted sibling env vars: %+v", envMap)
	}

	if runtime.GOOS == "windows" {
		return
	}

	// 2. Live runCLIWrap checks against an embedded proxy:
	//    (a) BABEL_AUTH_TOKEN in parent shell is NOT visible to child subprocess.
	//    (b) SIGINT -> 130, SIGTERM -> 143, normal exit 42 -> 42.
	t.Setenv("BABEL_AUTH_TOKEN", "s7-live-admin-secret-do-not-pass")
	liveAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"-q", "-serve", liveAddr, "--", "sh", "-c", `printf "%s" "${BABEL_AUTH_TOKEN:-UNSET}"`}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("wrap env check failed: code=%d stderr=%s", code, stderr.String())
	}
	if got := stdout.String(); got != "UNSET" {
		t.Fatalf("wrapped child inherited BABEL_AUTH_TOKEN=%q (want UNSET)", got)
	}

	cases := []struct {
		name     string
		shellCmd string
		wantCode int
	}{
		{name: "sigint_130", shellCmd: "kill -INT $$", wantCode: 130},
		{name: "sigterm_143", shellCmd: "kill -TERM $$", wantCode: 143},
		{name: "normal_exit_42", shellCmd: "exit 42", wantCode: 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			got := runCLIWrap([]string{"-q", "-serve", liveAddr, "--", "sh", "-c", tc.shellCmd}, strings.NewReader(""), &outBuf, &errBuf)
			if got != tc.wantCode {
				t.Fatalf("runCLIWrap(%q) exit code = %d, want %d (stderr=%s)", tc.shellCmd, got, tc.wantCode, errBuf.String())
			}
		})
	}
}

func TestS7Compile422RejectedAuditHistoryZeroSavedTokensE2E(t *testing.T) {
	isolateDomainIntegration(t)
	isolateAuditHistoryState(t)
	resetProxySpeedVars(t)

	// Mock compiler drops a required literal ("PORT_8443") so strict gate rejects with HTTP 422.
	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":false,"missing":["PORT_8443"]}`)
			return
		}
		writeModelContent(w, "brief summary")
	}))
	defer compSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "s7-cmp",
		Profiles: map[string]Profile{
			"s7-cmp": {
				Name:           "s7-cmp",
				APIKey:         "comp-key",
				BaseURL:        compSrv.URL,
				Model:          "mock-compiler",
				ValidationMode: "compare",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	prompt := strings.Repeat("Always listen strictly on PORT_8443 and preserve every deployment rule without omission. ", 4)
	compileBody, _ := json.Marshal(CompileReq{
		Text:       prompt,
		StrictGate: true,
		NoCache:    true,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/compile", bytes.NewReader(compileBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected HTTP 422 for literal-mismatch compile, got %d body=%s", rec.Code, rec.Body.String())
	}

	hReq := httptest.NewRequest(http.MethodGet, "/api/history?source=compile&decision=failed", nil)
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("GET /api/history failed: %d %s", hRec.Code, hRec.Body.String())
	}
	var hResp struct {
		Entries []AuditHistoryEntry `json:"entries"`
		Summary map[string]any      `json:"summary"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode /api/history: %v", err)
	}
	if len(hResp.Entries) != 1 {
		t.Fatalf("expected 1 failed compile history entry, got %d", len(hResp.Entries))
	}
	entry := hResp.Entries[0]
	if entry.Decision != "failed" {
		t.Fatalf("expected decision=failed, got %q", entry.Decision)
	}
	if entry.OriginalTokens <= entry.CompiledTokens || entry.CompiledTokens <= 0 {
		t.Fatalf("test fixture did not produce a shorter rejected candidate: orig=%d comp=%d", entry.OriginalTokens, entry.CompiledTokens)
	}
	if entry.SavedTokens != 0 {
		t.Fatalf("S7-UI-01 E2E regression: failed compile persisted saved_tokens=%d, want 0", entry.SavedTokens)
	}
	if strings.Contains(entry.Ratio, "节省") {
		t.Fatalf("S7-UI-01 E2E regression: failed compile ratio claims savings: %q", entry.Ratio)
	}
	if gotSummarySaved, _ := hResp.Summary["saved_tokens"].(float64); gotSummarySaved != 0 {
		t.Fatalf("S7-UI-01 E2E regression: summary.saved_tokens=%v, want 0", hResp.Summary["saved_tokens"])
	}
}
