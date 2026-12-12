package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fuzzEncodingFromSelector(sel uint8) string {
	switch sel % 3 {
	case 1:
		return "o200k_base"
	case 2:
		return "cl100k_base"
	default:
		return "estimate"
	}
}

func FuzzLocalCompressDeterministic(f *testing.F) {
	seeds := []struct {
		text    string
		encSel  uint8
		keyword string
	}{
		{"", 0, ""},
		{"   \n\t\n  ", 1, ""},
		{"Please note that in order to deploy safely, you must keep `retry_count=3` and HTTP 5xx <= 0.5%.\n\n\nThank you.", 0, "retry_count"},
		{"---\ntitle: Rule\n---\n\nIn order to proceed,   check `/etc/babel/config.json` and `p99 <= 450ms`.\n\n---\n\nDone.", 1, ""},
		{"```json\n{\n  \"keep\": true,\n  \"count\": 42\n}\n```\n\nInline: { \"sequence\": [ \"a\", \"b\" ], \"limit\": 100 }", 1, ""},
		{"{\n  \"a\": 1,\n  \"b\": [\n    true,\n    false,\n    \"hello   world\"\n  ]\n}", 2, ""},
		{"    if err != nil {\n        return 42\n    }\n\nNormal   prose   here.", 0, ""},
		{"| Col A   | Col B     |\n| ------- | --------- |\n| val 1   | `code 2`  |", 1, ""},
		{"<rules>\n\nPlease make sure to always preserve `API_KEY` and never exceed 100ms.\n\n</rules>", 0, "API_KEY"},
		{"中文约束：请勿修改   `max_tokens=2048`   或者   「严格模式」。\n\n\n第一行  \n第二行", 1, ""},
		{"- item 1\n    - nested item   with   spaces\n        - deep   item", 0, ""},
		{"值得注意的是：请务必使用v2.1版本调用 `/api/v1/orders`，单租户限流不大于 50 次/秒，无须额外人工审批。\n1、请注意，禁止跳过 `go test -race`。\n2、超时时间不大于 30 秒，且重试次数不大于 3 次。", 1, "v2.1"},
		{"1、需要注意的是：生产集群节点数不大于 16 个，无须重启 `gateway` 服务。\n2、请使用v2.1版本接口并保持 `TLS1.3`。", 2, ""},
	}
	for _, s := range seeds {
		f.Add(s.text, s.encSel, s.keyword)
	}

	f.Fuzz(func(t *testing.T, original string, encSel uint8, keyword string) {
		enc := fuzzEncodingFromSelector(encSel)
		var reqKW []string
		if kw := strings.TrimSpace(keyword); kw != "" && len(kw) <= 64 && utf8.ValidString(kw) && strings.Contains(original, kw) {
			reqKW = []string{kw}
		}

		comp, origTok, compTok, changed := localCompressDeterministic(original, enc, reqKW)

		// Determinism check.
		compDup, origTokDup, compTokDup, changedDup := localCompressDeterministic(original, enc, reqKW)
		if comp != compDup || origTok != origTokDup || compTok != compTokDup || changed != changedDup {
			t.Fatalf("non-deterministic localCompressDeterministic output for enc=%q", enc)
		}

		// Valid UTF-8 inputs must remain valid UTF-8.
		if utf8.ValidString(original) && !utf8.ValidString(comp) {
			t.Fatalf("valid UTF-8 input produced invalid UTF-8 output: %q", comp)
		}

		if !changed {
			if comp != original {
				t.Fatalf("changed=false must return original text unchanged")
			}
			return
		}

		if strings.TrimSpace(comp) == "" {
			t.Fatalf("changed=true produced blank output for input %q", original)
		}
		if comp == original {
			t.Fatalf("changed=true returned identical output")
		}
		if compTok >= origTok {
			t.Fatalf("changed=true must strictly reduce tokens: %d -> %d", origTok, compTok)
		}

		// All deterministic literal, numeric, modal, and keyword invariants must hold.
		if failures := checkDeterministicInvariants(original, comp, reqKW); len(failures) > 0 {
			t.Fatalf("invariant violation(s) on changed output: %v\norig=%q\ncomp=%q", failures, original, comp)
		}

		// Explicit protected backtick/code literal preservation check.
		candCodes := make(map[string]bool)
		for _, c := range codeLiterals(comp) {
			candCodes[c.body] = true
		}
		for _, c := range codeLiterals(original) {
			if strings.TrimSpace(c.body) != "" && !candCodes[c.body] && !containsLiteral(comp, c.body) {
				t.Fatalf("protected code literal %q lost in comp=%q", c.body, comp)
			}
		}

		// Explicit numeric occurrence value preservation check.
		candNums := make(map[string]bool)
		for _, n := range numberOccurrences(comp) {
			candNums[n.Value] = true
		}
		for _, n := range numberOccurrences(original) {
			if !candNums[n.Value] {
				t.Fatalf("numeric literal %q lost in comp=%q", n.Value, comp)
			}
		}

		// Second-pass safety and strict-reduction invariant.
		comp2, origTok2, compTok2, changed2 := localCompressDeterministic(comp, enc, reqKW)
		if utf8.ValidString(original) && !utf8.ValidString(comp2) {
			t.Fatalf("second pass produced invalid UTF-8: %q", comp2)
		}
		if changed2 {
			if origTok2 != compTok {
				t.Fatalf("second pass origTok mismatch: got %d want %d", origTok2, compTok)
			}
			if compTok2 >= compTok {
				t.Fatalf("second pass changed=true did not strictly reduce tokens: %d -> %d", compTok, compTok2)
			}
			if failures := checkDeterministicInvariants(original, comp2, reqKW); len(failures) > 0 {
				t.Fatalf("second pass broke original invariants: %v", failures)
			}
			if failures := checkDeterministicInvariants(comp, comp2, reqKW); len(failures) > 0 {
				t.Fatalf("second pass broke first-pass invariants: %v", failures)
			}
		}
	})
}

