package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
		"\xe3\x80\u3000\x80",
		"\xc3\u3000\xa9",
		"\xe3\x80\u3000",
		"\u3000\x80",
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

func TestDistillGitDiffPreservesAllFilesHunksAndSpecialHeaders(t *testing.T) {
	var diff strings.Builder
	diff.WriteString("diff --git a/auth/middleware.go b/auth/middleware.go\n")
	diff.WriteString("index 8a31f21..c94e01b 100644\n")
	diff.WriteString("--- a/auth/middleware.go\n")
	diff.WriteString("+++ b/auth/middleware.go\n")
	for h := 0; h < 12; h++ {
		fmt.Fprintf(&diff, "@@ -%d,9 +%d,10 @@ func rule%d(ctx context.Context) error {\n", 20+h*20, 20+h*20, h)
		diff.WriteString(" \t// leading unchanged context line 1\n")
		diff.WriteString(" \t// leading unchanged context line 2\n")
		diff.WriteString("-\tif oldCheck() {\n")
		diff.WriteString("+\tif newCheck() {\n")
		diff.WriteString(" \t\treturn nil\n")
		diff.WriteString(" \t}\n")
		diff.WriteString(" \t// trailing unchanged context line 3\n")
	}
	diff.WriteString("diff --git a/new_file.ts b/new_file.ts\n")
	diff.WriteString("new file mode 100644\n")
	diff.WriteString("index 0000000..1234abc\n")
	diff.WriteString("--- /dev/null\n")
	diff.WriteString("+++ b/new_file.ts\n")
	diff.WriteString("@@ -0,0 +1,2 @@\n")
	diff.WriteString("+export const addedFlag = true;\n")
	diff.WriteString("+export const maxRetries = 3;\n")
	diff.WriteString("diff --git a/old_name.go b/renamed_name.go\n")
	diff.WriteString("similarity index 98%\n")
	diff.WriteString("rename from old_name.go\n")
	diff.WriteString("rename to renamed_name.go\n")
	diff.WriteString("diff --git a/logo.png b/logo.png\n")
	diff.WriteString("index a1b2c3d..e4f5a6b 100644\n")
	diff.WriteString("Binary files a/logo.png and b/logo.png differ\n")

	raw := diff.String()
	out, origTok, compTok, changed := distillToolResultDeterministic(raw, "o200k_base", "epoch")
	if !changed || compTok >= origTok {
		t.Fatalf("expected git diff distillation to save tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"diff --git a/auth/middleware.go b/auth/middleware.go",
		"@@ -240,9 +240,10 @@ func rule11(ctx context.Context) error {",
		"-\tif oldCheck() {",
		"+\tif newCheck() {",
		"diff --git a/new_file.ts b/new_file.ts",
		"new file mode 100644",
		"--- /dev/null",
		"+++ b/new_file.ts",
		"+export const addedFlag = true;",
		"rename from old_name.go",
		"rename to renamed_name.go",
		"Binary files a/logo.png and b/logo.png differ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("git diff distillation dropped required line %q:\n%s", want, out)
		}
	}
	for _, dropped := range []string{"index 8a31f21..c94e01b", "index a1b2c3d..e4f5a6b", "--- a/auth/middleware.go", "+++ b/auth/middleware.go"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("expected redundant header %q to be folded:\n%s", dropped, out)
		}
	}
	// Idempotence: second pass must not change or further mutate.
	if out2, _, _, ch2 := distillToolResultDeterministic(out, "o200k_base", "epoch"); ch2 || out2 != out {
		t.Fatalf("expected git diff distillation to be idempotent, got ch2=%v", ch2)
	}

	// Zero-context multi-file diff must NEVER fall back to destructive Pass-4 line slicing.
	var u0 strings.Builder
	u0.WriteString("diff --git a/file1.go b/file1.go\n")
	for h := 0; h < 20; h++ {
		fmt.Fprintf(&u0, "@@ -%d,1 +%d,1 @@ func f%d() {\n-old%d\n+new%d\n", h*10+1, h*10+1, h, h, h)
	}
	u0.WriteString("diff --git a/file2.go b/file2.go\n")
	for h := 0; h < 20; h++ {
		fmt.Fprintf(&u0, "@@ -%d,1 +%d,1 @@ func g%d() {\n-oldg%d\n+newg%d\n", h*10+1, h*10+1, h, h, h)
	}
	u0Raw := u0.String()
	u0Out, _, _, u0Changed := distillToolResultDeterministic(u0Raw, "o200k_base", "epoch")
	if u0Changed || u0Out != u0Raw {
		t.Fatalf("expected zero-context multi-file diff without redundant metadata to remain intact (never Pass-4 sliced), got changed=%v", u0Changed)
	}
	// Mixed 1-hunk git diff followed by 400 INFO log lines must fall through to log distillation in aggressive mode (N1).
	var mixedDiffLog strings.Builder
	mixedDiffLog.WriteString("diff --git a/small.go b/small.go\n")
	mixedDiffLog.WriteString("index 1111111..2222222 100644\n")
	mixedDiffLog.WriteString("--- a/small.go\n")
	mixedDiffLog.WriteString("+++ b/small.go\n")
	mixedDiffLog.WriteString("@@ -1,2 +1,2 @@\n-old\n+new\n")
	for i := 0; i < 400; i++ {
		mixedDiffLog.WriteString("2026-12-11T10:00:00Z [INFO] worker synced shard cleanly without errors\n")
	}
	if looksLikeGitDiff(mixedDiffLog.String()) {
		t.Fatalf("expected 1-tiny-hunk diff + 400 INFO log lines NOT to match looksLikeGitDiff")
	}
	mixedOut, mOrig, mComp, mChanged := distillToolResultDeterministic(mixedDiffLog.String(), "o200k_base", "aggressive")
	if !mChanged || mComp*2 >= mOrig || !strings.Contains(mixedOut, "repeated ") {
		t.Fatalf("expected mixed 1-hunk diff + 400 INFO logs to distill log repeats: changed=%v %d->%d", mChanged, mOrig, mComp)
	}

	// Reversed N1 guard: 400 INFO log lines followed by a 1-tiny-hunk diff must also route to log compaction.
	var logThenTinyDiff strings.Builder
	for i := 0; i < 400; i++ {
		logThenTinyDiff.WriteString("2026-12-11T10:00:00Z [INFO] worker synced shard cleanly without errors\n")
	}
	logThenTinyDiff.WriteString("diff --git a/small.go b/small.go\nindex 1111111..2222222 100644\n--- a/small.go\n+++ b/small.go\n@@ -1,2 +1,2 @@\n-old\n+new\n")
	if looksLikeGitDiff(logThenTinyDiff.String()) {
		t.Fatalf("expected 400 INFO log lines + 1-tiny-hunk diff NOT to match looksLikeGitDiff")
	}
	revOut, revOrig, revComp, revChanged := distillToolResultDeterministic(logThenTinyDiff.String(), "o200k_base", "aggressive")
	if !revChanged || revComp*2 >= revOrig || !strings.Contains(revOut, "repeated ") {
		t.Fatalf("expected 400 INFO logs + 1-hunk diff to distill log repeats: changed=%v %d->%d", revChanged, revOrig, revComp)
	}

	// Build logs (~75-150 lines, e.g. `cargo build && git diff`) preceding a genuine multi-file/multi-hunk
	// git diff must route to distillGitDiffLines (never aggressive Pass-4 slicing that drops @@ hunk headers).
	var cargoBuildPlusDiff strings.Builder
	cargoBuildPlusDiff.WriteString("$ cargo build && git diff\n")
	for i := 0; i < 110; i++ {
		fmt.Fprintf(&cargoBuildPlusDiff, "   Compiling svc_crate_%02d v0.1.%d\n", i, i%10)
	}
	cargoBuildPlusDiff.WriteString("    Finished `dev` profile [unoptimized + debuginfo] target(s) in 3.42s\n")
	for f := 0; f < 2; f++ {
		fmt.Fprintf(&cargoBuildPlusDiff, "diff --git a/src/mod_%d.rs b/src/mod_%d.rs\n", f, f)
		fmt.Fprintf(&cargoBuildPlusDiff, "index %07x..%07x 100644\n", 0x1111110+f, 0x2222220+f)
		fmt.Fprintf(&cargoBuildPlusDiff, "--- a/src/mod_%d.rs\n", f)
		fmt.Fprintf(&cargoBuildPlusDiff, "+++ b/src/mod_%d.rs\n", f)
		for h := 0; h < 6; h++ {
			fmt.Fprintf(&cargoBuildPlusDiff, "@@ -%d,12 +%d,12 @@ pub fn handler_%d_%d() {\n", 20+h*20, 20+h*20, f, h)
			for c := 0; c < 4; c++ {
				fmt.Fprintf(&cargoBuildPlusDiff, "     let unchanged_before_%d_%d_%d = true;\n", f, h, c)
			}
			fmt.Fprintf(&cargoBuildPlusDiff, "-    let old_limit = %d;\n", h+1)
			fmt.Fprintf(&cargoBuildPlusDiff, "+    let new_limit = %d;\n", h+2)
			for c := 0; c < 4; c++ {
				fmt.Fprintf(&cargoBuildPlusDiff, "     let unchanged_after_%d_%d_%d = true;\n", f, h, c)
			}
		}
	}
	bdRaw := cargoBuildPlusDiff.String()
	if !looksLikeGitDiff(bdRaw) {
		t.Fatalf("expected cargo build (~110 lines) + multi-file git diff to match looksLikeGitDiff")
	}
	bdOut, bdOrig, bdComp, bdChanged := distillToolResultDeterministic(bdRaw, "o200k_base", "aggressive")
	if !bdChanged || bdComp >= bdOrig {
		t.Fatalf("expected build+diff to distill cleanly in aggressive mode: changed=%v %d->%d", bdChanged, bdOrig, bdComp)
	}
	if strings.Contains(bdOut, "... [omitted ") {
		t.Fatalf("expected build+diff NOT to fall back to Pass-4 line omission:\n%s", bdOut)
	}
	for f := 0; f < 2; f++ {
		fileHdr := fmt.Sprintf("diff --git a/src/mod_%d.rs b/src/mod_%d.rs", f, f)
		if !strings.Contains(bdOut, fileHdr) {
			t.Fatalf("missing file header %q in build+diff output", fileHdr)
		}
		for h := 0; h < 6; h++ {
			hunkHdr := fmt.Sprintf("@@ -%d,12 +%d,12 @@ pub fn handler_%d_%d() {", 20+h*20, 20+h*20, f, h)
			if !strings.Contains(bdOut, hunkHdr) {
				t.Fatalf("missing hunk header %q in build+diff output", hunkHdr)
			}
		}
	}
	if bdOut2, _, _, bdCh2 := distillToolResultDeterministic(bdOut, "o200k_base", "aggressive"); bdCh2 || bdOut2 != bdOut {
		t.Fatalf("expected build+diff distillation to remain idempotent on second pass, got ch2=%v", bdCh2)
	}

	// Build log (~140 lines) slightly longer in line count than a multi-file/multi-hunk diff (~84 lines)
	// must still route to distillGitDiffLines (never Pass-4 slicing).
	var longBuildSmallMultiDiff strings.Builder
	for i := 0; i < 140; i++ {
		fmt.Fprintf(&longBuildSmallMultiDiff, "   Compiling dep_%03d v0.2.0\n", i)
	}
	for f := 0; f < 2; f++ {
		fmt.Fprintf(&longBuildSmallMultiDiff, "diff --git a/pkg/f%d.go b/pkg/f%d.go\n", f, f)
		fmt.Fprintf(&longBuildSmallMultiDiff, "index 1234567..89abcde 100644\n--- a/pkg/f%d.go\n+++ b/pkg/f%d.go\n", f, f)
		for h := 0; h < 2; h++ {
			fmt.Fprintf(&longBuildSmallMultiDiff, "@@ -%d,4 +%d,4 @@ func f%d_%d() {\n \tctx1()\n-\told%d_%d()\n+\tnew%d_%d()\n \tctx2()\n", 10+h*15, 10+h*15, f, h, f, h, f, h)
		}
	}
	if !looksLikeGitDiff(longBuildSmallMultiDiff.String()) {
		t.Fatalf("expected ~140-line build log + 2-file/4-hunk git diff to match looksLikeGitDiff")
	}
	lbOut, _, _, _ := distillToolResultDeterministic(longBuildSmallMultiDiff.String(), "o200k_base", "aggressive")
	if strings.Contains(lbOut, "... [omitted ") || !strings.Contains(lbOut, "@@ -25,4 +25,4 @@ func f1_1() {") {
		t.Fatalf("expected ~140-line build log + multi-hunk diff to preserve all @@ hunk headers without Pass-4 slicing")
	}
}

