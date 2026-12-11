package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAutoRepairLiteralsRescuesChunkAndRespectsSemanticGate(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyMetrics.literalRepairAttemptTotal.Store(0)
	proxyMetrics.literalRepairSuccessTotal.Store(0)

	var auditShouldPass atomic.Bool
	auditShouldPass.Store(true)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sysMsg := req.Messages[0].Content
		userMsg := req.Messages[1].Content

		var reply string
		switch {
		case strings.Contains(sysMsg, "语义对照审阅器"):
			if auditShouldPass.Load() {
				reply = `{"pass":true,"missing":[]}`
			} else {
				reply = `{"pass":false,"missing":["repaired candidate dropped condition"]}`
			}
		case strings.Contains(sysMsg, "仅修复缺失技术字面量") || strings.Contains(sysMsg, "Targeted Literal Repair"):
			reply = "├─工具纪律: read_file 前置, 禁未读先改, 精确引用\n└─校验流程: write_file 后跑 go test"
		default:
			// Initial compilation drops `read_file` while shrinking text, triggering local_checks failure.
			_ = userMsg
			reply = "├─工具纪律: 读文件前置, 禁未读先改, 精确引用\n└─校验流程: 写文件后跑测试"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": reply},
				},
			},
		})
	}))
	defer compilerSrv.Close()

	p := Profile{
		Name:        "repair-test",
		APIKey:      "k",
		BaseURL:     compilerSrv.URL + "/v1/chat/completions",
		Model:       "qwen-test",
		UpstreamURL: "",
	}
	_ = p

	srcText := strings.Join([]string{
		"在修改任何代码文件之前，你必须先使用 `read_file` 读取目标源码并核实上下文，严禁在未读取文件的情况下凭记忆修改或编造行号；",
		"每次通过 `write_file` 完成编辑后，务必运行 `go test` 验证修改没有破坏已有逻辑并完整报告实际结果。",
	}, "")

	// 1. Default conservative (AutoRepairLiterals=false) rejects the broken candidate.
	respOff, errOff := doCompileContext(context.Background(), CompileReq{
		Text:                  srcText,
		StrictGate:            true,
		Verify:                true,
		NoCache:               true,
		Strategy:              "deep",
		SkipAuditIfNotShorter: true,
		preparedProfile:       &Profile{Name: "repair-test", APIKey: "k", BaseURL: compilerSrv.URL + "/v1/chat/completions", Model: "qwen-test"},
		preparedConfig:        &Config{},
	})
	if errOff == nil || respOff.Validation.Status != "failed" || respOff.Validation.Method != "local_checks" {
		t.Fatalf("expected strict local_checks failure without auto-repair, got err=%v validation=%+v", errOff, respOff.Validation)
	}
	if proxyMetrics.literalRepairAttemptTotal.Load() != 0 {
		t.Fatalf("expected 0 repair attempts when disabled, got %d", proxyMetrics.literalRepairAttemptTotal.Load())
	}

	// 2. Opt-in AutoRepairLiterals=true repairs once and passes full semantic validation.
	// Wait: make sure the repair output also preserves `write_file` and `go test`!
	// Look at our mock above: `read_file`, `write_file`, `go test` are ALL preserved in repair reply.
	auditShouldPass.Store(true)
	prof := Profile{Name: "repair-test", APIKey: "k", BaseURL: compilerSrv.URL + "/v1/chat/completions", Model: "qwen-test"}
	respOn, errOn := doCompileContext(context.Background(), CompileReq{
		Text:                  srcText,
		StrictGate:            true,
		Verify:                true,
		AutoRepairLiterals:    true,
		Strategy:              "deep",
		SkipAuditIfNotShorter: true,
		proxyPath:             true,
		preparedProfile:       &prof,
		preparedConfig:        &Config{},
	})
	if errOn != nil || respOn.Validation.Status != "passed" || respOn.Validation.Method != "llm_compare" {
		t.Fatalf("expected auto-repair to pass full semantic validation, got err=%v validation=%+v compiled=%q", errOn, respOn.Validation, respOn.Compiled)
	}
	if !strings.Contains(respOn.Compiled, "read_file") || !strings.Contains(respOn.Compiled, "write_file") {
		t.Fatalf("expected repaired candidate to contain read_file and write_file, got %q", respOn.Compiled)
	}
	if proxyMetrics.literalRepairAttemptTotal.Load() != 1 || proxyMetrics.literalRepairSuccessTotal.Load() != 1 {
		t.Fatalf("expected repair attempt=1 success=1, got attempt=%d success=%d",
			proxyMetrics.literalRepairAttemptTotal.Load(), proxyMetrics.literalRepairSuccessTotal.Load())
	}

	// 3. If semantic audit rejects the repaired candidate, Babel must STILL reject adoption.
	validationCache.Reset()
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	cacheMutex.Unlock()
	auditShouldPass.Store(false)
	respRejected, errRej := doCompileContext(context.Background(), CompileReq{
		Text:                  srcText,
		StrictGate:            true,
		Verify:                true,
		NoCache:               true,
		AutoRepairLiterals:    true,
		Strategy:              "deep",
		SkipAuditIfNotShorter: true,
		preparedProfile:       &prof,
		preparedConfig:        &Config{},
	})
	if errRej == nil || respRejected.Validation.Status != "failed" {
		t.Fatalf("expected semantic gate rejection even after literal repair, got err=%v validation=%+v", errRej, respRejected.Validation)
	}
}

