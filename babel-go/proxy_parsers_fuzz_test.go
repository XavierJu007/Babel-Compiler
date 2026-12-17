package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func collectSampleStringLeafPatches(v any, prefix []jsonPathStep, out *[]jsonStringPatch, maxPatches int) {
	if len(*out) >= maxPatches || len(prefix) >= maxJSONPatchDepth {
		return
	}
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			if len(*out) >= maxPatches {
				return
			}
			nextPath := appendJSONPath(prefix, jsonKeyStep(k))
			if s, ok := child.(string); ok {
				*out = append(*out, jsonStringPatch{
					path:     nextPath,
					oldValue: s,
					newValue: "PATCHED_" + s,
				})
				continue
			}
			collectSampleStringLeafPatches(child, nextPath, out, maxPatches)
		}
	case []any:
		for i, child := range node {
			if len(*out) >= maxPatches {
				return
			}
			nextPath := appendJSONPath(prefix, jsonIdxStep(i))
			if s, ok := child.(string); ok {
				*out = append(*out, jsonStringPatch{
					path:     nextPath,
					oldValue: s,
					newValue: "PATCHED_" + s,
				})
				continue
			}
			collectSampleStringLeafPatches(child, nextPath, out, maxPatches)
		}
	}
}

func applyPatchToDecodedMap(root any, path []jsonPathStep, newVal string) bool {
	if len(path) == 0 {
		return false
	}
	cur := root
	for i := 0; i < len(path)-1; i++ {
		step := path[i]
		if step.isIndex {
			arr, ok := cur.([]any)
			if !ok || step.index < 0 || step.index >= len(arr) {
				return false
			}
			cur = arr[step.index]
		} else {
			m, ok := cur.(map[string]any)
			if !ok {
				return false
			}
			cur, ok = m[step.key]
			if !ok {
				return false
			}
		}
	}
	last := path[len(path)-1]
	if last.isIndex {
		arr, ok := cur.([]any)
		if !ok || last.index < 0 || last.index >= len(arr) {
			return false
		}
		arr[last.index] = newVal
		return true
	}
	m, ok := cur.(map[string]any)
	if !ok {
		return false
	}
	m[last.key] = newVal
	return true
}

