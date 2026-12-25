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

func makeCmdTestGoFailOutput(testName string, passCount int) string {
	var b strings.Builder
	for i := 1; i <= passCount; i++ {
		fmt.Fprintf(&b, "=== RUN   TestUnitCase_%03d\n--- PASS: TestUnitCase_%03d (0.00s)\n", i, i)
	}
	fmt.Fprintf(&b, "=== RUN   %s\n", testName)
	fmt.Fprintf(&b, "    router/auth_test.go:118: expected HTTP 200 OK, got 401 unauthorized token\n")
	fmt.Fprintf(&b, "--- FAIL: %s (0.02s)\n", testName)
	b.WriteString("FAIL\tgithub.com/acme/svc/router\t0.314s\n")
	return b.String()
}

func makeCmdTestGitDiffOutput(file string, extraLines int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n", file, file)
	b.WriteString("index 1111111..2222222 100644\n")
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", file, file)
	fmt.Fprintf(&b, "@@ -1,3 +1,%d @@\n", extraLines+3)
	for i := 0; i < extraLines; i++ {
		fmt.Fprintf(&b, "+func diffAddedLine%03d() { _ = \"diff_payload_value_%03d\" }\n", i, i)
	}
	return b.String()
}

func makeCmdTestGrepOutput(file string, lines int) string {
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "%s:%d:func handleMatch%03d(ctx context.Context) error { return nil }\n", file, i*10, i)
	}
	return b.String()
}

func TestToolCallCommandTargetIndexAndArgParsing(t *testing.T) {
	// 1) Shell tools + JSON string / map / argv / Responses action
	t1, ok1 := parseCommandTargetFromArgs("Bash", `{"command":"go test ./... 2>&1"}`)
	if !ok1 || t1.Kind != compression.CmdKindTest {
		t.Fatalf("expected Bash go test parsed, got ok=%v tgt=%+v", ok1, t1)
	}
	t2, ok2 := parseCommandTargetFromArgs("run_command", map[string]any{"CommandLine": "git diff --staged"})
	if !ok2 || t2.Kind != compression.CmdKindGitDiff {
		t.Fatalf("expected run_command git diff parsed, got ok=%v tgt=%+v", ok2, t2)
	}
	t3, ok3 := parseResponsesCommandTarget("local_shell_call", "local_shell", map[string]any{
		"type": "local_shell_call",
		"action": map[string]any{
			"type":              "exec",
			"command":           []any{"bash", "-lc", "go test ./..."},
			"working_directory": "/workspace",
		},
	})
	if !ok3 || t3.Kind != compression.CmdKindTest {
		t.Fatalf("expected local_shell_call parsed, got ok=%v tgt=%+v", ok3, t3)
	}
	// shell_call single command allowed, multi-command batch rejected.
	t4, ok4 := parseResponsesCommandTarget("shell_call", "shell", map[string]any{
		"type": "shell_call",
		"action": map[string]any{
			"commands": []any{"git status -sb"},
		},
	})
	if !ok4 || t4.Kind != compression.CmdKindGitStatus {
		t.Fatalf("expected single-command shell_call parsed, got ok=%v tgt=%+v", ok4, t4)
	}
	if _, okMulti := parseResponsesCommandTarget("shell_call", "shell", map[string]any{
		"type": "shell_call",
		"action": map[string]any{
			"commands": []any{"git status", "rm -rf /tmp/x"},
		},
	}); okMulti {
		t.Fatalf("multi-command shell_call batch must be rejected")
	}

	// Dedicated search tools
	s1, okS1 := parseCommandTargetFromArgs("Grep", map[string]any{"pattern": "resolveRoutes", "path": "babel-go"})
	if !okS1 || s1.Kind != compression.CmdKindSearch {
		t.Fatalf("expected Grep parsed, got ok=%v tgt=%+v", okS1, s1)
	}
	s2, okS2 := parseCommandTargetFromArgs("mcp__fs__find_by_name", map[string]any{"Pattern": "*.go", "SearchDirectory": "internal"})
	if !okS2 || s2.Kind != compression.CmdKindSearch {
		t.Fatalf("expected MCP find_by_name parsed, got ok=%v tgt=%+v", okS2, s2)
	}

	// Mutating / chained commands MUST be rejected.
	for _, bad := range []string{
		"go test ./... && git commit -m ok",
		"git push origin main",
		"rm -rf /tmp/test",
		"find . -name '*.tmp' -delete",
		"ruff check --fix .",
		"tsc",
	} {
		if tgt, ok := parseCommandTargetFromArgs("Bash", map[string]any{"command": bad}); ok {
			t.Fatalf("expected dangerous command %q rejected, got %+v", bad, tgt)
		}
	}

	// ID-less FIFO alignment across a rejected middle command (legacy Gemini).
	idx := newToolCallCommandTargetIndex()
	idx.recordCall("", "run_shell_command", map[string]any{"command": "go test ./..."})
	idx.recordCall("", "run_shell_command", map[string]any{"command": "git commit -m 'wip'"}) // rejected -> empty slot
	idx.recordCall("", "run_shell_command", map[string]any{"command": "git status"})

	r1 := idx.lookup("", "run_shell_command")
	r2 := idx.lookup("", "run_shell_command")
	r3 := idx.lookup("", "run_shell_command")
	if r1.Kind != compression.CmdKindTest || r2.Kind != "" || r3.Kind != compression.CmdKindGitStatus {
		t.Fatalf("FIFO alignment broken across rejected middle command: r1=%+v r2=%+v r3=%+v", r1, r2, r3)
	}
}

