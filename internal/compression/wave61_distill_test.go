package compression

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func assertDistillIdempotent(t *testing.T, name, out, mode string) {
	t.Helper()
	out2, _, _, ch2 := DistillToolResultWithOptions(out, nil, DistillOptions{Mode: mode, MinRunes: -1})
	if ch2 || out2 != out {
		t.Fatalf("%s: DistillToolResultWithOptions not idempotent (mode=%q ch2=%v)\nfirst:\n%s\nsecond:\n%s", name, mode, ch2, out, out2)
	}
}

func TestWave61StrictModeRequiredGuardParity(t *testing.T) {
	t.Run("strict_param_preserves_root_and_nested_empty_required", func(t *testing.T) {
		schema := map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []any{},
			"deprecated":           false,
			"description":          "",
			"$defs":                map[string]any{},
			"properties": map[string]any{
				"nested": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties":           map[string]any{},
					"required":             []any{},
					"readOnly":             false,
				},
			},
		}

		if !HasPrunableJSONSchemaWithStrict(schema, false, true) {
			t.Fatalf("expected strict schema with deprecated/description/readOnly to report prunable")
		}
		if !CompactJSONSchemaLosslessWithStrict(schema, false, true) {
			t.Fatalf("expected strict schema compaction to prune zero-semantics boilerplate")
		}
		if _, ok := schema["deprecated"]; ok {
			t.Fatalf("expected deprecated=false pruned under strict mode")
		}
		if _, ok := schema["description"]; ok {
			t.Fatalf("expected empty description pruned under strict mode")
		}
		if reqs, ok := schema["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("strict mode deleted or mutated root required: %#v", schema["required"])
		}
		nested := schema["properties"].(map[string]any)["nested"].(map[string]any)
		if _, ok := nested["readOnly"]; ok {
			t.Fatalf("expected nested readOnly=false pruned under strict mode")
		}
		if reqs, ok := nested["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("strict mode deleted or mutated nested required: %#v", nested["required"])
		}
		if HasPrunableJSONSchemaWithStrict(schema, false, true) {
			t.Fatalf("expected strict schema to be clean on second pass (only required:[] left)")
		}
		if CompactJSONSchemaLosslessWithStrict(schema, false, true) {
			t.Fatalf("expected strict schema compaction to be idempotent on second pass")
		}
	})

	t.Run("strict_true_only_empty_required_is_noop", func(t *testing.T) {
		zeroArgStrict := map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"required":             []any{},
			"additionalProperties": false,
		}
		if HasPrunableJSONSchemaWithStrict(zeroArgStrict, true, true) {
			t.Fatalf("expected pure strict zero-arg schema to not be prunable")
		}
		if CompactJSONSchemaLosslessWithStrict(zeroArgStrict, true, true) {
			t.Fatalf("expected pure strict zero-arg schema to not mutate")
		}
		if reqs, ok := zeroArgStrict["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("required:[] lost on strict zero-arg schema: %#v", zeroArgStrict)
		}
	})

	t.Run("inline_strict_true_on_node_propagates_to_descendants", func(t *testing.T) {
		schema := map[string]any{
			"strict":               true,
			"type":                 "object",
			"additionalProperties": false,
			"required":             []any{},
			"properties": map[string]any{
				"child": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties":           map[string]any{},
					"required":             []any{},
				},
			},
		}
		if HasPrunableJSONSchema(schema) {
			t.Fatalf("expected HasPrunableJSONSchema to respect node strict:true")
		}
		if CompactJSONSchemaLossless(schema) {
			t.Fatalf("expected CompactJSONSchemaLossless to preserve required:[] when strict:true")
		}
		if reqs, ok := schema["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("root required:[] deleted despite strict:true")
		}
		child := schema["properties"].(map[string]any)["child"].(map[string]any)
		if reqs, ok := child["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("child required:[] deleted despite ancestor strict:true")
		}
	})

	t.Run("non_strict_schema_still_prunes_empty_required", func(t *testing.T) {
		schema := map[string]any{
			"type":       "object",
			"properties": map[string]any{},
			"required":   []any{},
		}
		if !HasPrunableJSONSchemaWithStrict(schema, false, false) {
			t.Fatalf("expected non-strict empty required to remain prunable")
		}
		if !CompactJSONSchemaLosslessWithStrict(schema, false, false) {
			t.Fatalf("expected non-strict empty required to be pruned")
		}
		if _, exists := schema["required"]; exists {
			t.Fatalf("expected non-strict required:[] to be deleted")
		}
	})
}

