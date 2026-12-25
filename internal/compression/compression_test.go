package compression

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLocalCompressDeterministicAndProtection(t *testing.T) {
	t.Run("pure_json_minification", func(t *testing.T) {
		raw := "{\n  \"service\": \"billing\",\n  \"max_retries\": 3,\n  \"enabled\": true,\n  \"endpoints\": [\n    \"https://api.example.com/v1/charge\",\n    \"https://api.example.com/v1/refund\"\n  ]\n}\n"
		comp, origTok, compTok, changed := LocalCompressDeterministic(raw, nil, []string{"max_retries"})
		if !changed {
			t.Fatalf("expected pure JSON to be compacted")
		}
		if compTok >= origTok {
			t.Fatalf("expected token reduction: orig=%d comp=%d", origTok, compTok)
		}
		if !json.Valid([]byte(comp)) {
			t.Fatalf("compacted JSON is invalid: %s", comp)
		}
		if LocalCompressText(raw, nil) != comp {
			t.Fatalf("LocalCompressText diverged from LocalCompressDeterministic")
		}
	})

	t.Run("markdown_prose_preserves_code_frontmatter_comments_urls_and_invariants", func(t *testing.T) {
		raw := strings.Join([]string{
			"---",
			"title:   Payment Guard   ",
			"version: v2.1.0",
			"---",
			"",
			"---",
			"",
			"## Policy   ###",
			"",
			"",
			"Please note that   in order to   protect production, you MUST NOT exceed <= 120ms latency.",
			"<!-- DO NOT REMOVE: directive keep_exact_token=XYZ_999 -->",
			"Docs: https://docs.example.com/guard?mode=strict&retry=3",
			"",
			"| Key          | Value           |",
			"| ------------ | --------------- |",
			"| timeout_ms   | <= 120ms        |",
			"",
			"```json",
			"{",
			"  \"keep_pretty\":   true",
			"}",
			"```",
		}, "\n")

		comp, origTok, compTok, changed := LocalCompressDeterministic(raw, nil, []string{"XYZ_999"})
		if !changed || compTok >= origTok {
			t.Fatalf("expected lossless markdown compaction, changed=%v orig=%d comp=%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"version: v2.1.0",
			"MUST NOT",
			"<= 120ms",
			"<!-- DO NOT REMOVE: directive keep_exact_token=XYZ_999 -->",
			"https://docs.example.com/guard?mode=strict&retry=3",
			"\"keep_pretty\":   true",
			"|timeout_ms|<= 120ms|",
			"|---|---|",
		} {
			if !strings.Contains(comp, want) {
				t.Fatalf("compacted output missing protected content %q:\n%s", want, comp)
			}
		}
		if strings.Contains(comp, "Please note that") {
			t.Fatalf("expected unmasked boilerplate prefix to be trimmed:\n%s", comp)
		}
	})

	t.Run("custom_token_counter_and_invalid_utf8", func(t *testing.T) {
		raw := "Please note that   in order to   save tokens, collapse   multiple   spaces."
		byteCounter := func(s string) (int, error) { return len(s), nil }
		comp, origTok, compTok, changed := LocalCompressDeterministic(raw, byteCounter, nil)
		if !changed || origTok != len(raw) || compTok != len(comp) || compTok >= origTok {
			t.Fatalf("unexpected custom counter result: changed=%v orig=%d comp=%d", changed, origTok, compTok)
		}
		if _, err := CountTokensHeuristic(string([]byte{0xff, 0xfe})); err == nil {
			t.Fatalf("expected invalid UTF-8 error from CountTokensHeuristic")
		}
	})
}

func TestLocalCompressToolResultAndSchemaPruning(t *testing.T) {
	rawTool := "\x1b[32mRunning check\x1b[0m\n" +
		"Connecting...\rUploading...\rUploaded 14 files done\n" +
		"============================================================\n" +
		"WARN: retrying connection to replica-01 due to transient timeout\n" +
		"WARN: retrying connection to replica-01 due to transient timeout\n" +
		"WARN: retrying connection to replica-01 due to transient timeout\n" +
		"ERROR: checkout_failed code=ERR_409\n"

	comp, origTok, compTok, changed := LocalCompressToolResult(rawTool, nil, []string{"ERR_409"})
	if !changed || compTok >= origTok {
		t.Fatalf("expected tool result compaction, changed=%v orig=%d comp=%d", changed, origTok, compTok)
	}
	if strings.Contains(comp, "\x1b[") || strings.Contains(comp, "Connecting...") {
		t.Fatalf("expected ANSI and spinner CR frames to be cleaned:\n%s", comp)
	}
	if !strings.Contains(comp, "Uploaded 14 files done") || !strings.Contains(comp, "ERROR: checkout_failed code=ERR_409") || !strings.Contains(comp, "[... repeated 2 more times]") {
		t.Fatalf("expected final frame, error preserved, and repeated WARN folded:\n%s", comp)
	}

	schema := map[string]any{
		"type":        "object",
		"description": "",
		"deprecated":  false,
		"minLength":   0,
		"required":    []any{},
		"$defs":       map[string]any{},
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Please note that   in order to   search, pass `exact_id`.",
				"readOnly":    false,
			},
		},
	}
	if !HasPrunableJSONSchemaWithOptions(schema, true) {
		t.Fatalf("expected schema to report prunable boilerplate")
	}
	if !CompactJSONSchemaLosslessWithOptions(schema, true) {
		t.Fatalf("expected schema pruning to mutate")
	}
	if _, exists := schema["deprecated"]; exists {
		t.Fatalf("expected deprecated=false to be pruned")
	}
	props := schema["properties"].(map[string]any)
	qDesc := props["query"].(map[string]any)["description"].(string)
	if !strings.Contains(qDesc, "`exact_id`") || strings.Contains(qDesc, "Please note that") {
		t.Fatalf("unexpected compacted tool description: %q", qDesc)
	}
}

