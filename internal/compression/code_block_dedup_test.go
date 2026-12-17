package compression

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func makeSampleGoLines(prefix string, count int) []string {
	lines := make([]string, 0, count)
	lines = append(lines, fmt.Sprintf("func %sHandler(ctx context.Context, req *Request) (*Response, error) {", prefix))
	for i := 1; i < count-1; i++ {
		lines = append(lines, fmt.Sprintf("\tif err := validate%sStep%02d(ctx, req); err != nil { return nil, err }", prefix, i))
	}
	lines = append(lines, "\treturn &Response{OK: true}, nil\n}")
	// Normalize last element into two lines if needed so each entry is 1 line.
	out := make([]string, 0, count)
	for _, l := range lines {
		for _, part := range strings.Split(l, "\n") {
			out = append(out, part)
		}
	}
	return out[:count]
}

func formatNumberedBlock(startLine int, sep string, codeLines []string) string {
	var b strings.Builder
	for i, line := range codeLines {
		ln := startLine + i
		switch sep {
		case "arrow":
			fmt.Fprintf(&b, "%6d→%s\n", ln, line)
		case "tab":
			fmt.Fprintf(&b, "%d\t%s\n", ln, line)
		case "colon":
			fmt.Fprintf(&b, "%d: %s\n", ln, line)
		case "pipe":
			fmt.Fprintf(&b, "%4d | %s\n", ln, line)
		default:
			fmt.Fprintf(&b, "%d\t%s\n", ln, line)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func TestExtractCodeBlocksAllSupportedFormats(t *testing.T) {
	fooLines := makeSampleGoLines("Auth", 12)
	barLines := makeSampleGoLines("Store", 10)
	fenceLines := makeSampleGoLines("Worker", 9)

	combined := strings.Join([]string{
		"## internal/auth/jwt.go:10-21",
		formatNumberedBlock(10, "tab", fooLines),
		"",
		"=== internal/store/keys.go ===",
		"",
		formatNumberedBlock(1, "pipe", barLines),
		"",
		"File: cmd/worker/run.go",
		"```go",
		strings.Join(fenceLines, "\n"),
		"```",
		"",
		"Standalone Claude Read output:",
		formatNumberedBlock(10, "arrow", fooLines),
	}, "\n")

	blocks := ExtractCodeBlocks(combined)
	if len(blocks) != 4 {
		t.Fatalf("expected 4 extracted code blocks, got %d: %+v", len(blocks), blocks)
	}

	// Block 0: codegraph_explore "## internal/auth/jwt.go" + tab numbered
	if blocks[0].FilePath != "internal/auth/jwt.go" || blocks[0].StartLine != 10 || blocks[0].EndLine != 21 || blocks[0].LineCount != 12 {
		t.Fatalf("unexpected block[0]: %+v", blocks[0])
	}
	// Block 1: banner "=== internal/store/keys.go ===" + blank line + pipe numbered
	if blocks[1].FilePath != "internal/store/keys.go" || blocks[1].StartLine != 1 || blocks[1].EndLine != 10 || blocks[1].LineCount != 10 {
		t.Fatalf("unexpected block[1]: %+v", blocks[1])
	}
	// Block 2: "File: cmd/worker/run.go" + fenced go block
	if blocks[2].Kind != CodeBlockKindFenced || blocks[2].FilePath != "cmd/worker/run.go" || blocks[2].Lang != "go" || blocks[2].LineCount != 9 {
		t.Fatalf("unexpected block[2]: %+v", blocks[2])
	}
	// Block 3: Claude Read arrow format without header -> exact SHA-256 match with block 0!
	if blocks[3].FilePath != "" || blocks[3].StartLine != 10 || blocks[3].EndLine != 21 {
		t.Fatalf("unexpected block[3]: %+v", blocks[3])
	}
	if blocks[0].Hash != blocks[3].Hash || blocks[0].NormalizedBody != blocks[3].NormalizedBody {
		t.Fatalf("expected codegraph tab block and Claude Read arrow block to produce identical SHA-256 & NormalizedBody:\nA=%q\nB=%q",
			blocks[0].NormalizedBody, blocks[3].NormalizedBody)
	}
}

func TestExtractCodeBlocksThresholdsAndEdgeCases(t *testing.T) {
	// 1. Rule 3: 7 lines (>=160 bytes) must NOT qualify.
	sevenLines := make([]string, 7)
	for i := range sevenLines {
		sevenLines[i] = fmt.Sprintf("var veryLongIdentifierNameStep%d = \"payload_padding_for_byte_length_%02d\"", i, i)
	}
	if got := ExtractCodeBlocks(formatNumberedBlock(1, "colon", sevenLines)); len(got) != 0 {
		t.Fatalf("expected 7-line block to be skipped (< %d lines), got %d", MinCodeBlockDedupLines, len(got))
	}

	// 2. Rule 3: 10 short lines (<160 bytes total) must NOT qualify.
	shortLines := []string{"a := 1", "b := 2", "c := 3", "d := 4", "e := 5", "f := 6", "g := 7", "h := 8", "i := 9", "j := 10"}
	if got := ExtractCodeBlocks(formatNumberedBlock(1, "tab", shortLines)); len(got) != 0 {
		t.Fatalf("expected <160B block to be skipped, got %d", len(got))
	}

	// 3. Non-contiguous grep-like line numbers must NOT form a single block.
	var grepLike strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&grepLike, "%d: func matchNumber%02d(ctx context.Context) error { return nil }\n", i*10, i)
	}
	if got := ExtractCodeBlocks(grepLike.String()); len(got) != 0 {
		t.Fatalf("expected non-contiguous line numbers not to be extracted, got %d", len(got))
	}

	// 4. Unclosed fenced block must NOT be extracted.
	unclosed := "```go\n" + strings.Join(makeSampleGoLines("Open", 12), "\n")
	if got := ExtractCodeBlocks(unclosed); len(got) != 0 {
		t.Fatalf("expected unclosed fence to be ignored, got %d", len(got))
	}

	// 5. Fenced block with nested line numbers parses StartLine/EndLine and matches non-fenced Read.
	fooLines := makeSampleGoLines("Nested", 10)
	fencedNumbered := "## pkg/nested.go\n```go\n" + formatNumberedBlock(20, "colon", fooLines) + "\n```"
	readRaw := formatNumberedBlock(20, "arrow", fooLines)
	bFence := ExtractCodeBlocks(fencedNumbered)
	bRead := ExtractCodeBlocks(readRaw)
	if len(bFence) != 1 || len(bRead) != 1 {
		t.Fatalf("expected 1 block each, got fence=%d read=%d", len(bFence), len(bRead))
	}
	if bFence[0].StartLine != 20 || bFence[0].EndLine != 29 || bFence[0].Hash != bRead[0].Hash {
		t.Fatalf("expected fenced numbered block to match Read block via SHA-256: fence=%+v read=%+v", bFence[0], bRead[0])
	}

	// 6. CRLF vs LF normalization matches exact SHA-256 while preserving surrounding bytes.
	lfText := formatNumberedBlock(1, "tab", fooLines)
	crlfText := strings.ReplaceAll(lfText, "\n", "\r\n")
	bLF := ExtractCodeBlocks(lfText)
	bCRLF := ExtractCodeBlocks(crlfText)
	if len(bLF) != 1 || len(bCRLF) != 1 || bLF[0].Hash != bCRLF[0].Hash {
		t.Fatalf("expected CRLF and LF blocks to share exact SHA-256")
	}
}

func TestDeduplicateCodeBlocksPartialOverlapAndThreeSafetyRules(t *testing.T) {
	fooLines := makeSampleGoLines("VerifyToken", 16)
	barLines := makeSampleGoLines("LoadStore", 12)

	turn2Explore := strings.Join([]string{
		"## internal/auth/jwt.go",
		formatNumberedBlock(10, "tab", fooLines),
		"",
		"## internal/auth/store.go",
		formatNumberedBlock(1, "tab", barLines),
	}, "\n")

	turn5Read := formatNumberedBlock(10, "arrow", fooLines)

	// 1. Forward fold: Turn 2 (mutable older codegraph_explore) partially overlaps Turn 5 (keep_recent Read).
	// Turn 2 folds foo.go pointing to Turn 5 while preserving bar.go verbatim; Turn 5 stays 100% verbatim.
	res := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, ToolName: "codegraph_explore", Mutable: true},
		{Text: turn5Read, TurnIndex: 5, SlotGroup: 2, ToolName: "Read", Mutable: false},
	}, false)

	rewritten, ok := res.Rewritten[0]
	if !ok {
		t.Fatalf("expected Turn 2 to be rewritten with partial code-block back-ref")
	}
	if _, mutatedT5 := res.Rewritten[1]; mutatedT5 {
		t.Fatalf("expected keep_recent Turn 5 never to be mutated")
	}
	if !strings.Contains(rewritten, "[babel-ref: duplicate code block (internal/auth/jwt.go:10-25, 16 lines, sha256:") ||
		!strings.Contains(rewritten, "shown verbatim in turn 5 — do not re-read]") {
		t.Fatalf("unexpected back-ref pointer in Turn 2:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "## internal/auth/store.go") || !strings.Contains(rewritten, "LoadStoreHandler") {
		t.Fatalf("expected non-duplicate bar.go section in Turn 2 to stay verbatim:\n%s", rewritten)
	}
	if strings.Contains(rewritten, "VerifyTokenHandler") {
		t.Fatalf("expected duplicated VerifyTokenHandler body to be replaced:\n%s", rewritten)
	}
	if !res.UsedAsAnchor[1] {
		t.Fatalf("expected Turn 5 marked UsedAsAnchor")
	}

	// Idempotency: re-running dedup on the already-rewritten Turn 2 + Turn 5 produces zero changes.
	resAgain := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: rewritten, TurnIndex: 2, SlotGroup: 1, ToolName: "codegraph_explore", Mutable: true},
		{Text: turn5Read, TurnIndex: 5, SlotGroup: 2, ToolName: "Read", Mutable: false},
	}, false)
	if len(resAgain.Rewritten) != 0 {
		t.Fatalf("expected idempotent re-run with zero changes, got %+v", resAgain.Rewritten)
	}

	// 2. Rule 2 (1-byte edit): changing a single character in Turn 5 MUST prevent folding!
	editedFoo := append([]string(nil), fooLines...)
	editedFoo[5] = strings.Replace(editedFoo[5], "err != nil", "err == nil", 1)
	turn5Edited := formatNumberedBlock(10, "arrow", editedFoo)
	resEdited := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: turn5Edited, TurnIndex: 5, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resEdited.Rewritten) != 0 {
		t.Fatalf("expected 1-byte difference to strictly prevent folding, got:\n%s", resEdited.Rewritten[0])
	}

	// 3. Different explicit file paths with identical body must NOT fold into each other.
	otherFile := "## internal/other/copy.go\n" + formatNumberedBlock(10, "tab", fooLines)
	resDiffFile := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: otherFile, TurnIndex: 5, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resDiffFile.Rewritten) != 0 {
		t.Fatalf("expected distinct file paths not to fold into each other, got:\n%s", resDiffFile.Rewritten[0])
	}

	// 4. Shifted line numbers must NOT fold (protects exact line-number references for Edit).
	shiftedRead := formatNumberedBlock(15, "arrow", fooLines)
	resShifted := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: shiftedRead, TurnIndex: 5, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resShifted.Rewritten) != 0 {
		t.Fatalf("expected shifted line numbers (10-25 vs 15-30) not to fold, got:\n%s", resShifted.Rewritten[0])
	}

	// 5. Exact sub-range containment proof: Turn 5 Read covers lines 1-35 containing verbatim lines 10-25.
	supersetLines := make([]string, 0, 35)
	for i := 1; i <= 9; i++ {
		supersetLines = append(supersetLines, fmt.Sprintf("// header comment line %02d", i))
	}
	supersetLines = append(supersetLines, fooLines...)
	for i := 26; i <= 35; i++ {
		supersetLines = append(supersetLines, fmt.Sprintf("// trailer comment line %02d", i))
	}
	turn5Superset := formatNumberedBlock(1, "arrow", supersetLines)
	resSuperset := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: turn5Superset, TurnIndex: 5, SlotGroup: 2, Mutable: false},
	}, false)
	if rw, ok := resSuperset.Rewritten[0]; !ok || !strings.Contains(rw, "internal/auth/jwt.go:10-25, 16 lines") || !strings.Contains(rw, "shown verbatim in turn 5") {
		t.Fatalf("expected exact sub-range containment fold against Turn 5 superset Read, got ok=%v rw=%q", ok, rw)
	}
	// Editing 1 byte inside lines 10-25 of the superset breaks containment proof -> never folds!
	supersetLines[14] += " "
	turn5SupersetEdited := formatNumberedBlock(1, "arrow", supersetLines)
	resSupersetEdited := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Explore, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: turn5SupersetEdited, TurnIndex: 5, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resSupersetEdited.Rewritten) != 0 {
		t.Fatalf("expected 1-byte edit inside superset slice to prevent folding")
	}
}

