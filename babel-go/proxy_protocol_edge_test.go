package main

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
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

func TestProxyCompressedNonSSEUsageExtraction(t *testing.T) {
	compressGzip := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		if _, err := gw.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	compressZlib := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		if _, err := zw.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	compressFlate := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := fw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	cases := []struct {
		name           string
		path           string
		authHdr        string
		authVal        string
		reqBody        string
		acceptEncoding string
		contentEnc     string
		plainResp      []byte
		encodeResp     func(*testing.T, []byte) []byte
		wantPrompt     uint64
		wantCached     uint64
		wantLogTokens  int
	}{
		{
			name:           "openai gzip with Accept-Encoding identity",
			path:           "/v1/chat/completions",
			authHdr:        "Authorization",
			authVal:        "Bearer oa-k",
			reqBody:        `{"model":"gpt-4o","messages":[{"role":"user","content":"Hello gzip."}]}`,
			acceptEncoding: "identity",
			contentEnc:     "gzip",
			plainResp:      []byte(`{"id":"ok-gz","usage":{"prompt_tokens":120,"prompt_tokens_details":{"cached_tokens":30}}}`),
			encodeResp:     compressGzip,
			wantPrompt:     120,
			wantCached:     30,
			wantLogTokens:  120,
		},
		{
			name:          "anthropic deflate zlib",
			path:          "/v1/messages",
			authHdr:       "x-api-key",
			authVal:       "anth-k",
			reqBody:       `{"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":"Hello deflate."}]}`,
			contentEnc:    "deflate",
			plainResp:     []byte(`{"id":"ok-df","usage":{"input_tokens":75,"cache_creation_input_tokens":10,"cache_read_input_tokens":15}}`),
			encodeResp:    compressZlib,
			wantPrompt:    100,
			wantCached:    15,
			wantLogTokens: 100,
		},
		{
			name:          "gemini raw deflate fallback",
			path:          "/v1beta/models/gemini-2.5-flash:generateContent",
			authHdr:       "x-goog-api-key",
			authVal:       "gem-k",
			reqBody:       `{"contents":[{"role":"user","parts":[{"text":"Hello gemini."}]}]}`,
			contentEnc:    "deflate",
			plainResp:     []byte(`{"usageMetadata":{"promptTokenCount":88,"cachedContentTokenCount":12}}`),
			encodeResp:    compressFlate,
			wantPrompt:    88,
			wantCached:    12,
			wantLogTokens: 88,
		},
		{
			name:           "gzip bomb exceeding decompressed limit still streams cleanly with 0 usage",
			path:           "/v1/chat/completions",
			authHdr:        "Authorization",
			authVal:        "Bearer oa-k",
			reqBody:        `{"model":"gpt-4o","messages":[{"role":"user","content":"Hello bomb."}]}`,
			acceptEncoding: "identity",
			contentEnc:     "gzip",
			plainResp:      []byte(`{"pad":"` + strings.Repeat("A", maxProxyUsageCaptureBytes+8192) + `","usage":{"prompt_tokens":999}}`),
			encodeResp:     compressGzip,
			wantPrompt:     0,
			wantCached:     0,
			wantLogTokens:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateDomainIntegration(t)
			isolateProxyState(t)
			resetProxySpeedVars(t)
			proxyLocalFastPath = false
			proxyAsyncWarmup = false

			compressedBody := tc.encodeResp(t, tc.plainResp)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", tc.contentEnc)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(compressedBody)
			}))
			defer upstream.Close()

			if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
				"fx": {
					Name:              "fx",
					APIKey:            "k-comp",
					BaseURL:           upstream.URL + "/v1",
					UpstreamOpenAI:    upstream.URL + "/v1",
					UpstreamAnthropic: upstream.URL,
					UpstreamGemini:    upstream.URL,
					Model:             "m",
				},
			}}); err != nil {
				t.Fatal(err)
			}

			proxy := httptest.NewServer(newServerMux())
			defer proxy.Close()

			before := proxyMetricsSnapshot()
			req, err := http.NewRequest(http.MethodPost, proxy.URL+tc.path, strings.NewReader(tc.reqBody))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(tc.authHdr, tc.authVal)
			if tc.acceptEncoding != "" {
				req.Header.Set("Accept-Encoding", tc.acceptEncoding)
			}
			// Disable Transport auto-decompression on the test client so we assert raw bytes match compressedBody.
			client := &http.Client{
				Timeout:   5 * time.Second,
				Transport: &http.Transport{DisableCompression: true},
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			gotBody, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d err=%v", resp.StatusCode, err)
			}
			if resp.Header.Get("Content-Encoding") != tc.contentEnc {
				t.Fatalf("Content-Encoding=%q; want %q", resp.Header.Get("Content-Encoding"), tc.contentEnc)
			}
			if !bytes.Equal(gotBody, compressedBody) {
				t.Fatalf("forwarded compressed bytes altered: got=%d want=%d", len(gotBody), len(compressedBody))
			}

			drainAsyncLogRedaction(time.Second)
			after := proxyMetricsSnapshot()
			if gotPrompt := after["upstream_prompt_tokens_total"] - before["upstream_prompt_tokens_total"]; gotPrompt != tc.wantPrompt {
				t.Fatalf("upstream_prompt_tokens_total delta=%d; want %d", gotPrompt, tc.wantPrompt)
			}
			if gotCached := after["upstream_cached_tokens_total"] - before["upstream_cached_tokens_total"]; gotCached != tc.wantCached {
				t.Fatalf("upstream_cached_tokens_total delta=%d; want %d", gotCached, tc.wantCached)
			}
			logsMutex.RLock()
			logCount := len(proxyLogs)
			gotLogTokens := 0
			if logCount > 0 {
				gotLogTokens = proxyLogs[0].RealPromptTokens
			}
			logsMutex.RUnlock()
			if logCount != 1 || gotLogTokens != tc.wantLogTokens {
				t.Fatalf("proxyLogs count=%d RealPromptTokens=%d; want 1/%d", logCount, gotLogTokens, tc.wantLogTokens)
			}
		})
	}
}