func FuzzDistillToolResultDeterministic(f *testing.F) {
	// Construct rich seed corpora: NDJSON/JSONL, large JSON array, code file, build log, short text, ANSI progress.
	var ndjsonLines []string
	for i := 1; i <= 80; i++ {
		ndjsonLines = append(ndjsonLines, fmt.Sprintf(`{"id":%d,"level":"info","msg":"worker_tick_event_payload_%03d_abcdefghijklmnopqrstuvwxyz"}`, i, i))
	}
	ndjsonLines = append(ndjsonLines, `{"id":81,"level":"error","msg":"final_tail_ndjson_record_must_remain_visible"}`)
	ndjsonSeed := strings.Join(ndjsonLines, "\n")

	var bigArr []map[string]any
	for i := 0; i < 30; i++ {
		bigArr = append(bigArr, map[string]any{
			"id":      i,
			"payload": strings.Repeat("x", 90),
		})
	}
	bigArrBytes, _ := json.Marshal(bigArr)

	var codeLines []string
	codeLines = append(codeLines, "1| package main")
	for i := 2; i <= 90; i++ {
		if i == 45 {
			codeLines = append(codeLines, fmt.Sprintf("%d| func criticalAnchorHandler(x int) int {", i))
		} else {
			codeLines = append(codeLines, fmt.Sprintf("%d| \tval_%d := x + %d // padding comment for realistic source file line length", i, i, i))
		}
	}
	codeSeed := strings.Join(codeLines, "\n")

	logSeed := strings.Repeat("2026-12-11T10:00:00Z INFO compiling module step with verbose diagnostics\n", 60) +
		"ERROR: assertion failed at parser.go:42\n" +
		strings.Repeat("2026-12-11T10:00:01Z INFO cleanup finished\n", 15)

	singleLineHuge := strings.Repeat("0123456789abcdef", 200)

	// Wave 23 seeds: Python traceback w/ code snippets + carets, webpack/vite stack,
	// 60-item JSON array w/ buried CrashLoopBackOff, kubectl pods, psql aligned table, npm/cargo.
	var pyTrace strings.Builder
	pyTrace.WriteString("Traceback (most recent call last):\n")
	pyTrace.WriteString("  File \"/app/src/orders/checkout.py\", line 84, in charge_order\n")
	pyTrace.WriteString("    return self.send(request, auth=auth)\n")
	pyTrace.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	for i := 0; i < 14; i++ {
		fmt.Fprintf(&pyTrace, "  File \"/app/.venv/lib/python3.12/site-packages/starlette/routing_%02d.py\", line %d, in handle\n", i, 100+i*10)
		pyTrace.WriteString("    return await self.app(scope, receive, send)\n")
		pyTrace.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	}
	pyTrace.WriteString("  File \"/app/src/api/routes.py\", line 42, in create_order\n")
	pyTrace.WriteString("    return charge_order(req)\n")
	pyTrace.WriteString("           ^^^^^^^^^^^^^^^^^\n")
	pyTrace.WriteString("RuntimeError: order checkout failed for order_id=ord_98765\n")

	webpackStack := strings.Join([]string{
		"TypeError: Cannot read properties of undefined (reading 'userId')",
		"    at CheckoutPage (/app/src/pages/checkout.tsx:18:5)",
		"    at renderWithHooks (webpack-internal:///./node_modules/react-dom/cjs/react-dom.development.js:15486:18)",
		"    at mountIndeterminateComponent (webpack://next-app/./dist/chunk-abc.js:4102:11)",
		"    at callCallback (http://localhost:5173/deps/.vite/chunk-XYZ.js:120:9)",
		"    at runLoader (/app/.next/server/chunks/842.js:55:3)",
		"    at invokeHook (/repo/.pnpm/react@18.3.1/index.js:88:12)",
		"    at submitOrder (/app/src/api/submit.ts:91:4)",
	}, "\n")

	arr60 := make([]map[string]any, 60)
	for i := 0; i < 60; i++ {
		item := map[string]any{
			"name":        fmt.Sprintf("pod-%03d", i),
			"namespace":   "prod-billing",
			"status":      "Running",
			"http_status": 200,
			"ok":          true,
			"image":       "ghcr.io/acme/billing-worker:v2.4.1-sha256-abcdef1234567890",
		}
		if i == 23 {
			item["status"] = "CrashLoopBackOff"
			item["reason"] = "OOMKilled_exit_137"
		}
		if i == 41 {
			item["ok"] = false
			item["http_status"] = 503
			item["error"] = "upstream_connection_refused"
		}
		arr60[i] = item
	}
	arr60Bytes, _ := json.MarshalIndent(arr60, "", "  ")

	var kubectlSeed strings.Builder
	kubectlSeed.WriteString("NAME                                READY   STATUS             RESTARTS      AGE\n")
	for i := 0; i < 50; i++ {
		ready, status, restarts := "1/1", "Running", "0"
		if i == 26 {
			ready, status, restarts = "0/1", "CrashLoopBackOff", "19 (1m ago)"
		}
		fmt.Fprintf(&kubectlSeed, "billing-worker-%03d-7d8f9c6b4-xyz   %s     %-16s   %-11s   4d\n", i, ready, status, restarts)
	}

	var psqlSeed strings.Builder
	psqlSeed.WriteString(" id |         email          |   status   |          created_at\n")
	psqlSeed.WriteString("----+------------------------+------------+-------------------------------\n")
	for i := 1; i <= 50; i++ {
		st := "active"
		if i == 25 {
			st = "error"
		}
		fmt.Fprintf(&psqlSeed, " %2d | user%03d@example.com    | %-10s | 2026-12-01 10:00:%02d+00\n", i, i, st, i%60)
	}
	psqlSeed.WriteString("(50 rows)\n")

	f.Add(ndjsonSeed, uint8(0), uint8(0))
	f.Add(ndjsonSeed, uint8(1), uint8(1))
	f.Add(string(bigArrBytes), uint8(1), uint8(0))
	f.Add(codeSeed, uint8(0), uint8(0))
	f.Add(logSeed, uint8(1), uint8(1))
	f.Add(singleLineHuge, uint8(0), uint8(1))
	f.Add("short output", uint8(0), uint8(0))
	f.Add("\x1b[32mStep 1\r\x1b[33mStep 2\r\x1b[0m\n"+ndjsonSeed, uint8(1), uint8(0))
	f.Add(pyTrace.String(), uint8(1), uint8(0))
	f.Add(webpackStack, uint8(1), uint8(1))
	f.Add(string(arr60Bytes), uint8(1), uint8(0))
	f.Add(kubectlSeed.String(), uint8(1), uint8(0))
	f.Add(psqlSeed.String(), uint8(2), uint8(0))

	// Wave 49 seeds: multi-package go test, Vitest file summaries, BuildKit, Terraform, oversized base64/sourceMappingURL.
	var goMultiSeed strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&goMultiSeed, "?   \tgithub.com/acme/svc/internal/m%02d\t[no test files]\n", i)
		fmt.Fprintf(&goMultiSeed, "ok  \tgithub.com/acme/svc/pkg/p%02d\t0.1%02ds\n", i, i)
	}
	goMultiSeed.WriteString("--- FAIL: TestVerify (0.02s)\n    verify_test.go:12: failed\nFAIL\tgithub.com/acme/svc/pkg/auth\t0.21s\nFAIL\n")

	var bkSeed strings.Builder
	for s := 1; s <= 14; s++ {
		fmt.Fprintf(&bkSeed, "#%d [builder %d/14] COPY pkg_%02d .\n#%d CACHED\n", s, s, s, s)
	}
	bkSeed.WriteString("#15 ERROR: exit code: 1\n#16 naming to docker.io/acme/app:v1 done\n")

	var tfSeed strings.Builder
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&tfSeed, "module.net.aws_subnet.priv[%d]: Refreshing state... [id=subnet-%04d]\n", i, i)
	}
	tfSeed.WriteString("  ~ resource \"aws_instance\" \"api\" {\n      ~ instance_type = \"t3.small\" -> \"t3.medium\"\n    }\nPlan: 0 to add, 1 to change, 0 to destroy.\n")

	b64Seed := "<img src=\"data:image/png;base64," + strings.Repeat("iVBORw0KGgo=", 200) + "\" alt=\"ok\" />\n//# sourceMappingURL=data:application/json;base64," + strings.Repeat("eyJ2ZXJzaW9uIjozfQ==", 120) + "\n"

	f.Add(goMultiSeed.String(), uint8(1), uint8(0))
	f.Add(bkSeed.String(), uint8(1), uint8(0))
	f.Add(tfSeed.String(), uint8(1), uint8(1))
	f.Add(b64Seed, uint8(1), uint8(0))

	f.Fuzz(func(t *testing.T, original string, encSel, modeSel uint8) {
		enc := fuzzEncodingFromSelector(encSel)
		modes := []string{"epoch", "aggressive", "off", ""}
		mode := modes[modeSel%uint8(len(modes))]

		distilled, origTok, compTok, changed := distillToolResultDeterministic(original, enc, mode)

		// Determinism check.
		d2, o2, c2, ch2 := distillToolResultDeterministic(original, enc, mode)
		if distilled != d2 || origTok != o2 || compTok != c2 || changed != ch2 {
			t.Fatalf("non-deterministic distillToolResultDeterministic output for mode=%q enc=%q", mode, enc)
		}

		if mode != "epoch" && mode != "aggressive" {
			if changed || distilled != original {
				t.Fatalf("mode=%q must not mutate input", mode)
			}
			return
		}

		if utf8.ValidString(original) && !utf8.ValidString(distilled) {
			t.Fatalf("valid UTF-8 input produced invalid UTF-8 distilled output")
		}

		if !changed {
			if distilled != original {
				t.Fatalf("changed=false must return original")
			}
			return
		}

		// Token guard invariants.
		origRunes := utf8.RuneCountInString(strings.TrimSpace(original))
		if origRunes < minToolResultDistillRunes {
			t.Fatalf("distilled input shorter than minToolResultDistillRunes (%d < %d)", origRunes, minToolResultDistillRunes)
		}
		if strings.TrimSpace(distilled) == "" || distilled == original {
			t.Fatalf("changed=true produced blank or identical output")
		}
		if origTok <= 0 || compTok <= 0 || compTok >= origTok {
			t.Fatalf("invalid token reduction: %d -> %d", origTok, compTok)
		}
		if mode == "epoch" && compTok*100 > origTok*60 {
			t.Fatalf("epoch mode violated >=40%% reduction guard: %d -> %d", origTok, compTok)
		}
		if mode == "aggressive" && compTok*100 > origTok*75 {
			t.Fatalf("aggressive mode violated >=25%% reduction guard: %d -> %d", origTok, compTok)
		}

		// JSONL/NDJSON invariant: if the input has >=2 distinct valid JSON lines,
		// distillation must NEVER truncate the stream down to just the first JSON object.
		if isMultiObjectNDJSON(original) {
			rawLines := strings.Split(strings.TrimSpace(original), "\n")
			firstObj := strings.TrimSpace(rawLines[0])
			lastObj := strings.TrimSpace(rawLines[len(rawLines)-1])
			if strings.TrimSpace(distilled) == firstObj {
				t.Fatalf("NDJSON truncated to first object only")
			}
			// Must retain tail context (for >=10 lines, last line kept verbatim; for <10 lines, last runes kept).
			if len(rawLines) >= 10 {
				if !strings.Contains(distilled, lastObj) {
					t.Fatalf("NDJSON distillation dropped tail object %q", lastObj)
				}
			} else if len(lastObj) >= 40 {
				tailSuffix := lastObj[len(lastObj)-32:]
				if utf8.ValidString(tailSuffix) && !strings.Contains(distilled, tailSuffix) {
					t.Fatalf("short-line NDJSON distillation dropped tail suffix %q", tailSuffix)
				}
			}
		}
	})
}