func TestDeduplicateCodeBlocksCachePrefixBackwardFoldAndEpochStability(t *testing.T) {
	fooLines := makeSampleGoLines("SessionAuth", 14)
	barLines := makeSampleGoLines("AuditWriter", 10)
	bazLines := makeSampleGoLines("MetricsSink", 10)

	cachedTurn2 := "## internal/auth/session.go\n" + formatNumberedBlock(10, "tab", fooLines)
	uncachedTurn6 := strings.Join([]string{
		"## internal/auth/session.go",
		formatNumberedBlock(10, "tab", fooLines),
		"",
		"## internal/audit/writer.go",
		formatNumberedBlock(1, "tab", barLines),
	}, "\n")
	recentTurn8 := "## internal/metrics/sink.go\n" + formatNumberedBlock(1, "tab", bazLines)

	// 1. Non-epoch backward fold: Turn 2 is inside cache_control prefix (ImmutableAnchorOnly=true);
	// Turn 6 is an intermediate uncached turn. Turn 2 MUST NOT mutate; Turn 6 folds pointing BACK to Turn 2.
	resBack := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: cachedTurn2, TurnIndex: 2, SlotGroup: 1, Mutable: false, ImmutableAnchorOnly: true},
		{Text: uncachedTurn6, TurnIndex: 6, SlotGroup: 2, Mutable: true},
		{Text: recentTurn8, TurnIndex: 8, SlotGroup: 3, Mutable: false},
	}, false)
	if _, mutatedPrefix := resBack.Rewritten[0]; mutatedPrefix {
		t.Fatalf("CRITICAL: cache_control prefix Turn 2 was mutated!")
	}
	if _, mutatedRecent := resBack.Rewritten[2]; mutatedRecent {
		t.Fatalf("keep_recent Turn 8 must never be mutated")
	}
	rw6, ok := resBack.Rewritten[1]
	if !ok {
		t.Fatalf("expected uncached Turn 6 to fold duplicate block pointing back to cached Turn 2")
	}
	if !strings.Contains(rw6, "shown verbatim in turn 2 — do not re-read]") || !strings.Contains(rw6, "AuditWriterHandler") {
		t.Fatalf("unexpected backward-folded Turn 6:\n%s", rw6)
	}

	// 2. Epoch mode:
	// - Uncommitted turns (Epoch==0) never mutate and are never referenced by committed Epoch 1.
	// - Within Epoch 1, older Turn 2 folds forward to newer Turn 4.
	// - In Epoch 2, Turn 6 folds back to verbatim Turn 4 (Epoch 1) without mutating Epoch 1!
	turn2Ep1 := uncachedTurn6
	turn4Ep1 := "## internal/auth/session.go\n" + formatNumberedBlock(10, "tab", fooLines)
	turn6Ep2 := strings.Join([]string{
		"## internal/auth/session.go",
		formatNumberedBlock(10, "tab", fooLines),
		"",
		"## internal/metrics/sink.go",
		formatNumberedBlock(1, "tab", bazLines),
	}, "\n")
	turn9Recent := "## internal/auth/session.go\n" + formatNumberedBlock(10, "tab", fooLines)

	// Snapshot at Turn 5 (only Epoch 1 committed; Turn 9 is keep_recent Epoch=0).
	resEp1Only := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Ep1, TurnIndex: 2, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: turn4Ep1, TurnIndex: 4, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: turn9Recent, TurnIndex: 9, SlotGroup: 3, Mutable: false, Epoch: 0},
	}, true)
	if rw2, ok := resEp1Only.Rewritten[0]; !ok || !strings.Contains(rw2, "shown verbatim in turn 4") {
		t.Fatalf("expected Epoch 1 Turn 2 to reference Epoch 1 Turn 4 (NOT keep_recent Turn 9), got ok=%v rw=%q", ok, rw2)
	}
	if _, mutatedT4 := resEp1Only.Rewritten[1]; mutatedT4 {
		t.Fatalf("expected Epoch 1 anchor Turn 4 untouched")
	}

	// Snapshot at Turn 9 (Epoch 1 + Epoch 2 committed): Epoch 1 output MUST be 100% byte-identical!
	resEp1And2 := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn2Ep1, TurnIndex: 2, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: turn4Ep1, TurnIndex: 4, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: turn6Ep2, TurnIndex: 6, SlotGroup: 3, Mutable: true, Epoch: 2},
		{Text: turn9Recent, TurnIndex: 9, SlotGroup: 4, Mutable: false, Epoch: 0},
	}, true)
	if resEp1And2.Rewritten[0] != resEp1Only.Rewritten[0] {
		t.Fatalf("epoch prefix stability violated! Epoch 1 Turn 2 changed across turns:\nwant=%q\ngot =%q",
			resEp1Only.Rewritten[0], resEp1And2.Rewritten[0])
	}
	if rw6Ep2, ok := resEp1And2.Rewritten[2]; !ok || !strings.Contains(rw6Ep2, "shown verbatim in turn 4") || !strings.Contains(rw6Ep2, "MetricsSinkHandler") {
		t.Fatalf("expected Epoch 2 Turn 6 to fold pointing back to verbatim Epoch 1 Turn 4, got ok=%v rw=%q", ok, rw6Ep2)
	}
}

