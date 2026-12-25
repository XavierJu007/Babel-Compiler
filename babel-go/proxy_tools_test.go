package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

func TestProxyToolsDirListAndGitDiffTargetParsing(t *testing.T) {
	// Shell directory listing & tree commands
	for _, cmd := range []string{
		"tree src",
		"find internal",
		"ls -R babel-go",
		"ls -la babel-go",
		"rg --files internal",
		"fd . internal",
	} {
		tgt, ok := parseCommandTargetFromArgs("Bash", map[string]any{"command": cmd})
		if !ok || tgt.Kind != compression.CmdKindDirList {
			t.Fatalf("expected Bash %q parsed as dir_list, got ok=%v tgt=%+v", cmd, ok, tgt)
		}
	}

	// MCP directory listing tools (including empty `{}` args!)
	for _, tc := range []struct {
		tool string
		args any
	}{
		{"list_dir", `{}`},
		{"mcp__fs__list_directory", map[string]any{"path": "internal/compression"}},
		{"mcp__fs__directory_tree", map[string]any{"path": "internal"}},
		{"fs.list_files", map[string]any{"directory": "babel-go"}},
	} {
		tgt, ok := parseCommandTargetFromArgs(tc.tool, tc.args)
		if !ok || tgt.Kind != compression.CmdKindDirList {
			t.Fatalf("expected %s parsed as dir_list, got ok=%v tgt=%+v", tc.tool, ok, tgt)
		}
	}

	// MCP git_diff tool (including empty `{}` args)
	gd, okGD := parseCommandTargetFromArgs("mcp__git__git_diff", `{}`)
	if !okGD || gd.Kind != compression.CmdKindGitDiff {
		t.Fatalf("expected mcp__git__git_diff parsed as git_diff, got ok=%v tgt=%+v", okGD, gd)
	}

	// Mutating commands MUST be rejected
	for _, bad := range []string{
		"git apply patch.diff",
		"git commit -m 'update'",
		"rm -rf dist/",
		"mv a.go b.go",
		"cp a.go b.go",
		"find . -delete",
		"find . -exec rm {} ;",
		"fd -x rm",
		"tree -o out.txt src",
	} {
		if tgt, ok := parseCommandTargetFromArgs("Bash", map[string]any{"command": bad}); ok {
			t.Fatalf("SECURITY FAILURE: mutating command %q accepted as %+v", bad, tgt)
		}
	}
}

func makeProxyTestDirListing(prefix string, n int) string {
	var b strings.Builder
	b.WriteString(prefix + "\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "├── %s/pkg_%03d/file_%03d.go\n", prefix, i, i)
	}
	fmt.Fprintf(&b, "└── %s/root.go\n%d directories, %d files\n", prefix, n, n+1)
	return b.String()
}

func makeProxyTestMultiFileDiff(files []string) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\nindex 1111111..2222222 100644\n--- a/%s\n+++ b/%s\n@@ -10,5 +10,12 @@ func run() {\n", f, f, f, f)
		for i := 0; i < 10; i++ {
			fmt.Fprintf(&b, "+    line_%02d := processToken(%q, %d)\n", i, f, i)
		}
	}
	return b.String()
}

func makeProxyTestCILog() string {
	var b strings.Builder
	b.WriteString("$ ninja -C build test\nToolchain: clang-19.1\n")
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&b, "[10:00:%02d] [INFO] compiling unit_%03d.o duration=%dms\n", i%60, i, 20+i)
	}
	b.WriteString("ctx_before_1: linking target core_engine\n")
	b.WriteString("src/core/engine.cpp:104:9: ERROR: undefined symbol `dispatch_v4`\n")
	b.WriteString("ctx_after_1: link step aborted\n")
	for i := 46; i <= 90; i++ {
		fmt.Fprintf(&b, "[10:01:%02d] [INFO] cleaning scratch_%03d.tmp ok\n", i%60, i)
	}
	b.WriteString("Summary: 1 failure\nexit status 1\n")
	return b.String()
}

