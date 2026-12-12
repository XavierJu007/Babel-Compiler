package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalCompressDeterministicJSONAndLiterals(t *testing.T) {
	prettyJSON := "{\n  \"service\": \"refund-engine\",\n  \"max_amount\": 500,\n  \"strict\": true,\n  \"rules\": [\n    \"never_delete_ledger\",\n    \"require_audit_id\"\n  ]\n}"
	comp, origTok, compTok, changed := localCompressDeterministic(prettyJSON, "o200k_base", []string{"refund-engine"})
	if !changed {
		t.Fatalf("expected pretty JSON to compress cleanly")
	}
	if compTok >= origTok {
		t.Fatalf("expected compressed JSON tokens (%d) < original (%d)", compTok, origTok)
	}
	if !json.Valid([]byte(comp)) {
		t.Fatalf("compressed JSON is invalid: %q", comp)
	}
	if strings.Contains(comp, "\n  ") {
		t.Fatalf("expected minified single-line JSON, got %q", comp)
	}
}

func TestLocalCompressDeterministicPreservesProtectedRegions(t *testing.T) {
	input := strings.Join([]string{
		"---",
		"name:   keep-yaml-spacing",
		"version: 1",
		"---",
		"",
		"Setext Heading",
		"---",
		"",
		"Please note that   every request must never skip `checkOrder(id)`   or  \"quoted   literal\".",
		"",
		"---",
		"",
		"",
		"In order to see docs visit https://example.com/a/b?x=1&y=2   now.",
		"",
		"| Column A   |   Column B   |",
		"| :--------- | -----------: |",
		"| `val_1`    |        >= 50 |",
		"",
		"```go",
		"// Keep   internal   spacing & --- untouched",
		"const limit = 100",
		"```",
	}, "\n")

	comp, origTok, compTok, changed := localCompressDeterministic(input, "o200k_base", nil)
	if !changed {
		t.Fatalf("expected markdown/whitespace sample to compress")
	}
	if compTok >= origTok {
		t.Fatalf("expected token reduction: %d -> %d", origTok, compTok)
	}
	for _, mustKeep := range []string{
		"name:   keep-yaml-spacing",
		"Setext Heading\n---",
		"`checkOrder(id)`",
		"\"quoted   literal\"",
		"https://example.com/a/b?x=1&y=2",
		"|`val_1`|>= 50|",
		"|:---|---:|",
		"// Keep   internal   spacing & --- untouched",
		"const limit = 100",
		"must never skip",
	} {
		if !strings.Contains(comp, mustKeep) {
			t.Fatalf("missing protected fragment %q in %q", mustKeep, comp)
		}
	}
	if strings.Contains(comp, "Please note that") {
		t.Fatalf("expected conservative boilerplate prefix to be stripped: %q", comp)
	}
	if !strings.Contains(comp, "To see docs visit") {
		t.Fatalf("expected 'In order to ' -> 'To ': %q", comp)
	}
}

func TestTryFastCompileStrategyShortPromptSkipsLLM(t *testing.T) {
	isolateCompilerState(t)

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		http.Error(w, "unexpected remote call", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := Profile{Name: "test", BaseURL: srv.URL, APIKey: "k", Model: "m", TokenEncoding: "o200k_base"}
	dialect, err := composeDialect(defaultDialectName, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	shortPrompt := "禁止删除线上订单，金额 >= 500 元必须由财务复核。"
	resp, handled, err := tryFastCompileStrategy(CompileReq{
		Text:       shortPrompt,
		Strategy:   "auto",
		StrictGate: true,
	}, p, dialect)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !handled {
		t.Fatalf("expected short prompt in auto mode to be handled locally without LLM")
	}
	if resp.Strategy != "passthrough" || resp.Compiled != shortPrompt {
		t.Fatalf("expected passthrough of short prompt, got strategy=%q compiled=%q", resp.Strategy, resp.Compiled)
	}
	if resp.Validation.Status != "passed" || resp.Validation.Method != "local_fast" {
		t.Fatalf("unexpected validation result: %+v", resp.Validation)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 remote LLM calls, got %d", llmCalls.Load())
	}

	// Same short prompt in "deep" mode must NOT short-circuit.
	_, handledDeep, err := tryFastCompileStrategy(CompileReq{
		Text:     shortPrompt,
		Strategy: "deep",
	}, p, dialect)
	if err != nil || handledDeep {
		t.Fatalf("expected deep strategy not to short-circuit, got handled=%t err=%v", handledDeep, err)
	}

	// Legacy empty strategy also stays unchanged.
	_, handledLegacy, err := tryFastCompileStrategy(CompileReq{
		Text: shortPrompt,
	}, p, dialect)
	if err != nil || handledLegacy {
		t.Fatalf("expected empty strategy not to short-circuit, got handled=%t err=%v", handledLegacy, err)
	}
}

func TestDoCompileAutoStrategyFallsBackWhenLLMExpands(t *testing.T) {
	isolateCompilerState(t)

	// Build a prompt above autoMinLLMRunes & autoMinLLMTokens that has extra whitespace
	// so LLM expansion triggers automatic fallback to shorter local/original output.
	longCompact := "System rules for automated release pipelines:\n\n" +
		strings.Repeat("- Always check checksum SHA256 before deploying artifact build_2026.\n", 6)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message": map[string]string{
					"content": "expanded_long_output_header\n" + strings.Repeat("├─ verbose unnecessary explanatory expansion line with extra tokens\n", 14),
				},
			}},
		})
	}))
	defer srv.Close()

	out, err := doCompileContext(context.Background(), CompileReq{
		Text:          longCompact,
		Strategy:      "auto",
		BaseURL:       srv.URL,
		APIKey:        "test-key",
		Model:         "test-model",
		TokenEncoding: "o200k_base",
		StrictGate:    true,
		NoCache:       true,
	})
	if err != nil {
		t.Fatalf("expected auto fallback rather than error when LLM expands, got %v", err)
	}
	if out.Stats.CompiledTokens > out.Stats.OriginalTokens {
		t.Fatalf("auto strategy expanded tokens: %d -> %d", out.Stats.OriginalTokens, out.Stats.CompiledTokens)
	}
	if out.Strategy != "passthrough" && out.Strategy != "local_fast" {
		t.Fatalf("expected passthrough or local_fast fallback, got %q", out.Strategy)
	}
	if out.Validation.Status != "passed" || out.Validation.Method != "local_fast" {
		t.Fatalf("unexpected fallback validation: %+v", out.Validation)
	}
}

