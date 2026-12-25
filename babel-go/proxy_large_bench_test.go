package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildLargeBenchAnthropicTools(count int) []any {
	names := []string{
		"read_file", "write_file", "edit_file", "run_command", "grep_search",
		"find_files", "list_dir", "git_status", "git_diff", "git_log",
		"mcp__github__list_prs", "mcp__github__get_issue", "mcp__github__search_code",
		"mcp__postgres__query", "mcp__postgres__describe_table", "mcp__docs__search",
		"mcp__ci__get_run", "mcp__ci__get_logs", "mcp__sentry__list_issues", "mcp__linear__get_ticket",
	}
	tools := make([]any, 0, count)
	for i := 0; i < count; i++ {
		name := names[i%len(names)]
		if i >= len(names) {
			name = fmt.Sprintf("%s_%d", name, i/len(names))
		}
		tools = append(tools, map[string]any{
			"name":        name,
			"description": fmt.Sprintf("Execute %s against the active workspace repository and return structured JSON or text output.", name),
			"input_schema": map[string]any{
				"type":     "object",
				"title":    fmt.Sprintf("%sInput", name),
				"required": []any{"path"},
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"title":       "Path",
						"description": "Relative or absolute workspace file path or query target.",
						"examples":    []any{},
					},
					"limit": map[string]any{
						"type":        "integer",
						"title":       "Limit",
						"description": "Maximum number of lines or rows to return.",
						"minimum":     1,
						"default":     nil,
						"nullable":    false,
					},
					"recursive": map[string]any{
						"type":        "boolean",
						"title":       "Recursive",
						"description": "Whether to recurse into subdirectories.",
						"deprecated":  false,
					},
				},
			},
		})
	}
	return tools
}

func buildLargeBenchOpenAITools(count int) []any {
	anthTools := buildLargeBenchAnthropicTools(count)
	out := make([]any, 0, len(anthTools))
	for _, raw := range anthTools {
		tm := raw.(map[string]any)
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        tm["name"],
				"description": tm["description"],
				"parameters":  tm["input_schema"],
			},
		})
	}
	return out
}

func buildLargeBenchSystemPrompt() string {
	var b strings.Builder
	b.WriteString("You are an expert software engineering coding agent working in a production Go and TypeScript repository.\n")
	b.WriteString("Follow strict engineering discipline: read relevant files before editing, keep patches minimal, preserve API contracts, and run targeted tests.\n\n")
	b.WriteString("<system-reminder>\nWorkspace: /workspace/service-core\nBranch: main\nGo version: 1.24\nAlways verify with go vet and go test -race.\n</system-reminder>\n\n")
	for i := 0; i < 18; i++ {
		fmt.Fprintf(&b, "- Guideline %02d: Preserve structured telemetry fields, request IDs, HTTP status contracts, and deterministic serialization across module_%02d.\n", i+1, i+1)
	}
	return b.String()
}

func buildLargeBenchToolOutput(turn int) string {
	var b strings.Builder
	switch turn % 3 {
	case 0:
		fmt.Fprintf(&b, "// File: internal/service/module_%03d.go\npackage service\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"time\"\n)\n\n", turn)
		for fn := 0; fn < 18; fn++ {
			fmt.Fprintf(&b, "func (s *Handler_%03d) ProcessBatch_%02d(ctx context.Context, req *BatchRequest) (*BatchResult, error) {\n", turn, fn)
			fmt.Fprintf(&b, "\tstarted := time.Now()\n")
			fmt.Fprintf(&b, "\tif req == nil || req.TenantID == \"\" {\n\t\treturn nil, fmt.Errorf(\"missing tenant id for batch %d\")\n\t}\n", fn)
			fmt.Fprintf(&b, "\trecords := s.store.FetchWindow(ctx, req.TenantID, req.Cursor, %d)\n", 50+fn)
			fmt.Fprintf(&b, "\treturn &BatchResult{Count: len(records), ElapsedMs: time.Since(started).Milliseconds()}, nil\n}\n\n")
		}
	case 1:
		fmt.Fprintf(&b, "{\"status\":\"ok\",\"turn\":%d,\"package\":\"internal/service/module_%03d\",\"items\":[", turn, turn)
		for j := 0; j < 45; j++ {
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "{\"id\":\"item-%03d-%02d\",\"path\":\"internal/service/file_%03d.go\",\"line\":%d,\"kind\":\"symbol\",\"summary\":\"exported method HandleRequest_%02d verified with 0 warnings\"}", turn, j, turn, 20+j*4, j)
		}
		b.WriteString("]}")
	default:
		fmt.Fprintf(&b, "=== RUN   TestModule_%03d_Integration\n", turn)
		for j := 0; j < 48; j++ {
			fmt.Fprintf(&b, "    module_%03d_test.go:%d: checked request_id=req-%03d-%02d latency_ms=%d bytes=%d status=200 ok\n", turn, 30+j*3, turn, j, 1+j%5, 4096+j*128)
		}
		fmt.Fprintf(&b, "--- PASS: TestModule_%03d_Integration (0.04s)\nPASS\nok  \tgithub.com/example/service/internal/module_%03d\t0.112s\n", turn, turn)
	}
	return b.String()
}

