package compression

import (
	"crypto/sha256"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzCompressLocal(f *testing.F) {
	seeds := []string{
		"",
		"   \n\t\r\n",
		"Clean single paragraph with user_id and 42ms.",
		"{\n  \"service\": \"billing\",\n  \"max_retries\": 3,\n  \"nested\": [1, 2, 3]\n}\n",
		"---\ntitle:   keep   spacing\n---\n\n## Heading ##\n\nPlease note that   in order to   test, keep `code`.\n",
		"- Top\n    - Child\n        - Grandchild\n",
		"- Level 1\n  - Level 2\n    - Level 3\n      - Level 4\n",
		"apiVersion: apps/v1\nspec:\n  containers:\n    - name: api\n      ports:\n        - containerPort: 8080\n",
		"| Col A   | Col B   |\n| ------- | ------: |\n| `a|b`   |    >= 5 |\n",
		"```python\ndef f(x):\n    return   x + 1\n```\n\n<!-- keep comment -->\n",
		"\tKindly note that checks run.",
		"We run checks  in  order  to  keep  logs.",
		"## Heading ##   \nBody text.",
		"Para one.\n\n===\n\nPara two.",
		"\f\n0",
		"\v\n0",
		"<instructions>\n\nFollow rules.\n\n</instructions>",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 32*1024 {
			return
		}
		if !utf8.ValidString(input) {
			// Still verify zero panics on invalid UTF-8 inputs.
			_, _, _, _ = LocalCompressDeterministic(input, nil, nil)
			return
		}

		comp, origTok, compTok, changed := LocalCompressDeterministic(input, nil, nil)
		// Determinism check.
		comp2, origTok2, compTok2, changed2 := LocalCompressDeterministic(input, nil, nil)
		if comp != comp2 || origTok != origTok2 || compTok != compTok2 || changed != changed2 {
			t.Fatalf("non-deterministic LocalCompressDeterministic output for %q", input)
		}
		if changed {
			if compTok >= origTok || comp == input {
				t.Fatalf("changed=true without strict token decrease: %d -> %d", origTok, compTok)
			}
			// Idempotence: second pass must never expand and should converge.
			comp3, o3, c3, ch3 := LocalCompressDeterministic(comp, nil, nil)
			if ch3 && c3 >= o3 {
				t.Fatalf("second pass inflated tokens: %d -> %d (%q)", o3, c3, comp3)
			}
		} else if comp != input {
			t.Fatalf("changed=false mutated output")
		}

		// Fast-exit vs full-path differential parity.
		fullComp, fullOrig, fullCompTok, fullChanged := localCompressDeterministicCore(input, nil, nil, 0, false, nil, 0, nil, false)
		if comp != fullComp || origTok != fullOrig || compTok != fullCompTok || changed != fullChanged {
			t.Fatalf("fast-exit differential mismatch for %q:\nfast=(%v %d->%d) %q\nfull=(%v %d->%d) %q",
				input, changed, origTok, compTok, comp, fullChanged, fullOrig, fullCompTok, fullComp)
		}
	})
}