func TestProxyLocalFastPathColdStartAndJSON(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	configureProxySpeedDefaults()

	proxyPolicyMu.Lock()
	proxyAsyncWarmup = true
	proxyLocalFastPath = true
	proxySkipNonProse = true
	proxyMinRunes = 40
	proxyPolicyMu.Unlock()

	var compilerHits atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"∀order: check auth"}}]}`))
	}))
	defer compiler.Close()

	var upstreamBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		_, _ = json.NewDecoder(r.Body).Token()
		_ = buf
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10}}`))
	}))
	defer upstream.Close()
	_ = upstreamBody

	p := Profile{Name: "test", BaseURL: compiler.URL, APIKey: "k", Model: "m", UpstreamURL: upstream.URL, TokenEncoding: "o200k_base"}
	dialect, err := composeDialect(defaultDialectName, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	prettyJSON := "{\n  \"service\": \"orders\",\n  \"max_retries\": 3,\n  \"strict\": true,\n  \"description\": \"Never skip signature verification for any incoming webhook event payload.\"\n}"
	compJSON, _, _, _ := translateMessageBlockWithOptions(context.Background(), "openai", "user", prettyJSON, p, dialect, nil, nil, nil, false)
	if !strings.HasPrefix(compJSON, "{\"") || strings.Contains(compJSON, "\n  ") {
		t.Fatalf("expected SkipNonProse + LocalFastPath to compact JSON, got %q", compJSON)
	}

	proseCold := "Please note that   every request must check `verifySig(req)`   before touching ledger rows.\n\n---\n\n\n| Field   | Rule   |\n| :------ | :----- |\n| `id`    | >= 1   |"
	compProse, _, origTok, compTok := translateMessageBlockWithOptions(context.Background(), "openai", "user", proseCold, p, dialect, nil, nil, nil, false)
	drainShadowWarmup(2 * time.Second)
	if compTok >= origTok || compProse == proseCold {
		t.Fatalf("expected cold-start LocalFastPath compression (%d -> %d): %q", origTok, compTok, compProse)
	}
	if !strings.Contains(compProse, "`verifySig(req)`") || !strings.Contains(compProse, "|`id`|>= 1|") {
		t.Fatalf("protected tokens lost in proxy fast path: %q", compProse)
	}

	logsMutex.RLock()
	if len(proxyLogs) < 2 || proxyLogs[0].Decision != "local_fast" || proxyLogs[1].Decision != "local_fast" {
		logsMutex.RUnlock()
		t.Fatalf("expected local_fast proxy decisions, got %+v", proxyLogs)
	}
	logsMutex.RUnlock()
}

func TestLocalCompressDeterministicHTMLCommentsATXFullwidthAndMultiPass(t *testing.T) {
	input := strings.Join([]string{
		"---",
		"owner:   platform-ops",
		"---",
		"",
		"## 审批与风控规则 ##",
		"<!-- internal note: generated draft -->",
		"",
		"────────────────────────────────",
		"",
		"　　温馨提示：  单笔金额 >= 500 元 ， 必须由主管审批 （ 不可跳过 ） 。",
		"As a reminder,   please verify   `user_id`   prior to   running   at this point in time.",
		"",
		"```html",
		"<!-- Keep code comment   intact -->",
		"```",
	}, "\n")

	comp, origTok, compTok, changed := localCompressDeterministic(input, "o200k_base", nil)
	if !changed {
		t.Fatalf("expected upgraded Tier-0 local pass to compress input")
	}
	if compTok >= origTok {
		t.Fatalf("expected compressed tokens (%d) < original (%d)", compTok, origTok)
	}
	for _, mustKeep := range []string{
		"owner:   platform-ops",
		"## 审批与风控规则",
		"<!-- internal note: generated draft -->",
		"单笔金额 >= 500 元，必须由主管审批（不可跳过）。",
		"`user_id`",
		"<!-- Keep code comment   intact -->",
	} {
		if !strings.Contains(comp, mustKeep) {
			t.Fatalf("missing expected preserved content %q in %q", mustKeep, comp)
		}
	}
	for _, mustDrop := range []string{
		"## 审批与风控规则 ##",
		"────────────────────────────────",
		"　　",
		"温馨提示：",
		"As a reminder,",
		" prior to ",
		" at this point in time",
	} {
		if strings.Contains(comp, mustDrop) {
			t.Fatalf("expected %q to be removed/compacted in %q", mustDrop, comp)
		}
	}
	if !strings.Contains(comp, "before running now.") {
		t.Fatalf("expected multi-pass mid-sentence boilerplate compaction in %q", comp)
	}
	if issues := checkDeterministicInvariants(input, comp, nil); len(issues) != 0 {
		t.Fatalf("Tier-0 output failed deterministic invariants: %v", issues)
	}
}