func TestDistillToolOutputAcrossToolTypes(t *testing.T) {
	t.Run("go_test_passing_log_folds_pass_and_keeps_fail", func(t *testing.T) {
		var sb strings.Builder
		for i := 1; i <= 20; i++ {
			fmt.Fprintf(&sb, "=== RUN   TestRoutineCheck_%02d\n--- PASS: TestRoutineCheck_%02d (0.00s)\n", i, i)
		}
		sb.WriteString("=== RUN   TestCriticalLockGuard\n")
		sb.WriteString("    ledger/lock.go:92: fencing token stale\n")
		sb.WriteString("--- FAIL: TestCriticalLockGuard (0.01s)\n")
		sb.WriteString("FAIL\tledger\t0.042s\n")
		raw := sb.String()

		out, origTok, compTok, changed, distilled := DistillToolOutput(raw, nil, nil)
		if !changed || !distilled || compTok >= origTok {
			t.Fatalf("expected distilled Go test log: changed=%v distilled=%v orig=%d comp=%d", changed, distilled, origTok, compTok)
		}
		for _, want := range []string{"TestCriticalLockGuard", "ledger/lock.go:92", "fencing token stale", "--- FAIL:"} {
			if !strings.Contains(out, want) {
				t.Fatalf("distilled Go test output dropped %q:\n%s", want, out)
			}
		}
		// Idempotent on second pass.
		if out2, _, _, ch2, dist2 := DistillToolOutput(out, nil, nil); dist2 || (ch2 && len(out2) >= len(out)) {
			t.Fatalf("expected idempotent distillation, ch2=%v dist2=%v", ch2, dist2)
		}
	})

	t.Run("git_diff_folds_context_and_keeps_changes", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("diff --git a/pkg/auth.go b/pkg/auth.go\n")
		sb.WriteString("index 1a2b3c4..5d6e7f8 100644\n")
		sb.WriteString("--- a/pkg/auth.go\n")
		sb.WriteString("+++ b/pkg/auth.go\n")
		sb.WriteString("@@ -10,16 +10,16 @@ func Verify(tok string) error {\n")
		for i := 0; i < 8; i++ {
			fmt.Fprintf(&sb, " \tctxLine%d := keepMe(%d)\n", i, i)
		}
		sb.WriteString("-\tif bypassAuth(tok) { return nil }\n")
		sb.WriteString("+\tif err := strictVerify(tok); err != nil { return err }\n")
		for i := 8; i < 16; i++ {
			fmt.Fprintf(&sb, " \tctxLine%d := keepMe(%d)\n", i, i)
		}
		raw := sb.String()

		out, origTok, compTok, changed, distilled := DistillToolOutput(raw, nil, nil)
		if !changed || !distilled || compTok >= origTok {
			t.Fatalf("expected distilled git diff: changed=%v distilled=%v orig=%d comp=%d", changed, distilled, origTok, compTok)
		}
		for _, want := range []string{
			"diff --git a/pkg/auth.go b/pkg/auth.go",
			"@@ -10,16 +10,16 @@",
			"-\tif bypassAuth(tok) { return nil }",
			"+\tif err := strictVerify(tok); err != nil { return err }",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("distilled git diff missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("json_telemetry_folds_healthy_and_keeps_error", func(t *testing.T) {
		entries := make([]map[string]any, 0, 18)
		for i := 1; i <= 16; i++ {
			entries = append(entries, map[string]any{
				"seq": i, "level": "INFO", "status": "ok", "worker": fmt.Sprintf("pod-%02d", i),
			})
		}
		entries = append(entries, map[string]any{
			"seq": 17, "level": "ERROR", "error_code": "ERR_QUORUM_901", "action": "ROLLBACK_NOW",
		})
		rawBytes, _ := json.MarshalIndent(map[string]any{"doc_id": "DOC-42", "entries": entries}, "", "  ")
		raw := string(rawBytes)

		out, origTok, compTok, changed, distilled := DistillToolOutput(raw, nil, nil)
		if !changed || !distilled || compTok >= origTok {
			t.Fatalf("expected distilled JSON telemetry: changed=%v distilled=%v orig=%d comp=%d", changed, distilled, origTok, compTok)
		}
		for _, want := range []string{"DOC-42", "ERR_QUORUM_901", "ROLLBACK_NOW", "_babel_omitted_items"} {
			if !strings.Contains(out, want) {
				t.Fatalf("distilled JSON missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("ls_dir_listing_factors_common_meta_and_preserves_audit_tail", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("total 128\n")
		sb.WriteString("drwxr-xr-x 2 dev staff 64 Jan 10 12:00 .\n")
		sb.WriteString("drwxr-xr-x 4 dev staff 128 Jan 10 12:00 ..\n")
		for i := 1; i <= 14; i++ {
			fmt.Fprintf(&sb, "-rw-r--r-- 1 dev staff %d Jan 10 12:00 handler_%03d.go\n", 1024+i*10, i)
		}
		sb.WriteString("[audit] ticket=INC-777 err=ERR_502\n")
		raw := sb.String()

		out, origTok, compTok, changed, distilled := DistillToolOutput(raw, nil, nil)
		if !changed || !distilled || compTok >= origTok {
			t.Fatalf("expected distilled ls listing: changed=%v distilled=%v orig=%d comp=%d", changed, distilled, origTok, compTok)
		}
		if !strings.Contains(out, "[audit] ticket=INC-777 err=ERR_502") || !strings.Contains(out, "handler_001.go") || !strings.Contains(out, "handler_014.go") {
			t.Fatalf("distilled ls listing dropped head/tail/audit:\n%s", out)
		}
	})

	t.Run("production_epoch_gate_respects_min_runes_and_mode", func(t *testing.T) {
		short := "short tool output"
		if out, origTok, compTok, changed := DistillToolResultDeterministic(short, "epoch", nil); changed || out != short || origTok != 0 || compTok != 0 {
			t.Fatalf("expected short input untouched under epoch gate: changed=%v orig=%d comp=%d", changed, origTok, compTok)
		}
		if _, _, _, changed := DistillToolResultDeterministic(strings.Repeat("x", 3000), "invalid", nil); changed {
			t.Fatalf("expected invalid mode rejected")
		}
	})

	t.Run("buildkit_and_base64_distillers", func(t *testing.T) {
		b64Payload := "image: data:image/png;base64," + strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=", 40) + "\nstatus: ok\n"
		out, origTok, compTok, changed, distilled := DistillToolOutput(b64Payload, nil, nil)
		if !changed || !distilled || compTok >= origTok || !strings.Contains(out, "status: ok") {
			t.Fatalf("expected base64 data URI folded cleanly: changed=%v distilled=%v orig=%d comp=%d out=%s", changed, distilled, origTok, compTok, out)
		}

		var tf strings.Builder
		for i := 1; i <= 14; i++ {
			fmt.Fprintf(&tf, "aws_s3_bucket.bucket_%02d: Refreshing state... [id=b-%02d]\n", i, i)
		}
		tf.WriteString("Plan: 1 to add, 0 to change, 0 to destroy.\n")
		tfOut, tfOrig, tfComp, tfChanged, tfDistilled := DistillToolOutput(tf.String(), nil, nil)
		if !tfChanged || !tfDistilled || tfComp >= tfOrig || !strings.Contains(tfOut, "Plan: 1 to add, 0 to change, 0 to destroy.") {
			t.Fatalf("expected terraform refresh flood distilled cleanly: changed=%v distilled=%v orig=%d comp=%d out=%s", tfChanged, tfDistilled, tfOrig, tfComp, tfOut)
		}
	})
}

func TestDistillNumberedCodeGuttersAndTSVGuard(t *testing.T) {
	buildNumberedGo := func(startLine, count int, sep string) string {
		var sb strings.Builder
		if sep == "tab" {
			sb.WriteString("## internal/service/pipeline.go\n")
		}
		for i := 0; i < count; i++ {
			ln := startLine + i
			var code string
			switch {
			case i == 0:
				code = "package service"
			case i == 1:
				code = `import "fmt"`
			case i%35 == 0:
				code = fmt.Sprintf("func processStage%d(ctx string, seq int) error {", i)
			case i%35 == 34:
				code = "}"
			default:
				code = fmt.Sprintf("\t_ = fmt.Sprintf(\"executing stage step %%d with diagnostic payload %%d\", %d, %d*3)", ln, ln)
			}
			switch sep {
			case "arrow":
				fmt.Fprintf(&sb, "%6d→%s\n", ln, code)
			case "tab":
				fmt.Fprintf(&sb, "%d\t%s\n", ln, code)
			}
		}
		return sb.String()
	}

	t.Run("claude_read_arrow_gutter_distills_with_real_line_numbers", func(t *testing.T) {
		raw := buildNumberedGo(100, 120, "arrow")
		if !LooksLikeCodeToolOutput(raw) {
			t.Fatalf("expected Claude Code Read arrow-gutter file to be classified as code")
		}
		out, origTok, compTok, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if !changed || compTok*100 > origTok*60 {
			t.Fatalf("expected >=40%% epoch distillation on Read arrow code, got changed=%v %d -> %d", changed, origTok, compTok)
		}
		for _, want := range []string{"package service", "func processStage35", "func processStage70", "(L115-L134)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("arrow-gutter distilled code missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("codegraph_tab_gutter_distills_with_real_line_numbers", func(t *testing.T) {
		raw := buildNumberedGo(50, 120, "tab")
		if !LooksLikeCodeToolOutput(raw) {
			t.Fatalf("expected codegraph_explore tab-gutter file to be classified as code")
		}
		out, origTok, compTok, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if !changed || compTok*100 > origTok*60 {
			t.Fatalf("expected >=40%% epoch distillation on tab code, got changed=%v %d -> %d", changed, origTok, compTok)
		}
		for _, want := range []string{"## internal/service/pipeline.go", "func processStage35", "func processStage70", "(L64-L84)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("tab-gutter distilled code missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("tabular_tsv_and_psql_not_misclassified_as_code", func(t *testing.T) {
		// 1. Multi-column TSV with sequential 1..45 IDs and keyword-like cell values.
		var multiTSV strings.Builder
		multiTSV.WriteString("id\tkind\temail\tregion\tstatus\n")
		kinds := []string{"class", "type", "return", "export", "import"}
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&multiTSV, "%d\t%s\tuser%02d@example.com\tus-east-1\tok\n", i, kinds[i%len(kinds)], i)
		}
		if LooksLikeCodeToolOutput(multiTSV.String()) {
			t.Fatalf("multi-column TSV with sequential IDs was misclassified as code")
		}

		// 2. 2-column TSV with header and sequential IDs.
		var twoColHeader strings.Builder
		twoColHeader.WriteString("id\tpayload\n")
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&twoColHeader, "%d\trecord_row_payload_value_%03d\n", i, i)
		}
		if LooksLikeCodeToolOutput(twoColHeader.String()) {
			t.Fatalf("2-column TSV with header was misclassified as code")
		}

		// 3. Headerless 2-column sequential ID TSV without code syntax.
		var twoColPlain strings.Builder
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&twoColPlain, "%d\tmetric_sample_value_%03d\n", i, i)
		}
		if LooksLikeCodeToolOutput(twoColPlain.String()) {
			t.Fatalf("headerless 2-column TSV was misclassified as code")
		}

		// 4. Leading-zero ID TSV.
		var zeroPad strings.Builder
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&zeroPad, "%02d\tfunc_name_%02d\tactive\n", i, i)
		}
		if LooksLikeCodeToolOutput(zeroPad.String()) {
			t.Fatalf("leading-zero TSV was misclassified as code")
		}

		// 5. Non-sequential numeric ID TSV.
		var nonSeq strings.Builder
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&nonSeq, "%d\tservice_%02d\tok\n", i*17, i)
		}
		if LooksLikeCodeToolOutput(nonSeq.String()) {
			t.Fatalf("non-sequential ID TSV was misclassified as code")
		}

		// 6. Psql space-padded pipe table (" 1 | ...").
		var psql strings.Builder
		psql.WriteString(" id | email               | status\n----+---------------------+--------\n")
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&psql, " %2d | user%03d@example.com | active\n", i, i)
		}
		if LooksLikeCodeToolOutput(psql.String()) {
			t.Fatalf("psql aligned pipe table was misclassified as code")
		}
	})
}

func TestCompileStrategyHelpers(t *testing.T) {
	if got := NormalizeCompileStrategy("local_fast"); got != "local" {
		t.Fatalf("NormalizeCompileStrategy(local_fast) = %q, want local", got)
	}
	if err := ValidateCompileStrategy("auto"); err != nil {
		t.Fatalf("unexpected error for auto: %v", err)
	}
	if err := ValidateCompileStrategy("bogus"); err == nil {
		t.Fatalf("expected error for bogus strategy")
	}
}