func TestDistillDirListingsLsTreeFindAndCompactWideSpaces(t *testing.T) {
	var ls strings.Builder
	ls.WriteString("$ ls -la build/\ntotal 960\n")
	ls.WriteString("drwxr-xr-x  12 dev  staff     384 Dec 11 10:15 .\n")
	ls.WriteString("drwxr-xr-x  20 dev  staff     640 Dec 11 10:15 ..\n")
	ls.WriteString("lrwxr-xr-x   1 dev  staff      14 Dec 11 10:15 current -> release_v2\n")
	for i := 0; i < 24; i++ {
		links := 1
		if i == 2 {
			links = 3
		}
		fmt.Fprintf(&ls, "-rw-r--r--   %d dev  staff   %5d Dec 11 10:15 artifact_%02d.js.map\n", links, 10000+i*128, i)
	}
	ls.WriteString("\nsrc/\n├── auth\n│   ├── middleware.ts\n│   └── session.ts\n└── generated\n")
	for i := 0; i < 14; i++ {
		prefix := "    ├── "
		if i == 13 {
			prefix = "    └── "
		}
		fmt.Fprintf(&ls, "%sgen_file_%02d.ts\n", prefix, i)
	}
	for i := 0; i < 14; i++ {
		fmt.Fprintf(&ls, "pkg/sub/item_%02d.go\n", i)
	}
	raw := ls.String()
	out, origTok, compTok, changed := distillToolResultDeterministic(raw, "o200k_base", "epoch")
	if !changed || compTok >= origTok {
		t.Fatalf("expected dir listing distillation to save tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"[ls -l common: -rw-r--r-- 1 dev:staff Dec 11 10:15]",
		"-rw-r--r-- 3 dev staff 10256 Dec 11 10:15 artifact_02.js.map",
		"current -> release_v2",
		"artifact_00.js.map",
		"artifact_23.js.map",
		"├── auth",
		"│   ├── middleware.ts",
		"gen_file_00.ts",
		"gen_file_13.ts",
		"pkg/sub/item_00.go",
		"pkg/sub/item_13.go",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("dir listing distillation missing %q:\n%s", want, out)
		}
	}
	if out2, _, _, ch2 := distillToolResultDeterministic(out, "o200k_base", "epoch"); ch2 || out2 != out {
		t.Fatalf("expected dir listing distillation to be idempotent, got ch2=%v", ch2)
	}

	// compactWideSpacesInLine compacts ls -l metadata columns to single spaces while preserving multi-space filenames (B1).
	lsLine := "-rw-r--r--   1 dev  staff    12000 Dec 11 10:27 file  with   spaces 00.txt"
	if got, ok := compactWideSpacesInLine(lsLine, nil); !ok || got != "-rw-r--r-- 1 dev staff 12000 Dec 11 10:27 file  with   spaces 00.txt" {
		t.Fatalf("unexpected compactWideSpacesInLine for ls line: ok=%v got=%q", ok, got)
	}
	lsCol := compactWideAlignedColumns("-rw-r--r--   1 user  staff      0 Dec 11 10:00 file  with  spaces 00.txt\nnote:   x\n")
	if !strings.Contains(lsCol, "10:00 file  with  spaces 00.txt") || !strings.Contains(lsCol, "note:  x") {
		t.Fatalf("expected ls multi-space filename preserved and non-ls wide spaces compacted, got:\n%s", lsCol)
	}
}

func TestDistillTestRunnersParallelGoPytestCargoJestAndMarkdownTable(t *testing.T) {
	// 1) Parallel go test + pytest + cargo test + jest/vitest passing runs with failures preserved.
	var sb strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== RUN   TestParallelCase_%02d\n=== PAUSE TestParallelCase_%02d\n", i, i)
	}
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== CONT  TestParallelCase_%02d\n--- PASS: TestParallelCase_%02d (0.01s)\n", i, i)
	}
	sb.WriteString("=== RUN   TestCriticalFailure\n    auth_test.go:88: expected 401, got 500\n--- FAIL: TestCriticalFailure (0.02s)\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, "tests/test_auth.py::test_token_case_%02d PASSED                             [ %2d%%]\n", i, (i+1)*8)
	}
	sb.WriteString("tests/test_auth.py::test_expired_rejected FAILED                    [ 90%]\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, "test auth::tests::case_%02d ... ok\n", i)
	}
	sb.WriteString("test auth::tests::rejects_tampered_jwt ... FAILED\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, "  ✓ handles distinct scenario alpha_%02d_check (%dms)\n", i, 2+i)
	}
	sb.WriteString("  × rejects missing signature header (4ms)\n")

	out, origTok, compTok, changed := distillToolResultDeterministic(sb.String(), "o200k_base", "epoch")
	if !changed || compTok >= origTok {
		t.Fatalf("expected multi-runner test log distillation to save tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"TestCriticalFailure",
		"auth_test.go:88: expected 401, got 500",
		"--- FAIL: TestCriticalFailure",
		"tests/test_auth.py::test_expired_rejected FAILED",
		"test auth::tests::rejects_tampered_jwt ... FAILED",
		"× rejects missing signature header (4ms)",
		"folded ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("test runner distillation missing %q:\n%s", want, out)
		}
	}

	// 2) Large Markdown table (>2KB) including minimal GFM |-| separators preserves header + separator + sample rows + diagnostic rows.
	var tbl strings.Builder
	tbl.WriteString("| Check ID | Module | Status | Latency |\n")
	tbl.WriteString("|-|:-:|:-|-:|\n")
	for i := 0; i < 36; i++ {
		status := "PASS"
		if i == 15 {
			status = "ERROR: timeout_exceeded"
		}
		fmt.Fprintf(&tbl, "| check_%02d | service_auth_module_component_v%d | %s | %dms |\n", i, i, status, 10+i)
	}
	tblRaw := tbl.String()
	tblOut, tblOrig, tblComp, tblChanged := distillToolResultDeterministic(tblRaw, "o200k_base", "epoch")
	if !tblChanged || tblComp >= tblOrig {
		t.Fatalf("expected large markdown table distillation to save tokens: changed=%v %d->%d", tblChanged, tblOrig, tblComp)
	}
	for _, want := range []string{
		"| Check ID | Module | Status | Latency |",
		"|-|:-:|:-|-:|",
		"| check_00 |",
		"ERROR: timeout_exceeded",
		"| check_35 |",
		"folded ",
	} {
		if !strings.Contains(tblOut, want) {
			t.Fatalf("large markdown table distillation missing %q:\n%s", want, tblOut)
		}
	}
	if isPytestPassLine("INFO root:test_a.py:12 step PASSED") {
		t.Fatalf("captured log line ending in PASSED must not be classified as a pytest case")
	}
}

func TestCollapseRepeatedToolLinesTwoLongRepeats(t *testing.T) {
	// Long (>=48 chars) 2-line identical diagnostic repeat folds in distill=off, while short 2-line repeat does not.
	longLine := "2026-12-11T10:24:00Z [WARN] upstream connection reset by peer while flushing SSE frame"
	in := longLine + "\n" + longLine + "\nstep done\n"
	out, origTok, compTok, changed := localCompressToolResult(in, "o200k_base", nil)
	if !changed || compTok >= origTok {
		t.Fatalf("expected 2-line long diagnostic repeat to fold in distill=off: changed=%v %d->%d", changed, origTok, compTok)
	}
	if !strings.Contains(out, "[... repeated 1 more times]") {
		t.Fatalf("expected repeat marker for 2 long identical log lines, got:\n%s", out)
	}

	shortRepeat := "ERROR: fail\nERROR: fail\n"
	if got := collapseRepeatedToolLines(shortRepeat); got != shortRepeat {
		t.Fatalf("expected short 2-line repeat not to inflate, got:\n%s", got)
	}
}

