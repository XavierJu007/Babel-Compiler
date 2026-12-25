package protocol

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTranslateRequestAnthropicToOpenAIAndGemini(t *testing.T) {
	anthReq := `{
		"model": "claude-sonnet-4-20250514",
		"max_tokens": 2048,
		"temperature": 0.2,
		"top_p": 0.9,
		"stop_sequences": ["DONE"],
		"stream": true,
		"thinking": {"type": "enabled", "budget_tokens": 1024},
		"system": [{"type": "text", "text": "You are a coding assistant."}],
		"tools": [{
			"name": "read_file",
			"description": "Read a file from disk",
			"input_schema": {
				"$schema": "https://json-schema.org/draft/2020-12/schema",
				"type": "object",
				"properties": {
					"path": {"type": "string", "description": "File path"}
				},
				"required": ["path"],
				"additionalProperties": false
			}
		}],
		"tool_choice": {"type": "tool", "name": "read_file"},
		"messages": [
			{"role": "user", "content": [
				{"type": "text", "text": "Inspect main.go"},
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}
			]},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "Let me read main.go first.", "signature": "sig_ignored_cross_proto"},
				{"type": "text", "text": "Reading main.go"},
				{"type": "tool_use", "id": "toolu_01", "name": "read_file", "input": {"path": "main.go"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_01", "content": "package main\nfunc main() {}"},
				{"type": "text", "text": "Now explain it."}
			]}
		]
	}`

	// 1. Anthropic -> OpenAI Chat
	oaBytes, canon, err := TranslateRequest(KindAnthropic, KindOpenAI, []byte(anthReq), TranslateRequestOptions{
		ModelOverride: "gpt-4o",
	})
	if err != nil {
		t.Fatalf("Anthropic->OpenAI TranslateRequest failed: %v", err)
	}
	if canon.Model != "gpt-4o" || !canon.Stream {
		t.Fatalf("unexpected canonical request: model=%q stream=%v", canon.Model, canon.Stream)
	}
	var oa map[string]any
	if err := json.Unmarshal(oaBytes, &oa); err != nil {
		t.Fatalf("unmarshal OpenAI request: %v", err)
	}
	if oa["model"] != "gpt-4o" || oa["stream"] != true {
		t.Fatalf("unexpected model/stream: %#v", oa)
	}
	streamOpts, _ := oa["stream_options"].(map[string]any)
	if streamOpts == nil || streamOpts["include_usage"] != true {
		t.Fatalf("expected stream_options.include_usage=true, got %#v", oa["stream_options"])
	}
	msgs, _ := oa["messages"].([]any)
	// Expected messages: system, user (with image), assistant (with reasoning_content+tool_calls), tool (toolu_01), user ("Now explain it.")
	if len(msgs) != 5 {
		t.Fatalf("expected 5 OpenAI messages, got %d: %s", len(msgs), string(oaBytes))
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("expected system first, got %#v", msgs[0])
	}
	asst := msgs[2].(map[string]any)
	if asst["reasoning_content"] != "Let me read main.go first." {
		t.Fatalf("expected reasoning_content preserved, got %#v", asst)
	}
	tcs, _ := asst["tool_calls"].([]any)
	if len(tcs) != 1 || tcs[0].(map[string]any)["id"] != "toolu_01" {
		t.Fatalf("unexpected tool_calls: %#v", asst["tool_calls"])
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "toolu_01" {
		t.Fatalf("unexpected tool message: %#v", toolMsg)
	}
	if msgs[4].(map[string]any)["role"] != "user" || msgs[4].(map[string]any)["content"] != "Now explain it." {
		t.Fatalf("expected split user follow-up message, got %#v", msgs[4])
	}
	tcObj, _ := oa["tool_choice"].(map[string]any)
	if tcObj == nil || tcObj["type"] != "function" {
		t.Fatalf("expected function tool_choice, got %#v", oa["tool_choice"])
	}

	// 2. Anthropic -> Gemini
	gemBytes, _, err := TranslateRequest(KindAnthropic, KindGemini, []byte(anthReq), TranslateRequestOptions{
		ModelOverride: "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("Anthropic->Gemini TranslateRequest failed: %v", err)
	}
	var gem map[string]any
	if err := json.Unmarshal(gemBytes, &gem); err != nil {
		t.Fatalf("unmarshal Gemini request: %v", err)
	}
	if gem["systemInstruction"] == nil {
		t.Fatalf("expected systemInstruction in Gemini request")
	}
	genCfg, _ := gem["generationConfig"].(map[string]any)
	if genCfg["maxOutputTokens"].(float64) != 2048 {
		t.Fatalf("unexpected generationConfig: %#v", genCfg)
	}
	if tc := genCfg["thinkingConfig"].(map[string]any); tc["thinkingBudget"].(float64) != 1024 {
		t.Fatalf("unexpected thinkingConfig: %#v", tc)
	}
	// Verify $schema and additionalProperties were stripped for Gemini validator.
	gemTools := gem["tools"].([]any)
	decls := gemTools[0].(map[string]any)["functionDeclarations"].([]any)
	params := decls[0].(map[string]any)["parameters"].(map[string]any)
	if _, hasSchema := params["$schema"]; hasSchema {
		t.Fatalf("expected $schema stripped for Gemini: %#v", params)
	}
	if _, hasAdd := params["additionalProperties"]; hasAdd {
		t.Fatalf("expected additionalProperties stripped for Gemini: %#v", params)
	}
	// Verify tool_result resolved functionResponse.name == "read_file"!
	gemContents := gem["contents"].([]any)
	lastParts := gemContents[2].(map[string]any)["parts"].([]any)
	fnResp := lastParts[0].(map[string]any)["functionResponse"].(map[string]any)
	if fnResp["name"] != "read_file" {
		t.Fatalf("expected functionResponse.name='read_file', got %#v", fnResp)
	}
}

func TestTranslateRequestOpenAIToAnthropicMergesParallelToolResults(t *testing.T) {
	oaReq := `{
		"model": "gpt-4o",
		"stream": false,
		"tool_choice": "required",
		"tools": [{
			"type": "function",
			"function": {
				"name": "search",
				"description": "Search code",
				"parameters": {"type": "object", "properties": {"q": {"type": "string"}}, "required": ["q"]}
			}
		}],
		"messages": [
			{"role": "developer", "content": "Be concise."},
			{"role": "user", "content": "Find foo and bar"},
			{"role": "assistant", "reasoning_content": "Calling two searches.", "content": null, "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "search", "arguments": "{\"q\":\"foo\"}"}},
				{"id": "call_2", "type": "function", "function": {"name": "search", "arguments": "{\"q\":\"bar\"}"}}
			]},
			{"role": "tool", "tool_call_id": "call_1", "content": "foo.go:1"},
			{"role": "tool", "tool_call_id": "call_2", "content": "bar.go:2"}
		]
	}`

	anthBytes, _, err := TranslateRequest(KindOpenAI, KindAnthropic, []byte(oaReq), TranslateRequestOptions{
		ModelOverride: "claude-sonnet-4-20250514",
	})
	if err != nil {
		t.Fatalf("OpenAI->Anthropic failed: %v", err)
	}
	var anth map[string]any
	if err := json.Unmarshal(anthBytes, &anth); err != nil {
		t.Fatalf("unmarshal Anthropic: %v", err)
	}
	if anth["system"] != "Be concise." {
		t.Fatalf("expected developer role mapped to system, got %#v", anth["system"])
	}
	if anth["max_tokens"].(float64) <= 0 {
		t.Fatalf("expected default max_tokens populated for Anthropic, got %#v", anth["max_tokens"])
	}
	if anth["tool_choice"].(map[string]any)["type"] != "any" {
		t.Fatalf("expected required -> any tool_choice, got %#v", anth["tool_choice"])
	}
	msgs := anth["messages"].([]any)
	// Must strictly alternate: user -> assistant -> user (with BOTH tool_results merged!)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 alternating Anthropic messages, got %d: %s", len(msgs), string(anthBytes))
	}
	toolTurn := msgs[2].(map[string]any)
	if toolTurn["role"] != "user" {
		t.Fatalf("expected merged tool_result turn role=user, got %#v", toolTurn["role"])
	}
	blocks := toolTurn["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("expected 2 merged tool_result blocks, got %d", len(blocks))
	}
}

func TestTranslateRequestGeminiAndResponsesFullMesh(t *testing.T) {
	gemReq := `{
		"systemInstruction": {"parts": [{"text": "System prompt"}]},
		"tools": [{"functionDeclarations": [{
			"name": "calc",
			"description": "Calculate",
			"parameters": {"type": "OBJECT", "properties": {"expr": {"type": "STRING"}}, "required": ["expr"]}
		}]}],
		"toolConfig": {"functionCallingConfig": {"mode": "ANY", "allowedFunctionNames": ["calc"]}},
		"generationConfig": {"temperature": 0.1, "maxOutputTokens": 512},
		"contents": [
			{"role": "user", "parts": [{"text": "What is 2+2?"}]},
			{"role": "model", "parts": [{"thought": true, "text": "Use calc"}, {"functionCall": {"name": "calc", "args": {"expr": "2+2"}}}]},
			{"role": "user", "parts": [{"functionResponse": {"name": "calc", "response": {"output": "4"}}}]}
		]
	}`

	oaBytes, canon, err := TranslateRequest(KindGemini, KindOpenAI, []byte(gemReq), TranslateRequestOptions{
		RequestPath: "/v1beta/models/gemini-2.5-flash:streamGenerateContent",
	})
	if err != nil {
		t.Fatalf("Gemini->OpenAI failed: %v", err)
	}
	if canon.Model != "gemini-2.5-flash" || !canon.Stream {
		t.Fatalf("expected model from path and stream=true, got model=%q stream=%v", canon.Model, canon.Stream)
	}
	var oa map[string]any
	if err := json.Unmarshal(oaBytes, &oa); err != nil {
		t.Fatalf("unmarshal OpenAI: %v", err)
	}
	// Verify uppercase schema type OBJECT/STRING normalized to lowercase object/string.
	params := oa["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if params["type"] != "object" || params["properties"].(map[string]any)["expr"].(map[string]any)["type"] != "string" {
		t.Fatalf("expected lowercase schema types, got %#v", params)
	}
	// Verify deterministic call ID paired between assistant functionCall and tool functionResponse!
	msgs := oa["messages"].([]any)
	asstCallID := msgs[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["id"].(string)
	toolCallID := msgs[3].(map[string]any)["tool_call_id"].(string)
	if asstCallID == "" || asstCallID != toolCallID {
		t.Fatalf("expected paired deterministic call IDs, got asst=%q tool=%q", asstCallID, toolCallID)
	}

	// OpenAI Responses -> Anthropic & Gemini
	respReq := `{
		"model": "gpt-5-codex",
		"instructions": "You are Codex.",
		"max_output_tokens": 1024,
		"stream": true,
		"tools": [{"type": "function", "name": "run_test", "description": "Run tests", "parameters": {"type": "object", "properties": {"pkg": {"type": "string"}}}}],
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Test ./pkg"}]},
			{"type": "reasoning", "summary": [{"type": "summary_text", "text": "Running tests"}]},
			{"type": "function_call", "call_id": "fc_call_1", "name": "run_test", "arguments": "{\"pkg\":\"./pkg\"}"},
			{"type": "function_call_output", "call_id": "fc_call_1", "output": "PASS"}
		]
	}`
	for _, dst := range []Kind{KindOpenAI, KindAnthropic, KindGemini} {
		outBytes, _, err := TranslateRequest(KindResponses, dst, []byte(respReq), TranslateRequestOptions{})
		if err != nil {
			t.Fatalf("Responses->%s failed: %v", dst, err)
		}
		if !json.Valid(outBytes) {
			t.Fatalf("Responses->%s produced invalid JSON: %s", dst, string(outBytes))
		}
		if !strings.Contains(string(outBytes), "run_test") || !strings.Contains(string(outBytes), "PASS") {
			t.Fatalf("Responses->%s lost tool call or output: %s", dst, string(outBytes))
		}
	}
}

func TestStrictFidelityUnsupportedFeaturesRejected(t *testing.T) {
	cases := []struct {
		name        string
		src         Kind
		dst         Kind
		body        string
		wantFeature string
	}{
		{
			name:        "Anthropic PDF document in message",
			src:         KindAnthropic,
			dst:         KindOpenAI,
			body:        `{"model":"claude-sonnet-4","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`,
			wantFeature: "document",
		},
		{
			name:        "Anthropic PDF document nested in tool_result",
			src:         KindAnthropic,
			dst:         KindGemini,
			body:        `{"model":"claude-sonnet-4","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}]}`,
			wantFeature: "document",
		},
		{
			name:        "Anthropic server_tool_use",
			src:         KindAnthropic,
			dst:         KindOpenAI,
			body:        `{"model":"claude-sonnet-4","messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"query":"go"}}]}]}`,
			wantFeature: "server_tool_use",
		},
		{
			name:        "Anthropic web_search_tool_result",
			src:         KindAnthropic,
			dst:         KindOpenAI,
			body:        `{"model":"claude-sonnet-4","messages":[{"role":"assistant","content":[{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[]}]}]}`,
			wantFeature: "web_search_tool_result",
		},
		{
			name:        "Anthropic computer_use tool",
			src:         KindAnthropic,
			dst:         KindOpenAI,
			body:        `{"model":"claude-sonnet-4","tools":[{"type":"computer_20250124","name":"computer","display_width_px":1024,"display_height_px":768}],"messages":[{"role":"user","content":"click"}]}`,
			wantFeature: "computer_use",
		},
		{
			name:        "Gemini thoughtSignature camelCase",
			src:         KindGemini,
			dst:         KindOpenAI,
			body:        `{"contents":[{"role":"model","parts":[{"text":"signed","thoughtSignature":"Cg1zaWc="}]}]}`,
			wantFeature: "thoughtSignature",
		},
		{
			name:        "Gemini thought_signature snake_case",
			src:         KindGemini,
			dst:         KindAnthropic,
			body:        `{"contents":[{"role":"model","parts":[{"text":"signed","thought_signature":"Cg1zaWc="}]}]}`,
			wantFeature: "thoughtSignature",
		},
		{
			name:        "Gemini executableCode",
			src:         KindGemini,
			dst:         KindOpenAI,
			body:        `{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}]}`,
			wantFeature: "executableCode",
		},
		{
			name:        "Gemini codeExecutionResult",
			src:         KindGemini,
			dst:         KindAnthropic,
			body:        `{"contents":[{"role":"model","parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1"}}]}]}`,
			wantFeature: "codeExecutionResult",
		},
		{
			name:        "Responses reasoning.encrypted_content",
			src:         KindResponses,
			dst:         KindAnthropic,
			body:        `{"model":"o3","input":[{"type":"reasoning","id":"rs_1","encrypted_content":"OPAQUE_ENC_BLOB"}]}`,
			wantFeature: "reasoning.encrypted_content",
		},
		{
			name:        "Responses local_shell_call",
			src:         KindResponses,
			dst:         KindOpenAI,
			body:        `{"model":"gpt-5-codex","input":[{"type":"local_shell_call","call_id":"c1","action":{"type":"exec","command":["ls"]}}]}`,
			wantFeature: "local_shell_call",
		},
		{
			name:        "Responses apply_patch_call",
			src:         KindResponses,
			dst:         KindAnthropic,
			body:        `{"model":"gpt-5-codex","input":[{"type":"apply_patch_call","call_id":"c2","operation":{}}]}`,
			wantFeature: "apply_patch_call",
		},
		{
			name:        "Responses computer_call",
			src:         KindResponses,
			dst:         KindGemini,
			body:        `{"model":"gpt-5","input":[{"type":"computer_call","call_id":"c3","action":{}}]}`,
			wantFeature: "computer_call",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := TranslateRequest(tc.src, tc.dst, []byte(tc.body), TranslateRequestOptions{})
			if err == nil {
				t.Fatalf("expected *UnsupportedFeatureError for %s, got nil", tc.wantFeature)
			}
			var ufErr *UnsupportedFeatureError
			if !errors.As(err, &ufErr) {
				t.Fatalf("expected *UnsupportedFeatureError, got %T: %v", err, err)
			}
			if ufErr.SourceProtocol != tc.src || ufErr.TargetProtocol != tc.dst || ufErr.Feature != tc.wantFeature {
				t.Fatalf("unexpected error fields: %+v (want src=%s dst=%s feature=%s)", ufErr, tc.src, tc.dst, tc.wantFeature)
			}
		})
	}
}

func TestTranslateNonStreamingResponseFullMesh(t *testing.T) {
	oaResp := `{
		"id": "chatcmpl-123",
		"object": "chat.completion",
		"model": "gpt-4o",
		"choices": [{
			"index": 0,
			"finish_reason": "tool_calls",
			"message": {
				"role": "assistant",
				"reasoning_content": "Need to inspect file.",
				"content": "Checking file now.",
				"tool_calls": [{
					"id": "call_abc",
					"type": "function",
					"function": {"name": "read_file", "arguments": "{\"path\":\"a.go\"}"}
				}]
			}
		}],
		"usage": {
			"prompt_tokens": 1000,
			"completion_tokens": 120,
			"total_tokens": 1120,
			"prompt_tokens_details": {"cached_tokens": 400}
		}
	}`

	// OpenAI -> Anthropic
	anthBytes, canon, err := TranslateResponse(KindOpenAI, KindAnthropic, []byte(oaResp), "claude-sonnet-4")
	if err != nil {
		t.Fatalf("OpenAI->Anthropic response failed: %v", err)
	}
	if canon.Usage.PromptTokens != 1000 || canon.Usage.CachedTokens != 400 || canon.Usage.CompletionTokens != 120 {
		t.Fatalf("unexpected canonical usage: %+v", canon.Usage)
	}
	// Verify Babel's own Anthropic usage extractor recovers exact PromptTokens=1000 and CachedTokens=400!
	reExtracted := ExtractAnthropicUsage(anthBytes)
	if reExtracted.PromptTokens != 1000 || reExtracted.CachedTokens != 400 {
		t.Fatalf("Anthropic usage roundtrip mismatch: %+v raw=%s", reExtracted, string(anthBytes))
	}
	var anth map[string]any
	if err := json.Unmarshal(anthBytes, &anth); err != nil {
		t.Fatalf("unmarshal Anthropic response: %v", err)
	}
	if anth["stop_reason"] != "tool_use" {
		t.Fatalf("expected stop_reason=tool_use, got %#v", anth["stop_reason"])
	}
	blocks := anth["content"].([]any)
	if len(blocks) != 3 || blocks[0].(map[string]any)["type"] != "thinking" || blocks[1].(map[string]any)["type"] != "text" || blocks[2].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("unexpected Anthropic content blocks: %#v", blocks)
	}

	// Gemini (no tool call ID, finishReason=STOP) -> Anthropic + OpenAI + Responses
	gemResp := `{
		"responseId": "gem_1",
		"modelVersion": "gemini-2.5-pro",
		"candidates": [{
			"index": 0,
			"finishReason": "STOP",
			"content": {
				"role": "model",
				"parts": [
					{"thought": true, "text": "Thinking in Gemini"},
					{"text": "Calling weather"},
					{"functionCall": {"name": "get_weather", "args": {"city": "Tokyo"}}}
				]
			}
		}],
		"usageMetadata": {
			"promptTokenCount": 500,
			"candidatesTokenCount": 80,
			"totalTokenCount": 580,
			"cachedContentTokenCount": 150
		}
	}`
	for _, dst := range []Kind{KindAnthropic, KindOpenAI, KindResponses} {
		outBytes, dec, err := TranslateResponse(KindGemini, dst, []byte(gemResp), "")
		if err != nil {
			t.Fatalf("Gemini->%s response failed: %v", dst, err)
		}
		if dec.StopReason != "tool_use" {
			t.Fatalf("expected Gemini functionCall finishReason STOP promoted to tool_use, got %q", dec.StopReason)
		}
		if dec.Usage.PromptTokens != 500 || dec.Usage.CachedTokens != 150 {
			t.Fatalf("unexpected Gemini usage: %+v", dec.Usage)
		}
		if !strings.Contains(string(outBytes), `"call_1"`) || !strings.Contains(string(outBytes), `"get_weather"`) {
			t.Fatalf("expected deterministic call_1 and get_weather in %s output: %s", dst, string(outBytes))
		}
		if dst == KindResponses {
			respU := ExtractResponsesUsage(outBytes)
			if respU.PromptTokens != 500 || respU.CachedTokens != 150 {
				t.Fatalf("Responses usage extraction mismatch: %+v raw=%s", respU, string(outBytes))
			}
		}
	}

	// Anthropic -> Gemini & OpenAI
	gemOut, _, err := TranslateResponse(KindAnthropic, KindGemini, anthBytes, "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("Anthropic->Gemini response failed: %v", err)
	}
	gemU := ExtractGeminiUsage(gemOut)
	if gemU.PromptTokens != 1000 || gemU.CachedTokens != 400 {
		t.Fatalf("Gemini usage roundtrip mismatch: %+v raw=%s", gemU, string(gemOut))
	}
}