func TestLocalCompressPreservesYAMLTwoSpaceListsAndFeaturesParity(t *testing.T) {
	// 1. Standalone YAML document with 4/8-space sequence items MUST NOT have indentation corrupted.
	yamlDoc := strings.Join([]string{
		"apiVersion: apps/v1",
		"kind: Deployment",
		"metadata:",
		"  name: billing-api",
		"spec:",
		"  replicas: 3",
		"  template:",
		"    spec:",
		"      containers:",
		"        - name: api",
		"          image: registry/api:v1.2",
		"          ports:",
		"            - containerPort: 8080",
		"            - containerPort: 8443",
		"",
		"Please note that   in order to   deploy safely, keep `billing-api`.",
	}, "\n")
	yamlComp, _, _, yamlChanged := LocalCompressDeterministic(yamlDoc, nil, nil)
	if !yamlChanged {
		t.Fatalf("expected trailing boilerplate to compress while keeping YAML intact")
	}
	for _, want := range []string{
		"      containers:\n        - name: api\n          image: registry/api:v1.2",
		"          ports:\n            - containerPort: 8080\n            - containerPort: 8443",
	} {
		if !strings.Contains(yamlComp, want) {
			t.Fatalf("LocalCompressDeterministic corrupted YAML indentation! missing %q in:\n%s", want, yamlComp)
		}
	}

	// 2. Normal 2-space nested Markdown list MUST NOT flatten level 3 into level 2.
	twoSpaceList := strings.Join([]string{
		"- Level 1",
		"  - Level 2",
		"    - Level 3",
		"      - Level 4",
		"",
		"Please note that   extra   spaces   shrink.",
	}, "\n")
	twoComp, _, _, _ := LocalCompressDeterministic(twoSpaceList, nil, nil)
	wantTwoList := "- Level 1\n  - Level 2\n    - Level 3\n      - Level 4"
	if !strings.Contains(twoComp, wantTwoList) {
		t.Fatalf("LocalCompressDeterministic flattened 2-space nested list:\n%s", twoComp)
	}

	// 3. 4-space nested Markdown list compacts to 2-space steps AND stays idempotent on pass 2.
	fourSpaceList := "- Top\n    - Child\n        - Grandchild"
	fourComp, _, _, fourCh := LocalCompressDeterministic(fourSpaceList, nil, nil)
	if !fourCh || fourComp != "- Top\n  - Child\n    - Grandchild" {
		t.Fatalf("expected 4-space list to compact to 2-space steps, got ch=%v %q", fourCh, fourComp)
	}
	if fourComp2, _, _, fourCh2 := LocalCompressDeterministic(fourComp, nil, nil); fourCh2 || fourComp2 != fourComp {
		t.Fatalf("expected compacted list to be 100%% idempotent, got ch=%v %q", fourCh2, fourComp2)
	}

	// 4. Markdown table cell ending in escaped backslash before pipe ("\\|") splits cleanly.
	escTbl := "| Path   | Value   |\n| ------ | ------- |\n| `a` \\\\|   ok   |"
	escComp, _, _, escCh := LocalCompressDeterministic(escTbl, nil, nil)
	if !escCh || !strings.Contains(escComp, "|`a` \\\\|ok|") {
		t.Fatalf("expected escaped backslash before pipe to split cleanly, got ch=%v:\n%s", escCh, escComp)
	}

	// 5. Features fast-exit differential regressions (must match full path bit-for-bit & be idempotent).
	diffSamples := []string{
		"Intro.\n\tKindly note that checks run.",
		"We run checks  in  order  to  keep  logs.",
		"## Heading ##   \nBody text.",
		"## Heading ##\r\nBody text.\r\n",
		"Para one.\n\n===\n\nPara two.",
		"Para one.\n\n= = =\n\nPara two.",
	}
	for _, s := range diffSamples {
		fastC, fastO, fastCT, fastCh := localCompressDeterministicCore(s, nil, nil, 0, false, nil, 0, nil, true)
		fullC, fullO, fullCT, fullCh := localCompressDeterministicCore(s, nil, nil, 0, false, nil, 0, nil, false)
		if fastC != fullC || fastO != fullO || fastCT != fullCT || fastCh != fullCh {
			t.Fatalf("features fast-exit mismatch for %q:\nfast=(%v %d->%d) %q\nfull=(%v %d->%d) %q",
				s, fastCh, fastO, fastCT, fastC, fullCh, fullO, fullCT, fullC)
		}
		if fastCh {
			if c2, _, _, ch2 := LocalCompressDeterministic(fastC, nil, nil); ch2 || c2 != fastC {
				t.Fatalf("not idempotent after fast-exit fix for %q: pass1=%q pass2=(%v %q)", s, fastC, ch2, c2)
			}
		}
	}
}

func TestDistillPass4PreservesTestAndCompilerFailureAssertions(t *testing.T) {
	// Construct a >75-line post-fold mixed coding-agent failure log that forces Pass 4 slicing,
	// verifying that critical failure/assertion lines for go test, pytest, cargo test, vitest,
	// and tsc in the middle of the log are 100% preserved.
	var sb strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&sb, "setup step %02d initializing sandbox workspace container_id=sbx_%02d\n", i, i)
	}
	// Go test failure with indented assertion BEFORE "--- FAIL:"
	sb.WriteString("=== RUN   TestTokenRefresh\n")
	sb.WriteString("    auth_test.go:88: expected token \"abc\", got \"xyz\"\n")
	sb.WriteString("    auth_test.go:89: expiry mismatch: got 0 want 3600\n")
	sb.WriteString("--- FAIL: TestTokenRefresh (0.01s)\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "noise_a_%02d normal stdout trace without markers seq=%d\n", i, i)
	}
	// Pytest failure with section header, ">   assert ...", and "E   assert ..."
	sb.WriteString("_________________________ test_parse_header _________________________\n")
	sb.WriteString(">       assert res == {'X-Foo': 2}\n")
	sb.WriteString("E       assert {'X-Foo': 1} == {'X-Foo': 2}\n")
	sb.WriteString("E         Differing items: {'X-Foo': 1} != {'X-Foo': 2}\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "noise_b_%02d normal stdout trace without markers seq=%d\n", i, i)
	}
	// Cargo test failure with left:/right: values
	sb.WriteString("---- auth::tests::test_sig stdout ----\n")
	sb.WriteString("thread 'auth::tests::test_sig' panicked at src/auth.rs:112:9:\n")
	sb.WriteString("assertion `left == right` failed\n")
	sb.WriteString("  left: 401\n")
	sb.WriteString(" right: 200\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "noise_c_%02d normal stdout trace without markers seq=%d\n", i, i)
	}
	// Vitest/Jest failure with - Expected / + Received diff and ❯ pointer
	sb.WriteString("FAIL src/auth.test.ts > verifySession > rejects expired token\n")
	sb.WriteString("AssertionError: expected 200 to be 401\n")
	sb.WriteString("- Expected\n")
	sb.WriteString("+ Received\n")
	sb.WriteString("- 401\n")
	sb.WriteString("+ 200\n")
	sb.WriteString(" ❯ src/auth.test.ts:55:21\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&sb, "noise_d_%02d normal stdout trace without markers seq=%d\n", i, i)
	}
	// TypeScript compiler multi-line diagnostic continuation
	sb.WriteString("src/api/client.ts(84,12): error TS2345: Argument of type 'string' is not assignable to parameter of type 'number'.\n")
	sb.WriteString("  Types of property 'id' are incompatible.\n")
	sb.WriteString("    Type 'string' is not assignable to type 'number'.\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&sb, "teardown step %02d cleaning temp artifacts job_id=job_%02d\n", i, i)
	}

	raw := sb.String()
	out, origTok, compTok, changed, distilled := DistillToolOutput(raw, nil, nil)
	if !changed || !distilled || compTok >= origTok {
		t.Fatalf("expected Pass-4 distillation to compress noise while keeping assertions: changed=%v distilled=%v %d->%d", changed, distilled, origTok, compTok)
	}
	for _, mustKeep := range []string{
		`auth_test.go:88: expected token "abc", got "xyz"`,
		`auth_test.go:89: expiry mismatch: got 0 want 3600`,
		"--- FAIL: TestTokenRefresh",
		"test_parse_header",
		">       assert res == {'X-Foo': 2}",
		"E       assert {'X-Foo': 1} == {'X-Foo': 2}",
		"---- auth::tests::test_sig stdout ----",
		"  left: 401",
		" right: 200",
		"- Expected",
		"+ Received",
		"- 401",
		"+ 200",
		"❯ src/auth.test.ts:55:21",
		"Types of property 'id' are incompatible.",
		"Type 'string' is not assignable to type 'number'.",
	} {
		if !strings.Contains(out, mustKeep) {
			t.Fatalf("Pass-4 log distiller dropped critical failure/assertion line %q:\n%s", mustKeep, out)
		}
	}

	// Regression: right-aligned numbered Go signatures (`%4d | func ... error {`) must NOT
	// trigger failure-continuation over-retention on sibling same-indent lines under aggressive mode.
	var goSigLog strings.Builder
	goSigLog.WriteString("package stresspkg\n\n// REQTAG_W00\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&goSigLog, "%4d | func processBatch%d(ctx string, item int) error {\n", i*4+1, i)
		fmt.Fprintf(&goSigLog, "%4d | \tif item < 0 { return nil }\n", i*4+2)
		fmt.Fprintf(&goSigLog, "%4d | \t// verbose diagnostic trace line for batch %d in REQTAG_W00\n", i*4+3, i)
		fmt.Fprintf(&goSigLog, "%4d | \treturn nil\n%4d | }\n", i*4+4, i*4+5)
	}
	sigOut, sigOrig, sigComp, sigCh := DistillToolResultWithOptions(goSigLog.String(), nil, DistillOptions{Mode: "aggressive"})
	if !sigCh || !strings.Contains(sigOut, "[omitted ") || sigComp*100 > sigOrig*75 {
		t.Fatalf("expected right-aligned Go signature log to distill cleanly under aggressive mode (ch=%v %d->%d):\n%s", sigCh, sigOrig, sigComp, sigOut)
	}
}