func TestWave61JSONWrappedToolOutputDistillation(t *testing.T) {
	t.Run("single_line_shell_json_stays_valid_and_preserves_mid_fail", func(t *testing.T) {
		var stdout strings.Builder
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&stdout, "PASS TestAlphaSuite_%02d completed successfully in 0.01s\n", i)
		}
		stdout.WriteString("FAIL TargetTest: boom\n")
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&stdout, "PASS TestOmegaSuite_%02d completed successfully in 0.01s\n", i)
		}
		payloadBytes, err := json.Marshal(map[string]any{
			"exit_code": 1,
			"stdout":    stdout.String(),
			"stderr":    "",
		})
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		raw := string(payloadBytes)
		if strings.Contains(raw, "\n") {
			t.Fatalf("fixture must be single-line JSON")
		}

		out, origTok, compTok, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected JSON-wrapped shell output distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("distilled JSON output is syntactically invalid JSON:\n%s", out)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal distilled JSON failed: %v\n%s", err, out)
		}
		if ec, ok := parsed["exit_code"].(float64); !ok || int(ec) != 1 {
			t.Fatalf("expected exit_code=1 preserved, got %#v", parsed["exit_code"])
		}
		gotStdout, _ := parsed["stdout"].(string)
		if !strings.Contains(gotStdout, "FAIL TargetTest: boom") {
			t.Fatalf("distilled JSON stdout dropped mid-output failure:\n%s", gotStdout)
		}
		assertDistillIdempotent(t, "single_line_shell_json", out, "epoch")
	})

	t.Run("single_line_shell_json_few_long_lines_preserves_fail", func(t *testing.T) {
		longPassA := "PASS " + strings.Repeat("alpha_check_ok_", 90)
		longPassZ := "PASS " + strings.Repeat("omega_check_ok_", 90)
		stdout := longPassA + "\nFAIL TargetTest: boom\n" + longPassZ
		payloadBytes, _ := json.Marshal(map[string]any{
			"exit_code": 1,
			"stdout":    stdout,
			"stderr":    "",
		})
		raw := string(payloadBytes)

		out, origTok, compTok, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected distillation on few-long-line JSON stdout: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("output must remain valid JSON:\n%s", out)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		if got, _ := parsed["stdout"].(string); !strings.Contains(got, "FAIL TargetTest: boom") {
			t.Fatalf("expected FAIL TargetTest: boom preserved:\n%s", got)
		}
		assertDistillIdempotent(t, "single_line_shell_json_few_long_lines", out, "epoch")
	})

	t.Run("mcp_content_text_wrapper_and_nested_json", func(t *testing.T) {
		var diff strings.Builder
		diff.WriteString("diff --git a/internal/server.go b/internal/server.go\n")
		diff.WriteString("index 1111111..2222222 100644\n")
		diff.WriteString("--- a/internal/server.go\n+++ b/internal/server.go\n")
		diff.WriteString("@@ -10,45 +10,45 @@ func serve() {\n")
		for i := 0; i < 40; i++ {
			fmt.Fprintf(&diff, " \tctxVal%02d := computeStableContextLine(%d)\n", i, i)
		}
		diff.WriteString("-\toldCall()\n+\tnewCall()\n")
		for i := 0; i < 20; i++ {
			fmt.Fprintf(&diff, " \tpostVal%02d := finishStableContextLine(%d)\n", i, i)
		}
		mcpBytes, _ := json.Marshal(map[string]any{
			"isError": false,
			"content": []any{
				map[string]any{"type": "text", "text": diff.String()},
			},
		})
		out, origTok, compTok, changed := DistillToolResultDeterministic(string(mcpBytes), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected MCP JSON-wrapped git diff distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("distilled MCP JSON is invalid:\n%s", out)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal MCP JSON: %v", err)
		}
		txt := parsed["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, "-\toldCall()") || !strings.Contains(txt, "+\tnewCall()") {
			t.Fatalf("MCP git diff lost +/- changes:\n%s", txt)
		}
		assertDistillIdempotent(t, "mcp_content_git_diff", out, "epoch")

		// Nested JSON inside MCP text field.
		var innerOut strings.Builder
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&innerOut, "=== RUN   TestNestedIntegrationPipelineCase_%02d\n--- PASS: TestNestedIntegrationPipelineCase_%02d (0.00s)\n", i, i)
		}
		innerOut.WriteString("=== RUN   TestNestedBoom\n    nested_test.go:19: assert failed\n--- FAIL: TestNestedBoom (0.01s)\n")
		innerJSON, _ := json.Marshal(map[string]any{"exit_code": 1, "stdout": innerOut.String()})
		outerJSON, _ := json.Marshal(map[string]any{
			"content": []any{map[string]any{"type": "text", "text": string(innerJSON)}},
		})
		nOut, nOrig, nComp, nChanged := DistillToolResultDeterministic(string(outerJSON), "epoch", nil)
		if !nChanged || nComp >= nOrig || !json.Valid([]byte(nOut)) {
			t.Fatalf("expected nested MCP JSON distillation: changed=%v %d->%d valid=%v", nChanged, nOrig, nComp, json.Valid([]byte(nOut)))
		}
		var outerParsed map[string]any
		_ = json.Unmarshal([]byte(nOut), &outerParsed)
		innerStr := outerParsed["content"].([]any)[0].(map[string]any)["text"].(string)
		if !json.Valid([]byte(innerStr)) || !strings.Contains(innerStr, "TestNestedBoom") {
			t.Fatalf("nested JSON string invalid or missing failure:\n%s", innerStr)
		}
		assertDistillIdempotent(t, "mcp_nested_json", nOut, "epoch")
	})

	t.Run("fail_closed_intact_json_never_mid_sliced", func(t *testing.T) {
		obj := make(map[string]any, 80)
		for i := 0; i < 80; i++ {
			obj[fmt.Sprintf("field_%03d", i)] = fmt.Sprintf("short_unique_value_payload_%03d_keep_me", i)
		}
		rawBytes, _ := json.Marshal(obj)
		raw := string(rawBytes)
		if len(raw) < 2500 {
			t.Fatalf("expected >2500 byte single-line JSON fixture, got %d", len(raw))
		}
		out, _, _, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if changed || out != raw {
			t.Fatalf("expected fail-closed intact JSON with no mid-slicing: changed=%v valid=%v\n%s", changed, json.Valid([]byte(out)), out)
		}
		if !json.Valid([]byte(out)) || strings.Contains(out, "已折叠中间") {
			t.Fatalf("valid JSON was corrupted by mid-slicing:\n%s", out)
		}
	})
}