func TestTier05StructuralToolResultAndSchemaLosslessCompression(t *testing.T) {
	input := strings.Join([]string{
		"  <instructions>",
		"",
		"| Field      | Rule           | Boundary     |",
		"| ---------- | :------------: | -----------: |",
		"| `user_id`  | required       | >= 1         |",
		"",
		"- Top item",
		"    - Sub item A",
		"        - Leaf item B",
		"",
		"```xml",
		"    <instructions>",
		"",
		"    - Preserve code block indentation",
		"```",
		"",
		"  </instructions>",
	}, "\n")

	comp, origTok, compTok, changed := localCompressDeterministic(input, "o200k_base", nil)
	if !changed || compTok >= origTok {
		t.Fatalf("expected Tier-0.5 to compress XML/table/list input (%d -> %d): %q", origTok, compTok, comp)
	}
	for _, want := range []string{
		"|---|---|---|",
		"|---|---:|",
		"\n<instructions>\n",
		"\n  - Sub item A\n",
		"\n    - Leaf item B\n",
		"    - Preserve code block indentation",
		"</instructions>",
	} {
		// Normalize expected first line check for <instructions>.
		if want == "\n<instructions>\n" {
			if !strings.HasPrefix(comp, "<instructions>\n|") {
				t.Fatalf("expected trimmed <instructions> wrapper without leading blank line, got:\n%s", comp)
			}
			continue
		}
		if want == "|---|---:|" {
			if !strings.Contains(comp, "|---|:---:|---:|") {
				t.Fatalf("expected collapsed table alignment separator, got:\n%s", comp)
			}
			continue
		}
		if want == "|---|---|---|" {
			continue
		}
		if !strings.Contains(comp, want) {
			t.Fatalf("expected %q in compressed output:\n%s", want, comp)
		}
	}
	if issues := checkDeterministicInvariants(input, comp, nil); len(issues) != 0 {
		t.Fatalf("Tier-0.5 violated invariants: %v", issues)
	}

	// Tool result cleaner strips ANSI escapes + minifies pretty JSON cleanly.
	ansiJSON := "\x1b[32m{\n  \"status\": \"ok\",\n  \"exit_code\": 0,\n  \"message\": \"All 12 tests passed\"\n}\x1b[0m"
	toolOut, tOrig, tComp, tChanged := localCompressToolResult(ansiJSON, "o200k_base", nil)
	if !tChanged || tComp >= tOrig || strings.Contains(toolOut, "\x1b[") || !strings.HasPrefix(toolOut, `{"`) {
		t.Fatalf("unexpected tool result cleanup (%d->%d, changed=%t): %q", tOrig, tComp, tChanged, toolOut)
	}

	// Lossless JSON schema pruning drops empty description/examples, redundant title; keeps $schema dialect URI, enum/required/non-empty desc.
	schema := map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"type":        "object",
		"description": "",
		"examples":    []any{},
		"required":    []any{"order_id"},
		"properties": map[string]any{
			"order_id": map[string]any{
				"type":        "string",
				"title":       "order_id",
				"description": "Exact order identifier",
				"pattern":     "^ORD-[0-9]+$",
			},
			"mode": map[string]any{
				"type":  "string",
				"title": "Execution Mode",
				"enum":  []any{"fast", "strict"},
			},
		},
	}
	if !compactJSONSchemaLossless(schema) {
		t.Fatalf("expected schema boilerplate to be pruned")
	}
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("$schema dialect URI must be preserved, got %v", schema["$schema"])
	}
	if _, exists := schema["description"]; exists {
		t.Fatalf("empty description should be pruned")
	}
	if _, exists := schema["examples"]; exists {
		t.Fatalf("empty examples should be pruned")
	}
	props := schema["properties"].(map[string]any)
	orderProp := props["order_id"].(map[string]any)
	if orderProp["title"] != "order_id" {
		t.Fatalf("non-empty title must be preserved for LLM tool contract fidelity, got %+v", orderProp)
	}
	if orderProp["description"] != "Exact order identifier" || orderProp["pattern"] != "^ORD-[0-9]+$" {
		t.Fatalf("real schema constraints were lost: %+v", orderProp)
	}
	modeProp := props["mode"].(map[string]any)
	if modeProp["title"] != "Execution Mode" {
		t.Fatalf("meaningful distinct title should be preserved: %+v", modeProp)
	}
}