func TestDistillWindowsPathsPytestXdistGitDiffEmptyCtxAndPSVGuard(t *testing.T) {
	// 1. Windows absolute path grep/rg output (flat & heading) distills cleanly.
	var winGrep strings.Builder
	for i := 1; i <= 24; i++ {
		fmt.Fprintf(&winGrep, "C:\\repo\\src\\auth\\jwt.go:%d:    if err := verifyTokenStep%02d(ctx, tok); err != nil { return err }\n", 10+i*5, i)
	}
	if !LooksLikeGrepOutput(winGrep.String()) {
		t.Fatalf("expected Windows flat grep output to be recognized")
	}
	gOut, gOrig, gComp, gCh, gDist := DistillToolOutput(winGrep.String(), nil, nil)
	if !gCh || !gDist || gComp >= gOrig || !strings.Contains(gOut, `C:\repo\src\auth\jwt.go`) || !strings.Contains(gOut, "folded ") {
		t.Fatalf("expected Windows flat grep to distill cleanly: ch=%v dist=%v %d->%d\n%s", gCh, gDist, gOrig, gComp, gOut)
	}

	// 2. Windows compiler diagnostics deduplicate cleanly.
	var winDiag strings.Builder
	for i := 1; i <= 18; i++ {
		fmt.Fprintf(&winDiag, "C:\\repo\\src\\router.go:%d:12: cannot use claims (variable of type *SessionClaims) as SessionClaims value\n", 20+i*3)
	}
	dOut, dOrig, dComp, dCh, dDist := DistillToolOutput(winDiag.String(), nil, nil)
	if !dCh || !dDist || dComp >= dOrig || !strings.Contains(dOut, `C:\repo\src\router.go`) || !strings.Contains(dOut, "18 total") {
		t.Fatalf("expected Windows compiler diagnostics to fold cleanly: ch=%v dist=%v %d->%d\n%s", dCh, dDist, dOrig, dComp, dOut)
	}

	// 3. pytest-xdist parallel pass lines fold cleanly while keeping FAILED cases.
	var xdist strings.Builder
	for i := 1; i <= 22; i++ {
		fmt.Fprintf(&xdist, "[gw%d] [%3d%%] PASSED tests/test_billing.py::test_charge_case_%02d\n", i%4, i*4, i)
	}
	xdist.WriteString("[gw0] [ 95%] FAILED tests/test_billing.py::test_refund_guard\n")
	xOut, xOrig, xComp, xCh, xDist := DistillToolOutput(xdist.String(), nil, nil)
	if !xCh || !xDist || xComp >= xOrig || !strings.Contains(xOut, "test_refund_guard") || !strings.Contains(xOut, "folded ") {
		t.Fatalf("expected pytest-xdist passing lines to fold while preserving FAILED: ch=%v dist=%v %d->%d\n%s", xCh, xDist, xOrig, xComp, xOut)
	}

	// 4. git diff with empty (space-stripped) blank context lines keeps hunk continuity and folds context.
	var emptyCtxDiff strings.Builder
	emptyCtxDiff.WriteString("diff --git a/pkg/cache.go b/pkg/cache.go\n")
	emptyCtxDiff.WriteString("index 1234567..89abcde 100644\n")
	emptyCtxDiff.WriteString("--- a/pkg/cache.go\n")
	emptyCtxDiff.WriteString("+++ b/pkg/cache.go\n")
	emptyCtxDiff.WriteString("@@ -10,16 +10,16 @@ func Get(k string) string {\n")
	emptyCtxDiff.WriteString(" \tctx1 := k\n\n \tctx2 := k\n")
	emptyCtxDiff.WriteString("-\treturn oldGet(k)\n")
	emptyCtxDiff.WriteString("+\treturn newGet(k)\n")
	emptyCtxDiff.WriteString(" \tctx3 := k\n\n \tctx4 := k\n \tctx5 := k\n \tctx6 := k\n")
	diffOut := DistillGitDiffLines(strings.Split(emptyCtxDiff.String(), "\n"))
	if !strings.Contains(diffOut, "-\treturn oldGet(k)") || !strings.Contains(diffOut, "+\treturn newGet(k)") || strings.Contains(diffOut, "ctx6 := k") {
		t.Fatalf("expected git diff with empty blank context line to fold trailing context while keeping +/-:\n%s", diffOut)
	}

	// 5. Multi-column PSV and non-contiguous colon dumps must NOT be misclassified as source code.
	var psv strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&psv, "%d|user%02d@example.com|active|us-east-1\n", i, i)
	}
	if LooksLikeCodeToolOutput(psv.String()) {
		t.Fatalf("multi-column PSV data table was misclassified as source code")
	}
	var nonContigColon strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&nonContigColon, "%d: metric_bucket_%02d status=healthy latency_ms=%d\n", i*100, i, i*3)
	}
	if LooksLikeCodeToolOutput(nonContigColon.String()) {
		t.Fatalf("non-contiguous colon numeric dump was misclassified as source code")
	}
}

func TestCodeDistillMatchersDifferentialEquivalence(t *testing.T) {
	origStructRE := regexp.MustCompile(`^\s*(?:[1-9]\d*(?:[:|\t]|→)\s*)?(?:package\s+\S+|import\s+|from\s+\S+\s+import|func\s+|async\s+def\s+|def\s+|class\s+|type\s+\S+\s+(?:struct|interface|enum|=)|export\s+(?:default\s+|async\s+)?(?:function|class|const|interface|type|enum)\b|(?:pub\s+)?(?:async\s+)?fn\s+|impl\b|trait\b|enum\b|const\s+\S+\s*=|var\s+\S+\s*=|Showing lines\b|(?:mux|router|app)\.(?:Handle|HandleFunc|Get|Post|Put|Delete|Use)\b|CREATE\s+TABLE\b|##\s|//\s*---|/\*.*?\*/|<!--.*?-->|TODO\b|FIXME\b|ERROR\b|FAIL\b|PANIC\b)`)
	origSyntaxRE := regexp.MustCompile(`^\s*(?:[1-9]\d*(?:[:|\t]|→)\s*)?(?:func +|type +|import +|package +|class +|def +|function +|export +|const +|var +|return(?:[ ;(]|$)|if +.*\{|\}\s*(?:else\b.*)?)`)

	cases := []string{
		"",
		"   ",
		"0: func zeroLeading()",
		"01: func zeroPadded()",
		"1: func one()",
		"42|  type Foo struct {",
		"   123\timport \"fmt\"",
		"    99→package main",
		"123→   ",
		"123 func noGutter()",
		"1: 2: func doubleGutter()",
		"package main",
		"package ",
		"package\tfoo",
		"import \"os\"",
		"import\t\"os\"",
		"from pkg.mod import x",
		"from pkg importy",
		"from  import x",
		"func foo()",
		"func\tfoo()",
		"async def run():",
		"async\tdef\trun():",
		"async fn run()",
		"pub fn run()",
		"pub async fn run()",
		"pub async def run()",
		"def run():",
		"class Foo:",
		"type Bar struct {",
		"type Bar interface {",
		"type Bar enum {",
		"type Bar = int",
		"type Bar structX",
		"type Bar int",
		"export function f()",
		"export default function f()",
		"export async function f()",
		"export default async function f()",
		"export constX = 1",
		"export default class A",
		"export interface I {}",
		"export type T = string",
		"export enum E {}",
		"impl Foo for Bar",
		"implX",
		"trait Reader",
		"enum Color",
		"const x = 1",
		"const x=1",
		"const = 1",
		"const ==1",
		"const x y = 1",
		"const x",
		"var a=2",
		"var a = 2",
		"var = 2",
		"Showing lines 1-20",
		"Showing linesX",
		"Showing\tlines 1-20",
		"mux.HandleFunc(\"/\", h)",
		"router.Get(\"/x\", h)",
		"app.Use(mw)",
		"app.HandleX()",
		"CREATE TABLE users (",
		"CREATE\tTABLE\tusers",
		"CREATE TABLEX",
		"## Heading",
		"##\tHeading",
		"### Heading",
		"// --- section ---",
		"//---",
		"// --",
		"/* inline comment */",
		"/* unclosed",
		"/* multi\nline */",
		"<!-- html comment -->",
		"<!-- multi\nline -->",
		"TODO: fix",
		"TODO_ITEM",
		"FIXME",
		"ERROR: boom",
		"FAIL\tpkg",
		"PANIC: crash",
		"function foo()",
		"return",
		"return;",
		"return(1)",
		"return 1",
		"return\n",
		"returnVal",
		"if err != nil {",
		"if\terr != nil {",
		"if   {",
		"if a\n{",
		"}",
		"} else {",
		"} else if x {",
		"}foo",
		"}\nbar",
	}

	for i, line := range cases {
		if got, want := matchesCodeStructural(line), origStructRE.MatchString(line); got != want {
			t.Fatalf("matchesCodeStructural case %d mismatch for %q: got=%v want=%v", i, line, got, want)
		}
		if got, want := matchesCodeLineSyntax(line), origSyntaxRE.MatchString(line); got != want {
			t.Fatalf("matchesCodeLineSyntax case %d mismatch for %q: got=%v want=%v", i, line, got, want)
		}
	}

	prefixes := []string{"", " ", "\t", "  1: ", "12|", "01:", "0:", "42\t", "   7→", "99→ ", "1: 2: ", "5x "}
	tokens := []string{
		"package", "import", "from", "func", "function", "async", "def", "pub", "fn",
		"class", "type", "struct", "interface", "enum", "export", "default", "impl", "trait",
		"const", "var", "Showing", "lines", "mux.", "router.", "app.", "Handle", "HandleFunc",
		"Get", "Post", "Put", "Delete", "Use", "CREATE", "TABLE", "##", "//", "---", "/*", "*/",
		"<!--", "-->", "TODO", "FIXME", "ERROR", "FAIL", "PANIC", "return", "if", "else",
		"{", "}", "=", ";", "(", "x", "X", "_", " ", "\t", "\n", "\r",
	}
	rng := rand.New(rand.NewSource(777))
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		b.WriteString(prefixes[rng.Intn(len(prefixes))])
		k := rng.Intn(7)
		for j := 0; j < k; j++ {
			b.WriteString(tokens[rng.Intn(len(tokens))])
		}
		line := b.String()
		if got, want := matchesCodeStructural(line), origStructRE.MatchString(line); got != want {
			t.Fatalf("matchesCodeStructural fuzz %d mismatch for %q: got=%v want=%v", i, line, got, want)
		}
		if got, want := matchesCodeLineSyntax(line), origSyntaxRE.MatchString(line); got != want {
			t.Fatalf("matchesCodeLineSyntax fuzz %d mismatch for %q: got=%v want=%v", i, line, got, want)
		}
	}
}

