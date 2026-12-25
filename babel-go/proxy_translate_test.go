package main

import (
	"bytes"
	"compress/flate"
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

func TestProxyTranslateAnthropicToOpenAINonStreamAndStreamWithCompressionFirst(t *testing.T) {
	isolateProxyState(t)

	var (
		gotPath        string
		gotAuth        string
		gotAnthropicH  string
		gotReqBody     map[string]any
		upstreamHitCnt atomic.Int32
	)
	openaiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHitCnt.Add(1)
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAnthropicH = r.Header.Get("x-api-key")
		raw, _ := io.ReadAll(r.Body)
		gotReqBody = nil
		_ = json.Unmarshal(raw, &gotReqBody)

		if stream, _ := gotReqBody["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			chunks := []string{
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Thinking..."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"Inspecting file"},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_r1","type":"function","function":{"name":"read_file","arguments":""}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"main.go\"}"}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":640,"completion_tokens":38,"total_tokens":678,"prompt_tokens_details":{"cached_tokens":240}}}`,
				`data: [DONE]`,
			}
			for _, c := range chunks {
				_, _ = io.WriteString(w, c+"\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id": "chatcmpl-ns1",
			"object": "chat.completion",
			"model": "gpt-4o",
			"choices": [{
				"index": 0,
				"finish_reason": "tool_calls",
				"message": {
					"role": "assistant",
					"reasoning_content": "Let me check.",
					"content": "Calling tool.",
					"tool_calls": [{
						"id": "call_ns1",
						"type": "function",
						"function": {"name": "read_file", "arguments": "{\"path\":\"go.mod\"}"}
					}]
				}
			}],
			"usage": {
				"prompt_tokens": 500,
				"completion_tokens": 45,
				"total_tokens": 545,
				"prompt_tokens_details": {"cached_tokens": 100}
			}
		}`)
	}))
	defer openaiUpstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				APIKey:         "sk-ROLE2-COMPILER-SECRET-NEVER-LEAK",
				StrategyPreset: StrategyPresetLocalOnly,
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "claude-to-openai",
						Name:         "Claude via OpenAI",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Primary: UpstreamRouteTarget{
							URL:            openaiUpstream.URL + "/v1",
							APIKey:         "sk-route-openai-key",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Build a verbose system prompt with decorative banners, extra blank lines, and
	// 2-space pretty-printed embedded JSON so Babel's <1ms deterministic local fast-path
	// compresses it BEFORE cross-protocol translation!
	verboseSystem := "================================================================\n\n\n\n" +
		"System instructions for the coding agent:   \n\n\n\n" +
		"{\n" +
		"  \"alpha\": 1,\n" +
		"  \"beta\": 2,\n" +
		"  \"gamma\": \"value_gamma\",\n" +
		"  \"delta\": \"value_delta\",\n" +
		"  \"epsilon\": \"value_epsilon\",\n" +
		"  \"zeta\": \"value_zeta\",\n" +
		"  \"eta\": \"value_eta\"\n" +
		"}\n\n\n\n" +
		"----------------------------------------------------------------\n\n\n\n" +
		"Follow all formatting rules strictly when editing files in the repository."

	// 1. Non-streaming Anthropic -> OpenAI Chat
	reqPayload := map[string]any{
		"model":      "claude-sonnet-4-20250514",
		"max_tokens": 1024,
		"stream":     false,
		"system":     verboseSystem,
		"tools": []any{
			map[string]any{
				"name":        "read_file",
				"description": "Read a file",
				"input_schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
					"required":   []any{"path"},
				},
			},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Read go.mod"},
		},
	}
	bodyBytes, _ := json.Marshal(reqPayload)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-client-anthropic-key")
	req.Header.Set("anthropic-version", "2023-06-01")

	rec := httptest.NewRecorder()
	anthropicProxyHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("non-stream Anthropic->OpenAI failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Babel-Translated-Protocol"); got != "anthropic->openai" {
		t.Fatalf("expected X-Babel-Translated-Protocol=anthropic->openai, got %q", got)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected upstream path /v1/chat/completions, got %q", gotPath)
	}
	// Verify Role-2 key and client Anthropic key did NOT leak to OpenAI route target!
	if gotAuth != "Bearer sk-route-openai-key" || gotAnthropicH != "" {
		t.Fatalf("unexpected upstream auth headers: Authorization=%q x-api-key=%q", gotAuth, gotAnthropicH)
	}
	if gotReqBody["model"] != "gpt-4o" {
		t.Fatalf("expected rewritten model gpt-4o, got %#v", gotReqBody["model"])
	}
	// Verify Babel compressed the verbose JSON whitespace BEFORE translating to OpenAI!
	msgs := gotReqBody["messages"].([]any)
	sentSys := msgs[0].(map[string]any)["content"].(string)
	if len(sentSys) >= len(verboseSystem) {
		t.Fatalf("expected Babel local compression to run BEFORE translation: orig=%d sent=%d (%q)", len(verboseSystem), len(sentSys), sentSys)
	}

	var anthResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &anthResp); err != nil {
		t.Fatalf("decode translated Anthropic response: %v body=%s", err, rec.Body.String())
	}
	if anthResp["type"] != "message" || anthResp["stop_reason"] != "tool_use" {
		t.Fatalf("unexpected Anthropic response: %#v", anthResp)
	}
	usage := anthResp["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 400 || usage["cache_read_input_tokens"].(float64) != 100 || usage["output_tokens"].(float64) != 45 {
		t.Fatalf("unexpected translated Anthropic usage: %#v", usage)
	}

	// Verify ProxyLog captured TranslatedProtocol and RealPromptTokens.
	logsMutex.RLock()
	foundTranslatedLog := false
	for _, l := range proxyLogs {
		if l.TranslatedProtocol == "anthropic->openai" && l.RealPromptTokens == 500 {
			foundTranslatedLog = true
			break
		}
	}
	logsMutex.RUnlock()
	if !foundTranslatedLog {
		t.Fatalf("expected ProxyLog with TranslatedProtocol=anthropic->openai and RealPromptTokens=500")
	}

	// 2. Streaming Anthropic -> OpenAI Chat (with stream_options.include_usage=true + SSE state machine!)
	reqPayload["stream"] = true
	streamBody, _ := json.Marshal(reqPayload)
	sReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(streamBody))
	sReq.Header.Set("Content-Type", "application/json")
	sReq.Header.Set("x-api-key", "sk-client-anthropic-key")
	sReq.Header.Set("anthropic-version", "2023-06-01")

	sRec := httptest.NewRecorder()
	anthropicProxyHandler(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("stream Anthropic->OpenAI failed: status=%d body=%s", sRec.Code, sRec.Body.String())
	}
	if got := sRec.Header().Get("X-Babel-Translated-Protocol"); got != "anthropic->openai" {
		t.Fatalf("expected X-Babel-Translated-Protocol=anthropic->openai on stream, got %q", got)
	}
	so, _ := gotReqBody["stream_options"].(map[string]any)
	if so == nil || so["include_usage"] != true {
		t.Fatalf("expected OpenAI stream_options.include_usage=true, got %#v", gotReqBody["stream_options"])
	}
	sseOut := sRec.Body.String()
	for _, want := range []string{
		"event: message_start\n",
		`"thinking":"Thinking..."`,
		`"text":"Inspecting file"`,
		`"id":"call_r1"`,
		`"name":"read_file"`,
		`"partial_json":"{\"path\":\"main.go\"}"`,
		"event: message_delta\n",
		`"stop_reason":"tool_use"`,
		`"input_tokens":400`,
		`"cache_read_input_tokens":240`,
		`"output_tokens":38`,
		"event: message_stop\n",
	} {
		if !strings.Contains(sseOut, want) {
			t.Errorf("missing %q in streaming Anthropic SSE:\n%s", want, sseOut)
		}
	}

	// Verify real upstream usage (640 prompt, 240 cached) was captured into proxyLogs!
	logsMutex.RLock()
	foundStreamUsage := false
	for _, l := range proxyLogs {
		if l.TranslatedProtocol == "anthropic->openai" && l.RealPromptTokens == 640 && l.UpstreamCachedTokens == 240 {
			foundStreamUsage = true
			break
		}
	}
	logsMutex.RUnlock()
	if !foundStreamUsage {
		t.Fatalf("expected streaming ProxyLog with RealPromptTokens=640 and UpstreamCachedTokens=240")
	}
}

func TestProxyTranslateAnthropicGeminiOpenAIResponsesMesh(t *testing.T) {
	isolateProxyState(t)

	// Mock Gemini upstream supporting both :generateContent and :streamGenerateContent?alt=sse
	var gotGemPath, gotGemQuery, gotGemKey string
	geminiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGemPath = r.URL.Path
		gotGemQuery = r.URL.RawQuery
		gotGemKey = r.Header.Get("x-goog-api-key")
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"GemPlan"},{"text":"GemHi"}]}}]}`+"\n\n")
			_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"stat","args":{"file":"x.go"}}}]}}],"usageMetadata":{"promptTokenCount":250,"candidatesTokenCount":30,"totalTokenCount":280,"cachedContentTokenCount":50}}`+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Gemini OK"}]}}],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":15,"totalTokenCount":135}}`)
	}))
	defer geminiUpstream.Close()

	// Mock Anthropic upstream supporting streaming + non-streaming
	var gotAnthKey, gotAnthVer string
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAnthKey = r.Header.Get("x-api-key")
		gotAnthVer = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		var reqObj map[string]any
		_ = json.Unmarshal(raw, &reqObj)
		if stream, _ := reqObj["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_a1\",\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":180,\"output_tokens\":0}}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"From Claude\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"ping\",\"input\":{}}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"host\\\":\\\"1.1.1.1\\\"}\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":22}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_a2","type":"message","role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"Anthropic Reply"}],"stop_reason":"end_turn","usage":{"input_tokens":90,"output_tokens":12}}`)
	}))
	defer anthropicUpstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:   "default",
				APIKey: "sk-ROLE2-COMPILER-DO-NOT-USE",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "anth-to-gem",
						Name:         "Anthropic to Gemini",
						Protocol:     "anthropic",
						ModelPattern: "claude-gem*",
						Primary: UpstreamRouteTarget{
							URL:            geminiUpstream.URL,
							ModelRewrite:   "gemini-2.5-pro",
							TargetProtocol: "gemini",
						},
						Enabled: true,
					},
					{
						ID:           "oa-to-anth",
						Name:         "OpenAI to Anthropic",
						Protocol:     "openai",
						ModelPattern: "gpt-anth*",
						Primary: UpstreamRouteTarget{
							URL:            anthropicUpstream.URL,
							ModelRewrite:   "claude-sonnet-4",
							TargetProtocol: "anthropic",
						},
						Enabled: true,
					},
					{
						ID:           "oa-to-gem",
						Name:         "OpenAI to Gemini",
						Protocol:     "openai",
						ModelPattern: "gpt-gem*",
						Primary: UpstreamRouteTarget{
							URL:            geminiUpstream.URL,
							ModelRewrite:   "gemini-2.5-flash",
							TargetProtocol: "gemini",
						},
						Enabled: true,
					},
					{
						ID:           "resp-to-anth",
						Name:         "Responses to Anthropic",
						Protocol:     "responses",
						ModelPattern: "codex-anth*",
						Primary: UpstreamRouteTarget{
							URL:            anthropicUpstream.URL,
							ModelRewrite:   "claude-sonnet-4",
							TargetProtocol: "anthropic",
						},
						Enabled: true,
					},
					{
						ID:           "gem-to-anth",
						Name:         "Gemini to Anthropic",
						Protocol:     "gemini",
						ModelPattern: "gemini-anth*",
						Primary: UpstreamRouteTarget{
							URL:            anthropicUpstream.URL,
							ModelRewrite:   "claude-sonnet-4",
							TargetProtocol: "anthropic",
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Anthropic -> Gemini streaming (client passthrough auth remapped x-api-key -> x-goog-api-key!)
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-gem-1","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"Hello"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "AIza-client-passthrough-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Anthropic->Gemini stream failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "anthropic->gemini" {
			t.Fatalf("expected anthropic->gemini header, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if gotGemPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" || gotGemQuery != "alt=sse" {
			t.Fatalf("unexpected Gemini target URL: path=%q query=%q", gotGemPath, gotGemQuery)
		}
		if gotGemKey != "AIza-client-passthrough-key" {
			t.Fatalf("expected remapped x-goog-api-key, got %q", gotGemKey)
		}
		if !strings.Contains(rec.Body.String(), `"name":"stat"`) || !strings.Contains(rec.Body.String(), `"stop_reason":"tool_use"`) {
			t.Fatalf("unexpected Anthropic SSE from Gemini: %s", rec.Body.String())
		}
	}

	// 2. OpenAI Chat -> Anthropic streaming (Bearer token remapped to x-api-key + anthropic-version!)
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-anth-1","stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-ant-from-openai-client")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("OpenAI->Anthropic stream failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "openai->anthropic" {
			t.Fatalf("expected openai->anthropic, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if gotAnthKey != "sk-ant-from-openai-client" || gotAnthVer != "2023-06-01" {
			t.Fatalf("expected remapped Anthropic auth/version headers, got key=%q ver=%q", gotAnthKey, gotAnthVer)
		}
		if !strings.Contains(rec.Body.String(), `"content":"From Claude"`) || !strings.Contains(rec.Body.String(), `data: [DONE]`) {
			t.Fatalf("unexpected OpenAI SSE from Anthropic: %s", rec.Body.String())
		}
	}

	// 3. OpenAI Chat -> Gemini non-streaming
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-gem-1","messages":[{"role":"user","content":"Hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer AIza-oa-to-gem")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("OpenAI->Gemini failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "openai->gemini" {
			t.Fatalf("expected openai->gemini, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if !strings.Contains(rec.Body.String(), `"content":"Gemini OK"`) {
			t.Fatalf("unexpected OpenAI JSON from Gemini: %s", rec.Body.String())
		}
	}

	// 4. OpenAI Responses -> Anthropic streaming
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"codex-anth-1","stream":true,"input":"Run ping"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-ant-from-codex")
		rec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Responses->Anthropic stream failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "responses->anthropic" {
			t.Fatalf("expected responses->anthropic, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		body := rec.Body.String()
		for _, want := range []string{"event: response.created\n", "event: response.output_text.delta\n", "event: response.function_call_arguments.delta\n", "event: response.completed\n", `"input_tokens":180`} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in Responses SSE from Anthropic:\n%s", want, body)
			}
		}
	}

	// 5. Gemini -> Anthropic non-streaming
	{
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-anth-1:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"Hello"}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", "sk-ant-from-gemini")
		rec := httptest.NewRecorder()
		geminiRouteHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Gemini->Anthropic failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "gemini->anthropic" {
			t.Fatalf("expected gemini->anthropic, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if !strings.Contains(rec.Body.String(), `"text":"Anthropic Reply"`) {
			t.Fatalf("unexpected Gemini JSON from Anthropic: %s", rec.Body.String())
		}
	}
}

func TestProxyTranslateHeterogeneous503FailoverAnthropicToOpenAISSE(t *testing.T) {
	isolateProxyState(t)

	var primaryHits, fallbackHits atomic.Int32
	var fbAuth, fbAnthropicKey string

	// Primary: native Anthropic endpoint returning HTTP 503 Overloaded
	anthropicPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Anthropic overloaded"}}`)
	}))
	defer anthropicPrimary.Close()

	// Fallback: OpenAI Chat endpoint returning live SSE
	openaiFallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits.Add(1)
		fbAuth = r.Header.Get("Authorization")
		fbAnthropicKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-fb","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"Recovered via OpenAI!"},"finish_reason":null}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-fb","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-fb","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":310,"completion_tokens":14,"total_tokens":324}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer openaiFallback.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:   "default",
				APIKey: "sk-ROLE2-COMPILER-ISOLATED",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "claude-ha-cross",
						Name:         "Claude Cross-Proto HA",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Primary: UpstreamRouteTarget{
							URL: anthropicPrimary.URL,
						},
						Fallbacks: []UpstreamRouteTarget{
							{
								URL:            openaiFallback.URL + "/v1",
								APIKey:         "sk-fb-openai-isolated",
								ModelRewrite:   "gpt-4o",
								TargetProtocol: "openai",
							},
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"Hello HA"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-primary-anthropic-secret")
	rec := httptest.NewRecorder()
	anthropicProxyHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after heterogeneous failover, got %d body=%s", rec.Code, rec.Body.String())
	}
	if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
		t.Fatalf("expected 1 primary + 1 fallback hit, got primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
	}
	if rec.Header().Get("X-Babel-Upstream-Failovers") != "1" {
		t.Fatalf("expected X-Babel-Upstream-Failovers=1, got %q", rec.Header().Get("X-Babel-Upstream-Failovers"))
	}
	if rec.Header().Get("X-Babel-Translated-Protocol") != "anthropic->openai" {
		t.Fatalf("expected X-Babel-Translated-Protocol=anthropic->openai, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
	}
	// Primary Anthropic key and Role-2 compiler key must NEVER leak to OpenAI fallback!
	if fbAuth != "Bearer sk-fb-openai-isolated" || fbAnthropicKey != "" {
		t.Fatalf("credential leak on failover: Authorization=%q x-api-key=%q", fbAuth, fbAnthropicKey)
	}
	sse := rec.Body.String()
	if !strings.Contains(sse, "event: message_start\n") || !strings.Contains(sse, `"text":"Recovered via OpenAI!"`) || !strings.Contains(sse, "event: message_stop\n") {
		t.Fatalf("expected valid Anthropic SSE after failover, got:\n%s", sse)
	}
}

