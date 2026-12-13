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

func TestSSEUsageSamplerMultilinePrettyPrintedUsageAndErrors(t *testing.T) {
	type usageCase struct {
		name       string
		newSampler func() *sseUsageSampler
		stream     string
		wantPrompt int
		wantCached int
		wantCreate int
		wantError  bool
	}

	cases := []usageCase{
		{
			name:       "openai_multiline_usage_lf",
			newSampler: newOpenAISSEUsageSampler,
			stream: "data: {\n" +
				"data:   \"choices\": [],\n" +
				"data:   \"usage\": {\n" +
				"data:     \"prompt_tokens\": 321,\n" +
				"data:     \"prompt_tokens_details\": {\"cached_tokens\": 45}\n" +
				"data:   }\n" +
				"data: }\n\n" +
				"data: [DONE]\n\n",
			wantPrompt: 321,
			wantCached: 45,
		},
		{
			name:       "openai_multiline_usage_crlf_eof_no_blank_line",
			newSampler: newOpenAISSEUsageSampler,
			stream: "data: {\r\n" +
				"data:   \"choices\": [],\r\n" +
				"data:   \"usage\": {\r\n" +
				"data:     \"prompt_tokens\": 654\r\n" +
				"data:   }\r\n" +
				"data: }\r\n",
			wantPrompt: 654,
		},
		{
			name:       "responses_multiline_usage_eof_no_trailing_newline",
			newSampler: newOpenAIResponsesSSEUsageSampler,
			stream: "event: response.completed\r\n" +
				"data: {\r\n" +
				"data:   \"type\": \"response.completed\",\r\n" +
				"data:   \"response\": {\r\n" +
				"data:     \"usage\": {\r\n" +
				"data:       \"input_tokens\": 888,\r\n" +
				"data:       \"input_tokens_details\": {\"cached_tokens\": 222}\r\n" +
				"data:     }\r\n" +
				"data:   }\r\n" +
				"data: }",
			wantPrompt: 888,
			wantCached: 222,
		},
		{
			name:       "anthropic_multiline_usage_crlf",
			newSampler: newAnthropicSSEUsageSampler,
			stream: "event: message_start\r\n" +
				"data: {\r\n" +
				"data:   \"type\": \"message_start\",\r\n" +
				"data:   \"message\": {\r\n" +
				"data:     \"usage\": {\r\n" +
				"data:       \"input_tokens\": 100,\r\n" +
				"data:       \"cache_creation_input_tokens\": 25,\r\n" +
				"data:       \"cache_read_input_tokens\": 75\r\n" +
				"data:     }\r\n" +
				"data:   }\r\n" +
				"data: }\r\n\r\n" +
				"event: message_stop\r\n" +
				"data: {\"type\":\"message_stop\"}\r\n\r\n",
			wantPrompt: 200,
			wantCached: 75,
			wantCreate: 25,
		},
		{
			name:       "gemini_multiline_usage_eof",
			newSampler: newGeminiSSEUsageSampler,
			stream: "data: {\n" +
				"data:   \"usageMetadata\": {\n" +
				"data:     \"promptTokenCount\": 512,\n" +
				"data:     \"cachedContentTokenCount\": 128\n" +
				"data:   }\n" +
				"data: }\n",
			wantPrompt: 512,
			wantCached: 128,
		},
		{
			name:       "openai_multiline_inband_json_error_without_event_header",
			newSampler: newOpenAISSEUsageSampler,
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
				"data: {\n" +
				"data:   \"error\": {\n" +
				"data:     \"message\": \"rate limit exceeded\",\n" +
				"data:     \"type\": \"rate_limit_error\"\n" +
				"data:   }\n" +
				"data: }\n\n",
			wantError: true,
		},
		{
			name:       "responses_multiline_failed_crlf_eof_without_blank_line",
			newSampler: newOpenAIResponsesSSEUsageSampler,
			stream: "data: {\r\n" +
				"data:   \"type\": \"response.failed\",\r\n" +
				"data:   \"response\": {\r\n" +
				"data:     \"status\": \"failed\",\r\n" +
				"data:     \"error\": {\"code\": \"server_error\"}\r\n" +
				"data:   }\r\n" +
				"data: }\r\n",
			wantError: true,
		},
		{
			name:       "anthropic_event_error_plain_text_eof",
			newSampler: newAnthropicSSEUsageSampler,
			stream: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50}}}\n\n" +
				"event: error\ndata: overloaded\n",
			wantPrompt: 50,
			wantError:  true,
		},
		{
			name:       "gemini_multiline_inband_error",
			newSampler: newGeminiSSEUsageSampler,
			stream: "data: {\r\n" +
				"data:   \"error\": {\r\n" +
				"data:     \"code\": 503,\r\n" +
				"data:     \"message\": \"unavailable\"\r\n" +
				"data:   }\r\n" +
				"data: }\r\n\r\n",
			wantError: true,
		},
		{
			name:       "openai_multiline_harmless_error_null_negative_control",
			newSampler: newOpenAISSEUsageSampler,
			stream: "data: {\n" +
				"data:   \"choices\": [{\"delta\": {\"content\": \"{\\\"error\\\":\\\"none\\\"}\"}}],\n" +
				"data:   \"error\": null\n" +
				"data: }\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":44}}\n\n",
			wantPrompt: 44,
			wantError:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, chunkSize := range []int{len(tc.stream), 7, 1} {
				s := tc.newSampler()
				for i := 0; i < len(tc.stream); i += chunkSize {
					end := i + chunkSize
					if end > len(tc.stream) {
						end = len(tc.stream)
					}
					s.Write([]byte(tc.stream[i:end]))
				}
				if gotErr := s.HasError(); gotErr != tc.wantError {
					t.Fatalf("chunkSize=%d HasError()=%v; want %v", chunkSize, gotErr, tc.wantError)
				}
				u := s.Usage()
				if u.PromptTokens != tc.wantPrompt || u.CachedTokens != tc.wantCached || u.CacheCreationTokens != tc.wantCreate {
					t.Fatalf("chunkSize=%d Usage()=%+v; want prompt=%d cached=%d create=%d", chunkSize, u, tc.wantPrompt, tc.wantCached, tc.wantCreate)
				}
			}
		})
	}

	t.Run("multiline_event_overflow_drops_cleanly_and_recovers", func(t *testing.T) {
		s := newOpenAISSEUsageSampler()
		half := strings.Repeat("a", maxProxyUsageCaptureBytes/2+1024)
		oversized := "data: {\n" +
			"data:   \"pad1\": \"" + half + "\",\n" +
			"data:   \"pad2\": \"" + half + "\"\n" +
			"data: }\n\n"
		s.Write([]byte(oversized))
		s.Write([]byte("data: {\ndata:   \"usage\": {\"prompt_tokens\": 77}\ndata: }\n\n"))
		if s.HasError() {
			t.Fatal("unexpected HasError after overflow recovery")
		}
		if got := s.Tokens(); got != 77 {
			t.Fatalf("Tokens()=%d; want 77 after multiline overflow recovery", got)
		}
	})
}