func TestDistillToolResultDeterministicIdempotentAcrossAllTypes(t *testing.T) {
	// 1) 10 subdirs × 10 files dir listing (~62+ line distilled output with >= 10 lines & >= minToolResultDistillRunes).
	var dirSB strings.Builder
	for d := 0; d < 10; d++ {
		fmt.Fprintf(&dirSB, "services/module_%02d:\n", d)
		for f := 0; f < 10; f++ {
			fmt.Fprintf(&dirSB, "-rw-r--r--   1 dev  staff   %5d Dec 11 10:15 handler_component_worker_%02d.go\n", 1024+f*128, f)
		}
	}

	// 2) Code tool output (>10 distilled lines & >= minToolResultDistillRunes).
	var codeSB strings.Builder
	codeSB.WriteString("package worker\n\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&codeSB, "func processTask_%02d(ctx context.Context, payload []byte) error {\n", i)
		for l := 0; l < 6; l++ {
			fmt.Fprintf(&codeSB, "\tstepVal_%d := len(payload) + %d\n", l, i*10+l)
			fmt.Fprintf(&codeSB, "\t_ = stepVal_%d\n", l)
		}
		codeSB.WriteString("\treturn nil\n}\n\n")
	}

	// 3) NDJSON output (>10 distilled lines & >= minToolResultDistillRunes).
	var ndjsonSB strings.Builder
	for i := 0; i < 15; i++ {
		fmt.Fprintf(&ndjsonSB, `{"ts":"2026-12-11T10:00:%02dZ","level":"warn","worker_id":"w_%02d","extra_key_%02d":%d,"msg":"distinct schema diagnostic payload for regression check with extended contextual trace metadata_%02d"}`+"\n", i, i, i, i*17, i)
	}
	for i := 0; i < 65; i++ {
		fmt.Fprintf(&ndjsonSB, `{"ts":"2026-12-11T10:01:%02dZ","level":"info","service":"worker","status":200,"msg":"heartbeat ok"}`+"\n", i%60)
	}

	// 4) Unstructured log output (>10 distilled lines & >= minToolResultDistillRunes).
	var logSB strings.Builder
	for i := 0; i < 90; i++ {
		if i%10 == 5 {
			fmt.Fprintf(&logSB, "2026-12-11T10:02:%02dZ ERROR worker subsystem_%02d failed health probe with distinct code ERR_%04d\n", i%60, i, 5000+i)
		} else {
			fmt.Fprintf(&logSB, "2026-12-11T10:02:%02dZ INFO worker processing batch item sequence=%04d checksum=abc%04d\n", i%60, i, i*3)
		}
	}

	cases := []struct {
		name string
		raw  string
	}{
		{name: "dir_listing_10x10", raw: dirSB.String()},
		{name: "code", raw: codeSB.String()},
		{name: "ndjson", raw: ndjsonSB.String()},
		{name: "log", raw: logSB.String()},
	}

	for _, tc := range cases {
		for _, mode := range []string{"epoch", "aggressive"} {
			out1, origTok, compTok, changed := distillToolResultDeterministic(tc.raw, "o200k_base", mode)
			if !changed || compTok >= origTok {
				t.Fatalf("%s (%s): expected first distillation to reduce tokens: changed=%v %d->%d", tc.name, mode, changed, origTok, compTok)
			}
			if !strings.HasPrefix(out1, "[Babel ") {
				t.Fatalf("%s (%s): expected [Babel header, got:\n%s", tc.name, mode, out1)
			}
			if lineCnt := len(strings.Split(out1, "\n")); lineCnt < 10 {
				t.Fatalf("%s (%s): expected >= 10 distilled lines to exercise Pass-4 guard, got %d", tc.name, mode, lineCnt)
			}
			if runeCnt := utf8.RuneCountInString(out1); runeCnt < minToolResultDistillRunes {
				t.Fatalf("%s (%s): expected >= %d distilled runes to exercise Pass-4 guard, got %d", tc.name, mode, minToolResultDistillRunes, runeCnt)
			}

			out2, o2, c2, ch2 := distillToolResultDeterministic(out1, "o200k_base", mode)
			if ch2 || out2 != out1 || o2 != 0 || c2 != 0 {
				t.Fatalf("%s (%s): expected second distillation to be no-op idempotent, got ch2=%v o2=%d c2=%d\nout2:\n%s", tc.name, mode, ch2, o2, c2, out2)
			}
			if hdrCount := strings.Count(out2, "[Babel "); hdrCount != 1 {
				t.Fatalf("%s (%s): expected exactly 1 [Babel header, got %d:\n%s", tc.name, mode, hdrCount, out2)
			}
		}
	}
}

func TestDistillPythonTracebackAndJSWebpackStacks(t *testing.T) {
	// 1) Python traceback containing code lines (def/import/return/if) must NOT hit distillToolResultCode,
	// must fold site-packages/.venv/dist-packages/stdlib runs >=3 and ^^^ carets, while keeping all user frames,
	// chained exception headers, and final exception lines.
	var py strings.Builder
	py.WriteString("Traceback (most recent call last):\n")
	py.WriteString("  File \"/app/src/orders/checkout.py\", line 84, in charge_order\n")
	py.WriteString("    def _send(): return client.post(url, json=payload)\n")
	py.WriteString("                 ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("  File \"/app/.venv/lib/python3.12/site-packages/httpx/_client.py\", line 1145, in post\n")
	py.WriteString("    return self.request(\"POST\", url, json=json)\n")
	py.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("  File \"/app/.venv/lib/python3.12/site-packages/httpx/_client.py\", line 825, in request\n")
	py.WriteString("    return self.send(request, auth=auth)\n")
	py.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("  File \"/usr/lib/python3.12/asyncio/runners.py\", line 118, in run\n")
	py.WriteString("    return self._loop.run_until_complete(task)\n")
	py.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("  File \"/app/.venv/dist-packages/httpcore/_sync/connection_pool.py\", line 216, in handle_request\n")
	py.WriteString("    import ssl; return conn.handle_request(request)\n")
	py.WriteString("                       ^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("  File \"/app/src/orders/retry_hook.py\", line 19, in on_timeout\n")
	py.WriteString("    if should_retry: return fallback_charge()\n")
	py.WriteString("                     ^^^^^^^^^^^^^^^^^^^^^^^^\n")
	py.WriteString("httpx.ReadTimeout: timed out after 5.0s\n\n")
	py.WriteString("During handling of the above exception, another exception occurred:\n\n")
	py.WriteString("Traceback (most recent call last):\n")
	py.WriteString("  File \"/app/src/api/routes.py\", line 42, in create_order\n")
	py.WriteString("    return charge_order(req)\n")
	py.WriteString("           ^^^^^^^^^^^^^^^^^\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&py, "  File \"/app/.venv/lib/python3.12/site-packages/starlette/routing_%02d.py\", line %d, in handle\n", i, 100+i*10)
		py.WriteString("    return await self.app(scope, receive, send)\n")
		py.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
	}
	py.WriteString("RuntimeError: order checkout failed for order_id=ord_98765\n")

	pyRaw := py.String()
	if looksLikeCodeToolOutput(pyRaw) {
		t.Fatalf("looksLikeCodeToolOutput must reject Python tracebacks containing code snippets")
	}
	pyOut, pyOrig, pyComp, pyChanged := distillToolResultDeterministic(pyRaw, "o200k_base", "epoch")
	if !pyChanged || pyComp >= pyOrig {
		t.Fatalf("expected Python traceback distillation to save tokens: changed=%v %d->%d", pyChanged, pyOrig, pyComp)
	}
	for _, want := range []string{
		`File "/app/src/orders/checkout.py", line 84, in charge_order`,
		`File "/app/src/orders/retry_hook.py", line 19, in on_timeout`,
		`File "/app/src/api/routes.py", line 42, in create_order`,
		"httpx.ReadTimeout: timed out after 5.0s",
		"During handling of the above exception, another exception occurred:",
		"RuntimeError: order checkout failed for order_id=ord_98765",
		"site-packages/stdlib frames",
	} {
		if !strings.Contains(pyOut, want) {
			t.Fatalf("Python traceback distillation missing %q:\n%s", want, pyOut)
		}
	}
	if strings.Contains(pyOut, "^^^") {
		t.Fatalf("expected Python traceback caret lines to be collapsed:\n%s", pyOut)
	}
	if pyOut2, _, _, ch2 := distillToolResultDeterministic(pyOut, "o200k_base", "epoch"); ch2 || pyOut2 != pyOut {
		t.Fatalf("Python traceback distillation not idempotent: ch2=%v", ch2)
	}
	if folded2, fCnt := foldStackTracesInLines(strings.Split(pyOut, "\n")); fCnt != 0 || len(folded2) == 0 {
		t.Fatalf("expected direct foldStackTracesInLines on distilled Python traceback to be idempotent, got fCnt=%d", fCnt)
	}

	// 2) JS/Webpack/Vite/Next/pnpm stack frames (including 4-frame run threshold).
	jsFrames := []string{
		"TypeError: Cannot read properties of undefined (reading 'userId')",
		"    at CheckoutPage (/app/src/pages/checkout.tsx:18:5)",
		"    at renderWithHooks (webpack-internal:///./node_modules/react-dom/cjs/react-dom.development.js:15486:18)",
		"    at mountIndeterminateComponent (webpack://next-app/./dist/chunk-abc.js:4102:11)",
		"    at callCallback (http://localhost:5173/deps/.vite/chunk-XYZ.js:120:9)",
		"    at runLoader (/app/.next/server/chunks/842.js:55:3)",
		"    at invokeHook (/repo/.pnpm/react@18.3.1/index.js:88:12)",
		"    at submitOrder (/app/src/api/submit.ts:91:4)",
	}
	jsFolded, jsFoldCount := foldStackTracesInLines(jsFrames)
	if jsFoldCount != 4 {
		t.Fatalf("expected 4 bundled/dep JS frames folded, got %d:\n%s", jsFoldCount, strings.Join(jsFolded, "\n"))
	}
	jsJoined := strings.Join(jsFolded, "\n")
	if !strings.Contains(jsJoined, "CheckoutPage (/app/src/pages/checkout.tsx:18:5)") ||
		!strings.Contains(jsJoined, "submitOrder (/app/src/api/submit.ts:91:4)") ||
		!strings.Contains(jsJoined, "node_modules/runtime frames") {
		t.Fatalf("unexpected JS/webpack stack folding:\n%s", jsJoined)
	}
	// Threshold == 4 consecutive frames
	short4 := []string{
		"Error: boom",
		"    at a (webpack://app/a.js:1:1)",
		"    at b (webpack-internal:///b.js:2:2)",
		"    at c (http://localhost/.vite/c.js:3:3)",
		"    at d (/app/.next/d.js:4:4)",
	}
	shortFolded, shortCnt := foldStackTracesInLines(short4)
	if shortCnt != 3 {
		t.Fatalf("expected 4-frame JS run threshold to fold 3 frames, got %d:\n%s", shortCnt, strings.Join(shortFolded, "\n"))
	}
	if _, reCnt := foldStackTracesInLines(shortFolded); reCnt != 0 {
		t.Fatalf("expected JS stack folding to be idempotent, got reCnt=%d", reCnt)
	}
}