func TestProxyTranslateStrict400RejectsUnsupportedFeaturesAndSameProtoPassesThrough(t *testing.T) {
	isolateProxyState(t)

	var translatedHits, sameProtoHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			translatedHits.Add(1)
		} else {
			sameProtoHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_same","type":"message","role":"assistant","model":"claude-same","content":[{"type":"text","text":"PDF accepted same-proto"}],"stop_reason":"end_turn","usage":{"input_tokens":50,"output_tokens":5}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:   "default",
				APIKey: "sk-ROLE2-COMPILER-SECRET",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "anth-cross",
						Name:         "Anthropic Cross",
						Protocol:     "anthropic",
						ModelPattern: "claude-cross*",
						Primary: UpstreamRouteTarget{
							URL:            upstream.URL + "/v1",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
					{
						ID:           "anth-same",
						Name:         "Anthropic Same",
						Protocol:     "anthropic",
						ModelPattern: "claude-same*",
						Primary: UpstreamRouteTarget{
							URL:            upstream.URL,
							TargetProtocol: "", // zero-overhead same-protocol!
						},
						Enabled: true,
					},
					{
						ID:           "gem-cross",
						Name:         "Gemini Cross",
						Protocol:     "gemini",
						ModelPattern: "gemini-cross*",
						Primary: UpstreamRouteTarget{
							URL:            upstream.URL + "/v1",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
					{
						ID:           "resp-cross",
						Name:         "Responses Cross",
						Protocol:     "responses",
						ModelPattern: "o3-cross*",
						Primary: UpstreamRouteTarget{
							URL:            upstream.URL,
							TargetProtocol: "anthropic",
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Anthropic PDF document on cross-protocol route -> HTTP 400, upstream NEVER called!
	pdfBody := `{"model":"claude-cross-1","max_tokens":100,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(pdfBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "sk-client")
	rec1 := httptest.NewRecorder()
	anthropicProxyHandler(rec1, req1)
	if rec1.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for Anthropic PDF cross-protocol, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	if !strings.Contains(rec1.Body.String(), "document") {
		t.Fatalf("expected clear error mentioning document, got %s", rec1.Body.String())
	}

	// 2. Gemini thoughtSignature on cross-protocol route -> HTTP 400!
	sigBody := `{"contents":[{"role":"model","parts":[{"text":"signed","thoughtSignature":"Cg1zaWduYXR1cmU="}]}]}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-cross-1:generateContent", strings.NewReader(sigBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-goog-api-key", "AIza-client")
	rec2 := httptest.NewRecorder()
	geminiRouteHandler(rec2, req2)
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), "thoughtSignature") {
		t.Fatalf("expected HTTP 400 mentioning thoughtSignature, got %d body=%s", rec2.Code, rec2.Body.String())
	}

	// 3. OpenAI Responses reasoning.encrypted_content on cross-protocol route -> HTTP 400!
	encBody := `{"model":"o3-cross-1","input":[{"type":"reasoning","id":"rs_1","encrypted_content":"OPAQUE_ENC"}]}`
	req3 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(encBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer sk-client")
	rec3 := httptest.NewRecorder()
	openAIResponsesProxyHandler(rec3, req3)
	if rec3.Code != http.StatusBadRequest || !strings.Contains(rec3.Body.String(), "reasoning.encrypted_content") {
		t.Fatalf("expected HTTP 400 mentioning reasoning.encrypted_content, got %d body=%s", rec3.Code, rec3.Body.String())
	}

	if translatedHits.Load() != 0 {
		t.Fatalf("expected 0 translated upstream calls for rejected features, got %d", translatedHits.Load())
	}

	// 4. Same-protocol route (target_protocol: "") passes PDF through with ZERO translation overhead and NO X-Babel-Translated-Protocol header!
	samePDFBody := `{"model":"claude-same-1","max_tokens":100,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`
	req4 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(samePDFBody))
	req4.Header.Set("Content-Type", "application/json")
	req4.Header.Set("x-api-key", "sk-client")
	rec4 := httptest.NewRecorder()
	anthropicProxyHandler(rec4, req4)
	if rec4.Code != http.StatusOK || sameProtoHits.Load() != 1 {
		t.Fatalf("expected same-protocol PDF passthrough HTTP 200, got %d hits=%d body=%s", rec4.Code, sameProtoHits.Load(), rec4.Body.String())
	}
	if hdr := rec4.Header().Get("X-Babel-Translated-Protocol"); hdr != "" {
		t.Fatalf("expected empty X-Babel-Translated-Protocol on same-protocol route, got %q", hdr)
	}
}

func TestCLIRouteTargetProtocolAndAPIRoutesTest(t *testing.T) {
	isolateProxyState(t)

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// Reject invalid --target-protocol
	code, _, errOut := run(
		"route", "add",
		"--name", "Bad Target",
		"--protocol", "anthropic",
		"--target-protocol", "responses",
		"--model", "claude-*",
		"--url", "https://api.openai.com/v1",
	)
	if code == 0 || !strings.Contains(errOut, "target_protocol") {
		t.Fatalf("expected invalid --target-protocol rejection, code=%d err=%s", code, errOut)
	}

	// Add valid cross-protocol route via CLI
	code, out, errOut := run(
		"route", "add",
		"--name", "Claude->OpenAI",
		"--protocol", "anthropic",
		"--target-protocol", "openai",
		"--model", "claude-*",
		"--model-rewrite", "gpt-4o",
		"--url", "https://api.openai.com/v1",
		"--json",
	)
	if code != 0 {
		t.Fatalf("route add --target-protocol failed: code=%d out=%s err=%s", code, out, errOut)
	}
	var addResp struct {
		Status string            `json:"status"`
		Route  SafeUpstreamRoute `json:"route"`
	}
	if err := json.Unmarshal([]byte(out), &addResp); err != nil {
		t.Fatalf("decode add JSON: %v", err)
	}
	if addResp.Route.Primary.TargetProtocol != "openai" {
		t.Fatalf("expected target_protocol=openai, got %+v", addResp.Route.Primary)
	}

	// Verify `babel route test --json` surfaces target_protocol
	code, out, errOut = run("route", "test", "--protocol", "anthropic", "--model", "claude-sonnet-4", "--json")
	if code != 0 {
		t.Fatalf("route test failed: code=%d err=%s", code, errOut)
	}
	var testResp RouteTestResponse
	if err := json.Unmarshal([]byte(out), &testResp); err != nil {
		t.Fatalf("decode route test JSON: %v", err)
	}
	if !testResp.Matched || len(testResp.Candidates) != 1 || testResp.Candidates[0].TargetProtocol != "openai" {
		t.Fatalf("unexpected route test response: %+v", testResp)
	}

	// Verify human-readable list & test display [target=openai]
	code, listText, _ := run("route", "list")
	if code != 0 || !strings.Contains(listText, "[target=openai]") {
		t.Fatalf("expected [target=openai] in route list: code=%d out=%s", code, listText)
	}
	code, testText, _ := run("route", "test", "--protocol", "anthropic", "--model", "claude-sonnet-4")
	if code != 0 || !strings.Contains(testText, "[target=openai]") {
		t.Fatalf("expected [target=openai] in route test: code=%d out=%s", code, testText)
	}

	// Verify POST /api/routes/test validates draft upstream_routes with target_protocol
	apiReq := httptest.NewRequest(http.MethodPost, "/api/routes/test", strings.NewReader(`{
		"protocol": "anthropic",
		"model": "claude-3-7-sonnet",
		"upstream_routes": [{
			"id": "draft-gem",
			"name": "Draft Gemini",
			"protocol": "anthropic",
			"model_pattern": "claude-*",
			"primary": {
				"url": "https://generativelanguage.googleapis.com",
				"target_protocol": "gemini",
				"model_rewrite": "gemini-2.5-pro"
			},
			"enabled": true
		}]
	}`))
	apiRec := httptest.NewRecorder()
	handleAPIRoutesTest(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("POST /api/routes/test failed: %d %s", apiRec.Code, apiRec.Body.String())
	}
	var apiResp RouteTestResponse
	if err := json.Unmarshal(apiRec.Body.Bytes(), &apiResp); err != nil {
		t.Fatalf("decode /api/routes/test response: %v", err)
	}
	if !apiResp.Matched || len(apiResp.Candidates) != 1 || apiResp.Candidates[0].TargetProtocol != "gemini" {
		t.Fatalf("unexpected /api/routes/test result: %+v", apiResp)
	}
}

func TestProxyTranslateResponsesToOpenAIAndGeminiAndUpstreamErrorTranslation(t *testing.T) {
	isolateProxyState(t)

	var gotOAAuth string
	openaiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOAAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "trigger-429") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"OpenAI rate limit reached","type":"rate_limit_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-r1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"OpenAI Chat answered Responses"}}],"usage":{"prompt_tokens":210,"completion_tokens":18,"total_tokens":228}}`)
	}))
	defer openaiUpstream.Close()

	geminiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Gemini answered Responses"}]}}],"usageMetadata":{"promptTokenCount":140,"candidatesTokenCount":12,"totalTokenCount":152}}`)
	}))
	defer geminiUpstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:   "default",
				APIKey: "sk-ROLE2-COMPILER-NEVER-BORROW",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "resp-to-oa",
						Name:         "Responses to OpenAI",
						Protocol:     "responses",
						ModelPattern: "codex-oa*",
						Primary: UpstreamRouteTarget{
							URL:            openaiUpstream.URL + "/v1",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
					{
						ID:           "resp-to-gem",
						Name:         "Responses to Gemini",
						Protocol:     "responses",
						ModelPattern: "codex-gem*",
						Primary: UpstreamRouteTarget{
							URL:            geminiUpstream.URL,
							ModelRewrite:   "gemini-2.5-flash",
							TargetProtocol: "gemini",
						},
						Enabled: true,
					},
					{
						ID:           "anth-to-oa-err",
						Name:         "Anthropic to OpenAI Error",
						Protocol:     "anthropic",
						ModelPattern: "claude-err*",
						Primary: UpstreamRouteTarget{
							URL:            openaiUpstream.URL + "/v1",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Responses -> OpenAI Chat (client passthrough auth; Role-2 compiler key NEVER borrowed!)
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"codex-oa-1","input":"Say hi"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client-codex-key")
		rec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Responses->OpenAI failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "responses->openai" {
			t.Fatalf("expected responses->openai header, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if gotOAAuth != "Bearer sk-client-codex-key" {
			t.Fatalf("expected client passthrough auth on OpenAI upstream, got %q", gotOAAuth)
		}
		if !strings.Contains(rec.Body.String(), `"OpenAI Chat answered Responses"`) || !strings.Contains(rec.Body.String(), `"input_tokens":210`) {
			t.Fatalf("unexpected Responses JSON from OpenAI: %s", rec.Body.String())
		}
	}

	// 2. Responses -> Gemini
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"codex-gem-1","input":"Say hi"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer AIza-codex-gem")
		rec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Responses->Gemini failed: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "responses->gemini" {
			t.Fatalf("expected responses->gemini header, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		if !strings.Contains(rec.Body.String(), `"Gemini answered Responses"`) || !strings.Contains(rec.Body.String(), `"input_tokens":140`) {
			t.Fatalf("unexpected Responses JSON from Gemini: %s", rec.Body.String())
		}
	}

	// 3. Upstream OpenAI 429 translated cleanly into Anthropic error envelope!
	{
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-err-1","max_tokens":64,"messages":[{"role":"user","content":"trigger-429"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "sk-client-anth-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected HTTP 429, got %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Translated-Protocol") != "anthropic->openai" {
			t.Fatalf("expected anthropic->openai on translated error, got %q", rec.Header().Get("X-Babel-Translated-Protocol"))
		}
		var anthErr map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &anthErr); err != nil {
			t.Fatalf("expected valid Anthropic error JSON, got %q: %v", rec.Body.String(), err)
		}
		if anthErr["type"] != "error" || !strings.Contains(rec.Body.String(), "OpenAI rate limit reached") {
			t.Fatalf("unexpected translated Anthropic error envelope: %s", rec.Body.String())
		}
	}
}

