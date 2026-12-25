package compression

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDistillToolResultExtendedSkeletonsAndSchema(t *testing.T) {
	t.Run("java_cpp_csharp_sql_yaml_distill_with_ast_skeleton", func(t *testing.T) {
		cases := []struct {
			name     string
			input    string
			wantLang string
			wants    []string
		}{
			{
				name:     "java",
				input:    makeBenchJavaSource(6),
				wantLang: "AST骨架/Java",
				wants:    []string{"package com.bench;", "public class BenchService", "public int compute000(", "public int compute005("},
			},
			{
				name:     "cpp",
				input:    makeBenchCCPPSource(6),
				wantLang: "AST骨架/C/C++",
				wants:    []string{"#pragma once", "namespace bench {", "int compute_000(", "int compute_005("},
			},
			{
				name:     "csharp",
				input:    makeBenchCSharpSource(6),
				wantLang: "AST骨架/C#",
				wants:    []string{"namespace Bench;", "public class BenchRunner", "public int Compute000(", "public int Compute005("},
			},
			{
				name:     "sql",
				input:    makeBenchSQLSource(80),
				wantLang: "AST骨架/SQL",
				wants:    []string{"CREATE TABLE events", "INSERT INTO events", "[... 77 rows folded ...]"},
			},
			{
				name:     "yaml",
				input:    makeBenchYAMLSource(50),
				wantLang: "AST骨架/YAML",
				wants:    []string{"services:", "image: acme/api:latest", "items folded (50 total)"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				out, origTok, compTok, changed := DistillToolResultDeterministic(tc.input, "epoch", nil)
				if !changed || compTok*100 > origTok*60 {
					t.Fatalf("%s: expected epoch >=40%% distillation: changed=%v %d->%d\n%s", tc.name, changed, origTok, compTok, out)
				}
				if !utf8.ValidString(out) {
					t.Fatalf("%s: invalid UTF-8 in distilled output", tc.name)
				}
				if !strings.Contains(out, tc.wantLang) {
					t.Fatalf("%s: expected header %q, got:\n%s", tc.name, tc.wantLang, out)
				}
				for _, w := range tc.wants {
					if !strings.Contains(out, w) {
						t.Fatalf("%s: missing %q in:\n%s", tc.name, w, out)
					}
				}
				// Idempotent on second pass.
				if out2, _, _, ch2 := DistillToolResultDeterministic(out, "epoch", nil); ch2 || out2 != out {
					t.Fatalf("%s: expected idempotent second pass", tc.name)
				}
			})
		}
	})

	t.Run("raw_json_schema_distills_preserving_required_and_enum", func(t *testing.T) {
		rawSchema := makeBenchJSONSchemaSource(20)
		out, origTok, compTok, changed := DistillToolResultDeterministic(rawSchema, "epoch", nil)
		if !changed || compTok*100 > origTok*60 {
			t.Fatalf("expected raw JSON Schema epoch distillation: changed=%v %d->%d", changed, origTok, compTok)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("distilled JSON Schema must remain valid JSON:\n%s", out)
		}
		// Ensure schema `required` array (>5 items!) was NOT corrupted by array-omission markers.
		if strings.Contains(out, "_babel_omitted_items") {
			t.Fatalf("JSON Schema required array must never be folded with _babel_omitted_items:\n%s", out)
		}
		if !strings.Contains(out, `"field_000"`) || !strings.Contains(out, `"field_019"`) {
			t.Fatalf("JSON Schema missing structural properties:\n%s", out)
		}
		if strings.Contains(out, `"examples"`) || strings.Contains(out, `"Field 000"`) {
			t.Fatalf("expected verbose examples and redundant titles pruned:\n%s", out)
		}
		if out2, _, _, ch2 := DistillToolResultDeterministic(out, "epoch", nil); ch2 || out2 != out {
			t.Fatalf("expected JSON Schema distillation idempotent")
		}
	})
}