func TestDistillJSONArrayPreservesMiddleErrorsAndColumnarTables(t *testing.T) {
	// 1) 60-item JSON array with middle CrashLoopBackOff / OOMKilled / status>=400 / ok:false / error items.
	arr := make([]map[string]any, 60)
	for i := 0; i < 60; i++ {
		item := map[string]any{
			"name":        fmt.Sprintf("pod-%03d", i),
			"namespace":   "prod-billing",
			"status":      "Running",
			"http_status": 200,
			"ok":          true,
			"restarts":    0,
			"image":       "ghcr.io/acme/billing-worker:v2.4.1-sha256-abcdef1234567890",
		}
		if i == 23 {
			item["status"] = "CrashLoopBackOff"
			item["reason"] = "OOMKilled_exit_137"
			item["restarts"] = 14
		}
		if i == 37 {
			item["ok"] = false
			item["http_status"] = 503
			item["error"] = "upstream_connection_refused"
		}
		if i == 45 {
			item["status"] = "ImagePullBackOff"
		}
		arr[i] = item
	}
	rawJSON, _ := json.MarshalIndent(arr, "", "  ")
	jsonOut, jOrig, jComp, jChanged := distillToolResultDeterministic(string(rawJSON), "o200k_base", "epoch")
	if !jChanged || jComp >= jOrig {
		t.Fatalf("expected 60-item JSON array distillation to save tokens: changed=%v %d->%d", jChanged, jOrig, jComp)
	}
	for _, want := range []string{
		"pod-000", "pod-001", "pod-023", "CrashLoopBackOff", "OOMKilled_exit_137",
		"pod-037", "upstream_connection_refused", "pod-045", "ImagePullBackOff", "pod-059",
		"_babel_omitted_items",
	} {
		if !strings.Contains(jsonOut, want) {
			t.Fatalf("60-item JSON array distillation missing %q:\n%s", want, jsonOut)
		}
	}
	if jOut2, _, _, ch2 := distillToolResultDeterministic(jsonOut, "o200k_base", "epoch"); ch2 || jOut2 != jsonOut {
		t.Fatalf("60-item JSON array distillation not idempotent: ch2=%v\nout2:\n%s", ch2, jOut2)
	}

	// 2) kubectl get pods (55 rows with middle CrashLoopBackOff / ImagePullBackOff)
	var k8s strings.Builder
	k8s.WriteString("NAME                                READY   STATUS             RESTARTS      AGE\n")
	for i := 0; i < 55; i++ {
		ready, status, restarts := "1/1", "Running", "0"
		if i == 28 {
			ready, status, restarts = "0/1", "CrashLoopBackOff", "19 (1m ago)"
		} else if i == 41 {
			ready, status, restarts = "0/1", "ImagePullBackOff", "3"
		}
		fmt.Fprintf(&k8s, "billing-worker-%03d-7d8f9c6b4-xyz   %s     %-16s   %-11s   4d\n", i, ready, status, restarts)
	}
	kOut, kOrig, kComp, kChanged := distillToolResultDeterministic(k8s.String(), "o200k_base", "epoch")
	if !kChanged || kComp >= kOrig {
		t.Fatalf("expected kubectl distillation to save tokens: changed=%v %d->%d", kChanged, kOrig, kComp)
	}
	for _, want := range []string{
		"NAME", "billing-worker-000", "billing-worker-028", "CrashLoopBackOff",
		"billing-worker-041", "ImagePullBackOff", "billing-worker-054", "folded ",
	} {
		if !strings.Contains(kOut, want) {
			t.Fatalf("kubectl distillation missing %q:\n%s", want, kOut)
		}
	}
	if kOut2, _, _, ch2 := distillToolResultDeterministic(kOut, "o200k_base", "epoch"); ch2 || kOut2 != kOut {
		t.Fatalf("kubectl distillation not idempotent: ch2=%v", ch2)
	}

	// 3) docker ps -a (40 rows with middle Exited (137) + OOMKilled)
	var dps strings.Builder
	dps.WriteString("CONTAINER ID   IMAGE                        COMMAND                  CREATED        STATUS                    PORTS                    NAMES\n")
	for i := 0; i < 40; i++ {
		status := "Up 2 days (healthy)"
		ports := "0.0.0.0:8080->8080/tcp"
		if i == 19 {
			status = "Exited (137) 4 minutes ago"
			ports = ""
		}
		fmt.Fprintf(&dps, "a1b2c3d4e%03d   ghcr.io/acme/svc:v1.2.%02d     \"/app/server --run\"      2 days ago     %-23s   %-22s   acme-svc-%02d\n", i, i, status, ports, i)
	}
	dOut, dOrig, dComp, dChanged := distillToolResultDeterministic(dps.String(), "o200k_base", "epoch")
	if !dChanged || dComp >= dOrig {
		t.Fatalf("expected docker ps distillation to save tokens: changed=%v %d->%d", dChanged, dOrig, dComp)
	}
	for _, want := range []string{"CONTAINER ID", "acme-svc-00", "acme-svc-19", "Exited (137)", "acme-svc-39"} {
		if !strings.Contains(dOut, want) {
			t.Fatalf("docker ps distillation missing %q:\n%s", want, dOut)
		}
	}
	if dOut2, _, _, ch2 := distillToolResultDeterministic(dOut, "o200k_base", "epoch"); ch2 || dOut2 != dOut {
		t.Fatalf("docker ps distillation not idempotent: ch2=%v", ch2)
	}

	// 4) psql aligned table (55 rows with middle failed/error row + footer)
	var psql strings.Builder
	psql.WriteString(" id |         email          |   status   |          created_at\n")
	psql.WriteString("----+------------------------+------------+-------------------------------\n")
	for i := 1; i <= 55; i++ {
		st := "active"
		if i == 27 {
			st = "error"
		}
		fmt.Fprintf(&psql, " %2d | user%03d@example.com    | %-10s | 2026-12-01 10:00:%02d+00\n", i, i, st, i%60)
	}
	psql.WriteString("(55 rows)\n")
	pOut, pOrig, pComp, pChanged := distillToolResultDeterministic(psql.String(), "o200k_base", "epoch")
	if !pChanged || pComp >= pOrig {
		t.Fatalf("expected psql distillation to save tokens: changed=%v %d->%d", pChanged, pOrig, pComp)
	}
	for _, want := range []string{"id |", "----+---", "user001@example.com", "user027@example.com", "error", "user055@example.com", "(55 rows)"} {
		if !strings.Contains(pOut, want) {
			t.Fatalf("psql distillation missing %q:\n%s", want, pOut)
		}
	}
	if pOut2, _, _, ch2 := distillToolResultDeterministic(pOut, "o200k_base", "epoch"); ch2 || pOut2 != pOut {
		t.Fatalf("psql distillation not idempotent: ch2=%v", pOut2)
	}

	// 5) Tab-indented tree listing preserves deeper children correctly (consistency between treeIndentCols and isTreeLineAtDepthOrMore).
	var tabTree strings.Builder
	tabTree.WriteString("root/\n")
	tabTree.WriteString("\t├── parent_dir\n")
	tabTree.WriteString("\t\t├── child_keep_a.go\n")
	tabTree.WriteString("\t\t└── child_keep_b.go\n")
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&tabTree, "\t├── leaf_file_%02d_with_long_name_for_distill.go\n", i)
	}
	tabOut := distillDirListingLines(strings.Split(tabTree.String(), "\n"), len(tabTree.String()))
	if !strings.Contains(tabOut, "\t├── parent_dir") || !strings.Contains(tabOut, "\t\t├── child_keep_a.go") || !strings.Contains(tabOut, "\t... [folded 6 tree entries") {
		t.Fatalf("unexpected tab-indented tree distillation:\n%s", tabOut)
	}
}

