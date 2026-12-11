package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDistillNDJSONPreservesErrorsSchemasAndNeverInflates(t *testing.T) {
	// 1) Pure NDJSON with repeated info logs, distinct schemas, and unique error records.
	var lines []string
	for i := 0; i < 60; i++ {
		switch i {
		case 18:
			lines = append(lines, `{"ts":"2026-12-11T10:00:18Z","level":"error","service":"auth-proxy","status":401,"msg":"blank bearer token rejected","trace_id":"tr-err-18"}`)
		case 42:
			lines = append(lines, `{"ts":"2026-12-11T10:00:42Z","level":"fatal","service":"auth-proxy","status":503,"error":"upstream_timeout","msg":"upstream dial timeout","trace_id":"tr-err-42"}`)
		case 31:
			lines = append(lines, `{"ts":"2026-12-11T10:00:31Z","event":"config_reload","version":7,"ok":true}`)
		default:
			lines = append(lines, fmt.Sprintf(`{"ts":"2026-12-11T10:00:%02dZ","level":"info","service":"auth-proxy","status":200,"latency_ms":%d,"msg":"upstream proxy request completed"}`, i%60, 10+i%15))
		}
	}
	pureNDJSON := strings.Join(lines, "\n")
	distilled, origTok, compTok, changed := distillToolResultDeterministic(pureNDJSON, "o200k_base", "epoch")
	if !changed || compTok >= origTok {
		t.Fatalf("expected pure NDJSON distillation to reduce tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, mustKeep := range []string{
		lines[0],
		lines[len(lines)-1],
		`"blank bearer token rejected"`,
		`"upstream_timeout"`,
		`"config_reload"`,
		`folded `,
	} {
		if !strings.Contains(distilled, mustKeep) {
			t.Fatalf("expected distilled NDJSON to preserve %q, got:\n%s", mustKeep, distilled)
		}
	}

	// 2) Mixed [RETRY] lines + NDJSON warn stream (Turn 11 pattern).
	var mixed []string
	for i := 0; i < 20; i++ {
		mixed = append(mixed, "[RETRY] upstream connection reset by peer while flushing SSE frame; backing off 250ms")
	}
	for i := 0; i < 50; i++ {
		mixed = append(mixed, fmt.Sprintf(`{"ts":"2026-12-11T10:24:%02dZ","level":"warn","component":"sse_sampler","chunk_bytes":%d,"note":"buffered partial data line across chunk split"}`, i%60, 256+i*16))
	}
	mixedOut, mOrig, mComp, mChanged := distillToolResultDeterministic(strings.Join(mixed, "\n"), "o200k_base", "epoch")
	if !mChanged || mComp >= mOrig {
		t.Fatalf("expected mixed retry+NDJSON distillation to reduce tokens: changed=%v %d->%d", mChanged, mOrig, mComp)
	}
	if !strings.Contains(mixedOut, "repeated 19 more times") || !strings.Contains(mixedOut, "NDJSON records") {
		t.Fatalf("expected both [RETRY] and NDJSON folds, got:\n%s", mixedOut)
	}

	// 3) Unique error records that cannot meet reduction gate must never inflate tokens.
	var uniqueErrs []string
	for i := 0; i < 20; i++ {
		uniqueErrs = append(uniqueErrs, fmt.Sprintf(`{"id":%d,"level":"error","error":"err_code_%03d_%s"}`, i, i, strings.Repeat("x", 80)))
	}
	uniqText := strings.Join(uniqueErrs, "\n")
	outUniq, uOrig, uComp, uChanged := distillToolResultDeterministic(uniqText, "o200k_base", "epoch")
	if uChanged || outUniq != uniqText || uComp != uOrig {
		t.Fatalf("expected non-reducible unique error NDJSON to stay unchanged without inflation: changed=%v %d->%d", uChanged, uOrig, uComp)
	}
}

func TestDistillCompilerBuildErrorsAndStackTraces(t *testing.T) {
	// 1) TypeScript build errors + unique error + node_modules/runtime/recursive stack frames.
	var ts strings.Builder
	ts.WriteString("$ npx tsc --noEmit --pretty false\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&ts, "src/auth/middleware.ts(%d,12): error TS2345: Argument of type 'Claims | undefined' is not assignable to parameter of type 'Claims'.\n", 20+i*4)
		ts.WriteString("  Type 'undefined' is not assignable to type 'Claims'.\n")
	}
	ts.WriteString("src/proxy/sse_parser.ts(104,7): error TS2322: Type 'string | null' is not assignable to type 'string'.\n")
	ts.WriteString("TypeError: Cannot read properties of undefined (reading 'subject')\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&ts, "    at verifyAuthHeader (/workspace/src/auth/middleware.ts:%d:21)\n", 40+i*3)
	}
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&ts, "    at Layer.handle (/workspace/node_modules/express/lib/router/layer.js:%d:5)\n", 90+i)
	}
	ts.WriteString("    at processTicksAndRejections (node:internal/process/task_queues:95:5)\n")
	ts.WriteString("Found 31 errors in 2 files.\n")

	tsDistilled, tsOrig, tsComp, tsChanged := distillToolResultDeterministic(ts.String(), "o200k_base", "epoch")
	if !tsChanged || tsComp >= tsOrig {
		t.Fatalf("expected TS build + stack distillation to save tokens: changed=%v %d->%d", tsChanged, tsOrig, tsComp)
	}
	for _, want := range []string{
		"TS2345",
		"30 total",
		"136:12",
		"src/proxy/sse_parser.ts(104,7): error TS2322",
		"node_modules/runtime frames",
		"Found 31 errors in 2 files.",
	} {
		if !strings.Contains(tsDistilled, want) {
			t.Fatalf("TS distillation missing %q:\n%s", want, tsDistilled)
		}
	}

	// 2) Go build diagnostics + panic goroutine stack with stdlib and repeated frames.
	var goOut strings.Builder
	goOut.WriteString("# github.com/acme/svc/proxy\n")
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&goOut, "proxy/router.go:%d:18: cannot use claims (variable of type *auth.SessionClaims) as auth.SessionClaims value in struct literal\n", 40+i*3)
	}
	goOut.WriteString("panic: runtime error: invalid memory address or nil pointer dereference\n")
	goOut.WriteString("goroutine 42 [running]:\n")
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&goOut, "runtime.gopanic(0x104a00, 0x104b00)\n\t/usr/local/go/src/runtime/panic.go:%d +0x10\n", 700+i*5)
	}
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&goOut, "github.com/acme/svc/proxy.(*Router).HandleRequest%d(0x140001a2000)\n\t/workspace/proxy/router.go:%d +0x1a4\n", i, 110+i*7)
	}
	goOut.WriteString("exit status 2\n")

	goDistilled, goOrig, goComp, goChanged := distillToolResultDeterministic(goOut.String(), "o200k_base", "epoch")
	if !goChanged || goComp >= goOrig {
		t.Fatalf("expected Go build + stack distillation to save tokens: changed=%v %d->%d", goChanged, goOrig, goComp)
	}
	for _, want := range []string{
		"proxy/router.go:40:18",
		"24 total",
		"panic: runtime error",
		"runtime/stdlib frames",
		"16 total",
		"exit status 2",
	} {
		if !strings.Contains(goDistilled, want) {
			t.Fatalf("Go distillation missing %q:\n%s", want, goDistilled)
		}
	}
}