func BenchmarkDistillToolResult(b *testing.B) {
	var codeBuf strings.Builder
	codeBuf.WriteString("     1→package server\n     2→\n     3→import \"context\"\n     4→\n")
	for i := 5; i <= 360; i++ {
		switch i % 25 {
		case 0:
			fmt.Fprintf(&codeBuf, "%6d→func handleRoute%03d(ctx context.Context, id string) error {\n", i, i)
		case 1:
			fmt.Fprintf(&codeBuf, "%6d→\tif id == \"\" {\n", i)
		case 2:
			fmt.Fprintf(&codeBuf, "%6d→\t\treturn errInvalidID\n", i)
		case 3:
			fmt.Fprintf(&codeBuf, "%6d→\t} else {\n", i)
		default:
			fmt.Fprintf(&codeBuf, "%6d→\t\tval%d := computeStep(%d, id)\n", i, i, i)
		}
	}
	codePayload := codeBuf.String()

	var testBuf strings.Builder
	for i := 1; i <= 180; i++ {
		fmt.Fprintf(&testBuf, "ok  \tgithub.com/example/app/pkg/service%03d\t0.%03ds\n", i, i%900+10)
	}
	testBuf.WriteString("--- FAIL: TestOrderRefundGuard (0.04s)\n    order_test.go:88: expected status 409, got 200\nFAIL\tgithub.com/example/app/pkg/order\t0.142s\n")
	testPayload := testBuf.String()

	b.Run("code_360L_epoch", func(b *testing.B) {
		b.SetBytes(int64(len(codePayload)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _, _, ok := DistillToolResultDeterministic(codePayload, "epoch", nil)
			if !ok {
				b.Fatal("expected code distill to succeed")
			}
		}
	})

	b.Run("test_summary_180pkg_epoch", func(b *testing.B) {
		b.SetBytes(int64(len(testPayload)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _, _, ok := DistillToolResultDeterministic(testPayload, "epoch", nil)
			if !ok {
				b.Fatal("expected test summary distill to succeed")
			}
		}
	})
}

func legacyEstimateTokensHeuristicRef(s string) int {
	var total float64
	asciiWordRun := 0
	flushWord := func() {
		if asciiWordRun > 0 {
			total += float64(asciiWordRun) / 3.8
			if asciiWordRun < 3 {
				total += 0.35
			}
			asciiWordRun = 0
		}
	}
	for _, r := range s {
		bLen := utf8.RuneLen(r)
		if bLen == 1 {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
				asciiWordRun++
			} else {
				flushWord()
				if r == ' ' || r == '\n' || r == '\t' {
					total += 0.35
				} else {
					total += 1.0
				}
			}
		} else {
			flushWord()
			if r >= 0x4E00 && r <= 0x9FFF {
				total += 1.45
			} else if r >= 0x2500 && r <= 0x257F {
				total += 2.5
			} else if r >= 0x2190 && r <= 0x22FF {
				total += 2.0
			} else {
				total += float64(bLen) * 0.75
			}
		}
	}
	flushWord()
	return int(total + 0.5)
}

func TestS9HeuristicTokenCounterExactParity(t *testing.T) {
	cases := []string{
		"",
		"a",
		"ab",
		"abc",
		"abcd_0123",
		" \t\n\r\v\f",
		"\x00\x01\x1f\x7f",
		"Hello, world! foo_bar_123 -> 42ms\n",
		"中文测试：一二三四五六七八九十",
		"├─ Box drawing ─┐\n│ → ← ⇒ ⇔ ∀ ∃ ∈ │\n└───────────────┘",
		"emoji 🚀🔥 café naïve résumé \ufffd",
		// Invalid UTF-8 sequences must match legacy utf8.ValidString + utf8.RuneLen(RuneError) == 3.
		"\xff",
		"ab\xffcd",
		"\x80\xfe\xff",
		"\xe4\xb8",
		"valid prefix \xed\xa0\x80 surrogate",
		"\xc0\xaf overlong",
		strings.Repeat("func handleRoute(ctx context.Context, id string) error { return nil }\n", 64),
	}
	for _, s := range cases {
		gotEst := EstimateTokensHeuristic(s)
		wantEst := legacyEstimateTokensHeuristicRef(s)
		if gotEst != wantEst {
			t.Fatalf("EstimateTokensHeuristic(%q) = %d, want %d", s, gotEst, wantEst)
		}
		gotCnt, gotErr := CountTokensHeuristic(s)
		wantValid := utf8.ValidString(s)
		if wantValid {
			if gotErr != nil || gotCnt != wantEst {
				t.Fatalf("CountTokensHeuristic(%q) = (%d, %v), want (%d, nil)", s, gotCnt, gotErr, wantEst)
			}
		} else {
			if gotErr == nil || gotCnt != 0 {
				t.Fatalf("CountTokensHeuristic(invalid %q) = (%d, %v), want (0, error)", s, gotCnt, gotErr)
			}
		}
	}
}

func TestS9SplitLinesIntoExactParity(t *testing.T) {
	cases := []string{
		"",
		"\n",
		"\n\n\n",
		"single line",
		"a\nb",
		"a\nb\n",
		"\na\n\nb\r\nc",
		strings.Repeat("line\n", 100),
	}
	var scratch []string
	for _, s := range cases {
		got := splitLinesInto(s, scratch)
		want := strings.Split(s, "\n")
		if len(got) != len(want) {
			t.Fatalf("splitLinesInto(%q) len=%d, want %d", s, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("splitLinesInto(%q)[%d]=%q, want %q", s, i, got[i], want[i])
			}
		}
		clear(got)
		scratch = got[:0]
	}
}

func TestW54DistillNewToolsAndIdempotence(t *testing.T) {
	assertIdempotent := func(t *testing.T, name, out string) {
		t.Helper()
		if out2, _, _, ch2 := DistillToolResultWithOptions(out, nil, DistillOptions{Mode: "epoch", MinRunes: -1}); ch2 || out2 != out {
			t.Fatalf("%s: distill(distill(x)) not idempotent: ch2=%v\n%s", name, ch2, out2)
		}
	}

	t.Run("cargo_doctest_pass_folding", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("   Doc-tests my_crate\n\nrunning 7 tests\n")
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(&sb, "test src/lib.rs - fn_%02d (line %d) ... ok\n", i, i*10)
		}
		sb.WriteString("test src/parser.rs - parse_expr (line 99) ... FAILED\n\n")
		sb.WriteString("failures:\n---- src/parser.rs - parse_expr (line 99) stdout ----\nassertion failed: left == right\n\n")
		sb.WriteString("test result: FAILED. 6 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.42s\n")
		out, origTok, compTok, changed, distilled := DistillToolOutput(sb.String(), nil, nil)
		if !changed || !distilled || compTok >= origTok {
			t.Fatalf("expected cargo doctest distillation: changed=%v distilled=%v %d->%d", changed, distilled, origTok, compTok)
		}
		for _, want := range []string{
			"folded 4 passing cargo tests (6 total)",
			"test src/parser.rs - parse_expr (line 99) ... FAILED",
			"test result: FAILED. 6 passed; 1 failed",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("cargo doctest output missing %q:\n%s", want, out)
			}
		}
		assertIdempotent(t, "cargo_doctest", out)
	})

	t.Run("gradle_and_maven_folding", func(t *testing.T) {
		gradle := strings.Join([]string{
			"> Task :core:compileJava UP-TO-DATE",
			"> Task :core:processResources NO-SOURCE",
			"> Task :core:classes UP-TO-DATE",
			"> Task :api:compileJava FROM-CACHE",
			"> Task :api:processResources UP-TO-DATE",
			"> Task :api:classes UP-TO-DATE",
			"> Task :worker:compileJava UP-TO-DATE",
			"> Task :worker:processResources NO-SOURCE",
			"> Task :worker:classes UP-TO-DATE",
			"> Task :common:compileJava FROM-CACHE",
			"> Task :app:test FAILED",
			"FAILURE: Build failed with an exception.",
			"* What went wrong: Execution failed for task ':app:test'.",
			"BUILD FAILED in 8s",
		}, "\n")
		gOut, gOrig, gComp, gCh, gDist := DistillToolOutput(gradle, nil, nil)
		if !gCh || !gDist || gComp >= gOrig {
			t.Fatalf("expected Gradle distillation: ch=%v dist=%v %d->%d", gCh, gDist, gOrig, gComp)
		}
		for _, want := range []string{"Gradle up-to-date/cached tasks", "> Task :app:test FAILED", "FAILURE: Build failed", "BUILD FAILED in 8s"} {
			if !strings.Contains(gOut, want) {
				t.Fatalf("Gradle output missing %q:\n%s", want, gOut)
			}
		}
		assertIdempotent(t, "gradle", gOut)

		maven := strings.Join([]string{
			"[INFO] Scanning for projects...",
			"[INFO] Downloading from central: https://repo.maven.apache.org/maven2/org/example/a/1.0/a-1.0.pom",
			"[INFO] Downloaded from central: https://repo.maven.apache.org/maven2/org/example/a/1.0/a-1.0.pom (2.1 kB at 45 kB/s)",
			"[INFO] Downloading from central: https://repo.maven.apache.org/maven2/org/example/b/2.0/b-2.0.jar",
			"[INFO] Downloaded from central: https://repo.maven.apache.org/maven2/org/example/b/2.0/b-2.0.jar (18 kB at 120 kB/s)",
			"[INFO] --- maven-resources-plugin:3.3.1:resources (default-resources) @ my-service ---",
			"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ my-service ---",
			"[ERROR] /workspace/src/Main.java:[14,5] cannot find symbol",
			"[INFO] BUILD FAILURE",
		}, "\n")
		mOut, mOrig, mComp, mCh, mDist := DistillToolOutput(maven, nil, nil)
		if !mCh || !mDist || mComp >= mOrig {
			t.Fatalf("expected Maven distillation: ch=%v dist=%v %d->%d", mCh, mDist, mOrig, mComp)
		}
		for _, want := range []string{"Maven download/plugin steps", "[ERROR] /workspace/src/Main.java", "[INFO] BUILD FAILURE"} {
			if !strings.Contains(mOut, want) {
				t.Fatalf("Maven output missing %q:\n%s", want, mOut)
			}
		}
		assertIdempotent(t, "maven", mOut)
	})

	t.Run("kubectl_describe_and_yaml_folding", func(t *testing.T) {
		k8sDescribe := strings.Join([]string{
			"Name:             web-api-7f9b8c",
			"Namespace:        prod",
			"Annotations:      kubectl.kubernetes.io/last-applied-configuration: {\"apiVersion\":\"apps/v1\",\"kind\":\"Deployment\",\"metadata\":{\"name\":\"web-api\",\"namespace\":\"prod\"},\"spec\":{\"replicas\":3}}",
			"Containers:",
			"  web:",
			"    Image:          ghcr.io/org/web-api:v1.4.2",
			"    State:          Waiting",
			"      Reason:       CrashLoopBackOff",
			"    Restart Count:  4",
			"Conditions:",
			"  Type              Status",
			"  Initialized       True",
			"  Ready             False",
			"Events:",
			"  Type     Reason     Age   From               Message",
			"  ----     ------     ---   ----               -------",
			"  Normal   Scheduled  5m    default-scheduler  Successfully assigned prod/web-api-7f9b8c to node-1",
			"  Normal   Pulling    5m    kubelet            Pulling image ghcr.io/org/web-api:v1.4.2",
			"  Normal   Pulled     5m    kubelet            Successfully pulled image ghcr.io/org/web-api:v1.4.2",
			"  Normal   Created    5m    kubelet            Created container web",
			"  Normal   Started    5m    kubelet            Started container web",
			"  Warning  BackOff    2m    kubelet            Back-off restarting failed container web",
		}, "\n")
		kOut, kOrig, kComp, kCh, kDist := DistillToolOutput(k8sDescribe, nil, nil)
		if !kCh || !kDist || kComp >= kOrig {
			t.Fatalf("expected kubectl describe distillation: ch=%v dist=%v %d->%d", kCh, kDist, kOrig, kComp)
		}
		for _, want := range []string{
			"Babel folded last-applied-configuration",
			"Babel folded 3 Normal events (5 total)",
			"Image:          ghcr.io/org/web-api:v1.4.2",
			"Restart Count:  4",
			"State:          Waiting",
			"Ready             False",
			"Warning  BackOff",
		} {
			if !strings.Contains(kOut, want) {
				t.Fatalf("kubectl describe output missing %q:\n%s", want, kOut)
			}
		}
		assertIdempotent(t, "kubectl_describe", kOut)

		k8sYAML := strings.Join([]string{
			"apiVersion: v1",
			"kind: Pod",
			"metadata:",
			"  name: web-api",
			"  managedFields:",
			"    - apiVersion: v1",
			"      fieldsType: FieldsV1",
			"      fieldsV1:",
			"        f:spec:",
			"          f:containers: {}",
			"      manager: kube-controller-manager",
			"      operation: Update",
			"  annotations:",
			"    kubectl.kubernetes.io/last-applied-configuration: |",
			"      {\"apiVersion\":\"v1\",\"kind\":\"Pod\",\"metadata\":{\"name\":\"web-api\"}}",
			"spec:",
			"  containers:",
			"    - name: web",
			"      image: nginx:1.25",
		}, "\n")
		yOut, yOrig, yComp, yCh, yDist := DistillToolOutput(k8sYAML, nil, nil)
		if !yCh || !yDist || yComp >= yOrig {
			t.Fatalf("expected K8s YAML distillation: ch=%v dist=%v %d->%d", yCh, yDist, yOrig, yComp)
		}
		if !strings.Contains(yOut, "managedFields: ... [Babel folded") || !strings.Contains(yOut, "image: nginx:1.25") {
			t.Fatalf("K8s YAML unexpected output:\n%s", yOut)
		}
		assertIdempotent(t, "k8s_yaml", yOut)
	})

	t.Run("http_dump_folding", func(t *testing.T) {
		longCookieToken := strings.Repeat("a1b2c3d4", 16)
		httpDump := strings.Join([]string{
			"> GET /repos/org/repo/issues HTTP/2",
			"> Host: api.github.com",
			"> User-Agent: curl/8.4.0",
			"> Accept: application/vnd.github+json",
			">",
			"< HTTP/2 429 ",
			"< content-type: application/json; charset=utf-8",
			"< x-ratelimit-limit: 5000",
			"< x-ratelimit-remaining: 0",
			"< x-ratelimit-reset: 1735000000",
			"< ratelimit-remaining: 0",
			"< x-github-request-id: ABCD:1234:5678",
			"< x-github-media-type: github.v3; format=json",
			"< x-github-api-version-selected: 2022-11-28",
			"< report-to: {\"group\":\"default\",\"max_age\":31536000}",
			"< nel: {\"report_to\":\"default\",\"max_age\":31536000}",
			"< content-security-policy: default-src 'none'; script-src 'none'; style-src 'none'",
			"< strict-transport-security: max-age=31536000; includeSubdomains; preload",
			"< set-cookie: _gh_sess=" + longCookieToken + "; Path=/; Domain=.github.com; Max-Age=0; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly; Secure; SameSite=Lax",
			"< location: https://api.github.com/next",
			"< retry-after: 60",
			"< www-authenticate: Bearer realm=\"GitHub\"",
			"< x-request-id: req-999",
			"< link: <https://api.github.com/next>; rel=\"next\"",
			"<",
			"{\"message\":\"API rate limit exceeded\"}",
		}, "\n")
		hOut, hOrig, hComp, hCh, hDist := DistillToolOutput(httpDump, nil, nil)
		if !hCh || !hDist || hComp >= hOrig {
			t.Fatalf("expected HTTP dump distillation: ch=%v dist=%v %d->%d", hCh, hDist, hOrig, hComp)
		}
		for _, want := range []string{
			"verbose HTTP headers",
			"< HTTP/2 429",
			"< x-ratelimit-limit: 5000",
			"< x-ratelimit-remaining: 0",
			"< x-ratelimit-reset: 1735000000",
			"< ratelimit-remaining: 0",
			"< x-github-request-id: ABCD:1234:5678",
			"< content-security-policy: default-src 'none'; script-src 'none'; style-src 'none'",
			"< strict-transport-security: max-age=31536000; includeSubdomains; preload",
			"< set-cookie: _gh_sess=[Babel folded value (128 chars)]; Path=/; Domain=.github.com; Max-Age=0; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly; Secure; SameSite=Lax",
			"< location: https://api.github.com/next",
			"< retry-after: 60",
			"< www-authenticate: Bearer",
			"< x-request-id: req-999",
			"< link: <https://api.github.com/next>",
			"{\"message\":\"API rate limit exceeded\"}",
		} {
			if !strings.Contains(hOut, want) {
				t.Fatalf("HTTP dump output missing %q:\n%s", want, hOut)
			}
		}
		if strings.Contains(hOut, "[attributes folded]") {
			t.Fatalf("HTTP dump must NEVER drop Set-Cookie security attributes:\n%s", hOut)
		}
		assertIdempotent(t, "http_dump", hOut)
	})

	t.Run("tsc_assignability_and_vite_table_folding", func(t *testing.T) {
		tscAndVite := strings.Join([]string{
			"vite v5.4.2 building for production...",
			"dist/index.html                   0.46 kB │ gzip:  0.30 kB",
			"dist/assets/index-D8a1b2c3.css   12.34 kB │ gzip:  4.56 kB",
			"dist/assets/vendor-A1b2c3d4.js  142.10 kB │ gzip: 45.20 kB",
			"dist/assets/chunk1-E5f6a7b8.js   18.40 kB │ gzip:  6.12 kB",
			"dist/assets/chunk2-F9a0b1c2.js   22.15 kB │ gzip:  7.80 kB",
			"dist/assets/chunk3-C3d4e5f6.js    9.10 kB │ gzip:  3.20 kB",
			"⚠ [plugin] chunk 1 exceeds 500 kB",
			"⚠ [plugin] chunk 2 exceeds 500 kB",
			"⚠ [plugin] chunk 3 exceeds 500 kB",
			"⚠ [plugin] chunk 4 exceeds 500 kB",
			"src/app.ts(42,10): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'ConfigV1' is not assignable to type 'ConfigV2'.",
			"        Types of property 'retry' are incompatible.",
			"          Type 'string' is not assignable to type 'number'.",
		}, "\n")
		tvOut, tvOrig, tvComp, tvCh, tvDist := DistillToolOutput(tscAndVite, nil, nil)
		if !tvCh || !tvDist || tvComp >= tvOrig {
			t.Fatalf("expected tsc/Vite distillation: ch=%v dist=%v %d->%d", tvCh, tvDist, tvOrig, tvComp)
		}
		for _, want := range []string{
			"bundler asset/route lines",
			"nested type-assignability lines",
			"src/app.ts(42,10): error TS2345",
			"Type 'A' is not assignable to type 'B'.",
			"Type 'string' is not assignable to type 'number'.",
		} {
			if !strings.Contains(tvOut, want) {
				t.Fatalf("tsc/Vite output missing %q:\n%s", want, tvOut)
			}
		}
		assertIdempotent(t, "tsc_vite", tvOut)
	})
}