func TestDistillPackageManagersAndCargoBuildLogs(t *testing.T) {
	// 1) pip install (alternating Collecting + Downloading + error/warning/summary)
	var pip strings.Builder
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&pip, "Collecting package-alpha-%02d==1.%d.0\n", i, i)
		fmt.Fprintf(&pip, "  Downloading package_alpha_%02d-1.%d.0-py3-none-any.whl (124 kB)\n", i, i)
	}
	pip.WriteString("WARNING: Running pip as the 'root' user can result in broken permissions.\n")
	pip.WriteString("Successfully installed package-alpha-00-1.0.0 package-alpha-23-1.23.0\n")

	pipOut, pipOrig, pipComp, pipChanged := distillToolResultDeterministic(pip.String(), "o200k_base", "epoch")
	if !pipChanged || pipComp >= pipOrig {
		t.Fatalf("expected pip log distillation to save tokens: changed=%v %d->%d", pipChanged, pipOrig, pipComp)
	}
	for _, want := range []string{"Collecting package-alpha-00", "WARNING: Running pip", "Successfully installed", "pip install steps"} {
		if !strings.Contains(pipOut, want) {
			t.Fatalf("pip distillation missing %q:\n%s", want, pipOut)
		}
	}
	if pipOut2, _, _, ch2 := distillToolResultDeterministic(pipOut, "o200k_base", "epoch"); ch2 || pipOut2 != pipOut {
		t.Fatalf("pip distillation not idempotent: ch2=%v", ch2)
	}

	// 2) cargo build (Compiling thiserror + crates + warning/error + Finished)
	var cargo strings.Builder
	cargo.WriteString("   Compiling thiserror v1.0.69\n")
	for i := 0; i < 55; i++ {
		fmt.Fprintf(&cargo, "   Compiling dep-crate-component-%02d v0.%d.2 (https://github.com/acme/crates#abcd1234)\n", i, i)
	}
	cargo.WriteString("warning: unused variable: `token`\n  --> src/main.rs:14:9\n")
	cargo.WriteString("error[E0308]: mismatched types\n  --> src/main.rs:28:5\n")
	cargo.WriteString("    Finished `dev` profile [unoptimized + debuginfo] target(s) in 12.40s\n")

	cargoOut, cOrig, cComp, cChanged := distillToolResultDeterministic(cargo.String(), "o200k_base", "epoch")
	if !cChanged || cComp >= cOrig {
		t.Fatalf("expected cargo build distillation to save tokens: changed=%v %d->%d", cChanged, cOrig, cComp)
	}
	for _, want := range []string{"Compiling thiserror", "warning: unused variable", "error[E0308]: mismatched types", "Finished `dev` profile", "cargo build steps"} {
		if !strings.Contains(cargoOut, want) {
			t.Fatalf("cargo distillation missing %q:\n%s", want, cargoOut)
		}
	}
	if cargoOut2, _, _, ch2 := distillToolResultDeterministic(cargoOut, "o200k_base", "epoch"); ch2 || cargoOut2 != cargoOut {
		t.Fatalf("cargo distillation not idempotent: ch2=%v", ch2)
	}

	// 3) npm ci (npm http fetch + npm warn + npm ERR! + summary)
	var npm strings.Builder
	for i := 0; i < 26; i++ {
		fmt.Fprintf(&npm, "npm http fetch GET 200 https://registry.npmjs.org/@acme/pkg-%02d/-/pkg-%02d-1.0.0.tgz 42ms\n", i, i)
	}
	npm.WriteString("npm warn deprecated inflight@1.0.6: This module is not supported\n")
	npm.WriteString("npm ERR! code ERESOLVE\n")
	npm.WriteString("added 260 packages in 6s\n")

	npmOut, nOrig, nComp, nChanged := distillToolResultDeterministic(npm.String(), "o200k_base", "epoch")
	if !nChanged || nComp >= nOrig {
		t.Fatalf("expected npm ci distillation to save tokens: changed=%v %d->%d", nChanged, nOrig, nComp)
	}
	for _, want := range []string{"npm warn deprecated", "npm ERR! code ERESOLVE", "added 260 packages in 6s", "npm install steps"} {
		if !strings.Contains(npmOut, want) {
			t.Fatalf("npm distillation missing %q:\n%s", want, npmOut)
		}
	}
	if npmOut2, _, _, ch2 := distillToolResultDeterministic(npmOut, "o200k_base", "epoch"); ch2 || npmOut2 != npmOut {
		t.Fatalf("npm distillation not idempotent: ch2=%v", ch2)
	}

	// 4) pnpm install (Progress/Downloading + ERR_PNPM_ + Done summary)
	var pnpm strings.Builder
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&pnpm, "Progress: resolved %d, reused %d, downloaded %d, added 0\n", 100+i*10, 90+i*9, i)
		fmt.Fprintf(&pnpm, "Downloading @acme/worker-%02d@1.2.0: 120 kB/120 kB, done\n", i)
	}
	pnpm.WriteString("ERR_PNPM_PEER_DEP_ISSUES  Unmet peer dependencies\n")
	pnpm.WriteString("Done in 4.2s\n")

	pnpmOut, pnOrig, pnComp, pnChanged := distillToolResultDeterministic(pnpm.String(), "o200k_base", "epoch")
	if !pnChanged || pnComp >= pnOrig {
		t.Fatalf("expected pnpm distillation to save tokens: changed=%v %d->%d", pnChanged, pnOrig, pnComp)
	}
	for _, want := range []string{"ERR_PNPM_PEER_DEP_ISSUES", "Done in 4.2s", "pnpm install steps"} {
		if !strings.Contains(pnpmOut, want) {
			t.Fatalf("pnpm distillation missing %q:\n%s", want, pnpmOut)
		}
	}
	if pnpmOut2, _, _, ch2 := distillToolResultDeterministic(pnpmOut, "o200k_base", "epoch"); ch2 || pnpmOut2 != pnpmOut {
		t.Fatalf("pnpm distillation not idempotent: ch2=%v", ch2)
	}
}

func TestDistillGrepSearchOutputsAndRejectsReadFile(t *testing.T) {
	// 1) Flat grep/rg output with flooded generated file, ultra-long minified line, and small relevant files.
	var flat strings.Builder
	flat.WriteString("src/auth/middleware.ts:14:export function verifySession(token: string) {\n")
	flat.WriteString("src/auth/middleware.ts:29:  return verifySession(header.slice(7));\n")
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&flat, "src/generated/api_client.ts:%d:  const res%02d = verifySession(req.headers.authorization);\n", 100+i*6, i)
	}
	flat.WriteString("dist/bundle.min.js:1:var a=verifySession(x);" + strings.Repeat("func(a,b);", 45) + "\n")
	flat.WriteString("src/proxy/router.go:88:func dispatchAuth(ctx context.Context) error {\n")
	flat.WriteString("src/proxy/router.go:92:  return verifySession(ctx)\n")

	flatRaw := flat.String()
	if !looksLikeGrepOutput(flatRaw) {
		t.Fatalf("expected flat rg/grep output to be detected by looksLikeGrepOutput")
	}
	flatOut, origTok, compTok, changed := distillToolResultDeterministic(flatRaw, "o200k_base", "epoch")
	if !changed || compTok >= origTok {
		t.Fatalf("expected flat grep distillation to save tokens: changed=%v %d->%d", changed, origTok, compTok)
	}
	for _, want := range []string{
		"src/auth/middleware.ts:14:",
		"src/auth/middleware.ts:29:",
		"src/generated/api_client.ts:100:",
		"folded 27 more matches in src/generated/api_client.ts at lines",
		"32 total",
		"dist/bundle.min.js:1:var a=verifySession(x);",
		"[truncated ",
		"src/proxy/router.go:88:",
		"src/proxy/router.go:92:",
	} {
		if !strings.Contains(flatOut, want) {
			t.Fatalf("flat grep distillation missing %q:\n%s", want, flatOut)
		}
	}
	if flatOut2, _, _, ch2 := distillToolResultDeterministic(flatOut, "o200k_base", "epoch"); ch2 || flatOut2 != flatOut {
		t.Fatalf("flat grep distillation not idempotent: ch2=%v", ch2)
	}

	// 2) Grouped rg --heading output across multiple files.
	var heading strings.Builder
	heading.WriteString("pkg/auth/session.go\n")
	heading.WriteString("12:func CheckAuth(tok string) bool {\n")
	heading.WriteString("44:    return CheckAuth(raw)\n\n")
	heading.WriteString("pkg/generated/routes_gen.go\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&heading, "%d:    if !CheckAuth(req%02d.Token) { return ErrUnauthorized }\n", 200+i*11, i)
	}
	heading.WriteString("\npkg/proxy/handler.go\n")
	heading.WriteString("77:    if ok := CheckAuth(hdr); !ok {\n")

	headingRaw := heading.String()
	if !looksLikeGrepOutput(headingRaw) {
		t.Fatalf("expected grouped rg --heading output to be detected")
	}
	hOut, hOrig, hComp, hChanged := distillToolResultDeterministic(headingRaw, "o200k_base", "epoch")
	if !hChanged || hComp >= hOrig {
		t.Fatalf("expected grouped rg distillation to save tokens: changed=%v %d->%d", hChanged, hOrig, hComp)
	}
	for _, want := range []string{
		"pkg/auth/session.go",
		"pkg/generated/routes_gen.go",
		"folded 35 more matches in pkg/generated/routes_gen.go at lines",
		"40 total",
		"pkg/proxy/handler.go",
		"77:    if ok := CheckAuth(hdr); !ok {",
	} {
		if !strings.Contains(hOut, want) {
			t.Fatalf("grouped rg distillation missing %q:\n%s", want, hOut)
		}
	}
	if hOut2, _, _, ch2 := distillToolResultDeterministic(hOut, "o200k_base", "epoch"); ch2 || hOut2 != hOut {
		t.Fatalf("grouped rg distillation not idempotent: ch2=%v", ch2)
	}

	// 3) Numbered source file (read_file) must NEVER trigger looksLikeGrepOutput, and short grep stays unchanged.
	var srcFile strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&srcFile, "%d: func helper%02d() int { return %d }\n", i, i, i)
	}
	if looksLikeGrepOutput(srcFile.String()) {
		t.Fatalf("looksLikeGrepOutput falsely matched sequential read_file numbered lines")
	}
	shortGrep := "a/b.go:1:foo\na/b.go:2:bar\n"
	if out, _, _, ch := distillToolResultDeterministic(shortGrep, "o200k_base", "epoch"); ch || out != shortGrep {
		t.Fatalf("expected short grep output to remain unchanged")
	}
}