func FuzzRawJSONSpanSplice(f *testing.F) {
	f.Add([]byte(`{"model":"gpt-4o","messages":[{"role":"system","content":"hello \"world\" \u4e2d\u6587"},{"role":"user","content":"nested"}],"tools":[{"type":"function"}]}`), "tools", "replaced_text", []byte(`[{"type":"function","name":"compact"}]`), uint8(0))
	f.Add([]byte(`{"\u0061":"escaped_key","b":{"a":"inner_same_name"},"c":[1,true,false,null,-3.14e+2]}`), "a", "new\"value\n\t", []byte(`"raw_span"`), uint8(1))
	f.Add([]byte(`{"a":"first","a":"duplicate"}`), "a", "x", []byte(`"y"`), uint8(2))
	f.Add([]byte(`{"a":"ok","b":{]}}`), "a", "x", []byte(`"y"`), uint8(3))
	f.Add([]byte(`{"a":"ok","b":--++..ee}`), "a", "x", []byte(`"y"`), uint8(4))
	f.Add([]byte("{\"a\":\"ok\",\"b\":\"raw\nnewline\"}"), "a", "x", []byte(`"y"`), uint8(5))
	f.Add([]byte(`{"a":"ok"} trailing`), "a", "x", []byte(`"y"`), uint8(6))
	f.Add([]byte(`{"a":"\\","b":"\\\"","c":"\\\\"}`), "b", "patched", []byte(`123`), uint8(7))
	f.Add([]byte(`{"a":{"a":{"a":"deep"}},"other":[1,{"a":"inner"}]}`), "other", "leaf", []byte(`[9]`), uint8(8))

	f.Fuzz(func(t *testing.T, raw []byte, key, newVal string, extraJSON []byte, mode uint8) {
		if len(raw) > 128*1024 || len(key) > 256 || len(newVal) > 4096 || len(extraJSON) > 4096 {
			return
		}

		// 1. locateTopLevelJSONFieldSpan must never panic and must maintain bounds + strict JSON validity.
		start, end, ok := locateTopLevelJSONFieldSpan(raw, key)
		if ok {
			if start < 0 || start >= end || end > len(raw) {
				t.Fatalf("locateTopLevelJSONFieldSpan out of bounds: [%d:%d] len=%d", start, end, len(raw))
			}
			if !json.Valid(raw) {
				t.Fatalf("locateTopLevelJSONFieldSpan accepted invalid JSON raw=%q (span=%q)", string(raw), string(raw[start:end]))
			}
			if !json.Valid(raw[start:end]) {
				t.Fatalf("locateTopLevelJSONFieldSpan returned invalid JSON value span %q from raw=%q", string(raw[start:end]), string(raw))
			}
		}

		// 2. Arbitrary raw + synthetic patches must never panic; if patches-only splice succeeds,
		//    the output MUST be valid JSON!
		if len(key) > 0 {
			if patchedAdv, okAdv := patchJSONRawBodyWithSpans(raw, []jsonStringPatch{{
				path:     []jsonPathStep{jsonKeyStep(key)},
				oldValue: "ok",
				newValue: newVal,
			}}, nil); okAdv && !json.Valid(patchedAdv) {
				t.Fatalf("patchJSONRawBodyWithSpans returned invalid JSON on adversarial input:\nraw=%q\npatched=%q", string(raw), string(patchedAdv))
			}
		}

		// 3. Differential ground-truth test whenever raw is valid JSON!
		if !json.Valid(raw) {
			return
		}
		var origMap map[string]any
		if err := json.Unmarshal(raw, &origMap); err != nil || origMap == nil {
			return
		}

		// Verify locateTopLevelJSONFieldSpan against json.Unmarshal(map[string]json.RawMessage).
		var rawFields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawFields); err == nil {
			if ok {
				if !json.Valid(raw[start:end]) {
					t.Fatalf("located span is not valid JSON: %q", string(raw[start:end]))
				}
				expectedRaw, exists := rawFields[key]
				if !exists {
					t.Fatalf("locateTopLevelJSONFieldSpan found key %q not in unmarshaled map: raw=%q", key, string(raw))
				}
				var gotVal, wantVal any
				if err1, err2 := json.Unmarshal(raw[start:end], &gotVal), json.Unmarshal(expectedRaw, &wantVal); err1 != nil || err2 != nil || !reflect.DeepEqual(gotVal, wantVal) {
					t.Fatalf("located span value mismatch for key=%q: got=%#v (%v) want=%#v (%v)\nraw=%q", key, gotVal, err1, wantVal, err2, string(raw))
				}
			}
			// Check every unique top-level key in origMap.
			for k, wantRaw := range rawFields {
				if k == "" {
					continue
				}
				s, e, found := locateTopLevelJSONFieldSpan(raw, k)
				if found {
					var gotV, wantV any
					if json.Unmarshal(raw[s:e], &gotV) != nil || json.Unmarshal(wantRaw, &wantV) != nil || !reflect.DeepEqual(gotV, wantV) {
						t.Fatalf("locateTopLevelJSONFieldSpan mismatch for existing key=%q: span=%q raw=%q", k, string(raw[s:e]), string(raw))
					}
				}
			}
		}

		// Collect up to 4 leaf string patches + optional extra raw span patch.
		var patches []jsonStringPatch
		collectSampleStringLeafPatches(origMap, nil, &patches, 4)
		for i := range patches {
			if i == 0 && utf8.ValidString(newVal) {
				patches[i].newValue = newVal
			}
		}

		var extra []jsonRawSpanPatch
		var extraKey string
		var extraVal any
		if mode&1 != 0 && len(extraJSON) > 0 && json.Valid(extraJSON) && json.Unmarshal(extraJSON, &extraVal) == nil {
			// Pick a top-level key that is NOT touched by patches.
			touchedTop := make(map[string]bool)
			for _, p := range patches {
				if len(p.path) > 0 && !p.path[0].isIndex {
					touchedTop[p.path[0].key] = true
				}
			}
			for k := range origMap {
				if k == "" || touchedTop[k] {
					continue
				}
				if s, e, found := locateTopLevelJSONFieldSpan(raw, k); found {
					extra = append(extra, jsonRawSpanPatch{
						start:   s,
						end:     e,
						encoded: bytes.TrimSpace(extraJSON),
					})
					extraKey = k
					break
				}
			}
		}

		if len(patches) == 0 && len(extra) == 0 {
			return
		}

		patched, spliced := patchJSONRawBodyWithSpans(raw, patches, extra)
		if spliced {
			if !json.Valid(patched) {
				t.Fatalf("patchJSONRawBodyWithSpans produced invalid JSON:\nraw=%q\npatched=%q", string(raw), string(patched))
			}
			// Build ground-truth mutated map via full re-unmarshal + mutation.
			var wantMap map[string]any
			if err := json.Unmarshal(raw, &wantMap); err != nil {
				t.Fatal(err)
			}
			for _, p := range patches {
				if !applyPatchToDecodedMap(wantMap, p.path, p.newValue) {
					t.Fatalf("ground truth failed to apply patch %+v", p.path)
				}
			}
			if extraKey != "" {
				wantMap[extraKey] = extraVal
			}
			// Normalize wantMap through json.Marshal/Unmarshal to align JSON string encoding semantics (e.g. invalid UTF-8).
			wantBytes, err := json.Marshal(wantMap)
			if err != nil {
				t.Fatal(err)
			}
			var wantNorm, gotNorm map[string]any
			if err := json.Unmarshal(wantBytes, &wantNorm); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(patched, &gotNorm); err != nil {
				t.Fatalf("patched JSON failed json.Unmarshal: %v\npatched=%q", err, string(patched))
			}
			if !reflect.DeepEqual(gotNorm, wantNorm) {
				t.Fatalf("patchJSONRawBodyWithSpans diverged from ground truth:\nraw=%q\npatched=%q\ngot=%#v\nwant=%#v",
					string(raw), string(patched), gotNorm, wantNorm)
			}
		}

		// Negative checks: overlapping extra spans and out-of-bounds spans must be rejected cleanly.
		if len(extra) > 0 {
			dupExtra := []jsonRawSpanPatch{extra[0], extra[0]}
			if _, okDup := patchJSONRawBodyWithSpans(raw, nil, dupExtra); okDup {
				t.Fatalf("patchJSONRawBodyWithSpans accepted overlapping duplicate extra spans")
			}
		}
		if _, okOOB := patchJSONRawBodyWithSpans(raw, nil, []jsonRawSpanPatch{{start: -1, end: 1, encoded: []byte("1")}}); okOOB {
			t.Fatalf("patchJSONRawBodyWithSpans accepted negative start")
		}
		if _, okOOB := patchJSONRawBodyWithSpans(raw, nil, []jsonRawSpanPatch{{start: 0, end: len(raw) + 1, encoded: []byte("1")}}); okOOB {
			t.Fatalf("patchJSONRawBodyWithSpans accepted out-of-bounds end")
		}
	})
}