func TestTier05ToolResultOSCProgressAndEmbeddedJSON(t *testing.T) {
	oscAndCR := "\x1b]0;deploy-step\x07\x1b[32mConnecting...\r\x1b[33mUploading artifacts...\r\x1b[36mUploaded 14 files in 3.2s\x1b[0m\r\n" +
		"\x1b]8;;https://example.com/build/99\x1b\\https://example.com/build/99\x1b]8;;\x1b\\\r\n"
	out, origTok, compTok, changed := localCompressToolResult(oscAndCR, "o200k_base", nil)
	if !changed || compTok >= origTok {
		t.Fatalf("expected Tier-0.5 OSC/CR cleanup to save tokens: changed=%v %d->%d out=%q", changed, origTok, compTok, out)
	}
	for _, want := range []string{"Uploaded 14 files in 3.2s", "https://example.com/build/99"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected cleaned output to retain %q, got %q", want, out)
		}
	}
	if strings.Contains(out, "Connecting...") || strings.Contains(out, "\x1b") || strings.Contains(out, "\x07") {
		t.Fatalf("expected OSC/CSI and overwritten CR spinner frames stripped, got %q", out)
	}

	if got := resolveTerminalCRProgress("first\r\nsecond\r\n"); got != "first\r\nsecond\r\n" {
		t.Fatalf("expected CRLF endings without bare CR redraw to stay untouched, got %q", got)
	}

	numericProgressWithJSON := "Downloading 10%\rDownloading 50%\rComplete\n{\n  \"status\": \"ok\",\n  \"items\": [\n    {\n      \"id\": \"ord-9\",\n      \"count\": 3\n    }\n  ]\n}\n"
	mixedOut, mixedOrigTok, mixedCompTok, mixedChanged := localCompressToolResult(numericProgressWithJSON, "o200k_base", nil)
	if !mixedChanged || mixedCompTok >= mixedOrigTok {
		t.Fatalf("expected embedded JSON compaction even when numeric CR invariant guards CR frames: changed=%v %d->%d", mixedChanged, mixedOrigTok, mixedCompTok)
	}
	for _, want := range []string{"10%", "50%", `{"status":"ok","items":[{"id":"ord-9","count":3}]}`} {
		if !strings.Contains(mixedOut, want) {
			t.Fatalf("expected %q in output, got %q", want, mixedOut)
		}
	}

	fencedExample := "Result:\n```json\n{\n  \"keep\": true\n}\n```\nTail:\n{\n  \"compact\": true,\n  \"nested\": [\n    1,\n    2\n  ]\n}\n"
	embeddedOnly := compactEmbeddedJSONBlocks(fencedExample)
	if !strings.Contains(embeddedOnly, "```json\n{\n  \"keep\": true\n}\n```") {
		t.Fatalf("expected fenced JSON inside markdown fence to remain untouched, got %q", embeddedOnly)
	}
	if !strings.Contains(embeddedOnly, `{"compact":true,"nested":[1,2]}`) {
		t.Fatalf("expected bare embedded multi-line JSON block outside fence to compact, got %q", embeddedOnly)
	}

	extendedSchema := map[string]any{
		"type":                 "object",
		"required":             []any{},
		"additionalProperties": false,
		"$comment":             "must use UTC ISO-8601 timestamps",
		"properties": map[string]any{
			"id": map[string]any{
				"type":       "string",
				"deprecated": false,
				"$comment":   "   ",
			},
			"legacy": map[string]any{
				"type":       "string",
				"deprecated": true,
			},
		},
	}
	if !compactJSONSchemaLossless(extendedSchema) {
		t.Fatalf("expected extended boilerplate (empty required, deprecated:false, empty $comment) to be pruned")
	}
	if _, exists := extendedSchema["required"]; exists {
		t.Fatalf("empty required slice should be pruned")
	}
	if extendedSchema["$comment"] != "must use UTC ISO-8601 timestamps" {
		t.Fatalf("non-empty $comment must be preserved, got %v", extendedSchema["$comment"])
	}
	if ap, exists := extendedSchema["additionalProperties"]; !exists || ap != false {
		t.Fatalf("additionalProperties:false must NEVER be pruned, got exists=%v val=%v", exists, ap)
	}
	extProps := extendedSchema["properties"].(map[string]any)
	if _, exists := extProps["id"].(map[string]any)["deprecated"]; exists {
		t.Fatalf("deprecated:false should be pruned")
	}
	if _, exists := extProps["id"].(map[string]any)["$comment"]; exists {
		t.Fatalf("whitespace-only $comment should be pruned")
	}
	if extProps["legacy"].(map[string]any)["deprecated"] != true {
		t.Fatalf("deprecated:true must be preserved")
	}

	spacedCanary := "Release Pipeline Gatekeeper: require HTTP 5xx < 0.5% and p99 <= 450ms.\n" +
		"```json\n{ \"in_fence\": true }\n```\n" +
		`Return JSON only: { "sequence": [ "staging", "canary", "production" ], "canary_traffic_pct": 5, "canary_minutes": 20, "max_error_pct": 0.5, "rollback_p99_ms": 450 }.`
	compCanary, origTokC, compTokC, changedC := localCompressDeterministic(spacedCanary, "o200k_base", nil)
	if !changedC || compTokC >= origTokC {
		t.Fatalf("expected inline spaced JSON to minify via localCompressDeterministic: changed=%v %d->%d", changedC, origTokC, compTokC)
	}
	if !strings.Contains(compCanary, "```json\n{ \"in_fence\": true }\n```") {
		t.Fatalf("expected fenced code JSON to stay untouched, got %q", compCanary)
	}
	if !strings.Contains(compCanary, `{"sequence":["staging","canary","production"],"canary_traffic_pct":5,"canary_minutes":20,"max_error_pct":0.5,"rollback_p99_ms":450}`) {
		t.Fatalf("expected inline JSON to be minified losslessly, got %q", compCanary)
	}
}

func TestTier05ToolResultBannersWideColumnsAndRepeatedLines(t *testing.T) {
	// 1. Decorative banners & test runner headers outside code fences; Setext headings stay intact.
	withBanners := "Setext Title\n================\n\n" +
		"======================================== test session starts ========================================\n" +
		"----------------------------------------\n" +
		"```txt\n======================================== fenced ========================================\n```\n" +
		"FAILED tests/auth_test.py::test_token_expiry\n" +
		"======================================== 1 failed, 12 passed in 0.42s ========================================\n"
	compBan, banOrig, banComp, banChanged := localCompressToolResult(withBanners, "o200k_base", nil)
	if !banChanged || banComp >= banOrig {
		t.Fatalf("expected banner compaction to save tokens: changed=%v %d->%d", banChanged, banOrig, banComp)
	}
	for _, want := range []string{
		"Setext Title\n================",
		"=== test session starts ===",
		"=== 1 failed, 12 passed in 0.42s ===",
		"```txt\n======================================== fenced ========================================\n```",
		"FAILED tests/auth_test.py::test_token_expiry",
	} {
		if !strings.Contains(compBan, want) {
			t.Fatalf("missing %q after banner compaction; got:\n%s", want, compBan)
		}
	}

	// 2. Wide aligned CLI columns collapse cleanly outside fenced code & inline quotes.
	wideTable := "NAME                        READY     STATUS      RESTARTS   AGE\n" +
		"payment-api-6d9c8           1/1       Running     0          12m\n" +
		"`  preserve   inline  `     \"  keep   quoted  \"   worker-2   Active\n"
	wideOnly := compactWideAlignedColumns(wideTable)
	for _, want := range []string{
		"NAME  READY  STATUS  RESTARTS  AGE",
		"payment-api-6d9c8  1/1  Running  0  12m",
		"`  preserve   inline  `  \"  keep   quoted  \"  worker-2  Active",
	} {
		if !strings.Contains(wideOnly, want) {
			t.Fatalf("expected wide column %q in compacted output, got:\n%s", want, wideOnly)
		}
	}
	if _, oTok, cTok, changed := localCompressToolResult(wideTable, "o200k_base", nil); !changed || cTok >= oTok {
		t.Fatalf("expected wide table localCompressToolResult to save tokens: changed=%v %d->%d", changed, oTok, cTok)
	}

	// 3. Consecutive repeated lines fold cleanly outside code fences while keeping first line & unique lines.
	repeatedLog := "step 1: migrate_schema start\n" +
		strings.Repeat("DEPRECATION WARNING: legacy v1 signer will be removed in v2.\n", 15) +
		"```log\nrepeat line inside fence\nrepeat line inside fence\nrepeat line inside fence\n```\n" +
		"step 2: migrate_schema done\n"
	repOut, repOrig, repComp, repChanged := localCompressToolResult(repeatedLog, "o200k_base", nil)
	if !repChanged || repComp >= repOrig {
		t.Fatalf("expected repeated log folding to save tokens: changed=%v %d->%d", repChanged, repOrig, repComp)
	}
	for _, want := range []string{
		"step 1: migrate_schema start",
		"DEPRECATION WARNING: legacy v1 signer will be removed in v2.",
		"[... repeated 14 more times]",
		"```log\nrepeat line inside fence\nrepeat line inside fence\nrepeat line inside fence\n```",
		"step 2: migrate_schema done",
	} {
		if !strings.Contains(repOut, want) {
			t.Fatalf("missing %q after repeat folding; got:\n%s", want, repOut)
		}
	}
}