func TestProxyStructuredStreamMultilineSSEErrorAndUsageE2E(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyLocalFastPath = true
	proxyAsyncWarmup = false

	var mode atomic.Value
	mode.Store("usage")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		switch mode.Load().(string) {
		case "usage":
			_, _ = io.WriteString(w, "data: {\r\n"+
				"data:   \"choices\": [{\"delta\": {}, \"finish_reason\": \"stop\"}],\r\n"+
				"data:   \"usage\": {\r\n"+
				"data:     \"prompt_tokens\": 189,\r\n"+
				"data:     \"prompt_tokens_details\": {\"cached_tokens\": 33}\r\n"+
				"data:   }\r\n"+
				"data: }\r\n")
		case "error":
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\n"+
				"data:   \"error\": {\n"+
				"data:     \"message\": \"mid-stream failure\",\n"+
				"data:     \"type\": \"server_error\"\n"+
				"data:   }\n"+
				"data: }\n")
		}
	}))
	defer upstream.Close()

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Verify config carefully, preserve exact flags and check output.")
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: compilerSrv.URL, UpstreamOpenAI: upstream.URL + "/v1", Model: "m", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	proxy := httptest.NewServer(newServerMux())
	defer proxy.Close()

	redundantPrompt := strings.Repeat("Please   note   that   in   order   to   verify   this   configuration   correctly,   we   should   always   preserve   every   exact   flag   and   check   the   output   carefully.   ", 2)
	bodyBytes, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"stream":   true,
		"messages": []map[string]string{{"role": "system", "content": redundantPrompt}, {"role": "user", "content": "hi"}},
	})

	doReq := func() {
		req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer oa-k")
		resp, err := proxy.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		drainAsyncLogRedaction(time.Second)
	}

	beforeUsage := proxyMetricsSnapshot()
	mode.Store("usage")
	doReq()
	afterUsage := proxyMetricsSnapshot()
	if afterUsage["adopted_total"]-beforeUsage["adopted_total"] != 1 {
		t.Fatalf("adopted_total delta=%d; want 1", afterUsage["adopted_total"]-beforeUsage["adopted_total"])
	}
	logsMutex.RLock()
	usageLog := proxyLogs[0]
	logsMutex.RUnlock()
	if usageLog.RealPromptTokens != 189 {
		t.Fatalf("RealPromptTokens=%d; want 189", usageLog.RealPromptTokens)
	}

	beforeErr := proxyMetricsSnapshot()
	mode.Store("error")
	doReq()
	afterErr := proxyMetricsSnapshot()
	if afterErr["adopted_total"] != beforeErr["adopted_total"] {
		t.Fatalf("adopted_total incremented on multiline SSE error: %d -> %d", beforeErr["adopted_total"], afterErr["adopted_total"])
	}
	if afterErr["upstream_error_total"]-beforeErr["upstream_error_total"] != 1 {
		t.Fatalf("upstream_error_total delta=%d; want 1", afterErr["upstream_error_total"]-beforeErr["upstream_error_total"])
	}
	logsMutex.RLock()
	errLog := proxyLogs[0]
	logsMutex.RUnlock()
	if errLog.Decision != "upstream_error" {
		t.Fatalf("log Decision=%q; want upstream_error", errLog.Decision)
	}
}