func TestTableAlignmentBoilerplateAndSchemaZeroDefaults(t *testing.T) {
	// 1) Markdown table separator dashes & cell padding + internal unmasked spaces + new line-start boilerplate.
	doc := "Due to the fact that inputs vary, check limits (`max_retries=3`).\n" +
		"As a reminder, prior to editing files, read them.\n\n" +
		"| Column One         | Column Two            | Column Three        |\n" +
		"| :----------------- | :-------------------: | ------------------: |\n" +
		"| alpha     beta     | `keep   in   code`    |   right   aligned   |\n"
	comp, origTok, compTok, changed := localCompressDeterministic(doc, "o200k_base", []string{"max_retries=3"})
	if !changed || compTok >= origTok {
		t.Fatalf("expected table + boilerplate compression: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"Because inputs vary, check limits (`max_retries=3`).",
		"Before editing files, read them.",
		"|:---|:---:|---:|",
		"|alpha beta|`keep   in   code`|right aligned|",
	} {
		if !strings.Contains(comp, want) {
			t.Fatalf("missing %q in compressed output:\n%s", want, comp)
		}
	}

	// 2) Extended lossless JSON Schema zero-semantics pruning.
	schema := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"patternProperties":    map[string]any{},
		"dependentSchemas":     map[string]any{},
		"dependencies":         map[string]any{},
		"allOf":                []any{},
		"minProperties":        0,
		"required":             []any{"name"},
		"properties": map[string]any{
			"name": map[string]any{
				"type":             "string",
				"format":           "   ",
				"minLength":        float64(0),
				"exclusiveMinimum": false,
			},
			"tags": map[string]any{
				"type":             "array",
				"minItems":         json.Number("0"),
				"exclusiveMaximum": false,
				"items":            map[string]any{"type": "string", "minLength": 1},
			},
			"allow_extra": map[string]any{
				"type":                 "object",
				"additionalProperties": true,
			},
		},
	}
	if !hasPrunableJSONSchema(schema) {
		t.Fatalf("expected hasPrunableJSONSchema to detect zero-default schema keys")
	}
	if !compactJSONSchemaLossless(schema) {
		t.Fatalf("expected compactJSONSchemaLossless to prune zero-default keys")
	}
	if hasPrunableJSONSchema(schema) || compactJSONSchemaLossless(schema) {
		t.Fatalf("expected schema pruning to be idempotent on second pass")
	}
	for _, dropped := range []string{"patternProperties", "dependentSchemas", "dependencies", "allOf", "minProperties"} {
		if _, exists := schema[dropped]; exists {
			t.Fatalf("expected zero-semantics key %q to be pruned", dropped)
		}
	}
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" || schema["additionalProperties"] != false {
		t.Fatalf("must preserve $schema and additionalProperties:false: %+v", schema)
	}
	props := schema["properties"].(map[string]any)
	nameProp := props["name"].(map[string]any)
	if _, ok := nameProp["minLength"]; ok {
		t.Fatalf("expected minLength:0 to be pruned")
	}
	if _, ok := nameProp["format"]; ok {
		t.Fatalf("expected blank format to be pruned")
	}
	tagsProp := props["tags"].(map[string]any)
	if _, ok := tagsProp["minItems"]; ok {
		t.Fatalf("expected minItems:0 to be pruned")
	}
	if tagsProp["items"].(map[string]any)["minLength"] != 1 {
		t.Fatalf("non-zero minLength:1 must be preserved")
	}
	if props["allow_extra"].(map[string]any)["additionalProperties"] != true {
		t.Fatalf("additionalProperties:true must be preserved")
	}
}

