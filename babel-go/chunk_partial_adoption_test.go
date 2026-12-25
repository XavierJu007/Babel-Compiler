package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func threeSectionChunkedDoc() (string, string, string, string) {
	sec1 := "## 一、入口鉴权规范 AUTH_SEC_ONE\n" + strings.Repeat("请求入口必须校验签名和时间戳，禁止未认证请求访问核心资源，使用 `verify_sig` 工具确认。\n", 18)
	sec2 := "## 二、限流退避规范 RATE_SEC_TWO\n" + strings.Repeat("触发限流必须按指数退避重试，传递 `--max-retries` 参数，禁止直接跳过重试等待窗口。\n", 18)
	sec3 := "## 三、审计归档规范 AUDIT_SEC_THREE\n" + strings.Repeat("所有敏感变更必须记录审计日志并保留 180 天，禁止删改既有历史审计条目。\n", 18)
	return sec1 + "\n" + sec2 + "\n" + sec3, sec1, sec2, sec3
}

func TestPartialChunkAdoptionRescuesPassingChunksWhenOneFailsValidation(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if sys == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "RATE_SEC_TWO") {
				writeModelContent(w, `{"pass":false,"missing":["第二块漏了退避策略"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		user := body.Messages[1].Content
		switch {
		case strings.Contains(user, "AUTH_SEC_ONE"):
			writeModelContent(w, "├鉴权:AUTH_SEC_ONE 须验签名+时间戳,用`verify_sig`\n└访问:禁未认证访问核心资源")
		case strings.Contains(user, "RATE_SEC_TWO"):
			writeModelContent(w, "├流控:RATE_SEC_TWO --max-retries REJECTED_CHUNK2\n└退避:重试")
		default:
			writeModelContent(w, "├归档:AUDIT_SEC_THREE 敏感变更须记审计日志保留180天\n└约束:禁删改历史")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, sec2, _ := threeSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("expected partial adoption to succeed, got err: %v", err)
	}
	if out.TotalChunks != 3 || out.AdoptedChunks != 2 || out.FallbackChunks != 1 {
		t.Fatalf("unexpected chunk adoption telemetry: adopted=%d fallback=%d total=%d",
			out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
	if out.Stats.CompiledTokens >= out.Stats.OriginalTokens {
		t.Fatalf("expected net token savings from 2 adopted chunks: orig=%d comp=%d",
			out.Stats.OriginalTokens, out.Stats.CompiledTokens)
	}
	if !strings.Contains(out.Compiled, "├鉴权:AUTH_SEC_ONE") || !strings.Contains(out.Compiled, "├归档:AUDIT_SEC_THREE") {
		t.Fatalf("expected chunks 1 and 3 adopted, got: %q", out.Compiled)
	}
	if !strings.Contains(out.Compiled, strings.TrimRight(sec2, "\r\n")) {
		t.Fatalf("expected chunk 2 verbatim fallback, got: %q", out.Compiled)
	}
	if strings.Contains(out.Compiled, "REJECTED_CHUNK2") {
		t.Fatalf("rejected chunk 2 leaked into stitched output: %q", out.Compiled)
	}

	rawJSON, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(rawJSON, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["adopted_chunks"] != float64(2) || wire["fallback_chunks"] != float64(1) || wire["total_chunks"] != float64(3) {
		t.Fatalf("unexpected JSON chunk telemetry: %v", wire)
	}
}

func TestPartialChunkAdoptionWithAutoRepairPerChunk(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	var mu sync.Mutex
	var repairInput babelCompilerInput
	var repairCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if sys == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "AUDIT_SEC_THREE") {
				writeModelContent(w, `{"pass":false,"missing":["第三块未保留完整约束"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(sys, literalRepairInstruction) {
			repairCalls.Add(1)
			var in babelCompilerInput
			_ = json.Unmarshal([]byte(body.Messages[1].Content), &in)
			mu.Lock()
			repairInput = in
			mu.Unlock()
			writeModelContent(w, "├流控:RATE_SEC_TWO 限流须指数退避重试传`--max-retries`\n└约束:禁跳过等待窗口")
			return
		}
		user := body.Messages[1].Content
		switch {
		case strings.Contains(user, "AUTH_SEC_ONE"):
			writeModelContent(w, "├鉴权:AUTH_SEC_ONE 须验签名+时间戳,用`verify_sig`\n└访问:禁未认证访问核心资源")
		case strings.Contains(user, "RATE_SEC_TWO"):
			// Intentionally drops `--max-retries` on first pass to trigger surgical literal repair.
			writeModelContent(w, "├流控:RATE_SEC_TWO 限流须指数退避重试\n└约束:禁跳过等待窗口")
		default:
			writeModelContent(w, "├归档:AUDIT_SEC_THREE 敏感变更记日志180天\n└约束:禁删改历史")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _, sec3 := threeSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:            "compiler",
		Text:               doc,
		Strategy:           "auto",
		ParallelChunks:     true,
		StrictGate:         true,
		AutoRepairLiterals: true,
		NoCache:            true,
	})
	if err != nil {
		t.Fatalf("expected repaired chunk 2 + chunk 1 adoption with chunk 3 fallback, got err: %v", err)
	}
	if repairCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 surgical literal repair call, got %d", repairCalls.Load())
	}
	mu.Lock()
	gotMissingLits := append([]string(nil), repairInput.MissingLiterals...)
	gotGuidance := repairInput.DomainGuidance
	mu.Unlock()
	if gotGuidance != "" {
		t.Fatalf("expected surgical literal repair to omit DomainGuidance, got %q", gotGuidance)
	}
	foundFlag := false
	for _, lit := range gotMissingLits {
		if lit == "--max-retries" {
			foundFlag = true
			break
		}
	}
	if !foundFlag {
		t.Fatalf("expected exact missing literal --max-retries in compact missing_literals, got %v", gotMissingLits)
	}
	if out.TotalChunks != 3 || out.AdoptedChunks != 2 || out.FallbackChunks != 1 {
		t.Fatalf("expected adopted=2 fallback=1 total=3, got adopted=%d fallback=%d total=%d",
			out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
	if !strings.Contains(out.Compiled, "--max-retries") {
		t.Fatalf("repaired literal missing from stitched result: %q", out.Compiled)
	}
	if !strings.Contains(out.Compiled, strings.TrimRight(sec3, "\r\n")) {
		t.Fatalf("chunk 3 failed validation and should fall back verbatim: %q", out.Compiled)
	}
}

func TestPartialChunkAdoptionPreservesPassingChunksOnSingleChunkGenErrorNonVerify(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		user := body.Messages[1].Content
		switch {
		case strings.Contains(user, "AUTH_SEC_ONE"):
			writeModelContent(w, "├鉴权:AUTH_SEC_ONE 须验签名+时间戳,用`verify_sig`\n└访问:禁未认证访问核心资源")
		case strings.Contains(user, "RATE_SEC_TWO"):
			http.Error(w, "transient chunk 2 error", http.StatusBadGateway)
		default:
			writeModelContent(w, "├归档:AUDIT_SEC_THREE 敏感变更须记审计日志保留180天\n└约束:禁删改历史")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, sec2, _ := threeSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "deep",
		ParallelChunks: true,
		Verify:         false,
		StrictGate:     false,
	})
	if err != nil {
		t.Fatalf("expected non-verify partial chunk adoption to survive single-chunk gen error, got err: %v", err)
	}
	if out.TotalChunks != 3 || out.AdoptedChunks != 2 || out.FallbackChunks != 1 {
		t.Fatalf("expected adopted=2 fallback=1 total=3, got adopted=%d fallback=%d total=%d",
			out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
	if !strings.Contains(out.Compiled, "├鉴权:AUTH_SEC_ONE") || !strings.Contains(out.Compiled, "├归档:AUDIT_SEC_THREE") {
		t.Fatalf("expected chunks 1 and 3 adopted, got: %q", out.Compiled)
	}
	if !strings.Contains(out.Compiled, strings.TrimRight(sec2, "\r\n")) {
		t.Fatalf("expected chunk 2 verbatim fallback, got: %q", out.Compiled)
	}

	// Whole-doc disk cache must NOT be poisoned with partial fallback output.
	p, _ := resolveCompileProfile(loadConfig(), CompileReq{Profile: "compiler"})
	dialect, _ := composeDialect("", nil, doc)
	wholeKey := makeCacheKey(dialect, p, doc)
	cacheMutex.RLock()
	_, poisoned := diskCache[wholeKey]
	cacheMutex.RUnlock()
	if poisoned {
		t.Fatalf("whole-document diskCache was poisoned by partial-fallback non-verify compile")
	}
}

func TestPartialChunkAdoptionDoesNotDiscardPassingChunksOnRawJoinedOutlineIssue(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	var rewriteCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		if strings.Contains(sys, outlineRewriteInstruction) {
			rewriteCalls.Add(1)
			http.Error(w, "rewrite should not be invoked on partial adoption", http.StatusInternalServerError)
			return
		}
		if sys == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "AUDIT_SEC_THREE") {
				writeModelContent(w, `{"pass":false,"missing":["第三块缺失留痕"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		user := body.Messages[1].Content
		switch {
		case strings.Contains(user, "AUTH_SEC_ONE"):
			writeModelContent(w, "├鉴权:AUTH_SEC_ONE 须验签名+时间戳,用`verify_sig`\n└访问:禁未认证访问核心资源")
		case strings.Contains(user, "RATE_SEC_TWO"):
			writeModelContent(w, "├流控:RATE_SEC_TWO 限流须指数退避重试传`--max-retries`\n└约束:禁跳过等待窗口")
		default:
			// Failing chunk draft passes chunk-level structure (2 tree branches) while carrying
			// a heading that could only trip whole-doc check; it fails LLM validation.
			writeModelContent(w, "├归档:AUDIT_SEC_THREE 保留180天\n└约束:禁删改")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	doc, _, _, sec3 := threeSectionChunkedDoc()
	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("expected partial adoption without whole-doc rewrite, got err: %v", err)
	}
	if rewriteCalls.Load() != 0 {
		t.Fatalf("expected 0 whole-doc rewrite calls when partial adoption applies, got %d", rewriteCalls.Load())
	}
	if out.AdoptedChunks != 2 || out.FallbackChunks != 1 || out.TotalChunks != 3 {
		t.Fatalf("unexpected chunk counts: adopted=%d fallback=%d total=%d", out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
	if !strings.Contains(out.Compiled, strings.TrimRight(sec3, "\r\n")) {
		t.Fatalf("expected chunk 3 verbatim fallback: %q", out.Compiled)
	}
}

func TestPartialChunkAdoptionWholeDocStitchIntegrityFallback(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	// Construct a 2-chunk doc where chunk 1's candidate leaves an unclosed triple-backtick fence
	// (passes per-chunk check against sec1 because sec1 has no backticks), and chunk 2 falls back
	// verbatim containing a fenced/inline literal. When stitched together, the unclosed fence in
	// chunk 1 corrupts chunk 2's code literal, so whole-doc checkLiteralRetention must catch it
	// and fall back cleanly to the verbatim original document!
	sec1 := "一、前置规则\n" + strings.Repeat("请求入口必须校验身份与会话有效性，防止越权访问。\n", 20)
	sec2 := "二、核心代码规范\n请严格使用 `validate_order_token` 校验订单权限，并确保超时 <= 30s。\n" + strings.Repeat("处理异常时必须保留原始错误码并拒绝静默降级。\n", 18)
	doc := sec1 + "\n" + sec2

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "validate_order_token") {
				writeModelContent(w, `{"pass":false,"missing":["chunk 2 rejected"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		if strings.Contains(body.Messages[1].Content, "前置规则") {
			// Unclosed fence: harmless on sec1 alone, corrupts stitched sec2 backtick literal!
			writeModelContent(w, "├鉴权:验身份与会话,禁越权\n```text")
			return
		}
		writeModelContent(w, "└规范:validate_order_token <= 30s")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{
		"compiler": {Name: "compiler", APIKey: "gen-key", BaseURL: srv.URL, Model: "gen", TokenEncoding: "o200k_base"},
	}}); err != nil {
		t.Fatal(err)
	}

	out, err := doCompileContext(context.Background(), CompileReq{
		Profile:        "compiler",
		Text:           doc,
		Strategy:       "auto",
		ParallelChunks: true,
		StrictGate:     true,
		NoCache:        true,
	})
	if err != nil {
		t.Fatalf("expected safe fallback to original on stitch invariant failure, got err: %v", err)
	}
	if out.Compiled != doc {
		t.Fatalf("expected full verbatim fallback on stitch invariant break, got %q", out.Compiled)
	}
	if out.AdoptedChunks != 0 || out.FallbackChunks != 2 || out.TotalChunks != 2 {
		t.Fatalf("expected adopted=0 fallback=2 total=2 after stitch fallback, got %d/%d/%d",
			out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
	if !strings.Contains(out.Reason, "回退原文") {
		t.Fatalf("expected fallback reason mentioning 回退原文, got %q", out.Reason)
	}
}

func TestPartialChunkAdoptionFallsBackWhenStitchedSavesZeroTokens(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	sec1 := "一、第一段规则\n" + strings.Repeat("检查请求权限。\n", 2)
	sec2 := "二、第二段规则\n" + strings.Repeat("记录审计日志。\n", 2)
	doc := sec1 + "\n" + sec2

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Messages[0].Content == verifyGatePrompt {
			if strings.Contains(body.Messages[1].Content, "第二段规则") {
				writeModelContent(w, `{"pass":false,"missing":["chunk 2 rejected"]}`)
				return
			}
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		// Chunk 1 candidate is deliberately longer than sec1 (saves <= 0 tokens in deep mode).
		writeModelContent(w, "├权限规则:"+strings.Repeat("必须严格校验每一个入站请求的身份凭证与访问权限并且确保全链路可审计追溯。", 4))
	}))
	defer srv.Close()

	p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m", TokenEncoding: "o200k_base", ValidationMode: "compare"}
	dialect := getDialect(defaultDialectName)
	out, err := compileChunkedValidated(context.Background(), CompileReq{
		Text:       doc,
		Strategy:   "deep",
		Verify:     true,
		StrictGate: true,
		NoCache:    true,
	}, p, p, p, dialect, "zero-save-key", []string{sec1 + "\n", sec2}, chunkStreamHooks{}, time.Now())
	if err != nil {
		t.Fatalf("expected safe original fallback when stitched saves <= 0 tokens, got err: %v", err)
	}
	if out.Compiled != doc {
		t.Fatalf("expected full original fallback on non-shrinking stitch, got %q", out.Compiled)
	}
	if out.AdoptedChunks != 0 || out.FallbackChunks != 2 || out.TotalChunks != 2 {
		t.Fatalf("expected adopted=0 fallback=2 total=2, got %d/%d/%d",
			out.AdoptedChunks, out.FallbackChunks, out.TotalChunks)
	}
}

func TestCompileRespChunkTelemetryOmitEmptyBackwardCompat(t *testing.T) {
	var resp CompileResp
	resp.Compiled = "short"
	resp.Dialect = defaultDialectName
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, field := range []string{"adopted_chunks", "fallback_chunks", "total_chunks"} {
		if strings.Contains(s, field) {
			t.Fatalf("non-chunked CompileResp should omit %q for backward compatibility: %s", field, s)
		}
	}
}

func TestExtractCompactMissingLiteralsAndCodingAgentDialects(t *testing.T) {
	lits, issues := extractCompactMissingLiterals([]string{
		`未保留技术字面量: "read_file"`,
		`未保留技术字面量: "--strict"`,
		`未保留技术字面量: "read_file"`,
		`未保留数值字面量: 30`,
		`缺失协议保留词: X-Request-Id`,
		`同一动作的模态发生冲突: 禁止删除`,
	})
	wantLits := []string{"read_file", "--strict", "30", "X-Request-Id"}
	if strings.Join(lits, "|") != strings.Join(wantLits, "|") {
		t.Fatalf("unexpected extracted missing_literals: got=%v want=%v", lits, wantLits)
	}
	if len(issues) != 1 || !strings.Contains(issues[0], "模态发生冲突") {
		t.Fatalf("unexpected remaining compact issues: %v", issues)
	}

	// Verify coding-agent enhancements in both Chinese and English compiler prompts.
	for _, want := range []string{"CLAUDE.md", "AGENTS.md", "--flag", "NEVER", "MUST NOT"} {
		if !strings.Contains(composedCompilerPrompt, want) {
			t.Errorf("composedCompilerPrompt missing coding-agent guidance token %q", want)
		}
		if !strings.Contains(composedEnglishCompilerPrompt, want) {
			t.Errorf("composedEnglishCompilerPrompt missing coding-agent guidance token %q", want)
		}
	}
	for _, r := range composedEnglishCompilerPrompt {
		if r >= 0x4e00 && r <= 0x9fff {
			t.Fatalf("composedEnglishCompilerPrompt must stay 100%% English, found Han rune %q", r)
		}
	}
}