func TestSSEUsageSamplerOversizedErrorEventPreservesError(t *testing.T) {
	oversizedPayload := strings.Repeat("x", maxProxyUsageCaptureBytes+1024)
	halfPayload := strings.Repeat("y", maxProxyUsageCaptureBytes/2+1024)

	cases := []struct {
		name      string
		chunks    []string
		wantError bool
	}{
		{
			name: "event_error_single_line_oversized_data",
			chunks: []string{
				"event: error\n" +
					"data: {\"message\":\"" + oversizedPayload + "\"}\n\n",
			},
			wantError: true,
		},
		{
			name: "event_error_single_line_oversized_data_split_across_chunks_eof",
			chunks: []string{
				"event: error\ndata: ",
				oversizedPayload,
			},
			wantError: true,
		},
		{
			name: "event_error_single_line_oversized_data_split_with_newline",
			chunks: []string{
				"event: error\ndata: ",
				oversizedPayload + "\n\n",
			},
			wantError: true,
		},
		{
			name: "event_response_failed_oversized_multiline_data",
			chunks: []string{
				"event: response.failed\n" +
					"data: {\"part1\":\"" + halfPayload + "\"\n" +
					"data: ,\"part2\":\"" + halfPayload + "\"}\n\n",
			},
			wantError: true,
		},
		{
			name: "event_error_oversized_comment_before_eof",
			chunks: []string{
				"event: error\n: " + strings.Repeat("c", maxSSELineBytes+128),
			},
			wantError: true,
		},
		{
			name: "negative_control_non_error_oversized_data",
			chunks: []string{
				"event: content_block_delta\n" +
					"data: {\"text\":\"" + oversizedPayload + "\"}\n\n",
			},
			wantError: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newAnthropicSSEUsageSampler()
			for _, c := range tc.chunks {
				s.Write([]byte(c))
			}
			if got := s.HasError(); got != tc.wantError {
				t.Fatalf("HasError()=%v; want %v", got, tc.wantError)
			}
		})
	}
}