func TestLocalCompactToolDescriptionCRAndIdempotence(t *testing.T) {
	cases := []string{
		"\r 0",
		" \r 0",
		"0 \r\r\n",
		"\r- item",
		"\r-  item",
		"Please note that # foo ###",
		"\"foo\r\n",
		"```\n\n\n",
		"0\n\n\t0",
		"0\n\t\n\t0",
		"Usage:\n\n    if x:\n        return 1\n\nExtra   spaces   here.",
	}
	for _, input := range cases {
		first, changed1 := localCompactToolDescription(input)
		second, changed2 := localCompactToolDescription(first)
		if changed2 || second != first {
			t.Fatalf("localCompactToolDescription(%q) not idempotent: pass1=(%q, %v) pass2=(%q, %v)", input, first, changed1, second, changed2)
		}
		schema := map[string]any{
			"type": "object",
			"properties": map[string]any{
				"p": map[string]any{
					"type":        "string",
					"description": input,
				},
			},
		}
		if hasPrunableJSONSchemaWithOptions(schema, true) != compactJSONSchemaLosslessWithOptions(schema, true) {
			t.Fatalf("hasPrunableJSONSchemaWithOptions disagreed with compactJSONSchemaLosslessWithOptions for %q", input)
		}
		if hasPrunableJSONSchemaWithOptions(schema, true) || compactJSONSchemaLosslessWithOptions(schema, true) {
			t.Fatalf("schema compaction not idempotent on second pass for %q", input)
		}
	}
}

