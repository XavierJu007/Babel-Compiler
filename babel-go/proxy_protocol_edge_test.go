package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNestedCacheControlProtectsPrecedingMessagePartsAcrossProtocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyAsyncWarmup = false
	proxyLocalFastPath = false
	proxySkipCacheControl = true
	proxyMinRunes = 40

	const prefixText = "Prefix user instruction preceding a tool_result with nested cache_control; must remain completely untouched."
	const trailingText = "Trailing user instruction located after the nested cache_control marker so it remains eligible for compression."
	const trailingShort = "Trailing instruction after nested cache_control."

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, req.Messages[1].Content).Original
		if orig == trailingText {
			writeModelContent(w, trailingShort)
			return
		}
		t.Errorf("compiler received cache_control-protected prefix part: %q", orig)
		writeModelContent(w, orig)
	}))
	defer compiler.Close()

	var forwarded []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(b)
		if err != nil {
			t.Fatal(err)
		}
		forwarded = append(forwarded, doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","usage":{"input_tokens":20,"prompt_tokens":20}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {
			Name:              "fx",
			APIKey:            "k-comp",
			BaseURL:           compiler.URL,
			UpstreamAnthropic: upstream.URL,
			UpstreamOpenAI:    upstream.URL + "/v1",
			Model:             "m-comp",
		},
	}}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Anthropic /v1/messages: user message with [text, tool_result(content[].cache_control), text]
	anthRaw, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet",
		"max_tokens": 64,
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": prefixText},
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "tu_1",
						"content": []any{
							map[string]any{
								"type":          "text",
								"text":          "cached nested tool output",
								"cache_control": map[string]any{"type": "ephemeral"},
							},
						},
					},
					map[string]any{"type": "text", "text": trailingText},
				},
			},
		},
	})
	anthReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthRaw))
	anthReq.Header.Set("Content-Type", "application/json")
	anthReq.Header.Set("x-api-key", "anth-k")
	anthReq.Header.Set("X-Babel-Skip-Cache-Control", "true")
	anthRec := httptest.NewRecorder()
	mux.ServeHTTP(anthRec, anthReq)
	if anthRec.Code != http.StatusOK {
		t.Fatalf("anthropic status=%d body=%s", anthRec.Code, anthRec.Body.String())
	}

	// 2. OpenAI Chat /v1/chat/completions: user message with [text, tool_result(content[].cache_control), text]
	oaRaw, _ := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": prefixText},
					map[string]any{
						"type": "tool_result",
						"content": []any{
							map[string]any{
								"type":          "text",
								"text":          "cached nested tool output",
								"cache_control": map[string]any{"type": "ephemeral"},
							},
						},
					},
					map[string]any{"type": "text", "text": trailingText},
				},
			},
		},
	})
	oaReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(oaRaw))
	oaReq.Header.Set("Content-Type", "application/json")
	oaReq.Header.Set("Authorization", "Bearer oa-k")
	oaReq.Header.Set("X-Babel-Skip-Cache-Control", "true")
	oaRec := httptest.NewRecorder()
	mux.ServeHTTP(oaRec, oaReq)
	if oaRec.Code != http.StatusOK {
		t.Fatalf("openai status=%d body=%s", oaRec.Code, oaRec.Body.String())
	}

	// 3. OpenAI Responses /v1/responses: input message with [input_text, tool_result(content[].cache_control), input_text]
	respRaw, _ := json.Marshal(map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": prefixText},
					map[string]any{
						"type": "tool_result",
						"content": []any{
							map[string]any{
								"type":          "input_text",
								"text":          "cached nested tool output",
								"cache_control": map[string]any{"type": "ephemeral"},
							},
						},
					},
					map[string]any{"type": "input_text", "text": trailingText},
				},
			},
		},
	})
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respRaw))
	respReq.Header.Set("Content-Type", "application/json")
	respReq.Header.Set("Authorization", "Bearer oa-k")
	respReq.Header.Set("X-Babel-Skip-Cache-Control", "true")
	respRec := httptest.NewRecorder()
	mux.ServeHTTP(respRec, respReq)
	if respRec.Code != http.StatusOK {
		t.Fatalf("responses status=%d body=%s", respRec.Code, respRec.Body.String())
	}

	if len(forwarded) != 3 {
		t.Fatalf("expected 3 forwarded requests, got %d", len(forwarded))
	}

	anthParts := forwarded[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if anthParts[0].(map[string]any)["text"] != prefixText || anthParts[2].(map[string]any)["text"] != trailingShort {
		t.Fatalf("anthropic nested cache_control handling failed: %+v", anthParts)
	}
	oaParts := forwarded[1]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if oaParts[0].(map[string]any)["text"] != prefixText || oaParts[2].(map[string]any)["text"] != trailingShort {
		t.Fatalf("openai nested cache_control handling failed: %+v", oaParts)
	}
	respParts := forwarded[2]["input"].([]any)[0].(map[string]any)["content"].([]any)
	if respParts[0].(map[string]any)["text"] != prefixText || respParts[2].(map[string]any)["text"] != trailingShort {
		t.Fatalf("responses nested cache_control handling failed: %+v", respParts)
	}
}

