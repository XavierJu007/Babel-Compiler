package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type bilingualEvalCase31To36 struct {
	ID                string   `json:"id"`
	Language          string   `json:"language"`
	Domains           []string `json:"domains"`
	Source            string   `json:"source"`
	ValidCandidate    string   `json:"valid_candidate"`
	ProtectedLiterals []string `json:"protected_literals"`
	InvalidCandidates []struct {
		ID     string `json:"id"`
		Text   string `json:"text"`
		Reason string `json:"reason"`
	} `json:"invalid_candidates"`
}

func loadEvalCases31To36(t *testing.T) []bilingualEvalCase31To36 {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "eval", "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var all []bilingualEvalCase31To36
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c bilingualEvalCase31To36
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("decode eval case: %v", err)
		}
		all = append(all, c)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(all) < 36 {
		t.Fatalf("expected at least 36 eval cases, got %d", len(all))
	}
	return all[30:36]
}

func TestBilingualEvalCases31To36Pipeline(t *testing.T) {
	cases := loadEvalCases31To36(t)
	isolateDomainIntegration(t)

	expectedIDs := []string{
		"en-coding-agent-spec-auto",
		"zh-api-rate-limit-auto",
		"en-api-code-json-literals-auto",
		"zh-multi-section-chunked-spec",
		"en-multi-section-chunked-agent-policy",
		"zh-long-gateway-chunked-contract",
	}
	for i, wantID := range expectedIDs {
		if cases[i].ID != wantID {
			t.Fatalf("case %d ID = %q, want %q", 31+i, cases[i].ID, wantID)
		}
	}

	mustCatchMutants := map[string]bool{
		"zh-api-rate-limit-auto/mutant-1":                true,
		"zh-api-rate-limit-auto/mutant-2":                true,
		"en-api-code-json-literals-auto/mutant-1":        true,
		"en-api-code-json-literals-auto/mutant-2":        true,
		"zh-multi-section-chunked-spec/mutant-1":         true,
		"zh-multi-section-chunked-spec/mutant-2":         true,
		"en-multi-section-chunked-agent-policy/mutant-2": true,
		"zh-long-gateway-chunked-contract/mutant-1":      true,
		"zh-long-gateway-chunked-contract/mutant-2":      true,
	}

	start := time.Now()
	for idx, c := range cases {
		caseNum := 31 + idx
		t.Run(fmt.Sprintf("case_%d_%s", caseNum, c.ID), func(t *testing.T) {
			comp := measureLiteralComposition(c.Source, "o200k_base")
			if comp.OriginalTokens <= 0 || comp.ProtectedTokens <= 0 || comp.ProtectedRatio <= 0 || comp.ProtectedRatio > 1.0 {
				t.Fatalf("unexpected literal composition: %+v", comp)
			}
			if comp.CodeTokens+comp.TechnicalTokens+comp.JSONTokens <= 0 {
				t.Fatalf("expected non-zero structural tokens in case %d: %+v", caseNum, comp)
			}

			// Positive candidate must pass with zero false positives.
			if issues := checkDeterministicInvariants(c.Source, c.ValidCandidate, nil); len(issues) != 0 {
				t.Fatalf("false positive on valid candidate for %s: %v", c.ID, issues)
			}

			// Mutants with altered literals, operators, units, or schemas must be caught locally.
			for _, m := range c.InvalidCandidates {
				issues := checkDeterministicInvariants(c.Source, m.Text, nil)
				key := c.ID + "/" + m.ID
				if mustCatchMutants[key] && len(issues) == 0 {
					t.Fatalf("expected local guard to catch mutant %s (%s)", key, m.Reason)
				}
			}

			// Domain suggestion should stay responsive and return relevant domains for API/gateway/agent specs.
			suggestions := suggestDomainsForText(c.Source, 4)
			if len(suggestions) == 0 {
				t.Fatalf("expected non-empty domain suggestions for %s", c.ID)
			}
			t.Logf("case %d (%s): origTok=%d protRatio=%.3f domains=%d",
				caseNum, c.ID, comp.OriginalTokens, comp.ProtectedRatio, len(suggestions))

			// Tier-0 deterministic local compression must never introduce invariant failures.
			localOut, origTok, compTok, changed := localCompressDeterministic(c.Source, "o200k_base", nil)
			if origTok <= 0 || localOut == "" {
				t.Fatalf("invalid localCompressDeterministic output: origTok=%d len=%d", origTok, len(localOut))
			}
			if changed {
				if compTok > origTok {
					t.Fatalf("local compression grew tokens: %d -> %d", origTok, compTok)
				}
				if issues := checkDeterministicInvariants(c.Source, localOut, nil); len(issues) != 0 {
					t.Fatalf("local compression violated invariants: %v", issues)
				}
			}
		})
	}
	elapsed := time.Since(start)
	t.Logf("cases 31-36 full pipeline latency: %v", elapsed)
	if elapsed > 2*time.Second {
		t.Fatalf("cases 31-36 pipeline latency too high: %v", elapsed)
	}
}