func TestCompressToolDescriptionsOptInAndCacheProtected(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyMinRunes = 150
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyPolicyMu.Unlock()

	mediumDesc := "Read    contents   of a   local file.\n\nSupports   offset   and   limit   arguments cleanly."
	if len([]rune(mediumDesc)) < minToolDescriptionRunes || len([]rune(mediumDesc)) >= 150 {
		t.Fatalf("unexpected test fixture length: %d", len([]rune(mediumDesc)))
	}

	makePayload := func(withCache bool) map[string]any {
		tool := map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": mediumDesc,
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"description": "Path   to   the   target   source   file   inside   active   repository   workspace.",
						},
					},
				},
			},
		}
		if withCache {
			tool["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		return map[string]any{
			"model": "gpt-4o-mini",
			"tools": []any{tool},
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
	}

	// Default conservative (compressToolDescriptions=false): skips 80-rune blocks & does NOT compact whitespace inside descriptions.
	var blocksOff []proxyTextBlock
	var origOff, compOff int
	pOff := makePayload(false)
	openAIProxyAdapter.collectBlocks(pOff, proxyCollectOptions{
		skipCacheControl:         true,
		compressToolDescriptions: false,
	}, &blocksOff, &origOff, &compOff)
	if len(blocksOff) != 0 {
		t.Fatalf("expected 0 tool blocks when compressToolDescriptions=false, got %d", len(blocksOff))
	}
	if _, _, changed := compactUnprotectedToolSchemasWithOptions("openai", pOff, true, false, ""); changed {
		t.Fatalf("expected no description whitespace compaction when compressToolDescriptions=false")
	}

	// Opt-in (compressToolDescriptions=true): collects >=60-rune tool blocks AND compacts unprotected description whitespace.
	var blocksOn []proxyTextBlock
	var origOn, compOn int
	pOn := makePayload(false)
	openAIProxyAdapter.collectBlocks(pOn, proxyCollectOptions{
		skipCacheControl:         true,
		compressToolDescriptions: true,
	}, &blocksOn, &origOn, &compOn)
	if len(blocksOn) != 2 {
		t.Fatalf("expected 2 tool blocks (>=60 runes) when compressToolDescriptions=true, got %d", len(blocksOn))
	}
	_, savedDesc, changedOn := compactUnprotectedToolSchemasWithOptions("openai", pOn, true, true, "")
	if !changedOn || savedDesc <= 0 {
		t.Fatalf("expected description whitespace compaction savings when compressToolDescriptions=true")
	}
	compactedDesc := pOn["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	if strings.Contains(compactedDesc, "   ") {
		t.Fatalf("expected redundant spaces removed in %q", compactedDesc)
	}

	// Cache protection still strictly blocks mutation when tool has cache_control.
	pCached := makePayload(true)
	var blocksCached []proxyTextBlock
	var origCached, compCached int
	openAIProxyAdapter.collectBlocks(pCached, proxyCollectOptions{
		skipCacheControl:         true,
		compressToolDescriptions: true,
	}, &blocksCached, &origCached, &compCached)
	if len(blocksCached) != 0 {
		t.Fatalf("expected 0 blocks when tool carries cache_control, got %d", len(blocksCached))
	}
	if _, _, changedCached := compactUnprotectedToolSchemasWithOptions("openai", pCached, true, true, ""); changedCached {
		t.Fatalf("expected cache_control tool description untouched")
	}
}