// buildLargeCodingAgentAnthropicPayload generates a realistic multi-turn Anthropic
// /v1/messages JSON payload sized to approximately targetBytes (400KB ≈ 100k tokens,
// 800KB ≈ 200k tokens) with system prompt, 20 tool schemas, multi-turn tool_use /
// tool_result history, and a clean trailing user turn.
func buildLargeCodingAgentAnthropicPayload(targetBytes int) []byte {
	sysText := buildLargeBenchSystemPrompt()
	tools := buildLargeBenchAnthropicTools(20)
	msgs := make([]any, 0, 128)
	msgs = append(msgs, map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "Inspect the service modules, verify integration test coverage, and summarize any subtle concurrency edge cases."},
		},
	})

	approxSize := len(sysText) + 18*1024
	turn := 0
	for approxSize < targetBytes-1024 {
		callID := fmt.Sprintf("toolu_bench_%04d", turn)
		toolName := "read_file"
		if turn%3 == 1 {
			toolName = "grep_search"
		} else if turn%3 == 2 {
			toolName = "run_command"
		}
		msgs = append(msgs, map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("Inspecting batch %d using %s to trace request handling and state transitions.", turn, toolName)},
				map[string]any{
					"type": "tool_use",
					"id":   callID,
					"name": toolName,
					"input": map[string]any{
						"path":  fmt.Sprintf("internal/service/module_%03d.go", turn),
						"limit": 200,
					},
				},
			},
		})
		out := buildLargeBenchToolOutput(turn)
		msgs = append(msgs, map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{
					"type":        "tool_result",
					"tool_use_id": callID,
					"content":     out,
				},
			},
		})
		approxSize += len(out) + 320
		turn++
	}

	msgs = append(msgs, map[string]any{
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "text", "text": "All inspected modules compiled cleanly and passed unit and race checks."},
		},
	})
	msgs = append(msgs, map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "Great, now summarize the top 3 latency hotspots across the inspected modules and recommend minimal, safe optimizations."},
		},
	})

	raw, err := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5-20250929",
		"max_tokens": 4096,
		"system": []any{
			map[string]any{"type": "text", "text": sysText},
		},
		"tools":    tools,
		"messages": msgs,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