func TestStreamTranslatorOpenAIToAnthropicWithThinkingToolsUsage(t *testing.T) {
	tr, err := NewStreamTranslator("openai", "anthropic", "claude-sonnet-4")
	if err != nil {
		t.Fatalf("NewStreamTranslator failed: %v", err)
	}

	stream := strings.Join([]string{
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Step 1. "},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"reasoning_content":"Step 2."},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"Hi "},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"there!"},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_read","type":"function","function":{"name":"read_file","arguments":""}}]},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go.mod\"}"}}]},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		``,
		`data: {"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":800,"completion_tokens":55,"total_tokens":855,"prompt_tokens_details":{"cached_tokens":300}}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	// Feed 1 byte at a time to stress chunk-boundary framing!
	var emitted strings.Builder
	for i := 0; i < len(stream); i++ {
		b, feedErr := tr.Feed([]byte{stream[i]})
		if feedErr != nil {
			t.Fatalf("Feed error at byte %d: %v", i, feedErr)
		}
		emitted.Write(b)
	}
	tail, err := tr.Flush()
	if err != nil {
		t.Fatalf("Flush error: %v", err)
	}
	emitted.Write(tail)

	out := emitted.String()
	if !tr.IsComplete() || tr.HasError() {
		t.Fatalf("expected complete stream without error, complete=%v hasErr=%v", tr.IsComplete(), tr.HasError())
	}
	if u := tr.Usage(); u.PromptTokens != 800 || u.CompletionTokens != 55 || u.CachedTokens != 300 {
		t.Fatalf("unexpected translator usage: %+v", u)
	}

	// Parse emitted Anthropic SSE frames structurally to verify exact block ordering, deltas, and usage.
	type sseFrame struct {
		Event string
		Data  map[string]any
	}
	var frames []sseFrame
	var curEv string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			curEv = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var m map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m); err != nil {
				t.Fatalf("invalid JSON in SSE frame %q: %v", line, err)
			}
			frames = append(frames, sseFrame{Event: curEv, Data: m})
			curEv = ""
		}
	}
	// Expected sequence:
	// 0: message_start
	// 1: content_block_start (thinking, idx 0)
	// 2: content_block_delta (thinking_delta "Step 1. ")
	// 3: content_block_delta (thinking_delta "Step 2.")
	// 4: content_block_stop (idx 0)
	// 5: content_block_start (text, idx 1)
	// 6: content_block_delta (text_delta "Hi ")
	// 7: content_block_delta (text_delta "there!")
	// 8: content_block_stop (idx 1)
	// 9: content_block_start (tool_use, idx 2, call_read/read_file)
	// 10: content_block_delta (input_json_delta "{\"path\":")
	// 11: content_block_delta (input_json_delta "\"go.mod\"}")
	// 12: content_block_stop (idx 2)
	// 13: message_delta (stop_reason=tool_use, input_tokens=500, cache_read=300, output_tokens=55)
	// 14: message_stop
	if len(frames) != 15 {
		t.Fatalf("expected 15 Anthropic SSE frames, got %d:\n%s", len(frames), out)
	}
	wantEvents := []string{
		"message_start",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	}
	for i, want := range wantEvents {
		if frames[i].Event != want || frames[i].Data["type"] != want {
			t.Fatalf("frame[%d] = (%q, %v), want %q", i, frames[i].Event, frames[i].Data["type"], want)
		}
	}
	if frames[2].Data["delta"].(map[string]any)["thinking"] != "Step 1. " ||
		frames[3].Data["delta"].(map[string]any)["thinking"] != "Step 2." {
		t.Fatalf("unexpected thinking deltas: %#v / %#v", frames[2].Data, frames[3].Data)
	}
	if frames[6].Data["delta"].(map[string]any)["text"] != "Hi " ||
		frames[7].Data["delta"].(map[string]any)["text"] != "there!" {
		t.Fatalf("unexpected text deltas: %#v / %#v", frames[6].Data, frames[7].Data)
	}
	toolBlock := frames[9].Data["content_block"].(map[string]any)
	if toolBlock["type"] != "tool_use" || toolBlock["id"] != "call_read" || toolBlock["name"] != "read_file" {
		t.Fatalf("unexpected tool_use block: %#v", toolBlock)
	}
	part1 := frames[10].Data["delta"].(map[string]any)["partial_json"].(string)
	part2 := frames[11].Data["delta"].(map[string]any)["partial_json"].(string)
	if part1+part2 != `{"path":"go.mod"}` {
		t.Fatalf("unexpected concatenated tool args: %q", part1+part2)
	}
	msgDelta := frames[13].Data
	if msgDelta["delta"].(map[string]any)["stop_reason"] != "tool_use" {
		t.Fatalf("unexpected stop_reason: %#v", msgDelta["delta"])
	}
	deltaUsage := msgDelta["usage"].(map[string]any)
	if deltaUsage["input_tokens"].(float64) != 500 || deltaUsage["cache_read_input_tokens"].(float64) != 300 || deltaUsage["output_tokens"].(float64) != 55 {
		t.Fatalf("unexpected message_delta usage: %#v", deltaUsage)
	}
}

func TestStreamTranslatorAnthropicToOpenAIAndResponses(t *testing.T) {
	anthStream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_77","model":"claude-sonnet-4","usage":{"input_tokens":200,"cache_read_input_tokens":100,"cache_creation_input_tokens":50,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Hmm"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_9","name":"bash","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":\"ls\"}"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":2}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	// Anthropic -> OpenAI Chat SSE
	trOA, err := NewStreamTranslator("anthropic", "openai", "gpt-4o")
	if err != nil {
		t.Fatal(err)
	}
	oaOut, _ := trOA.Feed([]byte(anthStream))
	oaTail, _ := trOA.Flush()
	oaAll := string(oaOut) + string(oaTail)
	if u := trOA.Usage(); u.PromptTokens != 350 || u.CachedTokens != 100 || u.CacheCreationTokens != 50 || u.CompletionTokens != 42 {
		t.Fatalf("unexpected Anthropic->OpenAI usage: %+v", u)
	}
	for _, want := range []string{`"reasoning_content":"Hmm"`, `"content":"Hello"`, `"name":"bash"`, `"finish_reason":"tool_calls"`, `"prompt_tokens":350`, `data: [DONE]`} {
		if !strings.Contains(oaAll, want) {
			t.Errorf("missing %q in Anthropic->OpenAI SSE:\n%s", want, oaAll)
		}
	}

	// Anthropic -> OpenAI Responses SSE
	trResp, err := NewStreamTranslator("anthropic", "responses", "gpt-5-codex")
	if err != nil {
		t.Fatal(err)
	}
	rOut, _ := trResp.Feed([]byte(anthStream))
	rTail, _ := trResp.Flush()
	rAll := string(rOut) + string(rTail)
	for _, want := range []string{
		"event: response.created\n",
		"event: response.reasoning_summary_text.delta\n",
		"event: response.output_text.delta\n",
		`"delta":"Hello"`,
		"event: response.function_call_arguments.delta\n",
		`"call_id":"toolu_9"`,
		"event: response.completed\n",
		`"input_tokens":350`,
		`"output_tokens":42`,
	} {
		if !strings.Contains(rAll, want) {
			t.Errorf("missing %q in Anthropic->Responses SSE:\n%s", want, rAll)
		}
	}
}

func TestStreamTranslatorGeminiToAnthropicOpenAIResponses(t *testing.T) {
	gemStream := strings.Join([]string{
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"Plan"}]}}]}`,
		``,
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Answer"}]}}]}`,
		``,
		`data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"id":7}}}]}}],"usageMetadata":{"promptTokenCount":420,"candidatesTokenCount":35,"totalTokenCount":455,"cachedContentTokenCount":120}}`,
		``,
	}, "\n")

	for _, tc := range []struct {
		dst   string
		wants []string
	}{
		{
			dst: "anthropic",
			wants: []string{
				"event: message_start\n",
				`"thinking":"Plan"`,
				`"type":"thinking_delta"`,
				`"text":"Answer"`,
				`"type":"text_delta"`,
				`"type":"tool_use"`,
				`"id":"call_1"`,
				`"name":"lookup"`,
				`"stop_reason":"tool_use"`,
				`"input_tokens":300`,
				`"cache_read_input_tokens":120`,
				"event: message_stop\n",
			},
		},
		{
			dst: "openai",
			wants: []string{
				`"reasoning_content":"Plan"`,
				`"content":"Answer"`,
				`"name":"lookup"`,
				`"finish_reason":"tool_calls"`,
				`"prompt_tokens":420`,
				`data: [DONE]`,
			},
		},
		{
			dst: "responses",
			wants: []string{
				"event: response.created\n",
				"event: response.output_text.delta\n",
				"event: response.function_call_arguments.delta\n",
				"event: response.completed\n",
				`"input_tokens":420`,
				`"cached_tokens":120`,
			},
		},
	} {
		t.Run("gemini->"+tc.dst, func(t *testing.T) {
			tr, err := NewStreamTranslator("gemini", tc.dst, "test-model")
			if err != nil {
				t.Fatal(err)
			}
			b1, _ := tr.Feed([]byte(gemStream))
			b2, _ := tr.Flush()
			all := string(b1) + string(b2)
			if !tr.IsComplete() || tr.HasError() {
				t.Fatalf("expected complete stream, complete=%v err=%v", tr.IsComplete(), tr.HasError())
			}
			if u := tr.Usage(); u.PromptTokens != 420 || u.CompletionTokens != 35 || u.CachedTokens != 120 {
				t.Fatalf("unexpected usage: %+v", u)
			}
			for _, w := range tc.wants {
				if !strings.Contains(all, w) {
					t.Errorf("missing %q in Gemini->%s SSE:\n%s", w, tc.dst, all)
				}
			}
		})
	}
}