func makeNumberedGoSourceToolOutput(lines int) string {
	var b strings.Builder
	b.WriteString("1: package demo\n")
	b.WriteString("2: import \"fmt\"\n")
	for i := 3; i <= lines; i++ {
		switch {
		case i%40 == 0:
			fmt.Fprintf(&b, "%d: func handler%d(ctx string, payload int) error {\n", i, i)
		case i%40 == 39:
			fmt.Fprintf(&b, "%d: }\n", i)
		default:
			fmt.Fprintf(&b, "%d:     _ = fmt.Sprintf(\"processing step %%d with detailed diagnostic state value=%%d\", %d, %d*2)\n", i, i, i)
		}
	}
	return b.String()
}

func TestToolResultDistillationEpochVsAggressiveAndCacheSafety(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyToolResultKeepRecent = 2
	proxyPolicyMu.Unlock()

	largeCode := makeNumberedGoSourceToolOutput(180)
	if len([]rune(largeCode)) < 3000 {
		t.Fatalf("expected large source fixture >=3000 runes, got %d", len([]rune(largeCode)))
	}

	// Unit checks for distiller across code, JSON, and logs.
	if _, _, _, changed := distillToolResultDeterministic(largeCode, "", "off"); changed {
		t.Fatalf("off mode must never distill")
	}
	distilledCode, origCodeTok, compCodeTok, okCode := distillToolResultDeterministic(largeCode, "", "epoch")
	if !okCode || compCodeTok*100 > origCodeTok*60 {
		t.Fatalf("expected >=40%% savings for epoch code distillation, got %d -> %d (ok=%t)", origCodeTok, compCodeTok, okCode)
	}
	if !strings.Contains(distilledCode, "package demo") || !strings.Contains(distilledCode, "func handler40") || !strings.Contains(distilledCode, "[omitted ") {
		t.Fatalf("expected structural signatures + omitted line ranges preserved, got:\n%s", distilledCode)
	}

	var largeArr []any
	for i := 0; i < 40; i++ {
		largeArr = append(largeArr, map[string]any{"idx": i, "payload": strings.Repeat("abcdef", 12)})
	}
	rawJSONArr, _ := json.Marshal(largeArr)
	distilledJSON, _, _, okJSON := distillToolResultDeterministic(string(rawJSONArr), "", "epoch")
	if !okJSON || !strings.Contains(distilledJSON, "_babel_omitted_items") {
		t.Fatalf("expected JSON array distillation with _babel_omitted_items, got ok=%t out=%s", okJSON, distilledJSON)
	}

	// Build an OpenAI chat conversation with 6 historical tool batches + 1 recent batch,
	// checking epoch (every 4 batches) vs aggressive vs prompt_cache_key protection.
	makeConvPayload := func(oldBatches int, withCacheKey bool) map[string]any {
		msgs := make([]any, 0, oldBatches*2+3)
		for b := 0; b < oldBatches; b++ {
			cid := fmt.Sprintf("call_%d", b)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function"}}},
				map[string]any{"role": "tool", "tool_call_id": cid, "content": largeCode},
			)
		}
		// Recent protected tool turn (must stay verbatim in ALL modes)
		msgs = append(msgs,
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_recent", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "call_recent", "content": largeCode},
		)
		payload := map[string]any{"model": "gpt-4o-mini", "messages": msgs}
		if withCacheKey {
			payload["prompt_cache_key"] = "sticky-session-1"
		}
		return payload
	}

	// Epoch mode with 3 old batches (< 4): 0 batches selected -> ZERO prefix mutation!
	var blocks3 []proxyTextBlock
	var orig3, comp3 int
	openAIProxyAdapter.collectBlocks(makeConvPayload(3, false), proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "epoch",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}, &blocks3, &orig3, &comp3)
	for i, b := range blocks3 {
		if b.distillMode != "" {
			t.Fatalf("expected block %d NOT distilled before epoch boundary of 4 old batches, got %q", i, b.distillMode)
		}
	}

	// Epoch mode with 5 old batches: batches 0..3 distilled, batch 4 untouched!
	var blocks5 []proxyTextBlock
	var orig5, comp5 int
	openAIProxyAdapter.collectBlocks(makeConvPayload(5, false), proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "epoch",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}, &blocks5, &orig5, &comp5)
	if len(blocks5) != 5 {
		t.Fatalf("expected 5 historical tool blocks (plus 1 recent excluded), got %d", len(blocks5))
	}
	for i := 0; i < 4; i++ {
		if blocks5[i].distillMode != "epoch" {
			t.Fatalf("expected batch %d in epoch 1 to have distillMode=epoch", i)
		}
	}
	if blocks5[4].distillMode != "" {
		t.Fatalf("expected batch 4 (outside completed 4-batch epoch) to remain non-distilled, got %q", blocks5[4].distillMode)
	}

	// Aggressive mode with 3 old batches: all 3 old batches distilled immediately.
	var blocksAgg []proxyTextBlock
	var origAgg, compAgg int
	openAIProxyAdapter.collectBlocks(makeConvPayload(3, false), proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "aggressive",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}, &blocksAgg, &origAgg, &compAgg)
	for i, b := range blocksAgg {
		if b.distillMode != "aggressive" {
			t.Fatalf("expected batch %d in aggressive mode to distill immediately", i)
		}
	}

	// prompt_cache_key protects against distillation when skip_cache_control=true.
	var blocksKey []proxyTextBlock
	var origKey, compKey int
	openAIProxyAdapter.collectBlocks(makeConvPayload(5, true), proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "epoch",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
	}, &blocksKey, &origKey, &compKey)
	for i, b := range blocksKey {
		if b.distillMode != "" {
			t.Fatalf("expected prompt_cache_key session batch %d NOT distilled, got %q", i, b.distillMode)
		}
	}

	// End-to-end proxy request in aggressive mode increments toolResultDistilledTotal only after 2xx.
	proxyMetrics.toolResultDistilledTotal.Store(0)
	var upstreamCaptured map[string]any
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&upstreamCaptured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 80},
		})
	}))
	defer upstreamSrv.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", BaseURL: upstreamSrv.URL + "/v1/chat/completions", UpstreamURL: upstreamSrv.URL, APIKey: "k", Model: "gpt-4o-mini"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	e2eBody, _ := json.Marshal(makeConvPayload(2, false))
	e2eReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(e2eBody)))
	e2eReq.Header.Set("Content-Type", "application/json")
	e2eReq.Header.Set("Authorization", "Bearer test-key")
	e2eReq.Header.Set("X-Babel-Tool-Result-Distill", "aggressive")
	e2eRec := httptest.NewRecorder()
	openAIProxyHandler(e2eRec, e2eReq)
	if e2eRec.Code != http.StatusOK {
		t.Fatalf("e2e proxy status=%d body=%s", e2eRec.Code, e2eRec.Body.String())
	}
	if proxyMetrics.toolResultDistilledTotal.Load() < 1 {
		t.Fatalf("expected toolResultDistilledTotal >= 1 after aggressive e2e request")
	}
	e2eMsgs := upstreamCaptured["messages"].([]any)
	histMsg := e2eMsgs[1].(map[string]any)["content"].(string)
	recentMsg := e2eMsgs[len(e2eMsgs)-1].(map[string]any)["content"].(string)
	if !strings.Contains(histMsg, "[Babel 历史工具输出蒸馏：") {
		t.Fatalf("expected historical tool output distilled in upstream payload, got %q", histMsg)
	}
	if recentMsg != largeCode {
		t.Fatalf("expected recent tool turn kept byte-identical")
	}

	// HTTP /api/logs policy endpoint validation for new fields.
	mux := newServerMux()
	for _, tc := range []struct {
		body       string
		wantStatus int
		wantMode   string
	}{
		{`{"action":"update_policy","auto_repair_literals":true,"compress_tool_descriptions":true,"tool_result_distill":"epoch"}`, http.StatusOK, "epoch"},
		{`{"action":"update_policy","tool_result_distill":true}`, http.StatusOK, "epoch"},
		{`{"action":"update_policy","tool_result_distill":false}`, http.StatusOK, "off"},
		{`{"action":"update_policy","tool_result_distill":"aggressive"}`, http.StatusOK, "aggressive"},
		{`{"action":"update_policy","tool_result_distill":"invalid_mode"}`, http.StatusBadRequest, ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("body=%s expected status %d, got %d (%s)", tc.body, tc.wantStatus, rec.Code, rec.Body.String())
		}
		if tc.wantStatus == http.StatusOK {
			var resp struct {
				ProxySpeed map[string]any `json:"proxy_speed"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp.ProxySpeed["tool_result_distill"] != tc.wantMode {
				t.Fatalf("expected tool_result_distill=%q, got %v", tc.wantMode, resp.ProxySpeed["tool_result_distill"])
			}
		}
	}
}

func TestCompressToolDescriptionsEndToEndCompileWithPolicy(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyMinRunes = 150
	proxyAsyncWarmup = false
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyPolicyMu.Unlock()

	const toolDesc = "Read local repository files safely with explicit byte offsets, line limits, and deterministic UTF-8 validation."
	const toolDescShort = "Read repo files safely with offsets, limits, UTF-8 validation."
	if r := len([]rune(toolDesc)); r < minToolDescriptionRunes || r >= 150 {
		t.Fatalf("unexpected fixture rune length %d", r)
	}

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		if orig == toolDesc {
			writeModelContent(w, toolDescShort)
			return
		}
		writeModelContent(w, orig)
	}))
	defer compiler.Close()

	var upstreamBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		upstreamBody, _ = decodeProxyPayload(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40}}`)
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "fixture",
		Profiles: map[string]Profile{
			"fixture": {Name: "fixture", APIKey: "k", BaseURL: compiler.URL, UpstreamOpenAI: upstream.URL, Model: "m", TokenEncoding: "estimate"},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	makePayload := func() map[string]any {
		return map[string]any{
			"model": "gpt-4o-mini",
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "read_file",
						"description": toolDesc,
					},
				},
			},
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
	}

	// 1. Direct compileProxyBlocksWithPolicy check.
	payload := makePayload()
	var blocks []proxyTextBlock
	var estOrig, estComp int
	openAIProxyAdapter.collectBlocks(payload, proxyCollectOptions{
		skipCacheControl:         true,
		compressToolDescriptions: true,
		tokenEncoding:            "estimate",
	}, &blocks, &estOrig, &estComp)
	if len(blocks) != 1 || blocks[0].minRunes != minToolDescriptionRunes {
		t.Fatalf("expected 1 collected tool block with minRunes=%d, got %+v", minToolDescriptionRunes, blocks)
	}
	var logIDs []string
	mutated, origTok, savedTok, _, _ := compileProxyBlocksWithPolicy(context.Background(), "openai", blocks, cfg.Profiles["fixture"], getDialect(defaultDialectName), nil, &cfg, &logIDs, &estOrig, &estComp, false, true, nil)
	if !mutated || savedTok <= 0 || origTok <= 0 || len(logIDs) == 0 {
		t.Fatalf("expected 60-149 rune tool description to compile and adopt, got mutated=%v orig=%d saved=%d logIDs=%v", mutated, origTok, savedTok, logIDs)
	}
	gotDesc := payload["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	if gotDesc != toolDescShort {
		t.Fatalf("expected compiled tool description %q, got %q", toolDescShort, gotDesc)
	}

	// 2. End-to-end HTTP proxy request with X-Babel-Compress-Tool-Descriptions: 1.
	rawReq, _ := json.Marshal(makePayload())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-key")
	req.Header.Set("X-Babel-Compress-Tool-Descriptions", "1")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotStatus := rec.Header().Get("X-Babel-Status"); gotStatus != "adopted" {
		t.Fatalf("expected X-Babel-Status=adopted (not fallback/short_prompt), got %q", gotStatus)
	}
	forwardedDesc := upstreamBody["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["description"].(string)
	if forwardedDesc != toolDescShort {
		t.Fatalf("expected upstream to receive compressed tool description %q, got %q", toolDescShort, forwardedDesc)
	}
}

func TestToolSchemaPruningParityAndTokenInflationGuard(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. Cross-protocol tool-description & schema pruning parity (OpenAI Chat, OpenAI Responses, Anthropic, Gemini parameters + parametersJsonSchema).
	longPropDesc := "Please   note   that   in   order   to   resolve   relative   workspace   paths   safely,   always   provide   a   clean   repository-relative   path."
	makeRichSchema := func() map[string]any {
		return map[string]any{
			"$schema":     "https://json-schema.org/draft/2020-12/schema",
			"type":        "object",
			"description": "",
			"examples":    []any{},
			"required":    []any{},
			"deprecated":  false,
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "title": "", "description": longPropDesc},
			},
			"patternProperties": map[string]any{
				"^x_": map[string]any{"type": "string", "nullable": false, "description": longPropDesc},
			},
			"dependentSchemas": map[string]any{
				"path": map[string]any{"type": "object", "readOnly": false, "description": longPropDesc},
			},
		}
	}

	protoPayloads := []struct {
		name     string
		protocol string
		payload  map[string]any
		wantBlks int
	}{
		{
			name:     "openai_chat",
			protocol: "openai",
			payload: map[string]any{
				"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "read_file", "description": longPropDesc, "parameters": makeRichSchema()}}},
			},
			wantBlks: 4,
		},
		{
			name:     "openai_responses",
			protocol: "openai",
			payload: map[string]any{
				"tools": []any{map[string]any{"type": "function", "name": "read_file", "description": longPropDesc, "parameters": makeRichSchema()}},
			},
			wantBlks: 4,
		},
		{
			name:     "anthropic",
			protocol: "anthropic",
			payload: map[string]any{
				"tools": []any{map[string]any{"name": "read_file", "description": longPropDesc, "input_schema": makeRichSchema()}},
			},
			wantBlks: 4,
		},
		{
			name:     "gemini_parameters_and_parametersJsonSchema",
			protocol: "gemini",
			payload: map[string]any{
				"tools": []any{map[string]any{
					"functionDeclarations": []any{
						map[string]any{"name": "read_file", "description": longPropDesc, "parameters": makeRichSchema()},
						map[string]any{"name": "write_file", "description": longPropDesc, "parametersJsonSchema": makeRichSchema()},
					},
				}},
			},
			wantBlks: 8,
		},
	}

	for _, tc := range protoPayloads {
		t.Run(tc.name, func(t *testing.T) {
			tools := tc.payload["tools"].([]any)
			var blocks []proxyTextBlock
			var estOrig, estComp int
			if tc.protocol == "gemini" {
				var prot bool
				collectGeminiToolsBlocks(context.Background(), tools, false, true, "o200k_base", &prot, &blocks, &estOrig, &estComp)
			} else {
				_ = collectToolsBlocksWithPolicy(context.Background(), tools, true, true, "o200k_base", &blocks, &estOrig, &estComp)
			}
			if len(blocks) != tc.wantBlks {
				t.Fatalf("%s: expected %d collected description blocks (including patternProperties/dependentSchemas), got %d", tc.name, tc.wantBlks, len(blocks))
			}

			var estOnlyOrig, estOnlyComp int
			estimateToolsDescriptionsTokensWithContext(context.Background(), tools, "o200k_base", &estOnlyOrig, &estOnlyComp)
			if estOnlyOrig <= 0 || estOnlyOrig != estOnlyComp {
				t.Fatalf("%s: unexpected estimateToolsDescriptionsTokensWithContext: %d vs %d", tc.name, estOnlyOrig, estOnlyComp)
			}

			origTok, savedTok, beforeJSON, afterJSON, ok := compactUnprotectedToolSchemasDetailsWithOptions(tc.protocol, tc.payload, true, true, "o200k_base", true)
			if !ok || savedTok <= 0 || origTok <= savedTok {
				t.Fatalf("%s: expected schema+description pruning savings, got ok=%v orig=%d saved=%d", tc.name, ok, origTok, savedTok)
			}
			if strings.Contains(afterJSON, `"deprecated":false`) || strings.Contains(afterJSON, `"examples":[]`) || strings.Contains(afterJSON, `"nullable":false`) || strings.Contains(afterJSON, `"readOnly":false`) {
				t.Fatalf("%s: expected zero-semantics schema boilerplate pruned, got %s", tc.name, afterJSON)
			}
			if !strings.Contains(afterJSON, `"$schema"`) || len(afterJSON) >= len(beforeJSON) {
				t.Fatalf("%s: expected $schema preserved and output shorter", tc.name)
			}
		})
	}

	// 2. Non-inflation guard in compileProxyBlocksWithPolicy / translatePrecompiledToolResultBlock.
	origText := "short payload that must never be inflated by any candidate"
	origTok := countProxyTokens(origText, "o200k_base")
	inflatedCandidate := strings.Repeat("inflated replacement tokens ", 8)
	inflatedTok := countProxyTokens(inflatedCandidate, "o200k_base")
	if inflatedTok <= origTok {
		t.Fatalf("test setup error: expected inflatedTok > origTok")
	}
	applied := false
	current := origText
	blocks := []proxyTextBlock{
		{
			role:                 "tool_result",
			text:                 origText,
			localOnly:            true,
			apply:                func(v string) { applied = true; current = v },
			precompiled:          inflatedCandidate,
			precompiledOrigTok:   origTok,
			precompiledCompTok:   inflatedTok,
			precompiledDistilled: false,
		},
	}
	var logIDs []string
	var estOrig, estComp int
	prof := Profile{Name: "p", Model: "m", TokenEncoding: "o200k_base"}
	mutated, repOrig, repSaved, compactedCnt, distilledCnt := compileProxyBlocksWithPolicy(
		context.Background(), "openai", blocks, prof, getDialect(defaultDialectName), nil, nil, &logIDs, &estOrig, &estComp, false, false, nil,
	)
	if mutated || applied || current != origText || repOrig != 0 || repSaved != 0 || compactedCnt != 0 || distilledCnt != 0 {
		t.Fatalf("expected inflated candidate rejected: mutated=%v applied=%v orig=%d saved=%d compacted=%d distilled=%d",
			mutated, applied, repOrig, repSaved, compactedCnt, distilledCnt)
	}
	if estOrig != origTok || estComp != origTok {
		t.Fatalf("expected estOrig/estComp unchanged (%d), got estOrig=%d estComp=%d", origTok, estOrig, estComp)
	}

	// 3. Epoch-mode duplicate elision marks toolDistilled=true only for epoch-eligible turns and keeps accurate counters.
	largeDup := makeNumberedGoSourceToolOutput(180)
	epochPayload := map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e1", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "e1", "content": largeDup},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e2", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "e2", "content": makeNumberedGoSourceToolOutput(181)},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e3", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "e3", "content": makeNumberedGoSourceToolOutput(182)},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e4", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "e4", "content": largeDup},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "e_recent", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "e_recent", "content": "recent verbatim turn"},
		},
	}
	var eBlocks []proxyTextBlock
	var eEstOrig, eEstComp int
	openAIProxyAdapter.collectBlocks(epochPayload, proxyCollectOptions{
		skipCacheControl:        true,
		compressToolResults:     true,
		toolResultDistill:       "epoch",
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &eBlocks, &eEstOrig, &eEstComp)
	var eLogIDs []string
	eMut, _, eSaved, eCompCnt, eDistCnt := compileProxyBlocksWithPolicy(
		context.Background(), "openai", eBlocks, prof, getDialect(defaultDialectName), nil, nil, &eLogIDs, &eEstOrig, &eEstComp, false, false, nil,
	)
	if !eMut || eSaved <= 0 || eCompCnt != 4 || eDistCnt != 4 {
		t.Fatalf("expected all 4 epoch-1 blocks compacted & distilled (with e1 deduped to e4), got mut=%v saved=%d comp=%d dist=%d",
			eMut, eSaved, eCompCnt, eDistCnt)
	}
	eMsgs := epochPayload["messages"].([]any)
	e1Out := eMsgs[1].(map[string]any)["content"].(string)
	e4Out := eMsgs[7].(map[string]any)["content"].(string)
	if !strings.Contains(e1Out, "[Babel 历史工具输出蒸馏：") || !strings.Contains(e1Out, "call_id=e4 turn=4") {
		t.Fatalf("expected e1 deduped with distill prefix referencing e4 turn=4, got %q", e1Out)
	}
	if !strings.Contains(e4Out, "[Babel 历史工具输出蒸馏：保留首尾与结构签名") {
		t.Fatalf("expected newest copy e4 structurally distilled (not deduped), got %q", e4Out)
	}
}