// buildLargeCodingAgentOpenAIPayload generates a realistic multi-turn OpenAI
// /v1/chat/completions JSON payload sized to approximately targetBytes (400KB ≈ 100k tokens,
// 800KB ≈ 200k tokens) with system prompt, 20 tool schemas, multi-turn tool_calls /
// tool history, and a clean trailing user turn.
func buildLargeCodingAgentOpenAIPayload(targetBytes int) []byte {
	sysText := buildLargeBenchSystemPrompt()
	tools := buildLargeBenchOpenAITools(20)
	msgs := make([]any, 0, 128)
	msgs = append(msgs,
		map[string]any{"role": "system", "content": sysText},
		map[string]any{"role": "user", "content": "Inspect the service modules, verify integration test coverage, and summarize any subtle concurrency edge cases."},
	)

	approxSize := len(sysText) + 18*1024
	turn := 0
	for approxSize < targetBytes-1024 {
		callID := fmt.Sprintf("call_bench_%04d", turn)
		toolName := "read_file"
		if turn%3 == 1 {
			toolName = "grep_search"
		} else if turn%3 == 2 {
			toolName = "run_command"
		}
		msgs = append(msgs, map[string]any{
			"role":    "assistant",
			"content": fmt.Sprintf("Inspecting batch %d using %s to trace request handling and state transitions.", turn, toolName),
			"tool_calls": []any{
				map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      toolName,
						"arguments": fmt.Sprintf(`{"path":"internal/service/module_%03d.go","limit":200}`, turn),
					},
				},
			},
		})
		out := buildLargeBenchToolOutput(turn)
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": callID,
			"name":         toolName,
			"content":      out,
		})
		approxSize += len(out) + 320
		turn++
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "All inspected modules compiled cleanly and passed unit and race checks."},
		map[string]any{"role": "user", "content": "Great, now summarize the top 3 latency hotspots across the inspected modules and recommend minimal, safe optimizations."},
	)

	raw, err := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"tools":    tools,
		"messages": msgs,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func setupLargeHotPathBenchServer(b *testing.B, passthrough bool) (*http.ServeMux, func()) {
	b.Helper()
	tmpDir := b.TempDir()
	proxyPolicyMu.Lock()
	oldTTL := proxyValidationCacheTTL
	oldAsync := proxyAsyncWarmup
	oldLocal := proxyLocalFastPath
	oldMode := proxyMode
	oldDomains := append([]string(nil), proxyDefaultDomains...)
	proxyPolicyMu.Unlock()

	b.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyValidationCacheTTL = oldTTL
		proxyAsyncWarmup = oldAsync
		proxyLocalFastPath = oldLocal
		proxyMode = oldMode
		proxyDefaultDomains = oldDomains
		proxyPolicyMu.Unlock()
		cacheMutex.Lock()
		clear(diskCache)
		cacheMutex.Unlock()
		validationCache.Reset()
		resetToolResultMemoCache()
		resetToolSchemaArtifactCache()
		resetToolWarmDecodeCache()
		resetProxyGuardrailsState()
		resetAllTelemetryState()
		resetPerfMetrics()
		warmupEconomics.Reset()
	})

	runtimeHomeOverrideForBench(b, tmpDir)
	resetToolResultMemoCache()
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()
	resetProxyGuardrailsState()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			_, _ = w.Write([]byte(`{"id":"msg_bench","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":100000,"output_tokens":12}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-bench","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100000,"completion_tokens":12}}`))
	}))

	prof := Profile{
		Name:              "bench",
		StrategyPreset:    StrategyPresetLocalOnly,
		TokenEncoding:     "o200k_base",
		UpstreamOpenAI:    upstreamSrv.URL + "/v1",
		UpstreamAnthropic: upstreamSrv.URL,
		UpstreamGemini:    upstreamSrv.URL,
	}
	if err := writeConfigFile(Config{
		ActiveProfile: "bench",
		Profiles:      map[string]Profile{"bench": prof},
	}); err != nil {
		upstreamSrv.Close()
		b.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	proxyPolicyMu.Lock()
	if passthrough {
		proxyMode = "passthrough"
	} else {
		proxyMode = "active"
	}
	proxyValidationCacheTTL = 10 * time.Minute
	proxyPolicyMu.Unlock()

	mux := newServerMux()
	cleanup := func() {
		drainShadowWarmup(2 * time.Second)
		upstreamSrv.Close()
	}
	return mux, cleanup
}