func FuzzDistillToolResult(f *testing.F) {
	var goTest strings.Builder
	for i := 1; i <= 25; i++ {
		goTest.WriteString("=== RUN   TestCase\n--- PASS: TestCase (0.00s)\n")
	}
	goTest.WriteString("=== RUN   TestFail\n    auth_test.go:42: got 500 want 200\n--- FAIL: TestFail (0.01s)\n")

	var gitDiff strings.Builder
	gitDiff.WriteString("diff --git a/a.go b/a.go\nindex 1111111..2222222 100644\n--- a/a.go\n+++ b/a.go\n@@ -1,10 +1,10 @@\n")
	for i := 0; i < 6; i++ {
		gitDiff.WriteString(" ctx line unchanged\n")
	}
	gitDiff.WriteString("-old()\n+new()\n")

	var ndjson strings.Builder
	for i := 0; i < 20; i++ {
		ndjson.WriteString(`{"level":"info","msg":"heartbeat 123","service":"api"}` + "\n")
	}
	ndjson.WriteString(`{"level":"error","msg":"db timeout","status":503}` + "\n")

	seeds := []string{
		"",
		"short text",
		goTest.String(),
		gitDiff.String(),
		ndjson.String(),
		strings.Repeat("1\tfunc f() { return }\n", 40),
		strings.Repeat("src/app.ts(10,5): error TS2345: Type mismatch.\n  Detail line.\n", 15),
		strings.Repeat("1|alice@example.com|active|us-east-1\n", 40),
		`{"items":[` + strings.Repeat(`{"id":1,"status":"ok"},`, 20) + `{"id":99,"level":"error","msg":"boom"}]}`,
		"data:image/png;base64," + strings.Repeat("QUJDRA==", 200) + "\nok\n",
		"\x1b[31merror\x1b[0m\rprogress 10%\rprogress 100%\n",
	}
	for _, s := range seeds {
		f.Add(s, uint8(0))
		f.Add(s, uint8(1))
	}

	f.Fuzz(func(t *testing.T, input string, modeSel uint8) {
		if len(input) > 64*1024 {
			return
		}
		mode := "epoch"
		if modeSel%2 == 1 {
			mode = "aggressive"
		}

		out, origTok, compTok, changed := DistillToolResultDeterministic(input, mode, nil)
		if changed {
			if compTok <= 0 || compTok >= origTok {
				t.Fatalf("distill changed=true without strict reduction: %d -> %d", origTok, compTok)
			}
			maxPct := 60
			if mode == "aggressive" {
				maxPct = 75
			}
			if compTok*100 > origTok*maxPct {
				t.Fatalf("distill mode=%s violated ratio gate: %d -> %d", mode, origTok, compTok)
			}
			// Idempotence on already-distilled output.
			out2, _, _, ch2 := DistillToolResultDeterministic(out, mode, nil)
			if ch2 && out2 != out {
				// JSON distillation does not emit [Babel header so a second pass is only disallowed
				// if it fails to converge or expands.
				if out3, _, _, ch3 := DistillToolResultDeterministic(out2, mode, nil); ch3 && len(out3) >= len(out2) {
					t.Fatalf("distill failed to converge cleanly on repeated passes")
				}
			}
		} else if out != input {
			t.Fatalf("distill changed=false mutated input")
		}

		// Also exercise DistillToolOutput (no min-rune floor + local fallback).
		outAny, oAny, cAny, chAny, _ := DistillToolOutput(input, nil, nil)
		if chAny && (cAny >= oAny || outAny == input) {
			t.Fatalf("DistillToolOutput changed=true without token reduction: %d -> %d", oAny, cAny)
		}
	})
}

func FuzzExtractCodeBlocks(f *testing.F) {
	sample := makeSampleGoLines("FuzzTarget", 12)
	seeds := []string{
		"",
		"## internal/auth/jwt.go:10-21\n" + formatNumberedBlock(10, "tab", sample),
		"── internal/auth/jwt.go ──\n" + formatNumberedBlock(10, "arrow", sample),
		"File: C:\\repo\\pkg\\auth.go\r\n" + strings.ReplaceAll(formatNumberedBlock(1, "colon", sample), "\n", "\r\n"),
		"```go\n" + strings.Join(sample, "\n") + "\n```",
		"~~~ts\n" + formatNumberedBlock(1, "pipe", sample) + "\n~~~",
		"```go\nunclosed fence\n" + strings.Join(sample, "\n"),
		"## 1.2 Overview\n```go\n" + strings.Join(sample, "\n") + "\n```",
		"[babel-ref: duplicate code block (foo.go:1-12, 12 lines, sha256:deadbeef) shown verbatim in turn 2 — do not re-read]",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 64*1024 {
			return
		}
		blocks := ExtractCodeBlocks(text)
		prevEnd := 0
		for i, blk := range blocks {
			if blk.StartOffset < prevEnd || blk.StartOffset >= blk.EndOffset || blk.EndOffset > len(text) {
				t.Fatalf("block[%d] invalid/overlapping offsets [%d,%d) prevEnd=%d len=%d", i, blk.StartOffset, blk.EndOffset, prevEnd, len(text))
			}
			prevEnd = blk.EndOffset
			if blk.LineCount < MinCodeBlockDedupLines || len(blk.Lines) != blk.LineCount {
				t.Fatalf("block[%d] invalid line count: LineCount=%d len(Lines)=%d", i, blk.LineCount, len(blk.Lines))
			}
			if len(blk.NormalizedBody) < MinCodeBlockDedupBytes {
				t.Fatalf("block[%d] body shorter than threshold: %d < %d", i, len(blk.NormalizedBody), MinCodeBlockDedupBytes)
			}
			if blk.Hash != sha256.Sum256([]byte(blk.NormalizedBody)) {
				t.Fatalf("block[%d] SHA-256 mismatch", i)
			}
			if strings.Contains(blk.NormalizedBody, "[babel-ref:") || strings.Contains(blk.NormalizedBody, "[Babel ") {
				t.Fatalf("block[%d] extracted already-deduped/distilled content", i)
			}
			if blk.StartLine > 0 && blk.EndLine != blk.StartLine+blk.LineCount-1 {
				t.Fatalf("block[%d] inconsistent line range %d-%d for %d lines", i, blk.StartLine, blk.EndLine, blk.LineCount)
			}
		}
	})
}