func TestOpenAIPromptCacheKeyProtectsHistoricalToolResults(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true
	proxyCompressToolResults = true
	proxyToolResultKeepRecent = 2
	proxyLocalFastPath = true
	proxyAsyncWarmup = false

	// Tool output (>80 runes) containing ANSI codes + pretty JSON so localCompressToolResult
	// mutates it whenever tool result compression is NOT blocked.
	rawToolOutput := "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"records\": [\n    {\n      \"id\": \"r-101\",\n      \"amount\": 250,\n      \"note\": \"historical payload\"\n    }\n  ]\n}\n"

	var forwarded []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(b)
		if err != nil {
			t.Fatal(err)
		}
		forwarded = append(forwarded, doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","usage":{"prompt_tokens":30,"input_tokens":30}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: upstream.URL + "/v1", UpstreamOpenAI: upstream.URL + "/v1", Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	buildChat := func(extra map[string]any) []byte {
		doc := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "lookup"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": rawToolOutput},
				map[string]any{"role": "user", "content": "turn 2"},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "lookup"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": "latest tool output kept"},
				map[string]any{"role": "user", "content": "turn 3"},
			},
		}
		for k, v := range extra {
			doc[k] = v
		}
		raw, _ := json.Marshal(doc)
		return raw
	}

	buildResponses := func(extra map[string]any) []byte {
		doc := map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "c1", "name": "lookup"},
				map[string]any{"type": "function_call_output", "call_id": "c1", "output": rawToolOutput},
				map[string]any{"type": "message", "role": "user", "content": "turn 2"},
				map[string]any{"type": "function_call", "call_id": "c2", "name": "lookup"},
				map[string]any{"type": "function_call_output", "call_id": "c2", "output": "latest tool output kept"},
				map[string]any{"type": "message", "role": "user", "content": "turn 3"},
			},
		}
		for k, v := range extra {
			doc[k] = v
		}
		raw, _ := json.Marshal(doc)
		return raw
	}

	mux := newServerMux()
	send := func(path string, body []byte) {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-k")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// 1) Chat with prompt_cache_key -> rawToolOutput must stay byte-identical.
	send("/v1/chat/completions", buildChat(map[string]any{"prompt_cache_key": "sess-1"}))
	// 2) Chat with prompt_cache_retention -> rawToolOutput must stay byte-identical.
	send("/v1/chat/completions", buildChat(map[string]any{"prompt_cache_retention": "24h"}))
	// 3) Chat without cache key -> historical tool output IS compressed (proves fixture works).
	send("/v1/chat/completions", buildChat(nil))
	// 4) Responses with prompt_cache_key -> rawToolOutput must stay byte-identical.
	send("/v1/responses", buildResponses(map[string]any{"prompt_cache_key": "sess-1"}))
	// 5) Responses without cache key -> historical tool output IS compressed.
	send("/v1/responses", buildResponses(nil))

	if len(forwarded) != 5 {
		t.Fatalf("expected 5 forwarded requests, got %d", len(forwarded))
	}

	if got := forwarded[0]["messages"].([]any)[1].(map[string]any)["content"]; got != rawToolOutput {
		t.Fatalf("chat prompt_cache_key mutated historical tool output: %q", got)
	}
	if got := forwarded[1]["messages"].([]any)[1].(map[string]any)["content"]; got != rawToolOutput {
		t.Fatalf("chat prompt_cache_retention mutated historical tool output: %q", got)
	}
	if got := forwarded[2]["messages"].([]any)[1].(map[string]any)["content"]; got == rawToolOutput {
		t.Fatal("expected unprotected historical chat tool output to be compressed")
	}
	if got := forwarded[3]["input"].([]any)[1].(map[string]any)["output"]; got != rawToolOutput {
		t.Fatalf("responses prompt_cache_key mutated historical function_call_output: %q", got)
	}
	if got := forwarded[4]["input"].([]any)[1].(map[string]any)["output"]; got == rawToolOutput {
		t.Fatal("expected unprotected historical responses function_call_output to be compressed")
	}
}