func TestDeduplicateCodeBlocksFencedMultiBlockLongPathAndDistilledEpochGuard(t *testing.T) {
	// 1. Generic fenced blocks (no file header, no line numbers) across turns + CRLF normalization.
	tsBody := strings.Join([]string{
		"export async function syncWorkspaceGraph(repoRoot: string, maxFiles: number): Promise<GraphStats> {",
		"  const scanner = new FileScanner(repoRoot, { ignoreGit: true });",
		"  const files = await scanner.collect(maxFiles);",
		"  let indexed = 0;",
		"  for (const file of files) {",
		"    await indexSourceFile(file);",
		"    indexed += 1;",
		"  }",
		"  return { files: indexed, status: 'ready' };",
		"}",
	}, "\n")
	turn1Fence := "Analysis result:\n```ts\n" + strings.ReplaceAll(tsBody, "\n", "\r\n") + "\n```\nDone."
	turn4Fence := "Latest snippet:\n```ts\n" + tsBody + "\n```"

	resFence := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn1Fence, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: turn4Fence, TurnIndex: 4, SlotGroup: 2, Mutable: false},
	}, false)
	rw1, ok := resFence.Rewritten[0]
	if !ok || !strings.Contains(rw1, "[babel-ref: duplicate code block (ts snippet, 10 lines, sha256:") || !strings.Contains(rw1, "shown verbatim in turn 4") {
		t.Fatalf("expected fenced ts snippet to fold pointing to turn 4, got ok=%v rw=%q", ok, rw1)
	}
	if !strings.HasPrefix(rw1, "Analysis result:\n") || !strings.HasSuffix(rw1, "\nDone.") {
		t.Fatalf("expected surrounding prose around fenced block preserved verbatim, got:\n%q", rw1)
	}

	// 2. Multi-block turn folding TWO distinct spans to two different later turns cleanly.
	aLines := makeSampleGoLines("Alpha", 10)
	bLines := makeSampleGoLines("Beta", 10)
	cLines := makeSampleGoLines("Gamma", 10)
	turnMulti := strings.Join([]string{
		"## pkg/alpha.go",
		formatNumberedBlock(1, "tab", aLines),
		"",
		"## pkg/beta.go",
		formatNumberedBlock(50, "tab", bLines),
		"",
		"## pkg/gamma.go",
		formatNumberedBlock(1, "tab", cLines),
	}, "\n")
	turnA := formatNumberedBlock(1, "arrow", aLines)
	turnB := formatNumberedBlock(50, "arrow", bLines)

	resMulti := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turnMulti, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: turnA, TurnIndex: 3, SlotGroup: 2, Mutable: false},
		{Text: turnB, TurnIndex: 4, SlotGroup: 3, Mutable: false},
	}, false)
	rwMulti, ok := resMulti.Rewritten[0]
	if !ok {
		t.Fatalf("expected multi-block turn to be rewritten")
	}
	if !strings.Contains(rwMulti, "pkg/alpha.go:1-10, 10 lines") || !strings.Contains(rwMulti, "shown verbatim in turn 3") {
		t.Fatalf("missing alpha back-ref to turn 3:\n%s", rwMulti)
	}
	if !strings.Contains(rwMulti, "pkg/beta.go:50-59, 10 lines") || !strings.Contains(rwMulti, "shown verbatim in turn 4") {
		t.Fatalf("missing beta back-ref to turn 4:\n%s", rwMulti)
	}
	if !strings.Contains(rwMulti, "GammaHandler") {
		t.Fatalf("expected non-duplicate gamma.go preserved verbatim:\n%s", rwMulti)
	}

	// 3. Rule 3 strict positive savings: when a very long path makes pointer >= original span, NEVER fold.
	barely160 := make([]string, 8)
	for i := range barely160 {
		barely160[i] = fmt.Sprintf("x%d := calc(%02d) // pad", i, i) // 22 bytes * 8 + 7 = 183 bytes
	}
	longPath := "services/platform/enterprise/observability/telemetry/pipelines/v2/handlers/middleware/auth/verification/token_validator_impl.go"
	turnLongPath1 := "## " + longPath + "\n" + formatNumberedBlock(1, "tab", barely160)
	turnLongPath2 := "## " + longPath + "\n" + formatNumberedBlock(1, "tab", barely160)
	resNoGain := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turnLongPath1, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: turnLongPath2, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if rw, folded := resNoGain.Rewritten[0]; folded && len(rw) >= len(turnLongPath1) {
		t.Fatalf("Rule 3 violated: folded block did not strictly reduce byte length (%d -> %d)", len(turnLongPath1), len(rw))
	}

	// 4. Epoch mode guard: an oversized Epoch 1 turn (>= MinToolResultDistillRunes) eligible for
	// lossy distillation MUST NOT be registered as a verbatim anchor (neither within its epoch nor
	// for later epochs), so epoch distillation runs cleanly and never leaves a dangling "shown verbatim" ref.
	hugeLines := makeSampleGoLines("HugeEp1", 55) // > 2000 runes
	hugeEp1 := "## pkg/huge.go\n" + formatNumberedBlock(1, "colon", hugeLines)
	hugeEp1Superset := "## pkg/huge.go\n" + formatNumberedBlock(1, "colon", append(append([]string(nil), hugeLines...), "// extra trailing line 56"))
	if len(hugeEp1) < MinToolResultDistillRunes {
		t.Fatalf("test setup expected hugeEp1 >= %d bytes, got %d", MinToolResultDistillRunes, len(hugeEp1))
	}
	ep2Partial := hugeEp1 + "\n\n## pkg/gamma.go\n" + formatNumberedBlock(1, "tab", cLines)
	resDistillGuard := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: hugeEp1, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: hugeEp1Superset, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: ep2Partial, TurnIndex: 6, SlotGroup: 3, Mutable: true, Epoch: 2},
	}, true)
	if len(resDistillGuard.Rewritten) != 0 {
		t.Fatalf("expected oversized distilling epoch turns NOT to act as verbatim anchors within or across epochs, got:\n%+v", resDistillGuard.Rewritten)
	}

	// 5. Colon-without-space vs colon-with-space gutter preserves exact code indentation across arrow Read.
	var noSpaceColon strings.Builder
	for i, line := range aLines {
		fmt.Fprintf(&noSpaceColon, "%d:%s\n", 1+i, line)
	}
	bNoSpace := ExtractCodeBlocks(strings.TrimSuffix(noSpaceColon.String(), "\n"))
	bArrow := ExtractCodeBlocks(formatNumberedBlock(1, "arrow", aLines))
	if len(bNoSpace) != 1 || len(bArrow) != 1 || bNoSpace[0].Hash != bArrow[0].Hash {
		t.Fatalf("expected no-space colon gutter to preserve exact indentation and match arrow Read hash")
	}
}