func TestProxyToolsDirListGitDiffLogFoldAndFileReadDeltaPrecedence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyToolResultKeepRecent = 1
	proxyLocalFastPath = true
	proxyPolicyMu.Unlock()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 100},
		})
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:          "default",
				BaseURL:       upstream.URL + "/v1/chat/completions",
				UpstreamURL:   upstream.URL,
				APIKey:        "k",
				Model:         "gpt-4o-mini",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	dirSub := makeProxyTestDirListing("internal/sub", 24)
	dirRoot := makeProxyTestDirListing("internal", 30)
	diff1 := makeProxyTestMultiFileDiff([]string{"pkg/a.go", "pkg/b.go"})
	diff2 := makeProxyTestMultiFileDiff([]string{"pkg/a.go"})
	ciLog := makeProxyTestCILog()
	var fileV1, fileV2 strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&fileV1, "%4d→line %02d of shared source file payload content\n", i, i)
		if i == 20 {
			fmt.Fprintf(&fileV2, "%4d→line %02d EDITED of shared source file payload content\n", i, i)
		} else {
			fmt.Fprintf(&fileV2, "%4d→line %02d of shared source file payload content\n", i, i)
		}
	}

	buildReq := func() []byte {
		msgs := []any{
			// 0: cache_control protected CI log -> MUST NEVER be mutated!
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c0", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"ninja -C build test"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c0", "content": ciLog, "cache_control": map[string]any{"type": "ephemeral"}},
			// 1: old dir listing (internal/sub) -> superseded by turn 5 `tree internal`
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c1", "type": "function",
				"function": map[string]any{"name": "mcp__fs__list_directory", "arguments": `{"path":"internal/sub"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": dirSub},
			// 2: old git diff (pkg/a.go + pkg/b.go) -> pkg/a.go folded, pkg/b.go preserved verbatim!
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c2", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"git diff"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c2", "content": diff1},
			// 3: old CI log (unprotected) -> folded by FoldLongBuildOrTestLog!
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c3", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"ninja -C build test"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c3", "content": ciLog + "# unique-run-marker-3\n"},
			// 4: file read v1 -> later read v2 -> file_read_delta MUST take precedence!
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c4", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"pkg/shared.txt"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c4", "content": fileV1.String()},
			// 5: newer tree internal
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c5", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"tree internal"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c5", "content": dirRoot},
			// 6: newer git diff pkg/a.go
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c6", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"git diff pkg/a.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c6", "content": diff2},
			// 7: newer file read v2 (keep_recent)
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "c7", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"pkg/shared.txt"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "c7", "content": fileV2.String()},
		}
		raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
		return raw
	}

	sendMode := func(distillMode string) []string {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buildReq()))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer k")
		req.Header.Set("X-Babel-Tool-Result-Distill", distillMode)
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("mode=%s status=%d body=%s", distillMode, rec.Code, rec.Body.String())
		}
		var outs []string
		for _, m := range captured["messages"].([]any) {
			mm := m.(map[string]any)
			if mm["role"] == "tool" {
				outs = append(outs, mm["content"].(string))
			}
		}
		return outs
	}

	// 1) Aggressive mode: verifies all 4 mechanisms + cache_control + keep_recent + file_read_delta precedence!
	agg := sendMode("aggressive")
	if len(agg) != 8 {
		t.Fatalf("expected 8 tool outputs, got %d", len(agg))
	}
	if agg[0] != ciLog {
		t.Fatalf("cache_control protected CI log was mutated!")
	}
	if !strings.Contains(agg[1], "[superseded directory listing: internal/sub,") {
		t.Fatalf("expected old MCP list_directory superseded by tree internal, got:\n%s", agg[1])
	}
	if !strings.Contains(agg[2], "[superseded git diff for pkg/a.go:") || !strings.Contains(agg[2], "diff --git a/pkg/b.go b/pkg/b.go") {
		t.Fatalf("expected overlapping git diff to fold pkg/a.go and keep pkg/b.go verbatim, got:\n%s", agg[2])
	}
	if !strings.Contains(agg[3], "lines folded ...]") || !strings.Contains(agg[3], "src/core/engine.cpp:104:9: ERROR:") || !strings.Contains(agg[3], "ctx_before_1: linking target core_engine") {
		t.Fatalf("expected historical CI log folded preserving error + context, got:\n%s", agg[3])
	}
	if !strings.Contains(agg[4], "pkg/shared.txt") || !strings.Contains(agg[4], "[Babel ") {
		t.Fatalf("expected file_read_delta/superseded_read precedence on repeated file read, got:\n%s", agg[4])
	}
	if agg[7] != fileV2.String() {
		t.Fatalf("keep_recent latest tool output must remain verbatim")
	}

	// 2) Off / local_only mode: ZERO supersession, ZERO log folding!
	off := sendMode("off")
	for i, s := range off {
		if strings.Contains(s, "[superseded directory listing:") ||
			strings.Contains(s, "[superseded git diff for ") ||
			strings.Contains(s, "lines folded ...]") {
			t.Fatalf("off/local_only mode must NEVER supersede or log-fold at idx=%d:\n%s", i, s)
		}
	}
}

func makeProxyTestSkeletonGoFile(prefix string, fnCount int) string {
	var b strings.Builder
	b.WriteString("package generated\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"strings\"\n)\n\n")
	for i := 1; i <= fnCount; i++ {
		fmt.Fprintf(&b, "func %sComputeRecord%02d(ctx context.Context, tenant string, items []string) (string, error) {\n", prefix, i)
		fmt.Fprintf(&b, "\tif tenant == \"\" {\n\t\treturn \"\", fmt.Errorf(\"missing tenant for %s_%02d\")\n\t}\n", prefix, i)
		fmt.Fprintf(&b, "\tvar out strings.Builder\n")
		for j := 1; j <= 5; j++ {
			fmt.Fprintf(&b, "\tout.WriteString(fmt.Sprintf(\"%s_fn%02d_step%02d:%%s;\", tenant))\n", prefix, i, j)
		}
		fmt.Fprintf(&b, "\tif len(items) > 0 {\n\t\tout.WriteString(strings.Join(items, \",\"))\n\t}\n")
		fmt.Fprintf(&b, "\treturn out.String(), nil\n}\n\n")
	}
	return b.String()
}

func makeNumberedProxyTestLines(raw string, startLine int) string {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%6d→%s", startLine+i, line)
	}
	return b.String()
}

func setupProxyToolsRulesTestServer(t *testing.T, keepRecent int, distillMode string) (*map[string]any, func()) {
	t.Helper()
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyToolResultKeepRecent = keepRecent
	proxyToolResultDistill = distillMode
	proxyLocalFastPath = true
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	captured := new(map[string]any)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*captured = body
		if strings.HasPrefix(r.URL.Path, "/v1/responses") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "resp_rules",
				"status": "completed",
				"output": []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "ok"}}}},
				"usage":  map[string]any{"input_tokens": 100, "output_tokens": 4},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 100},
		})
	}))
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				BaseURL:        upstream.URL + "/v1/chat/completions",
				UpstreamURL:    upstream.URL,
				UpstreamOpenAI: upstream.URL,
				APIKey:         "k",
				Model:          "gpt-4o-mini",
				TokenEncoding:  "o200k_base",
			},
		},
	}); err != nil {
		upstream.Close()
		t.Fatal(err)
	}
	return captured, upstream.Close
}

func sendOpenAIToolMsgs(t *testing.T, msgs []any, distillHeader string, captured *map[string]any) []string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-key")
	if distillHeader != "" {
		req.Header.Set("X-Babel-Tool-Result-Distill", distillHeader)
	}
	rec := httptest.NewRecorder()
	openAIProxyHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	var outs []string
	for _, m := range (*captured)["messages"].([]any) {
		mm := m.(map[string]any)
		if mm["role"] == "tool" {
			outs = append(outs, mm["content"].(string))
		}
	}
	return outs
}

func TestProxyProjectRuleSkeletonZeroDanglingBackRefs(t *testing.T) {
	goCodeV1 := makeNumberedProxyTestLines(makeProxyTestSkeletonGoFile("Alpha", 6), 1)
	goCodeV2 := strings.Replace(goCodeV1, "Alpha_fn03_step02", "Alpha_fn03_step02_EDITED", 1)

	setupSkeletonWorkspace := func(t *testing.T) {
		t.Helper()
		ws := setupProjectRulesWorkspace(t)
		rules := `{"schema_version":"babel-rules-v1","rules":[{"name":"skel-gen","match_path":"**/generated/**","action":"skeleton"}]}`
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rules), 0644); err != nil {
			t.Fatal(err)
		}
		resetProjectRulesCache()
	}

	assertNoBackRef := func(t *testing.T, label, s string) {
		t.Helper()
		for _, marker := range []string{"[Babel duplicate", "[babel-ref:", "完全重复", "跨轮文件", "过期文件读取已折叠"} {
			if strings.Contains(s, marker) {
				t.Fatalf("%s unexpectedly contains dangling back-ref marker %q:\n%s", label, marker, s)
			}
		}
	}
	assertSkeletonized := func(t *testing.T, label, orig, got string) {
		t.Helper()
		if len(got) >= len(orig) {
			t.Fatalf("%s was not skeletonized (got %d >= orig %d bytes):\n%s", label, len(got), len(orig), got)
		}
		if !strings.Contains(got, "AlphaComputeRecord01") {
			t.Fatalf("%s lost function signature after skeletonization:\n%s", label, got)
		}
		if strings.Contains(got, "Alpha_fn01_step03") {
			t.Fatalf("%s retained function body line instead of skeletonizing:\n%s", label, got)
		}
	}

	t.Run("case_i_old_skeleton_turn_folds_losslessly_to_recent_verbatim_turn", func(t *testing.T) {
		captured, cleanup := setupProxyToolsRulesTestServer(t, 1, "aggressive")
		defer cleanup()
		setupSkeletonWorkspace(t)

		msgs := []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "s1", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "s1", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "s2", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "s2", "content": goCodeV1},
		}
		outs := sendOpenAIToolMsgs(t, msgs, "aggressive", captured)
		if len(outs) != 2 {
			t.Fatalf("expected 2 tool outputs, got %d", len(outs))
		}
		if outs[1] != goCodeV1 {
			t.Fatalf("recent keep_recent turn must stay verbatim")
		}
		if !strings.Contains(outs[0], "完全重复") && !strings.Contains(outs[0], "[Babel duplicate") {
			t.Fatalf("expected old turn to fold losslessly to recent verbatim turn, got:\n%s", outs[0])
		}
	})

	t.Run("case_ii_two_old_skeleton_turns_aggressive_neither_anchors_other", func(t *testing.T) {
		captured, cleanup := setupProxyToolsRulesTestServer(t, 1, "aggressive")
		defer cleanup()
		setupSkeletonWorkspace(t)

		// Both s1 and s2 match skeleton (identical content); s3 is an unrelated keep_recent turn.
		msgs := []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "s1", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "s1", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "s2", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "s2", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "s3", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"README.md"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "s3", "content": "short unrelated recent output"},
		}
		outs := sendOpenAIToolMsgs(t, msgs, "aggressive", captured)
		assertNoBackRef(t, "s1(identical)", outs[0])
		assertNoBackRef(t, "s2(identical)", outs[1])
		assertSkeletonized(t, "s1(identical)", goCodeV1, outs[0])
		assertSkeletonized(t, "s2(identical)", goCodeV1, outs[1])

		// Also test edited v1 -> v2 (would otherwise trigger file_read_delta/superseded_read!).
		msgs[3].(map[string]any)["content"] = goCodeV2
		outsEdit := sendOpenAIToolMsgs(t, msgs, "aggressive", captured)
		assertNoBackRef(t, "s1(edited)", outsEdit[0])
		assertNoBackRef(t, "s2(edited)", outsEdit[1])
		assertSkeletonized(t, "s1(edited)", goCodeV1, outsEdit[0])
		assertSkeletonized(t, "s2(edited)", goCodeV2, outsEdit[1])
	})

	t.Run("case_ii_epoch_mode_same_epoch_and_cross_epoch_skeleton_zero_dangling_refs", func(t *testing.T) {
		captured, cleanup := setupProxyToolsRulesTestServer(t, 1, "epoch")
		defer cleanup()
		setupSkeletonWorkspace(t)

		// 2 committed epochs (4 tool batches each) + 1 keep_recent batch:
		// Epoch 1: Turn 1 & Turn 2 both read internal/generated/types.go (skeleton rule!).
		// Epoch 2: Turn 5 reads internal/generated/types.go (same file) + Turn 6 reads subrange L1-30!
		subLines := strings.Join(strings.Split(goCodeV1, "\n")[:30], "\n")
		msgs := []any{
			// Epoch 1
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e1_1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e1_1", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e1_2", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e1_2", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e1_3", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo filler3"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e1_3", "content": "filler 3"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e1_4", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo filler4"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e1_4", "content": "filler 4"},
			// Epoch 2
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e2_1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e2_1", "content": goCodeV1},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e2_2", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go","offset":1,"limit":30}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e2_2", "content": subLines},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e2_3", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo filler7"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e2_3", "content": "filler 7"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e2_4", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo filler8"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "e2_4", "content": "filler 8"},
			// Keep recent
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "k1", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo recent"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "k1", "content": "recent"},
		}
		outs := sendOpenAIToolMsgs(t, msgs, "epoch", captured)
		assertNoBackRef(t, "epoch1_t1", outs[0])
		assertNoBackRef(t, "epoch1_t2", outs[1])
		assertNoBackRef(t, "epoch2_t1", outs[4])
		assertNoBackRef(t, "epoch2_t2_subrange", outs[5])
		assertSkeletonized(t, "epoch1_t1", goCodeV1, outs[0])
		assertSkeletonized(t, "epoch1_t2", goCodeV1, outs[1])
		assertSkeletonized(t, "epoch2_t1", goCodeV1, outs[4])
	})

	t.Run("case_iii_single_tool_turn_still_skeletonizes", func(t *testing.T) {
		captured, cleanup := setupProxyToolsRulesTestServer(t, 0, "aggressive")
		defer cleanup()
		setupSkeletonWorkspace(t)

		msgs := []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "only1", "type": "function",
				"function": map[string]any{"name": "Read", "arguments": `{"file_path":"internal/generated/types.go"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "only1", "content": goCodeV1},
		}
		outs := sendOpenAIToolMsgs(t, msgs, "aggressive", captured)
		assertSkeletonized(t, "single_turn", goCodeV1, outs[0])
	})
}