func TestWave61ModernCodingAgentDistillerPack(t *testing.T) {
	t.Run("buildkit_run_step_body_folding_no_early_return", func(t *testing.T) {
		var sb strings.Builder
		for s := 1; s <= 6; s++ {
			fmt.Fprintf(&sb, "#%d [builder %d/8] COPY pkg/m%02d ./pkg/m%02d\n#%d CACHED\n", s, s, s, s, s)
		}
		sb.WriteString("#12 [builder 7/8] RUN apt-get update && apt-get install -y build-essential && npm ci\n")
		for i := 1; i <= 80; i++ {
			fmt.Fprintf(&sb, "#12 %.3f Get:%d http://deb.debian.org/debian bookworm/main amd64 pkg-%03d amd64 1.%d.0 [124 kB]\n", float64(i)*0.05, i, i, i)
		}
		for i := 1; i <= 60; i++ {
			fmt.Fprintf(&sb, "#12 %.3f Preparing to unpack .../pkg-%03d_1.%d.0_amd64.deb ...\n", 5.0+float64(i)*0.05, i, i)
			fmt.Fprintf(&sb, "#12 %.3f Unpacking pkg-%03d (1.%d.0) ...\n", 5.02+float64(i)*0.05, i, i)
		}
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&sb, "#12 %.3f npm warn deprecated legacy-dep-%02d@1.0.0: no longer supported\n", 10.0+float64(i)*0.02, i)
		}
		sb.WriteString("#12 14.821 npm ERR! code ERESOLVE\n")
		sb.WriteString("#12 14.822 ERROR: process \"/bin/sh -c npm ci\" did not complete successfully: exit code: 1\n")
		sb.WriteString("#12 DONE 14.9s\n")

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok*100 > origTok*40 {
			t.Fatalf("expected strong BuildKit RUN body compression (<=40%% of orig): changed=%v %d->%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"BuildKit step lines",
			"BuildKit #12 step body lines",
			"#12 [builder 7/8] RUN apt-get update",
			"#12 14.821 npm ERR! code ERESOLVE",
			"exit code: 1",
			"#12 DONE 14.9s",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("BuildKit RUN body output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "buildkit_run_body", out, "epoch")
	})

	t.Run("ruff_check_folds_code_frames_and_keeps_every_location", func(t *testing.T) {
		var sb strings.Builder
		for i := 1; i <= 14; i++ {
			code := "F401"
			msg := fmt.Sprintf("[*] `mod_%02d` imported but unused", i)
			help := fmt.Sprintf("Remove unused import: `mod_%02d`", i)
			if i > 10 {
				code = "E501"
				msg = fmt.Sprintf("Line too long (%d > 88)", 100+i)
				help = "Wrap long line"
			}
			fmt.Fprintf(&sb, "src/pkg/file_%02d.py:%d:8: %s %s\n", i, i*10, code, msg)
			sb.WriteString("   |\n")
			fmt.Fprintf(&sb, "%2d | import json\n", i*10-1)
			fmt.Fprintf(&sb, "%2d | import mod_%02d\n", i*10, i)
			fmt.Fprintf(&sb, "   |        ^^^^^^ %s\n", code)
			sb.WriteString("   |\n")
			fmt.Fprintf(&sb, "   = help: %s\n\n", help)
		}
		sb.WriteString("Found 14 errors.\n[*] 10 fixable with the `--fix` option.\n")

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected ruff check distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !strings.Contains(out, "Ruff code-frame/help lines") {
			t.Fatalf("expected Ruff fold summary marker:\n%s", out)
		}
		for i := 1; i <= 14; i++ {
			loc := fmt.Sprintf("src/pkg/file_%02d.py:%d:8:", i, i*10)
			if !strings.Contains(out, loc) {
				t.Fatalf("ruff output lost location %q:\n%s", loc, out)
			}
		}
		for _, want := range []string{"F401", "E501", "Found 14 errors."} {
			if !strings.Contains(out, want) {
				t.Fatalf("ruff output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "ruff_check", out, "epoch")

		// Format B (Ruff 0.10+): RULE msg + " --> file:line:col" + code frame.
		var fmtB strings.Builder
		for i := 1; i <= 14; i++ {
			fmt.Fprintf(&fmtB, "F401 [*] `helper_%02d` imported but unused\n", i)
			fmt.Fprintf(&fmtB, " --> src/mod/unit_%02d.py:%d:8\n", i, i*5)
			fmtB.WriteString("  |\n")
			fmt.Fprintf(&fmtB, "%2d | import helper_%02d\n", i*5, i)
			fmtB.WriteString("  |        ^^^^^^^^^\n  |\n")
			fmt.Fprintf(&fmtB, "  = help: Remove unused import: `helper_%02d`\n\n", i)
		}
		fmtB.WriteString("Found 14 errors.\n")
		outB, origB, compB, chB := DistillToolResultDeterministic(fmtB.String(), "epoch", nil)
		if !chB || compB >= origB || !strings.Contains(outB, "Ruff code-frame/help lines") {
			t.Fatalf("expected ruff Format B distillation: ch=%v %d->%d\n%s", chB, origB, compB, outB)
		}
		for i := 1; i <= 14; i++ {
			wantLoc := fmt.Sprintf("src/mod/unit_%02d.py:%d:8", i, i*5)
			if !strings.Contains(outB, wantLoc) {
				t.Fatalf("ruff Format B lost location %q:\n%s", wantLoc, outB)
			}
		}
		assertDistillIdempotent(t, "ruff_check_format_b", outB, "epoch")
	})

	t.Run("biome_check_folds_frames_and_keeps_every_diagnostic", func(t *testing.T) {
		var sb strings.Builder
		bar := strings.Repeat("━", 50)
		for i := 1; i <= 8; i++ {
			rule := "lint/style/useConst"
			msg := fmt.Sprintf("  ! This let declares a variable `v%02d` that is only assigned once.", i)
			if i > 5 {
				rule = "lint/suspicious/noExplicitAny"
				msg = fmt.Sprintf("  × Unexpected any on handler %02d. Specify a different type.", i)
			}
			fmt.Fprintf(&sb, "src/ui/Comp%02d.tsx:%d:7 %s  FIXABLE  %s\n\n", i, 10+i, rule, bar)
			sb.WriteString(msg + "\n\n")
			fmt.Fprintf(&sb, "    %d │ export function Comp%02d() {\n", 9+i, i)
			fmt.Fprintf(&sb, "  > %d │   let v%02d = 0;\n", 10+i, i)
			sb.WriteString("       │       ^^^\n")
			fmt.Fprintf(&sb, "    %d │   return v%02d;\n\n", 11+i, i)
			sb.WriteString("  i Safe fix: Use const instead.\n\n")
			fmt.Fprintf(&sb, "    %d    │ -   let v%02d = 0;\n", 10+i, i)
			fmt.Fprintf(&sb, "       %d │ +   const v%02d = 0;\n\n", 10+i, i)
		}
		sb.WriteString("Checked 42 files in 18ms. No fixes applied.\nFound 8 errors.\n")

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected biome check distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !strings.Contains(out, "Biome code-frame/explanation lines") {
			t.Fatalf("expected Biome fold marker:\n%s", out)
		}
		for i := 1; i <= 8; i++ {
			loc := fmt.Sprintf("src/ui/Comp%02d.tsx:%d:7", i, 10+i)
			if !strings.Contains(out, loc) {
				t.Fatalf("biome output lost location %q:\n%s", loc, out)
			}
		}
		for _, want := range []string{"lint/style/useConst", "lint/suspicious/noExplicitAny", "Checked 42 files", "Found 8 errors."} {
			if !strings.Contains(out, want) {
				t.Fatalf("biome output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "biome_check", out, "epoch")
	})

	t.Run("golangci_lint_groups_cross_file_rules_and_keeps_distinct", func(t *testing.T) {
		var sb strings.Builder
		for i := 1; i <= 18; i++ {
			fmt.Fprintf(&sb, "internal/pkg%02d/handler.go:%d:15: Error return value of `conn%02d.Close` is not checked (errcheck)\n", i, 20+i, i)
		}
		for i := 1; i <= 8; i++ {
			fmt.Fprintf(&sb, "internal/api/route_%02d.go:%d:2: SA1019: strings.Title has been deprecated since Go 1.18 (staticcheck)\n", i, 40+i)
		}
		sb.WriteString("internal/api/auth.go:99:2: SA4006: this value of tok is never used (staticcheck)\n")
		sb.WriteString("internal/store/db.go:12:6: exported func OpenDB should have comment (revive)\n")
		sb.WriteString("28 issues:\n* errcheck: 18\n* staticcheck: 9\n* revive: 1\n")

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected golangci-lint distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"(errcheck) findings",
			"(18 total)",
			"(staticcheck SA1019) findings",
			"(8 total)",
			"SA4006: this value of tok is never used (staticcheck)",
			"exported func OpenDB should have comment (revive)",
			"* errcheck: 18",
			"* staticcheck: 9",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("golangci-lint output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "golangci_lint", out, "epoch")
	})

	t.Run("uv_yarn_berry_and_bun_install_progress_folding", func(t *testing.T) {
		// uv
		var uv strings.Builder
		uv.WriteString("Resolved 60 packages in 1.24s\nPrepared 60 packages in 2.10s\nInstalled 60 packages in 145ms\n")
		for i := 1; i <= 60; i++ {
			fmt.Fprintf(&uv, " + python-service-lib-%02d==1.%d.0\n", i, i)
		}
		uv.WriteString("warning: `virtual-env` uses legacy resolver settings\n")
		uvOut, uvOrig, uvComp, uvCh := DistillToolResultDeterministic(uv.String(), "epoch", nil)
		if !uvCh || uvComp >= uvOrig {
			t.Fatalf("expected uv distillation: ch=%v %d->%d", uvCh, uvOrig, uvComp)
		}
		for _, want := range []string{"uv install steps", "Resolved 60 packages in 1.24s", "Installed 60 packages in 145ms", "warning: `virtual-env`"} {
			if !strings.Contains(uvOut, want) {
				t.Fatalf("uv output missing %q:\n%s", want, uvOut)
			}
		}
		assertDistillIdempotent(t, "uv_install", uvOut, "epoch")

		// yarn Berry
		var yarn strings.Builder
		yarn.WriteString("➤ YN0000: ┌ Fetch step\n")
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&yarn, "➤ YN0013: │ @acme/module-%02d@npm:2.%d.0 can't be found in the cache and will be fetched from the remote registry\n", i, i)
		}
		yarn.WriteString("➤ YN0002: │ my-app@workspace:. doesn't provide react (p12345), requested by ui-kit\n")
		yarn.WriteString("➤ YN0000: · Done with warnings in 6s 730ms\n")
		yOut, yOrig, yComp, yCh := DistillToolResultDeterministic(yarn.String(), "epoch", nil)
		if !yCh || yComp >= yOrig {
			t.Fatalf("expected yarn Berry distillation: ch=%v %d->%d", yCh, yOrig, yComp)
		}
		for _, want := range []string{"yarn install steps", "YN0002:", "Done with warnings in 6s 730ms"} {
			if !strings.Contains(yOut, want) {
				t.Fatalf("yarn Berry output missing %q:\n%s", want, yOut)
			}
		}
		assertDistillIdempotent(t, "yarn_berry", yOut, "epoch")

		// bun install
		var bun strings.Builder
		bun.WriteString("bun install v1.1.38 (bf2f153f)\nResolving dependencies\nSaved lockfile\n")
		for i := 1; i <= 75; i++ {
			fmt.Fprintf(&bun, "+ @types/pkg-component-runtime-%02d@22.%d.0\n", i, i)
		}
		bun.WriteString("warn: peer dependency mismatch on react\n")
		bun.WriteString("75 packages installed [1.24s]\n")
		bOut, bOrig, bComp, bCh := DistillToolResultDeterministic(bun.String(), "epoch", nil)
		if !bCh || bComp >= bOrig {
			t.Fatalf("expected bun install distillation: ch=%v %d->%d", bCh, bOrig, bComp)
		}
		for _, want := range []string{"bun install steps", "warn: peer dependency mismatch", "75 packages installed [1.24s]"} {
			if !strings.Contains(bOut, want) {
				t.Fatalf("bun install output missing %q:\n%s", want, bOut)
			}
		}
		assertDistillIdempotent(t, "bun_install", bOut, "epoch")
	})

	t.Run("git_status_preserves_branch_conflicts_and_folds_lists", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("On branch feat/wave-61\n")
		sb.WriteString("Your branch is ahead of 'origin/main' by 3 commits.\n\n")
		sb.WriteString("Unmerged paths:\n")
		sb.WriteString("  (use \"git add <file>...\" to mark resolution)\n")
		sb.WriteString("\tboth modified:   internal/compression/distill.go\n")
		sb.WriteString("\tboth added:      internal/compression/conflict_new.go\n\n")
		sb.WriteString("Changes to be committed:\n")
		for i := 1; i <= 18; i++ {
			fmt.Fprintf(&sb, "\tmodified:   pkg/staged/service_handler_%02d.go\n", i)
		}
		sb.WriteString("\nChanges not staged for commit:\n")
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&sb, "\tmodified:   pkg/unstaged/worker_pipeline_%02d.go\n", i)
		}
		sb.WriteString("\nUntracked files:\n")
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&sb, "\ttmp/generated_artifact_report_%02d.json\n", i)
		}

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected git status distillation: ch=%v %d->%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"On branch feat/wave-61",
			"ahead of 'origin/main' by 3 commits",
			"Unmerged paths:",
			"both modified:   internal/compression/distill.go",
			"both added:      internal/compression/conflict_new.go",
			"Changes to be committed:",
			"Changes not staged for commit:",
			"Untracked files:",
			"18 total",
			"35 total",
			"service_handler_01.go",
			"service_handler_18.go",
			"worker_pipeline_01.go",
			"worker_pipeline_35.go",
			"generated_artifact_report_01.json",
			"generated_artifact_report_35.json",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("git status output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "git_status_long", out, "epoch")

		// Short porcelain `git status -sb` with conflicts + repeated modified/untracked files.
		var sbShort strings.Builder
		sbShort.WriteString("## feat/wave-61...origin/main [ahead 2]\n")
		sbShort.WriteString("UU internal/compression/distill.go\n")
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&sbShort, " M internal/pkg/service_component_%02d.go\n", i)
		}
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&sbShort, "?? tmp/scratch_generated_output_%02d.json\n", i)
		}
		sOut, sOrig, sComp, sCh := DistillToolResultDeterministic(sbShort.String(), "epoch", nil)
		if !sCh || sComp >= sOrig {
			t.Fatalf("expected porcelain git status distillation: ch=%v %d->%d", sCh, sOrig, sComp)
		}
		for _, want := range []string{"## feat/wave-61...origin/main [ahead 2]", "UU internal/compression/distill.go", "35 total"} {
			if !strings.Contains(sOut, want) {
				t.Fatalf("porcelain git status missing %q:\n%s", want, sOut)
			}
		}
		assertDistillIdempotent(t, "git_status_porcelain", sOut, "epoch")
	})

	t.Run("git_log_compacts_whole_commits_never_mid_header", func(t *testing.T) {
		var sb strings.Builder
		for i := 1; i <= 35; i++ {
			hash := fmt.Sprintf("%08xabcdef1234567890abcdef1234567890", i)
			dec := ""
			if i == 1 {
				dec = " (HEAD -> main, origin/main)"
			}
			fmt.Fprintf(&sb, "commit %s%s\n", hash, dec)
			fmt.Fprintf(&sb, "Author: Engineer %02d <eng%02d@example.com>\n", i, i)
			fmt.Fprintf(&sb, "Date:   Thu Dec 24 %02d:00:00 2026 -0800\n\n", i%24)
			fmt.Fprintf(&sb, "    feat(core): implement milestone change #%02d\n\n", i)
			fmt.Fprintf(&sb, "    Extended description explaining commit #%02d in verbose multi-line detail\n", i)
			fmt.Fprintf(&sb, "    spanning another line of context for commit #%02d.\n\n", i)
		}

		out, origTok, compTok, changed := DistillToolResultDeterministic(sb.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected git log distillation: ch=%v %d->%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"00000001ab",
			"(HEAD -> main, origin/main)",
			"implement milestone change #01",
			"implement milestone change #03",
			"implement milestone change #04",
			"implement milestone change #35",
			"Babel folded 18 older commits",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("git log output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "git_log_multiline", out, "epoch")

		// git log --oneline
		var oneline strings.Builder
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&oneline, "%07x feat(mod%02d): add structured handler for pipeline stage %02d\n", 0x1000000+i, i, i)
		}
		olOut, olOrig, olComp, olCh := DistillToolResultDeterministic(oneline.String(), "epoch", nil)
		if !olCh || olComp >= olOrig {
			t.Fatalf("expected git log --oneline distillation: ch=%v %d->%d", olCh, olOrig, olComp)
		}
		for _, want := range []string{"1000001", "1000008", "100002d", "Babel folded 33 commits"} {
			if !strings.Contains(olOut, want) {
				t.Fatalf("git log --oneline output missing %q:\n%s", want, olOut)
			}
		}
		assertDistillIdempotent(t, "git_log_oneline", olOut, "epoch")

		// Negative guard: docker ps columnar table with 12-hex container IDs must NOT match git log.
		var dockerPS strings.Builder
		dockerPS.WriteString("CONTAINER ID   IMAGE                        COMMAND                  CREATED        STATUS                    PORTS                    NAMES\n")
		for i := 0; i < 30; i++ {
			status := "Up 2 days (healthy)      "
			if i == 15 {
				status = "Exited (137) 5 mins ago  "
			}
			fmt.Fprintf(&dockerPS, "a1b2c3d4e%03d   ghcr.io/acme/svc:v1.2.%02d     \"/app/server --run\"      2 days ago     %s 0.0.0.0:8080->8080/tcp   acme-svc-%02d\n", i, i, status, i)
		}
		if looksLikeGitLog(dockerPS.String()) {
			t.Fatalf("looksLikeGitLog falsely matched docker ps columnar output")
		}
	})

	t.Run("terraform_plan_folds_known_after_apply_and_preserves_changes", func(t *testing.T) {
		var tf strings.Builder
		tf.WriteString("Terraform will perform the following actions:\n\n")
		tf.WriteString("  # aws_instance.web will be created\n")
		tf.WriteString("  + resource \"aws_instance\" \"web\" {\n")
		tf.WriteString("      + ami = \"ami-0c55b159cbfafe1f0\"\n")
		for i := 1; i <= 45; i++ {
			fmt.Fprintf(&tf, "      + computed_attribute_field_%02d = (known after apply)\n", i)
		}
		tf.WriteString("    }\n\n")
		tf.WriteString("  # aws_db_instance.main must be replaced\n")
		tf.WriteString("-/+ resource \"aws_db_instance\" \"main\" {\n")
		tf.WriteString("      ~ engine_version = \"15.4\" -> \"16.1\" # forces replacement\n")
		tf.WriteString("      - snapshot_id    = \"snap-12345\" -> null\n")
		tf.WriteString("    }\n\n")
		tf.WriteString("Warning: Deprecated provider setting in prod\n")
		tf.WriteString("Plan: 2 to add, 0 to change, 1 to destroy.\n")

		out, origTok, compTok, changed := DistillToolResultDeterministic(tf.String(), "epoch", nil)
		if !changed || compTok >= origTok {
			t.Fatalf("expected Terraform plan distillation: ch=%v %d->%d", changed, origTok, compTok)
		}
		for _, want := range []string{
			"Terraform (known after apply) attributes (45 total)",
			`+ ami = "ami-0c55b159cbfafe1f0"`,
			"# aws_db_instance.main must be replaced",
			`~ engine_version = "15.4" -> "16.1" # forces replacement`,
			`- snapshot_id    = "snap-12345" -> null`,
			"Warning: Deprecated provider setting in prod",
			"Plan: 2 to add, 0 to change, 1 to destroy.",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("Terraform plan output missing %q:\n%s", want, out)
			}
		}
		assertDistillIdempotent(t, "terraform_plan", out, "epoch")
	})
}

