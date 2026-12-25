package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
