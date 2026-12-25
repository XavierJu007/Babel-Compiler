package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func buildDeltaTestFileLines(prefix string, count int) []string {
	lines := make([]string, 0, count)
	lines = append(lines, "package router")
	lines = append(lines, "")
	lines = append(lines, `import (`)
	lines = append(lines, `	"context"`)
	lines = append(lines, `	"fmt"`)
	lines = append(lines, `	"net/http"`)
	lines = append(lines, `)`)
	lines = append(lines, "")
	fnNum := 1
	for len(lines)+6 <= count-1 {
		lines = append(lines, fmt.Sprintf("func %sHandler%03d(ctx context.Context, w http.ResponseWriter, req *http.Request) error {", prefix, fnNum))
		lines = append(lines, fmt.Sprintf("\treqID := req.Header.Get(\"X-Request-ID-%s-%03d\")", prefix, fnNum))
		lines = append(lines, fmt.Sprintf("\tif reqID == \"\" { return fmt.Errorf(\"missing request id for %s_%03d\") }", prefix, fnNum))
		lines = append(lines, fmt.Sprintf("\tw.Header().Set(\"X-Step-%03d\", reqID)", fnNum))
		lines = append(lines, fmt.Sprintf("\treturn validateStep%s%03d(ctx, reqID, req.URL.Path)", prefix, fnNum))
		lines = append(lines, "}")
		fnNum++
	}
	for len(lines) < count-1 {
		lines = append(lines, fmt.Sprintf("// trailing comment %s line %d", prefix, len(lines)+1))
	}
	lines = append(lines, "// eof "+prefix)
	return lines
}

func formatDeltaTestLines(lines []string, startLine int, style string) string {
	var b strings.Builder
	for i, l := range lines {
		ln := startLine + i
		if i > 0 {
			b.WriteByte('\n')
		}
		switch style {
		case "arrow":
			fmt.Fprintf(&b, "%6d→%s", ln, l)
		case "colon":
			fmt.Fprintf(&b, "%d: %s", ln, l)
		case "tab":
			fmt.Fprintf(&b, "%d\t%s", ln, l)
		case "pipe":
			fmt.Fprintf(&b, "%4d | %s", ln, l)
		default:
			b.WriteString(l)
		}
	}
	return b.String()
}

func TestToolCallFileTargetIndexAndArgParsing(t *testing.T) {
	recognized := []string{
		"read_file", "Read", "view_file", "read", "get_file_contents",
		"open_file", "read_file_lines", "read_text_file", "fs_read",
		"filesystem.read_file", "mcp__filesystem__read_file", "mcp__fs__read_text_file",
	}
	for _, name := range recognized {
		if !isFileReadToolName(name) {
			t.Fatalf("expected %q to be recognized as file-read tool", name)
		}
	}
	rejected := []string{"", "write_file", "edit_file", "Edit", "Bash", "Grep", "list_dir", "read_directory"}
	for _, name := range rejected {
		if isFileReadToolName(name) {
			t.Fatalf("expected %q NOT to be recognized as file-read tool", name)
		}
	}

	// JSON string args + offset/limit
	tgt, ok := parseFileReadTargetFromArgs("read_file", `{"path":"./src/router.ts","offset":200,"limit":80}`)
	if !ok || tgt.Path != "src/router.ts" || tgt.StartLine != 200 || tgt.EndLine != 279 {
		t.Fatalf("unexpected offset/limit parse: ok=%v tgt=%+v", ok, tgt)
	}

	// Map args + AbsolutePath + StartLine/EndLine
	tgt2, ok2 := parseFileReadTargetFromArgs("view_file", map[string]any{
		"AbsolutePath": `C:\repo\babel-go\server.go`,
		"StartLine":    float64(10),
		"EndLine":      float64(45),
	})
	if !ok2 || tgt2.Path != "C:/repo/babel-go/server.go" || tgt2.StartLine != 10 || tgt2.EndLine != 45 {
		t.Fatalf("unexpected AbsolutePath parse: ok=%v tgt=%+v", ok2, tgt2)
	}

	// Alternate path keys + string-encoded line numbers
	for _, key := range []string{"file_path", "target_file", "filepath", "filename", "file"} {
		g, okK := parseFileReadTargetFromArgs("Read", map[string]any{
			key:          "pkg/auth.go",
			"line_start": "15",
			"line_end":   "60",
		})
		if !okK || g.Path != "pkg/auth.go" || g.StartLine != 15 || g.EndLine != 60 {
			t.Fatalf("key %q failed: ok=%v tgt=%+v", key, okK, g)
		}
	}

	// Reject empty and globs
	for _, bad := range []string{"", "   ", "src/*.go", "src/foo?.go", "src/dir/"} {
		if _, okBad := parseFileReadTargetFromArgs("Read", map[string]any{"file_path": bad}); okBad {
			t.Fatalf("expected bad path %q rejected", bad)
		}
	}

	// Call-ID lookup + ID-less FIFO fallback (including sync across an invalid middle call)
	idx := newToolCallFileTargetIndex()
	idx.recordCall("id_1", "Read", map[string]any{"file_path": "a.go", "offset": 1, "limit": 50})
	idx.recordCall("", "read_file", map[string]any{"path": "fifo_1.go"})
	idx.recordCall("", "read_file", map[string]any{"path": "*.glob"}) // invalid, preserves FIFO slot
	idx.recordCall("", "read_file", map[string]any{"path": "fifo_3.go"})

	if got := idx.lookup("id_1", "Read"); got.Path != "a.go" || got.StartLine != 1 || got.EndLine != 50 {
		t.Fatalf("callID lookup mismatch: %+v", got)
	}
	if got := idx.lookup("", "read_file"); got.Path != "fifo_1.go" {
		t.Fatalf("FIFO #1 mismatch: %+v", got)
	}
	if got := idx.lookup("", "read_file"); got.Path != "" {
		t.Fatalf("FIFO #2 (invalid glob slot) should be empty, got %+v", got)
	}
	if got := idx.lookup("", "read_file"); got.Path != "fifo_3.go" {
		t.Fatalf("FIFO #3 mismatch: %+v", got)
	}
}