func TestAnthropicSSEUsageSamplerZeroPromptTokensDoesNotStopEarly(t *testing.T) {
	// 1) message_start with input_tokens=0 followed by message_delta with non-zero usage.
	s1 := newAnthropicSSEUsageSampler()
	stream1 := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":85,\"cache_read_input_tokens\":15,\"output_tokens\":4}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for i := 0; i < len(stream1); i += 11 {
		end := i + 11
		if end > len(stream1) {
			end = len(stream1)
		}
		s1.Write([]byte(stream1[i:end]))
	}
	u1 := s1.Usage()
	if u1.PromptTokens != 100 || u1.CachedTokens != 15 {
		t.Fatalf("expected late Anthropic usage after zero message_start (100/15), got %+v", u1)
	}

	// 2) message_start with input_tokens=0 followed by message_stop must terminate at message_stop.
	s2 := newAnthropicSSEUsageSampler()
	s2.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0}}}\n\n"))
	if s2.done {
		t.Fatal("sampler stopped prematurely on zero-PromptTokens message_start")
	}
	s2.Write([]byte("data: {\"type\":\"message_stop\"}\n\n"))
	if !s2.done {
		t.Fatal("sampler did not stop on message_stop")
	}
	// Trailing data after message_stop must be ignored.
	s2.Write([]byte("data: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":999}}\n\n"))
	if s2.Tokens() != 0 {
		t.Fatalf("expected 0 tokens after message_stop termination, got %d", s2.Tokens())
	}

	// 3) Mid-stream event: error after message_start (PromptTokens > 0) must still set HasError().
	s3 := newAnthropicSSEUsageSampler()
	s3.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50}}}\n\n"))
	if !s3.done || s3.Tokens() != 50 {
		t.Fatalf("expected message_start with 50 tokens to finish usage capture, done=%v tok=%d", s3.done, s3.Tokens())
	}
	s3.Write([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"))
	if !s3.HasError() {
		t.Fatal("expected HasError()=true when event: error arrives after message_start")
	}

	// 4) Negative control: normal text delta mentioning JSON "error" and "error":null must NOT trigger HasError().
	s4 := newOpenAISSEUsageSampler()
	s4.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"error\\\":\\\"none\\\"}\"}}],\"error\":null}\n\n"))
	s4.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":42}}\n\ndata: [DONE]\n\n"))
	if s4.HasError() || s4.Tokens() != 42 {
		t.Fatalf("false positive on harmless error text/null: hasError=%v tok=%d", s4.HasError(), s4.Tokens())
	}
}