func TestProxySSEOversizedErrorEventPreservesErrorAndSkipsBookSuccess(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyLocalFastPath = true
	proxyAsyncWarmup = false

	oversized := strings.Repeat("e", maxProxyUsageCaptureBytes+2048)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":120}}}\n\n")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\""+oversized+"\"}}\n\n")
	}))
	defer upstream.Close()

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "Verify config carefully, preserve exact flags and check output.")
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: compilerSrv.URL, UpstreamAnthropic: upstream.URL, Model: "m", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	proxy := httptest.NewServer(newServerMux())
	defer proxy.Close()

	redundantPrompt := strings.Repeat("Please   note   that   in   order   to   verify   this   configuration   correctly,   we   should   always   preserve   every   exact   flag   and   check   the   output   carefully.   ", 2)
	bodyBytes, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 64,
		"stream":     true,
		"system":     redundantPrompt,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
	})

	before := proxyMetricsSnapshot()
	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/messages", bytes.NewReader(bodyBytes))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-k")
	resp, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	drainAsyncLogRedaction(time.Second)

	after := proxyMetricsSnapshot()
	if after["adopted_total"] != before["adopted_total"] {
		t.Fatalf("adopted_total incremented on oversized SSE error (false bookSuccess): %d -> %d", before["adopted_total"], after["adopted_total"])
	}
	if after["upstream_error_total"]-before["upstream_error_total"] != 1 {
		t.Fatalf("upstream_error_total delta=%d; want 1", after["upstream_error_total"]-before["upstream_error_total"])
	}
	logsMutex.RLock()
	if len(proxyLogs) == 0 {
		logsMutex.RUnlock()
		t.Fatal("expected proxyLogs entry")
	}
	errLog := proxyLogs[0]
	logsMutex.RUnlock()
	if errLog.Decision != "upstream_error" {
		t.Fatalf("log Decision=%q; want upstream_error", errLog.Decision)
	}
}

func TestProxyForwardDirectMidStreamAbortReconcilesErrorAndTerminalLog(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyAsyncWarmup = false

	t.Setenv("BABEL_PROXY_MAX_COMPILE_BYTES", "128")

	var mode atomic.Value
	mode.Store("sse_abort")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hj := w.(http.Hijacker)
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		if mode.Load().(string) == "sse_abort" {
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
			chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
			_, _ = rw.WriteString("37\r\n" + chunk + "\r\n")
			_ = rw.Flush()
		} else {
			partial := `{"id":"partial","pad":"` + strings.Repeat("x", 4096)
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 16384\r\n\r\n" + partial)
			_ = rw.Flush()
		}
		_ = conn.Close()
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: upstream.URL + "/v1", UpstreamOpenAI: upstream.URL + "/v1", Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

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

	proxy := httptest.NewServer(newServerMux())
	defer proxy.Close()

	cases := []struct {
		name      string
		mode      string
		bypass    bool
		body      string
		wantCount int
	}{
		{
			name:      "bypass_sse_abort",
			mode:      "sse_abort",
			bypass:    true,
			body:      `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantCount: 1,
		},
		{
			name:      "oversize_non_sse_abort",
			mode:      "non_sse_abort",
			bypass:    false,
			body:      `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("Z", 512) + `"}]}`,
			wantCount: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode.Store(tc.mode)
			proxyTerminalLogMu.Lock()
			logBuf.Reset()
			proxyTerminalLogMu.Unlock()
			before := proxyMetricsSnapshot()

			req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.ContentLength = -1
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer oa-k")
			if tc.bypass {
				req.Header.Set("X-Babel-Bypass", "1")
			}

			resp, err := proxy.Client().Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			_, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil {
				t.Fatal("expected mid-stream read error on aborted upstream connection, got nil")
			}

			// Wait for the server handler goroutine's panic defer to finish writing terminal log and async log update.
			deadline := time.Now().Add(2 * time.Second)
			var termLog string
			for time.Now().Before(deadline) {
				proxyTerminalLogMu.Lock()
				termLog = logBuf.String()
				proxyTerminalLogMu.Unlock()
				if strings.Contains(termLog, "status=upstream_error") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			drainAsyncLogRedaction(time.Second)

			after := proxyMetricsSnapshot()
			if after["upstream_error_total"]-before["upstream_error_total"] != 1 {
				t.Fatalf("upstream_error_total delta=%d; want 1", after["upstream_error_total"]-before["upstream_error_total"])
			}

			logsMutex.RLock()
			if len(proxyLogs) != tc.wantCount {
				logsMutex.RUnlock()
				t.Fatalf("len(proxyLogs)=%d; want %d", len(proxyLogs), tc.wantCount)
			}
			latest := proxyLogs[0]
			logsMutex.RUnlock()
			if latest.Decision != "upstream_error" {
				t.Fatalf("latest.Decision=%q; want upstream_error", latest.Decision)
			}
			if !strings.Contains(termLog, "status=upstream_error") {
				t.Fatalf("expected terminal log to contain status=upstream_error, got %q", termLog)
			}
		})
	}
}