func TestBilingualCJKMutantDetection(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		equiv   string
		mutated string
	}{
		{
			name:    "cjk_modal_prohibition_flip",
			source:  "禁止执行 `git reset --hard`，必须保留未提交改动。",
			equiv:   "禁执行 `git reset --hard`，须保留未提交改动。",
			mutated: "允许执行 `git reset --hard`，必须保留未提交改动。",
		},
		{
			name:    "cjk_rate_unit_mutation",
			source:  "单租户限流每秒不超过 50 次，下游超时时间固定为 30 秒。",
			equiv:   "单租户限流 <= 50 次/秒，超时 30 秒。",
			mutated: "单租户限流每分钟不超过 50 次，下游超时时间固定为 30 分钟。",
		},
		{
			name:    "cjk_boundary_operator_weakening",
			source:  "报销金额大于或等于 5000 元且小于 10000 元时由部门主管审批。",
			equiv:   "5000元<=报销金额<10000元：部门主管审批。",
			mutated: "5000元<报销金额<10000元：部门主管审批。",
		},
		{
			name:    "cjk_adjacent_version_and_path",
			source:  "必须使用v2.1版本调用/api/v1/settlements接口并启用TLS1.3。",
			equiv:   "须用 v2.1 调 /api/v1/settlements 并启用 TLS1.3。",
			mutated: "必须使用v2.2版本调用/api/v1/settlements接口并启用TLS1.3。",
		},
		{
			name:    "cjk_header_case_sensitivity",
			source:  "请求头必须携带 `X-Idempotency-Key` 与 `fencing_token`。",
			equiv:   "须带 X-Idempotency-Key 与 fencing_token。",
			mutated: "请求头必须携带 `x-idempotency-key` 与 `fencing_token`。",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("false positive on bilingual equiv: %v", issues)
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("CJK mutant escaped deterministic invariants: %q -> %q", tc.source, tc.mutated)
			}
		})
	}
}

func buildBilingualCodingAgentSystemPrompt() string {
	return strings.Join([]string{
		"# 双语编程助手网关规范 (Bilingual Coding Agent Policy)\n",
		"需要注意的是：在修改任何导出函数或共享配置之前，必须先使用 `read_file` 查看完整调用链。\n",
		"请注意：所有外部凭据一律使用 `env:VAR` 引用，严禁在代码中硬编码明文密钥。\n",
		"温馨提示，每次通过 `write_file` 修改后都必须运行 `go test -race` 验证。\n",
		"----------------------------------------\n",
		"## 1. 接口与速率限制契约\n",
		"核心结算接口 `POST /api/v1/settlements` 必须携带 `X-Idempotency-Key` 和单调递增 `fencing_token`。\n",
		"必须使用v2.1协议并启用TLS1.3加密传输；单租户限流每秒不超过 50 次，请求体不超过 10 MB，超时 30 秒且最多重试 3 次。\n",
		"报销金额大于或等于 5000 元且小于 10000 元时由部门主管审批；冷库温度大于或等于 -5.0 °C 且小于 0.0 °C 时启用防冻。\n",
		"Inline contract: {\"endpoint\": \"/api/v1/settlements\", \"tls\": \"TLS1.3\", \"version\": \"v2.1\", \"max_retries\": 3}\n",
		"```json\n{\n  \"mode\": \"async\",\n  \"max_items\": 100,\n  \"strict\": true\n}\n```\n",
		"Please note that you must never execute `git push --force` or `git reset --hard`, and you should always inspect `git status` before committing.   \n",
		"It is important to note that all reported counts and latencies must come directly from observed tool outputs.   \n",
	}, "\n")
}