func TestJSONSpanScanIsLinearOnPathologicalBraces(t *testing.T) {
	pathological := strings.Repeat("{\n", 30000)
	start := time.Now()
	spans := findValidJSONSpansOutsideFences(pathological, nil, nil, 0)
	compacted := compactEmbeddedJSONBlocks(pathological)
	out, _, _, changed := localCompressDeterministic(pathological, "", nil)
	elapsed := time.Since(start)

	if len(spans) != 0 {
		t.Fatalf("expected 0 valid JSON spans on unclosed braces, got %d", len(spans))
	}
	if compacted != pathological {
		t.Fatalf("expected unclosed brace text to remain unchanged")
	}
	if changed && out == "" {
		t.Fatalf("unexpected empty compressed output")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected O(N) budgeted JSON scan to finish quickly, took %v", elapsed)
	}

	mixed := strings.Repeat("{\n", 200) + "Intro line\n{\n  \"ok\": true,\n  \"count\": 3\n}\nOutro line"
	mixedOut := compactEmbeddedJSONBlocks(mixed)
	if !strings.Contains(mixedOut, `{"ok":true,"count":3}`) {
		t.Fatalf("expected valid embedded JSON after moderate unclosed braces to still compact, got:\n%s", mixedOut)
	}
}

func TestHasPrunableToolSchemasFastSkipsCleanSchemas(t *testing.T) {
	cleanTools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "search_files",
				"description": "Search workspace files by glob pattern.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{
							"type":        "string",
							"title":       "Glob Pattern",
							"description": "Pattern to match",
						},
					},
					"required":   []any{"pattern"},
					"deprecated": true,
				},
			},
		},
	}
	if hasPrunableToolsListSchemas(cleanTools, false) {
		t.Fatalf("expected clean schemas to fast-skip pruning check")
	}
	if saved, ok := measurePrunedToolsSavings(cleanTools, true, false); ok || saved != 0 {
		t.Fatalf("expected clean schemas to return (0, false), got (%d, %v)", saved, ok)
	}

	dirtyTools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "search_files",
				"parameters": map[string]any{
					"type":    "object",
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"properties": map[string]any{
						"pattern": map[string]any{
							"type":     "string",
							"title":    "pattern",
							"examples": []any{},
						},
					},
					"required": []any{},
				},
			},
		},
		map[string]any{
			"type":          "function",
			"cache_control": map[string]any{"type": "ephemeral"},
			"function": map[string]any{
				"name": "cached_tool",
			},
		},
	}
	if hasPrunableToolsListSchemas(dirtyTools, true) {
		t.Fatalf("expected tool before cache_control marker to be skipped when skipCacheControl=true")
	}
	if !hasPrunableToolsListSchemas(dirtyTools, false) {
		t.Fatalf("expected dirty schema to be detected when skipCacheControl=false")
	}
	if saved, ok := measurePrunedToolsSavings(dirtyTools, true, false); !ok || saved <= 0 {
		t.Fatalf("expected positive token savings on dirty cloned schema, got (%d, %v)", saved, ok)
	}
	// Verify cloneFirst=true preserved caller's original schema fields.
	fnParams := dirtyTools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, exists := fnParams["$schema"]; !exists {
		t.Fatalf("expected cloneFirst=true to leave original tool schema untouched")
	}

	// Verify schema traversal depth limit stops deep recursion cleanly.
	root := map[string]any{"type": "object"}
	cur := root
	for depth := 1; depth <= maxSchemaTraversalDepth+4; depth++ {
		next := map[string]any{"type": "object"}
		if depth == maxSchemaTraversalDepth+2 {
			next["$comment"] = "beyond_depth_cap"
		}
		cur["properties"] = map[string]any{"nested": next}
		cur = next
	}
	if hasPrunableJSONSchema(root) {
		t.Fatalf("expected $comment beyond maxSchemaTraversalDepth (%d) not to trigger pruning", maxSchemaTraversalDepth)
	}
	if compactJSONSchemaLossless(root) {
		t.Fatalf("expected compactJSONSchemaLossless not to mutate nodes beyond maxSchemaTraversalDepth")
	}
}

