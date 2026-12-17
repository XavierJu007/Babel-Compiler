package compression

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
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