func TestCodeBlockDedupAuditRegressions_SpaceEditAndLeadingZeroTSV(t *testing.T) {
	// Audit #7: 1-byte space edit in pipe/colon numbered block with empty lines MUST NOT fold.
	longVal := strings.Repeat("payload_value_segment_", 9) // >160 bytes on line 1 alone
	pipeNoSpace := strings.Join([]string{
		"1|" + longVal,
		"2|", "3|", "4|", "5|", "6|", "7|", "8|",
	}, "\n")
	pipeWithSpace := strings.Join([]string{
		"1| " + longVal,
		"2|", "3|", "4|", "5|", "6|", "7|", "8|",
	}, "\n")
	resPipeSpace := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: pipeNoSpace, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: pipeWithSpace, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resPipeSpace.Rewritten) != 0 {
		t.Fatalf("Audit #7 regression: 1-byte space edit in pipe block with empty lines falsely folded:\n%q", resPipeSpace.Rewritten[0])
	}

	// Uniform +1-space shift between two colon-numbered blocks MUST NOT fold.
	aLines := makeSampleGoLines("IndentShift", 10)
	var colonNoSpace, colonSpaced strings.Builder
	for i, l := range aLines {
		fmt.Fprintf(&colonNoSpace, "%d:%s\n", 1+i, l)
		fmt.Fprintf(&colonSpaced, "%d: %s\n", 1+i, l)
	}
	resColonShift := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: strings.TrimSuffix(colonNoSpace.String(), "\n"), TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: strings.TrimSuffix(colonSpaced.String(), "\n"), TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resColonShift.Rewritten) != 0 {
		t.Fatalf("Audit #7 regression: colon no-space vs spaced block falsely folded:\n%q", resColonShift.Rewritten[0])
	}

	// Cross-format matching (colon spaced vs arrow Read) MUST continue to work.
	resCrossFmt := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: strings.TrimSuffix(colonSpaced.String(), "\n"), TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: formatNumberedBlock(1, "arrow", aLines), TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if _, ok := resCrossFmt.Rewritten[0]; !ok {
		t.Fatalf("expected cross-format colon-spaced vs arrow Read to still fold cleanly")
	}

	// Audit #9a: Leading-zero IDs (01..08) must NOT be parsed as line numbers or fold against 1..8.
	var zeroPadded, plainTab strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&zeroPadded, "%02d\trecord_row_alpha_beta_gamma_%02d\n", i, i)
		fmt.Fprintf(&plainTab, "%d\trecord_row_alpha_beta_gamma_%02d\n", i, i)
	}
	if blks := ExtractCodeBlocks(strings.TrimSuffix(zeroPadded.String(), "\n")); len(blks) != 0 {
		t.Fatalf("Audit #9 regression: leading-zero ID rows should not be extracted as line-numbered code, got %+v", blks)
	}
	resLeadingZero := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: strings.TrimSuffix(zeroPadded.String(), "\n"), TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: strings.TrimSuffix(plainTab.String(), "\n"), TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resLeadingZero.Rewritten) != 0 {
		t.Fatalf("Audit #9 regression: leading-zero IDs falsely folded against unpadded IDs")
	}

	// Audit #9b: Fenced ```tsv / ```csv blocks must NOT strip first numeric column as line numbers.
	tsvZero := "```tsv\n" + strings.TrimSuffix(zeroPadded.String(), "\n") + "\n```"
	tsvPlain := "```tsv\n" + strings.TrimSuffix(plainTab.String(), "\n") + "\n```"
	bTSV := ExtractCodeBlocks(tsvPlain)
	if len(bTSV) != 1 || bTSV[0].StartLine != 0 || !strings.HasPrefix(bTSV[0].NormalizedBody, "1\trecord_row_") {
		t.Fatalf("Audit #9 regression: fenced tsv stripped first numeric column: %+v", bTSV)
	}
	resTSVDiff := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: tsvZero, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: tsvPlain, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if len(resTSVDiff.Rewritten) != 0 {
		t.Fatalf("Audit #9 regression: distinct fenced tsv blocks (01..10 vs 1..10) falsely folded")
	}
	// Identical fenced tsv blocks still deduplicate cleanly via exact SHA-256.
	resTSVSame := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: tsvPlain, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: tsvPlain, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if _, ok := resTSVSame.Rewritten[0]; !ok {
		t.Fatalf("expected identical fenced tsv blocks to deduplicate by exact SHA-256")
	}
}