func TestW58DistillTscDistinctErrorsAndCompilerGuard(t *testing.T) {
	t.Run("tsc_distinct_leaf_errors_with_identical_first_3_lines_preserved", func(t *testing.T) {
		lines := []string{
			"src/app.ts(10,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'ConfigV1' is not assignable to type 'ConfigV2'.",
			"        Types of property 'retry' are incompatible.",
			"          Type 'string' is not assignable to type 'number'.",
			"src/app.ts(20,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'ConfigV1' is not assignable to type 'ConfigV2'.",
			"        Types of property 'timeout' are incompatible.",
			"          Type 'boolean' is not assignable to type 'number'.",
			"src/app.ts(30,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'ConfigV1' is not assignable to type 'ConfigV2'.",
			"        Types of property 'host' are incompatible.",
			"          Type 'number' is not assignable to type 'string'.",
		}
		outLines, _ := foldCompilerDiagsAndRepeats(lines)
		joined := strings.Join(outLines, "\n")
		for _, mustKeep := range []string{
			"src/app.ts(10,5): error TS2345",
			"Type 'string' is not assignable to type 'number'.",
			"src/app.ts(20,5): error TS2345",
			"Type 'boolean' is not assignable to type 'number'.",
			"src/app.ts(30,5): error TS2345",
			"Type 'number' is not assignable to type 'string'.",
		} {
			if !strings.Contains(joined, mustKeep) {
				t.Fatalf("distinct tsc error missing %q:\n%s", mustKeep, joined)
			}
		}
		if strings.Contains(joined, "+2 more TS2345") {
			t.Fatalf("distinct tsc errors with different leaf causes must NOT collide:\n%s", joined)
		}
		// Idempotence on direct foldCompilerDiagsAndRepeats call.
		outLines2, folded2 := foldCompilerDiagsAndRepeats(outLines)
		if folded2 != 0 || strings.Join(outLines2, "\n") != joined {
			t.Fatalf("foldCompilerDiagsAndRepeats not idempotent: folded2=%d\n%s", folded2, strings.Join(outLines2, "\n"))
		}
	})

	t.Run("tsc_identical_full_blocks_still_deduplicate", func(t *testing.T) {
		lines := []string{
			"src/app.ts(10,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'string' is not assignable to type 'number'.",
			"src/app.ts(20,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'string' is not assignable to type 'number'.",
			"src/app.ts(30,5): error TS2345: Argument of type 'A' is not assignable to parameter of type 'B'.",
			"  Type 'A' is not assignable to type 'B'.",
			"    Types of property 'config' are incompatible.",
			"      Type 'string' is not assignable to type 'number'.",
		}
		outLines, folded := foldCompilerDiagsAndRepeats(lines)
		joined := strings.Join(outLines, "\n")
		if folded != 2 || !strings.Contains(joined, "[... +2 more ") || !strings.Contains(joined, "in src/app.ts at 20:5, 30:5 (3 total)]") {
			t.Fatalf("expected identical tsc blocks to fold cleanly: folded=%d\n%s", folded, joined)
		}
	})

	t.Run("rustc_and_gcc_multiline_errors_never_misfolded_as_tsc", func(t *testing.T) {
		rustAndGCC := []string{
			"src/main.rs:14:5: error[E0308]: mismatched types",
			"  expected `Result<Foo, Bar>`, found `Option<Foo>`",
			"  note: expected enum `Result<Foo, Bar>`",
			"  note:    found enum `Option<Foo>`",
			"  help: consider using `.ok_or(Bar::Missing)`",
			"  help: see documentation for std::option::Option::ok_or",
			"src/net.c:88:12: error: incompatible types when assigning to type 'struct addr' from type 'int'",
			"  note: in expansion of macro 'SET_ADDR'",
			"  note: expected 'struct addr' for argument 1",
			"  error: macro expansion failed in caller",
			"  help: pass a struct pointer instead of int",
			"  help: check include/net.h:42",
		}
		outLines, folded := foldCompilerDiagsAndRepeats(rustAndGCC)
		joined := strings.Join(outLines, "\n")
		if folded != 0 {
			t.Fatalf("rustc/gcc multi-line errors must NOT be folded as tsc trees: folded=%d\n%s", folded, joined)
		}
		if strings.Contains(joined, "nested type-assignability lines") {
			t.Fatalf("rustc/gcc errors mislabeled as TypeScript assignability:\n%s", joined)
		}
		for _, want := range rustAndGCC {
			if !strings.Contains(joined, want) {
				t.Fatalf("rustc/gcc line dropped %q:\n%s", want, joined)
			}
		}
	})
}