func buildBilingualToolDefs() []realToolDef {
	return []realToolDef{
		{
			Name:        "read_file",
			Description: "读取工作区源码文件的指定行区间。Please note that you must read target files before editing.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "description": "目标文件相对路径，例如 babel-go/guards_literal.go。"},
					"start_line": map[string]any{"type": "integer", "description": "起始行号（从 1 开始）。"},
				},
				"required": []any{"path"},
			},
		},
		{
			Name:        "run_tests",
			Description: "执行 Go 竞态检测或 TypeScript 单元测试。In order to verify changes, always inspect exact pass counts.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"package": map[string]any{"type": "string", "description": "Go 包路径，如 ./babel-go。"},
					"race":    map[string]any{"type": "boolean", "description": "是否启用 -race 竞态检测。"},
				},
				"required": []any{"package"},
			},
		},
	}
}

func buildBilingualToolHistory() []realToolTurn {
	var goTestOut strings.Builder
	goTestOut.WriteString("========================================================================\n")
	goTestOut.WriteString("\x1b[36m正在运行 bilingual Go 测试套件 ./babel-go\x1b[0m\n")
	for i := 0; i < 28; i++ {
		fmt.Fprintf(&goTestOut, "\x1b[32m=== RUN   TestBilingualCase_%02d\x1b[0m\n", i)
		fmt.Fprintf(&goTestOut, "\x1b[32m--- PASS: TestBilingualCase_%02d (0.01s)\x1b[0m\n", i)
	}
	goTestOut.WriteString("\x1b[32mPASS\nok  \tgithub.com/XavierJu007/Babel-Compiler/babel-go\t0.412s\x1b[0m\n")

	var ndjsonLogs strings.Builder
	for i := 0; i < 70; i++ {
		lvl := "info"
		msg := "请求处理完成"
		status := 200
		if i == 31 {
			lvl = "error"
			msg = "幂等键冲突：X-Idempotency-Key 携带了不同金额"
			status = 409
		}
		fmt.Fprintf(&ndjsonLogs, `{"ts":"2026-12-11T14:20:%02dZ","level":%q,"path":"/api/v1/settlements","status":%d,"msg":%q}`+"\n", i%60, lvl, status, msg)
	}

	var dirList strings.Builder
	dirList.WriteString("$ ls -la babel-go/\n")
	dirList.WriteString("total 1240\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&dirList, "-rw-r--r--  1 dev  staff   %5d Dec 11 14:10 handler_%02d.go\n", 3200+i*128, i)
	}

	recentOut := "\x1b[32mPASS\x1b[0m 最近一次校验通过: 409 conflict guard verified at /api/v1/settlements."

	return []realToolTurn{
		{ID: "call_zh_1", ToolName: "run_tests", Args: map[string]any{"package": "./babel-go", "race": true}, Output: goTestOut.String()},
		{ID: "call_zh_2", ToolName: "read_file", Args: map[string]any{"path": "babel-go/guards_literal.go"}, Output: ndjsonLogs.String()},
		{ID: "call_zh_3", ToolName: "read_file", Args: map[string]any{"path": "babel-go/"}, Output: dirList.String()},
		{ID: "call_zh_4", ToolName: "run_tests", Args: map[string]any{"package": "./babel-go", "race": true}, Output: goTestOut.String()},
		{ID: "call_zh_5", ToolName: "run_tests", Args: map[string]any{"package": "./babel-go", "race": true}, Output: recentOut},
	}
}