func TestEpochModeOversizedCodeBlockDedupAndPrefixStability(t *testing.T) {
	// 1. Oversized (>=2000 runes) NON-distilling 18-line Read/codegraph/fenced turns:
	// Turn stays verbatim under epoch distillation (<30 lines), so it anchors both
	// within Epoch 1 AND across Epoch 2 with 100% Epoch 1 prefix stability.
	long18 := make([]string, 18)
	long18[0] = "export async function verifyWorkspaceSessionToken(ctx: RequestContext, rawToken: string, policy: VerificationPolicy): Promise<SessionResult> {"
	for i := 1; i < 17; i++ {
		long18[i] = fmt.Sprintf("  const check_%02d = await evaluateSignatureConstraint(ctx, rawToken, policy.rules[%d], 'strict_mode_segment_%02d'); if (!check_%02d.ok) return reject(check_%02d);", i, i, i, i, i)
	}
	long18[17] = "  return { ok: true, subject: ctx.subject, verifiedAt: Date.now(), auditDigest: computeAuditDigest(rawToken) }; }"

	wrap18 := func(step int, mode string) string {
		switch mode {
		case "arrow":
			return fmt.Sprintf("Read step %d:\n%s", step, formatNumberedBlock(1, "arrow", long18))
		case "tab":
			return fmt.Sprintf("Explore step %d:\n## src/auth/verify.ts\n%s", step, formatNumberedBlock(1, "tab", long18))
		default:
			return fmt.Sprintf("Snippet step %d:\n```ts\n%s\n```", step, strings.Join(long18, "\n"))
		}
	}
	if len(wrap18(1, "arrow")) < MinToolResultDistillRunes {
		t.Fatalf("expected 18-line sample >= %d runes, got %d bytes", MinToolResultDistillRunes, len(wrap18(1, "arrow")))
	}
	if mut := ProbeEpochTurnMutation(wrap18(1, "arrow"), nil); mut.WillDistill {
		t.Fatalf("expected 18-line sample not to trigger epoch distillation, got %+v", mut)
	}

	ep1Turns18 := []CodeBlockTurn{
		{Text: wrap18(1, "tab"), TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: wrap18(2, "arrow"), TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: wrap18(3, "arrow"), TurnIndex: 3, SlotGroup: 3, Mutable: true, Epoch: 1},
		{Text: wrap18(4, "arrow"), TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
		{Text: wrap18(5, "arrow"), TurnIndex: 5, SlotGroup: 5, Mutable: false, Epoch: 0},
	}
	res18Ep1 := DeduplicateCodeBlocksAcrossTurns(ep1Turns18, true)
	for idx := 0; idx < 3; idx++ {
		if rw, ok := res18Ep1.Rewritten[idx]; !ok || !strings.Contains(rw, "shown verbatim in turn 4") {
			t.Fatalf("18-line Epoch 1 turn %d expected fold to turn 4, got ok=%v rw=%q", idx+1, ok, rw)
		}
	}
	if _, mutatedAnchor := res18Ep1.Rewritten[3]; mutatedAnchor || !res18Ep1.UsedAsAnchor[3] {
		t.Fatalf("18-line Epoch 1 turn 4 must remain verbatim anchor")
	}

	ep1And2Turns18 := []CodeBlockTurn{
		{Text: wrap18(1, "tab"), TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: wrap18(2, "arrow"), TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: wrap18(3, "arrow"), TurnIndex: 3, SlotGroup: 3, Mutable: true, Epoch: 1},
		{Text: wrap18(4, "arrow"), TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
		{Text: wrap18(5, "tab"), TurnIndex: 5, SlotGroup: 5, Mutable: true, Epoch: 2},
		{Text: wrap18(6, "arrow"), TurnIndex: 6, SlotGroup: 6, Mutable: true, Epoch: 2},
		{Text: wrap18(7, "tab"), TurnIndex: 7, SlotGroup: 7, Mutable: true, Epoch: 2},
		{Text: wrap18(8, "arrow"), TurnIndex: 8, SlotGroup: 8, Mutable: true, Epoch: 2},
		{Text: wrap18(9, "arrow"), TurnIndex: 9, SlotGroup: 9, Mutable: false, Epoch: 0},
	}
	res18Ep1And2 := DeduplicateCodeBlocksAcrossTurns(ep1And2Turns18, true)
	for idx := 0; idx < 4; idx++ {
		if res18Ep1And2.Rewritten[idx] != res18Ep1.Rewritten[idx] {
			t.Fatalf("18-line Epoch 1 prefix drift at turn %d", idx+1)
		}
	}
	for idx := 4; idx < 8; idx++ {
		if rw, ok := res18Ep1And2.Rewritten[idx]; !ok || !strings.Contains(rw, "shown verbatim in turn 4") {
			t.Fatalf("18-line Epoch 2 turn %d expected fold back to turn 4, got ok=%v rw=%q", idx+1, ok, rw)
		}
	}

	// 2. Oversized (>=2000 runes) DISTILLING 65-line Read/codegraph turns:
	// Exact repeats within Epoch 1 fold losslessly onto verbatim Turn 4 (beating lossy
	// distillation), CommitEpoch promotes Turn 4, and Epoch 2 folds all 4 copies back to Turn 4.
	lines65 := makeSampleGoLines("DistillableLarge", 65)
	wrap65 := func(step int, style string) string {
		if style == "tab" {
			return fmt.Sprintf("Explore step %d:\n## internal/auth/large.go\n%s", step, formatNumberedBlock(1, "tab", lines65))
		}
		return fmt.Sprintf("Read step %d:\n%s", step, formatNumberedBlock(1, "arrow", lines65))
	}
	if mut := ProbeEpochTurnMutation(wrap65(4, "arrow"), nil); !mut.WillDistill {
		t.Fatalf("expected 65-line arrow Read to be epoch-distillable, got %+v", mut)
	}

	ep1Turns65 := []CodeBlockTurn{
		{Text: wrap65(1, "tab"), TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: wrap65(2, "arrow"), TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: wrap65(3, "tab"), TurnIndex: 3, SlotGroup: 3, Mutable: true, Epoch: 1},
		{Text: wrap65(4, "arrow"), TurnIndex: 4, SlotGroup: 4, Mutable: true, Epoch: 1},
		{Text: wrap65(5, "arrow"), TurnIndex: 5, SlotGroup: 5, Mutable: false, Epoch: 0},
	}
	res65Ep1 := DeduplicateCodeBlocksAcrossTurns(ep1Turns65, true)
	for idx := 0; idx < 3; idx++ {
		if rw, ok := res65Ep1.Rewritten[idx]; !ok || !strings.Contains(rw, "shown verbatim in turn 4") {
			t.Fatalf("65-line Epoch 1 turn %d expected exact fold to turn 4, got ok=%v rw=%q", idx+1, ok, rw)
		}
	}
	if !res65Ep1.UsedAsAnchor[3] {
		t.Fatalf("65-line Epoch 1 turn 4 must be marked UsedAsAnchor")
	}

	ep1And2Turns65 := append(append([]CodeBlockTurn(nil), ep1Turns65[:4]...),
		CodeBlockTurn{Text: wrap65(5, "tab"), TurnIndex: 5, SlotGroup: 5, Mutable: true, Epoch: 2},
		CodeBlockTurn{Text: wrap65(6, "arrow"), TurnIndex: 6, SlotGroup: 6, Mutable: true, Epoch: 2},
		CodeBlockTurn{Text: wrap65(7, "tab"), TurnIndex: 7, SlotGroup: 7, Mutable: true, Epoch: 2},
		CodeBlockTurn{Text: wrap65(8, "arrow"), TurnIndex: 8, SlotGroup: 8, Mutable: true, Epoch: 2},
		CodeBlockTurn{Text: wrap65(9, "arrow"), TurnIndex: 9, SlotGroup: 9, Mutable: false, Epoch: 0},
	)
	res65Ep1And2 := DeduplicateCodeBlocksAcrossTurns(ep1And2Turns65, true)
	for idx := 0; idx < 4; idx++ {
		if res65Ep1And2.Rewritten[idx] != res65Ep1.Rewritten[idx] {
			t.Fatalf("65-line Epoch 1 prefix drift at turn %d", idx+1)
		}
	}
	for idx := 4; idx < 8; idx++ {
		if rw, ok := res65Ep1And2.Rewritten[idx]; !ok || !strings.Contains(rw, "shown verbatim in turn 4") {
			t.Fatalf("65-line Epoch 2 turn %d expected fold back to verbatim turn 4, got ok=%v rw=%q", idx+1, ok, rw)
		}
	}

	// 3. Caller rejection safety: if Epoch 1 rewrites are NOT adopted, CommitEpoch MUST NOT
	// promote the tentative distilling anchor to Epoch 2 (preventing dangling references).
	dReject := NewCodeBlockEpochDeduper(ep1And2Turns65)
	ep1Res := dReject.ResolveEpoch(1, nil, nil)
	if len(ep1Res.Rewritten) != 3 {
		t.Fatalf("expected 3 candidate rewrites in Epoch 1, got %d", len(ep1Res.Rewritten))
	}
	dReject.CommitEpoch(1, nil) // caller rejected all Epoch 1 rewrites -> Turn 4 will be distilled!
	ep2Res := dReject.ResolveEpoch(2, nil, nil)
	for _, fold := range ep2Res.Folds {
		if fold.AnchorTurnIdx == 3 {
			t.Fatalf("dangling ref: Epoch 2 referenced unpromoted Epoch 1 Turn 4: %+v", fold)
		}
	}
}

func TestCodeBlockDedupSprint3HeadersMidEditWindowsAndLargePerf(t *testing.T) {
	jwtLines := makeSampleGoLines("JWTVerify", 16)
	storeLines := makeSampleGoLines("StoreLoad", 12)
	auditLines := makeSampleGoLines("AuditEmit", 10)

	// 1. Real codegraph_explore box-drawing banners, bold headings, and standalone path:range headers.
	exploreMixedHeaders := strings.Join([]string{
		"── internal/auth/jwt.go:10-25 ──",
		formatNumberedBlock(10, "tab", jwtLines),
		"",
		"─── internal/auth/store.go (lines 1-12) ───",
		formatNumberedBlock(1, "pipe", storeLines),
		"",
		"internal/audit/emit.go:30-39",
		formatNumberedBlock(30, "colon", auditLines),
		"",
		"### **internal/auth/jwt.go**",
		"```go",
		strings.Join(jwtLines, "\n"),
		"```",
	}, "\n")
	blks := ExtractCodeBlocks(exploreMixedHeaders)
	if len(blks) != 4 {
		t.Fatalf("expected 4 blocks from real codegraph_explore headers, got %d: %+v", len(blks), blks)
	}
	if blks[0].FilePath != "internal/auth/jwt.go" || blks[1].FilePath != "internal/auth/store.go" ||
		blks[2].FilePath != "internal/audit/emit.go" || blks[3].FilePath != "internal/auth/jwt.go" {
		t.Fatalf("unexpected extracted paths: [%q, %q, %q, %q]", blks[0].FilePath, blks[1].FilePath, blks[2].FilePath, blks[3].FilePath)
	}

	// 2. Numeric headings ("## 1.2 Overview") and prose slash pairs ("## Request/Response")
	// MUST NOT be misclassified as file paths, so identical snippets still deduplicate cleanly.
	turnHeadingA := "## 1.2 Request/Response Flow\n```go\n" + strings.Join(jwtLines, "\n") + "\n```"
	turnHeadingB := "## 2.3 Read/Write Flow\n```go\n" + strings.Join(jwtLines, "\n") + "\n```"
	if bA := ExtractCodeBlocks(turnHeadingA); len(bA) != 1 || bA[0].FilePath != "" {
		t.Fatalf("numeric heading falsely classified as FilePath: %+v", bA)
	}
	resHeadings := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turnHeadingA, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: turnHeadingB, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if _, ok := resHeadings.Rewritten[0]; !ok {
		t.Fatalf("expected identical code blocks under numeric headings 1.2 vs 2.3 to deduplicate")
	}

	// 3. Multi-file codegraph_explore where 1 file repeats, 1 file is new, and 1 file is edited mid-conversation.
	editedStore := append([]string(nil), storeLines...)
	editedStore[4] = strings.Replace(editedStore[4], "err != nil", "err == nil", 1)

	turn1Explore := strings.Join([]string{
		"── internal/auth/jwt.go:10-25 ──",
		formatNumberedBlock(10, "tab", jwtLines),
		"",
		"── internal/auth/store.go:1-12 ──",
		formatNumberedBlock(1, "tab", storeLines),
	}, "\n")
	turn2Edit := "Edited internal/auth/store.go line 5 successfully."
	turn3ExploreAfterEdit := strings.Join([]string{
		"── internal/auth/jwt.go:10-25 ──",
		formatNumberedBlock(10, "tab", jwtLines),
		"",
		"── internal/auth/store.go:1-12 ──",
		formatNumberedBlock(1, "tab", editedStore),
		"",
		"── internal/audit/emit.go:30-39 ──",
		formatNumberedBlock(30, "tab", auditLines),
	}, "\n")
	resMidEdit := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: turn1Explore, TurnIndex: 1, SlotGroup: 1, ToolName: "codegraph_explore", Mutable: true},
		{Text: turn2Edit, TurnIndex: 2, SlotGroup: 2, ToolName: "Edit", Mutable: true},
		{Text: turn3ExploreAfterEdit, TurnIndex: 3, SlotGroup: 3, ToolName: "codegraph_explore", Mutable: false},
	}, false)
	rw1, ok := resMidEdit.Rewritten[0]
	if !ok {
		t.Fatalf("expected unchanged jwt.go in turn 1 to fold to turn 3")
	}
	if !strings.Contains(rw1, "internal/auth/jwt.go:10-25") || !strings.Contains(rw1, "shown verbatim in turn 3") {
		t.Fatalf("expected jwt.go back-ref to turn 3:\n%s", rw1)
	}
	if !strings.Contains(rw1, "StoreLoadHandler") || strings.Contains(rw1, "[babel-ref: duplicate code block (internal/auth/store.go") {
		t.Fatalf("edited store.go MUST NEVER fold to post-edit turn 3:\n%s", rw1)
	}

	// 4. Windows CRLF + backslash paths match POSIX/slash paths cleanly.
	winTurn1 := "C:\\repo\\internal\\auth\\jwt.go:10-25\r\n" + strings.ReplaceAll(formatNumberedBlock(10, "tab", jwtLines), "\n", "\r\n")
	posixTurn2 := "C:/repo/internal/auth/jwt.go:10-25\n" + formatNumberedBlock(10, "arrow", jwtLines)
	resWin := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: winTurn1, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: posixTurn2, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}, false)
	if rwWin, ok := resWin.Rewritten[0]; !ok || !strings.Contains(rwWin, "shown verbatim in turn 2") {
		t.Fatalf("expected Windows CRLF/backslash block to match slash block, got ok=%v rw=%q", ok, rwWin)
	}

	// 5. Large 120KB+ multi-turn tool outputs & sub-range containment complete fast with zero O(n^2) blowup.
	hugeFile := makeSampleGoLines("MegaService", 1800) // ~140KB
	hugeRead := "── services/mega/handler.go:1-1800 ──\n" + formatNumberedBlock(1, "arrow", hugeFile)
	if len(hugeRead) < 120*1024 {
		t.Fatalf("expected >120KB test payload, got %d bytes", len(hugeRead))
	}
	subSlice := "── services/mega/handler.go:400-449 ──\n" + formatNumberedBlock(400, "tab", hugeFile[399:449])
	otherHuge := makeSampleGoLines("OtherService", 1800)
	otherRead := "── services/other/handler.go:1-1800 ──\n" + formatNumberedBlock(1, "arrow", otherHuge)

	resLarge := DeduplicateCodeBlocksAcrossTurns([]CodeBlockTurn{
		{Text: subSlice, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: otherRead, TurnIndex: 2, SlotGroup: 2, Mutable: true},
		{Text: hugeRead, TurnIndex: 3, SlotGroup: 3, Mutable: false},
	}, false)
	if rwSub, ok := resLarge.Rewritten[0]; !ok || !strings.Contains(rwSub, "services/mega/handler.go:400-449") || !strings.Contains(rwSub, "shown verbatim in turn 3") {
		t.Fatalf("expected 50-line slice to fold via sub-range containment against 140KB file, got ok=%v rw=%q", ok, rwSub)
	}
}