func TestProxyProjectRulesPathExtractionIndependentOfFiltersAndToolNames(t *testing.T) {
	captured, cleanup := setupProxyToolsRulesTestServer(t, 1, "aggressive")
	defer cleanup()

	ws := setupProjectRulesWorkspace(t)
	if err := os.WriteFile(filepath.Join(ws, ".babelignore"), []byte("docs/legal/**\n"), 0644); err != nil {
		t.Fatal(err)
	}
	rules := `{
		"schema_version": "babel-rules-v1",
		"preserve_paths": ["migrations/*.sql"],
		"rules": [
			{"name": "skel-gen", "match_path": "**/generated/**", "action": "skeleton"}
		]
	}`
	if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rules), 0644); err != nil {
		t.Fatal(err)
	}
	resetProjectRulesCache()

	// Compressible/distillable payloads (large CI log / Go file / SQL) that WOULD shrink
	// unless protected by .babelignore or preserve_paths!
	legalContent := makeProxyTestCILog()
	sqlContent := makeProxyTestCILog() + "\n-- migration 001\n"
	genGoContent := makeNumberedProxyTestLines(makeProxyTestSkeletonGoFile("CustomTool", 6), 1)

	msgs := []any{
		// 1. Filtered MCP read with `tail: 40` on .babelignore path -> MUST stay 100% verbatim!
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "p1", "type": "function",
			"function": map[string]any{"name": "mcp__filesystem__read_text_file", "arguments": `{"path":"docs/legal/terms.md","tail":40}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "p1", "content": legalContent},
		// 2. Filtered Read with `pattern` + `max_lines` on preserve_paths -> MUST stay 100% verbatim!
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "p2", "type": "function",
			"function": map[string]any{"name": "Read", "arguments": `{"file_path":"migrations/001_init.sql","pattern":"CREATE","max_lines":50}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "p2", "content": sqlContent},
		// 3. Non-hardcoded custom tool name on .babelignore path -> MUST stay 100% verbatim!
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "p3", "type": "function",
			"function": map[string]any{"name": "mcp__custom__inspect_file", "arguments": `{"file_path":"docs/legal/nda.md"}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "p3", "content": legalContent + "\n# nda\n"},
		// 4. Non-hardcoded custom tool name matching `match_path` skeleton rule -> MUST skeletonize!
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "p4", "type": "function",
			"function": map[string]any{"name": "cat_file", "arguments": `{"path":"internal/generated/custom.go"}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "p4", "content": genGoContent},
		// 5. Keep-recent unrelated turn.
		map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "p5", "type": "function",
			"function": map[string]any{"name": "Bash", "arguments": `{"command":"echo ok"}`},
		}}},
		map[string]any{"role": "tool", "tool_call_id": "p5", "content": "ok"},
	}
	outs := sendOpenAIToolMsgs(t, msgs, "aggressive", captured)
	if outs[0] != legalContent {
		t.Fatalf(".babelignore bypassed on tail-filtered read!\nwant len=%d got len=%d:\n%s", len(legalContent), len(outs[0]), outs[0])
	}
	if outs[1] != sqlContent {
		t.Fatalf("preserve_paths bypassed on pattern/max_lines-filtered read!\nwant len=%d got len=%d:\n%s", len(sqlContent), len(outs[1]), outs[1])
	}
	if outs[2] != legalContent+"\n# nda\n" {
		t.Fatalf(".babelignore bypassed on non-hardcoded tool mcp__custom__inspect_file!\ngot:\n%s", outs[2])
	}
	if len(outs[3]) >= len(genGoContent) || strings.Contains(outs[3], "CustomTool_fn01_step03") || !strings.Contains(outs[3], "CustomToolComputeRecord01") {
		t.Fatalf("match_path skeleton rule bypassed on custom tool cat_file:\n%s", outs[3])
	}

	// Also verify OpenAI Responses `mcp_call` with `tail: 40` honors .babelignore!
	respBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"input": []any{
			map[string]any{
				"type":         "mcp_call",
				"id":           "mc1",
				"server_label": "fs",
				"name":         "read_text_file",
				"arguments":    `{"path":"docs/legal/terms.md","tail":40}`,
				"output":       legalContent,
			},
			map[string]any{
				"type": "message", "role": "user", "content": "summarize",
			},
		},
	})
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respBody))
	respReq.Header.Set("Content-Type", "application/json")
	respReq.Header.Set("Authorization", "Bearer user-key")
	respReq.Header.Set("X-Babel-Tool-Result-Distill", "aggressive")
	respRec := httptest.NewRecorder()
	openAIProxyHandler(respRec, respReq)
	if respRec.Code != http.StatusOK {
		t.Fatalf("responses status=%d body=%s", respRec.Code, respRec.Body.String())
	}
	inp := (*captured)["input"].([]any)
	gotMCPOut := inp[0].(map[string]any)["output"].(string)
	if gotMCPOut != legalContent {
		t.Fatalf("Responses mcp_call with tail:40 bypassed .babelignore:\n%s", gotMCPOut)
	}
}