func FuzzDeduplicateCodeBlocksAcrossTurns(f *testing.F) {
	sampleA := makeSampleGoLines("Alpha", 12)
	sampleB := makeSampleGoLines("Beta", 10)
	t1 := "## internal/a.go\n" + formatNumberedBlock(1, "tab", sampleA) + "\n\n## internal/b.go\n" + formatNumberedBlock(1, "tab", sampleB)
	t2 := formatNumberedBlock(1, "arrow", sampleA)
	t3 := "```go\n" + strings.Join(sampleB, "\n") + "\n```"

	f.Add(t1, t2, t3, uint8(0))
	f.Add(t1, t2, t3, uint8(1))
	f.Add(t2, t1, t2, uint8(2))
	f.Add(t1, t1, t3, uint8(3))

	f.Fuzz(func(t *testing.T, s0, s1, s2 string, flags uint8) {
		if len(s0) > 32*1024 || len(s1) > 32*1024 || len(s2) > 32*1024 {
			return
		}
		epochMode := (flags & 1) != 0
		prefixCached := (flags & 2) != 0

		turns := []CodeBlockTurn{
			{
				Text:                s0,
				TurnIndex:           1,
				SlotGroup:           1,
				Mutable:             !prefixCached,
				ImmutableAnchorOnly: prefixCached,
				Epoch:               1,
			},
			{
				Text:      s1,
				TurnIndex: 2,
				SlotGroup: 2,
				Mutable:   true,
				Epoch:     1,
			},
			{
				Text:      s2,
				TurnIndex: 3,
				SlotGroup: 3,
				Mutable:   false,
				Epoch:     0,
			},
		}
		if prefixCached {
			turns[0].Epoch = 0
		}

		res := DeduplicateCodeBlocksAcrossTurns(turns, epochMode)

		// Invariant 1: Immutable / keep_recent turns must NEVER be rewritten.
		for idx, turn := range turns {
			if rw, ok := res.Rewritten[idx]; ok {
				if !turn.Mutable || turn.ImmutableAnchorOnly || turn.Skip || turn.ProtectedAnchor {
					t.Fatalf("immutable turn %d was rewritten (epochMode=%v)", idx, epochMode)
				}
				if len(rw) >= len(turn.Text) {
					t.Fatalf("turn %d rewrite did not strictly reduce bytes (%d -> %d)", idx, len(turn.Text), len(rw))
				}
			}
		}

		// Invariant 2: Idempotence when feeding rewritten outputs back in.
		turns2 := make([]CodeBlockTurn, len(turns))
		copy(turns2, turns)
		for idx, rw := range res.Rewritten {
			turns2[idx].Text = rw
		}
		res2 := DeduplicateCodeBlocksAcrossTurns(turns2, epochMode)
		if len(res2.Rewritten) != 0 {
			t.Fatalf("DeduplicateCodeBlocksAcrossTurns not idempotent (epochMode=%v): second pass rewrote %d turns", epochMode, len(res2.Rewritten))
		}

		// Invariant 3: Epoch prefix stability — appending an Epoch 2 turn must NEVER change Epoch 1 rewrites.
		if epochMode {
			turnsWithEp2 := append(append([]CodeBlockTurn(nil), turns[:2]...),
				CodeBlockTurn{Text: s0, TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 2},
				CodeBlockTurn{Text: s2, TurnIndex: 5, SlotGroup: 5, Mutable: false, Epoch: 0},
			)
			resWithEp2 := DeduplicateCodeBlocksAcrossTurns(turnsWithEp2, true)
			for idx := 0; idx < 2; idx++ {
				if resWithEp2.Rewritten[idx] != res.Rewritten[idx] {
					t.Fatalf("epoch prefix drift at turn %d:\nwithoutEp2=%q\nwithEp2   =%q", idx, res.Rewritten[idx], resWithEp2.Rewritten[idx])
				}
			}
		}
	})
}

func FuzzCountTokensHeuristicParity(f *testing.F) {
	seeds := []string{
		"",
		"a",
		"ab",
		"abc_123 \t\n",
		"中文 ├→🚀 \ufffd",
		"\xff\xfe\x80",
		"prefix\xe4\xb8suffix",
		"\xed\xa0\x80\xc0\xaf",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 16*1024 {
			s = s[:16*1024]
		}
		want := legacyEstimateTokensHeuristicRef(s)
		if got := EstimateTokensHeuristic(s); got != want {
			t.Fatalf("EstimateTokensHeuristic(%q) = %d, want %d", s, got, want)
		}
		got, err := CountTokensHeuristic(s)
		if utf8.ValidString(s) {
			if err != nil || got != want {
				t.Fatalf("CountTokensHeuristic(%q) = (%d, %v), want (%d, nil)", s, got, err, want)
			}
		} else if err == nil || got != 0 {
			t.Fatalf("CountTokensHeuristic(invalid %q) = (%d, %v), want (0, err)", s, got, err)
		}
	})
}