func isMultiObjectNDJSON(s string) bool {
	trimmed := strings.TrimSpace(s)
	if !strings.Contains(trimmed, "\n") {
		return false
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 2 {
		return false
	}
	validCount := 0
	for _, ln := range lines {
		tln := strings.TrimSpace(ln)
		if tln == "" {
			return false
		}
		if !(strings.HasPrefix(tln, "{") && strings.HasSuffix(tln, "}")) &&
			!(strings.HasPrefix(tln, "[") && strings.HasSuffix(tln, "]")) {
			return false
		}
		if !json.Valid([]byte(tln)) {
			return false
		}
		validCount++
	}
	return validCount >= 2
}

func FuzzScanBalancedJSON(f *testing.F) {
	f.Add(`{"a":1,"b":[2,3]}`, 0, 4096)
	f.Add(strings.Repeat("{\n", 4096), 0, 16384)
	f.Add(strings.Repeat("[", 512)+strings.Repeat("]", 512), 0, 4096)
	f.Add(`{"escaped":"\\\"}\"]","nested":{"x":true}} trailing`, 0, 1024)
	f.Add(`prefix {"unclosed": "str\"\\`, 7, 1024)
	f.Add(`{"deep":`+strings.Repeat(`{"x":`, maxJSONScanDepth+5)+`1`+strings.Repeat(`}`, maxJSONScanDepth+5)+`}`, 0, 65536)
	f.Add("```json\n{\n  \"a\": 1\n}\n```\n{\n  \"b\": 2\n}\n", 0, 4096)

	f.Fuzz(func(t *testing.T, text string, startRaw int, maxStepsRaw int) {
		start := 0
		if len(text) > 0 {
			if startRaw < 0 {
				startRaw = -startRaw
			}
			start = startRaw % (len(text) + 1)
		}
		maxSteps := maxStepsRaw
		if maxSteps < 0 {
			maxSteps = -maxSteps
		}
		if maxSteps > 128*1024 {
			maxSteps = 128 * 1024
		}

		t0 := time.Now()
		end, steps, ok, limitHit, _ := scanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
		end2, ok2 := scanBalancedJSONEnd(text, start)
		end3, steps3, ok3 := scanBalancedJSONEndBudget(text, start, maxSteps)
		end4, steps4, ok4, _ := scanBalancedJSONEndBudgetDepth(text, start, maxSteps)
		elapsed := time.Since(t0)

		if end != end3 || steps != steps3 || ok != ok3 || end != end4 || steps != steps4 || ok != ok4 {
			t.Fatalf("wrapper mismatch across scanBalancedJSONEndBudget variants")
		}
		if elapsed > 200*time.Millisecond {
			t.Fatalf("scanBalancedJSON exceeded linear latency budget: %v on len=%d maxSteps=%d", elapsed, len(text), maxSteps)
		}
		if steps < 0 || steps > maxSteps || steps > maxInlineJSONSpanBytes {
			t.Fatalf("steps=%d out of bounds [0, min(maxSteps=%d, cap=%d)]", steps, maxSteps, maxInlineJSONSpanBytes)
		}
		if ok {
			if end <= start || end > len(text) {
				t.Fatalf("ok=true invalid range [%d:%d] for len=%d", start, end, len(text))
			}
			if steps != end-start {
				t.Fatalf("ok=true steps=%d != end-start (%d)", steps, end-start)
			}
			openB, closeB := text[start], text[end-1]
			if !((openB == '{' && closeB == '}') || (openB == '[' && closeB == ']')) {
				t.Fatalf("ok=true mismatched outer delimiters %q ... %q", openB, closeB)
			}
			if limitHit {
				t.Fatalf("ok=true cannot also set limitHit=true")
			}
		} else if end != 0 {
			t.Fatalf("ok=false must return end=0, got %d", end)
		}

		if ok2 && (end2 <= start || end2 > len(text)) {
			t.Fatalf("scanBalancedJSONEnd returned invalid end=%d for start=%d len=%d", end2, start, len(text))
		}

		// Also exercise compactEmbeddedJSONBlocks and findValidJSONSpansOutsideFences with bounded wall-clock time.
		if len(text) <= 64*1024 {
			t1 := time.Now()
			_ = compactEmbeddedJSONBlocks(text)
			_ = findValidJSONSpansOutsideFences(text, nil, nil, 0)
			if d := time.Since(t1); d > 500*time.Millisecond {
				t.Fatalf("embedded JSON scan took too long (%v) for len=%d", d, len(text))
			}
		}
	})
}

func TestScanBalancedJSONPathologicalLinearBounds(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"unclosed_braces_newlines", strings.Repeat("{\n", 32768)},
		{"unclosed_brackets", strings.Repeat("[", 65536)},
		{"alternating_escapes_in_string", `{"k":"` + strings.Repeat(`\"\\`, 16384) + `"}`},
		{"deep_nested_beyond_cap", strings.Repeat("{", maxJSONScanDepth+100) + strings.Repeat("}", maxJSONScanDepth+100)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			_, steps, ok, limitHit, _ := scanBalancedJSONEndBudgetStatusEx(tc.text, 0, len(tc.text))
			_ = compactEmbeddedJSONBlocks(tc.text)
			elapsed := time.Since(t0)
			if elapsed > 200*time.Millisecond {
				t.Fatalf("%s took %v (expected <200ms)", tc.name, elapsed)
			}
			if tc.name == "deep_nested_beyond_cap" && (ok || !limitHit || steps > maxJSONScanDepth+1) {
				t.Fatalf("expected depth cap hit: ok=%v limitHit=%v steps=%d", ok, limitHit, steps)
			}
		})
	}
}