func TestWave61ContextXMLCrossTurnDedup(t *testing.T) {
	reminder := "<system-reminder>\n" +
		"Whenever you read files or execute commands in this repository, verify every change with unit tests, " +
		"avoid modifying unrelated paths, preserve strict wire-protocol compatibility, and keep prompt-cache prefixes immutable.\n" +
		"</system-reminder>"
	envCtx := "<environment_context>\n" +
		"  <cwd>/workspace/babel-compiler</cwd>\n" +
		"  <approval_policy>on-request</approval_policy>\n" +
		"  <sandbox_mode>workspace-write</sandbox_mode>\n" +
		"  <network_access>restricted</network_access>\n" +
		"  <shell>zsh</shell>\n" +
		"</environment_context>"

	t.Run("non_epoch_dedups_system_reminder_and_env_context_keeping_newest_verbatim", func(t *testing.T) {
		turns := []CodeBlockTurn{
			{Text: "Tool output 1.\n\n" + reminder + "\n\n" + envCtx, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: "Tool output 2.\n\n" + reminder + "\n\n" + envCtx, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		res := DeduplicateCodeBlocksAcrossTurns(turns, false)
		rw0, ok := res.Rewritten[0]
		if !ok {
			t.Fatalf("expected older mutable turn 0 to be rewritten")
		}
		if _, mutatedLatest := res.Rewritten[1]; mutatedLatest {
			t.Fatalf("expected immutable newest turn 1 to remain verbatim")
		}
		if !res.UsedAsAnchor[1] {
			t.Fatalf("expected turn 1 recorded as anchor")
		}
		for _, want := range []string{
			"Tool output 1.",
			"[Babel deduplicated identical <system-reminder> (sha256:",
			"[Babel deduplicated identical <environment_context> (sha256:",
			"chars)]",
		} {
			if !strings.Contains(rw0, want) {
				t.Fatalf("rewritten turn 0 missing %q:\n%s", want, rw0)
			}
		}
		if strings.Contains(rw0, "</system-reminder>") || strings.Contains(rw0, "</environment_context>") {
			t.Fatalf("expected duplicated XML blocks fully replaced:\n%s", rw0)
		}
		// Idempotent on second pass.
		turns2 := []CodeBlockTurn{
			{Text: rw0, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			turns[1],
		}
		res2 := DeduplicateCodeBlocksAcrossTurns(turns2, false)
		if len(res2.Rewritten) != 0 {
			t.Fatalf("expected idempotent second pass, got %v", res2.Rewritten)
		}
	})

	t.Run("cache_prefix_immutable_anchor_and_epoch_stability", func(t *testing.T) {
		// Immutable cached prefix turn 0 stays verbatim; later mutable turn 1 folds backward to it.
		turnsCached := []CodeBlockTurn{
			{Text: "Cached prefix.\n" + reminder, TurnIndex: 1, SlotGroup: 1, Mutable: false, ImmutableAnchorOnly: true},
			{Text: "Later turn.\n" + reminder, TurnIndex: 2, SlotGroup: 2, Mutable: true},
		}
		resCached := DeduplicateCodeBlocksAcrossTurns(turnsCached, false)
		if _, mutatedPrefix := resCached.Rewritten[0]; mutatedPrefix {
			t.Fatalf("cache-protected prefix turn 0 must NEVER be rewritten")
		}
		if rw1, ok := resCached.Rewritten[1]; !ok || !strings.Contains(rw1, "[Babel deduplicated identical <system-reminder>") {
			t.Fatalf("expected later mutable turn 1 deduplicated against cached prefix, got ok=%v rw=%q", ok, rw1)
		}

		// Epoch stability: Epoch 1 output must remain byte-identical when Epoch 2 is appended.
		ep1Only := []CodeBlockTurn{
			{Text: "Epoch1 turn1\n" + envCtx, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
			{Text: "Uncommitted recent\n" + envCtx, TurnIndex: 2, SlotGroup: 2, Mutable: false, Epoch: 0},
		}
		resEp1 := DeduplicateCodeBlocksAcrossTurns(ep1Only, true)
		ep1And2 := []CodeBlockTurn{
			{Text: "Epoch1 turn1\n" + envCtx, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
			{Text: "Epoch2 turn2\n" + envCtx, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 2},
			{Text: "Uncommitted recent\n" + envCtx, TurnIndex: 3, SlotGroup: 3, Mutable: false, Epoch: 0},
		}
		resEp1And2 := DeduplicateCodeBlocksAcrossTurns(ep1And2, true)
		if resEp1.Rewritten[0] != resEp1And2.Rewritten[0] {
			t.Fatalf("epoch 1 prefix drifted when epoch 2 was appended: %q vs %q", resEp1.Rewritten[0], resEp1And2.Rewritten[0])
		}
		if rwEp2, ok := resEp1And2.Rewritten[1]; !ok || !strings.Contains(rwEp2, "[Babel deduplicated identical <environment_context>") {
			t.Fatalf("expected epoch 2 duplicate folded against committed epoch 1 anchor, got ok=%v rw=%q", ok, rwEp2)
		}
	})

	t.Run("single_occurrence_short_unclosed_nested_and_misnested_safety", func(t *testing.T) {
		// 1. Single occurrence -> zero modification.
		single := []CodeBlockTurn{
			{Text: "Only once.\n" + reminder, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: "Unrelated output without tags.", TurnIndex: 2, SlotGroup: 2, Mutable: true},
		}
		if res := DeduplicateCodeBlocksAcrossTurns(single, false); len(res.Rewritten) != 0 {
			t.Fatalf("single occurrence must not be modified: %v", res.Rewritten)
		}

		// 2. Short block (< 200 runes) -> zero modification.
		short := "<system-reminder>too short reminder</system-reminder>"
		if res := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: short, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: short, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}, false); len(res.Rewritten) != 0 {
			t.Fatalf("short XML tag block (<200 runes) must not be modified")
		}

		// 3. Unclosed tag -> zero corruption/modification.
		unclosed := "<system-reminder>\n" + strings.Repeat("unclosed reminder payload ", 15)
		if res := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: unclosed, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: unclosed, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}, false); len(res.Rewritten) != 0 {
			t.Fatalf("unclosed XML tag must not be modified")
		}

		// 4. Misnested tags -> zero corruption/modification.
		misnested := "<system-reminder>" + strings.Repeat("a", 120) + "<environment_context>" + strings.Repeat("b", 120) + "</system-reminder></environment_context>"
		if res := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: misnested, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: misnested, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}, false); len(res.Rewritten) != 0 {
			t.Fatalf("misnested XML tags must not be modified")
		}

		// 5. Balanced nested same tag -> deduplicated intact as ONE outer block, no inner corruption.
		nested := "<system-reminder>outer header " + strings.Repeat("x", 100) +
			"<system-reminder>inner note " + strings.Repeat("y", 100) + "</system-reminder>" +
			" outer tail</system-reminder>"
		resNested := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: "P1\n" + nested + "\nS1", TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: "P2\n" + nested + "\nS2", TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}, false)
		rwNested, ok := resNested.Rewritten[0]
		if !ok || !strings.HasPrefix(rwNested, "P1\n[Babel deduplicated identical <system-reminder>") || !strings.HasSuffix(rwNested, "\nS1") {
			t.Fatalf("balanced nested XML block was not cleanly replaced as a single unit: ok=%v rw=%q", ok, rwNested)
		}
		if strings.Contains(rwNested, "</system-reminder>") {
			t.Fatalf("balanced nested XML replacement left stray closing tag: %q", rwNested)
		}

		// 6. XML block inside fenced code block is ignored by XML extractor (no false corruption).
		fencedXML := "```xml\n" + reminder + "\n```"
		if blks := extractContextXMLBlocks(fencedXML); len(blks) != 0 {
			t.Fatalf("expected fenced code XML example to be ignored by XML extractor, got %+v", blks)
		}

		// 7. Two distinct <system-reminder> blocks in the same turn: replacing one leaves the other intact & idempotent!
		otherReminder := "<system-reminder>\n" + strings.Repeat("distinct reminder body ", 15) + "\n</system-reminder>"
		twoTurns := []CodeBlockTurn{
			{Text: "Head\n" + reminder + "\nMid\n" + otherReminder + "\nTail", TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: "Second\n" + reminder, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		resTwo := DeduplicateCodeBlocksAcrossTurns(twoTurns, false)
		rwTwo, ok := resTwo.Rewritten[0]
		if !ok || !strings.Contains(rwTwo, "[Babel deduplicated identical <system-reminder>") || !strings.Contains(rwTwo, otherReminder) {
			t.Fatalf("expected only duplicated reminder replaced while keeping distinct reminder intact: ok=%v rw=%q", ok, rwTwo)
		}
		// Ensure second pass parses remaining real reminder cleanly and makes zero edits.
		resTwoAgain := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: rwTwo, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			twoTurns[1],
		}, false)
		if !reflect.DeepEqual(resTwoAgain.Rewritten, map[int]string{}) {
			t.Fatalf("expected zero edits on second pass with mixed backref + real reminder: %v", resTwoAgain.Rewritten)
		}

		// 8. Combined turn with BOTH repeated code block AND repeated <system-reminder> deduplicates cleanly.
		codeLines := makeSampleGoLines("Combined", 10)
		codeBlock := "## internal/combined.go\n" + formatNumberedBlock(1, "tab", codeLines)
		comboTurns := []CodeBlockTurn{
			{Text: codeBlock + "\n\n" + reminder, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: codeBlock + "\n\n" + reminder, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		resCombo := DeduplicateCodeBlocksAcrossTurns(comboTurns, false)
		rwCombo, ok := resCombo.Rewritten[0]
		if !ok || !strings.Contains(rwCombo, "[babel-ref: duplicate code block") || !strings.Contains(rwCombo, "[Babel deduplicated identical <system-reminder>") {
			t.Fatalf("expected combined code + XML dedup, got ok=%v rw=%q", ok, rwCombo)
		}
		resCombo2 := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: rwCombo, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			comboTurns[1],
		}, false)
		if len(resCombo2.Rewritten) != 0 {
			t.Fatalf("expected combined dedup to be idempotent: %v", resCombo2.Rewritten)
		}
	})
}