func TestProxyDefersSavingsAndMarksErrorOnSSEErrorFrameAndMidStreamAbort(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyLocalFastPath = true
	proxyAsyncWarmup = false

	var mode atomic.Value
	mode.Store("sse_event_error")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "sse_event_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40}}}\n\n")
			_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
		case "sse_json_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"upstream rate limit\",\"type\":\"rate_limit_error\"}}\n\n")
		case "responses_failed":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n")
			_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"upstream failed\"}}}\n\n")
		case "sse_abort":
			hj := w.(http.Hijacker)
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
			chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
			_, _ = rw.WriteString("37\r\n" + chunk + "\r\n")
			_ = rw.Flush()
			_ = conn.Close()
		case "non_sse_abort":
			hj := w.(http.Hijacker)
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			partial := `{"id":"partial","pad":"` + strings.Repeat("x", 8192)
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 16384\r\n\r\n" + partial)
			_ = rw.Flush()
			_ = conn.Close()
		}
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {
			Name:              "fx",
			APIKey:            "k",
			BaseURL:           upstream.URL + "/v1",
			UpstreamOpenAI:    upstream.URL + "/v1",
			UpstreamAnthropic: upstream.URL,
			Model:             "m",
			TokenEncoding:     "o200k_base",
		},
	}}); err != nil {
		t.Fatal(err)
	}

	proxy := httptest.NewServer(newServerMux())
	defer proxy.Close()

	// Pretty JSON triggers local_fast without compiler roundtrip (mutated=true, savedTokens>0).
	prettyJSON := "{\n  \"service\": \"billing-worker\",\n  \"timeout_ms\": 1500,\n  \"retries\": 3,\n  \"strict\": true,\n  \"rules\": [\n    \"never_delete_ledger\"\n  ]\n}"

	var logBuf bytes.Buffer
	proxyTerminalLogMu.Lock()
	oldWriter := proxyTerminalLogWriter
	proxyTerminalLogWriter = &logBuf
	proxyTerminalLogMu.Unlock()
	proxyTerminalLogEnabled.Store(true)
	t.Cleanup(func() {
		proxyTerminalLogEnabled.Store(false)
		proxyTerminalLogMu.Lock()
		proxyTerminalLogWriter = oldWriter
		proxyTerminalLogMu.Unlock()
	})

	runCheck := func(name, path, authHdr, authVal, bodyJSON string, expectReadErr bool) {
		t.Helper()
		mode.Store(name)
		beforeMetrics := proxyMetricsSnapshot()
		beforeBreakdown := proxyBreakdownSnapshot()
		beforeSeries, _ := savingsHistory.query("1h", time.Now())

		req, err := http.NewRequest(http.MethodPost, proxy.URL+path, strings.NewReader(bodyJSON))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(authHdr, authVal)
		resp, err := proxy.Client().Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", name, err)
		}
		_, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if expectReadErr && readErr == nil {
			t.Fatalf("%s expected mid-stream read error, got nil", name)
		}
		if !expectReadErr && readErr != nil {
			t.Fatalf("%s unexpected read error: %v", name, readErr)
		}

		drainAsyncLogRedaction(time.Second)
		afterMetrics := proxyMetricsSnapshot()
		if afterMetrics["adopted_total"] != beforeMetrics["adopted_total"] ||
			afterMetrics["adopted_saved_tokens_total"] != beforeMetrics["adopted_saved_tokens_total"] ||
			afterMetrics["adopted_orig_tokens_total"] != beforeMetrics["adopted_orig_tokens_total"] {
			t.Fatalf("%s credited adopted metrics on failed stream: before=%v after=%v", name, beforeMetrics, afterMetrics)
		}
		if afterMetrics["upstream_error_total"]-beforeMetrics["upstream_error_total"] != 1 {
			t.Fatalf("%s upstream_error_total delta=%d; want 1", name, afterMetrics["upstream_error_total"]-beforeMetrics["upstream_error_total"])
		}

		afterBreakdown := proxyBreakdownSnapshot()
		beforeRoles := beforeBreakdown["by_role"].(map[string]map[string]uint64)
		afterRoles := afterBreakdown["by_role"].(map[string]map[string]uint64)
		for role, vals := range afterRoles {
			if vals["saved_tokens"] != beforeRoles[role]["saved_tokens"] {
				t.Fatalf("%s credited role %s savings on failed stream: %d -> %d", name, role, beforeRoles[role]["saved_tokens"], vals["saved_tokens"])
			}
		}
		beforeProto := beforeBreakdown["by_protocol"].(map[string]map[string]uint64)
		afterProto := afterBreakdown["by_protocol"].(map[string]map[string]uint64)
		for proto, vals := range afterProto {
			if vals["saved_tokens"] != beforeProto[proto]["saved_tokens"] {
				t.Fatalf("%s credited protocol %s savings on failed stream: %d -> %d", name, proto, beforeProto[proto]["saved_tokens"], vals["saved_tokens"])
			}
		}

		afterSeries, _ := savingsHistory.query("1h", time.Now())
		if afterSeries.Totals.ProxySaved != beforeSeries.Totals.ProxySaved {
			t.Fatalf("%s recorded proxy savings event on failed stream: %d -> %d", name, beforeSeries.Totals.ProxySaved, afterSeries.Totals.ProxySaved)
		}

		logsMutex.RLock()
		latest := proxyLogs[0]
		logsMutex.RUnlock()
		if latest.Decision != "upstream_error" {
			t.Fatalf("%s log decision=%q; want upstream_error", name, latest.Decision)
		}
	}

	anthBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet",
		"max_tokens": 64,
		"stream":     true,
		"messages":   []any{map[string]any{"role": "user", "content": prettyJSON}},
	})
	oaBody, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": prettyJSON}},
	})

	oaNonStreamBody, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"stream":   false,
		"messages": []any{map[string]any{"role": "user", "content": prettyJSON}},
	})
	respBody, _ := json.Marshal(map[string]any{
		"model":  "gpt-5",
		"stream": true,
		"input":  prettyJSON,
	})

	runCheck("sse_event_error", "/v1/messages", "x-api-key", "anth-k", string(anthBody), false)
	runCheck("sse_json_error", "/v1/chat/completions", "Authorization", "Bearer oa-k", string(oaBody), false)
	runCheck("responses_failed", "/v1/responses", "Authorization", "Bearer oa-k", string(respBody), false)
	runCheck("sse_abort", "/v1/chat/completions", "Authorization", "Bearer oa-k", string(oaBody), true)
	runCheck("non_sse_abort", "/v1/chat/completions", "Authorization", "Bearer oa-k", string(oaNonStreamBody), true)

	proxyTerminalLogMu.Lock()
	logged := logBuf.String()
	proxyTerminalLogMu.Unlock()
	if strings.Contains(logged, "status=adopted") {
		t.Fatalf("terminal log emitted status=adopted for failed streams:\n%s", logged)
	}
	if strings.Count(logged, "status=upstream_error") != 5 {
		t.Fatalf("expected 5 upstream_error terminal logs, got:\n%s", logged)
	}
}