func TestBilingualCodingAgentWorkloadAll4Protocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Cleanup(resetToolResultMemoCache)

	sysPrompt := buildBilingualCodingAgentSystemPrompt()
	tools := buildBilingualToolDefs()
	history := buildBilingualToolHistory()

	protocols := []string{"openai_chat", "openai_responses", "anthropic", "gemini"}
	requiredLiterals := []string{
		"read_file",
		"write_file",
		"env:VAR",
		"POST /api/v1/settlements",
		"X-Idempotency-Key",
		"fencing_token",
		"v2.1",
		"TLS1.3",
		"git push --force",
		"git reset --hard",
		`"strict": true`,
		"409 conflict guard verified",
	}

	for _, proto := range protocols {
		t.Run("deterministic_"+proto, func(t *testing.T) {
			resetToolResultMemoCache()
			configureDeterministicLocalFastPolicy(t, "epoch", true)

			rawBefore, err := buildRealWorkloadPayloadBytes(proto, sysPrompt, tools, history)
			if err != nil {
				t.Fatalf("build payload %s: %v", proto, err)
			}
			start := time.Now()
			compressedDoc, rep, err := runRealWorkloadDeterministic(proto, "epoch", true, "o200k_base", rawBefore)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("runRealWorkloadDeterministic %s: %v", proto, err)
			}
			if rep.PayloadCompTok >= rep.PayloadOrigTok {
				t.Fatalf("%s expected deterministic token savings, got orig=%d comp=%d", proto, rep.PayloadOrigTok, rep.PayloadCompTok)
			}
			sysAfter, _, outsAfter := extractWorkloadComponents(proto, compressedDoc)
			if issues := checkDeterministicInvariants(sysPrompt, sysAfter, nil); len(issues) != 0 {
				t.Fatalf("%s compressed bilingual system prompt failed deterministic invariants: %v", proto, issues)
			}
			combinedAfter := sysAfter + "\n" + strings.Join(outsAfter, "\n")
			for _, lit := range requiredLiterals {
				if !strings.Contains(combinedAfter, lit) {
					t.Fatalf("%s dropped protected literal %q", proto, lit)
				}
			}
			if elapsed > 500*time.Millisecond {
				t.Fatalf("%s bilingual deterministic workload exceeded latency budget: %v", proto, elapsed)
			}
			t.Logf("%s: %d -> %d tok (elapsed=%v, toolCompacted=%d, toolDistilled=%d)",
				proto, rep.PayloadOrigTok, rep.PayloadCompTok, elapsed, rep.ToolCompactedCount, rep.ToolDistilledCount)
		})
	}

	// End-to-end HTTP handler smoke across all 4 protocols with bilingual requests.
	var lastForwarded []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lastForwarded = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_ok","usage":{"input_tokens":100,"prompt_tokens":100,"promptTokenCount":100}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "bilingual-e2e",
		Profiles: map[string]Profile{
			"bilingual-e2e": {
				Name:              "bilingual-e2e",
				APIKey:            "test-compiler-key",
				UpstreamOpenAI:    upstream.URL + "/v1",
				UpstreamAnthropic: upstream.URL,
				UpstreamGemini:    upstream.URL,
				TokenEncoding:     "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	for _, proto := range protocols {
		t.Run("http_e2e_"+proto, func(t *testing.T) {
			configureDeterministicLocalFastPolicy(t, "epoch", true)
			rawBefore, err := buildRealWorkloadPayloadBytes(proto, sysPrompt, tools, history)
			if err != nil {
				t.Fatal(err)
			}

			endpoint := "/v1/chat/completions"
			switch proto {
			case "openai_responses":
				endpoint = "/v1/responses"
			case "anthropic":
				endpoint = "/v1/messages"
			case "gemini":
				endpoint = "/v1beta/models/gemini-2.5-flash:generateContent"
			}

			req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(rawBefore))
			req.Header.Set("Content-Type", "application/json")
			switch proto {
			case "anthropic":
				req.Header.Set("x-api-key", "anth-client-key")
			case "gemini":
				req.Header.Set("x-goog-api-key", "gem-client-key")
			default:
				req.Header.Set("Authorization", "Bearer oa-client-key")
			}

			rec := httptest.NewRecorder()
			start := time.Now()
			mux.ServeHTTP(rec, req)
			elapsed := time.Since(start)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s HTTP status=%d body=%s", proto, rec.Code, rec.Body.String())
			}
			if !json.Valid(lastForwarded) {
				t.Fatalf("%s forwarded invalid JSON to upstream", proto)
			}
			if !strings.Contains(string(lastForwarded), "X-Idempotency-Key") || !strings.Contains(string(lastForwarded), "TLS1.3") {
				t.Fatalf("%s lost protected bilingual literals in upstream payload", proto)
			}
			if elapsed > 250*time.Millisecond {
				t.Fatalf("%s HTTP e2e latency too high: %v", proto, elapsed)
			}
		})
	}
}