func TestWave61Verifier34Regressions(t *testing.T) {
	t.Run("json_7line_sub600_per_line_preserves_mid_fail", func(t *testing.T) {
		okLine := "ok " + strings.Repeat("healthy_check_", 29) // ~409 runes (<600)
		stdout := strings.Join([]string{
			okLine + "1",
			okLine + "2",
			okLine + "3",
			"FAIL TargetTest: boom",
			okLine + "4",
			okLine + "5",
			okLine + "6",
		}, "\n")
		rawBytes, _ := json.Marshal(map[string]any{
			"exit_code": 1,
			"stdout":    stdout,
			"stderr":    "",
		})
		raw := string(rawBytes)
		out, _, _, changed := DistillToolResultDeterministic(raw, "epoch", nil)
		if !json.Valid([]byte(out)) {
			t.Fatalf("output is not valid JSON:\n%s", out)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		gotStdout, _ := parsed["stdout"].(string)
		if !strings.Contains(gotStdout, "FAIL TargetTest: boom") {
			t.Fatalf("7-line JSON stdout dropped FAIL TargetTest: boom (changed=%v):\n%s", changed, gotStdout)
		}
		if changed {
			assertDistillIdempotent(t, "json_7line_sub600_fail", out, "epoch")
		}
	})

	t.Run("json_folded_array_item_preserves_mid_fail_stdout", func(t *testing.T) {
		var stdout strings.Builder
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&stdout, "PASS TestArrayCaseA_%02d ok in 0.01s\n", i)
		}
		stdout.WriteString("FAIL TargetArrayTest: boom\n")
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&stdout, "PASS TestArrayCaseZ_%02d ok in 0.01s\n", i)
		}
		items := []any{
			map[string]any{"id": 0, "exit_code": 1, "stdout": stdout.String()},
			map[string]any{"id": 1, "exit_code": 0, "stdout": "ok"},
			map[string]any{"id": 2, "exit_code": 0, "stdout": "ok"},
			map[string]any{"id": 3, "exit_code": 0, "stdout": "ok"},
			map[string]any{"id": 4, "exit_code": 0, "stdout": "ok"},
			map[string]any{"id": 5, "exit_code": 0, "stdout": "ok"},
		}
		rawBytes, _ := json.Marshal(items)
		out, origTok, compTok, changed := DistillToolResultDeterministic(string(rawBytes), "epoch", nil)
		if !changed || compTok >= origTok || !json.Valid([]byte(out)) {
			t.Fatalf("expected folded-array JSON distillation: changed=%v %d->%d valid=%v", changed, origTok, compTok, json.Valid([]byte(out)))
		}
		if !strings.Contains(out, "FAIL TargetArrayTest: boom") {
			t.Fatalf("folded JSON array item truncated away mid-output failure:\n%s", out)
		}
		assertDistillIdempotent(t, "json_folded_array_mid_fail", out, "epoch")
	})

	t.Run("ruff_60_diagnostics_and_biome_30_diagnostics_preserve_every_location", func(t *testing.T) {
		var ruff strings.Builder
		for i := 1; i <= 60; i++ {
			fmt.Fprintf(&ruff, "src/mod/f_%02d.py:%d:8: F401 [*] `u%02d` imported but unused\n", i, i*3, i)
			ruff.WriteString("  |\n")
			fmt.Fprintf(&ruff, "%d | import u%02d\n", i*3, i)
			ruff.WriteString("  |        ^^^\n  |\n  = help: Remove unused import\n\n")
		}
		ruff.WriteString("Found 60 errors.\n")
		rOut, rOrig, rComp, rCh := DistillToolResultDeterministic(ruff.String(), "epoch", nil)
		if !rCh || rComp >= rOrig {
			t.Fatalf("expected 60-diagnostic ruff distillation: ch=%v %d->%d", rCh, rOrig, rComp)
		}
		if strings.Contains(rOut, "... [omitted ") {
			t.Fatalf("Pass 4 omitted Ruff diagnostics:\n%s", rOut)
		}
		for i := 1; i <= 60; i++ {
			loc := fmt.Sprintf("src/mod/f_%02d.py:%d:8:", i, i*3)
			if !strings.Contains(rOut, loc) {
				t.Fatalf("60-diagnostic ruff dropped %q:\n%s", loc, rOut)
			}
		}
		assertDistillIdempotent(t, "ruff_60_diags", rOut, "epoch")

		var biome strings.Builder
		bar := strings.Repeat("━", 40)
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&biome, "src/ui/View%02d.tsx:%d:5 lint/style/useConst  FIXABLE  %s\n\n", i, i+10, bar)
			fmt.Fprintf(&biome, "  ! Variable v%02d is never reassigned.\n\n", i)
			fmt.Fprintf(&biome, "  > %d │   let v%02d = 1;\n", i+10, i)
			biome.WriteString("       │       ^^^\n\n  i Safe fix: Use const.\n\n")
			fmt.Fprintf(&biome, "    %d    │ -   let v%02d = 1;\n       %d │ +   const v%02d = 1;\n\n", i+10, i, i+10, i)
		}
		biome.WriteString("Checked 60 files in 22ms.\nFound 30 errors.\n")
		bOut, bOrig, bComp, bCh := DistillToolResultDeterministic(biome.String(), "epoch", nil)
		if !bCh || bComp >= bOrig {
			t.Fatalf("expected 30-diagnostic biome distillation: ch=%v %d->%d", bCh, bOrig, bComp)
		}
		if strings.Contains(bOut, "... [omitted ") {
			t.Fatalf("Pass 4 omitted Biome diagnostics:\n%s", bOut)
		}
		for i := 1; i <= 30; i++ {
			loc := fmt.Sprintf("src/ui/View%02d.tsx:%d:5", i, i+10)
			if !strings.Contains(bOut, loc) {
				t.Fatalf("30-diagnostic biome dropped %q:\n%s", loc, bOut)
			}
		}
		assertDistillIdempotent(t, "biome_30_diags", bOut, "epoch")
	})

	t.Run("buildkit_and_terraform_unconditional_preservation_under_fallback", func(t *testing.T) {
		// BuildKit fallback: 6 cached steps + many small interleaved non-cached step lines + critical DONE & exit status 2.
		var bk strings.Builder
		for s := 1; s <= 6; s++ {
			fmt.Fprintf(&bk, "#%d [stage %d/30] COPY f%02d .\n#%d CACHED\n", s, s, s, s)
		}
		for s := 10; s <= 40; s++ {
			fmt.Fprintf(&bk, "#%d [stage %d/40] RUN step_%02d\n", s, s, s)
			fmt.Fprintf(&bk, "#%d 0.100 custom_line_alpha_%02d\n", s, s)
			fmt.Fprintf(&bk, "#%d 0.200 custom_line_beta_%02d\n", s, s)
			if s == 20 {
				bk.WriteString("#20 0.300 process terminated with exit status 2\n")
				bk.WriteString("#20 DONE 0.20s\n")
			}
			fmt.Fprintf(&bk, "#%d 0.400 custom_line_gamma_%02d\n", s, s)
		}
		bkOut, _, _, bkCh := DistillToolResultDeterministic(bk.String(), "aggressive", nil)
		if !bkCh {
			t.Fatalf("expected BuildKit fallback distillation")
		}
		for _, want := range []string{
			"#20 [stage 20/40] RUN step_20",
			"#20 0.300 process terminated with exit status 2",
			"#20 DONE 0.20s",
		} {
			if !strings.Contains(bkOut, want) {
				t.Fatalf("BuildKit fallback dropped %q:\n%s", want, bkOut)
			}
		}
		assertDistillIdempotent(t, "buildkit_fallback_unconditional", bkOut, "aggressive")

		// Terraform fallback: >60 -/~ lines + destroy + forces replacement + Warning + Plan.
		var tf strings.Builder
		for i := 1; i <= 8; i++ {
			fmt.Fprintf(&tf, "aws_s3_bucket.b%02d: Refreshing state... [id=b-%02d]\n", i, i)
		}
		tf.WriteString("Terraform will perform the following actions:\n\n")
		tf.WriteString("  # aws_s3_bucket.old will be destroyed\n")
		tf.WriteString("  - resource \"aws_s3_bucket\" \"old\" {\n")
		for i := 1; i <= 65; i++ {
			fmt.Fprintf(&tf, "      - removed_attr_%02d = \"val_%02d\" -> null\n", i, i)
		}
		tf.WriteString("    }\n\n")
		tf.WriteString("  # aws_db_instance.main must be replaced\n")
		tf.WriteString("-/+ resource \"aws_db_instance\" \"main\" {\n")
		tf.WriteString("      ~ engine_version = \"15.4\" -> \"16.1\" # forces replacement\n")
		for i := 1; i <= 25; i++ {
			fmt.Fprintf(&tf, "      + plain_prop_%02d = \"concrete_%02d\"\n", i, i)
		}
		tf.WriteString("    }\n\n")
		tf.WriteString("Warning: Deprecated provider setting in prod\n")
		tf.WriteString("Plan: 1 to add, 0 to change, 2 to destroy.\n")
		tfOut, _, _, _ := DistillToolResultWithOptions(tf.String(), nil, DistillOptions{Mode: "any", MinRunes: -1})
		for _, want := range []string{
			"# aws_s3_bucket.old will be destroyed",
			"# aws_db_instance.main must be replaced",
			"-/+ resource \"aws_db_instance\" \"main\"",
			`~ engine_version = "15.4" -> "16.1" # forces replacement`,
			"Warning: Deprecated provider setting in prod",
			"Plan: 1 to add, 0 to change, 2 to destroy.",
		} {
			if !strings.Contains(tfOut, want) {
				t.Fatalf("Terraform fallback dropped %q:\n%s", want, tfOut)
			}
		}
		assertDistillIdempotent(t, "terraform_fallback_unconditional", tfOut, "any")
	})

	t.Run("xml_dedup_no_dangling_code_anchor_no_zero_verbatim_and_nested_attributed_tags", func(t *testing.T) {
		codeLines := makeSampleGoLines("NestedAnchor", 10)
		fencedCode := "```go\n" + strings.Join(codeLines, "\n") + "\n```"
		reminderWrappingCode := "<system-reminder>\n" +
			"Important repository policy reminder header that exceeds two hundred runes when paired with this code snippet:\n" +
			fencedCode + "\n</system-reminder>"

		// 1. Non-epoch dangling code-block anchor repro:
		// Turn 0: ImmutableAnchorOnly R1(CODE_A), Turn 1: Mutable CODE_A, Turn 2: Mutable R1(CODE_A).
		nonEpochTurns := []CodeBlockTurn{
			{Text: "Prefix\n" + reminderWrappingCode, TurnIndex: 1, SlotGroup: 1, Mutable: false, ImmutableAnchorOnly: true},
			{Text: "Middle\n" + fencedCode, TurnIndex: 2, SlotGroup: 2, Mutable: true},
			{Text: "Latest\n" + reminderWrappingCode, TurnIndex: 3, SlotGroup: 3, Mutable: true},
		}
		resNE := DeduplicateCodeBlocksAcrossTurns(nonEpochTurns, false)
		finalNE := make([]string, len(nonEpochTurns))
		for i, tr := range nonEpochTurns {
			if rw, ok := resNE.Rewritten[i]; ok {
				finalNE[i] = rw
			} else {
				finalNE[i] = tr.Text
			}
		}
		// If Turn 1 points to "turn 3", Turn 2 (TurnIndex 3) MUST still contain fencedCode verbatim!
		if strings.Contains(finalNE[1], "shown verbatim in turn 3") && !strings.Contains(finalNE[2], fencedCode) {
			t.Fatalf("dangling back-reference: turn 1 points to turn 3, but turn 2 deleted fencedCode:\nturn1=%s\nturn2=%s", finalNE[1], finalNE[2])
		}
		// Idempotent on second pass.
		neTurns2 := append([]CodeBlockTurn(nil), nonEpochTurns...)
		for i := range neTurns2 {
			neTurns2[i].Text = finalNE[i]
		}
		if resNE2 := DeduplicateCodeBlocksAcrossTurns(neTurns2, false); len(resNE2.Rewritten) != 0 {
			t.Fatalf("non-epoch nested anchor case not idempotent: %v", resNE2.Rewritten)
		}

		// 2. Epoch mode zero-verbatim-copy repro:
		// Turn 0 (Epoch 1): R1(CODE_A), Turn 1 (Epoch 1): CODE_A, Turn 2 (Epoch 2): R1(CODE_A).
		epochTurns := []CodeBlockTurn{
			{Text: "Ep1T0\n" + reminderWrappingCode, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
			{Text: "Ep1T1\n" + fencedCode, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
			{Text: "Ep2T2\n" + reminderWrappingCode, TurnIndex: 3, SlotGroup: 3, Mutable: true, Epoch: 2},
			{Text: "Recent\nplain text", TurnIndex: 4, SlotGroup: 4, Mutable: false, Epoch: 0},
		}
		resEp := DeduplicateCodeBlocksAcrossTurns(epochTurns, true)
		finalEp := make([]string, len(epochTurns))
		for i, tr := range epochTurns {
			if rw, ok := resEp.Rewritten[i]; ok {
				finalEp[i] = rw
			} else {
				finalEp[i] = tr.Text
			}
		}
		// Never fold R1 into a backref unless another turn still retains complete verbatim R1!
		if strings.Contains(finalEp[2], "[Babel deduplicated identical <system-reminder>") &&
			!strings.Contains(finalEp[0], reminderWrappingCode) {
			t.Fatalf("epoch mode folded R1 in turn 2 leaving zero verbatim copies of R1:\nturn0=%s\nturn2=%s", finalEp[0], finalEp[2])
		}
		// Verify fencedCode survives verbatim in Turn 1 (anchor for folded code blocks).
		if !strings.Contains(finalEp[1], fencedCode) {
			t.Fatalf("expected fencedCode verbatim in Turn 1:\n%s", finalEp[1])
		}

		// 3. Nested attributed XML tag repro:
		nestedAttr := "<system-reminder>outer prefix " + strings.Repeat("a", 120) +
			`<system-reminder id="nested-1">inner body ` + strings.Repeat("b", 120) + `</system-reminder>` +
			" outer tail</system-reminder>"
		blks := extractContextXMLBlocks("Head\n" + nestedAttr + "\nTail")
		if len(blks) != 1 || blks[0].NormalizedBody != nestedAttr {
			t.Fatalf("nested attributed XML tag split outer block: got %d blocks: %+v", len(blks), blks)
		}
		resAttr := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
			{Text: "T1\n" + nestedAttr + "\nEnd1", TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: "T2\n" + nestedAttr + "\nEnd2", TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}, false)
		rwAttr, ok := resAttr.Rewritten[0]
		if !ok || strings.Contains(rwAttr, "</system-reminder>") || strings.Contains(rwAttr, "outer tail") {
			t.Fatalf("nested attributed XML tag left dangling tail/closing tag: ok=%v rw=%q", ok, rwAttr)
		}
		// Top-level attributed tag must be skipped cleanly.
		topAttr := `<system-reminder id="top-1">` + strings.Repeat("x", 250) + `</system-reminder>`
		if got := extractContextXMLBlocks(topAttr); len(got) != 0 {
			t.Fatalf("expected top-level attributed tag skipped, got %+v", got)
		}
	})
}
