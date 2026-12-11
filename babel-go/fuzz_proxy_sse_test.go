package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func FuzzSSEUsageSampler(f *testing.F) {
	f.Add([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":123,\"prompt_tokens_details\":{\"cached_tokens\":45}}}\r\n\r\ndata: [DONE]\r\n\r\n"), uint8(7))
	f.Add([]byte("event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":20,\"cache_read_input_tokens\":30}}}\n\n"), uint8(1))
	f.Add([]byte("data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":256,\"input_tokens_details\":{\"cached_tokens\":64}}}}\n\n"), uint8(5))
	f.Add([]byte("data: {\"usageMetadata\":{\"promptTokenCount\":777,\"cachedContentTokenCount\":111}}\r\n\r\n"), uint8(3))
	f.Add([]byte(": keep-alive\n"+strings.Repeat("x", maxSSELineBytes+512)+"\ndata: {\"usage\":{\"prompt_tokens\":99}}\n"), uint8(17))
	f.Add([]byte("data: {\"padding\":\""+strings.Repeat("a", maxSSELineBytes+1024)+"\",\"usage\":{\"prompt_tokens\":555}}\n"), uint8(64))
	f.Add([]byte("data: {\"padding\":\""+strings.Repeat("b", maxProxyUsageCaptureBytes+64)+"\",\"usage\":{\"prompt_tokens\":888}}\n"), uint8(128))
	f.Add([]byte("data: {truncated_json\r\ndata: \r\n\r\n"), uint8(2))

	f.Fuzz(func(t *testing.T, data []byte, splitRaw uint8) {
		chunkSize := int(splitRaw%64) + 1

		makeSamplers := func() [4]*sseUsageSampler {
			return [4]*sseUsageSampler{
				newOpenAISSEUsageSampler(),
				newOpenAIResponsesSSEUsageSampler(),
				newAnthropicSSEUsageSampler(),
				newGeminiSSEUsageSampler(),
			}
		}

		// 1. Single-chunk ingestion.
		whole := makeSamplers()
		for _, s := range whole {
			s.Write(data)
			if len(s.lineBuf) > maxProxyUsageCaptureBytes {
				t.Fatalf("lineBuf exceeded maxProxyUsageCaptureBytes: %d", len(s.lineBuf))
			}
		}

		// 2. Arbitrary split-chunk ingestion (including 1-byte and CRLF-splitting boundaries).
		split := makeSamplers()
		for _, s := range split {
			for i := 0; i < len(data); i += chunkSize {
				end := i + chunkSize
				if end > len(data) {
					end = len(data)
				}
				s.Write(data[i:end])
				if len(s.lineBuf) > maxProxyUsageCaptureBytes {
					t.Fatalf("split lineBuf exceeded maxProxyUsageCaptureBytes: %d", len(s.lineBuf))
				}
			}
		}

		// 3. Single-byte ingestion to force every possible CRLF/LF split boundary.
		byteWise := makeSamplers()
		if len(data) <= 8192 {
			for _, s := range byteWise {
				for i := 0; i < len(data); i++ {
					s.Write(data[i : i+1])
				}
			}
		}

		for idx := range whole {
			uWhole := whole[idx].Usage()
			uSplit := split[idx].Usage()
			if uWhole != uSplit {
				t.Fatalf("sampler[%d] chunk-boundary mismatch (whole vs chunkSize=%d): %+v != %+v", idx, chunkSize, uWhole, uSplit)
			}
			if len(data) <= 8192 {
				uByte := byteWise[idx].Usage()
				if uWhole != uByte {
					t.Fatalf("sampler[%d] 1-byte split mismatch: %+v != %+v", idx, uWhole, uByte)
				}
			}
			if whole[idx].Tokens() != uWhole.PromptTokens {
				t.Fatalf("Tokens() != Usage().PromptTokens: %d != %d", whole[idx].Tokens(), uWhole.PromptTokens)
			}
		}

		// 4. Exercise parseSSEDataPayload and tail/fallback extractors without panics.
		_ = parseSSEDataPayload(data)
		if len(data) <= 64*1024 {
			str := string(data)
			_ = extractUsageFromOpenAISSETail(str)
			_ = extractUsageFromAnthropicSSE(str)
		}
	})
}