func TestProxyCommandSupersedeStrategyMetadataAndLocalOnlyUntouched(t *testing.T) {
	oldFail := makeCmdTestGoFailOutput("TestAuthRefresh", 35)
	newPass := "ok  \tgithub.com/acme/svc/router\t0.042s\n"

	makePayload := func() map[string]any {
		return map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./..."}`},
				}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": oldFail},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
					"id": "c2", "type": "function",
					"function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./... 2>&1"}`},
				}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": newPass},
			},
		}
	}

	// 1) Aggressive mode: records precompiledStrategy="cmd_supersede" and precompiledDistilled=true.
	var blocks []proxyTextBlock
	var estOrig, estComp int
	openAIProxyAdapter.collectBlocks(makePayload(), proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "aggressive",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &blocks, &estOrig, &estComp)
	if len(blocks) != 1 {
		t.Fatalf("expected 1 mutable block (older run), got %d", len(blocks))
	}
	b := blocks[0]
	if b.precompiledStrategy != "cmd_supersede" || !b.precompiledDistilled {
		t.Fatalf("expected precompiledStrategy=cmd_supersede & precompiledDistilled=true, got strategy=%q distilled=%v pre=%q",
			b.precompiledStrategy, b.precompiledDistilled, b.precompiled)
	}
	if !strings.Contains(b.precompiled, "[Babel 过期命令输出已折叠：go test ./... 已被较新 turn=2 重新执行") ||
		!strings.Contains(b.precompiled, "FAIL TestAuthRefresh") {
		t.Fatalf("unexpected cmd_supersede stub:\n%s", b.precompiled)
	}

	// 2) Off / local_only mode: 100% untouched (ZERO cmd_supersede).
	for _, offMode := range []string{"", "off"} {
		var offBlocks []proxyTextBlock
		var o1, o2 int
		openAIProxyAdapter.collectBlocks(makePayload(), proxyCollectOptions{
			skipCacheControl:        true,
			compressToolResults:     true,
			toolResultDistill:       offMode,
			toolResultKeepRecent:    2,
			toolResultKeepRecentSet: true,
			tokenEncoding:           "o200k_base",
		}, &offBlocks, &o1, &o2)
		if len(offBlocks) != 1 {
			t.Fatalf("mode=%q: expected 1 block, got %d", offMode, len(offBlocks))
		}
		if offBlocks[0].precompiledStrategy == "cmd_supersede" || strings.Contains(offBlocks[0].precompiled, "过期命令输出已折叠") {
			t.Fatalf("mode=%q (local_only/off) must NEVER trigger cmd_supersede, got strategy=%q pre=%q",
				offMode, offBlocks[0].precompiledStrategy, offBlocks[0].precompiled)
		}
	}

	// 3) Mutating command repeated twice in aggressive mode: NEVER superseded!
	mutPayload := map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "m1", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./... && rm -f /tmp/flag"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "m1", "content": oldFail},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "m2", "type": "function",
				"function": map[string]any{"name": "Bash", "arguments": `{"command":"go test ./... && rm -f /tmp/flag"}`},
			}}},
			map[string]any{"role": "tool", "tool_call_id": "m2", "content": newPass},
		},
	}
	var mutBlocks []proxyTextBlock
	var m1, m2 int
	openAIProxyAdapter.collectBlocks(mutPayload, proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "aggressive",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &mutBlocks, &m1, &m2)
	if len(mutBlocks) != 1 || mutBlocks[0].precompiledStrategy == "cmd_supersede" {
		t.Fatalf("chained/mutating command must NEVER trigger cmd_supersede: blocks=%+v", mutBlocks)
	}
}

func TestProxyCommandSupersedeAllFourProtocolsAggressiveAndEpochCacheSafety(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyToolResultKeepRecent = 2
	proxyLocalFastPath = true
	proxyPolicyMu.Unlock()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 100, "input_tokens": 100},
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

	type cmdTurnSpec struct {
		toolName string
		args     map[string]any
		output   string
	}

	failA := makeCmdTestGoFailOutput("TestAlpha", 45)
	failB := makeCmdTestGoFailOutput("TestBeta", 45) // large enough to ALSO distill as newer epoch-1 anchor!
	diffA := makeCmdTestGitDiffOutput("babel-go/proxy_tools.go", 25)
	grepA := makeCmdTestGrepOutput("babel-go/proxy_tools.go", 30)
	failC := makeCmdTestGoFailOutput("TestGamma", 45)
	passFinal := "ok  \tgithub.com/acme/svc/router\t0.055s\n"

	// 9-turn timeline for epoch cache-prefix invariance + aggressive cross-turn testing:
	// Epoch 1 (batches 0..3):
	//   0 (turn 1): go test ./... -> failA (superseded by turn 3 in BOTH epoch & aggressive)
	//   1 (turn 2): git diff      -> diffA (only run in Epoch 1; superseded by turn 8 in aggressive ONLY!)
	//   2 (turn 3): go test ./... -> failB (newest in Epoch 1 -> stays anchor in Epoch 1 & still distills!)
	//   3 (turn 4): Grep          -> grepA (only run in Epoch 1)
	// Epoch 2 (batches 4..7):
	//   4 (turn 5): go test ./... -> failC (superseded by turn 7 in Epoch 2)
	//   5 (turn 6): Grep          -> grepA + "\n# extra" (distinct from turn 4, stays in Epoch 2)
	//   6 (turn 7): go test ./... -> passFinal
	//   7 (turn 8): git diff      -> "" (clean)
	// Keep-recent (batch 8):
	//   8 (turn 9): go test ./... -> passFinal
	timeline := []cmdTurnSpec{
		{toolName: "Bash", args: map[string]any{"command": "go test ./..."}, output: failA},
		{toolName: "Bash", args: map[string]any{"command": "git diff"}, output: diffA},
		{toolName: "Bash", args: map[string]any{"command": "go test ./... 2>&1"}, output: failB},
		{toolName: "Grep", args: map[string]any{"pattern": "handleMatch", "path": "babel-go"}, output: grepA},
		{toolName: "Bash", args: map[string]any{"command": "go test ./..."}, output: failC},
		{toolName: "Grep", args: map[string]any{"pattern": "handleMatch", "path": "babel-go"}, output: grepA + "extra_match.go:99:func handleMatch999() {}\n"},
		{toolName: "Bash", args: map[string]any{"command": "go test ./..."}, output: passFinal},
		{toolName: "Bash", args: map[string]any{"command": "git diff"}, output: ""},
		{toolName: "Bash", args: map[string]any{"command": "go test ./..."}, output: passFinal},
	}

	send := func(t *testing.T, proto, distillMode string, nTurns int) []string {
		t.Helper()
		var body []byte
		var route string
		var handler http.HandlerFunc
		headers := map[string]string{
			"Content-Type":                "application/json",
			"X-Babel-Tool-Result-Distill": distillMode,
		}

		switch proto {
		case "openai_chat":
			msgs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("oc_%d", i+1)
				argBytes, _ := json.Marshal(timeline[i].args)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
						"id": cid, "type": "function",
						"function": map[string]any{"name": timeline[i].toolName, "arguments": string(argBytes)},
					}}},
					map[string]any{"role": "tool", "tool_call_id": cid, "content": timeline[i].output},
				)
			}
			body, _ = json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
			route = "/v1/chat/completions"
			headers["Authorization"] = "Bearer k"
			handler = openAIProxyHandler

		case "openai_responses":
			inputs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("rc_%d", i+1)
				if timeline[i].toolName == "Bash" {
					cmdStr := timeline[i].args["command"].(string)
					inputs = append(inputs,
						map[string]any{
							"type":    "local_shell_call",
							"call_id": cid,
							"action":  map[string]any{"type": "exec", "command": []any{"bash", "-lc", cmdStr}},
						},
						map[string]any{"type": "local_shell_call_output", "call_id": cid, "output": timeline[i].output},
					)
				} else {
					argBytes, _ := json.Marshal(timeline[i].args)
					inputs = append(inputs,
						map[string]any{"type": "function_call", "call_id": cid, "name": timeline[i].toolName, "arguments": string(argBytes)},
						map[string]any{"type": "function_call_output", "call_id": cid, "output": timeline[i].output},
					)
				}
			}
			body, _ = json.Marshal(map[string]any{"model": "gpt-5", "input": inputs})
			route = "/v1/responses"
			headers["Authorization"] = "Bearer k"
			handler = openAIResponsesProxyHandler

		case "anthropic":
			msgs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("ac_%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "content": []any{map[string]any{
						"type": "tool_use", "id": cid, "name": timeline[i].toolName, "input": timeline[i].args,
					}}},
					map[string]any{"role": "user", "content": []any{map[string]any{
						"type": "tool_result", "tool_use_id": cid, "content": timeline[i].output,
					}}},
				)
			}
			body, _ = json.Marshal(map[string]any{"model": "claude-sonnet-4", "messages": msgs})
			route = "/v1/messages"
			headers["x-api-key"] = "ant-k"
			handler = anthropicProxyHandler

		case "gemini":
			contents := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				// Use ID-less legacy Gemini functionCall/functionResponse to exercise FIFO matching too!
				contents = append(contents,
					map[string]any{"role": "model", "parts": []any{map[string]any{
						"functionCall": map[string]any{"name": timeline[i].toolName, "args": timeline[i].args},
					}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{
						"functionResponse": map[string]any{"name": timeline[i].toolName, "response": map[string]any{"output": timeline[i].output}},
					}}},
				)
			}
			body, _ = json.Marshal(map[string]any{"contents": contents})
			route = "/v1beta/models/gemini-2.5-flash:generateContent"
			headers["x-goog-api-key"] = "gem-k"
			handler = geminiRouteHandler
		}

		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s (%s n=%d) status=%d body=%s", proto, distillMode, nTurns, rec.Code, rec.Body.String())
		}

		outs := make([]string, 0, nTurns)
		switch proto {
		case "openai_chat":
			for _, raw := range captured["messages"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "tool" {
					outs = append(outs, m["content"].(string))
				}
			}
		case "openai_responses":
			for _, raw := range captured["input"].([]any) {
				m := raw.(map[string]any)
				if m["type"] == "function_call_output" || m["type"] == "local_shell_call_output" {
					outs = append(outs, m["output"].(string))
				}
			}
		case "anthropic":
			for _, raw := range captured["messages"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "user" {
					parts := m["content"].([]any)
					outs = append(outs, parts[0].(map[string]any)["content"].(string))
				}
			}
		case "gemini":
			for _, raw := range captured["contents"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "user" {
					parts := m["parts"].([]any)
					outs = append(outs, parts[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string))
				}
			}
		}
		return outs
	}

	for _, proto := range []string{"openai_chat", "openai_responses", "anthropic", "gemini"} {
		t.Run(proto, func(t *testing.T) {
			resetToolResultMemoCache()

			// A) Epoch mode: strict same-epoch supersession + 100% prompt-cache prefix invariance T5 -> T9!
			t5 := send(t, proto, "epoch", 5)
			// Turn 1 (idx 0) superseded by same-epoch Turn 3 (idx 2), preserving FAIL TestAlpha.
			if !strings.Contains(t5[0], "[Babel 过期命令输出已折叠：go test ./... 已被较新 turn=3 重新执行") ||
				!strings.Contains(t5[0], "FAIL TestAlpha") {
				t.Fatalf("%s epoch T5: expected turn 1 superseded by turn=3 with FAIL TestAlpha, got:\n%s", proto, t5[0])
			}
			// Turn 3 (idx 2, newer historical anchor in Epoch 1) MUST NOT be locked verbatim:
			// it must still structurally distill (folding passing tests while keeping FAIL TestBeta)!
			if t5[2] == failB || !strings.Contains(t5[2], "TestBeta") {
				t.Fatalf("%s epoch T5: expected newer Epoch-1 anchor turn 3 still distilled (not locked verbatim), got:\n%s", proto, t5[2])
			}
			// Turn 5 (idx 4, keep_recent) must stay verbatim.
			if t5[4] != timeline[4].output {
				t.Fatalf("%s epoch T5: expected keep_recent turn 5 verbatim", proto)
			}

			// T6, T7, T8: Epoch 1 (0..3) MUST remain 100% byte-identical!
			for _, nT := range []int{6, 7, 8} {
				tn := send(t, proto, "epoch", nT)
				for i := 0; i < 4; i++ {
					if tn[i] != t5[i] {
						t.Fatalf("%s epoch T%d CACHE VIOLATION: Epoch 1 idx=%d mutated!\nwant=%q\ngot =%q", proto, nT, i, t5[i], tn[i])
					}
				}
			}

			// T9: Epoch 2 (4..7) commits!
			// Epoch 1 (0..3) MUST STILL be 100% byte-identical to T5 (git diff at idx 1 NOT mutated by idx 7)!
			// Epoch 2 idx 4 (go test failC) MUST supersede to same-epoch turn=7 (idx 6, passFinal)!
			t9 := send(t, proto, "epoch", 9)
			for i := 0; i < 4; i++ {
				if t9[i] != t5[i] {
					t.Fatalf("%s epoch T9 CACHE VIOLATION: Epoch 1 idx=%d mutated after Epoch 2 commit!\nwant=%q\ngot =%q", proto, i, t5[i], t9[i])
				}
			}
			if !strings.Contains(t9[4], "[Babel 过期命令输出已折叠：go test ./... 已被较新 turn=7 重新执行") ||
				!strings.Contains(t9[4], "FAIL TestGamma") {
				t.Fatalf("%s epoch T9: expected Epoch 2 idx=4 superseded by same-epoch turn=7, got:\n%s", proto, t9[4])
			}

			// B) Aggressive mode: walks newest -> oldest across ALL turns including keep_recent turn 9!
			agg := send(t, proto, "aggressive", 9)
			// All earlier go test runs (idx 0, 2, 4) collapse pointing to newest keep_recent turn=9!
			for _, idx := range []int{0, 2, 4} {
				if !strings.Contains(agg[idx], "[Babel 过期命令输出已折叠：go test ./... 已被较新 turn=9 重新执行") {
					t.Fatalf("%s aggressive: expected idx=%d superseded by keep_recent turn=9, got:\n%s", proto, idx, agg[idx])
				}
			}
			// Earlier git diff (idx 1) collapses pointing to newer clean git diff at turn=8!
			if !strings.Contains(agg[1], "[Babel 过期命令输出已折叠：git diff 已被较新 turn=8 重新执行") {
				t.Fatalf("%s aggressive: expected git diff idx=1 superseded by turn=8, got:\n%s", proto, agg[1])
			}
			// Earlier Grep (idx 3) collapses pointing to newer Grep at turn=6!
			if !strings.Contains(agg[3], "[Babel 过期命令输出已折叠：") || !strings.Contains(agg[3], "已被较新 turn=6 重新执行") {
				t.Fatalf("%s aggressive: expected Grep idx=3 superseded by turn=6, got:\n%s", proto, agg[3])
			}
			// Keep_recent turn 9 (idx 8) stays verbatim!
			if agg[8] != timeline[8].output {
				t.Fatalf("%s aggressive: expected keep_recent idx=8 verbatim", proto)
			}

			// C) Off mode (local_only): ZERO cmd_supersede stubs anywhere!
			off := send(t, proto, "off", 9)
			for i, s := range off {
				if strings.Contains(s, "过期命令输出已折叠") {
					t.Fatalf("%s off mode must NEVER emit cmd_supersede at idx=%d: %q", proto, i, s)
				}
			}
		})
	}
}