func TestProxyTranslateStreamingDeflateZlibAndRaw(t *testing.T) {
	// 1. Prove decompressReaderForTranslation streams deflate chunks incrementally
	//    BEFORE upstream EOF (zero io.ReadAll buffering) for BOTH zlib and raw deflate.
	for _, tc := range []struct {
		name string
		raw  bool
	}{
		{name: "zlib_wrapped_deflate", raw: false},
		{name: "raw_rfc1951_deflate", raw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pr.Close()

			chunk1 := "data: {\"chunk\":1}\n\n"
			chunk2 := "data: {\"chunk\":2}\n\n"
			allowChunk2 := make(chan struct{})
			writeErrCh := make(chan error, 1)

			go func() {
				defer pw.Close()
				if tc.raw {
					fw, err := flate.NewWriter(pw, flate.DefaultCompression)
					if err != nil {
						writeErrCh <- err
						return
					}
					if _, err := io.WriteString(fw, chunk1); err != nil {
						writeErrCh <- err
						return
					}
					if err := fw.Flush(); err != nil {
						writeErrCh <- err
						return
					}
					<-allowChunk2
					if _, err := io.WriteString(fw, chunk2); err != nil {
						writeErrCh <- err
						return
					}
					writeErrCh <- fw.Close()
					return
				}
				zw := zlib.NewWriter(pw)
				if _, err := io.WriteString(zw, chunk1); err != nil {
					writeErrCh <- err
					return
				}
				if err := zw.Flush(); err != nil {
					writeErrCh <- err
					return
				}
				<-allowChunk2
				if _, err := io.WriteString(zw, chunk2); err != nil {
					writeErrCh <- err
					return
				}
				writeErrCh <- zw.Close()
			}()

			reader, closer, err := decompressReaderForTranslation(pr, "deflate")
			if err != nil {
				close(allowChunk2)
				t.Fatalf("decompressReaderForTranslation failed: %v", err)
			}
			defer closer()

			// Read chunk1 BEFORE allowChunk2 is closed — this would deadlock if deflate used io.ReadAll!
			gotCh := make(chan string, 1)
			readErrCh := make(chan error, 1)
			go func() {
				buf := make([]byte, len(chunk1))
				_, rErr := io.ReadFull(reader, buf)
				if rErr != nil {
					readErrCh <- rErr
					return
				}
				gotCh <- string(buf)
			}()

			select {
			case got := <-gotCh:
				if got != chunk1 {
					close(allowChunk2)
					t.Fatalf("expected chunk1=%q, got %q", chunk1, got)
				}
			case rErr := <-readErrCh:
				close(allowChunk2)
				t.Fatalf("read chunk1 failed: %v", rErr)
			case <-time.After(2 * time.Second):
				close(allowChunk2)
				t.Fatalf("timed out waiting for streaming deflate chunk1 before EOF (buffering detected!)")
			}

			close(allowChunk2)
			rest, err := io.ReadAll(reader)
			if err != nil {
				t.Fatalf("read chunk2 failed: %v", err)
			}
			if string(rest) != chunk2 {
				t.Fatalf("expected chunk2=%q, got %q", chunk2, string(rest))
			}
			if wErr := <-writeErrCh; wErr != nil {
				t.Fatalf("writer error: %v", wErr)
			}
		})
	}

	// 2. End-to-end deflated OpenAI SSE -> Anthropic SSE through anthropicProxyHandler.
	isolateProxyState(t)
	ssePayload := strings.Join([]string{
		`data: {"id":"chatcmpl-def","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"Deflated OK"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-def","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`data: {"id":"chatcmpl-def","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"

	deflateUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Content-Encoding", "deflate")
		w.WriteHeader(http.StatusOK)
		zw := zlib.NewWriter(w)
		_, _ = io.WriteString(zw, ssePayload)
		_ = zw.Close()
	}))
	defer deflateUpstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{{
					ID:           "anth-deflate",
					Name:         "Anthropic Deflate",
					Protocol:     "anthropic",
					ModelPattern: "claude-def*",
					Primary: UpstreamRouteTarget{
						URL:            deflateUpstream.URL + "/v1",
						ModelRewrite:   "gpt-4o",
						TargetProtocol: "openai",
					},
					Enabled: true,
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-def-1","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-client")
	rec := httptest.NewRecorder()
	anthropicProxyHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"text":"Deflated OK"`) || !strings.Contains(rec.Body.String(), "event: message_stop") {
		t.Fatalf("unexpected deflated SSE output:\n%s", rec.Body.String())
	}
}

func TestProxyTranslateTruncatedUpstreamSSEAbortsWithoutCompletion(t *testing.T) {
	isolateProxyState(t)

	// Truncated OpenAI SSE (no finish_reason, no [DONE])
	truncOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-trunc","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"halfway edit"},"finish_reason":null}]}`+"\n\n")
	}))
	defer truncOpenAI.Close()

	// Truncated Anthropic SSE (no message_stop)
	truncAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_t\",\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
	}))
	defer truncAnthropic.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "anth-trunc-oa",
						Name:         "Anthropic Truncated OpenAI",
						Protocol:     "anthropic",
						ModelPattern: "claude-trunc*",
						Primary: UpstreamRouteTarget{
							URL:            truncOpenAI.URL + "/v1",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
					{
						ID:           "oa-trunc-anth",
						Name:         "OpenAI Truncated Anthropic",
						Protocol:     "openai",
						ModelPattern: "gpt-trunc*",
						Primary: UpstreamRouteTarget{
							URL:            truncAnthropic.URL,
							ModelRewrite:   "claude-sonnet-4",
							TargetProtocol: "anthropic",
						},
						Enabled: true,
					},
					{
						ID:           "resp-trunc-oa",
						Name:         "Responses Truncated OpenAI",
						Protocol:     "responses",
						ModelPattern: "codex-trunc*",
						Primary: UpstreamRouteTarget{
							URL:            truncOpenAI.URL + "/v1",
							ModelRewrite:   "gpt-4o",
							TargetProtocol: "openai",
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	assertAbortedWithout := func(name string, run func(w http.ResponseWriter), forbidden []string, wantPartial string) {
		t.Helper()
		rec := httptest.NewRecorder()
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			run(rec)
		}()
		if panicked != http.ErrAbortHandler {
			t.Fatalf("%s: expected panic(http.ErrAbortHandler) on truncated SSE, got %v (body=%s)", name, panicked, rec.Body.String())
		}
		body := rec.Body.String()
		if wantPartial != "" && !strings.Contains(body, wantPartial) {
			t.Fatalf("%s: expected partial content %q before abort, got %s", name, wantPartial, body)
		}
		for _, bad := range forbidden {
			if strings.Contains(body, bad) {
				t.Fatalf("%s: truncated SSE must NEVER emit %q, got:\n%s", name, bad, body)
			}
		}
	}

	// 1. Anthropic client <- truncated OpenAI SSE: zero message_stop / message_delta!
	assertAbortedWithout("anthropic<-openai", func(w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-trunc-1","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"edit"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "sk-client")
		anthropicProxyHandler(w, req)
	}, []string{"message_stop", "message_delta", "[DONE]", "response.completed"}, "halfway edit")

	// 2. OpenAI client <- truncated Anthropic SSE: zero [DONE] / finish_reason!
	assertAbortedWithout("openai<-anthropic", func(w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-trunc-1","stream":true,"messages":[{"role":"user","content":"edit"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		openAIProxyHandler(w, req)
	}, []string{"[DONE]", `"finish_reason":"stop"`, "message_stop", "response.completed"}, "partial")

	// 3. Responses client <- truncated OpenAI SSE: zero response.completed!
	assertAbortedWithout("responses<-openai", func(w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"codex-trunc-1","stream":true,"input":"edit"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		openAIResponsesProxyHandler(w, req)
	}, []string{"response.completed", "[DONE]", "message_stop"}, "halfway edit")
}