func FuzzCompactToolsSchema(f *testing.F) {
	seeds := []string{
		`{"type":"object","description":"   ","examples":[],"title":"","required":[],"deprecated":false,"$defs":{},"$comment":"  ","additionalProperties":false,"properties":{"id":{"type":"string","required":[],"readOnly":false,"writeOnly":false,"uniqueItems":false,"nullable":false,"description":"User   ID   value."},"tags":{"type":"array","items":{"type":"string","examples":[]}}}}`,
		`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","required":["id","mode"],"$comment":"important guidance","properties":{"id":{"type":"string","title":"id"},"mode":{"type":"string","enum":["fast","safe"],"deprecated":true}}}`,
		`{"type":"object","anyOf":[{"type":"string","description":""},{"type":"integer","nullable":false}],"oneOf":[{"type":"null"}],"allOf":[{"type":"object","definitions":{}}]}`,
		`{"properties":"not-a-map","required":123,"type":["string","null"],"additionalProperties":true}`,
		`{"type":"object","properties":{"nested":{"type":"object","properties":{"deep":{"type":"boolean","deprecated":false}}}}}`,
		`{}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s), uint8(0), uint8(0))
		f.Add([]byte(s), uint8(1), uint8(1))
	}

	f.Fuzz(func(t *testing.T, raw []byte, optBits, protoSel uint8) {
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil || schema == nil {
			// Also test malformed non-JSON bytes wrapped as description to ensure no panic.
			schema = map[string]any{
				"type":        "object",
				"description": string(raw),
				"required":    []any{"must_keep"},
				"properties": map[string]any{
					"must_keep": map[string]any{
						"type":        "string",
						"description": string(raw),
					},
				},
			}
		}

		compactDescs := (optBits & 1) != 0
		skipCacheControl := (optBits & 2) != 0
		protocols := []string{"openai", "anthropic", "gemini"}
		protocol := protocols[protoSel%uint8(len(protocols))]

		// Snapshot original required/type structure before schema compaction.
		origType, hasOrigType := schema["type"]
		origReq, hasOrigReqNonEmpty := nonEmptyRequiredSlice(schema["required"])
		origSchemaURI, hasOrigSchemaURI := schema["$schema"]
		origAddlProps, hasOrigAddlPropsBool := schema["additionalProperties"].(bool)

		hasPrunable := hasPrunableJSONSchemaWithOptions(schema, compactDescs)
		clonedSchema := cloneProxyJSONValue(schema).(map[string]any)
		mutated := compactJSONSchemaLosslessWithOptions(clonedSchema, compactDescs)

		if hasPrunable != mutated {
			t.Fatalf("hasPrunableJSONSchemaWithOptions (%v) != compactJSONSchemaLosslessWithOptions (%v) for compactDescs=%v", hasPrunable, mutated, compactDescs)
		}
		if !mutated && !reflect.DeepEqual(schema, clonedSchema) {
			t.Fatalf("mutated=false modified schema")
		}

		// Verify preserved structural fields on the compacted root schema.
		if hasOrigType {
			if gotType, ok := clonedSchema["type"]; !ok || !reflect.DeepEqual(gotType, origType) {
				t.Fatalf("root type changed: got %#v want %#v", gotType, origType)
			}
		}
		if hasOrigReqNonEmpty {
			gotReq, ok := nonEmptyRequiredSlice(clonedSchema["required"])
			if !ok || !reflect.DeepEqual(gotReq, origReq) {
				t.Fatalf("non-empty required changed: got %#v want %#v", gotReq, origReq)
			}
		}
		if hasOrigSchemaURI {
			if gotURI, ok := clonedSchema["$schema"]; !ok || !reflect.DeepEqual(gotURI, origSchemaURI) {
				t.Fatalf("$schema changed: got %#v want %#v", gotURI, origSchemaURI)
			}
		}
		if hasOrigAddlPropsBool {
			if gotAddl, ok := clonedSchema["additionalProperties"].(bool); !ok || gotAddl != origAddlProps {
				t.Fatalf("additionalProperties bool changed: got %v want %v", gotAddl, origAddlProps)
			}
		}
		verifySubtreeTypesAndRequiredPreserved(t, schema, clonedSchema, 0)

		// Second pass must be idempotent for lossless pruning (no further mutations).
		if hasPrunableJSONSchemaWithOptions(clonedSchema, compactDescs) || compactJSONSchemaLosslessWithOptions(clonedSchema, compactDescs) {
			t.Fatalf("compactJSONSchemaLosslessWithOptions was not idempotent on second pass (compactDescs=%v)", compactDescs)
		}

		// Test full payload compaction across OpenAI / Anthropic / Gemini tool wrappers.
		var toolEntry map[string]any
		switch protocol {
		case "anthropic":
			toolEntry = map[string]any{
				"name":         "fuzz_tool",
				"description":  "Tool   description   for   testing.",
				"input_schema": cloneProxyJSONValue(schema),
			}
		case "gemini":
			toolEntry = map[string]any{
				"functionDeclarations": []any{
					map[string]any{
						"name":                 "fuzz_tool",
						"description":          "Tool   description   for   testing.",
						"parametersJsonSchema": cloneProxyJSONValue(schema),
					},
				},
			}
		default:
			toolEntry = map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "fuzz_tool",
					"description": "Tool   description   for   testing.",
					"parameters":  cloneProxyJSONValue(schema),
				},
			}
		}
		payload := map[string]any{
			"tools": []any{toolEntry},
		}
		payloadSnapshot := cloneProxyJSONValue(payload).(map[string]any)
		beforeTok, savedTok, beforeJSON, afterJSON, changed := compactUnprotectedToolSchemasDetailsWithOptions(protocol, payload, skipCacheControl, compactDescs, "estimate", true)
		if !changed {
			if !reflect.DeepEqual(payload, payloadSnapshot) {
				t.Fatalf("changed=false mutated caller payload for protocol=%s", protocol)
			}
			return
		}
		if savedTok <= 0 || beforeTok <= 0 {
			t.Fatalf("changed=true invalid token counts: before=%d saved=%d", beforeTok, savedTok)
		}
		if !json.Valid([]byte(beforeJSON)) || !json.Valid([]byte(afterJSON)) {
			t.Fatalf("changed=true produced invalid JSON output")
		}
	})
}

func nonEmptyRequiredSlice(v any) ([]any, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, false
	}
	return arr, true
}

func verifySubtreeTypesAndRequiredPreserved(t *testing.T, orig, comp map[string]any, depth int) {
	t.Helper()
	if orig == nil || comp == nil || depth > maxSchemaTraversalDepth {
		return
	}
	if origType, ok := orig["type"]; ok {
		if compType, ok2 := comp["type"]; !ok2 || !reflect.DeepEqual(origType, compType) {
			t.Fatalf("depth=%d type modified: %#v -> %#v", depth, origType, compType)
		}
	}
	if origReq, ok := nonEmptyRequiredSlice(orig["required"]); ok {
		if compReq, ok2 := nonEmptyRequiredSlice(comp["required"]); !ok2 || !reflect.DeepEqual(origReq, compReq) {
			t.Fatalf("depth=%d required modified: %#v -> %#v", depth, origReq, compReq)
		}
	}
	for _, mapKey := range schemaChildMapKeys {
		origM, ok1 := orig[mapKey].(map[string]any)
		compM, ok2 := comp[mapKey].(map[string]any)
		if ok1 && len(origM) > 0 {
			if !ok2 {
				t.Fatalf("depth=%d non-empty %s map dropped", depth, mapKey)
			}
			for k, rawChild := range origM {
				if origChild, ok := rawChild.(map[string]any); ok {
					compChild, okC := compM[k].(map[string]any)
					if !okC {
						t.Fatalf("depth=%d child %s[%q] dropped", depth, mapKey, k)
					}
					verifySubtreeTypesAndRequiredPreserved(t, origChild, compChild, depth+1)
				}
			}
		}
	}
}
