package compression

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func buildTestGoLines(n int) []string {
	lines := make([]string, 0, n)
	lines = append(lines, "package server")
	lines = append(lines, "")
	lines = append(lines, `import (`)
	lines = append(lines, `	"context"`)
	lines = append(lines, `	"fmt"`)
	lines = append(lines, `	"net/http"`)
	lines = append(lines, `)`)
	lines = append(lines, "")
	for len(lines) < n-1 {
		idx := len(lines) + 1
		lines = append(lines, fmt.Sprintf("func handleRouteStep%03d(ctx context.Context, w http.ResponseWriter, reqID string) error { return fmt.Errorf(\"step %03d %%s\", reqID) }", idx, idx))
	}
	lines = append(lines, "// end of file")
	return lines
}

func formatLinesWithGutter(lines []string, startLine int, style string) string {
	var b strings.Builder
	for i, l := range lines {
		ln := startLine + i
		if i > 0 {
			b.WriteByte('\n')
		}
		switch style {
		case "arrow":
			fmt.Fprintf(&b, "%6d→%s", ln, l)
		case "colon":
			fmt.Fprintf(&b, "%d: %s", ln, l)
		case "tab":
			fmt.Fprintf(&b, "%d\t%s", ln, l)
		case "pipe":
			fmt.Fprintf(&b, "%4d | %s", ln, l)
		case "lcolon":
			fmt.Fprintf(&b, "L%d: %s", ln, l)
		default:
			b.WriteString(l)
		}
	}
	return b.String()
}

// applyUnifiedDiffForTest independently parses unified diff hunks (`@@ -a,b +c,d @@`)
// and applies them to baseLines (starting at 1-based baseStart) to verify 100% lossless
// reconstruction of newLines.
func applyUnifiedDiffForTest(t *testing.T, baseLines []string, baseStart int, unified string) []string {
	t.Helper()
	raw := strings.Split(unified, "\n")
	var out []string
	oldPos := 0 // 0-based index into baseLines
	i := 0
	for i < len(raw) {
		line := raw[i]
		if !strings.HasPrefix(line, "@@ -") {
			i++
			continue
		}
		// Parse "@@ -oldStart,oldCount +newStart,newCount @@"
		trimmed := strings.TrimPrefix(line, "@@ -")
		endHdr := strings.Index(trimmed, " @@")
		if endHdr < 0 {
			t.Fatalf("malformed hunk header: %q", line)
		}
		parts := strings.Split(trimmed[:endHdr], " +")
		if len(parts) != 2 {
			t.Fatalf("malformed hunk ranges: %q", line)
		}
		oldRange := strings.Split(parts[0], ",")
		newRange := strings.Split(parts[1], ",")
		hOldStart, err1 := strconv.Atoi(oldRange[0])
		hOldCount, err2 := strconv.Atoi(oldRange[1])
		_, err3 := strconv.Atoi(newRange[0])
		hNewCount, err4 := strconv.Atoi(newRange[1])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			t.Fatalf("failed to parse hunk counts in %q", line)
		}
		targetOldIdx := hOldStart - baseStart
		if hOldCount == 0 {
			targetOldIdx = hOldStart - baseStart + 1
		}
		if targetOldIdx < oldPos || targetOldIdx > len(baseLines) {
			t.Fatalf("hunk out of bounds: header=%q targetOldIdx=%d oldPos=%d baseLen=%d", line, targetOldIdx, oldPos, len(baseLines))
		}
		out = append(out, baseLines[oldPos:targetOldIdx]...)
		oldPos = targetOldIdx

		seenOld, seenNew := 0, 0
		i++
		for i < len(raw) && !strings.HasPrefix(raw[i], "@@ -") {
			hl := raw[i]
			if len(hl) == 0 {
				t.Fatalf("empty hunk body line at idx %d", i)
			}
			switch hl[0] {
			case ' ':
				want := hl[1:]
				if oldPos >= len(baseLines) || baseLines[oldPos] != want {
					t.Fatalf("context mismatch at oldPos=%d: want %q, base has %q", oldPos, want, safeIdx(baseLines, oldPos))
				}
				out = append(out, want)
				oldPos++
				seenOld++
				seenNew++
			case '-':
				want := hl[1:]
				if oldPos >= len(baseLines) || baseLines[oldPos] != want {
					t.Fatalf("delete mismatch at oldPos=%d: want %q, base has %q", oldPos, want, safeIdx(baseLines, oldPos))
				}
				oldPos++
				seenOld++
			case '+':
				out = append(out, hl[1:])
				seenNew++
			default:
				t.Fatalf("unexpected hunk prefix %q in line %q", hl[0], hl)
			}
			i++
		}
		if seenOld != hOldCount || seenNew != hNewCount {
			t.Fatalf("hunk count mismatch for %q: got -%d/+%d, want -%d/+%d", line, seenOld, seenNew, hOldCount, hNewCount)
		}
	}
	out = append(out, baseLines[oldPos:]...)
	return out
}