func TestProxyProjectRulesSkipDistillAndAggressiveEpochContract(t *testing.T) {
	t.Run("skip_distill prevents lossy superseded_read and cmd_supersede in epoch and aggressive modes", func(t *testing.T) {
		for _, mode := range []string{"aggressive", "epoch"} {
			t.Run(mode, func(t *testing.T) {
				captured, cleanup := setupProxyToolsRulesTestServer(t, 1, mode)
				defer cleanup()

				ws := setupProjectRulesWorkspace(t)
				rules := `{
					"schema_version": "babel-rules-v1",
					"rules": [
						{"name": "no-distill-specs", "match_path": "specs/**", "action": "skip_distill"},
						{"name": "no-distill-bash", "match_tool": "bash*", "action": "skip_distill"}
					]
				}`
				if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rules), 0644); err != nil {
					t.Fatal(err)
				}
				resetProjectRulesCache()

				var specV1, specV2 strings.Builder
				for i := 1; i <= 40; i++ {
					fmt.Fprintf(&specV1, "%4d→spec requirement %02d: must verify token invariants strictly\n", i, i)
					if i == 20 {
						fmt.Fprintf(&specV2, "%4d→spec requirement %02d: UPDATED must verify token invariants strictly\n", i, i)
					} else {
						fmt.Fprintf(&specV2, "%4d→spec requirement %02d: must verify token invariants strictly\n", i, i)
					}
				}
				testRun1 := makeProxyTestCILog() + "# run-1\n"
				testRun2 := makeProxyTestCILog() + "# run-2\n"

				// 4 tool batches in epoch 1 (all committed when mode=="epoch") + 1 keep_recent batch.
				msgs := []any{
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "r1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"specs/design.txt"}`}}}},
					map[string]any{"role": "tool", "tool_call_id": "r1", "content": specV1.String()},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b1", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./..."}`}}}},
					map[string]any{"role": "tool", "tool_call_id": "b1", "content": testRun1},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "r2", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"specs/design.txt"}`}}}},
					map[string]any{"role": "tool", "tool_call_id": "r2", "content": specV2.String()},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b2", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./..."}`}}}},
					map[string]any{"role": "tool", "tool_call_id": "b2", "content": testRun2},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "k1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"README.md"}`}}}},
					map[string]any{"role": "tool", "tool_call_id": "k1", "content": "recent"},
				}
				outs := sendOpenAIToolMsgs(t, msgs, mode, captured)
				if strings.Contains(outs[0], "过期文件读取已折叠") {
					t.Fatalf("mode=%s: skip_distill file was lossily distilled by superseded_read:\n%s", mode, outs[0])
				}
				if !strings.Contains(outs[0], "spec requirement 20:") {
					t.Fatalf("mode=%s: skip_distill file lost original lines:\n%s", mode, outs[0])
				}
				if strings.Contains(outs[1], "过期命令输出已折叠") || strings.Contains(outs[1], "lines folded ...]") {
					t.Fatalf("mode=%s: skip_distill bash output was lossily distilled by cmd_supersede or log folding:\n%s", mode, outs[1])
				}
				if !strings.Contains(outs[1], "compiling unit_025.o") {
					t.Fatalf("mode=%s: skip_distill bash output lost original lines:\n%s", mode, outs[1])
				}
			})
		}
	})

	t.Run("aggressive rule in epoch mode honors probeEpochMutation anchor contract for 25-39 pct savings", func(t *testing.T) {
		captured, cleanup := setupProxyToolsRulesTestServer(t, 1, "epoch")
		defer cleanup()

		ws := setupProjectRulesWorkspace(t)
		rules := `{
			"schema_version": "babel-rules-v1",
			"rules": [
				{"name": "agg-logs", "match_path": "logs/**", "action": "aggressive"}
			]
		}`
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rules), 0644); err != nil {
			t.Fatal(err)
		}
		resetProjectRulesCache()

		// Deterministically craft a numbered Go file whose deterministic distillation saves
		// between 25% and 39% (so "aggressive" distills it, while "epoch" alone does NOT,
		// and lossless localCompressToolResult does NOT mutate it).
		var midPayload string
		for totalLines := 55; totalLines <= 120; totalLines += 2 {
			var b strings.Builder
			b.WriteString("package logs\n\nimport \"fmt\"\n\n")
			lineNo := 5
			for fn := 1; lineNo+4 <= totalLines; fn++ {
				fmt.Fprintf(&b, "func HandleEvent%03d(id string, seq int) string {\n", fn)
				fmt.Fprintf(&b, "\tmsg := fmt.Sprintf(\"evt_%%s_%%d_fn%03d\", id, seq)\n", fn)
				fmt.Fprintf(&b, "\treturn msg\n")
				fmt.Fprintf(&b, "}\n")
				lineNo += 4
			}
			cand := makeNumberedProxyTestLines(b.String(), 1)
			_, _, _, okEpoch := distillToolResultDeterministic(cand, "o200k_base", "epoch")
			_, _, _, okAgg := distillToolResultDeterministic(cand, "o200k_base", "aggressive")
			_, _, _, okLocal := localCompressToolResult(cand, "o200k_base", nil)
			if !okEpoch && okAgg && !okLocal {
				midPayload = cand
				break
			}
		}
		if midPayload == "" {
			t.Fatal("failed to construct 25%-39% distillable payload for aggressive-in-epoch regression test")
		}
		// Subrange of the first 28 lines to test cross-epoch subrange_ref/code_block_dedup anchor safety.
		midLines := strings.Split(midPayload, "\n")
		subPayload := strings.Join(midLines[:28], "\n")

		msgs := []any{
			// Epoch 1: Turn 1 reads logs/events.go (matches aggressive rule -> WILL distill at 25%-39%!).
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "a1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"logs/events.go"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "a1", "content": midPayload},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "a2", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f2"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "a2", "content": "f2"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "a3", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f3"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "a3", "content": "f3"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "a4", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f4"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "a4", "content": "f4"},
			// Epoch 2: Turn 5 reads subrange L1-28 of logs/events.go!
			// Because Turn 1 will be distilled by the aggressive rule, Epoch 2 MUST NOT emit
			// a dangling cross-epoch subrange_ref or code-block back-ref pointing to Turn 1!
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b1", "type": "function", "function": map[string]any{"name": "Read", "arguments": `{"file_path":"logs/events.go","offset":1,"limit":28}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "b1", "content": subPayload},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b2", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f6"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "b2", "content": "f6"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b3", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f7"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "b3", "content": "f7"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "b4", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo f8"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "b4", "content": "f8"},
			// Keep recent
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "kr", "type": "function", "function": map[string]any{"name": "Bash", "arguments": `{"command":"echo kr"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "kr", "content": "kr"},
		}
		outs := sendOpenAIToolMsgs(t, msgs, "epoch", captured)
		// Turn 1 MUST have been distilled by the aggressive rule.
		if outs[0] == midPayload {
			t.Fatalf("expected Epoch 1 Turn 1 to be distilled by aggressive rule, stayed verbatim")
		}
		// Turn 5 (Epoch 2) MUST NOT contain a dangling back-reference to distilled Turn 1!
		for _, marker := range []string{"[babel-ref:", "[Babel 跨轮文件引用", "[Babel 跨轮文件增量", "turn=1"} {
			if strings.Contains(outs[4], marker) {
				t.Fatalf("Epoch 2 Turn 5 emitted dangling reference %q to aggressive-distilled Turn 1:\nTurn 1:\n%s\nTurn 5:\n%s",
					marker, outs[0], outs[4])
			}
		}
	})
}