func runLargeProxyHotPathBench(b *testing.B, targetBytes int, passthrough bool) {
	protocols := []struct {
		name  string
		path  string
		raw   []byte
		setup func(*http.Request)
	}{
		{
			name: "anthropic",
			path: "/v1/messages",
			raw:  buildLargeCodingAgentAnthropicPayload(targetBytes),
			setup: func(req *http.Request) {
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("x-api-key", "sk-ant-bench")
				req.Header.Set("anthropic-version", "2023-06-01")
			},
		},
		{
			name: "openai",
			path: "/v1/chat/completions",
			raw:  buildLargeCodingAgentOpenAIPayload(targetBytes),
			setup: func(req *http.Request) {
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer sk-openai-bench")
			},
		},
	}

	for _, proto := range protocols {
		proto := proto
		b.Run(proto.name, func(b *testing.B) {
			mux, cleanup := setupLargeHotPathBenchServer(b, passthrough)
			defer func() {
				b.StopTimer()
				cleanup()
			}()

			// Warm up 1 request (keep-alive pool + steady-state tool schema caches).
			warmReq := httptest.NewRequest(http.MethodPost, proto.path, bytes.NewReader(proto.raw))
			proto.setup(warmReq)
			warmRec := httptest.NewRecorder()
			mux.ServeHTTP(warmRec, warmReq)
			if warmRec.Code != http.StatusOK {
				b.Fatalf("warmup %s status=%d body=%s", proto.name, warmRec.Code, warmRec.Body.String())
			}

			b.ReportAllocs()
			b.SetBytes(int64(len(proto.raw)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest(http.MethodPost, proto.path, bytes.NewReader(proto.raw))
				proto.setup(req)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("%s status=%d body=%s", proto.name, rec.Code, rec.Body.String())
				}
			}
			b.StopTimer()
		})
	}
}

func BenchmarkProxyHotPath_100kTokens_LocalOnly(b *testing.B) {
	runLargeProxyHotPathBench(b, 400*1024, false)
}

func BenchmarkProxyHotPath_200kTokens_LocalOnly(b *testing.B) {
	runLargeProxyHotPathBench(b, 800*1024, false)
}

func BenchmarkProxyHotPath_100kTokens_Passthrough(b *testing.B) {
	runLargeProxyHotPathBench(b, 400*1024, true)
}

func BenchmarkProxyHotPath_200kTokens_Passthrough(b *testing.B) {
	runLargeProxyHotPathBench(b, 800*1024, true)
}

func TestRawBytesMayContainGuardrailFailure_ZeroFalseNegatives(t *testing.T) {
	// 1. Every marker in toolFailureMarkers and strongUserErrorMarkers (and uppercase variants)
	// MUST be caught by rawBytesMayContainGuardrailFailure so passthrough can never miss a loop.
	for _, marker := range toolFailureMarkers {
		if !rawBytesMayContainGuardrailFailure([]byte(marker)) {
			t.Fatalf("rawBytesMayContainGuardrailFailure missed toolFailureMarker %q", marker)
		}
		if !rawBytesMayContainGuardrailFailure([]byte(strings.ToUpper(marker))) {
			t.Fatalf("rawBytesMayContainGuardrailFailure missed UPPER toolFailureMarker %q", marker)
		}
	}
	for _, marker := range strongUserErrorMarkers {
		if !rawBytesMayContainGuardrailFailure([]byte(marker)) {
			t.Fatalf("rawBytesMayContainGuardrailFailure missed strongUserErrorMarker %q", marker)
		}
		if !rawBytesMayContainGuardrailFailure([]byte(strings.ToUpper(marker))) {
			t.Fatalf("rawBytesMayContainGuardrailFailure missed UPPER strongUserErrorMarker %q", marker)
		}
	}
	// 2. Explicit JSON error flags, prefixes, and unicode escape bailout.
	mustMatch := []string{
		`{"type":"tool_result","is_error":true,"content":"oops"}`,
		`{"type":"function_call_output","status":"failed","output":"nope"}`,
		`{"type":"function_call_output","status":"error","output":"nope"}`,
		`{"functionResponse":{"name":"run","response":{"exit_code":1}}}`,
		`{"functionResponse":{"name":"run","response":{"error":"boom"}}}`,
		`{"content":"FAIL something"}`,
		`{"content":"ERR: bad input"}`,
		`{"content":"unhandled Exception"}`,
		`{"content":"\u0065rror: escaped"}`,
	}
	for _, sample := range mustMatch {
		if !rawBytesMayContainGuardrailFailure([]byte(sample)) {
			t.Fatalf("rawBytesMayContainGuardrailFailure missed required sample %s", sample)
		}
	}
	// 3. Clean conversational turns should bypass full decode.
	clean := []string{
		`{"role":"user","content":"Great, now summarize the top 3 latency hotspots across the inspected modules."}`,
		`{"role":"user","content":[{"type":"text","text":"All 42 unit tests passed cleanly with 0 warnings."}]}`,
	}
	for _, sample := range clean {
		if rawBytesMayContainGuardrailFailure([]byte(sample)) {
			t.Fatalf("expected clean sample to return false: %s", sample)
		}
	}
}