func TestDistillNDJSONRejectsMultiObjectLines(t *testing.T) {
	var lines []string
	for i := 0; i < 12; i++ {
		if i == 5 {
			lines = append(lines, `{"id":5,"level":"info","msg":"ok"}{"id":500,"level":"error","error":"must_not_drop_second_object"}`)
			continue
		}
		lines = append(lines, fmt.Sprintf(`{"id":%d,"level":"info","msg":"normal log payload padding for distillation check %d"}`, i, i))
	}
	if folded, count := distillNDJSONRun(lines); count != 0 || folded != nil {
		t.Fatalf("expected multi-object NDJSON line to abort distillNDJSONRun, got count=%d folded=%v", count, folded)
	}
	raw := strings.Join(lines, "\n")
	distilled, _, _, _ := distillToolResultDeterministic(raw, "o200k_base", "epoch")
	if !strings.Contains(distilled, "must_not_drop_second_object") {
		t.Fatalf("expected multi-object second record to remain preserved, got:\n%s", distilled)
	}
}

func TestDistillNDJSONEdgeCasesAndShortGuard(t *testing.T) {
	// 1) Short inputs must abort before token counting.
	short := `{"id":1,"level":"info","msg":"tiny"}`
	if out, origTok, compTok, changed := distillToolResultDeterministic(short, "o200k_base", "epoch"); changed || out != short || origTok != 0 || compTok != 0 {
		t.Fatalf("expected short tool result to short-circuit cleanly, got changed=%v orig=%d comp=%d", changed, origTok, compTok)
	}

	// 2) Escaped keys/values, nested error objects, status>=400, ok=false, duplicate keys, and arrays.
	lines := []string{
		`{"id":1,"level":"info","msg":"req 101 \"ok\"","meta":{"a":1}}`,
		`{"id":2,"level":"info","msg":"req 102 \"ok\"","meta":{"a":2}}`,
		`{"id":3,"level":"info","msg":"req 103 \"ok\"","meta":{"a":3}}`,
		`{"id":4,"level":"info","msg":"req 104 \"ok\"","meta":{"a":4}}`,
		`{"id":5,"\u006cevel":"error","msg":"escaped_error_key_must_stay"}`,
		`{"id":6,"level":"info","level":"error","msg":"duplicate_key_error_must_stay"}`,
		`{"id":7,"status":503,"msg":"status_503_must_stay"}`,
		`{"id":8,"ok":false,"msg":"ok_false_must_stay"}`,
		`{"id":9,"error":{"code":"E_CONN"},"msg":"nested_err_obj_must_stay"}`,
		`{"id":10,"error":{},"msg":"empty_err_obj_10"}`,
		`{"id":11,"level":"info","msg":"req 105 \"ok\"","meta":{"a":5}}`,
		`{"id":12,"level":"info","msg":"req 106 \"ok\"","meta":{"a":6}}`,
	}
	folded, count := distillNDJSONRun(lines)
	if count == 0 || len(folded) == 0 {
		t.Fatalf("expected repetitive info lines to fold, got count=%d", count)
	}
	joined := strings.Join(folded, "\n")
	for _, mustKeep := range []string{
		"escaped_error_key_must_stay",
		"duplicate_key_error_must_stay",
		"status_503_must_stay",
		"ok_false_must_stay",
		"nested_err_obj_must_stay",
	} {
		if !strings.Contains(joined, mustKeep) {
			t.Fatalf("expected error record %q preserved in:\n%s", mustKeep, joined)
		}
	}

	// Array NDJSON run.
	var arrLines []string
	for i := 0; i < 10; i++ {
		arrLines = append(arrLines, fmt.Sprintf(`[1, 2, %d]`, i))
	}
	arrFolded, arrCount := distillNDJSONRun(arrLines)
	if arrCount == 0 || !strings.Contains(strings.Join(arrFolded, "\n"), "array[3]") {
		t.Fatalf("expected array NDJSON run to fold with array[3] label, got count=%d out=%v", arrCount, arrFolded)
	}

	// Invalid JSON line aborts run safely.
	badLines := append([]string{}, lines[:8]...)
	badLines[4] = `{"id":5,"broken":`
	if badFolded, badCount := distillNDJSONRun(badLines); badCount != 0 || badFolded != nil {
		t.Fatalf("expected invalid JSON line to abort distillNDJSONRun, got count=%d", badCount)
	}

	// Non-ASCII error level (e.g. Turkish İ -> 'i' under strings.ToLower) must still classify as error (R1).
	unicodeErrLines := []string{
		`{"id":1,"level":"info","msg":"ok 1"}`,
		`{"id":2,"level":"info","msg":"ok 2"}`,
		`{"id":3,"level":"info","msg":"ok 3"}`,
		`{"id":4,"level":"crİt","msg":"unicode_crit_must_stay"}`,
		`{"id":5,"level":"info","msg":"ok 4"}`,
		`{"id":6,"level":"info","msg":"ok 5"}`,
	}
	uFolded, uCount := distillNDJSONRun(unicodeErrLines)
	if uCount == 0 || !strings.Contains(strings.Join(uFolded, "\n"), "unicode_crit_must_stay") {
		t.Fatalf("expected non-ASCII error level crİt to be preserved, got count=%d out=%v", uCount, uFolded)
	}

	// Keys containing delimiter characters like ',' must not collide with separate keys (R2).
	delimLines := []string{
		`{"a,b":1,"level":"info","msg":"pad 1"}`,
		`{"a":1,"b":2,"level":"info","msg":"pad 2"}`,
		`{"a":1,"b":2,"level":"info","msg":"pad 3"}`,
		`{"a":1,"b":2,"level":"info","msg":"pad 4"}`,
		`{"a":1,"b":2,"level":"info","msg":"pad 5"}`,
		`{"a":1,"b":2,"level":"info","msg":"pad 6"}`,
	}
	dFolded, dCount := distillNDJSONRun(delimLines)
	if dCount == 0 || !strings.Contains(strings.Join(dFolded, "\n"), `"a,b":1`) || !strings.Contains(strings.Join(dFolded, "\n"), `"b":2`) {
		t.Fatalf("expected distinct schemas {\"a,b\"} and {\"a\",\"b\"} to both keep their first record, got count=%d out=%v", dCount, dFolded)
	}
}