func TestDistillToolResultPreservesNDJSONAndJSONL(t *testing.T) {
	var lines []string
	for i := 1; i <= 150; i++ {
		lines = append(lines, fmt.Sprintf(`{"id":%d,"status":"ok","msg":"record_%03d_payload_for_ndjson_distill_test"}`, i, i))
	}
	lines = append(lines, `{"id":151,"status":"error","msg":"tail_final_record_must_remain"}`)
	ndjson := strings.Join(lines, "\n")

	for _, mode := range []string{"epoch", "aggressive"} {
		distilled, origTok, compTok, changed := distillToolResultDeterministic(ndjson, "o200k_base", mode)
		if !changed || compTok >= origTok {
			t.Fatalf("mode=%s expected NDJSON log distillation to save tokens: changed=%v %d->%d", mode, changed, origTok, compTok)
		}
		if !strings.Contains(distilled, `"id":1`) || !strings.Contains(distilled, `"tail_final_record_must_remain"`) {
			t.Fatalf("mode=%s NDJSON distillation truncated records (must keep head and tail): %s", mode, distilled)
		}
	}

	// Single valid JSON array must still take the structural JSON distillation path.
	arr := make([]map[string]any, 0, 40)
	for i := 1; i <= 40; i++ {
		arr = append(arr, map[string]any{"id": i, "payload": strings.Repeat("x", 60)})
	}
	rawArr, _ := json.Marshal(arr)
	distilledJSON, _, _, changedJSON := distillToolResultDeterministic(string(rawArr), "o200k_base", "epoch")
	if !changedJSON || !json.Valid([]byte(distilledJSON)) {
		t.Fatalf("expected single valid JSON array to distill as valid JSON, changed=%v out=%s", changedJSON, distilledJSON)
	}
}

func TestLocalCompactToolDescriptionPreservesIndentedCodeAndNestedLists(t *testing.T) {
	withIndentedCode := "Usage:\n\n    if x:\n        return 1\n\nExtra   spaces   here."
	compCode, changedCode := localCompactToolDescription(withIndentedCode)
	if !changedCode {
		t.Fatalf("expected whitespace compaction on prose line")
	}
	if !strings.Contains(compCode, "    if x:\n        return 1") {
		t.Fatalf("expected 4-space indented code block to keep indentation, got %q", compCode)
	}
	if !strings.Contains(compCode, "Extra spaces here.") {
		t.Fatalf("expected prose spacing compaction, got %q", compCode)
	}

	leadingIndented := "\n\n    if x:\n        return 1"
	compLeading, changedLeading := localCompactToolDescription(leadingIndented)
	if !changedLeading || compLeading != "    if x:\n        return 1" {
		t.Fatalf("expected leading blank lines removed without stripping code indent, got (%q, %v)", compLeading, changedLeading)
	}

	nestedList := "Rules:\n- top   item\n  - nested   subitem\n    1. deep   step\n\n   Plain   intro"
	compList, changedList := localCompactToolDescription(nestedList)
	if !changedList {
		t.Fatalf("expected nested list description to compact internal spaces")
	}
	wantList := "Rules:\n- top item\n  - nested subitem\n    1. deep step\nPlain intro"
	if compList != wantList {
		t.Fatalf("got %q; want %q", compList, wantList)
	}
}

func BenchmarkLocalCompressDeterministic(b *testing.B) {
	doc := strings.Join([]string{
		"---",
		"owner:   platform-ops",
		"version: 2",
		"---",
		"",
		"## Deployment Rules ##",
		"",
		"Please note that   every request must check `verifySig(req)`   in order to   avoid errors.",
		"Run audit logs on a daily basis",
		"",
		"| Field   | Rule   |",
		"| :------ | :----- |",
		"| `id`    | >= 1   |",
		"",
		"```go",
		"func check(id string) bool { return id != \"\" }",
		"```",
		"",
		"{\"service\":\"orders\",\"max_retries\":3,\"strict\":true}",
	}, "\n")
	doc = doc + "\n" + strings.Repeat("As a reminder,   verify checksum SHA256   prior to   deploying   at this point in time.\n", 8)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _, _ = localCompressDeterministic(doc, "o200k_base", nil)
	}
}

func TestLocalCompressDeterministicUnclosedLeadingDashAndEOLBoilerplate(t *testing.T) {
	// 1) Line-0 "---" without a closing frontmatter delimiter must not freeze compression.
	unclosedHR := strings.Join([]string{
		"---",
		"",
		"Please note that   every request must check   in order to   avoid failures.",
		"Run audit checks on a daily basis",
		"Verify active status at this point in time",
	}, "\n")
	comp, origTok, compTok, changed := localCompressDeterministic(unclosedHR, "o200k_base", nil)
	if !changed || compTok >= origTok {
		t.Fatalf("expected unclosed leading --- doc to compress: changed=%v %d->%d out=%q", changed, origTok, compTok, comp)
	}
	if strings.Contains(comp, "Please note that") || strings.Contains(comp, " in order to ") {
		t.Fatalf("expected boilerplate inside unclosed leading --- doc to be compressed: %q", comp)
	}
	if !strings.Contains(comp, "Run audit checks daily") {
		t.Fatalf("expected EOL ' on a daily basis' without punctuation to compress: %q", comp)
	}
	if !strings.Contains(comp, "Verify active status now") {
		t.Fatalf("expected EOL ' at this point in time' without punctuation to compress: %q", comp)
	}

	// 2) Direct check on stripUnmaskedBoilerplatePass at exact EOL vs masked backtick span.
	line := "Sync records on a daily basis"
	mask := make([]bool, len(line))
	got, _, stripped := stripUnmaskedBoilerplatePass(line, mask)
	if !stripped || got != "Sync records daily" {
		t.Fatalf("expected EOL boilerplate stripped, got (%q, %v)", got, stripped)
	}
	quoted := "Keep ` on a daily basis`"
	qMask := outlineLiteralMask(quoted)
	qGot, _, qStripped := stripUnmaskedBoilerplatePass(quoted, qMask)
	if qStripped || qGot != quoted {
		t.Fatalf("expected masked EOL boilerplate preserved, got (%q, %v)", qGot, qStripped)
	}
}