func TestProxyFileReadDeltaAllFourProtocolsEpochAndAggressive(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_delta", "type": "message", "role": "assistant",
				"content": []map[string]any{{"type": "text", "text": "ok"}},
				"usage":   map[string]any{"input_tokens": 120, "output_tokens": 4},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/responses"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "resp_delta", "status": "completed",
				"output": []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "ok"}}}},
				"usage":  map[string]any{"input_tokens": 120, "output_tokens": 4},
			})
		case strings.Contains(r.URL.Path, ":generateContent"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates":    []map[string]any{{"content": map[string]any{"role": "model", "parts": []map[string]any{{"text": "ok"}}}}},
				"usageMetadata": map[string]any{"promptTokenCount": 120, "candidatesTokenCount": 4},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
				"usage":   map[string]any{"prompt_tokens": 120},
			})
		}
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "delta_e2e",
		Profiles: map[string]Profile{
			"delta_e2e": {
				Name:              "delta_e2e",
				UpstreamURL:       upstream.URL,
				UpstreamOpenAI:    upstream.URL,
				UpstreamAnthropic: upstream.URL,
				UpstreamGemini:    upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()

	v1 := buildDeltaTestFileLines("Server", 120)
	v2 := make([]string, 0, 123)
	v2 = append(v2, v1[:50]...)
	v2 = append(v2,
		"	// inserted guard line 1",
		"	// inserted guard line 2",
		"	// inserted guard line 3",
	)
	v2 = append(v2, v1[50:]...)
	v3 := append([]string(nil), v2...)
	v3[25] = "func ServerHandler026Patched(ctx context.Context, w http.ResponseWriter) error { return nil }"
	subV2 := v2[9:45] // lines 10..45 unchanged from v2

	readV1 := formatDeltaTestLines(v1, 1, "arrow")
	readV2 := formatDeltaTestLines(v2, 1, "arrow")
	readSub := formatDeltaTestLines(subV2, 10, "arrow")
	readV3 := formatDeltaTestLines(v3, 1, "arrow")

	t.Run("anthropic_balanced_epoch_reread_cycle_and_prefix_stability", func(t *testing.T) {
		resetToolResultMemoCache()
		clearProxyLogs()
		proxyMetrics.toolResultDistilledTotal.Store(0)
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		type toolTurnSpec struct {
			name  string
			input map[string]any
			out   string
		}
		allTurns := []toolTurnSpec{
			{"Read", map[string]any{"file_path": "babel-go/server.go"}, readV1},
			{"Grep", map[string]any{"pattern": "ServerHandler"}, "babel-go/server.go:50: match found in server handler pipeline"},
			{"Edit", map[string]any{"file_path": "babel-go/server.go"}, "Applied 3 inserted lines at line 51 in babel-go/server.go"},
			{"Read", map[string]any{"file_path": "babel-go/server.go"}, readV2},
			{"Bash", map[string]any{"command": "go test ./..."}, "ok github.com/XavierJu007/Babel-Compiler/babel-go 1.2s"},
			{"Read", map[string]any{"file_path": "babel-go/server.go", "offset": 10, "limit": 36}, readSub},
			{"Edit", map[string]any{"file_path": "babel-go/server.go"}, "Patched ServerHandler026 in babel-go/server.go"},
			{"Read", map[string]any{"file_path": "babel-go/server.go"}, readV3},
			{"Read", map[string]any{"file_path": "babel-go/other.go"}, formatDeltaTestLines(buildDeltaTestFileLines("Other", 30), 1, "arrow")},
		}

		sendAnthropic := func(n int) ([]string, http.Header) {
			msgs := make([]any, 0, n*2)
			for i := 0; i < n; i++ {
				cid := fmt.Sprintf("anth_%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": cid, "name": allTurns[i].name, "input": allTurns[i].input}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": cid, "content": allTurns[i].out}}},
				)
			}
			raw, _ := json.Marshal(map[string]any{
				"model":      "claude-sonnet-4-5",
				"max_tokens": 64,
				"system":     []any{map[string]any{"type": "text", "text": "You are a coding assistant.", "cache_control": map[string]any{"type": "ephemeral"}}},
				"messages":   msgs,
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", "ant-key")
			rec := httptest.NewRecorder()
			anthropicProxyHandler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("anthropic turn %d status=%d body=%s", n, rec.Code, rec.Body.String())
			}
			var out []string
			for _, m := range captured["messages"].([]any) {
				mm := m.(map[string]any)
				if mm["role"] == "user" {
					out = append(out, mm["content"].([]any)[0].(map[string]any)["content"].(string))
				}
			}
			return out, rec.Header()
		}

		out5, _ := sendAnthropic(5)
		out9, hdr9 := sendAnthropic(9)

		// Epoch 1 prefix stability (turns 0..3 MUST stay 100% byte-identical across turns 5 -> 9).
		for i := 0; i < 4; i++ {
			if out9[i] != out5[i] {
				t.Fatalf("Anthropic Epoch 1 prefix stability violated at idx %d:\nT5=%q\nT9=%q", i, out5[i], out9[i])
			}
		}
		// Turn 1 folded into superseded_read pointing to Turn 4 (+3/-0).
		if !strings.Contains(out9[0], "[Babel 过期文件读取已折叠：babel-go/server.go:1-120") ||
			!strings.Contains(out9[0], "turn=4") || !strings.Contains(out9[0], "+3/-0") {
			t.Fatalf("expected Turn 1 superseded by Turn 4, got:\n%s", out9[0])
		}
		// Turn 4 is a large (>2000 runes) historical read referenced only by superseded_read,
		// so it remains free to distill (stacking superseded collapse + distillation for max savings).
		if len(out9[3]) >= len(readV2) {
			t.Fatalf("expected large historical Turn 4 to distill instead of locking full 4.8KB verbatim (got %d vs %d)", len(out9[3]), len(readV2))
		}
		// Epoch 2 Turn 6 (sub-range L10-45) is superseded by same-epoch full read Turn 8.
		if !strings.Contains(out9[5], "[Babel 过期文件读取已折叠：babel-go/server.go:10-45") ||
			!strings.Contains(out9[5], "turn=8") {
			t.Fatalf("expected Epoch 2 Turn 6 superseded by Turn 8, got:\n%s", out9[5])
		}
		// Epoch 2 Turn 8 (v3) also distills instead of remaining raw.
		if len(out9[7]) >= len(readV3) {
			t.Fatalf("expected Epoch 2 Turn 8 to compact/distill (got %d vs %d)", len(out9[7]), len(readV3))
		}
		// Turn 9 (keep_recent) verbatim.
		if out9[8] != allTurns[8].out {
			t.Fatalf("expected keep_recent Turn 9 verbatim")
		}

		// Verify saved tokens and strategies recorded in ProxyLogs.
		saved9, _ := strconv.Atoi(hdr9.Get("X-Babel-Saved-Tokens"))
		if saved9 <= 1200 {
			t.Fatalf("expected stacked superseded+distill savings >1200 tok on Anthropic re-read cycle, got %d", saved9)
		}
		logsMutex.RLock()
		sawSuperseded := false
		for _, l := range proxyLogs {
			if l.Strategy == "superseded_read" {
				sawSuperseded = true
			}
		}
		logsMutex.RUnlock()
		if !sawSuperseded {
			t.Fatalf("expected superseded_read in proxyLogs")
		}
		if proxyMetrics.toolResultDistilledTotal.Load() == 0 {
			t.Fatalf("expected superseded_read (distilled=true) to increment toolResultDistilledTotal")
		}
	})

	t.Run("anthropic_cached_prefix_lossless_unified_delta_zero_distill_counter", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyMetrics.toolResultDistilledTotal.Store(0)
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		// Turn 1 is behind cache_control (ImmutableAnchorOnly).
		// Turns 2..5 form Epoch 1 (Turn 2 re-reads same file with +3 lines, Turns 3..5 are noise).
		// Turn 6 is keep_recent.
		msgs := []any{
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc1", "name": "Read", "input": map[string]any{"file_path": "babel-go/server.go"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc1", "content": []any{
				map[string]any{"type": "text", "text": readV1, "cache_control": map[string]any{"type": "ephemeral"}},
			}}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc2", "name": "Read", "input": map[string]any{"file_path": "babel-go/server.go"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc2", "content": readV2}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc3", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc3", "content": "ok step 3"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc4", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc4", "content": "ok step 4"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc5", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc5", "content": "ok step 5"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "cc6", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "cc6", "content": "ok step 6"}}},
		}
		raw, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 64, "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "ant-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		gotMsgs := captured["messages"].([]any)
		gotT1 := gotMsgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		gotT2 := gotMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		if gotT1 != readV1 {
			t.Fatalf("CRITICAL: cache_control prefix Turn 1 was mutated!")
		}
		if !strings.Contains(gotT2, "[Babel 跨轮文件增量：babel-go/server.go") || !strings.Contains(gotT2, "+3/-0") {
			t.Fatalf("expected lossless unified_delta for Turn 2 against frozen Turn 1, got:\n%s", gotT2)
		}
		if dist := proxyMetrics.toolResultDistilledTotal.Load(); dist != 0 {
			t.Fatalf("lossless unified_delta MUST NOT increment toolResultDistilledTotal, got %d", dist)
		}
	})

	t.Run("openai_chat_aggressive_superseded_and_non_overlapping_guard", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyPolicyMu.Lock()
		proxyCompressToolResults = true
		proxySkipCacheControl = true
		proxyLocalFastPath = true
		proxyToolResultKeepRecent = 1
		proxyToolResultDistill = "aggressive"
		proxyAsyncWarmup = false
		proxyPolicyMu.Unlock()

		farRange := formatDeltaTestLines(buildDeltaTestFileLines("Far", 80), 300, "colon")
		raw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "o1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"src/router.ts","offset":1,"limit":140}`}}}},
				map[string]any{"role": "tool", "tool_call_id": "o1", "content": formatDeltaTestLines(v1, 1, "colon")},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "o2", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"src/router.ts","offset":300,"limit":80}`}}}},
				map[string]any{"role": "tool", "tool_call_id": "o2", "content": farRange},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "o3", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"src/router.ts","offset":1,"limit":140}`}}}},
				map[string]any{"role": "tool", "tool_call_id": "o3", "content": formatDeltaTestLines(v2, 1, "colon")},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("openai aggressive status=%d body=%s", rec.Code, rec.Body.String())
		}
		msgs := captured["messages"].([]any)
		out1 := msgs[1].(map[string]any)["content"].(string)
		out2 := msgs[3].(map[string]any)["content"].(string)
		out3 := msgs[5].(map[string]any)["content"].(string)

		if !strings.Contains(out1, "[Babel 过期文件读取已折叠：src/router.ts:1-120") || !strings.Contains(out1, "+3/-0") {
			t.Fatalf("expected OpenAI Turn 1 superseded by Turn 3, got:\n%s", out1)
		}
		if strings.Contains(out2, "过期文件读取已折叠") || strings.Contains(out2, "跨轮文件") {
			t.Fatalf("non-overlapping L300-379 read MUST NOT be collapsed:\n%s", out2)
		}
		if out3 != formatDeltaTestLines(v2, 1, "colon") {
			t.Fatalf("newest keep_recent Turn 3 MUST stay verbatim")
		}
	})

	t.Run("openai_responses_function_call_and_mcp_call", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyPolicyMu.Lock()
		proxyCompressToolResults = true
		proxySkipCacheControl = true
		proxyLocalFastPath = true
		proxyToolResultKeepRecent = 1
		proxyToolResultDistill = "aggressive"
		proxyAsyncWarmup = false
		proxyPolicyMu.Unlock()

		nonOverlap := formatDeltaTestLines(buildDeltaTestFileLines("Tail", 80), 200, "tab")
		raw, _ := json.Marshal(map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "r1", "name": "read_file", "arguments": `{"path":"src/router.ts","offset":1,"limit":140}`},
				map[string]any{"type": "function_call_output", "call_id": "r1", "output": formatDeltaTestLines(v1, 1, "tab")},
				map[string]any{"type": "function_call", "call_id": "r2", "name": "read_file", "arguments": `{"path":"src/router.ts","offset":200,"limit":80}`},
				map[string]any{"type": "function_call_output", "call_id": "r2", "output": nonOverlap},
				map[string]any{"type": "mcp_call", "id": "mcp1", "server_label": "filesystem", "name": "read_file", "arguments": `{"path":"src/router.ts","offset":1,"limit":140}`, "output": formatDeltaTestLines(v2, 1, "tab")},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("responses status=%d body=%s", rec.Code, rec.Body.String())
		}
		inputs := captured["input"].([]any)
		out1 := inputs[1].(map[string]any)["output"].(string)
		out2 := inputs[3].(map[string]any)["output"].(string)
		out3 := inputs[4].(map[string]any)["output"].(string)

		if !strings.Contains(out1, "[Babel 过期文件读取已折叠：src/router.ts:1-120") || !strings.Contains(out1, "+3/-0") {
			t.Fatalf("expected Responses Turn 1 superseded by mcp_call Turn 3, got:\n%s", out1)
		}
		if strings.Contains(out2, "过期文件读取已折叠") || strings.Contains(out2, "跨轮文件") {
			t.Fatalf("Responses non-overlapping L200-279 MUST NOT be collapsed:\n%s", out2)
		}
		if out3 != formatDeltaTestLines(v2, 1, "tab") {
			t.Fatalf("Responses keep_recent mcp_call Turn 3 MUST stay verbatim")
		}
	})

	t.Run("gemini_legacy_fifo_without_id_and_thought_signature_guard", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyPolicyMu.Lock()
		proxyCompressToolResults = true
		proxySkipCacheControl = true
		proxyLocalFastPath = true
		proxyToolResultKeepRecent = 1
		proxyToolResultDistill = "aggressive"
		proxyAsyncWarmup = false
		proxyPolicyMu.Unlock()

		// Legacy Gemini calls WITHOUT "id" field — relies on FIFO toolName lookup!
		vSigned := append([]string(nil), v1...)
		vSigned[20] = "\t// signed intermediate version"
		signedPipe := formatDeltaTestLines(vSigned, 1, "pipe")

		raw, _ := json.Marshal(map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{"path": "pkg/api.go"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": formatDeltaTestLines(v1, 1, "pipe")}}}}},
				// Signed part (thoughtSignature) MUST remain immutable even if superseded by Turn 3!
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{"path": "pkg/api.go"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"thoughtSignature": "sig-immutable-1", "functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": signedPipe}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{"path": "pkg/api.go"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": formatDeltaTestLines(v2, 1, "pipe")}}}}},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", "gem-key")
		rec := httptest.NewRecorder()
		geminiRouteHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("gemini status=%d body=%s", rec.Code, rec.Body.String())
		}
		contents := captured["contents"].([]any)
		gOut1 := contents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		gOut2 := contents[3].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		gOut3 := contents[5].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)

		if !strings.Contains(gOut1, "[Babel 过期文件读取已折叠：pkg/api.go:1-120") || !strings.Contains(gOut1, "+3/-0") {
			t.Fatalf("expected Gemini FIFO Turn 1 superseded by Turn 3, got:\n%s", gOut1)
		}
		if gOut2 != signedPipe {
			t.Fatalf("CRITICAL: Gemini thoughtSignature part MUST stay 100%% immutable!")
		}
		if gOut3 != formatDeltaTestLines(v2, 1, "pipe") {
			t.Fatalf("Gemini keep_recent Turn 3 MUST stay verbatim")
		}
	})

	t.Run("local_only_and_distill_off_stay_100_percent_untouched", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetLocalOnly); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		raw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "l1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"babel-go/server.go"}`}}}},
				map[string]any{"role": "tool", "tool_call_id": "l1", "content": readV1},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "l2", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"babel-go/server.go"}`}}}},
				map[string]any{"role": "tool", "tool_call_id": "l2", "content": readV2},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("local_only status=%d body=%s", rec.Code, rec.Body.String())
		}
		msgs := captured["messages"].([]any)
		out1 := msgs[1].(map[string]any)["content"].(string)
		if strings.Contains(out1, "过期文件读取") || strings.Contains(out1, "跨轮文件") {
			t.Fatalf("local_only (tool_result_distill=off) MUST NOT run file-read delta/supersession:\n%s", out1)
		}
	})

	t.Run("xml_reminder_trailer_composes_with_file_read_delta", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		reminder := "<system-reminder>\n" + strings.Repeat("Always verify repository invariants and safety checks before editing production code. ", 4) + "\n</system-reminder>"
		msgs := []any{
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x1", "name": "Read", "input": map[string]any{"file_path": "babel-go/server.go"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x1", "content": []any{
				map[string]any{"type": "text", "text": readV1 + "\n" + reminder, "cache_control": map[string]any{"type": "ephemeral"}},
			}}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x2", "name": "Read", "input": map[string]any{"file_path": "babel-go/server.go"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x2", "content": readV2 + "\n" + reminder}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x3", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x3", "content": "ok 3"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x4", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x4", "content": "ok 4"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x5", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x5", "content": "ok 5"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "x6", "name": "Bash", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x6", "content": "ok 6"}}},
		}
		raw, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 64, "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "ant-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("xml+delta status=%d body=%s", rec.Code, rec.Body.String())
		}
		gotMsgs := captured["messages"].([]any)
		gotT2 := gotMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		if !strings.Contains(gotT2, "[Babel 跨轮文件增量：babel-go/server.go") ||
			!strings.Contains(gotT2, "[Babel deduplicated identical <system-reminder>") {
			t.Fatalf("expected BOTH file_read_delta and XML reminder dedup on Turn 2, got:\n%s", gotT2)
		}
	})

	t.Run("revoked_code_block_anchor_no_dangling_cross_epoch_ref", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		// Short (<2000 runes) file so code_block_dedup initially treats Turn 1 as non-distilling verbatim,
		// then file_read_delta folds Turn 1 into superseded_read -> Turn 1 MUST be revoked from code_block_dedup
		// so Epoch 2 Turn 5 (reverting to v1) NEVER emits a dangling [babel-ref: ... shown verbatim in turn 1]!
		short1 := buildDeltaTestFileLines("Short", 28)
		short2 := append([]string(nil), short1...)
		short2 = append(short2[:10], append([]string{"// added line"}, short2[10:]...)...)
		txtS1 := formatDeltaTestLines(short1, 1, "arrow")
		txtS2 := formatDeltaTestLines(short2, 1, "arrow")

		turns := []struct {
			name, args, out string
		}{
			{"Read", `{"file_path":"short.go"}`, txtS1}, // Epoch 1 Turn 1 -> superseded by Turn 4!
			{"Bash", `{}`, "ok 2"},
			{"Bash", `{}`, "ok 3"},
			{"Read", `{"file_path":"short.go"}`, txtS2}, // Epoch 1 Turn 4 -> verbatim anchor!
			{"Read", `{"file_path":"short.go"}`, txtS1}, // Epoch 2 Turn 5 -> reverted to v1!
			{"Bash", `{}`, "ok 6"},
			{"Bash", `{}`, "ok 7"},
			{"Bash", `{}`, "ok 8"},
			{"Bash", `{}`, "ok 9"}, // keep_recent
		}
		msgs := make([]any, 0, len(turns)*2)
		for i, tr := range turns {
			cid := fmt.Sprintf("rev_%d", i+1)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": tr.name, "arguments": tr.args}}}},
				map[string]any{"role": "tool", "tool_call_id": cid, "content": tr.out},
			)
		}
		raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("revocation test status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out []string
		for _, m := range captured["messages"].([]any) {
			mm := m.(map[string]any)
			if mm["role"] == "tool" {
				out = append(out, mm["content"].(string))
			}
		}
		if !strings.Contains(out[0], "[Babel 过期文件读取已折叠：short.go") {
			t.Fatalf("expected Epoch 1 Turn 1 folded into superseded stub, got:\n%s", out[0])
		}
		if strings.Contains(out[4], "shown verbatim in turn 1") {
			t.Fatalf("CRITICAL DANGLING REF: Epoch 2 Turn 5 pointed code-block ref to superseded Turn 1:\n%s", out[4])
		}
		if !strings.Contains(out[4], "[Babel 跨轮文件增量：short.go") || !strings.Contains(out[4], "turn=4") {
			t.Fatalf("expected Epoch 2 Turn 5 unified_delta pointing to verbatim Turn 4, got:\n%s", out[4])
		}
	})

	t.Run("gemini_snake_case_with_id_and_unnumbered_subrange_ref", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatal(err)
		}
		proxyPolicyMu.Lock()
		proxyToolResultKeepRecent = 1
		proxyPolicyMu.Unlock()

		// Use a compact (<2000 runes) unnumbered file so Epoch 1 Turn 4 is naturally
		// non-distillable verbatim and safely promoted as an Epoch 2 subrange_ref anchor.
		smallV1 := buildDeltaTestFileLines("Small", 32)
		smallV2 := append(append(append([]string(nil), smallV1[:15]...),
			"func SmallInserted1() string { return \"gem-v2-a\" }",
			"func SmallInserted2() string { return \"gem-v2-b\" }",
		), smallV1[15:]...)
		rawV1 := strings.Join(smallV1, "\n")
		rawSub := strings.Join(smallV1[4:24], "\n")
		rawV2 := strings.Join(smallV2, "\n")

		raw, _ := json.Marshal(map[string]any{
			"contents": []any{
				// Epoch 1: Turn 1 (v1), Turn 2 (v1 subrange L5-24 unnumbered), Turn 3 (noise), Turn 4 (v2 <2000 runes)
				// Turn 4 supersedes Turn 1 & Turn 2 in Epoch 1 and is naturally verbatim (non-distillable)!
				// Epoch 2: Turn 5 (v2 subrange L5-24 unnumbered) -> subrange_ref pointing back to Turn 4!
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g1", "name": "read_file", "args": map[string]any{"path": "pkg/raw.go"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g1", "name": "read_file", "response": map[string]any{"output": rawV1}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g2", "name": "read_file", "args": map[string]any{"path": "pkg/raw.go", "offset": 5, "limit": 20}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g2", "name": "read_file", "response": map[string]any{"output": rawSub}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g3", "name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g3", "name": "bash", "response": map[string]any{"output": "ok 3"}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g4", "name": "read_file", "args": map[string]any{"path": "pkg/raw.go"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g4", "name": "read_file", "response": map[string]any{"output": rawV2}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g5", "name": "read_file", "args": map[string]any{"path": "pkg/raw.go", "offset": 5, "limit": 20}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g5", "name": "read_file", "response": map[string]any{"output": strings.Join(smallV2[4:24], "\n")}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g6", "name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g6", "name": "bash", "response": map[string]any{"output": "ok 6"}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g7", "name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g7", "name": "bash", "response": map[string]any{"output": "ok 7"}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g8", "name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g8", "name": "bash", "response": map[string]any{"output": "ok 8"}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"function_call": map[string]any{"id": "g9", "name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"id": "g9", "name": "bash", "response": map[string]any{"output": "ok 9"}}}}},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", "gem-key")
		rec := httptest.NewRecorder()
		geminiRouteHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("gemini snake_case status=%d body=%s", rec.Code, rec.Body.String())
		}
		contents := captured["contents"].([]any)
		getGemOut := func(contentIdx int) string {
			return contents[contentIdx].(map[string]any)["parts"].([]any)[0].(map[string]any)["function_response"].(map[string]any)["response"].(map[string]any)["output"].(string)
		}
		if !strings.Contains(getGemOut(1), "[Babel 过期文件读取已折叠：pkg/raw.go:1-32") {
			t.Fatalf("expected Gemini Turn 1 superseded, got:\n%s", getGemOut(1))
		}
		if getGemOut(7) != rawV2 {
			t.Fatalf("expected non-distillable Gemini Turn 4 anchor kept verbatim")
		}
		if !strings.Contains(getGemOut(9), "[Babel 跨轮文件引用：pkg/raw.go:5-24") || !strings.Contains(getGemOut(9), "turn=4") {
			t.Fatalf("expected Gemini Epoch 2 Turn 5 unnumbered subrange_ref -> Turn 4, got:\n%s", getGemOut(9))
		}
	})
}

func FuzzParseFileReadTargetFromArgs(f *testing.F) {
	f.Add("Read", `{"file_path":"babel-go/server.go","offset":10,"limit":36}`)
	f.Add("read_file", `{"path":"./src/router.ts","start_line":1,"end_line":140}`)
	f.Add("view_file", `{"AbsolutePath":"C:\\repo\\a.go","StartLine":50,"EndLine":10}`)
	f.Add("mcp__fs__read_file", `{"path":"*.go"}`)
	f.Fuzz(func(t *testing.T, toolName, rawJSON string) {
		if len(toolName) > 256 || len(rawJSON) > 4096 {
			return
		}
		tgt, ok := parseFileReadTargetFromArgs(toolName, rawJSON)
		if !ok {
			return
		}
		if tgt.Path == "" || strings.ContainsAny(tgt.Path, "*?\n\r\x00") {
			t.Fatalf("invalid normalized path %q from (%q, %q)", tgt.Path, toolName, rawJSON)
		}
		if tgt.StartLine < 0 || tgt.EndLine < 0 {
			t.Fatalf("negative line bounds: %+v", tgt)
		}
		if tgt.StartLine > 0 && tgt.EndLine > 0 && tgt.EndLine < tgt.StartLine {
			t.Fatalf("inverted line bounds: %+v", tgt)
		}
	})
}

func TestFileReadArgParsingExtendedRangesOverflowAndDisqualifiers(t *testing.T) {
	// head -> 1..head
	if tgt, ok := parseFileReadTargetFromArgs("mcp__filesystem__read_text_file", `{"path":"babel-go/server.go","head":40}`); !ok || tgt.Path != "babel-go/server.go" || tgt.StartLine != 1 || tgt.EndLine != 40 {
		t.Fatalf("head parse mismatch: ok=%v tgt=%+v", ok, tgt)
	}
	// view_range [start, end] and [start, -1]
	if tgt, ok := parseFileReadTargetFromArgs("view_file", `{"path":"babel-go/server.go","view_range":[10,50]}`); !ok || tgt.StartLine != 10 || tgt.EndLine != 50 {
		t.Fatalf("view_range [10,50] mismatch: ok=%v tgt=%+v", ok, tgt)
	}
	if tgt, ok := parseFileReadTargetFromArgs("view_file", `{"path":"babel-go/server.go","view_range":[10,-1]}`); !ok || tgt.StartLine != 10 || tgt.EndLine != 0 {
		t.Fatalf("view_range [10,-1] mismatch: ok=%v tgt=%+v", ok, tgt)
	}
	// start/end and from_line/to_line
	if tgt, ok := parseFileReadTargetFromArgs("read_file_lines", `{"path":"a.go","start":5,"end":25}`); !ok || tgt.StartLine != 5 || tgt.EndLine != 25 {
		t.Fatalf("start/end mismatch: ok=%v tgt=%+v", ok, tgt)
	}
	if tgt, ok := parseFileReadTargetFromArgs("read_file_lines", `{"path":"a.go","from_line":12,"to_line":30}`); !ok || tgt.StartLine != 12 || tgt.EndLine != 30 {
		t.Fatalf("from_line/to_line mismatch: ok=%v tgt=%+v", ok, tgt)
	}
	// Null optional args remain valid full-file reads.
	if tgt, ok := parseFileReadTargetFromArgs("read_text_file", `{"path":"a.go","head":null,"tail":null}`); !ok || tgt.StartLine != 0 || tgt.EndLine != 0 {
		t.Fatalf("null optional range keys should stay valid full-file read: ok=%v tgt=%+v", ok, tgt)
	}
	// Non-offset/tail/filter keys must fail closed (ok=false).
	disqualifying := []map[string]any{
		{"path": "a.go", "tail": 40},
		{"path": "a.go", "max_lines": 50},
		{"path": "a.go", "pattern": "func Foo"},
		{"path": "a.go", "symbol": "Server"},
		{"path": "a.go", "grep": "TODO"},
		{"path": "a.go", "query": "auth"},
		{"path": "a.go", "regex": "^func "},
		// Signed overflow / >1e9 caps on string & int args must fail closed.
		{"path": "a.go", "offset": "9223372036854775807", "limit": "10"},
		{"path": "a.go", "offset": 1_000_000_001, "limit": 10},
		{"path": "a.go", "limit": 2_000_000_000},
		{"path": "a.go", "view_range": []any{float64(50), float64(10)}},
	}
	for i, args := range disqualifying {
		if tgt, ok := parseFileReadTargetFromArgs("mcp__filesystem__read_text_file", args); ok {
			t.Fatalf("case %d (%v) should have returned ok=false, got %+v", i, args, tgt)
		}
	}
}

func TestProxyMCPReadTextFileHeadVsTailNeverCollapses(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 120},
		})
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "mcp_delta",
		Profiles: map[string]Profile{
			"mcp_delta": {
				Name:           "mcp_delta",
				UpstreamURL:    upstream.URL,
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyToolResultKeepRecent = 1
	proxyToolResultDistill = "aggressive"
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	full := buildDeltaTestFileLines("Server", 440)
	head40 := strings.Join(full[:40], "\n")
	tail40 := strings.Join(full[400:440], "\n")

	raw, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "m1", "type": "function",
				"function": map[string]any{"name": "mcp__filesystem__read_text_file", "arguments": `{"path":"babel-go/server.go","head":40}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "m1", "content": head40},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "m2", "type": "function",
				"function": map[string]any{"name": "mcp__filesystem__read_text_file", "arguments": `{"path":"babel-go/server.go","tail":40}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "m2", "content": tail40},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-key")
	rec := httptest.NewRecorder()
	openAIProxyHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	msgs := captured["messages"].([]any)
	outHead := msgs[1].(map[string]any)["content"].(string)
	outTail := msgs[3].(map[string]any)["content"].(string)

	if strings.Contains(outHead, "过期文件读取已折叠") || strings.Contains(outHead, "跨轮文件") {
		t.Fatalf("MCP read_text_file head:40 MUST NOT be collapsed by tail:40:\n%s", outHead)
	}
	if !strings.Contains(outHead, "ServerHandler001") {
		t.Fatalf("head:40 content was lost:\n%s", outHead)
	}
	if outTail != tail40 {
		t.Fatalf("keep_recent tail:40 should stay verbatim")
	}
}