func TestStreamTranslatorErrorAndTruncationDetection(t *testing.T) {
	// 1. In-band upstream SSE error sets HasError()=true and IsComplete()=false.
	trErr, err := NewStreamTranslator("openai", "anthropic", "claude-sonnet-4")
	if err != nil {
		t.Fatal(err)
	}
	out, _ := trErr.FeedLine(`data: {"error":{"message":"rate limit exceeded","type":"rate_limit_error"}}`)
	if !trErr.HasError() || trErr.IsComplete() {
		t.Fatalf("expected HasError=true and IsComplete=false, got err=%v complete=%v", trErr.HasError(), trErr.IsComplete())
	}
	if !strings.Contains(string(out), "event: error") || !strings.Contains(string(out), "rate limit exceeded") {
		t.Fatalf("expected translated Anthropic error event, got %s", string(out))
	}

	// 2. Premature EOF (no [DONE] or finish_reason) must keep IsComplete()=false even after Flush().
	trTrunc, err := NewStreamTranslator("openai", "anthropic", "claude-sonnet-4")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = trTrunc.FeedLine(`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"partial"}}]}`)
	_, _ = trTrunc.Flush()
	if trTrunc.IsComplete() {
		t.Fatalf("expected truncated stream IsComplete()=false")
	}
	if !trTrunc.SawEvents() {
		t.Fatalf("expected SawEvents()=true")
	}
}