func TestValidateCompileStrategyLocalFast(t *testing.T) {
	isolateCompilerState(t)

	for _, raw := range []string{"", "auto", "local", "local_fast", " LOCAL_FAST ", "deep"} {
		if err := validateCompileStrategy(raw); err != nil {
			t.Fatalf("validateCompileStrategy(%q) unexpected error: %v", raw, err)
		}
	}
	if err := validateCompileStrategy("bogus"); err == nil {
		t.Fatal("expected validateCompileStrategy(\"bogus\") to fail")
	} else if !strings.Contains(err.Error(), "仅支持 auto / local / local_fast / deep") {
		t.Fatalf("expected validateCompileStrategy error to list local_fast, got %q", err.Error())
	}
	if got := normalizeCompileStrategy(" LOCAL_FAST "); got != "local" {
		t.Fatalf("normalizeCompileStrategy(\" LOCAL_FAST \") = %q; want \"local\"", got)
	}

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		http.Error(w, "unexpected remote call", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := Profile{Name: "test", BaseURL: srv.URL, APIKey: "k", Model: "m", TokenEncoding: "o200k_base"}
	dialect, err := composeDialect(defaultDialectName, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	resp, handled, err := tryFastCompileStrategy(CompileReq{
		Text:     "禁止删除线上订单，金额 >= 500 元必须由财务复核。",
		Strategy: "local_fast",
	}, p, dialect)
	if err != nil || !handled {
		t.Fatalf("expected local_fast alias to short-circuit locally, handled=%v err=%v", handled, err)
	}
	if resp.Strategy != "passthrough" || llmCalls.Load() != 0 {
		t.Fatalf("unexpected local_fast response: %+v calls=%d", resp, llmCalls.Load())
	}
}

func TestLocalCompressBoilerplateCaseFoldAndWrappedContinuation(t *testing.T) {
	doc := strings.Join([]string{
		"## 1. Policy Rules ##",
		"",
		"- Kindly note that at this point in time, all keys stay secret.",
		"- In the event that retries fail, abort.",
		"Kindly note that due to the fact that inputs vary, validate them.",
		"We added a cache layer to the system",
		"in order to reduce latency.",
		"",
		"## 2. Indented Code Example ##",
		"",
		"    # Keep comment inside indented code block",
		"",
		"    return true",
		"",
		"```json",
		"{\n  \"keep\": true\n}",
		"```",
	}, "\n")

	comp, origTok, compTok, changed := localCompressDeterministic(doc, "o200k_base", nil)
	if !changed || compTok >= origTok {
		t.Fatalf("expected caseFold boilerplate compression: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"## 1. Policy Rules\n\n- now, all keys stay secret.",
		"- If retries fail, abort.",
		"Because inputs vary, validate them.",
		"We added a cache layer to the system\nto reduce latency.",
		"## 2. Indented Code Example\n\n    # Keep comment inside indented code block\n\n    return true",
		"```json\n{\n  \"keep\": true\n}\n```",
	} {
		if !strings.Contains(comp, want) {
			t.Fatalf("missing expected %q in:\n%s", want, comp)
		}
	}
	if comp2, _, _, ch2 := localCompressDeterministic(comp, "o200k_base", nil); ch2 || comp2 != comp {
		t.Fatalf("expected idempotent localCompressDeterministic output, got ch2=%v", ch2)
	}
}

func TestLocalCompressChineseBoilerplatePunctuationSpacingAndCJKLists(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"ascii comma space trim", "请注意, 严禁写入生产数据", "严禁写入生产数据"},
		{"ascii colon space trim", "特别说明: 禁止删除审计日志", "禁止删除审计日志"},
		{"bullet space trim", "- 请注意, 严禁写入生产数据", "- 严禁写入生产数据"},
		{"cjk enumeration prefix", "1、请注意，禁止删除审计日志", "1、禁止删除审计日志"},
		{"cjk paren number prefix", "（1）特别说明: 禁止删除审计日志", "（1）禁止删除审计日志"},
		{"xuyaozhuyi colon", "需要注意的是：不得跳过审批", "不得跳过审批"},
		{"xuyaotixing colon", "需要提醒的是: 不得跳过审批", "不得跳过审批"},
		{"qingzhuyi colon", "请注意：不得跳过审批", "不得跳过审批"},
		{"wenxin comma", "温馨提示，不得跳过审批", "不得跳过审批"},
		{"youqing comma", "友情提示, 不得跳过审批", "不得跳过审批"},
		{"tebie comma", "特别说明，不得跳过审批", "不得跳过审批"},
		{"zhidezhuyi comma", "值得注意的是，不得跳过审批", "不得跳过审批"},
		{"zhidezhuyi colon", "值得注意的是：不得跳过审批", "不得跳过审批"},
		{"cjk book title punct space", "请参阅 《部署手册》 并执行校验", "请参阅《部署手册》并执行校验"},
		{"bilingual han ascii space preserved", "请严格执行 deploy check 验证步骤", "请严格执行 deploy check 验证步骤"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp, _, _, changed := localCompressDeterministic(tc.in, "o200k_base", nil)
			if tc.in == tc.want {
				if changed || comp != tc.want {
					t.Fatalf("localCompressDeterministic(%q) = (%q, %v); want (%q, false)", tc.in, comp, changed, tc.want)
				}
				return
			}
			if !changed || comp != tc.want {
				t.Fatalf("localCompressDeterministic(%q) = (%q, %v); want (%q, true)", tc.in, comp, changed, tc.want)
			}
			if comp2, _, _, ch2 := localCompressDeterministic(comp, "o200k_base", nil); ch2 || comp2 != comp {
				t.Fatalf("not idempotent on %q: (%q, %v)", comp, comp2, ch2)
			}
			descComp, descChanged := localCompactToolDescription(tc.in)
			if !descChanged || descComp != tc.want {
				t.Fatalf("localCompactToolDescription(%q) = (%q, %v); want (%q, true)", tc.in, descComp, descChanged, tc.want)
			}
			if descComp2, descCh2 := localCompactToolDescription(descComp); descCh2 || descComp2 != descComp {
				t.Fatalf("tool desc not idempotent on %q: (%q, %v)", descComp, descComp2, descCh2)
			}
		})
	}
}