func safeIdx(s []string, idx int) string {
	if idx < 0 || idx >= len(s) {
		return "<OOB>"
	}
	return s[idx]
}

func assertLinesEqual(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("line count mismatch: got %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("line %d mismatch:\ngot =%q\nwant=%q", i+1, got[i], want[i])
		}
	}
}

func TestNormalizeFileReadPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"./babel-go/server.go", "babel-go/server.go"},
		{`babel-go\proxy_tools.go`, "babel-go/proxy_tools.go"},
		{"/repo/src/../src/router.ts", "/repo/src/router.ts"},
		{"  my dir/app file.go  ", "my dir/app file.go"},
		{"", ""},
		{"   ", ""},
		{"*.go", ""},
		{"src/foo?.ts", ""},
		{"src/dir/", ""},
		{".", ""},
		{"..", ""},
		{"src/bad\npath.go", ""},
	}
	for _, tc := range cases {
		if got := NormalizeFileReadPath(tc.in); got != tc.want {
			t.Fatalf("NormalizeFileReadPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLineNumberGutterAlignmentAndLosslessUnifiedDelta(t *testing.T) {
	v1 := buildTestGoLines(120)
	// Insert 3 lines at line 50 (0-based index 49), shifting lines 50..120 -> 53..123.
	v2 := make([]string, 0, len(v1)+3)
	v2 = append(v2, v1[:49]...)
	v2 = append(v2,
		"	if err := enforceRateLimit(ctx, reqID); err != nil {",
		"		return err",
		"	}",
	)
	v2 = append(v2, v1[49:]...)

	styles := []string{"arrow", "colon", "tab", "pipe", "lcolon", "raw"}
	for _, style := range styles {
		t.Run("style_"+style, func(t *testing.T) {
			txt1 := formatLinesWithGutter(v1, 1, style)
			txt2 := formatLinesWithGutter(v2, 1, style)

			turns := []FileReadTurn{
				{
					Text:                txt1,
					Target:              FileReadTarget{Path: "./babel-go/server.go"},
					TurnIndex:           1,
					SlotGroup:           1,
					CallID:              "c1",
					ToolName:            "Read",
					Mutable:             false,
					ImmutableAnchorOnly: true,
				},
				{
					Text:      txt2,
					Target:    FileReadTarget{Path: "babel-go/server.go"},
					TurnIndex: 4,
					SlotGroup: 4,
					CallID:    "c4",
					ToolName:  "Read",
					Mutable:   true,
					Epoch:     1,
				},
			}

			res := ResolveFileReadDeltas(turns, true)
			rw, ok := res.Rewritten[1]
			if !ok {
				t.Fatalf("expected unified_delta rewrite for style=%s, got none", style)
			}
			fold := res.FoldByTurn[1]
			if fold.Kind != FileReadDeltaKindUnified {
				t.Fatalf("got kind=%q, want %q", fold.Kind, FileReadDeltaKindUnified)
			}
			if fold.AddedLines != 3 || fold.RemovedLines != 0 {
				t.Fatalf("line-number gutter shift caused false diffs! got +%d/-%d, want +3/-0\n%s",
					fold.AddedLines, fold.RemovedLines, rw)
			}
			if !strings.HasPrefix(rw, "[Babel 跨轮文件增量：babel-go/server.go") {
				t.Fatalf("unexpected delta header:\n%s", rw)
			}
			if !strings.Contains(rw, "@@ -47,6 +47,9 @@") {
				t.Fatalf("expected exact shifted line-number hunk header @@ -47,6 +47,9 @@, got:\n%s", rw)
			}
			// Reconstruct v2 by applying emitted unified diff onto v1!
			idxHunk := strings.Index(rw, "@@ -")
			reconstructed := applyUnifiedDiffForTest(t, v1, 1, rw[idxHunk:])
			assertLinesEqual(t, reconstructed, v2)
		})
	}
}

func TestFileReadDeltaSafetyInvariants(t *testing.T) {
	v1 := buildTestGoLines(80)
	v2 := append([]string(nil), v1...)
	v2[40] = "func handleRouteStep041Modified(ctx context.Context) error { return nil }"

	t.Run("skip_small_bytes_and_short_lines", func(t *testing.T) {
		short6 := formatLinesWithGutter(buildTestGoLines(10)[:6], 1, "arrow") + strings.Repeat("x", 350)
		smallBytes := "1→a\n2→b\n3→c\n4→d\n5→e\n6→f\n7→g\n8→h\n9→i\n10→j"
		turns := []FileReadTurn{
			{Text: short6, Target: FileReadTarget{Path: "a.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: short6 + "\n", Target: FileReadTarget{Path: "a.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
			{Text: smallBytes, Target: FileReadTarget{Path: "b.go"}, TurnIndex: 3, SlotGroup: 3, ImmutableAnchorOnly: true},
			{Text: smallBytes, Target: FileReadTarget{Path: "b.go"}, TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
		}
		res := ResolveFileReadDeltas(turns, true)
		if len(res.Rewritten) != 0 {
			t.Fatalf("expected <8 lines or <320 bytes skipped, got %+v", res.Folds)
		}
	})

	t.Run("skip_error_outputs_without_false_positive_on_source_code", func(t *testing.T) {
		errOutputs := []string{
			"Error: ENOENT: no such file or directory, open '/repo/missing.go'\n" + strings.Repeat("    at Object.readFileSync (node:fs:450:20)\n", 10),
			"<tool_use_error>File does not exist at /repo/missing.go.\n" + strings.Repeat("Check workspace root and try again.\n", 10) + "</tool_use_error>",
			"Permission denied: cannot read /etc/secret.conf\n" + strings.Repeat("detail line explaining filesystem permissions\n", 10),
			`{"error": "No such file or directory", "details": "` + strings.Repeat("padding ", 50) + "\"}\n" + strings.Repeat("line\n", 10),
		}
		for i, errTxt := range errOutputs {
			turns := []FileReadTurn{
				{Text: errTxt, Target: FileReadTarget{Path: "missing.go"}, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
				{Text: errTxt, Target: FileReadTarget{Path: "missing.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
			}
			if res := ResolveFileReadDeltas(turns, false); len(res.Rewritten) != 0 {
				t.Fatalf("error output #%d was falsely folded: %+v", i, res.Folds)
			}
		}

		// Real Go file containing "Error: ENOENT" on line 30 MUST still be eligible.
		codeWithErrStr1 := append([]string(nil), v1...)
		codeWithErrStr1[30] = `	return fmt.Errorf("Error: ENOENT Permission denied <tool_use_error>")`
		codeWithErrStr2 := append([]string(nil), codeWithErrStr1...)
		codeWithErrStr2[50] = `	return fmt.Errorf("updated handler line 50")`
		turns := []FileReadTurn{
			{Text: formatLinesWithGutter(codeWithErrStr1, 1, "arrow"), Target: FileReadTarget{Path: "err.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: formatLinesWithGutter(codeWithErrStr2, 1, "arrow"), Target: FileReadTarget{Path: "err.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		}
		res := ResolveFileReadDeltas(turns, true)
		if res.FoldByTurn[1].Kind != FileReadDeltaKindUnified {
			t.Fatalf("real Go file containing error strings in body should still delta-compress, got %+v", res.Folds)
		}
	})

	t.Run("never_collapse_non_overlapping_ranges", func(t *testing.T) {
		all := buildTestGoLines(500)
		part1 := formatLinesWithGutter(all[0:200], 1, "arrow")
		part2 := formatLinesWithGutter(all[299:500], 300, "arrow")

		turnsEpoch := []FileReadTurn{
			{Text: part1, Target: FileReadTarget{Path: "big.go", StartLine: 1, EndLine: 200}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: part2, Target: FileReadTarget{Path: "big.go", StartLine: 300, EndLine: 500}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		}
		if res := ResolveFileReadDeltas(turnsEpoch, true); len(res.Rewritten) != 0 {
			t.Fatalf("epoch mode collapsed non-overlapping ranges L1-200 vs L300-500: %+v", res.Folds)
		}

		turnsAggr := []FileReadTurn{
			{Text: part1, Target: FileReadTarget{Path: "big.go", StartLine: 1, EndLine: 200}, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: part2, Target: FileReadTarget{Path: "big.go", StartLine: 300, EndLine: 500}, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		if res := ResolveFileReadDeltas(turnsAggr, false); len(res.Rewritten) != 0 {
			t.Fatalf("aggressive mode collapsed non-overlapping ranges L1-200 vs L300-500: %+v", res.Folds)
		}
	})

	t.Run("reject_high_change_ratio_over_35_percent", func(t *testing.T) {
		a := buildTestGoLines(100)
		b := append([]string(nil), a...)
		// Mutate 42 lines (> 35% changed).
		for i := 10; i < 52; i++ {
			b[i] = fmt.Sprintf("func completelyRewrittenLine%03d() { println(%d) }", i, i*7)
		}
		turns := []FileReadTurn{
			{Text: formatLinesWithGutter(a, 1, "arrow"), Target: FileReadTarget{Path: "rewrite.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: formatLinesWithGutter(b, 1, "arrow"), Target: FileReadTarget{Path: "rewrite.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		}
		if res := ResolveFileReadDeltas(turns, true); len(res.Rewritten) != 0 {
			t.Fatalf("expected >35%% changed file not to emit unified_delta, got %+v", res.Folds)
		}
	})

	t.Run("cap_over_4000_lines_skipped", func(t *testing.T) {
		huge := formatLinesWithGutter(buildTestGoLines(4005), 1, "raw")
		turns := []FileReadTurn{
			{Text: huge, Target: FileReadTarget{Path: "huge.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: huge, Target: FileReadTarget{Path: "huge.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		}
		if res := ResolveFileReadDeltas(turns, true); len(res.Rewritten) != 0 {
			t.Fatalf("expected >4000 line read to be skipped, got %+v", res.Folds)
		}
	})

	t.Run("different_paths_never_folded", func(t *testing.T) {
		turns := []FileReadTurn{
			{Text: formatLinesWithGutter(v1, 1, "arrow"), Target: FileReadTarget{Path: "a.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
			{Text: formatLinesWithGutter(v2, 1, "arrow"), Target: FileReadTarget{Path: "b.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		}
		if res := ResolveFileReadDeltas(turns, true); len(res.Rewritten) != 0 {
			t.Fatalf("expected different paths not to fold, got %+v", res.Folds)
		}
	})
}

func TestFileReadDeltaEpochModePrefixStabilitySubrangeAndMutationProbe(t *testing.T) {
	v1 := buildTestGoLines(100)
	v2 := make([]string, 0, 103)
	v2 = append(v2, v1[:50]...)
	v2 = append(v2, "// added line 1", "// added line 2", "// added line 3")
	v2 = append(v2, v1[50:]...)

	v3 := append([]string(nil), v2...)
	v3[20] = "func handleRouteStep021Hotfix(ctx context.Context) error { return nil }"

	subLines := v2[9:45] // lines 10..45 unchanged from v2

	txtV1 := formatLinesWithGutter(v1, 1, "arrow")
	txtV2 := formatLinesWithGutter(v2, 1, "arrow")
	txtSub := formatLinesWithGutter(subLines, 10, "arrow")
	txtV3 := formatLinesWithGutter(v3, 1, "arrow")

	// Build 2 epochs + 1 uncommitted keep_recent turn:
	// Epoch 1: Turn 1 (v1), Turn 4 (v2) -> Turn 1 superseded by Turn 4; Turn 4 locked verbatim & promoted!
	// Epoch 2: Turn 6 (subrange L10-45 of v2) -> subrange_ref to Turn 4; Turn 8 (v3) -> unified_delta from Turn 4!
	// Uncommitted: Turn 9 (v3) -> never touched, never seen by Epoch 1 or Epoch 2!
	ep1Turns := []FileReadTurn{
		{Text: txtV1, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 1, SlotGroup: 1, CallID: "c1", Mutable: true, Epoch: 1},
		{Text: txtV2, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 4, SlotGroup: 4, CallID: "c4", Mutable: true, Epoch: 1},
	}
	ep12Turns := append(append([]FileReadTurn(nil), ep1Turns...),
		FileReadTurn{Text: txtSub, Target: FileReadTarget{Path: "babel-go/server.go", StartLine: 10, EndLine: 45}, TurnIndex: 6, SlotGroup: 6, CallID: "c6", Mutable: true, Epoch: 2},
		FileReadTurn{Text: txtV3, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 8, SlotGroup: 8, CallID: "c8", Mutable: true, Epoch: 2},
		FileReadTurn{Text: txtV3, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 9, SlotGroup: 9, CallID: "c9", Mutable: false, Epoch: 0},
	)

	res1 := ResolveFileReadDeltas(ep1Turns, true)
	res12 := ResolveFileReadDeltas(ep12Turns, true)

	// Epoch 1 prefix stability: Turn 1 & Turn 4 MUST be 100% byte-identical before and after Epoch 2 arrives!
	if res1.Rewritten[0] != res12.Rewritten[0] {
		t.Fatalf("Epoch 1 prefix stability violated at Turn 1:\nbefore=%q\nafter =%q", res1.Rewritten[0], res12.Rewritten[0])
	}
	if res12.Rewritten[1] != "" {
		t.Fatalf("Epoch 1 anchor Turn 4 MUST stay verbatim, got %q", res12.Rewritten[1])
	}
	if res12.FoldByTurn[0].Kind != FileReadDeltaKindSuperseded || !strings.Contains(res12.Rewritten[0], "+3/-0") {
		t.Fatalf("expected Turn 1 superseded by Turn 4 with +3/-0, got fold=%+v text=%q", res12.FoldByTurn[0], res12.Rewritten[0])
	}
	if !res12.UsedAsAnchor[1] {
		t.Fatalf("expected Turn 4 marked UsedAsAnchor")
	}

	// Epoch 2 Turn 6 -> subrange_ref pointing back to Turn 4.
	f6, ok6 := res12.FoldByTurn[2]
	if !ok6 || f6.Kind != FileReadDeltaKindSubrange || f6.AnchorTurnIdx != 1 {
		t.Fatalf("expected Epoch 2 Turn 6 subrange_ref -> Turn 4, got ok=%v fold=%+v", ok6, f6)
	}
	if !strings.HasPrefix(f6.Rewritten, "[Babel 跨轮文件引用：babel-go/server.go:10-45") || !strings.Contains(f6.Rewritten, "turn=4") {
		t.Fatalf("unexpected subrange_ref format: %q", f6.Rewritten)
	}

	// Epoch 2 Turn 8 -> unified_delta pointing back to Turn 4.
	f8, ok8 := res12.FoldByTurn[3]
	if !ok8 || f8.Kind != FileReadDeltaKindUnified || f8.AnchorTurnIdx != 1 {
		t.Fatalf("expected Epoch 2 Turn 8 unified_delta -> Turn 4, got ok=%v fold=%+v", ok8, f8)
	}
	if f8.AddedLines != 1 || f8.RemovedLines != 1 {
		t.Fatalf("expected +1/-1 on v2->v3 delta, got +%d/-%d", f8.AddedLines, f8.RemovedLines)
	}
	idxHunk := strings.Index(f8.Rewritten, "@@ -")
	reconstructed := applyUnifiedDiffForTest(t, v2, 1, f8.Rewritten[idxHunk:])
	assertLinesEqual(t, reconstructed, v3)

	// Uncommitted Turn 9 MUST stay untouched.
	if _, touched := res12.Rewritten[4]; touched {
		t.Fatalf("uncommitted keep_recent Turn 9 must never be mutated")
	}

	// Distilled earlier epoch guard: if Turn 1 is the ONLY read in Epoch 1 AND probeMutation
	// says WillDistill=true, Epoch 2 MUST NOT emit a dangling delta against distilled Turn 1!
	distillTurns := []FileReadTurn{
		{Text: txtV1, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: txtV2, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 5, SlotGroup: 5, Mutable: true, Epoch: 2},
	}
	resolver := NewFileReadEpochDeltaResolverWithMutationProbe(distillTurns, func(string) EpochTurnMutation {
		return EpochTurnMutation{WillDistill: true}
	})
	r1 := resolver.ResolveEpoch(1, nil, nil)
	resolver.CommitEpoch(1, nil)
	r2 := resolver.ResolveEpoch(2, nil, nil)
	if len(r1.Rewritten) != 0 || len(r2.Rewritten) != 0 {
		t.Fatalf("Epoch 2 must NOT fold against a distilled Epoch 1 turn: r1=%+v r2=%+v", r1.Folds, r2.Folds)
	}
}

func TestFileReadDeltaPreservesXMLTrailerLosslessly(t *testing.T) {
	v1 := buildTestGoLines(60)
	v2 := append([]string(nil), v1...)
	v2[25] = "func handleRouteStep026Edited() error { return nil }"
	trailer := "<system-reminder>\nAlways inspect edits carefully before committing changes.\n</system-reminder>"

	turns := []FileReadTurn{
		{
			Text:                formatLinesWithGutter(v1, 1, "arrow") + "\n" + trailer,
			Target:              FileReadTarget{Path: "src/app.go"},
			TurnIndex:           1,
			SlotGroup:           1,
			ImmutableAnchorOnly: true,
		},
		{
			Text:      formatLinesWithGutter(v2, 1, "arrow") + "\n" + trailer,
			Target:    FileReadTarget{Path: "src/app.go"},
			TurnIndex: 2,
			SlotGroup: 2,
			Mutable:   true,
			Epoch:     1,
		},
	}
	res := ResolveFileReadDeltas(turns, true)
	rw, ok := res.Rewritten[1]
	if !ok {
		t.Fatalf("expected unified_delta with preserved XML trailer")
	}
	if !strings.HasSuffix(rw, trailer) {
		t.Fatalf("expected trailing <system-reminder> preserved verbatim in lossless unified_delta:\n%s", rw)
	}
}

func TestFileReadDeltaAggressiveMode(t *testing.T) {
	v1 := buildTestGoLines(120)
	// Shrink file by 5 lines in v2 to verify full-file supersession even when file shrinks.
	v2 := append([]string(nil), v1[:40]...)
	v2 = append(v2, v1[45:]...)
	// Sub-range read of L10-L40 in turn 2.
	sub := v1[9:40]
	// Non-overlapping slice read L300-L350 shouldn't be superseded by L1-L115.
	farSlice := formatLinesWithGutter(buildTestGoLines(50), 300, "arrow")

	turns := []FileReadTurn{
		{Text: formatLinesWithGutter(v1, 1, "arrow"), Target: FileReadTarget{Path: "svc.go"}, TurnIndex: 1, SlotGroup: 1, CallID: "c1", Mutable: true},
		{Text: formatLinesWithGutter(sub, 10, "arrow"), Target: FileReadTarget{Path: "svc.go", StartLine: 10, EndLine: 40}, TurnIndex: 2, SlotGroup: 2, CallID: "c2", Mutable: true},
		{Text: farSlice, Target: FileReadTarget{Path: "svc.go", StartLine: 300, EndLine: 349}, TurnIndex: 3, SlotGroup: 3, CallID: "c3", Mutable: true},
		// Protected keep_recent newest read (Mutable=false): serves as immutable anchor!
		{Text: formatLinesWithGutter(v2, 1, "arrow"), Target: FileReadTarget{Path: "svc.go"}, TurnIndex: 4, SlotGroup: 4, CallID: "c4", Mutable: false},
	}

	res := ResolveFileReadDeltas(turns, false)
	if res.FoldByTurn[0].Kind != FileReadDeltaKindSuperseded || res.FoldByTurn[0].AnchorTurnIdx != 3 {
		t.Fatalf("expected Turn 1 full read superseded by Turn 4 even after shrink, got %+v", res.FoldByTurn[0])
	}
	if res.FoldByTurn[0].AddedLines != 0 || res.FoldByTurn[0].RemovedLines != 5 {
		t.Fatalf("expected +0/-5 on shrunk file supersession, got +%d/-%d", res.FoldByTurn[0].AddedLines, res.FoldByTurn[0].RemovedLines)
	}
	if res.FoldByTurn[1].Kind != FileReadDeltaKindSuperseded || res.FoldByTurn[1].AnchorTurnIdx != 3 {
		t.Fatalf("expected Turn 2 subrange superseded by Turn 4, got %+v", res.FoldByTurn[1])
	}
	if _, touched := res.Rewritten[2]; touched {
		t.Fatalf("non-overlapping L300-L349 read MUST NOT be superseded by L1-L115")
	}
	if _, touched := res.Rewritten[3]; touched {
		t.Fatalf("newest protected read Turn 4 MUST stay verbatim")
	}

	// Verify wider older read is NOT superseded by narrower newer read (L1-120 vs L1-30).
	narrowTurns := []FileReadTurn{
		{Text: formatLinesWithGutter(v1, 1, "arrow"), Target: FileReadTarget{Path: "svc.go"}, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: formatLinesWithGutter(v1[:30], 1, "arrow"), Target: FileReadTarget{Path: "svc.go", StartLine: 1, EndLine: 30}, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if nRes := ResolveFileReadDeltas(narrowTurns, false); len(nRes.Rewritten) != 0 {
		t.Fatalf("narrower newer read L1-30 MUST NOT supersede full read L1-120: %+v", nRes.Folds)
	}
}

func TestFileReadDeltaWorstCaseBoundedPerformance(t *testing.T) {
	// 1. 4000-line file with 3 scattered edits.
	base := buildTestGoLines(4000)
	edited := make([]string, 0, 4004)
	edited = append(edited, base[:500]...)
	edited = append(edited, "// inserted edit A1", "// inserted edit A2")
	edited = append(edited, base[500:2500]...)
	edited = append(edited, "// inserted edit B1", "// inserted edit B2")
	edited = append(edited, base[2500:]...)
	edited[3500] = "// modified line 3500"

	start := time.Now()
	diff := computeLineDiff(base, edited, true)
	elapsed := time.Since(start)
	if diff.aborted || diff.added != 5 || diff.removed != 1 {
		t.Fatalf("unexpected 4000-line diff summary: %+v", diff)
	}
	hunks := formatUnifiedDiffHunks(base, edited, 1, 1, diff.ops, fileReadUnifiedContext)
	reconstructed := applyUnifiedDiffForTest(t, base, 1, hunks)
	assertLinesEqual(t, reconstructed, edited)
	t.Logf("4000-line scattered edit diff elapsed=%v", elapsed)

	// 2. Adversarial reversed 4000 lines (worst-case LIS=1, same multiset).
	rev := make([]string, len(base))
	for i := range base {
		rev[i] = base[len(base)-1-i]
	}
	startRev := time.Now()
	diffRev := computeLineDiff(base, rev, true)
	elapsedRev := time.Since(startRev)
	if diffRev.unchanged > 5 {
		t.Fatalf("expected tiny unchanged on reversed lines, got %d", diffRev.unchanged)
	}
	t.Logf("4000-line adversarial reversed diff elapsed=%v", elapsedRev)
	if elapsedRev > 50*time.Millisecond {
		t.Fatalf("adversarial reversed diff too slow: %v", elapsedRev)
	}

	// 3. Adversarial alternating repeated 2-line pattern (0 unique anchors) with 20 edits.
	repA := make([]string, 4000)
	for i := range repA {
		if i%2 == 0 {
			repA[i] = "repeat_alpha_line_payload"
		} else {
			repA[i] = "repeat_beta_line_payload"
		}
	}
	repB := append([]string(nil), repA...)
	for i := 100; i < 4000; i += 200 {
		repB[i] = fmt.Sprintf("unique_patch_marker_%d", i)
	}
	startRep := time.Now()
	diffRep := computeLineDiff(repA, repB, true)
	elapsedRep := time.Since(startRep)
	hunksRep := formatUnifiedDiffHunks(repA, repB, 1, 1, diffRep.ops, fileReadUnifiedContext)
	assertLinesEqual(t, applyUnifiedDiffForTest(t, repA, 1, hunksRep), repB)
	t.Logf("4000-line adversarial repeated-lines diff elapsed=%v (added=%d removed=%d)", elapsedRep, diffRep.added, diffRep.removed)
	if elapsedRep > 50*time.Millisecond {
		t.Fatalf("adversarial repeated-lines diff too slow: %v", elapsedRep)
	}
}

func BenchmarkFileReadDelta120Lines(b *testing.B) {
	v1 := buildTestGoLines(120)
	v2 := make([]string, 0, 123)
	v2 = append(v2, v1[:50]...)
	v2 = append(v2, "// added 1", "// added 2", "// added 3")
	v2 = append(v2, v1[50:]...)
	txt1 := formatLinesWithGutter(v1, 1, "arrow")
	txt2 := formatLinesWithGutter(v2, 1, "arrow")
	turns := []FileReadTurn{
		{Text: txt1, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
		{Text: txt2, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := ResolveFileReadDeltas(turns, true)
		if len(res.Rewritten) != 1 {
			b.Fatal("expected 1 delta fold")
		}
	}
}

func BenchmarkFileReadDelta4000Lines(b *testing.B) {
	v1 := buildTestGoLines(3997)
	v2 := make([]string, 0, 4000)
	v2 = append(v2, v1[:2000]...)
	v2 = append(v2, "// added 1", "// added 2", "// added 3")
	v2 = append(v2, v1[2000:]...)
	txt1 := formatLinesWithGutter(v1, 1, "arrow")
	txt2 := formatLinesWithGutter(v2, 1, "arrow")
	turns := []FileReadTurn{
		{Text: txt1, Target: FileReadTarget{Path: "babel-go/large.go"}, TurnIndex: 1, SlotGroup: 1, ImmutableAnchorOnly: true},
		{Text: txt2, Target: FileReadTarget{Path: "babel-go/large.go"}, TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := ResolveFileReadDeltas(turns, true)
		if len(res.Rewritten) != 1 {
			b.Fatal("expected 1 delta fold")
		}
	}
}

func FuzzComputeLineDiffLosslessRoundTrip(f *testing.F) {
	f.Add("a\nb\nc\nd\ne\nf\ng\nh\n", "a\nb\nX\nc\nd\ne\ng\nh\nY\n")
	f.Add("x\nx\nx\ny\nx\nx\n", "x\ny\nx\nz\nx\n")
	f.Add("1\n2\n3\n4\n5\n6\n7\n8\n", "8\n7\n6\n5\n4\n3\n2\n1\n")
	f.Fuzz(func(t *testing.T, rawA, rawB string) {
		if len(rawA) > 8192 || len(rawB) > 8192 {
			return
		}
		a := strings.Split(strings.ReplaceAll(rawA, "\r\n", "\n"), "\n")
		b := strings.Split(strings.ReplaceAll(rawB, "\r\n", "\n"), "\n")
		diff := computeLineDiff(a, b, false)
		if diff.aborted {
			t.Fatalf("non-similarity-gated diff must never abort")
		}
		if diff.unchanged+diff.removed != len(a) || diff.unchanged+diff.added != len(b) {
			t.Fatalf("accounting mismatch: len(a)=%d len(b)=%d diff=%+v", len(a), len(b), diff)
		}
		hunks := formatUnifiedDiffHunks(a, b, 10, 10, diff.ops, fileReadUnifiedContext)
		if diff.added == 0 && diff.removed == 0 {
			if hunks != "" {
				t.Fatalf("expected empty hunks on identical slices, got %q", hunks)
			}
			return
		}
		reconstructed := applyUnifiedDiffForTest(t, a, 10, hunks)
		assertLinesEqual(t, reconstructed, b)
	})
}

func TestTryBuildSupersededFoldRejectsDisjointUnnumberedFullFileReads(t *testing.T) {
	all := buildTestGoLines(200)
	// Completely disjoint unnumbered outputs (e.g. L1-40 vs L161-200) with no gutters and no explicit bounds.
	headRaw := strings.Join(all[:40], "\n")
	tailRaw := strings.Join(all[160:200], "\n")

	disjointTurns := []FileReadTurn{
		{Text: headRaw, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: tailRaw, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if res := ResolveFileReadDeltas(disjointTurns, false); len(res.Rewritten) != 0 {
		t.Fatalf("disjoint unnumbered outputs without explicit range bounds MUST NOT collapse as superseded: %+v", res.Folds)
	}

	// Genuine unnumbered full-file re-read with >=15% line overlap still supersedes cleanly.
	edited := append([]string(nil), all[:40]...)
	edited[20] = "func handleRouteStep021Updated() error { return nil }"
	overlapTurns := []FileReadTurn{
		{Text: headRaw, Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: strings.Join(edited, "\n"), Target: FileReadTarget{Path: "babel-go/server.go"}, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	res := ResolveFileReadDeltas(overlapTurns, false)
	if res.FoldByTurn[0].Kind != FileReadDeltaKindSuperseded {
		t.Fatalf("expected overlapping unnumbered full-file re-read to supersede, got %+v", res.Folds)
	}
}
