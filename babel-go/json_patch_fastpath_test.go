package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func assertJSONSemanticallyEqual(t *testing.T, gotRaw, wantRaw []byte) {
	t.Helper()
	var gotVal, wantVal any
	decGot := json.NewDecoder(strings.NewReader(string(gotRaw)))
	decGot.UseNumber()
	if err := decGot.Decode(&gotVal); err != nil {
		t.Fatalf("decode got JSON failed: %v\nraw=%s", err, string(gotRaw))
	}
	decWant := json.NewDecoder(strings.NewReader(string(wantRaw)))
	decWant.UseNumber()
	if err := decWant.Decode(&wantVal); err != nil {
		t.Fatalf("decode want JSON failed: %v\nraw=%s", err, string(wantRaw))
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("semantic JSON mismatch:\n got=%s\nwant=%s", string(gotRaw), string(wantRaw))
	}
}

func TestJSONPatchFastPath_DifferentialAllProtocolsAndEscapes(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		mutate  func(map[string]any)
		patches []jsonStringPatch
	}{
		{
			name: "openai_chat_escapes_unicode_numbers_preserved",
			raw:  `{"model":"gpt-4o","temperature":0.15,"max_tokens":4096,"stream":true,"messages":[{"role":"system","content":"Line1\nLine2 \"quoted\" \\\\slash <tag> & 中文🚀"},{"role":"user","content":"keep me unchanged"},{"role":"tool","tool_call_id":"call_1","content":"noisy\tlog\nline2"}],"big_float":12345678901234567890}`,
			mutate: func(p map[string]any) {
				msgs := p["messages"].([]any)
				msgs[0].(map[string]any)["content"] = "Line1 -> <ok> & 中文✨\n\"done\""
				msgs[2].(map[string]any)["content"] = "distilled log"
			},
			patches: []jsonStringPatch{
				{
					path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content")},
					oldValue: "Line1\nLine2 \"quoted\" \\\\slash <tag> & 中文🚀",
					newValue: "Line1 -> <ok> & 中文✨\n\"done\"",
				},
				{
					path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(2), jsonKeyStep("content")},
					oldValue: "noisy\tlog\nline2",
					newValue: "distilled log",
				},
			},
		},
		{
			name: "openai_responses_instructions_and_input_array",
			raw:  `{"model":"o3","instructions":"original\u003Ctag\u003E system","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"part a"},{"type":"input_text","text":"part b"}]}],"metadata":{"id":99}}`,
			mutate: func(p map[string]any) {
				p["instructions"] = "compact <tag> system"
				in := p["input"].([]any)[0].(map[string]any)["content"].([]any)
				in[1].(map[string]any)["text"] = "part b compact"
			},
			patches: []jsonStringPatch{
				{
					path:     []jsonPathStep{jsonKeyStep("instructions")},
					oldValue: "original\u003Ctag\u003E system",
					newValue: "compact <tag> system",
				},
				{
					path:     []jsonPathStep{jsonKeyStep("input"), jsonIdxStep(0), jsonKeyStep("content"), jsonIdxStep(1), jsonKeyStep("text")},
					oldValue: "part b",
					newValue: "part b compact",
				},
			},
		},
		{
			name: "anthropic_system_and_tool_result_blocks",
			raw:  `{"model":"claude-3-7-sonnet","system":[{"type":"text","text":"sys block 0"},{"type":"text","text":"sys block 1"}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"verbose tool out"}]}]}]}`,
			mutate: func(p map[string]any) {
				sys := p["system"].([]any)
				sys[0].(map[string]any)["text"] = "sys 0"
				msg := p["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
				msg["text"] = "tool out"
			},
			patches: []jsonStringPatch{
				{
					path:     []jsonPathStep{jsonKeyStep("system"), jsonIdxStep(0), jsonKeyStep("text")},
					oldValue: "sys block 0",
					newValue: "sys 0",
				},
				{
					path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content"), jsonIdxStep(0), jsonKeyStep("content"), jsonIdxStep(0), jsonKeyStep("text")},
					oldValue: "verbose tool out",
					newValue: "tool out",
				},
			},
		},
		{
			name: "gemini_system_instruction_and_contents",
			raw:  `{"systemInstruction":{"parts":[{"text":"gemini sys"}]},"contents":[{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"output":"raw result"}}},{"text":"user prompt"}]}]}`,
			mutate: func(p map[string]any) {
				si := p["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)
				si["text"] = "g sys"
				resp := p["contents"].([]any)[0].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)
				resp["output"] = "short"
			},
			patches: []jsonStringPatch{
				{
					path:     []jsonPathStep{jsonKeyStep("systemInstruction"), jsonKeyStep("parts"), jsonIdxStep(0), jsonKeyStep("text")},
					oldValue: "gemini sys",
					newValue: "g sys",
				},
				{
					path:     []jsonPathStep{jsonKeyStep("contents"), jsonIdxStep(0), jsonKeyStep("parts"), jsonIdxStep(0), jsonKeyStep("functionResponse"), jsonKeyStep("response"), jsonKeyStep("output")},
					oldValue: "raw result",
					newValue: "short",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			patched, ok := patchJSONRawBody([]byte(tc.raw), tc.patches)
			if !ok {
				t.Fatalf("patchJSONRawBody returned ok=false")
			}
			var payload map[string]any
			dec := json.NewDecoder(strings.NewReader(tc.raw))
			dec.UseNumber()
			if err := dec.Decode(&payload); err != nil {
				t.Fatalf("unmarshal input: %v", err)
			}
			tc.mutate(payload)
			marshaled, err := marshalProxyPayload(payload)
			if err != nil {
				t.Fatalf("marshalProxyPayload: %v", err)
			}
			assertJSONSemanticallyEqual(t, patched, marshaled)
			// Verify HTML characters stay unescaped in spliced output like marshalProxyPayload.
			if strings.Contains(tc.name, "openai_chat") && !strings.Contains(string(patched), "<ok> & 中文✨") {
				t.Fatalf("expected unescaped HTML chars in patched output: %s", string(patched))
			}
		})
	}
}