func TestDistillRustCompilerBlocksESLintAndTscColonDiags(t *testing.T) {
	// 1) Rust / cargo check multi-line diagnostic blocks (repeated E0308 + unique E0599 + warning).
	var rust strings.Builder
	rust.WriteString("   Compiling acme-proxy v0.4.0 (/workspace)\n")
	for i := 0; i < 12; i++ {
		file := fmt.Sprintf("src/routes/handler_%02d.rs", i/3)
		lineNo := 40 + (i%3)*12
		fmt.Fprintf(&rust, "error[E0308]: mismatched types\n")
		fmt.Fprintf(&rust, "  --> %s:%d:12\n", file, lineNo)
		rust.WriteString("   |\n")
		fmt.Fprintf(&rust, "%d |     return claims.subject;\n", lineNo)
		rust.WriteString("   |            ^^^^^^^^^^^^^^ expected `String`, found `&str`\n")
		rust.WriteString("   |\n")
		rust.WriteString("help: try using a conversion method: `.to_string()`\n")
	}
	rust.WriteString("error[E0599]: no method named `verify_sig` found for struct `Claims` in the current scope\n")
	rust.WriteString("  --> src/auth/token.rs:91:19\n")
	rust.WriteString("   |\n")
	rust.WriteString("91 |     claims.verify_sig()\n")
	rust.WriteString("   |            ^^^^^^^^^^ method not found in `Claims`\n")
	rust.WriteString("warning: unused variable: `legacy_hdr`\n")
	rust.WriteString("  --> src/auth/token.rs:18:9\n")
	rust.WriteString("   |\n")
	rust.WriteString("18 |     let legacy_hdr = req.header();\n")
	rust.WriteString("   |         ^^^^^^^^^^ help: if this is intentional, prefix it with an underscore: `_legacy_hdr`\n")
	rust.WriteString("error: could not compile `acme-proxy` (bin \"acme-proxy\") due to 13 previous errors; 1 warning emitted\n")

	rustRaw := rust.String()
	if looksLikeCodeToolOutput(rustRaw) {
		t.Fatalf("looksLikeCodeToolOutput must reject Rust compiler diagnostic output")
	}
	rustOut, rOrig, rComp, rChanged := distillToolResultDeterministic(rustRaw, "o200k_base", "epoch")
	if !rChanged || rComp >= rOrig {
		t.Fatalf("expected Rust compiler diagnostic distillation to save tokens: changed=%v %d->%d", rChanged, rOrig, rComp)
	}
	for _, want := range []string{
		"error[E0308]: mismatched types",
		"src/routes/handler_00.rs:40:12",
		"src/routes/handler_01.rs:40:12",
		"src/routes/handler_02.rs:40:12",
		"src/routes/handler_03.rs:64:12",
		"+11 more error[E0308]",
		"12 total",
		"error[E0599]: no method named `verify_sig`",
		"src/auth/token.rs:91:19",
		"warning: unused variable: `legacy_hdr`",
		"src/auth/token.rs:18:9",
	} {
		if !strings.Contains(rustOut, want) {
			t.Fatalf("Rust diagnostic distillation missing %q:\n%s", want, rustOut)
		}
	}
	if rustOut2, _, _, ch2 := distillToolResultDeterministic(rustOut, "o200k_base", "epoch"); ch2 || rustOut2 != rustOut {
		t.Fatalf("Rust diagnostic distillation not idempotent: ch2=%v", ch2)
	}

	// 2) ESLint stylish output + tsc default colon format (`file.ts:line:col - error TS2339:`).
	var lint strings.Builder
	lint.WriteString("/workspace/src/auth/middleware.ts\n")
	for i := 0; i < 18; i++ {
		fmt.Fprintf(&lint, "  %d:5   error    Unexpected any. Specify a different type  @typescript-eslint/no-explicit-any\n", 10+i*4)
	}
	lint.WriteString("  99:9   warning  'debugFlag' is assigned a value but never used  @typescript-eslint/no-unused-vars\n\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&lint, "src/proxy/stream.ts:%d:11 - error TS2339: Property 'traceId' does not exist on type 'EventFrame'.\n", 20+i*3)
	}
	lint.WriteString("✖ 35 problems (34 errors, 1 warning)\n")

	lintOut, lOrig, lComp, lChanged := distillToolResultDeterministic(lint.String(), "o200k_base", "epoch")
	if !lChanged || lComp >= lOrig {
		t.Fatalf("expected ESLint+tsc distillation to save tokens: changed=%v %d->%d", lChanged, lOrig, lComp)
	}
	for _, want := range []string{
		"/workspace/src/auth/middleware.ts",
		"+17 more @typescript-eslint/no-explicit-any in /workspace/src/auth/middleware.ts",
		"18 total",
		"99:9   warning  'debugFlag' is assigned a value but never used  @typescript-eslint/no-unused-vars",
		"+15 more TS2339 in src/proxy/stream.ts",
		"16 total",
		"✖ 35 problems (34 errors, 1 warning)",
	} {
		if !strings.Contains(lintOut, want) {
			t.Fatalf("ESLint+tsc distillation missing %q:\n%s", want, lintOut)
		}
	}
	if lintOut2, _, _, ch2 := distillToolResultDeterministic(lintOut, "o200k_base", "epoch"); ch2 || lintOut2 != lintOut {
		t.Fatalf("ESLint+tsc distillation not idempotent: ch2=%v", ch2)
	}
}

func TestDistillMultiPkgGoTestAndVitestJestSummaries(t *testing.T) {
	// 1) Multi-package `go test ./...` (non-verbose ? [no test files] + ok + panic/FAIL).
	var goMulti strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&goMulti, "?   \tgithub.com/acme/svc/internal/types_%02d\t[no test files]\n", i)
	}
	for i := 0; i < 24; i++ {
		if i%3 == 0 {
			fmt.Fprintf(&goMulti, "ok  \tgithub.com/acme/svc/pkg/mod_%02d\t(cached)\n", i)
		} else {
			fmt.Fprintf(&goMulti, "ok  \tgithub.com/acme/svc/pkg/mod_%02d\t0.%03ds\n", i, 120+i*7)
		}
	}
	goMulti.WriteString("--- FAIL: TestTokenVerification (0.04s)\n")
	goMulti.WriteString("    verify_test.go:88: expected err=nil, got ErrInvalidSignature\n")
	goMulti.WriteString("panic: runtime error: invalid memory address or nil pointer dereference\n")
	goMulti.WriteString("goroutine 19 [running]:\n")
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&goMulti, "runtime.gopanic(0x104a00, 0x104b00)\n\t/usr/local/go/src/runtime/panic.go:%d +0x10\n", 700+i*4)
	}
	goMulti.WriteString("github.com/acme/svc/pkg/auth.Verify(0x140001a2000)\n\t/workspace/pkg/auth/verify.go:42 +0x90\n")
	goMulti.WriteString("FAIL\tgithub.com/acme/svc/pkg/auth\t0.318s\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&goMulti, "ok  \tgithub.com/acme/svc/pkg/worker_%02d\t0.145s\n", i)
	}
	goMulti.WriteString("FAIL\n")

	goRaw := goMulti.String()
	goOut, goOrig, goComp, goChanged := distillToolResultDeterministic(goRaw, "o200k_base", "epoch")
	if !goChanged || goComp >= goOrig {
		t.Fatalf("expected multi-package go test distillation to save tokens: changed=%v %d->%d", goChanged, goOrig, goComp)
	}
	for _, want := range []string{
		"[Babel ",
		"[Babel folded 38 go test packages (24 ok, 16 [no test files], 40 total)]",
		"--- FAIL: TestTokenVerification (0.04s)",
		"verify_test.go:88: expected err=nil, got ErrInvalidSignature",
		"panic: runtime error:",
		"runtime/stdlib frames",
		"github.com/acme/svc/pkg/auth.Verify",
		"FAIL\tgithub.com/acme/svc/pkg/auth\t0.318s",
		"FAIL",
	} {
		if !strings.Contains(goOut, want) {
			t.Fatalf("multi-pkg go test distillation missing %q:\n%s", want, goOut)
		}
	}
	if goOut2, _, _, ch2 := distillToolResultDeterministic(goOut, "o200k_base", "epoch"); ch2 || goOut2 != goOut {
		t.Fatalf("multi-pkg go test distillation not idempotent: ch2=%v", ch2)
	}

	// 2) Verbose `go test -v ./...` with multiple single-test passing packages + 1 failing package.
	var goVerbose strings.Builder
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&goVerbose, "=== RUN   TestPkgHandler_%02d\n--- PASS: TestPkgHandler_%02d (0.01s)\nPASS\nok  \tgithub.com/acme/svc/pkg/v_%02d\t0.105s\n", i, i, i)
	}
	goVerbose.WriteString("=== RUN   TestBrokenCase\n    broken_test.go:19: assertion failed\n--- FAIL: TestBrokenCase (0.02s)\nFAIL\nFAIL\tgithub.com/acme/svc/pkg/broken\t0.122s\n")
	gvOut, gvOrig, gvComp, gvChanged := distillToolResultDeterministic(goVerbose.String(), "o200k_base", "epoch")
	if !gvChanged || gvComp >= gvOrig {
		t.Fatalf("expected verbose multi-pkg go test distillation to save tokens: changed=%v %d->%d", gvChanged, gvOrig, gvComp)
	}
	for _, want := range []string{
		"TestBrokenCase",
		"broken_test.go:19: assertion failed",
		"--- FAIL: TestBrokenCase",
		"FAIL\tgithub.com/acme/svc/pkg/broken\t0.122s",
		"passing go test packages",
	} {
		if !strings.Contains(gvOut, want) {
			t.Fatalf("verbose multi-pkg go test distillation missing %q:\n%s", want, gvOut)
		}
	}
	if gvOut2, _, _, ch2 := distillToolResultDeterministic(gvOut, "o200k_base", "epoch"); ch2 || gvOut2 != gvOut {
		t.Fatalf("verbose multi-pkg go test distillation not idempotent: ch2=%v", ch2)
	}

	// 3) Vitest file summary matrix + failing test + summary totals.
	var vitest strings.Builder
	vitest.WriteString(" RUN  v2.1.4 /workspace\n\n")
	for i := 0; i < 34; i++ {
		fmt.Fprintf(&vitest, " ✓ src/services/module_%02d/handler.test.ts (12 tests) %dms\n", i, 15+i)
	}
	vitest.WriteString(" ❯ src/auth/jwt.test.ts (5 tests | 1 failed) 88ms\n")
	vitest.WriteString("   × rejects expired JWT with clock skew 12ms\n")
	vitest.WriteString("     → AssertionError: expected 200 to be 401\n\n")
	vitest.WriteString(" Test Files  1 failed | 34 passed (35)\n")
	vitest.WriteString("      Tests  1 failed | 412 passed (413)\n")

	vtOut, vtOrig, vtComp, vtChanged := distillToolResultDeterministic(vitest.String(), "o200k_base", "epoch")
	if !vtChanged || vtComp >= vtOrig {
		t.Fatalf("expected vitest distillation to save tokens: changed=%v %d->%d", vtChanged, vtOrig, vtComp)
	}
	for _, want := range []string{
		"RUN  v2.1.4 /workspace",
		"[Babel folded 32 passing test files (408 tests, 34 files total)]",
		"❯ src/auth/jwt.test.ts (5 tests | 1 failed) 88ms",
		"× rejects expired JWT with clock skew 12ms",
		"AssertionError: expected 200 to be 401",
		"Test Files  1 failed | 34 passed (35)",
		"Tests  1 failed | 412 passed (413)",
	} {
		if !strings.Contains(vtOut, want) {
			t.Fatalf("vitest distillation missing %q:\n%s", want, vtOut)
		}
	}
	if vtOut2, _, _, ch2 := distillToolResultDeterministic(vtOut, "o200k_base", "epoch"); ch2 || vtOut2 != vtOut {
		t.Fatalf("vitest distillation not idempotent: ch2=%v", ch2)
	}

	// 4) Jest RUNS/PASS matrix + FAIL suite + totals.
	var jest strings.Builder
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&jest, "RUNS src/components/widget_%02d.test.tsx\n", i)
		fmt.Fprintf(&jest, "PASS src/components/widget_%02d.test.tsx (1.%02d s)\n", i, 10+i)
	}
	jest.WriteString("RUNS src/proxy/sse_client.test.ts\n")
	jest.WriteString("FAIL src/proxy/sse_client.test.ts\n")
	jest.WriteString("  ● SSE client › reconnects on 503\n")
	jest.WriteString("    expect(retries).toBe(3)\n")
	jest.WriteString("Test Suites: 1 failed, 24 passed, 25 total\n")
	jest.WriteString("Tests:       1 failed, 168 passed, 169 total\n")

	jOut, jOrig, jComp, jChanged := distillToolResultDeterministic(jest.String(), "o200k_base", "epoch")
	if !jChanged || jComp >= jOrig {
		t.Fatalf("expected jest RUNS/PASS distillation to save tokens: changed=%v %d->%d", jChanged, jOrig, jComp)
	}
	for _, want := range []string{
		"[Babel folded 22 passing jest suites (24 total)]",
		"RUNS src/proxy/sse_client.test.ts",
		"FAIL src/proxy/sse_client.test.ts",
		"● SSE client › reconnects on 503",
		"Test Suites: 1 failed, 24 passed, 25 total",
		"Tests:       1 failed, 168 passed, 169 total",
	} {
		if !strings.Contains(jOut, want) {
			t.Fatalf("jest distillation missing %q:\n%s", want, jOut)
		}
	}
	if jOut2, _, _, ch2 := distillToolResultDeterministic(jOut, "o200k_base", "epoch"); ch2 || jOut2 != jOut {
		t.Fatalf("jest distillation not idempotent: ch2=%v", ch2)
	}

	// 5) Short negative test: < 2000 runes must stay untouched.
	shortGo := "ok  \tgithub.com/acme/a\t0.01s\nok  \tgithub.com/acme/b\t0.02s\n"
	if out, _, _, ch := distillToolResultDeterministic(shortGo, "o200k_base", "epoch"); ch || out != shortGo {
		t.Fatalf("expected short go test output to stay unchanged")
	}
}