func FuzzAllProtocolSSESamplers(f *testing.F) {
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你好世界🚀\"}}]}\r\n\r\ndata: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":321,\"prompt_tokens_details\":{\"cached_tokens\":100}}}\r\n\r\ndata: [DONE]\r\n\r\n"), uint8(3), uint8(0))
	f.Add([]byte("event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":512,\"input_tokens_details\":{\"cached_tokens\":128}}}}\r\n\r\n"), uint8(1), uint8(1))
	f.Add([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"cancelled\"}}\n\n"), uint8(2), uint8(1))
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"cache_creation_input_tokens\":10,\"cache_read_input_tokens\":50}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), uint8(3), uint8(2))
	f.Add([]byte("event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":77}}}\n\n"), uint8(5), uint8(2))
	f.Add([]byte("data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":900,\"cachedContentTokenCount\":300}}\r\n\r\n"), uint8(3), uint8(3))
	f.Add([]byte("data: {\"candidates\":[{\"finish_reason\":\"STOP\"}],\"usage_metadata\":{\"prompt_token_count\":600,\"cached_content_token_count\":200}}\n\n"), uint8(7), uint8(3))
	f.Add([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"overloaded\"}}\n\n"), uint8(1), uint8(0))
	f.Add([]byte("data: {\"usage\":{\"prompt_tokens\":99}}\n: "+strings.Repeat("c", maxSSELineBytes+128)), uint8(11), uint8(0))
	f.Add([]byte("data: {\"a\":1,\ndata: "+strings.Repeat("x", maxProxyUsageCaptureBytes+64)+"\ndata: \"usage\":{\"prompt_tokens\":42}}\n\n"), uint8(19), uint8(0))
	f.Add([]byte("event: error\ndata: "+strings.Repeat("e", maxProxyUsageCaptureBytes+128)+"\n\n"), uint8(13), uint8(2))
	f.Add([]byte("data: {\"usage\":{\"prompt_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":-50}}}\n\n"), uint8(5), uint8(0))
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":-30,\"cache_creation_input_tokens\":-20}}}\n\n"), uint8(3), uint8(2))
	f.Add([]byte("data: {\"usageMetadata\":{\"promptTokenCount\":900,\"cachedContentTokenCount\":-100}}\n\n"), uint8(3), uint8(3))
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"\ndata: "+strings.Repeat("z", maxProxyUsageCaptureBytes+64)+"\ndata: {\"usage\":{\"prompt_tokens\":42}}\n\n"), uint8(17), uint8(0))

	f.Fuzz(func(t *testing.T, data []byte, splitRaw, protoSel uint8) {
		if len(data) > maxProxyUsageCaptureBytes*2+4096 {
			return
		}
		chunkSize := int(splitRaw%64) + 1

		type samplerSnapshot struct {
			usage     proxyUpstreamUsage
			tokens    int
			hasError  bool
			complete  bool
			sawEvents bool
		}
		runWithChunks := func(factory func() *sseUsageSampler, step int) samplerSnapshot {
			s := factory()
			if step <= 0 {
				s.Write(data)
				if len(s.lineBuf) > maxProxyUsageCaptureBytes {
					t.Fatalf("lineBuf exceeded bound: %d", len(s.lineBuf))
				}
				if len(s.dataBuf) > len("data: ")+maxProxyUsageCaptureBytes {
					t.Fatalf("dataBuf exceeded bound: %d", len(s.dataBuf))
				}
			} else {
				for i := 0; i < len(data); i += step {
					end := i + step
					if end > len(data) {
						end = len(data)
					}
					s.Write(data[i:end])
					if len(s.lineBuf) > maxProxyUsageCaptureBytes {
						t.Fatalf("step=%d lineBuf exceeded bound: %d", step, len(s.lineBuf))
					}
					if len(s.dataBuf) > len("data: ")+maxProxyUsageCaptureBytes {
						t.Fatalf("step=%d dataBuf exceeded bound: %d", step, len(s.dataBuf))
					}
				}
			}
			// Verify Flush idempotence & accessor consistency.
			s.Flush()
			u := s.Usage()
			tok := s.Tokens()
			he := s.HasError()
			comp := s.IsComplete()
			saw := s.SawEvents()
			// Second call must be identical.
			if s.Usage() != u || s.Tokens() != tok || s.HasError() != he || s.IsComplete() != comp || s.SawEvents() != saw {
				t.Fatalf("sampler accessors not idempotent after Flush")
			}
			if tok != u.PromptTokens {
				t.Fatalf("Tokens()=%d != Usage().PromptTokens=%d", tok, u.PromptTokens)
			}
			if u.PromptTokens < 0 || u.CachedTokens < 0 || u.CacheCreationTokens < 0 {
				t.Fatalf("negative usage counts: %+v", u)
			}
			return samplerSnapshot{
				usage:     u,
				tokens:    tok,
				hasError:  he,
				complete:  comp,
				sawEvents: saw,
			}
		}

		factories := []struct {
			name string
			fn   func() *sseUsageSampler
		}{
			{"openai", newOpenAISSEUsageSampler},
			{"responses", newOpenAIResponsesSSEUsageSampler},
			{"anthropic", newAnthropicSSEUsageSampler},
			{"gemini", newGeminiSSEUsageSampler},
		}

		for _, fac := range factories {
			whole := runWithChunks(fac.fn, 0)
			// Arbitrary chunk size split.
			split := runWithChunks(fac.fn, chunkSize)
			if whole != split {
				t.Fatalf("[%s] whole vs chunkSize=%d mismatch:\nwhole=%+v\nsplit=%+v\ndata=%q",
					fac.name, chunkSize, whole, split, string(data))
			}
			// 3-byte mid-UTF-8 split (for inputs <= 16KB to keep fuzz speed high).
			if len(data) <= 16*1024 {
				midUTF8 := runWithChunks(fac.fn, 3)
				if whole != midUTF8 {
					t.Fatalf("[%s] whole vs 3-byte split mismatch:\nwhole=%+v\n3byte=%+v\ndata=%q",
						fac.name, whole, midUTF8, string(data))
				}
			}
			// 1-byte split (for inputs <= 4KB).
			if len(data) <= 4096 {
				oneByte := runWithChunks(fac.fn, 1)
				if whole != oneByte {
					t.Fatalf("[%s] whole vs 1-byte split mismatch:\nwhole=%+v\n1byte=%+v\ndata=%q",
						fac.name, whole, oneByte, string(data))
				}
			}
		}

		// Structured in-band error invariant: an explicit in-band error frame with arbitrary JSON-encoded message
		// must ALWAYS be detected as HasError()==true across all 4 protocols regardless of chunking.
		if len(data) <= 4096 {
			msgJSON, err := json.Marshal(string(data))
			if err == nil {
				var errFrame []byte
				fac := factories[protoSel%uint8(len(factories))]
				switch fac.name {
				case "openai":
					errFrame = append([]byte(`data: {"error":{"message":`), msgJSON...)
					errFrame = append(errFrame, []byte("}}\r\n\r\n")...)
				case "responses":
					errFrame = append([]byte("event: response.failed\r\ndata: {\"type\":\"response.failed\",\"error\":{\"message\":"), msgJSON...)
					errFrame = append(errFrame, []byte("}}\r\n\r\n")...)
				case "anthropic":
					errFrame = append([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":"), msgJSON...)
					errFrame = append(errFrame, []byte("}}\n\n")...)
				case "gemini":
					errFrame = append([]byte(`data: {"error":{"code":500,"message":`), msgJSON...)
					errFrame = append(errFrame, []byte("}}\n\n")...)
				}
				s := fac.fn()
				for i := 0; i < len(errFrame); i += 3 {
					end := i + 3
					if end > len(errFrame) {
						end = len(errFrame)
					}
					s.Write(errFrame[i:end])
				}
				if !s.HasError() {
					t.Fatalf("[%s] failed to detect in-band error frame (3-byte split): %q", fac.name, string(errFrame))
				}
			}
		}
	})
}