func TestDistillToolResultLogFoldIntegration(t *testing.T) {
	t.Run("long_ci_log_preserves_anchors_and_context_in_epoch_and_aggressive", func(t *testing.T) {
		// Construct a 100-line generic CI build log where specialized test-runner passes
		// don't collapse below 55 lines, routing directly into Pass 3b FoldLongBuildOrTestLog.
		var b strings.Builder
		b.WriteString("$ ci-build --target=linux-amd64 --profile=release\n")
		b.WriteString("Toolchain: clang-19.1.0 / cmake-3.30.2 / ninja-1.12\n")
		b.WriteString("Workspace: /workspace/payments-core\n")
		b.WriteString("Cache dir: /var/cache/ci-build\n")
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&b, "[12:00:%02d] [INFO] stage=compile target=obj_%03d.o duration=%dms hash=ab%04x\n", i%60, i, 10+i, i*17)
		}
		b.WriteString("pre_ctx_2: linking payment_engine.so\n")
		b.WriteString("pre_ctx_1: resolving symbol table\n")
		b.WriteString("src/engine/ledger.cpp:214:12: ERROR: undefined reference to `verify_hmac_v2'\n")
		b.WriteString("post_ctx_1: linker ld returned non-zero status\n")
		b.WriteString("post_ctx_2: dumping link diagnostics\n")
		for i := 41; i <= 85; i++ {
			fmt.Fprintf(&b, "[12:01:%02d] [INFO] stage=cleanup artifact=tmp_%03d.o status=removed seq=%d\n", i%60, i, i)
		}
		b.WriteString("Build finished: 1 failed target\n")
		b.WriteString("exit status 2\n")
		raw := b.String()

		for _, mode := range []string{"epoch", "aggressive"} {
			out, origTok, compTok, changed := DistillToolResultDeterministic(raw, mode, nil)
			if !changed || compTok >= origTok {
				t.Fatalf("mode=%s: expected CI log distilled: changed=%v %d->%d", mode, changed, origTok, compTok)
			}
			for _, want := range []string{
				"[Babel 历史工具输出蒸馏：保留首尾与关键诊断行",
				"$ ci-build --target=linux-amd64 --profile=release",
				"pre_ctx_2: linking payment_engine.so",
				"pre_ctx_1: resolving symbol table",
				"src/engine/ledger.cpp:214:12: ERROR: undefined reference to `verify_hmac_v2'",
				"post_ctx_1: linker ld returned non-zero status",
				"post_ctx_2: dumping link diagnostics",
				"lines folded ...]",
				"exit status 2",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("mode=%s: missing %q in:\n%s", mode, want, out)
				}
			}
			if out2, _, _, ch2 := DistillToolResultDeterministic(out, mode, nil); ch2 || out2 != out {
				t.Fatalf("mode=%s: expected idempotent second pass", mode)
			}
		}

		// mode="off" MUST leave raw completely untouched.
		if outOff, _, _, chOff := DistillToolResultDeterministic(raw, "off", nil); chOff || outOff != raw {
			t.Fatalf("mode=off must never fold logs")
		}
	})

	t.Run("sixty_line_log_under_2000_runes_respects_floor_and_folds_with_direct_or_opts", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("$ make check\n")
		for i := 1; i <= 55; i++ {
			fmt.Fprintf(&b, "[INFO] ok step %02d\n", i)
		}
		b.WriteString("ERROR: step 56 failed\n")
		for i := 57; i <= 70; i++ {
			fmt.Fprintf(&b, "[INFO] post step %02d\n", i)
		}
		b.WriteString("exit code 1\n")
		raw := b.String()
		if len(raw) >= MinToolResultDistillRunes {
			t.Fatalf("test setup expected <%d bytes, got %d", MinToolResultDistillRunes, len(raw))
		}
		// Default DistillToolResultDeterministic strictly honors MinToolResultDistillRunes
		// (invariant required by FuzzDistillToolResultDeterministic & ProbeEpochTurnMutation).
		if outDef, _, _, chDef := DistillToolResultDeterministic(raw, "epoch", nil); chDef || outDef != raw {
			t.Fatalf("expected default DistillToolResultDeterministic to honor MinToolResultDistillRunes floor")
		}
		// Direct FoldLongBuildOrTestLog and explicit MinRunes=-1 options fold >=60-line logs cleanly.
		folded, chDirect, lf := FoldLongBuildOrTestLog(raw)
		if !chDirect || lf < 10 || !strings.Contains(folded, "ERROR: step 56 failed") || !strings.Contains(folded, "lines folded ...]") {
			t.Fatalf("expected direct FoldLongBuildOrTestLog to fold >=60-line log: ch=%v lf=%d\n%s", chDirect, lf, folded)
		}
		out, origTok, compTok, changed := DistillToolResultWithOptions(raw, nil, DistillOptions{Mode: "epoch", MinRunes: -1})
		if !changed || compTok >= origTok || !strings.Contains(out, "ERROR: step 56 failed") || !strings.Contains(out, "folded") {
			t.Fatalf("expected >=60-line log folded with MinRunes=-1: changed=%v %d->%d\n%s", changed, origTok, compTok, out)
		}
	})
}