func TestFuzzCompressionWave23Seeds(t *testing.T) {
	cjk := "值得注意的是：请务必使用v2.1版本调用 `/api/v1/orders`，单租户限流不大于 50 次/秒，无须额外人工审批。\n1、请注意，禁止跳过 `go test -race`。\n2、超时时间不大于 30 秒，且重试次数不大于 3 次。"
	comp, oTok, cTok, changed := localCompressDeterministic(cjk, "o200k_base", []string{"v2.1"})
	if !changed || cTok >= oTok {
		t.Fatalf("expected CJK Wave 22-23 seed compression: changed=%v %d->%d", changed, oTok, cTok)
	}
	if failures := checkDeterministicInvariants(cjk, comp, []string{"v2.1"}); len(failures) > 0 {
		t.Fatalf("CJK Wave 22-23 seed invariant failures: %v", failures)
	}
	for _, want := range []string{"不大于 50", "无须", "v2.1", "1、"} {
		if !strings.Contains(comp, want) {
			t.Fatalf("CJK Wave 22-23 seed missing %q in %q", want, comp)
		}
	}
}

func FuzzWave38OutlineAndCodingDistillParity(f *testing.F) {
	var grepSeed strings.Builder
	grepSeed.WriteString("src/auth/middleware.ts:14:export function verifySession(token: string) {\n")
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&grepSeed, "src/generated/api_client.ts:%d:  const res%02d = verifySession(req.headers.authorization);\n", 100+i*6, i)
	}
	grepSeed.WriteString("dist/bundle.min.js:1:var a=verifySession(x);" + strings.Repeat("func(a,b);", 35) + "\n")

	var rustSeed strings.Builder
	rustSeed.WriteString("   Compiling acme-proxy v0.4.0 (/workspace)\n")
	for i := 0; i < 12; i++ {
		lineNo := 40 + (i%3)*12
		fmt.Fprintf(&rustSeed, "error[E0308]: mismatched types\n  --> src/routes/handler_%02d.rs:%d:12\n   |\n%d |     return claims.subject;\n   |            ^^^^^^^^^^^^^^ expected `String`, found `&str`\n", i/3, lineNo, lineNo)
	}
	rustSeed.WriteString("error[E0599]: no method named `verify_sig` found for struct `Claims`\n  --> src/auth/token.rs:91:19\n")

	var eslintSeed strings.Builder
	eslintSeed.WriteString("/workspace/src/auth/middleware.ts\n")
	for i := 0; i < 18; i++ {
		fmt.Fprintf(&eslintSeed, "  %d:5   error    Unexpected any. Specify a different type  @typescript-eslint/no-explicit-any\n", 10+i*4)
	}
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&eslintSeed, "src/proxy/stream.ts:%d:11 - error TS2339: Property 'traceId' does not exist on type 'EventFrame'.\n", 20+i*3)
	}
	eslintSeed.WriteString("✖ 34 problems (34 errors, 0 warnings)\n")

	arr := make([]map[string]any, 40)
	for i := 0; i < 40; i++ {
		arr[i] = map[string]any{"pod": fmt.Sprintf("pod-%02d", i), "status": "Running", "ok": true, "payload": strings.Repeat("x", 40)}
		if i == 23 {
			arr[i]["status"] = "CrashLoopBackOff"
			arr[i]["ok"] = false
		}
	}
	jsonArrBytes, _ := json.MarshalIndent(arr, "", "  ")

	cjkFenceSeed := "中文引号与代码围栏：「保留内容」、『嵌套“双引号”』，don't break `inline` or \\`escaped\\`.\n  ```json\n{\"k\": \"v\", \"n\": 42}\n  ```\n~~~go\nfunc x() { return \"`\" }\n~~~\n1. 一级条款\n2. 二级条款\n"
	invalidUTF8Seed := "Invalid UTF-8: \"\xff\xfe\" and \xe2\x80“valid” and '\\\xff' and ```unclosed"
	babelPrefixedSeed := "[Babel 历史工具输出蒸馏：grep 命中 35 行]\nsrc/auth/middleware.ts:14:export function verifySession(token: string) {\n" + strings.Repeat("line\n", 20)

	f.Add(grepSeed.String(), true, uint8(1), uint8(0))
	f.Add(rustSeed.String(), true, uint8(1), uint8(0))
	f.Add(eslintSeed.String(), false, uint8(1), uint8(1))
	f.Add(string(jsonArrBytes), true, uint8(2), uint8(0))
	f.Add(cjkFenceSeed, true, uint8(0), uint8(0))
	f.Add(invalidUTF8Seed, true, uint8(1), uint8(1))
	f.Add(babelPrefixedSeed, false, uint8(1), uint8(0))

	f.Fuzz(func(t *testing.T, raw string, wantCode bool, encSel, modeSel uint8) {
		// 1. outlineLiteralMaskWithCode parity against reference implementation.
		if len(raw) <= 32*1024 {
			gotMask, gotCode := outlineLiteralMaskWithCode(raw, wantCode)
			wantMask, wantCodeMask := referenceOutlineLiteralMaskWithCode(raw, wantCode)
			if !reflect.DeepEqual(gotMask, wantMask) {
				t.Fatalf("outlineLiteralMaskWithCode mask mismatch (wantCode=%v, len=%d)", wantCode, len(raw))
			}
			if !reflect.DeepEqual(gotCode, wantCodeMask) {
				t.Fatalf("outlineLiteralMaskWithCode codeMask mismatch (wantCode=%v, len=%d)", wantCode, len(raw))
			}
		}

		// 2. distillToolResultDeterministic bounds, UTF-8 validity, [Babel no-op, and idempotence.
		enc := fuzzEncodingFromSelector(encSel)
		mode := "epoch"
		if modeSel%2 == 1 {
			mode = "aggressive"
		}
		if strings.HasPrefix(strings.TrimSpace(raw), "[Babel ") {
			d, oTok, cTok, ch := distillToolResultDeterministic(raw, enc, mode)
			if ch || d != raw || oTok != 0 || cTok != 0 {
				t.Fatalf("[Babel prefixed input must be a strict no-op: changed=%v oTok=%d cTok=%d", ch, oTok, cTok)
			}
			return
		}

		d1, o1, c1, ch1 := distillToolResultDeterministic(raw, enc, mode)
		if utf8.ValidString(raw) && !utf8.ValidString(d1) {
			t.Fatalf("distillToolResultDeterministic broke valid UTF-8")
		}
		if !ch1 {
			if d1 != raw {
				t.Fatalf("changed=false must return original input unchanged")
			}
			return
		}

		if len(d1) > len(raw)+1024 {
			t.Fatalf("distilled output length exceeded bound: orig=%d distilled=%d", len(raw), len(d1))
		}
		if o1 <= 0 || c1 <= 0 || c1 >= o1 {
			t.Fatalf("changed=true must strictly reduce tokens: %d -> %d", o1, c1)
		}

		d2, o2, c2, ch2 := distillToolResultDeterministic(d1, enc, mode)
		if utf8.ValidString(raw) && !utf8.ValidString(d2) {
			t.Fatalf("second pass broke valid UTF-8")
		}
		if strings.HasPrefix(strings.TrimSpace(d1), "[Babel ") {
			if ch2 || d2 != d1 || o2 != 0 || c2 != 0 {
				t.Fatalf("[Babel second pass must be a strict no-op: ch2=%v o2=%d c2=%d", ch2, o2, c2)
			}
		} else if ch2 {
			if c2 >= c1 {
				t.Fatalf("non-noop second pass failed to reduce tokens: %d -> %d", c1, c2)
			}
			d3, _, _, ch3 := distillToolResultDeterministic(d2, enc, mode)
			if ch3 || d3 != d2 {
				t.Fatalf("distillToolResultDeterministic failed to stabilize by third pass")
			}
		}
	})
}