func TestStreamTranslatorToGeminiAndOpenAIToResponses(t *testing.T) {
	oaStream := strings.Join([]string{
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"Done "},"finish_reason":null}]}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"edit","arguments":"{\"f\":"}}]},"finish_reason":null}]}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]},"finish_reason":null}]}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: {"id":"c1","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":300,"completion_tokens":20,"total_tokens":320}}`,
		`data: [DONE]`,
	}, "\n") + "\n"

	// OpenAI -> Gemini SSE (must assemble fragmented tool_calls JSON into full functionCall.args!)
	trGem, err := NewStreamTranslator("openai", "gemini", "gemini-2.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := trGem.Feed([]byte(oaStream))
	b2, _ := trGem.Flush()
	gemAll := string(b1) + string(b2)
	for _, want := range []string{`"text":"Done "`, `"functionCall"`, `"name":"edit"`, `"f":"a.go"`, `"finishReason":"STOP"`, `"promptTokenCount":300`} {
		if !strings.Contains(gemAll, want) {
			t.Errorf("missing %q in OpenAI->Gemini SSE:\n%s", want, gemAll)
		}
	}

	// OpenAI -> Responses SSE
	trResp, err := NewStreamTranslator("openai", "responses", "gpt-5-codex")
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := trResp.Feed([]byte(oaStream))
	r2, _ := trResp.Flush()
	respAll := string(r1) + string(r2)
	for _, want := range []string{
		"event: response.created\n",
		"event: response.output_text.delta\n",
		"event: response.function_call_arguments.delta\n",
		"event: response.completed\n",
		`"input_tokens":300`,
		`"output_tokens":20`,
	} {
		if !strings.Contains(respAll, want) {
			t.Errorf("missing %q in OpenAI->Responses SSE:\n%s", want, respAll)
		}
	}
}