func TestDistillBuildKitTerraformAndPulumiSteps(t *testing.T) {
	// 1) Docker BuildKit with interleaved steps, CACHED steps, failing step, and final image export.
	var bk strings.Builder
	bk.WriteString("#1 [internal] load build definition from Dockerfile\n")
	bk.WriteString("#2 [internal] load .dockerignore\n")
	bk.WriteString("#1 transferring dockerfile: 1.42kB done\n")
	bk.WriteString("#2 transferring context: 256B done\n")
	bk.WriteString("#1 DONE 0.0s\n")
	bk.WriteString("#2 DONE 0.0s\n")
	for s := 3; s <= 18; s++ {
		fmt.Fprintf(&bk, "#%d [builder %d/16] COPY pkg/service_module_%02d ./pkg/service_module_%02d\n", s, s-2, s, s)
		fmt.Fprintf(&bk, "#%d CACHED\n", s)
	}
	bk.WriteString("#19 [builder 16/16] RUN go build -o /out/server ./cmd/server\n")
	bk.WriteString("#19 0.421 cmd/server/main.go:27:9: undefined: startProxy\n")
	bk.WriteString("#19 ERROR: process \"/bin/sh -c go build -o /out/server ./cmd/server\" did not complete successfully: exit code: 1\n")
	bk.WriteString("------\n > [builder 16/16] RUN go build -o /out/server ./cmd/server:\n0.421 cmd/server/main.go:27:9: undefined: startProxy\n------\n")
	bk.WriteString("#20 exporting to image\n")
	bk.WriteString("#20 exporting layers 0.8s done\n")
	bk.WriteString("#20 writing image sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 done\n")
	bk.WriteString("#20 naming to docker.io/acme/babel-proxy:v2.4.0 done\n")
	bk.WriteString("ERROR: failed to solve: exit code: 1\n")

	bkOut, bkOrig, bkComp, bkChanged := distillToolResultDeterministic(bk.String(), "o200k_base", "epoch")
	if !bkChanged || bkComp >= bkOrig {
		t.Fatalf("expected BuildKit distillation to save tokens: changed=%v %d->%d", bkChanged, bkOrig, bkComp)
	}
	for _, want := range []string{
		"[Babel ",
		"BuildKit step lines",
		"16 cached",
		"#19 0.421 cmd/server/main.go:27:9: undefined: startProxy",
		"#19 ERROR:",
		"#20 writing image sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 done",
		"#20 naming to docker.io/acme/babel-proxy:v2.4.0 done",
		"ERROR: failed to solve: exit code: 1",
	} {
		if !strings.Contains(bkOut, want) {
			t.Fatalf("BuildKit distillation missing %q:\n%s", want, bkOut)
		}
	}
	if bkOut2, _, _, ch2 := distillToolResultDeterministic(bkOut, "o200k_base", "epoch"); ch2 || bkOut2 != bkOut {
		t.Fatalf("BuildKit distillation not idempotent: ch2=%v", ch2)
	}

	// 2) Terraform Refreshing state / Read complete flood + changed resource (+/-/ ~) + Error + Plan summary.
	var tf strings.Builder
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&tf, "module.network.aws_subnet.private[%d]: Refreshing state... [id=subnet-0a1b2c3d4e5f%04d]\n", i, i)
	}
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&tf, "data.aws_iam_policy_document.worker_%02d: Reading...\n", i)
		fmt.Fprintf(&tf, "data.aws_iam_policy_document.worker_%02d: Read complete after 1s [id=pol-%04d]\n", i, i)
	}
	tf.WriteString("Warning: Deprecated attribute referenced in module.legacy\n")
	tf.WriteString("Terraform will perform the following actions:\n\n")
	tf.WriteString("  # aws_instance.api will be updated in-place\n")
	tf.WriteString("  ~ resource \"aws_instance\" \"api\" {\n")
	tf.WriteString("      ~ instance_type = \"t3.small\" -> \"t3.medium\"\n")
	tf.WriteString("      + ebs_optimized = true\n")
	tf.WriteString("      - monitoring    = true\n")
	tf.WriteString("    }\n\n")
	tf.WriteString("Plan: 0 to add, 1 to change, 0 to destroy.\n")

	tfOut, tfOrig, tfComp, tfChanged := distillToolResultDeterministic(tf.String(), "o200k_base", "epoch")
	if !tfChanged || tfComp >= tfOrig {
		t.Fatalf("expected Terraform distillation to save tokens: changed=%v %d->%d", tfChanged, tfOrig, tfComp)
	}
	for _, want := range []string{
		"Terraform refresh/read steps",
		"Warning: Deprecated attribute referenced in module.legacy",
		"~ resource \"aws_instance\" \"api\"",
		"~ instance_type = \"t3.small\" -> \"t3.medium\"",
		"+ ebs_optimized = true",
		"- monitoring    = true",
		"Plan: 0 to add, 1 to change, 0 to destroy.",
	} {
		if !strings.Contains(tfOut, want) {
			t.Fatalf("Terraform distillation missing %q:\n%s", want, tfOut)
		}
	}
	if tfOut2, _, _, ch2 := distillToolResultDeterministic(tfOut, "o200k_base", "epoch"); ch2 || tfOut2 != tfOut {
		t.Fatalf("Terraform distillation not idempotent: ch2=%v", ch2)
	}

	// 3) Pulumi unchanged resource flood + create/update + Resources summary.
	var pul strings.Builder
	pul.WriteString("Previewing update (prod):\n")
	pul.WriteString("     Type                              Name                       Plan\n")
	pul.WriteString(" +   pulumi:pulumi:Stack               infra-prod                 create\n")
	for i := 0; i < 36; i++ {
		fmt.Fprintf(&pul, "     aws:ec2:Subnet                    prod-private-subnet-%02d     unchanged\n", i)
	}
	pul.WriteString(" ~   aws:ecs:Service                   babel-proxy-svc            update\n")
	pul.WriteString("Resources:\n    + 1 to create\n    ~ 1 to update\n    36 unchanged\n")

	pOut, pOrig, pComp, pChanged := distillToolResultDeterministic(pul.String(), "o200k_base", "epoch")
	if !pChanged || pComp >= pOrig {
		t.Fatalf("expected Pulumi distillation to save tokens: changed=%v %d->%d", pChanged, pOrig, pComp)
	}
	for _, want := range []string{
		"unchanged Pulumi resources",
		"+   pulumi:pulumi:Stack",
		"~   aws:ecs:Service                   babel-proxy-svc            update",
		"36 unchanged",
	} {
		if !strings.Contains(pOut, want) {
			t.Fatalf("Pulumi distillation missing %q:\n%s", want, pOut)
		}
	}
	if pOut2, _, _, ch2 := distillToolResultDeterministic(pOut, "o200k_base", "epoch"); ch2 || pOut2 != pOut {
		t.Fatalf("Pulumi distillation not idempotent: ch2=%v", ch2)
	}

	// 4) Negative prose guard: normal comments/prose with #1 or Refreshing state must not falsely match.
	prose := strings.Repeat("Discussion note #1 says we should review Refreshing state semantics before deploy.\n", 30)
	if looksLikeBuildKitOrInfraPlan(prose) {
		t.Fatalf("looksLikeBuildKitOrInfraPlan falsely matched prose")
	}
}