func TestProxyForwardDirectMidStreamOversizeDoesNotLabelUpstreamError(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyAsyncWarmup = false

	var upstreamReturn413 atomic.Bool
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if upstreamReturn413.Load() {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = io.WriteString(w, `{"error":{"message":"upstream payload too large"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"ok"}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: upstream.URL + "/v1", UpstreamOpenAI: upstream.URL + "/v1", Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("BABEL_PROXY_MAX_COMPILE_BYTES", "256")
	t.Setenv("BABEL_PROXY_MAX_BODY_BYTES", "512")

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

	guard := guardedLocalHandler(t)
	oversizePayload := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("Z", 1024) + `"}]}`)

	// 1. Chunked oversize (> compileLimit=256 and > maxBody=512) triggers MaxBytesReader mid-stream in forwardDirect.
	before := proxyMetricsSnapshot()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", bytes.NewReader(oversizePayload))
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer oa-k")
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked forwardDirect oversize status=%d; want 413 (body=%s)", rec.Code, rec.Body.String())
	}
	drainAsyncLogRedaction(time.Second)
	after := proxyMetricsSnapshot()
	if after["upstream_error_total"] != before["upstream_error_total"] {
		t.Fatalf("client MaxBytesReader 413 incremented upstream_error_total: %d -> %d", before["upstream_error_total"], after["upstream_error_total"])
	}
	logsMutex.RLock()
	latest := proxyLogs[0]
	logsMutex.RUnlock()
	if latest.Decision != "oversize" || strings.Contains(latest.Reason, "直通上游返回 HTTP 413") {
		t.Fatalf("client MaxBytesReader 413 mislabeled: decision=%q reason=%q", latest.Decision, latest.Reason)
	}

	// 2. X-Babel-Bypass chunked body > maxBody=512 also triggers MaxBytesReader mid-stream without upstream_error.
	before2 := proxyMetricsSnapshot()
	reqBypass := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", bytes.NewReader(oversizePayload))
	reqBypass.ContentLength = -1
	reqBypass.Header.Set("Content-Type", "application/json")
	reqBypass.Header.Set("Authorization", "Bearer oa-k")
	reqBypass.Header.Set("X-Babel-Bypass", "true")
	recBypass := httptest.NewRecorder()
	guard.ServeHTTP(recBypass, reqBypass)
	if recBypass.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("bypass chunked oversize status=%d; want 413", recBypass.Code)
	}
	drainAsyncLogRedaction(time.Second)
	after2 := proxyMetricsSnapshot()
	if after2["upstream_error_total"] != before2["upstream_error_total"] {
		t.Fatalf("bypass MaxBytesReader 413 incremented upstream_error_total: %d -> %d", before2["upstream_error_total"], after2["upstream_error_total"])
	}
	logsMutex.RLock()
	latest2 := proxyLogs[0]
	logsMutex.RUnlock()
	if latest2.Decision != "bypass" || latest2.UpstreamStatus != http.StatusRequestEntityTooLarge || strings.Contains(latest2.Reason, "直通上游返回 HTTP 413") {
		t.Fatalf("bypass MaxBytesReader 413 mislabeled: decision=%q status=%d reason=%q", latest2.Decision, latest2.UpstreamStatus, latest2.Reason)
	}

	// 3. Negative control: upstream actually returns HTTP 413 for a body within maxBody (400 bytes <= 512, > compileLimit=256).
	upstreamReturn413.Store(true)
	midPayload := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("M", 300) + `"}]}`)
	before3 := proxyMetricsSnapshot()
	reqUp413 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", bytes.NewReader(midPayload))
	reqUp413.ContentLength = -1
	reqUp413.Header.Set("Content-Type", "application/json")
	reqUp413.Header.Set("Authorization", "Bearer oa-k")
	recUp413 := httptest.NewRecorder()
	guard.ServeHTTP(recUp413, reqUp413)
	if recUp413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("upstream 413 status=%d; want 413", recUp413.Code)
	}
	drainAsyncLogRedaction(time.Second)
	after3 := proxyMetricsSnapshot()
	if after3["upstream_error_total"]-before3["upstream_error_total"] != 1 {
		t.Fatalf("actual upstream 413 should increment upstream_error_total by 1: %d -> %d", before3["upstream_error_total"], after3["upstream_error_total"])
	}
	logsMutex.RLock()
	latest3 := proxyLogs[0]
	logsMutex.RUnlock()
	if latest3.Decision != "upstream_error" || !strings.Contains(latest3.Reason, "直通上游返回 HTTP 413") {
		t.Fatalf("actual upstream 413 log mismatch: decision=%q reason=%q", latest3.Decision, latest3.Reason)
	}

	proxyTerminalLogMu.Lock()
	logged := logBuf.String()
	proxyTerminalLogMu.Unlock()
	if strings.Count(logged, "status=oversize") != 2 || strings.Count(logged, "status=upstream_error") != 1 {
		t.Fatalf("unexpected terminal log statuses:\n%s", logged)
	}
}