func FuzzProtocolCollectBlocks(f *testing.F) {
	f.Add([]byte(`{"model":"gpt-4o","messages":[{"role":"system","content":"You are a coding assistant."},{"role":"user","content":[{"type":"text","text":"Fix bug"}]},{"role":"assistant","tool_calls":[{"id":"c1","function":{"name":"Read","arguments":"{\"path\":\"a.go\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"file contents here"}],"tools":[{"type":"function","function":{"name":"Read","description":"Reads a file","parameters":{"type":"object"}}}]}`), uint8(0))
	f.Add([]byte(`{"model":"o3","instructions":"Be concise","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"c1","name":"Bash","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}`), uint8(1))
	f.Add([]byte(`{"model":"claude-3-7-sonnet","system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"out"}]}]}]}`), uint8(2))
	f.Add([]byte(`{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hello"},{"functionResponse":{"name":"Read","id":"1","response":{"output":"content"}}}]}],"tools":[{"functionDeclarations":[{"name":"Read","description":"desc","parameters":{"type":"object"}}]}]}`), uint8(3))
	f.Add([]byte(`{"messages":"not-an-array","input":123,"contents":null,"system":true,"tools":{}}`), uint8(0))

	f.Fuzz(func(t *testing.T, raw []byte, optBits uint8) {
		if len(raw) > 64*1024 {
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
			return
		}
		opts := proxyCollectOptions{
			ctx:                      context.Background(),
			skipCacheControl:         optBits&1 != 0,
			compressDeveloper:        optBits&2 != 0,
			compressToolResults:      optBits&4 != 0,
			compressToolDescriptions: optBits&8 != 0,
			toolResultDistill:        "epoch",
			toolResultKeepRecent:     int(optBits % 3),
			toolResultKeepRecentSet:  true,
			tokenEncoding:            "estimate",
		}
		adapters := []proxyProtocolAdapter{
			openAIProxyAdapter,
			openAIResponsesProxyAdapter,
			anthropicProxyAdapter,
			geminiProxyAdapter,
		}
		for _, ad := range adapters {
			cloned := cloneProxyJSONValue(payload).(map[string]any)
			var blocks []proxyTextBlock
			var estOrig, estComp int
			ad.collectBlocks(cloned, opts, &blocks, &estOrig, &estComp)
			if estOrig < 0 || estComp < 0 {
				t.Fatalf("[%s] collectBlocks produced negative estimates: orig=%d comp=%d", ad.protocol, estOrig, estComp)
			}
		}
	})
}