func TestProxyPassthroughJSONStreamSetsIdentityAcceptEncoding(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyAsyncWarmup = false

	t.Setenv("BABEL_PROXY_MAX_COMPILE_BYTES", "10240")

	var gotAcceptEncoding atomic.Value
	var gotBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		b, _ := io.ReadAll(r.Body)
		gotBody.Store(string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{ActiveProfile: "fx", Profiles: map[string]Profile{
		"fx": {Name: "fx", APIKey: "k", BaseURL: upstream.URL + "/v1", UpstreamOpenAI: upstream.URL + "/v1", UpstreamAnthropic: upstream.URL, Model: "m"},
	}}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		path       string
		authHdr    string
		authVal    string
		bypass     bool
		chunked    bool
		body       string
		wantAccept string
	}{
		{
			name:       "bypass_openai_json_stream_true",
			path:       "/v1/chat/completions",
			authHdr:    "Authorization",
			authVal:    "Bearer oa-k",
			bypass:     true,
			body:       `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantAccept: "identity",
		},
		{
			name:       "bypass_anthropic_json_stream_spaced",
			path:       "/v1/messages",
			authHdr:    "x-api-key",
			authVal:    "anth-k",
			bypass:     true,
			body:       `{"model":"claude-sonnet","max_tokens":64,"stream" : true,"messages":[{"role":"user","content":"hi"}]}`,
			wantAccept: "identity",
		},
		{
			name:       "chunked_oversize_rawbody_stream_true_after_9kb_messages",
			path:       "/v1/chat/completions",
			authHdr:    "Authorization",
			authVal:    "Bearer oa-k",
			chunked:    true,
			body:       `{"model":"gpt-4o","messages":[{"role":"user","content":"` + strings.Repeat("A", 9200) + `"}],"stream": true,"pad":"` + strings.Repeat("B", 1500) + `"}`,
			wantAccept: "identity",
		},
		{
			name:       "v1_passthrough_route_json_stream_true",
			path:       "/v1/custom-stream",
			authHdr:    "Authorization",
			authVal:    "Bearer oa-k",
			body:       `{"model":"gpt-4o","stream":true,"input":"hi"}`,
			wantAccept: "identity",
		},
		{
			name:       "negative_control_stream_false_with_nested_string",
			path:       "/v1/chat/completions",
			authHdr:    "Authorization",
			authVal:    "Bearer oa-k",
			bypass:     true,
			body:       `{"model":"gpt-4o","messages":[{"role":"user","content":"\"stream\": true"}],"stream":false}`,
			wantAccept: "gzip",
		},
	}

	mux := newServerMux()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotAcceptEncoding.Store("")
			gotBody.Store("")

			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.chunked {
				req.ContentLength = -1
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Accept-Encoding", "gzip, br")
			req.Header.Set(tc.authHdr, tc.authVal)
			if tc.bypass {
				req.Header.Set("X-Babel-Bypass", "1")
			}

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d; want 200 body=%s", rec.Code, rec.Body.String())
			}
			if got := gotAcceptEncoding.Load().(string); got != tc.wantAccept {
				t.Fatalf("upstream Accept-Encoding=%q; want %q", got, tc.wantAccept)
			}
			if got := gotBody.Load().(string); got != tc.body {
				t.Fatalf("forwarded body mismatch: got len=%d want len=%d", len(got), len(tc.body))
			}
		})
	}
}