func TestHashNormalizedCodeLinesEquivalenceAndConcurrency(t *testing.T) {
	cases := [][]string{
		nil,
		{""},
		{"", ""},
		{"single line"},
		{"line1", "line2", "line3"},
		{strings.Repeat("a", 4095), "x"},
		{strings.Repeat("b", 4096), "y"},
		{strings.Repeat("c", 4097), strings.Repeat("d", 10000), "z"},
		{strings.Repeat("中", 2000), "", strings.Repeat("e", 4096)},
	}
	for i, lines := range cases {
		got := hashNormalizedCodeLines(lines)
		want := sha256.Sum256([]byte(strings.Join(lines, "\n")))
		if got != want {
			t.Fatalf("case %d hash mismatch: got=%x want=%x", i, got, want)
		}
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			lines := makeSampleGoLines(fmt.Sprintf("Worker%d", id), 30)
			lines = append(lines, strings.Repeat("long_line_", 600))
			want := sha256.Sum256([]byte(strings.Join(lines, "\n")))
			for iter := 0; iter < 50; iter++ {
				if got := hashNormalizedCodeLines(lines); got != want {
					t.Errorf("goroutine %d iter %d hash mismatch", id, iter)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkExtractCodeBlocks(b *testing.B) {
	fileA := makeSampleGoLines("AuthService", 180)
	fileB := makeSampleGoLines("OrderStore", 160)
	fileC := makeSampleGoLines("WorkerLoop", 140)
	multi := strings.Join([]string{
		"── internal/auth/jwt.go:1-180 ──",
		formatNumberedBlock(1, "arrow", fileA),
		"",
		"## internal/store/order.go:10-169",
		formatNumberedBlock(10, "tab", fileB),
		"",
		"File: cmd/worker/run.go",
		"```go",
		strings.Join(fileC, "\n"),
		"```",
	}, "\n")
	plainLog := strings.Repeat("2026-12-17T09:00:00Z INFO request_id=abc123 path=/api/v1/orders status=200 latency_ms=14\n", 400)

	b.Run("multi_file_480L", func(b *testing.B) {
		b.SetBytes(int64(len(multi)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			blks := ExtractCodeBlocks(multi)
			if len(blks) != 3 {
				b.Fatalf("expected 3 blocks, got %d", len(blks))
			}
		}
	})

	b.Run("plain_log_no_blocks_400L", func(b *testing.B) {
		b.SetBytes(int64(len(plainLog)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if blks := ExtractCodeBlocks(plainLog); len(blks) != 0 {
				b.Fatalf("expected 0 blocks, got %d", len(blks))
			}
		}
	})
}

func TestS9CodeBlockExtractLRUMemoParityEvictionAndConcurrency(t *testing.T) {
	cache := newCodeBlockExtractLRUCache(3, 64*1024)

	makeTurn := func(tag string, lines int) string {
		code := makeSampleGoLines(tag, lines)
		return fmt.Sprintf("File: internal/%s.go\n```go\n%s\n```", tag, strings.Join(code, "\n"))
	}
	t1 := makeTurn("Alpha", 20)
	t2 := makeTurn("Beta", 20)
	t3 := makeTurn("Gamma", 20)
	t4 := makeTurn("Delta", 20)
	plain := strings.Repeat("INFO request_id=abc latency=12ms\n", 20)

	// Positive + negative parity against raw ExtractCodeBlocks.
	for _, txt := range []string{t1, t2, t3, plain} {
		want := ExtractCodeBlocks(txt)
		got1 := cache.getOrExtractReadOnly(txt)
		got2 := cache.getOrExtractReadOnly(txt)
		if len(got1) != len(want) || len(got2) != len(want) {
			t.Fatalf("memo block count mismatch: got1=%d got2=%d want=%d", len(got1), len(got2), len(want))
		}
		for i := range want {
			if got1[i].Hash != want[i].Hash || got1[i].NormalizedBody != want[i].NormalizedBody || got1[i].StartOffset != want[i].StartOffset || got1[i].EndOffset != want[i].EndOffset {
				t.Fatalf("memo block %d mismatch", i)
			}
			// Clipped capacity prevents accidental append from mutating cached backing array.
			if cap(got1) != len(got1) || cap(got1[i].Lines) != len(got1[i].Lines) {
				t.Fatalf("expected capacity-clipped cached slices, got cap=%d/%d len=%d/%d", cap(got1), cap(got1[i].Lines), len(got1), len(got1[i].Lines))
			}
		}
	}

	// Clone helper returns an isolated mutable copy.
	cloned := cloneExtractedCodeBlocks(cache.getOrExtractReadOnly(t1))
	cloned[0].Lines[0] = "MUTATED"
	if again := cache.getOrExtractReadOnly(t1); again[0].Lines[0] == "MUTATED" {
		t.Fatal("mutating cloned block polluted cached entry")
	}

	// Capacity bound (maxEntries = 3) must hold after inserting t4.
	_ = cache.getOrExtractReadOnly(t4)
	cache.mu.Lock()
	if len(cache.entries) > 3 {
		cache.mu.Unlock()
		t.Fatalf("expected LRU len <= 3, got %d", len(cache.entries))
	}
	cache.mu.Unlock()

	// Concurrent -race stress across positive and negative turns.
	inputs := []string{t1, t2, t3, t4, plain}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 50; iter++ {
				txt := inputs[(id+iter)%len(inputs)]
				blks := defaultCodeBlockExtractMemo.getOrExtractReadOnly(txt)
				if txt == plain && len(blks) != 0 {
					t.Errorf("expected 0 blocks for plain log")
					return
				}
				if txt != plain && len(blks) != 1 {
					t.Errorf("expected 1 block, got %d", len(blks))
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkCodeBlockEpochDedup_MultiTurn30(b *testing.B) {
	// Simulate a 30-turn coding-agent conversation where historical tool outputs
	// stay identical across subsequent requests while 2 files recur across epochs.
	const numTurns = 30
	turns := make([]CodeBlockTurn, numTurns)
	sharedA := formatNumberedBlock(1, "arrow", makeSampleGoLines("SharedAuth", 120))
	sharedB := formatNumberedBlock(1, "tab", makeSampleGoLines("SharedOrder", 100))
	for i := 0; i < numTurns; i++ {
		var txt string
		switch {
		case i%7 == 0:
			txt = "## internal/auth/service.go:1-120\n" + sharedA
		case i%5 == 0:
			txt = "## internal/order/store.go:1-100\n" + sharedB
		default:
			txt = fmt.Sprintf("## internal/pkg%02d/handler.go:1-90\n%s", i, formatNumberedBlock(1, "arrow", makeSampleGoLines(fmt.Sprintf("Handler%02d", i), 90)))
		}
		ep := 1 + i/6
		mutable := i < numTurns-3
		if !mutable {
			ep = 0
		}
		turns[i] = CodeBlockTurn{
			Text:      txt,
			TurnIndex: i + 1,
			SlotGroup: i + 1,
			Mutable:   mutable,
			Epoch:     ep,
		}
	}
	noopProbe := func(string) EpochTurnMutation { return EpochTurnMutation{} }

	b.Run("unmemoized_extract_30turns", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			totalBlocks := 0
			for _, turn := range turns {
				totalBlocks += len(ExtractCodeBlocks(turn.Text))
			}
			if totalBlocks != numTurns {
				b.Fatalf("expected %d blocks, got %d", numTurns, totalBlocks)
			}
		}
	})

	b.Run("memoized_extract_30turns_warm", func(b *testing.B) {
		for _, turn := range turns {
			_ = defaultCodeBlockExtractMemo.getOrExtractReadOnly(turn.Text)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			totalBlocks := 0
			for _, turn := range turns {
				totalBlocks += len(defaultCodeBlockExtractMemo.getOrExtractReadOnly(turn.Text))
			}
			if totalBlocks != numTurns {
				b.Fatalf("expected %d blocks, got %d", numTurns, totalBlocks)
			}
		}
	})

	b.Run("memoized_epoch_deduper_30turns_warm", func(b *testing.B) {
		// Warm the LRU memo with one prior request (steady state on turns 2..N).
		_ = NewCodeBlockEpochDeduperWithMutationProbe(turns, noopProbe)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			d := NewCodeBlockEpochDeduperWithMutationProbe(turns, noopProbe)
			if len(d.Epochs()) == 0 {
				b.Fatal("expected committed epochs")
			}
			for _, ep := range d.Epochs() {
				res := d.ResolveEpoch(ep, nil, nil)
				adopted := make(map[int]bool, len(res.Rewritten))
				for idx := range res.Rewritten {
					adopted[idx] = true
				}
				d.CommitEpoch(ep, adopted)
			}
		}
	})
}