func TestLocalCompressBilingualMixedPromptAndJSONFastPathRequiredKeyword(t *testing.T) {
	bilingual := "值得注意的是，请确保 deploy 服务在 30 秒内完成健康检查。\n\n" +
		"Please note that in order to prevent data loss, you must verify 《操作规范》 before running `migrate`.\n\n" +
		"{\n  \"service\": \"checkout\",\n  \"timeout_sec\": 30\n}"
	comp, origTok, compTok, changed := localCompressDeterministic(bilingual, "o200k_base", []string{"checkout", "30"})
	if !changed || compTok >= origTok {
		t.Fatalf("expected bilingual prompt compression to save tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{"deploy 服务", "《操作规范》", `{"service":"checkout","timeout_sec":30}`, "must verify"} {
		if !strings.Contains(comp, want) {
			t.Fatalf("bilingual compression missing %q:\n%s", want, comp)
		}
	}
	if comp2, _, _, ch2 := localCompressDeterministic(comp, "o200k_base", []string{"checkout", "30"}); ch2 || comp2 != comp {
		t.Fatalf("bilingual compression not idempotent: ch2=%v", ch2)
	}

	// Pure JSON fast-path must still enforce requiredKeywords via hasRequiredKeywordsFold.
	pureJSON := "{\n  \"service\": \"checkout\",\n  \"timeout_sec\": 30\n}"
	if got, _, _, ch := localCompressDeterministic(pureJSON, "o200k_base", []string{"missing_required_kw"}); ch || got != pureJSON {
		t.Fatalf("expected pure JSON fast path to reject when required keyword is missing, got ch=%v", ch)
	}
	if got, oTok, cTok, ch := localCompressDeterministic(pureJSON, "o200k_base", []string{"CHECKOUT"}); !ch || cTok >= oTok || got != `{"service":"checkout","timeout_sec":30}` {
		t.Fatalf("expected pure JSON fast path to succeed with case-folded required keyword, got ch=%v %d->%d %q", ch, oTok, cTok, got)
	}
}

func TestLocalCompressHotpathOptimizationParity(t *testing.T) {
	// 1) Boilerplate priority, multi-pass lineStart-after-midSentence, and mask respect.
	lines := []struct {
		line string
		mask []bool
		want string
	}{
		{"Prior in order to run tests", make([]bool, len("Prior in order to run tests")), "Before run tests"},
		{"Use cache prior to DB in order to cut load.", make([]bool, len("Use cache prior to DB in order to cut load.")), "Use cache before DB to cut load."},
		{"Run `in order to` now in order to save tokens.", func() []bool {
			s := "Run `in order to` now in order to save tokens."
			m := make([]bool, len(s))
			for i := 4; i < 17; i++ {
				m[i] = true
			}
			return m
		}(), "Run `in order to` now to save tokens."},
		{"in order to save tokens", make([]bool, len("in order to save tokens")), "to save tokens"},
		{"- in order to save tokens", make([]bool, len("- in order to save tokens")), "- to save tokens"},
	}
	for _, tc := range lines {
		got, gotMask := stripUnmaskedBoilerplateWithMask(tc.line, tc.mask)
		if got != tc.want {
			t.Fatalf("stripUnmaskedBoilerplateWithMask(%q) = %q, want %q", tc.line, got, tc.want)
		}
		if len(gotMask) != len(got) {
			t.Fatalf("mask length mismatch for %q: %d vs %d", tc.line, len(gotMask), len(got))
		}
	}

	// 2) Inline JSON mask-splicing parity between in-place and precomputed non-mutating paths.
	jsonDoc := "Intro `\"keep\"` here.\nPayload: {\"a\": 1, \"b\": [ 2, 3 ]}\nTail `\"x\"` end {\"c\": 4, \"d\": 5}!\n"
	skipMask, codeMask, fmEnd := buildLocalProtectionAndCodeMasks(jsonDoc, true)
	origSkipCopy := append([]bool(nil), skipMask...)
	spans := findValidJSONSpansOutsideFences(jsonDoc, skipMask, codeMask, fmEnd)

	w1, m1, ch1 := compactInlineJSONSpansWithMask(jsonDoc)
	w2, m2, ch2 := compactInlineJSONSpansFromPrecomputed(jsonDoc, origSkipCopy, spans)
	w3 := compactInlineJSONSpans(jsonDoc)
	if !ch1 || !ch2 || w1 != w2 || w1 != w3 {
		t.Fatalf("compactInlineJSONSpans parity mismatch: ch=(%v,%v) w1=%q w2=%q w3=%q", ch1, ch2, w1, w2, w3)
	}
	if len(m1) != len(w1) || len(m1) != len(m2) {
		t.Fatalf("compactInlineJSONSpans mask len mismatch: len(w1)=%d len(m1)=%d len(m2)=%d", len(w1), len(m1), len(m2))
	}
	for i := range m1 {
		if m1[i] != m2[i] {
			t.Fatalf("compactInlineJSONSpans mask diff at %d: %v vs %v", i, m1[i], m2[i])
		}
	}
}