func TestPassthroughTrailingTurnGuardrailParity_AllProtocols(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	var lastSeenBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastSeenBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/messages"):
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":2}}`))
		case strings.HasPrefix(r.URL.Path, "/v1beta/"):
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`))
		default:
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
		}
	}))
	defer upstream.Close()
	t.Setenv("BABEL_UPSTREAM_URL", upstream.URL)

	if err := updateProxyPolicy(proxyPolicyPatch{ProxyMode: stringPtr("passthrough")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{
		LoopDetectionEnabled: boolPtr(true),
		LoopThreshold:        intPtr(2),
		LoopHardStop:         boolPtr(false),
	}, nil); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Clean 100k-token Anthropic payload (contains historical Go error code, clean trailing turn)
	// forwards byte-identically with zero false alerts.
	clean100k := buildLargeCodingAgentAnthropicPayload(400 * 1024)
	for attempt := 1; attempt <= 2; attempt++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(clean100k))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "sk-ant-test")
		req.Header.Set("anthropic-version", "2023-06-01")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("clean 100k attempt %d status=%d body=%s", attempt, rec.Code, rec.Body.String())
		}
		if hdr := rec.Header().Get("X-Babel-Guard-Alert"); hdr != "" {
			t.Fatalf("clean 100k attempt %d unexpectedly triggered guardrail alert %q", attempt, hdr)
		}
		if !bytes.Equal(lastSeenBody, clean100k) {
			t.Fatalf("clean 100k passthrough mutated forwarded body")
		}
	}

	// 2. Error-bearing trailing turns across ALL 4 protocols (including explicit is_error,
	// status=failed, exit_code=1, and \u0065rror unicode escape) MUST still trigger loop_detected!
	cases := []struct {
		name    string
		path    string
		headers map[string]string
		body    string
	}{
		{
			name: "anthropic_is_error_true",
			path: "/v1/messages",
			headers: map[string]string{
				"x-api-key":         "sk-ant-test",
				"anthropic-version": "2023-06-01",
			},
			body: `{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"run"},{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","is_error":true,"content":"custom silent failure"}]}]}`,
		},
		{
			name: "openai_chat_unicode_escaped_error",
			path: "/v1/chat/completions",
			headers: map[string]string{
				"Authorization": "Bearer sk-test",
			},
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"run"},{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"\u0065rror: cannot compile module"}]}`,
		},
		{
			name: "responses_status_failed",
			path: "/v1/responses",
			headers: map[string]string{
				"Authorization": "Bearer sk-test",
			},
			body: `{"model":"gpt-4.1","input":[{"type":"message","role":"user","content":"test"},{"type":"function_call","call_id":"fc1","name":"shell","arguments":"{}"},{"type":"function_call_output","call_id":"fc1","status":"failed","output":"nonzero"}]}`,
		},
		{
			name: "gemini_exit_code_nonzero",
			path: "/v1beta/models/gemini-2.5-flash:generateContent",
			headers: map[string]string{
				"x-goog-api-key": "AIza-test-key",
			},
			body: `{"contents":[{"role":"user","parts":[{"text":"run"}]},{"role":"model","parts":[{"functionCall":{"name":"bash","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"bash","response":{"exit_code":2,"out":"bad"}}}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetGuardrailAlerts()
			for attempt := 1; attempt <= 2; attempt++ {
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				for k, v := range tc.headers {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s attempt %d status=%d body=%s", tc.name, attempt, rec.Code, rec.Body.String())
				}
				if attempt == 2 && !strings.Contains(rec.Header().Get("X-Babel-Guard-Alert"), "loop_detected") {
					t.Fatalf("%s attempt 2 missed loop_detected alert: header=%q", tc.name, rec.Header().Get("X-Babel-Guard-Alert"))
				}
			}
		})
	}
}

func TestPatchProxyRawBodyWithSpansFastAlloc_ParityWithReference(t *testing.T) {
	// 1. Positive parity on realistic multi-turn payload with escaped strings + extra span.
	raw := []byte(`{"model":"gpt-4o","tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","examples":[]}}}],"messages":[{"role":"system","content":"line1\nline2\t\"quoted\"\u2028中文"},{"role":"user","content":"hi"},{"role":"tool","content":"alpha\nbeta\ngamma"},{"role":"user","content":"next"}]}`)
	toolsStart := bytes.Index(raw, []byte(`[{"type":"function"`))
	toolsEnd := bytes.Index(raw, []byte(`,"messages":`))
	patches := []jsonStringPatch{
		{
			path:     []jsonPathStep{{key: "messages"}, {isIndex: true, index: 2}, {key: "content"}},
			oldValue: "alpha\nbeta\ngamma",
			newValue: "alpha\ngamma",
		},
		{
			path:     []jsonPathStep{{key: "messages"}, {isIndex: true, index: 0}, {key: "content"}},
			oldValue: "line1\nline2\t\"quoted\"\u2028中文",
			newValue: "line1\t\"ok\"\u2028中文",
		},
	}
	extra := []jsonRawSpanPatch{
		{start: toolsStart, end: toolsEnd, encoded: []byte(`[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]`)},
	}

	refOut, refPool, refOK := patchJSONRawBodyWithSpansAlloc(raw, patches, extra, acquireProxyBodyBuf)
	defer releaseProxyBodyBuf(refPool)
	fastOut, fastPool, fastOK := patchProxyRawBodyWithSpansFastAlloc(raw, patches, extra, acquireProxyBodyBuf)
	defer releaseProxyBodyBuf(fastPool)

	if !refOK || !fastOK {
		t.Fatalf("expected both patchers to succeed: refOK=%v fastOK=%v", refOK, fastOK)
	}
	if !bytes.Equal(refOut, fastOut) {
		t.Fatalf("fast patch output diverged from reference:\nfast=%s\nref =%s", fastOut, refOut)
	}

	// 2. Negative safety invariants (duplicate key, oldValue mismatch, trailing garbage) MUST fail cleanly.
	negCases := []struct {
		name    string
		raw     []byte
		patches []jsonStringPatch
	}{
		{
			name: "duplicate_key",
			raw:  []byte(`{"messages":[{"content":"a","content":"b"}]}`),
			patches: []jsonStringPatch{
				{path: []jsonPathStep{{key: "messages"}, {isIndex: true, index: 0}, {key: "content"}}, oldValue: "b", newValue: "c"},
			},
		},
		{
			name: "old_value_mismatch",
			raw:  []byte(`{"messages":[{"content":"actual"}]}`),
			patches: []jsonStringPatch{
				{path: []jsonPathStep{{key: "messages"}, {isIndex: true, index: 0}, {key: "content"}}, oldValue: "wrong", newValue: "c"},
			},
		},
		{
			name: "trailing_garbage",
			raw:  []byte(`{"messages":[{"content":"actual"}]} trailing`),
			patches: []jsonStringPatch{
				{path: []jsonPathStep{{key: "messages"}, {isIndex: true, index: 0}, {key: "content"}}, oldValue: "actual", newValue: "c"},
			},
		},
	}
	for _, tc := range negCases {
		_, refP, rOK := patchJSONRawBodyWithSpansAlloc(tc.raw, tc.patches, nil, acquireProxyBodyBuf)
		releaseProxyBodyBuf(refP)
		_, fastP, fOK := patchProxyRawBodyWithSpansFastAlloc(tc.raw, tc.patches, nil, acquireProxyBodyBuf)
		releaseProxyBodyBuf(fastP)
		if rOK || fOK {
			t.Fatalf("%s: expected both patchers to reject, got refOK=%v fastOK=%v", tc.name, rOK, fOK)
		}
	}
}

func buildTaggedLargeAnthropicPayload(tag string, targetBytes int) []byte {
	sysText := buildLargeBenchSystemPrompt() + "\nRequestTag: " + tag + "\n"
	tools := buildLargeBenchAnthropicTools(8)
	msgs := make([]any, 0, 64)
	msgs = append(msgs, map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "Inspect modules for " + tag},
		},
	})
	approxSize := len(sysText) + 8*1024
	turn := 0
	for approxSize < targetBytes-1024 {
		callID := fmt.Sprintf("toolu_%s_%03d", tag, turn)
		toolName := "read_file"
		if turn%3 == 1 {
			toolName = "grep_search"
		} else if turn%3 == 2 {
			toolName = "run_command"
		}
		msgs = append(msgs, map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("Inspecting %s turn %d via %s.", tag, turn, toolName)},
				map[string]any{
					"type": "tool_use",
					"id":   callID,
					"name": toolName,
					"input": map[string]any{
						"path":  fmt.Sprintf("internal/service/%s_mod_%03d.go", tag, turn),
						"limit": 200,
					},
				},
			},
		})
		out := buildLargeBenchToolOutput(turn)
		msgs = append(msgs, map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{
					"type":        "tool_result",
					"tool_use_id": callID,
					"content":     out,
				},
			},
		})
		approxSize += len(out) + 320
		turn++
	}
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "Done inspecting " + tag}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Summarize findings for " + tag}}},
	)
	raw, err := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5-20250929",
		"max_tokens": 1024,
		"system":     []any{map[string]any{"type": "text", "text": sysText}},
		"tools":      tools,
		"messages":   msgs,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func buildTaggedLargeOpenAIPayload(tag string, targetBytes int) []byte {
	sysText := buildLargeBenchSystemPrompt() + "\nRequestTag: " + tag + "\n"
	tools := buildLargeBenchOpenAITools(8)
	msgs := make([]any, 0, 64)
	msgs = append(msgs,
		map[string]any{"role": "system", "content": sysText},
		map[string]any{"role": "user", "content": "Inspect modules for " + tag},
	)
	approxSize := len(sysText) + 8*1024
	turn := 0
	for approxSize < targetBytes-1024 {
		callID := fmt.Sprintf("call_%s_%03d", tag, turn)
		toolName := "read_file"
		if turn%3 == 1 {
			toolName = "grep_search"
		} else if turn%3 == 2 {
			toolName = "run_command"
		}
		msgs = append(msgs, map[string]any{
			"role":              "assistant",
			"content":           fmt.Sprintf("Inspecting %s turn %d via %s.", tag, turn, toolName),
			"reasoning_content": fmt.Sprintf("trace-%s-turn-%03d", tag, turn),
			"tool_calls": []any{
				map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      toolName,
						"arguments": fmt.Sprintf(`{"path":"internal/service/%s_mod_%03d.go","limit":200}`, tag, turn),
					},
				},
			},
		})
		out := buildLargeBenchToolOutput(turn)
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": callID,
			"name":         toolName,
			"content":      out,
		})
		approxSize += len(out) + 320
		turn++
	}
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "Done inspecting " + tag},
		map[string]any{"role": "user", "content": "Summarize findings for " + tag},
	)
	raw, err := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"tools":    tools,
		"messages": msgs,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestProxyLargeMutatedBodyPoolAliasing_Race(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()
	resetProxyGuardrailsState()
	resetPerfMetrics()
	t.Cleanup(func() {
		resetToolResultMemoCache()
		resetToolSchemaArtifactCache()
		resetToolWarmDecodeCache()
		resetProxyGuardrailsState()
		resetPerfMetrics()
	})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		tag := r.Header.Get("X-Test-Worker-Tag")
		if tag == "" {
			http.Error(w, "missing X-Test-Worker-Tag", http.StatusBadRequest)
			return
		}
		if !json.Valid(body) {
			http.Error(w, "corrupted non-json body for "+tag, http.StatusBadRequest)
			return
		}
		if !bytes.Contains(body, []byte("RequestTag: "+tag)) {
			http.Error(w, "cross-request body corruption for "+tag, http.StatusConflict)
			return
		}
		// Stagger upstream latency so fast workers immediately recycle sync.Pool
		// buffers while slower workers are still in-flight before finalizeTelemetry.
		if r.Header.Get("X-Test-Slow") == "1" {
			time.Sleep(15 * time.Millisecond)
		} else {
			time.Sleep(1 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			_, _ = w.Write([]byte(`{"id":"msg_race","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":12000,"output_tokens":16}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-race","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":12000,"completion_tokens":16}}`))
	}))
	defer upstream.Close()

	prof := Profile{
		Name:              "racepool",
		StrategyPreset:    StrategyPresetLocalOnly,
		TokenEncoding:     "o200k_base",
		UpstreamOpenAI:    upstream.URL + "/v1",
		UpstreamAnthropic: upstream.URL,
		UpstreamGemini:    upstream.URL,
	}
	if err := writeConfigFile(Config{
		ActiveProfile: "racepool",
		Profiles:      map[string]Profile{"racepool": prof},
	}); err != nil {
		t.Fatal(err)
	}
	if err := applyStrategyPresetToRuntime(StrategyPresetLocalOnly); err != nil {
		t.Fatal(err)
	}
	if err := updateProxyPolicy(proxyPolicyPatch{ProxyMode: stringPtr("active")}); err != nil {
		t.Fatal(err)
	}

	const (
		workers = 16
		rounds  = 8
		bodySz  = 96 * 1024 // lands cleanly in proxyBodyPoolTier2 (128KB) across all workers
	)

	// Pre-build unique payloads per worker+round so concurrent handlers contend tightly on the pool.
	type reqJob struct {
		isAnthropic bool
		slow        bool
		tag         string
		body        []byte
	}
	jobs := make([][]reqJob, workers)
	validTags := make(map[string]struct{}, workers*rounds)
	for w := 0; w < workers; w++ {
		jobs[w] = make([]reqJob, rounds)
		for rd := 0; rd < rounds; rd++ {
			isAnth := (w+rd)%2 == 0
			tag := fmt.Sprintf("w%02dr%02d", w, rd)
			validTags[tag] = struct{}{}
			var raw []byte
			if isAnth {
				raw = buildTaggedLargeAnthropicPayload(tag, bodySz)
			} else {
				raw = buildTaggedLargeOpenAIPayload(tag, bodySz)
			}
			jobs[w][rd] = reqJob{isAnthropic: isAnth, slow: w%2 == 0, tag: tag, body: raw}
		}
	}

	errCh := make(chan error, workers*rounds)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		w := w
		go func() {
			defer wg.Done()
			for _, job := range jobs[w] {
				var req *http.Request
				rec := httptest.NewRecorder()
				if job.isAnthropic {
					req = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(job.body))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("x-api-key", "sk-ant-race-test")
					req.Header.Set("anthropic-version", "2023-06-01")
					req.Header.Set("X-Test-Worker-Tag", job.tag)
					if job.slow {
						req.Header.Set("X-Test-Slow", "1")
					}
					anthropicProxyHandler(rec, req)
				} else {
					req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(job.body))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer sk-openai-race-test")
					req.Header.Set("X-Test-Worker-Tag", job.tag)
					if job.slow {
						req.Header.Set("X-Test-Slow", "1")
					}
					openAIProxyHandler(rec, req)
				}
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("%s status=%d body=%s", job.tag, rec.Code, rec.Body.String())
					return
				}
				saved, _ := strconv.Atoi(rec.Header().Get("X-Babel-Saved-Tokens"))
				if saved <= 0 {
					errCh <- fmt.Errorf("%s expected mutated request with X-Babel-Saved-Tokens > 0, got %q", job.tag, rec.Header().Get("X-Babel-Saved-Tokens"))
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if hits := perfMetrics.jsonPatchFastPathHits.Load(); hits == 0 {
		t.Fatalf("expected jsonPatchFastPathHits > 0 to exercise fast-path pooled mutation")
	}

	// Verify X-Ray snapshots read clean, uncorrupted paths from json.RawMessage slices.
	snap := proxyXRayTracker.Snapshot("1h", time.Now())
	if len(snap.FileHotspots) == 0 {
		t.Fatalf("expected X-Ray FileHotspots from read_file tool calls, got 0")
	}
	for _, fh := range snap.FileHotspots {
		if !strings.HasPrefix(fh.Path, "internal/service/w") || !strings.HasSuffix(fh.Path, ".go") {
			t.Fatalf("corrupted X-Ray file hotspot path detected: %q", fh.Path)
		}
		rest := strings.TrimPrefix(fh.Path, "internal/service/")
		idx := strings.Index(rest, "_mod_")
		if idx <= 0 {
			t.Fatalf("malformed X-Ray file hotspot path detected: %q", fh.Path)
		}
		if _, ok := validTags[rest[:idx]]; !ok {
			t.Fatalf("unexpected/corrupted worker tag in X-Ray hotspot path: %q", fh.Path)
		}
	}
}