func TestW58DistillHTTPAndK8sSafetyFixes(t *testing.T) {
	assertIdempotent := func(t *testing.T, name, out string) {
		t.Helper()
		if out2, _, _, ch2 := DistillToolResultWithOptions(out, nil, DistillOptions{Mode: "epoch", MinRunes: -1}); ch2 || out2 != out {
			t.Fatalf("%s: DistillToolResultWithOptions(distill(x)) not idempotent: ch2=%v\nfirst:\n%s\nsecond:\n%s", name, ch2, out, out2)
		}
		if _, _, _, _, dist2 := DistillToolOutput(out, nil, nil); dist2 {
			t.Fatalf("%s: DistillToolOutput(distill(x)) re-distilled [Babel output", name)
		}
	}

	t.Run("http_critical_headers_and_set_cookie_attributes_preserved", func(t *testing.T) {
		longVal := strings.Repeat("x9y8z7w6", 12) // 96 chars
		dump := strings.Join([]string{
			"> GET /v1/repos HTTP/2",
			"> User-Agent: curl/8.7.0",
			">",
			"< HTTP/2 403",
			"< x-ratelimit-limit: 60",
			"< x-ratelimit-remaining: 0",
			"< x-ratelimit-reset: 1735001234",
			"< ratelimit-limit: 100",
			"< ratelimit-remaining: 0",
			"< ratelimit-reset: 30",
			"< retry-after: 120",
			"< x-github-request-id: DEAD:BEEF:1234",
			"< content-security-policy: default-src 'self'; object-src 'none'",
			"< content-security-policy-report-only: default-src 'self'",
			"< strict-transport-security: max-age=63072000; includeSubDomains; preload",
			"< set-cookie: short_sid=abc123; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=3600",
			"< set-cookie: long_sess=" + longVal + "; Path=/api; Domain=.example.com; Max-Age=0; Expires=Thu, 01 Jan 1970 00:00:00 GMT; HttpOnly; Secure; SameSite=None",
			"< x-github-media-type: github.v3; format=json",
			"< x-github-api-version-selected: 2022-11-28",
			"< report-to: {\"group\":\"default\",\"max_age\":31536000}",
			"< nel: {\"report_to\":\"default\",\"max_age\":31536000}",
			"<",
			"{\"message\":\"rate limit exceeded\"}",
		}, "\n")

		out, _, _, ch, dist := DistillToolOutput(dump, nil, nil)
		if !ch || !dist {
			t.Fatalf("expected HTTP dump to fold verbose headers & long cookie value: ch=%v dist=%v\n%s", ch, dist, out)
		}
		for _, want := range []string{
			"< x-ratelimit-limit: 60",
			"< x-ratelimit-remaining: 0",
			"< x-ratelimit-reset: 1735001234",
			"< ratelimit-limit: 100",
			"< ratelimit-remaining: 0",
			"< ratelimit-reset: 30",
			"< retry-after: 120",
			"< x-github-request-id: DEAD:BEEF:1234",
			"< content-security-policy: default-src 'self'; object-src 'none'",
			"< content-security-policy-report-only: default-src 'self'",
			"< strict-transport-security: max-age=63072000; includeSubDomains; preload",
			"< set-cookie: short_sid=abc123; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=3600",
			"< set-cookie: long_sess=[Babel folded value (96 chars)]; Path=/api; Domain=.example.com; Max-Age=0; Expires=Thu, 01 Jan 1970 00:00:00 GMT; HttpOnly; Secure; SameSite=None",
			"[Babel folded 4 verbose HTTP headers]",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("HTTP output missing protected header/attribute %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, longVal) {
			t.Fatalf("expected overly long opaque Set-Cookie value to be compacted:\n%s", out)
		}
		assertIdempotent(t, "http_safety", out)

		// Direct distillHTTPDumpLines idempotence without [Babel ] header.
		firstLines, f1 := distillHTTPDumpLines(strings.Split(dump, "\n"))
		if f1 == 0 {
			t.Fatalf("expected direct distillHTTPDumpLines folding")
		}
		secondLines, f2 := distillHTTPDumpLines(firstLines)
		if f2 != 0 || strings.Join(secondLines, "\n") != strings.Join(firstLines, "\n") {
			t.Fatalf("direct distillHTTPDumpLines not idempotent: f2=%d", f2)
		}
	})

	t.Run("k8s_events_scoping_and_critical_normal_events_preserved", func(t *testing.T) {
		describe := strings.Join([]string{
			"Name:         api-pod-1",
			"Namespace:    prod",
			"Data:",
			"  Normal   ConfigA   1m   app   non-event line 1 must not fold",
			"  Normal   ConfigB   1m   app   non-event line 2 must not fold",
			"  Normal   ConfigC   1m   app   non-event line 3 must not fold",
			"  Normal   ConfigD   1m   app   non-event line 4 must not fold",
			"Events:",
			"  Type     Reason               Age   From               Message",
			"  ----     ------               ---   ----               -------",
			"  Normal   Scheduled            5m    default-scheduler  Successfully assigned prod/api-pod-1 to node-1",
			"  Normal   Pulling              5m    kubelet            Pulling image api:v1",
			"  Normal   Pulled               5m    kubelet            Successfully pulled image api:v1",
			"  Normal   Created              5m    kubelet            Created container api",
			"  Normal   Started              5m    kubelet            Started container api",
			"  Normal   Killing              3m    kubelet            Container api failed liveness probe, will be restarted",
			"  Normal   Unhealthy            3m    kubelet            Liveness probe failed: HTTP 500",
			"  Normal   BackOff              2m    kubelet            Back-off restarting failed container",
			"  Normal   Failed               2m    kubelet            Failed to start container",
			"  Normal   Evicted              2m    kubelet            Pod evicted due to memory pressure",
			"  Normal   OOMKilling           2m    kernel-monitor     Memory cgroup out of memory",
			"  Normal   Preempting           2m    default-scheduler  Preempted by higher priority pod",
			"  Normal   ExceededGracePeriod  2m    kubelet            Container runtime did not kill the pod within specified grace period",
			"  Normal   ProbeWarning         2m    kubelet            Liveness probe warning",
			"  Normal   NodeNotReady         1m    node-controller    Node is not ready",
			"  Normal   Pulling              1m    kubelet            Pulling image api:v1",
			"  Normal   Pulled               1m    kubelet            Successfully pulled image api:v1",
			"  Normal   Created              1m    kubelet            Created container api",
			"  Normal   Started              1m    kubelet            Started container api",
			"Name:         api-pod-2",
			"Data:",
			"  Normal   PostA     1m   app   after-events section line 1 must not fold",
			"  Normal   PostB     1m   app   after-events section line 2 must not fold",
			"  Normal   PostC     1m   app   after-events section line 3 must not fold",
		}, "\n")

		out, _, _, ch, dist := DistillToolOutput(describe, nil, nil)
		if !ch || !dist {
			t.Fatalf("expected kubectl describe benign Normal runs to fold: ch=%v dist=%v\n%s", ch, dist, out)
		}
		for _, mustKeep := range []string{
			"Normal   ConfigB   1m   app   non-event line 2 must not fold",
			"Normal   ConfigC   1m   app   non-event line 3 must not fold",
			"Normal   PostB     1m   app   after-events section line 2 must not fold",
			"Normal   Killing              3m    kubelet            Container api failed liveness probe, will be restarted",
			"Normal   Unhealthy            3m",
			"Normal   BackOff              2m",
			"Normal   Failed               2m",
			"Normal   Evicted              2m",
			"Normal   OOMKilling           2m",
			"Normal   Preempting           2m",
			"Normal   ExceededGracePeriod  2m",
			"Normal   ProbeWarning         2m",
			"Normal   NodeNotReady         1m",
			"Babel folded 3 Normal events (5 total)",
			"Babel folded 2 Normal events (4 total)",
		} {
			if !strings.Contains(out, mustKeep) {
				t.Fatalf("kubectl describe output missing %q:\n%s", mustKeep, out)
			}
		}
		assertIdempotent(t, "k8s_events_safety", out)

		// Direct distillK8sLines idempotence without [Babel ] header.
		firstLines, f1 := distillK8sLines(strings.Split(describe, "\n"))
		if f1 == 0 {
			t.Fatalf("expected direct distillK8sLines folding")
		}
		secondLines, f2 := distillK8sLines(firstLines)
		if f2 != 0 || strings.Join(secondLines, "\n") != strings.Join(firstLines, "\n") {
			t.Fatalf("direct distillK8sLines not idempotent: f2=%d", f2)
		}
	})

	t.Run("k8s_multiline_quoted_last_applied_configuration_zero_orphans", func(t *testing.T) {
		doubleQuotedYAML := strings.Join([]string{
			"apiVersion: apps/v1",
			"kind: Deployment",
			"metadata:",
			"  name: web-api",
			"  annotations:",
			`    kubectl.kubernetes.io/last-applied-configuration: "{\"apiVersion\":\"apps/v1\",\"kind\":\"Deployment\",`,
			`      \"metadata\":{\"name\":\"web-api\",\"namespace\":\"prod\",\"labels\":{\"app\":\"web\"}},`,
			`      \"spec\":{\"replicas\":3,\"template\":{\"spec\":{\"containers\":[{\"name\":\"web\",\"image\":\"nginx:1.25\"}]}}}}"`,
			"    deployment.kubernetes.io/revision: \"4\"",
			"spec:",
			"  replicas: 3",
		}, "\n")

		outDQ, _, _, chDQ, distDQ := DistillToolOutput(doubleQuotedYAML, nil, nil)
		if !chDQ || !distDQ {
			t.Fatalf("expected double-quoted multi-line last-applied-configuration to fold: ch=%v dist=%v\n%s", chDQ, distDQ, outDQ)
		}
		if !strings.Contains(outDQ, "kubectl.kubernetes.io/last-applied-configuration: [Babel folded last-applied-configuration]") {
			t.Fatalf("missing folded placeholder in double-quoted YAML:\n%s", outDQ)
		}
		if !strings.Contains(outDQ, `deployment.kubernetes.io/revision: "4"`) || !strings.Contains(outDQ, "replicas: 3") {
			t.Fatalf("sibling annotation or spec lost in double-quoted YAML:\n%s", outDQ)
		}
		for _, orphan := range []string{`\"metadata\"`, `\"template\"`, `nginx:1.25`} {
			if strings.Contains(outDQ, orphan) {
				t.Fatalf("orphaned JSON continuation %q leaked in double-quoted YAML:\n%s", orphan, outDQ)
			}
		}
		assertIdempotent(t, "k8s_dq_last_applied", outDQ)

		singleQuotedYAML := strings.Join([]string{
			"apiVersion: apps/v1",
			"kind: Deployment",
			"metadata:",
			"  name: web-api",
			"  annotations:",
			`    kubectl.kubernetes.io/last-applied-configuration: '{"apiVersion":"apps/v1","kind":"Deployment",`,
			`    "metadata":{"name":"web-api","note":"it''s ok","namespace":"prod"},`,
			`    "spec":{"replicas":3,"template":{"spec":{"containers":[{"name":"web","image":"redis:7"}]}}}}'`,
			"    app.kubernetes.io/managed-by: Helm",
			"spec:",
			"  replicas: 3",
		}, "\n")

		outSQ, _, _, chSQ, distSQ := DistillToolOutput(singleQuotedYAML, nil, nil)
		if !chSQ || !distSQ {
			t.Fatalf("expected single-quoted multi-line last-applied-configuration to fold: ch=%v dist=%v\n%s", chSQ, distSQ, outSQ)
		}
		if !strings.Contains(outSQ, "kubectl.kubernetes.io/last-applied-configuration: [Babel folded last-applied-configuration]") {
			t.Fatalf("missing folded placeholder in single-quoted YAML:\n%s", outSQ)
		}
		if !strings.Contains(outSQ, "app.kubernetes.io/managed-by: Helm") || !strings.Contains(outSQ, "replicas: 3") {
			t.Fatalf("sibling annotation or spec lost in single-quoted YAML:\n%s", outSQ)
		}
		for _, orphan := range []string{`"it''s ok"`, `redis:7`, `"template"`} {
			if strings.Contains(outSQ, orphan) {
				t.Fatalf("orphaned JSON continuation %q leaked in single-quoted YAML:\n%s", orphan, outSQ)
			}
		}
		assertIdempotent(t, "k8s_sq_last_applied", outSQ)

		// Truncated unclosed double-quoted block must still fold indented JSON lines without swallowing sibling keys.
		truncatedYAML := strings.Join([]string{
			"apiVersion: v1",
			"kind: Pod",
			"metadata:",
			"  annotations:",
			`    kubectl.kubernetes.io/last-applied-configuration: "{\"apiVersion\":\"v1\",`,
			`      \"kind\":\"Pod\",\"metadata\":{\"name\":\"truncated\"}`,
			"    keep.me/annotation: preserved",
			"spec:",
			"  restartPolicy: Always",
		}, "\n")
		truncOutLines, truncFolded := distillK8sLines(strings.Split(truncatedYAML, "\n"))
		truncOut := strings.Join(truncOutLines, "\n")
		if truncFolded == 0 || !strings.Contains(truncOut, "keep.me/annotation: preserved") || !strings.Contains(truncOut, "restartPolicy: Always") || strings.Contains(truncOut, `\"truncated\"`) {
			t.Fatalf("truncated quoted last-applied-configuration mishandled (folded=%d):\n%s", truncFolded, truncOut)
		}
	})
}