func TestFoldCompilerDiagsAfterTemplateFoldAndLinearBlankRuns(t *testing.T) {
	// R4: diagCursor must advance past lines skipped by template/repeat folding so later diagnostics still fold.
	diagAfterTemplate := []string{
		"[INFO] ./a.go:#: x",
		"[INFO] ./a.go:1: x",
		"[INFO] ./a.go:2: x",
		"[INFO] ./a.go:3: x",
		"plain",
		"src/z.go:1:1: undefined: foo",
		"src/z.go:2:1: undefined: foo",
		"src/z.go:3:1: undefined: foo",
	}
	out, folded := foldCompilerDiagsAndRepeats(diagAfterTemplate)
	if folded != 4 {
		t.Fatalf("expected folded=4 (2 template + 2 compiler diags), got %d; out=%v", folded, out)
	}
	if !strings.Contains(strings.Join(out, "\n"), "+2 more similar diagnostics in src/z.go") {
		t.Fatalf("expected src/z.go diagnostic group to fold after template fold, got %v", out)
	}

	// R5: large blank-line runs in localCompactToolDescription must remain O(n), not quadratic.
	start := time.Now()
	hugeBlank := "a" + strings.Repeat("\n \n", 10000) + "b"
	comp, changed := localCompactToolDescription(hugeBlank)
	elapsed := time.Since(start)
	if !changed || comp != "a\nb" {
		t.Fatalf("unexpected compaction result: changed=%v out=%q", changed, comp)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("localCompactToolDescription took too long on 10k blank-line run (%v > 250ms)", elapsed)
	}

	hugeBlankCode := "a" + strings.Repeat("\n \n", 10000) + "\t0"
	compCode, changedCode := localCompactToolDescription(hugeBlankCode)
	if !changedCode || compCode != "a\n\n\t0" {
		t.Fatalf("expected blank line preserved before indented code, got changed=%v out=%q", changedCode, compCode)
	}
	if compCode2, changedCode2 := localCompactToolDescription(compCode); changedCode2 || compCode2 != compCode {
		t.Fatalf("expected idempotent result for hugeBlankCode, got changed=%v out=%q", changedCode2, compCode2)
	}
}