func TestRawJSONSpanSpliceFuzzRegressions(t *testing.T) {
	malformedInputs := []struct {
		raw string
		key string
	}{
		{`{"0":{""}}`, "0"},
		{`{"a":"ok","b":{]}}`, "a"},
		{`{"a":"ok","b":--++..ee}`, "a"},
		{"{\"a\":\"ok\",\"b\":\"raw\nnewline\"}", "a"},
		{`{"a":"ok","b":"\x"}`, "a"},
		{`{"a":"ok","b":01}`, "a"},
		{`{"a":"ok","b":1.}`, "a"},
		{`{"a":"ok","b":[1,,2]}`, "a"},
	}
	for _, tc := range malformedInputs {
		if s, e, ok := locateTopLevelJSONFieldSpan([]byte(tc.raw), tc.key); ok {
			t.Fatalf("locateTopLevelJSONFieldSpan accepted malformed JSON %q -> [%d:%d]", tc.raw, s, e)
		}
		if patched, ok := patchJSONRawBodyWithSpans([]byte(tc.raw), []jsonStringPatch{{
			path:     []jsonPathStep{jsonKeyStep("a")},
			oldValue: "ok",
			newValue: "patched",
		}}, nil); ok {
			t.Fatalf("patchJSONRawBodyWithSpans accepted malformed JSON %q -> %q", tc.raw, string(patched))
		}
	}

	// Valid JSON with unicode escapes, escaped backslashes, and nested duplicate field names must splice cleanly.
	validRaw := []byte(`{"\u0061":"x\\","nested":{"a":"keep"},"tools":[{"name":"t1"}]}`)
	s, e, ok := locateTopLevelJSONFieldSpan(validRaw, "tools")
	if !ok || string(validRaw[s:e]) != `[{"name":"t1"}]` {
		t.Fatalf("locateTopLevelJSONFieldSpan failed on valid JSON: ok=%v span=%q", ok, string(validRaw[s:e]))
	}
	patched, ok := patchJSONRawBodyWithSpans(
		validRaw,
		[]jsonStringPatch{{path: []jsonPathStep{jsonKeyStep("a")}, oldValue: `x\`, newValue: `y\"z`}},
		[]jsonRawSpanPatch{{start: s, end: e, encoded: []byte(`[]`)}},
	)
	if !ok || !json.Valid(patched) {
		t.Fatalf("patchJSONRawBodyWithSpans failed on valid JSON: ok=%v patched=%q", ok, string(patched))
	}
	var got map[string]any
	if err := json.Unmarshal(patched, &got); err != nil {
		t.Fatal(err)
	}
	if got["a"] != `y\"z` || got["nested"].(map[string]any)["a"] != "keep" || len(got["tools"].([]any)) != 0 {
		t.Fatalf("unexpected spliced map: %#v", got)
	}
}

func TestSSESamplersFuzzRegressions(t *testing.T) {
	// 1. Oversized data line inside a multiline SSE event must poison the entire event (no fabricated split event).
	oversized := strings.Repeat("z", maxProxyUsageCaptureBytes+64)
	poisonedEvent := "data: {\"choices\":[{\"delta\":{\"content\":\"\n" +
		"data: " + oversized + "\n" +
		"data: {\"usage\":{\"prompt_tokens\":42}}\n\n"
	for _, step := range []int{len(poisonedEvent), 13, 3} {
		s := newOpenAISSEUsageSampler()
		for i := 0; i < len(poisonedEvent); i += step {
			end := i + step
			if end > len(poisonedEvent) {
				end = len(poisonedEvent)
			}
			s.Write([]byte(poisonedEvent[i:end]))
		}
		if got := s.Tokens(); got != 0 {
			t.Fatalf("step=%d oversized multiline data line leaked trailing data line as fake usage=%d", step, got)
		}
	}

	// 2. Oversized trailing comment line at EOF without newline must not discard a preceding buffered valid event.
	eofComment := "data: {\"usage\":{\"prompt_tokens\":99}}\n: " + strings.Repeat("c", maxSSELineBytes+128)
	for _, step := range []int{len(eofComment), 17, 1} {
		s := newOpenAISSEUsageSampler()
		for i := 0; i < len(eofComment); i += step {
			end := i + step
			if end > len(eofComment) {
				end = len(eofComment)
			}
			s.Write([]byte(eofComment[i:end]))
		}
		if got := s.Tokens(); got != 99 {
			t.Fatalf("step=%d oversized EOF comment dropped preceding valid event: got=%d want=99", step, got)
		}
	}

	// 3. Negative cached/creation tokens clamped to 0 across all 4 SSE samplers + Anthropic overflow saturation.
	negCases := []struct {
		name     string
		factory  func() *sseUsageSampler
		stream   string
		wantProm int
	}{
		{"openai", newOpenAISSEUsageSampler, "data: {\"usage\":{\"prompt_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":-50}}}\n\n", 100},
		{"responses", newOpenAIResponsesSSEUsageSampler, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":200,\"input_tokens_details\":{\"cached_tokens\":-30}}}}\n\n", 200},
		{"anthropic", newAnthropicSSEUsageSampler, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":-20,\"cache_read_input_tokens\":-30}}}\n\n", 100},
		{"anthropic_overflow", newAnthropicSSEUsageSampler, fmt.Sprintf("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":10}}}\n\n", math.MaxInt), math.MaxInt},
		{"gemini", newGeminiSSEUsageSampler, "data: {\"usageMetadata\":{\"promptTokenCount\":900,\"cachedContentTokenCount\":-100}}\n\n", 900},
	}
	for _, tc := range negCases {
		s := tc.factory()
		s.Write([]byte(tc.stream))
		u := s.Usage()
		if u.PromptTokens != tc.wantProm || u.CachedTokens < 0 || u.CacheCreationTokens < 0 {
			t.Fatalf("[%s] unexpected usage: %+v wantPrompt=%d", tc.name, u, tc.wantProm)
		}
	}

	// 4. OpenAI Responses SSE cancelled/canceled status parity with ExtractResponsesOutcomeError.
	for _, stream := range []string{
		"event: response.cancelled\ndata: {\"type\":\"response.cancelled\"}\n\n",
		"event: response.canceled\ndata: {\"type\":\"response.canceled\"}\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"cancelled\"}}\n\n",
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"canceled\"}}\n\n",
	} {
		s := newOpenAIResponsesSSEUsageSampler()
		s.Write([]byte(stream))
		if !s.HasError() {
			t.Fatalf("Responses SSE failed to flag cancelled stream as error: %q", stream)
		}
	}

	// 5. Anthropic SSE event-typed frames without redundant JSON "type" field.
	anth := newAnthropicSSEUsageSampler()
	anth.Write([]byte("event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":77}}}\n\n"))
	anth.Write([]byte("event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"))
	if anth.Tokens() != 77 || !anth.IsComplete() {
		t.Fatalf("Anthropic event-typed SSE mismatch: tokens=%d complete=%v", anth.Tokens(), anth.IsComplete())
	}
}

func TestGeminiHasCallerAuthNilURLRegression(t *testing.T) {
	if geminiHasCallerAuth(nil) {
		t.Fatal("geminiHasCallerAuth(nil) = true")
	}
	if geminiHasCallerAuth(&http.Request{}) {
		t.Fatal("geminiHasCallerAuth(&http.Request{}) = true")
	}
	if !geminiHasCallerAuth(&http.Request{URL: &url.URL{RawQuery: "key=abc"}}) {
		t.Fatal("geminiHasCallerAuth(?key=abc) = false")
	}
}