func TestProxyTranslateGeminiPromptFeedbackBlockReasonSSE(t *testing.T) {
	isolateProxyState(t)

	gemSafety := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":25,"totalTokenCount":25}}`+"\n\n")
	}))
	defer gemSafety.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{{
					ID:           "anth-to-gem-safety",
					Name:         "Anthropic to Gemini Safety",
					Protocol:     "anthropic",
					ModelPattern: "claude-safe*",
					Primary: UpstreamRouteTarget{
						URL:            gemSafety.URL,
						ModelRewrite:   "gemini-2.5-pro",
						TargetProtocol: "gemini",
					},
					Enabled: true,
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-safe-1","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"blocked"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "AIza-client")
	rec := httptest.NewRecorder()
	anthropicProxyHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for Gemini safety-blocked SSE, got %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"stop_reason":"refusal"`) || !strings.Contains(body, "event: message_stop") {
		t.Fatalf("expected refusal + message_stop for Gemini promptFeedback.blockReason, got:\n%s", body)
	}
}

func TestProxyTranslateStripsForeignMetadataHeaders(t *testing.T) {
	src := http.Header{}
	src.Set("Authorization", "Bearer sk-openai-client")
	src.Set("OpenAI-Organization", "org-secret-123")
	src.Set("OpenAI-Project", "proj-secret-456")
	src.Set("OpenAI-Beta", "assistants=v2")
	src.Set("X-Goog-User-Project", "gcp-proj-789")
	src.Set("X-Goog-Api-Client", "gl-go/1.23")
	src.Set("Anthropic-Beta", "prompt-caching-2024-07-31")
	src.Set("X-Custom-Trace", "keep-me")

	inReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	inReq.Header = src.Clone()

	dst := http.Header{}
	if err := prepareCrossProtocolRequestHeaders(dst, src, inReq, "openai", "anthropic", "sk-ant-route"); err != nil {
		t.Fatalf("prepareCrossProtocolRequestHeaders failed: %v", err)
	}
	for _, stripped := range []string{
		"OpenAI-Organization",
		"OpenAI-Project",
		"OpenAI-Beta",
		"X-Goog-User-Project",
		"X-Goog-Api-Client",
		"Anthropic-Beta",
		"Authorization",
	} {
		if got := dst.Get(stripped); got != "" {
			t.Errorf("expected foreign metadata/auth header %q stripped, got %q", stripped, got)
		}
	}
	if dst.Get("x-api-key") != "sk-ant-route" || dst.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("expected target Anthropic headers set, got %v", dst)
	}
}

func TestProxyTranslateGeminiURLNoDoubleEncodingAndModelValidation(t *testing.T) {
	// 1. normalizeGeminiModelRewrite must reject backslash and percent-encoding injection
	for _, bad := range []string{
		"gemini%2f..%2fadmin",
		`gemini\..\admin`,
		"models/gemini%20bad",
		`models/gemini\bad`,
		"gemini..evil",
	} {
		if _, err := normalizeGeminiModelRewrite(bad); err == nil {
			t.Fatalf("expected normalizeGeminiModelRewrite(%q) to fail", bad)
		}
	}

	// 2. buildTranslatedCandidateURL must NOT double-encode path characters via url.PathEscape + u.Path
	cand := resolvedUpstreamCandidate{
		URL:            "https://generativelanguage.googleapis.com",
		ModelRewrite:   "gemini-2.5[preview]",
		TargetProtocol: "gemini",
	}
	gotURL, err := buildTranslatedCandidateURL(nil, "gemini", "", false, cand)
	if err != nil {
		t.Fatalf("buildTranslatedCandidateURL failed: %v", err)
	}
	if strings.Contains(gotURL, "%25") {
		t.Fatalf("detected double percent-encoding in Gemini URL: %q", gotURL)
	}
	if gotURL != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5%5Bpreview%5D:generateContent" {
		t.Fatalf("unexpected Gemini URL: %q", gotURL)
	}

	// 3. Standard streaming Gemini model URL
	candStream := resolvedUpstreamCandidate{
		URL:            "https://generativelanguage.googleapis.com",
		ModelRewrite:   "gemini-2.5-pro",
		TargetProtocol: "gemini",
	}
	gotStreamURL, err := buildTranslatedCandidateURL(nil, "gemini", "", true, candStream)
	if err != nil {
		t.Fatalf("buildTranslatedCandidateURL stream failed: %v", err)
	}
	if gotStreamURL != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" {
		t.Fatalf("unexpected Gemini streaming URL: %q", gotStreamURL)
	}
}

func TestProxyTranslateMultiCandidateUnsupportedFeaturePreservesHTTP400(t *testing.T) {
	isolateProxyState(t)

	var upstreamHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{{
					ID:           "multi-cross-400",
					Name:         "Multi Cross 400",
					Protocol:     "anthropic",
					ModelPattern: "claude-multi*",
					Primary: UpstreamRouteTarget{
						URL:            up.URL + "/v1",
						ModelRewrite:   "gpt-4o",
						TargetProtocol: "openai",
					},
					Fallbacks: []UpstreamRouteTarget{{
						URL:            up.URL,
						ModelRewrite:   "gemini-2.5-pro",
						TargetProtocol: "gemini",
					}},
					Enabled: true,
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Multi-candidate route where ALL candidates fail with *UnsupportedFeatureError -> HTTP 400 (NOT 502)
	pdfBody := `{"model":"claude-multi-1","max_tokens":64,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(pdfBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-client")
	rec := httptest.NewRecorder()
	anthropicProxyHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 for multi-candidate UnsupportedFeatureError, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "document") {
		t.Fatalf("expected document error message, got %s", rec.Body.String())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits, got %d", upstreamHits.Load())
	}

	// 2. Multi-candidate executeStructuredCandidates where all candidates fail translation validation -> HTTP 400 (NOT 502)
	cands := []resolvedUpstreamCandidate{
		{URL: up.URL, TargetProtocol: "gemini", Role: "primary"},
		{URL: up.URL, TargetProtocol: "gemini", Role: "fallback"},
	}
	rawReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	_, _, _, _, err, status := executeStructuredCandidates(
		rawReq,
		anthropicProxyAdapter,
		"anthropic",
		"",
		cands,
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`), // no model & no model_rewrite -> Gemini URL validation error
		nil,
		false,
	)
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 when all multi-candidates fail translation validation, got status=%d err=%v", status, err)
	}
}