func TestJSONPatchFastPath_SafetyFallbacks(t *testing.T) {
	t.Run("duplicate_keys_in_traversed_object_abort", func(t *testing.T) {
		raw := []byte(`{"model":"m","messages":[{"role":"user","content":"hello"}],"model":"m2"}`)
		_, ok := patchJSONRawBody(raw, []jsonStringPatch{{
			path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content")},
			oldValue: "hello",
			newValue: "hi",
		}})
		if ok {
			t.Fatalf("expected duplicate root keys to abort fast path")
		}
	})

	t.Run("old_value_mismatch_aborts", func(t *testing.T) {
		raw := []byte(`{"messages":[{"role":"user","content":"actual text"}]}`)
		_, ok := patchJSONRawBody(raw, []jsonStringPatch{{
			path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content")},
			oldValue: "different text",
			newValue: "hi",
		}})
		if ok {
			t.Fatalf("expected oldValue mismatch to abort fast path")
		}
	})

	t.Run("non_string_leaf_aborts", func(t *testing.T) {
		raw := []byte(`{"messages":[{"role":"user","content":123}]}`)
		_, ok := patchJSONRawBody(raw, []jsonStringPatch{{
			path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content")},
			oldValue: "123",
			newValue: "hi",
		}})
		if ok {
			t.Fatalf("expected numeric leaf to abort fast path")
		}
	})
}

func buildJSONPatchBenchFixture(targetBytes int) ([]byte, map[string]any, []jsonStringPatch) {
	chunk := strings.Repeat("x", 1024)
	nHistory := targetBytes / 1100
	if nHistory < 10 {
		nHistory = 10
	}
	msgs := make([]any, 0, nHistory+2)
	sysText := "Please preserve strict deterministic formatting while summarizing project state cleanly across multiple runs."
	msgs = append(msgs, map[string]any{"role": "system", "content": sysText})
	for i := 0; i < nHistory; i++ {
		msgs = append(msgs, map[string]any{
			"role":         "tool",
			"tool_call_id": fmt.Sprintf("call_%d", i),
			"content":      chunk,
		})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "ok"})
	payload := map[string]any{
		"model":    "gpt-4o",
		"stream":   true,
		"messages": msgs,
	}
	raw, _ := marshalProxyPayload(payload)
	patches := []jsonStringPatch{{
		path:     []jsonPathStep{jsonKeyStep("messages"), jsonIdxStep(0), jsonKeyStep("content")},
		oldValue: sysText,
		newValue: "Preserve strict deterministic formatting; summarize state.",
	}}
	// Mutate payload identically for full-marshal baseline comparison.
	msgs[0].(map[string]any)["content"] = patches[0].newValue
	return raw, payload, patches
}

func BenchmarkJSONPatch_500KB(b *testing.B) {
	raw, payload, patches := buildJSONPatchBenchFixture(500 * 1024)
	b.Run("fast_path", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(raw)))
		for i := 0; i < b.N; i++ {
			out, ok := patchJSONRawBody(raw, patches)
			if !ok || len(out) == 0 {
				b.Fatalf("patch failed")
			}
		}
	})
	b.Run("full_marshal", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(raw)))
		for i := 0; i < b.N; i++ {
			out, err := marshalProxyPayload(payload)
			if err != nil || len(out) == 0 {
				b.Fatalf("marshal failed")
			}
		}
	})
}

func BenchmarkJSONPatch_2MB(b *testing.B) {
	raw, payload, patches := buildJSONPatchBenchFixture(2 * 1024 * 1024)
	b.Run("fast_path", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(raw)))
		for i := 0; i < b.N; i++ {
			out, ok := patchJSONRawBody(raw, patches)
			if !ok || len(out) == 0 {
				b.Fatalf("patch failed")
			}
		}
	})
	b.Run("full_marshal", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(raw)))
		for i := 0; i < b.N; i++ {
			out, err := marshalProxyPayload(payload)
			if err != nil || len(out) == 0 {
				b.Fatalf("marshal failed")
			}
		}
	})
}