func TestDistillOversizedBase64DataURIsAndSourceMaps(t *testing.T) {
	// 1) Few-line HTML tool output with oversized base64 PNG data URI (>= 1024 chars) preserves all surrounding HTML.
	b64Img := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 120) // 2880 chars
	htmlIn := "<section class=\"report\">\n" +
		"  <h2>Rendered Screenshot</h2>\n" +
		"  <img src=\"data:image/png;base64," + b64Img + "\" alt=\"dashboard-preview\" />\n" +
		"  <p>Status: 200 OK; latency=14ms</p>\n" +
		"</section>\n"

	hOut, hOrig, hComp, hChanged := distillToolResultDeterministic(htmlIn, "o200k_base", "epoch")
	if !hChanged || hComp >= hOrig {
		t.Fatalf("expected oversized base64 HTML distillation to save tokens: changed=%v %d->%d", hChanged, hOrig, hComp)
	}
	for _, want := range []string{
		"[Babel ",
		"<h2>Rendered Screenshot</h2>",
		"<img src=\"data:image/png;base64,[Babel omitted 2880 chars base64 data URI]\" alt=\"dashboard-preview\" />",
		"<p>Status: 200 OK; latency=14ms</p>",
	} {
		if !strings.Contains(hOut, want) {
			t.Fatalf("base64 HTML distillation missing %q:\n%s", want, hOut)
		}
	}
	if strings.Contains(hOut, b64Img[:64]) {
		t.Fatalf("expected raw base64 blob to be omitted:\n%s", hOut)
	}
	if hOut2, _, _, ch2 := distillToolResultDeterministic(hOut, "o200k_base", "epoch"); ch2 || hOut2 != hOut {
		t.Fatalf("base64 HTML distillation not idempotent: ch2=%v", ch2)
	}

	// 2) Inline sourceMappingURL=data:application/json;charset=utf-8;base64,... inside JS bundle output.
	b64Map := strings.Repeat("eyJ2ZXJzaW9uIjozLCJzb3VyY2VzIjpb", 90) // 2880 chars
	jsBundle := "export function verifyAuth(token) {\n" +
		"  if (!token) throw new Error('missing token');\n" +
		"  return token.startsWith('Bearer ');\n" +
		"}\n" +
		"//# sourceMappingURL=data:application/json;charset=utf-8;base64," + b64Map + "\n"

	jsOut, jsOrig, jsComp, jsChanged := distillToolResultDeterministic(jsBundle, "o200k_base", "epoch")
	if !jsChanged || jsComp >= jsOrig {
		t.Fatalf("expected sourceMappingURL base64 distillation to save tokens: changed=%v %d->%d", jsChanged, jsOrig, jsComp)
	}
	for _, want := range []string{
		"export function verifyAuth(token) {",
		"return token.startsWith('Bearer ');",
		"//# sourceMappingURL=data:application/json;charset=utf-8;base64,[Babel omitted 2880 chars base64 data URI]",
	} {
		if !strings.Contains(jsOut, want) {
			t.Fatalf("sourceMappingURL distillation missing %q:\n%s", want, jsOut)
		}
	}
	if jsOut2, _, _, ch2 := distillToolResultDeterministic(jsOut, "o200k_base", "epoch"); ch2 || jsOut2 != jsOut {
		t.Fatalf("sourceMappingURL distillation not idempotent: ch2=%v", ch2)
	}

	// 3) Multi-line code tool output (>= 35 lines) containing oversized base64 URI still folds the blob while keeping code anchors.
	var codeWithURI strings.Builder
	codeWithURI.WriteString("package assets\n\n")
	codeWithURI.WriteString("const LogoDataURI = \"data:image/svg+xml;base64," + strings.Repeat("PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciPg==", 60) + "\"\n\n")
	for i := 0; i < 36; i++ {
		fmt.Fprintf(&codeWithURI, "func Helper%02d(x int) int {\n\treturn x + %d\n}\n", i, i)
	}
	cOut, cOrig, cComp, cChanged := distillToolResultDeterministic(codeWithURI.String(), "o200k_base", "epoch")
	if !cChanged || cComp >= cOrig {
		t.Fatalf("expected code+base64 distillation to save tokens: changed=%v %d->%d", cChanged, cOrig, cComp)
	}
	if !strings.Contains(cOut, "base64 data URI]") || !strings.Contains(cOut, "const LogoDataURI = \"data:image/svg+xml;base64,[Babel omitted ") {
		t.Fatalf("expected LogoDataURI blob folded cleanly inside code output:\n%s", cOut)
	}
	if cOut2, _, _, ch2 := distillToolResultDeterministic(cOut, "o200k_base", "epoch"); ch2 || cOut2 != cOut {
		t.Fatalf("code+base64 distillation not idempotent: ch2=%v", ch2)
	}

	// 4) Negative tests: short base64 example (< 1024 chars) & normal prose with `data:` must NOT be folded as base64 URIs.
	shortExample := "const tinyPng = \"data:image/png;base64," + strings.Repeat("AAAA", 100) + "\";\n" +
		"// metadata:image/png;base64," + strings.Repeat("BBBB", 400) + "\n"
	if hasFoldableBase64DataURI(shortExample) {
		t.Fatalf("short <1024 data URI or non-data identifier must not trigger hasFoldableBase64DataURI")
	}
	if got, cnt, _ := foldOversizedBase64DataURIs(shortExample); cnt != 0 || got != shortExample {
		t.Fatalf("short <1024 data URI must remain untouched, got cnt=%d", cnt)
	}

	// 5) Git diff containing an added oversized base64 data URI line folds the blob cleanly.
	var diffWithB64 strings.Builder
	diffWithB64.WriteString("diff --git a/assets/icon.ts b/assets/icon.ts\n")
	diffWithB64.WriteString("index 1234567..89abcde 100644\n")
	diffWithB64.WriteString("--- a/assets/icon.ts\n")
	diffWithB64.WriteString("+++ b/assets/icon.ts\n")
	diffWithB64.WriteString("@@ -1,2 +1,3 @@\n")
	diffWithB64.WriteString(" export const name = 'icon';\n")
	diffWithB64.WriteString("+export const icon = \"data:image/png;base64," + b64Img + "\";\n")
	dOut, dOrig, dComp, dChanged := distillToolResultDeterministic(diffWithB64.String(), "o200k_base", "epoch")
	if !dChanged || dComp >= dOrig || !strings.Contains(dOut, "[Babel omitted 2880 chars base64 data URI]") {
		t.Fatalf("expected git diff with oversized base64 URI to fold blob cleanly: changed=%v %d->%d\n%s", dChanged, dOrig, dComp, dOut)
	}
}

func TestW54DistillNewToolsCodingAgentIdempotence(t *testing.T) {
	var cargoSB strings.Builder
	cargoSB.WriteString("   Doc-tests my_crate\n\nrunning 46 tests\n")
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&cargoSB, "test src/modules/handler_%02d.rs - process_request_%02d (line %d) ... ok\n", i, i, i*10)
	}
	cargoSB.WriteString("test src/lib.rs - broken_fn (line 60) ... FAILED\n")
	cargoSB.WriteString("test result: FAILED. 45 passed; 1 failed; 0 ignored\n")

	var gradleSB strings.Builder
	for i := 1; i <= 45; i++ {
		fmt.Fprintf(&gradleSB, "> Task :service-module-%02d:compileJava UP-TO-DATE\n", i)
	}
	gradleSB.WriteString("> Task :app:test FAILED\nFAILURE: Build failed with an exception.\nBUILD FAILED in 5s\n")

	var k8sSB strings.Builder
	k8sSB.WriteString("Name: pod-1\n")
	k8sSB.WriteString("Annotations: kubectl.kubernetes.io/last-applied-configuration: {\"apiVersion\":\"v1\",\"kind\":\"Pod\",\"metadata\":{\"name\":\"pod-1\",\"namespace\":\"default\",\"labels\":{\"app\":\"web\",\"tier\":\"backend\"}},\"spec\":{\"containers\":[{\"name\":\"web\",\"image\":\"nginx:1.25\"}]}}\n")
	k8sSB.WriteString("Containers:\n  app:\n    Image: nginx:1.25\n    State: Waiting\n    Restart Count: 2\nConditions:\n  Ready False\nEvents:\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&k8sSB, "  Normal   Pulled     %dm  kubelet            Successfully pulled image \"nginx:1.25\" on worker-node-%02d\n", i, i)
	}
	k8sSB.WriteString("  Warning  BackOff    1m  kubelet            Back-off restarting failed container\n")

	var httpSB strings.Builder
	httpSB.WriteString("> GET /repos/org/repo/issues HTTP/2\n> User-Agent: curl/8.4.0\n< HTTP/2 429 \n")
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&httpSB, "< x-github-meta-%02d: verbose-header-value-for-testing-compression-%02d-abcdef0123456789\n", i, i)
	}
	httpSB.WriteString("< x-ratelimit-limit: 5000\n< x-ratelimit-remaining: 0\n")
	httpSB.WriteString("< content-security-policy: default-src 'none'; img-src *; script-src 'none'; style-src 'none'; connect-src 'none'; frame-ancestors 'none'\n")
	httpSB.WriteString("< strict-transport-security: max-age=31536000; includeSubDomains; preload\n")
	httpSB.WriteString("< set-cookie: sess=xyz; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly; Secure; SameSite=Lax\n")
	httpSB.WriteString("< retry-after: 30\n< x-request-id: req-1\n<\n{\"error\":\"rate_limited\"}\n")

	var tscViteSB strings.Builder
	tscViteSB.WriteString("dist/index.html                0.45 kB │ gzip:  0.29 kB\n")
	for i := 1; i <= 35; i++ {
		fmt.Fprintf(&tscViteSB, "dist/assets/chunk-%02d-12345678.js     %d.34 kB │ gzip:  %d.56 kB\n", i, 10+i, 3+i)
	}
	tscViteSB.WriteString("src/index.ts(10,5): error TS2322: Type 'X' is not assignable to type 'Y'.\n")
	tscViteSB.WriteString("  Type 'X' is not assignable to type 'Y'.\n")
	tscViteSB.WriteString("    Types of property 'a' are incompatible.\n")
	tscViteSB.WriteString("      Type 'A1' is not assignable to type 'A2'.\n")
	tscViteSB.WriteString("        Type 'number' is not assignable to type 'boolean'.\n")

	samples := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "cargo_doctest",
			raw:  cargoSB.String(),
			want: []string{"folded 43 passing cargo tests (45 total)", "test src/lib.rs - broken_fn (line 60) ... FAILED"},
		},
		{
			name: "gradle",
			raw:  gradleSB.String(),
			want: []string{"Gradle up-to-date/cached tasks", "> Task :app:test FAILED", "FAILURE: Build failed"},
		},
		{
			name: "kubectl_describe",
			raw:  k8sSB.String(),
			want: []string{"Babel folded last-applied-configuration", "Babel folded 28 Normal events (30 total)", "Warning  BackOff", "Ready False", "Image: nginx:1.25"},
		},
		{
			name: "http_dump",
			raw:  httpSB.String(),
			want: []string{
				"verbose HTTP headers",
				"< x-ratelimit-remaining: 0",
				"< content-security-policy:",
				"< strict-transport-security:",
				"< set-cookie: sess=xyz; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly; Secure; SameSite=Lax",
				"< retry-after: 30",
				"< x-request-id: req-1",
				"{\"error\":\"rate_limited\"}",
			},
		},
		{
			name: "tsc_vite",
			raw:  tscViteSB.String(),
			want: []string{"bundler asset/route lines", "nested type-assignability lines", "error TS2322", "Type 'number' is not assignable to type 'boolean'."},
		},
	}

	for _, tc := range samples {
		t.Run(tc.name, func(t *testing.T) {
			out, orig, comp, changed := distillToolResultDeterministic(tc.raw, "o200k_base", "epoch")
			if !changed || comp >= orig {
				t.Fatalf("%s: expected reduction: changed=%v %d->%d", tc.name, changed, orig, comp)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Fatalf("%s: missing %q in:\n%s", tc.name, w, out)
				}
			}
			if out2, _, _, ch2 := distillToolResultDeterministic(out, "o200k_base", "epoch"); ch2 || out2 != out {
				t.Fatalf("%s: distill(distill(x)) not idempotent: ch2=%v", tc.name, ch2)
			}
		})
	}
}
