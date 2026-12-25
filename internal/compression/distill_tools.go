package compression

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

func looksLikeGitDiff(cleaned string) bool {
	hasDiffGit := strings.Contains(cleaned, "diff --git ")
	if !hasDiffGit {
		if !strings.Contains(cleaned, "--- ") || !strings.Contains(cleaned, "+++ ") || !strings.Contains(cleaned, "@@ ") {
			return false
		}
	}
	if strings.HasPrefix(cleaned, "[Babel 历史工具输出蒸馏：git diff ") {
		return true
	}
	diffHeaders := 0
	hunkOrMeta := 0
	minusHdr := 0
	plusHdr := 0
	diffBodyLines := 0
	nonEmpty := 0
	diffStarted := false
	inFileHeader := false
	inHunk := false
	preDiffNonEmpty := 0
	postDiffNonEmpty := 0
	postDiffBodyLines := 0
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		isNonEmpty := strings.TrimSpace(line) != ""
		if isNonEmpty {
			nonEmpty++
		}
		isDiffLine := false
		switch {
		case strings.HasPrefix(line, "diff --git "):
			diffStarted = true
			inFileHeader = true
			inHunk = false
			diffHeaders++
			isDiffLine = true
		case strings.HasPrefix(line, "@@ ") || line == "@@":
			if diffStarted || !hasDiffGit {
				diffStarted = true
				inFileHeader = false
				inHunk = true
				hunkOrMeta++
				isDiffLine = true
			}
		case inFileHeader && (strings.HasPrefix(line, "Binary files ") ||
			strings.HasPrefix(line, "rename from ") ||
			strings.HasPrefix(line, "rename to ") ||
			strings.HasPrefix(line, "copy from ") ||
			strings.HasPrefix(line, "copy to ") ||
			strings.HasPrefix(line, "similarity index ") ||
			strings.HasPrefix(line, "dissimilarity index ") ||
			strings.HasPrefix(line, "new file mode ") ||
			strings.HasPrefix(line, "deleted file mode ") ||
			strings.HasPrefix(line, "old mode ") ||
			strings.HasPrefix(line, "new mode ")):
			hunkOrMeta++
			isDiffLine = true
		case inFileHeader && strings.HasPrefix(line, "index "):
			isDiffLine = true
		case strings.HasPrefix(line, "--- "):
			if !hasDiffGit && !inFileHeader && !strings.HasPrefix(line, "--- PASS:") && !strings.HasPrefix(line, "--- FAIL:") && !strings.HasPrefix(line, "--- SKIP:") {
				diffStarted = true
				inFileHeader = true
				inHunk = false
			}
			if inFileHeader {
				minusHdr++
				isDiffLine = true
			} else if inHunk {
				isDiffLine = true
			}
		case strings.HasPrefix(line, "+++ "):
			if inFileHeader {
				plusHdr++
				isDiffLine = true
			} else if inHunk {
				isDiffLine = true
			}
		case inHunk && (strings.HasPrefix(line, `\ No newline at end of file`) ||
			(len(line) > 0 && (line[0] == '+' || line[0] == '-' || line[0] == ' '))):
			isDiffLine = true
		default:
			if isNonEmpty {
				inFileHeader = false
				inHunk = false
			}
		}
		if isDiffLine {
			diffBodyLines++
		}
		if diffStarted {
			if isNonEmpty {
				postDiffNonEmpty++
			}
			if isDiffLine {
				postDiffBodyLines++
			}
		} else if isNonEmpty {
			preDiffNonEmpty++
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	validStructure := (diffHeaders >= 1 && hunkOrMeta >= 1) || (diffHeaders == 0 && minusHdr >= 1 && plusHdr >= 1 && hunkOrMeta >= 2)
	if !validStructure || nonEmpty == 0 {
		return false
	}
	if diffBodyLines*2 >= nonEmpty {
		return true
	}
	// Route build/command logs (~75-150 lines) followed by a genuine multi-file/multi-hunk
	// git diff to the diff distiller when the diff dominates everything from its first
	// header onward, while keeping tiny-diff + large-log payloads routed to log compaction.
	isMultiHunkOrFile := diffHeaders >= 2 || hunkOrMeta >= 2
	if isMultiHunkOrFile && preDiffNonEmpty <= 180 && postDiffBodyLines >= 20 && postDiffNonEmpty > 0 && postDiffBodyLines*2 >= postDiffNonEmpty {
		return true
	}
	return false
}

func parseGitDiffMatchingHeaders(rest string) (minusLine, plusLine string, ok bool) {
	if strings.HasPrefix(rest, "a/") && (len(rest)-1)%2 == 0 {
		mid := (len(rest) - 1) / 2
		if mid >= 2 && rest[mid] == ' ' && strings.HasPrefix(rest[mid+1:], "b/") && rest[2:mid] == rest[mid+3:] {
			p := rest[2:mid]
			return "--- a/" + p, "+++ b/" + p, true
		}
	}
	if strings.HasPrefix(rest, `"a/`) && (len(rest)-1)%2 == 0 {
		mid := (len(rest) - 1) / 2
		if mid >= 3 && rest[mid] == ' ' && strings.HasPrefix(rest[mid+1:], `"b/`) && rest[3:mid] == rest[mid+4:] {
			p := rest[3:mid]
			return `--- "a/` + p, `+++ "b/` + p, true
		}
	}
	return "", "", false
}

func isGitDiffIndexLine(line string) bool {
	if !strings.HasPrefix(line, "index ") {
		return false
	}
	rest := line[len("index "):]
	dots := strings.Index(rest, "..")
	if dots <= 0 {
		return false
	}
	left := rest[:dots]
	right := rest[dots+2:]
	if sp := strings.IndexByte(right, ' '); sp >= 0 {
		right = right[:sp]
	}
	if len(left) < 4 || len(right) < 4 {
		return false
	}
	for _, s := range []string{left, right} {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

// distillGitDiffLines losslessly distills unified git diff outputs by folding
// redundant index hashes, matching --- a/P / +++ b/P headers, and unchanged ' '
// hunk context lines while preserving every file header, @@ hunk header, +/-
// change line, /dev/null marker, rename, mode change, and binary notice.
func distillGitDiffLines(lines []string) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	out := make([]string, 0, len(lines))
	folded := 0
	inFileHeader := false
	inHunk := false
	hunkHasChanges := false
	expectedMinus := ""
	expectedPlus := ""
	heldMinusRaw := ""
	hasHeldMinus := false
	var ctxRun []string

	flushHeldMinus := func() {
		if hasHeldMinus {
			out = append(out, heldMinusRaw)
			heldMinusRaw = ""
			hasHeldMinus = false
		}
	}

	flushCtx := func(atEnd bool) {
		if len(ctxRun) == 0 {
			return
		}
		if !hunkHasChanges {
			if atEnd {
				// Hunk had no +/- changes at all; keep context so nothing disappears.
				out = append(out, ctxRun...)
			} else {
				// Leading context lines before the first +/- edit in a hunk.
				folded += len(ctxRun)
			}
		} else if atEnd {
			// Trailing context lines after the last +/- edit in a hunk.
			folded += len(ctxRun)
		} else if len(ctxRun) == 1 {
			out = append(out, ctxRun[0])
		} else {
			out = append(out, fmt.Sprintf("... [folded %d context lines]", len(ctxRun)))
			folded += len(ctxRun) - 1
		}
		ctxRun = ctxRun[:0]
	}

	for idx, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "diff --git ") {
			flushHeldMinus()
			flushCtx(true)
			inFileHeader = true
			inHunk = false
			hunkHasChanges = false
			expectedMinus, expectedPlus, _ = parseGitDiffMatchingHeaders(line[len("diff --git "):])
			out = append(out, rawLine)
			continue
		}
		if strings.HasPrefix(line, "@@ ") || line == "@@" {
			flushHeldMinus()
			flushCtx(true)
			inFileHeader = false
			inHunk = true
			hunkHasChanges = false
			out = append(out, rawLine)
			continue
		}
		if inFileHeader {
			if isGitDiffIndexLine(line) {
				folded++
				continue
			}
			if expectedMinus != "" && line == expectedMinus {
				heldMinusRaw = rawLine
				hasHeldMinus = true
				continue
			}
			if line == "--- /dev/null" {
				flushHeldMinus()
				expectedPlus = ""
				out = append(out, rawLine)
				continue
			}
			if hasHeldMinus {
				if expectedPlus != "" && line == expectedPlus {
					// Both --- a/P and +++ b/P matched diff --git a/P b/P; fold the pair.
					heldMinusRaw = ""
					hasHeldMinus = false
					folded += 2
					continue
				}
				// E.g. +++ /dev/null: preserve both --- a/P and +++ /dev/null.
				flushHeldMinus()
				out = append(out, rawLine)
				continue
			}
			out = append(out, rawLine)
			continue
		}
		if inHunk {
			if len(line) > 0 && (line[0] == '+' || line[0] == '-') {
				flushCtx(false)
				if foldedLine, b64Cnt, _ := foldOversizedBase64DataURIs(rawLine); b64Cnt > 0 {
					out = append(out, foldedLine)
					folded += b64Cnt
				} else {
					out = append(out, rawLine)
				}
				hunkHasChanges = true
				continue
			}
			if len(line) > 0 && line[0] == ' ' {
				if foldedLine, b64Cnt, _ := foldOversizedBase64DataURIs(rawLine); b64Cnt > 0 {
					ctxRun = append(ctxRun, foldedLine)
					folded += b64Cnt
				} else {
					ctxRun = append(ctxRun, rawLine)
				}
				continue
			}
			// Preserve hunk continuity across empty context lines whose single leading space was trimmed.
			if len(line) == 0 && idx+1 < len(lines) {
				nextLine := strings.TrimSuffix(lines[idx+1], "\r")
				if len(nextLine) > 0 && (nextLine[0] == ' ' || nextLine[0] == '+' || nextLine[0] == '-' || strings.HasPrefix(nextLine, `\ No newline at end of file`)) {
					ctxRun = append(ctxRun, rawLine)
					continue
				}
			}
			if strings.HasPrefix(line, `\ No newline at end of file`) {
				flushCtx(false)
				out = append(out, rawLine)
				continue
			}
			flushCtx(true)
			inHunk = false
		}
		out = append(out, rawLine)
	}
	flushHeldMinus()
	flushCtx(true)

	if folded == 0 {
		return ""
	}
	header := fmt.Sprintf("[Babel 历史工具输出蒸馏：git diff folded %d ctx/meta lines]", folded)
	return header + "\n" + strings.Join(out, "\n")
}

func isLsPermByte(b byte) bool {
	switch b {
	case '-', 'd', 'l', 'c', 'b', 'p', 's':
		return true
	default:
		return false
	}
}

func isLsModeTriad(s string) bool {
	if len(s) != 9 {
		return false
	}
	for i, c := range []byte(s) {
		switch i % 3 {
		case 0:
			if c != 'r' && c != '-' {
				return false
			}
		case 1:
			if c != 'w' && c != '-' {
				return false
			}
		case 2:
			if c != 'x' && c != 's' && c != 'S' && c != 't' && c != 'T' && c != '-' {
				return false
			}
		}
	}
	return true
}

func isLsLongEntryPrefix(s string) bool {
	if len(s) < 12 || !isLsPermByte(s[0]) || !isLsModeTriad(s[1:10]) {
		return false
	}
	i := 10
	if i < len(s) && (s[i] == '@' || s[i] == '+' || s[i] == '.') {
		i++
	}
	if i >= len(s) || (s[i] != ' ' && s[i] != '\t') {
		return false
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	return digits > 0 && i < len(s) && (s[i] == ' ' || s[i] == '\t')
}

type lsLongEntry struct {
	raw        string
	perms      string
	links      string
	owner      string
	group      string
	size       string
	mtime      string
	name       string
	nameStart  int
	isSpecial  bool
	isDotEntry bool
}

func nextTokenSpan(s string, pos int) (tok string, start, end int, ok bool) {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	if pos >= len(s) {
		return "", 0, 0, false
	}
	start = pos
	for pos < len(s) && s[pos] != ' ' && s[pos] != '\t' {
		pos++
	}
	return s[start:pos], start, pos, true
}

func isISODatePrefix(s string) bool {
	return len(s) == 10 && isAllASCIIDigits(s[0:4]) && s[4] == '-' && isAllASCIIDigits(s[5:7]) && s[7] == '-' && isAllASCIIDigits(s[8:10])
}

func isMonthAbbrev(s string) bool {
	switch s {
	case "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec":
		return true
	default:
		return false
	}
}

func parseLsLongEntry(raw string) (lsLongEntry, bool) {
	line := strings.TrimSuffix(raw, "\r")
	if !isLsLongEntryPrefix(line) {
		return lsLongEntry{}, false
	}
	perms, _, pEnd, ok := nextTokenSpan(line, 0)
	if !ok {
		return lsLongEntry{}, false
	}
	links, _, pEnd, ok := nextTokenSpan(line, pEnd)
	if !ok || !isAllASCIIDigits(links) {
		return lsLongEntry{}, false
	}
	owner, _, pEnd, ok := nextTokenSpan(line, pEnd)
	if !ok {
		return lsLongEntry{}, false
	}
	group, _, pEnd, ok := nextTokenSpan(line, pEnd)
	if !ok {
		return lsLongEntry{}, false
	}
	size, _, pEnd, ok := nextTokenSpan(line, pEnd)
	if !ok {
		return lsLongEntry{}, false
	}
	// Handle device major, minor numbers safely as special entries.
	if strings.HasSuffix(size, ",") {
		minor, _, mEnd, ok2 := nextTokenSpan(line, pEnd)
		if !ok2 {
			return lsLongEntry{}, false
		}
		size = size + " " + minor
		pEnd = mEnd
	}
	t1, _, pEnd, ok := nextTokenSpan(line, pEnd)
	if !ok {
		return lsLongEntry{}, false
	}
	var mtime string
	switch {
	case isISODatePrefix(t1):
		t2, _, p2, ok2 := nextTokenSpan(line, pEnd)
		if !ok2 {
			return lsLongEntry{}, false
		}
		pEnd = p2
		mtime = t1 + " " + t2
	case isMonthAbbrev(t1):
		t2, _, p2, ok2 := nextTokenSpan(line, pEnd)
		if !ok2 {
			return lsLongEntry{}, false
		}
		t3, _, p3, ok3 := nextTokenSpan(line, p2)
		if !ok3 {
			return lsLongEntry{}, false
		}
		pEnd = p3
		mtime = t1 + " " + t2 + " " + t3
	default:
		return lsLongEntry{}, false
	}
	for pEnd < len(line) && (line[pEnd] == ' ' || line[pEnd] == '\t') {
		pEnd++
	}
	if pEnd >= len(line) {
		return lsLongEntry{}, false
	}
	name := line[pEnd:]
	isDot := name == "." || name == ".."
	isSpecial := perms[0] != '-' || strings.Contains(name, " -> ") || strings.Contains(size, ",")
	return lsLongEntry{
		raw:        raw,
		perms:      perms,
		links:      links,
		owner:      owner,
		group:      group,
		size:       size,
		mtime:      mtime,
		name:       name,
		nameStart:  pEnd,
		isSpecial:  isSpecial,
		isDotEntry: isDot,
	}, true
}

func looksLikeDirListingOnly(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") {
		return false
	}
	hasTreeGlyph := strings.Contains(cleaned, "├── ") || strings.Contains(cleaned, "└── ")
	if hasTreeGlyph {
		return true
	}
	lsEntries := 0
	pathLines := 0
	scanned := 0
	pos := 0
	for scanned < 120 && pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		scanned++
		if isLsLongEntryPrefix(line) {
			lsEntries++
			if lsEntries >= 4 {
				return true
			}
		} else if isFindLikePathLine(line) {
			pathLines++
			if pathLines >= 12 {
				return true
			}
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return false
}

func looksLikeDirListing(cleaned string) bool {
	if looksLikeDirListingOnly(cleaned) {
		return true
	}
	if hasFoldableBase64DataURI(cleaned) {
		return true
	}
	if looksLikeMultiPkgTestSummary(cleaned) || looksLikeBuildKitOrInfraPlan(cleaned) {
		return !looksLikeGrepOutput(cleaned) && !looksLikeCodeToolOutput(cleaned)
	}
	return false
}

func isFindLikePathLine(line string) bool {
	if line == "" || line[0] == ' ' || line[0] == '\t' || strings.ContainsAny(line, " \t") {
		return false
	}
	if !strings.Contains(line, "/") || strings.Contains(line, "://") || strings.Contains(line, ":") {
		return false
	}
	if strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "diff ") {
		return false
	}
	return true
}

func distillLsLongRun(entries []lsLongEntry) ([]string, int) {
	if len(entries) < 4 {
		out := make([]string, len(entries))
		for i, e := range entries {
			out[i] = e.raw
		}
		return out, 0
	}

	type metaKey struct {
		perms string
		links string
		owner string
		group string
	}
	metaCounts := make(map[metaKey]int, 4)
	timeCounts := make(map[string]int, 8)
	var bestMeta metaKey
	bestMetaCount := 0
	bestTime := ""
	bestTimeCount := 0
	for _, e := range entries {
		if e.isDotEntry {
			continue
		}
		mk := metaKey{perms: e.perms, links: e.links, owner: e.owner, group: e.group}
		metaCounts[mk]++
		if metaCounts[mk] > bestMetaCount {
			bestMetaCount = metaCounts[mk]
			bestMeta = mk
		}
		timeCounts[e.mtime]++
		if timeCounts[e.mtime] > bestTimeCount {
			bestTimeCount = timeCounts[e.mtime]
			bestTime = e.mtime
		}
	}

	useCommonMeta := bestMetaCount >= 4 && bestMetaCount*2 >= len(entries)
	useCommonTime := useCommonMeta && bestTimeCount >= 4 && bestTimeCount*4 >= len(entries)*3

	out := make([]string, 0, len(entries)+2)
	folded := 0
	if useCommonMeta {
		if useCommonTime {
			out = append(out, fmt.Sprintf("[ls -l common: %s %s %s:%s %s]", bestMeta.perms, bestMeta.links, bestMeta.owner, bestMeta.group, bestTime))
		} else {
			out = append(out, fmt.Sprintf("[ls -l common: %s %s %s:%s]", bestMeta.perms, bestMeta.links, bestMeta.owner, bestMeta.group))
		}
	}

	formatEntry := func(e lsLongEntry) string {
		if useCommonMeta && e.perms == bestMeta.perms && e.links == bestMeta.links && e.owner == bestMeta.owner && e.group == bestMeta.group {
			if useCommonTime && e.mtime == bestTime {
				return e.size + " " + e.name
			}
			return e.size + " " + e.mtime + " " + e.name
		}
		return e.perms + " " + e.links + " " + e.owner + " " + e.group + " " + e.size + " " + e.mtime + " " + e.name
	}

	// Fold long contiguous runs (>8) of non-special sibling entries while keeping
	// ., .., directories, symlinks, and differing metadata entries intact.
	for i := 0; i < len(entries); {
		e := entries[i]
		if e.isDotEntry || e.isSpecial {
			out = append(out, formatEntry(e))
			i++
			continue
		}
		j := i + 1
		for j < len(entries) && !entries[j].isDotEntry && !entries[j].isSpecial {
			j++
		}
		runLen := j - i
		if runLen > 8 {
			for k := i; k < i+4; k++ {
				out = append(out, formatEntry(entries[k]))
			}
			omitted := runLen - 6
			out = append(out, fmt.Sprintf("... [folded %d entries (%s .. %s)] ...", omitted, entries[i+4].name, entries[j-3].name))
			folded += omitted
			for k := j - 2; k < j; k++ {
				out = append(out, formatEntry(entries[k]))
			}
		} else {
			for k := i; k < j; k++ {
				out = append(out, formatEntry(entries[k]))
			}
		}
		i = j
	}
	if useCommonMeta {
		folded += bestMetaCount
	}
	return out, folded
}

func parseTreeLinePrefix(line string) (indentPart, branchGlyph, name string, ok bool) {
	for _, marker := range []string{"├── ", "└── "} {
		if idx := strings.Index(line, marker); idx >= 0 {
			prefix := line[:idx]
			// Ensure prefix consists only of tree indentation tokens.
			valid := true
			for pos := 0; pos < len(prefix); {
				switch {
				case strings.HasPrefix(prefix[pos:], "│"):
					pos += len("│")
				case prefix[pos] == ' ' || prefix[pos] == '\t':
					pos++
				default:
					valid = false
					pos = len(prefix)
				}
			}
			if !valid {
				return "", "", "", false
			}
			return prefix, marker, line[idx+len(marker):], true
		}
	}
	return "", "", "", false
}

func treeIndentCols(prefix string) int {
	cols := 0
	for i := 0; i < len(prefix); {
		if strings.HasPrefix(prefix[i:], "│") {
			cols++
			i += len("│")
			continue
		}
		if prefix[i] == ' ' {
			cols++
			i++
			continue
		}
		if prefix[i] == '\t' {
			cols += 4 - (cols % 4)
			i++
			continue
		}
		break
	}
	return cols
}

func isTreeLineAtDepthOrMore(line string, minCols int) bool {
	return treeIndentCols(line) > minCols
}

// distillDirListingLines distills ls -la, tree, and find directory outputs
// by factoring repetitive ls -l columns and folding >8-item sibling runs
// while preserving directory hierarchy, special entries, and head/tail names.
// When invoked via distillToolResultDeterministic for oversized base64 data URIs,
// multi-package test summaries, or BuildKit/Terraform/Pulumi floods, it dispatches
// cleanly and delegates any remaining structured payloads.
func distillBase64DataURIText(text string, origRunes int) string {
	if text == "" || strings.HasPrefix(text, "[Babel ") {
		return ""
	}
	foldedText, b64Count, b64Chars := foldOversizedBase64DataURIs(text)
	if b64Count <= 0 {
		return ""
	}
	foldedLines := strings.Split(foldedText, "\n")
	if looksLikeDirListingOnly(foldedText) {
		if res := distillDirListingOnlyLinesCore(foldedLines, origRunes); res != "" {
			return res
		}
	}
	isGrep := looksLikeGrepOutput(foldedText)
	if isGrep {
		if res := distillGrepSearchLines(foldedLines, origRunes); res != "" {
			return res
		}
	}
	isCode := looksLikeCodeToolOutput(foldedText)
	if isCode {
		if res := distillToolResultCode(foldedLines, origRunes); res != "" {
			return res
		}
	} else if !isGrep {
		isTest := looksLikeMultiPkgTestSummary(foldedText)
		isInfra := looksLikeBuildKitOrInfraPlan(foldedText)
		if isTest || isInfra {
			if res := distillSpecializedTestOrInfraLinesCore(foldedLines, origRunes, isTest, isInfra); res != "" {
				return res
			}
		}
	}
	if len(foldedLines) >= 10 && b64Chars*2 < origRunes {
		if res := distillLogOutputDeterministic(foldedText, origRunes); res != "" {
			return res
		}
	}
	return fmt.Sprintf("[Babel 历史工具输出蒸馏：folded %d base64 data URI(s) (%d chars)]\n%s", b64Count, b64Chars, foldedText)
}

func distillDirListingLines(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	text := strings.Join(lines, "\n")
	if looksLikeDirListingOnly(text) {
		if res := distillDirListingOnlyLinesCore(lines, origRunes); res != "" {
			return res
		}
	}
	if hasFoldableBase64DataURI(text) {
		if res := distillBase64DataURIText(text, origRunes); res != "" {
			return res
		}
	}
	if !looksLikeGrepOutput(text) && !looksLikeCodeToolOutput(text) {
		isTest := looksLikeMultiPkgTestSummary(text)
		isInfra := looksLikeBuildKitOrInfraPlan(text)
		if isTest || isInfra {
			return distillSpecializedTestOrInfraLinesCore(lines, origRunes, isTest, isInfra)
		}
	}
	return ""
}

func distillDirListingOnlyLines(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	if !looksLikeDirListingOnly(strings.Join(lines, "\n")) {
		return ""
	}
	return distillDirListingOnlyLinesCore(lines, origRunes)
}

func distillDirListingOnlyLinesCore(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	out := make([]string, 0, len(lines))
	folded := 0

	// Stage 1: ls -l entry blocks.
	for i := 0; i < len(lines); {
		if firstEntry, ok := parseLsLongEntry(lines[i]); ok {
			run := []lsLongEntry{firstEntry}
			j := i + 1
			for j < len(lines) {
				e, ok2 := parseLsLongEntry(lines[j])
				if !ok2 {
					break
				}
				run = append(run, e)
				j++
			}
			compacted, f := distillLsLongRun(run)
			out = append(out, compacted...)
			folded += f
			i = j
			continue
		}
		out = append(out, lines[i])
		i++
	}

	// Stage 2: tree leaf sibling runs (>8 consecutive leaves at identical indent).
	hasTree := false
	for _, ln := range out {
		if strings.Contains(ln, "├── ") || strings.Contains(ln, "└── ") {
			hasTree = true
			break
		}
	}
	if hasTree && len(out) > 8 {
		stage2 := make([]string, 0, len(out))
		for i := 0; i < len(out); {
			indent, _, name, ok := parseTreeLinePrefix(out[i])
			if !ok {
				stage2 = append(stage2, out[i])
				i++
				continue
			}
			indentCols := treeIndentCols(indent)
			isLeaf := func(idx int) bool {
				if idx+1 >= len(out) {
					return true
				}
				return !isTreeLineAtDepthOrMore(out[idx+1], indentCols)
			}
			if !isLeaf(i) {
				stage2 = append(stage2, out[i])
				i++
				continue
			}
			type treeLeaf struct {
				raw  string
				name string
			}
			leaves := []treeLeaf{{raw: out[i], name: name}}
			j := i + 1
			for j < len(out) {
				ind2, _, name2, ok2 := parseTreeLinePrefix(out[j])
				if !ok2 || ind2 != indent || !isLeaf(j) {
					break
				}
				leaves = append(leaves, treeLeaf{raw: out[j], name: name2})
				j++
			}
			if len(leaves) > 8 {
				for k := 0; k < 4; k++ {
					stage2 = append(stage2, leaves[k].raw)
				}
				omitted := len(leaves) - 6
				stage2 = append(stage2, fmt.Sprintf("%s... [folded %d tree entries (%s .. %s)] ...", indent, omitted, leaves[4].name, leaves[len(leaves)-3].name))
				folded += omitted
				for k := len(leaves) - 2; k < len(leaves); k++ {
					stage2 = append(stage2, leaves[k].raw)
				}
			} else {
				for _, lf := range leaves {
					stage2 = append(stage2, lf.raw)
				}
			}
			i = j
		}
		out = stage2
	}

	// Stage 3: find-style sibling path runs (>8 consecutive paths in same parent dir).
	hasFindPaths := false
	if len(out) > 8 {
		pathCnt := 0
		for _, ln := range out {
			if isFindLikePathLine(strings.TrimSuffix(ln, "\r")) {
				pathCnt++
				if pathCnt > 8 {
					hasFindPaths = true
					break
				}
			}
		}
	}
	if hasFindPaths {
		stage3 := make([]string, 0, len(out))
		for i := 0; i < len(out); {
			line := strings.TrimSuffix(out[i], "\r")
			if !isFindLikePathLine(line) {
				stage3 = append(stage3, out[i])
				i++
				continue
			}
			slash := strings.LastIndexByte(line, '/')
			dir := line[:slash]
			j := i + 1
			for j < len(out) {
				nxt := strings.TrimSuffix(out[j], "\r")
				if !isFindLikePathLine(nxt) {
					break
				}
				s2 := strings.LastIndexByte(nxt, '/')
				if s2 != slash || nxt[:s2] != dir {
					break
				}
				j++
			}
			runLen := j - i
			if runLen > 8 {
				for k := i; k < i+4; k++ {
					stage3 = append(stage3, out[k])
				}
				omitted := runLen - 6
				firstBase := strings.TrimSuffix(out[i+4], "\r")[slash+1:]
				lastBase := strings.TrimSuffix(out[j-3], "\r")[slash+1:]
				stage3 = append(stage3, fmt.Sprintf("... [folded %d paths in %s/ (%s .. %s)] ...", omitted, dir, firstBase, lastBase))
				folded += omitted
				for k := j - 2; k < j; k++ {
					stage3 = append(stage3, out[k])
				}
			} else {
				stage3 = append(stage3, out[i:j]...)
			}
			i = j
		}
		out = stage3
	}

	if folded == 0 {
		return ""
	}
	header := fmt.Sprintf("[Babel 历史工具输出蒸馏：dir listing %d lines / %d chars, folded %d items]", len(lines), origRunes, folded)
	return header + "\n" + strings.Join(out, "\n")
}

func extractGoTestNameAfterPrefix(trimmed, prefix string) (string, bool) {
	if !strings.HasPrefix(trimmed, prefix) {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[len(prefix):])
	if rest == "" {
		return "", false
	}
	if sp := strings.IndexAny(rest, " \t("); sp > 0 {
		return rest[:sp], true
	}
	return rest, true
}

func markGoTestAncestors(set map[string]bool, name string) {
	set[name] = true
	for idx := strings.LastIndexByte(name, '/'); idx > 0; idx = strings.LastIndexByte(name[:idx], '/') {
		set[name[:idx]] = true
	}
}

func isPytestPassLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if strings.Contains(t, "FAILED") || strings.Contains(t, "ERROR") || strings.Contains(t, "XFAIL") || strings.Contains(t, "SKIPPED") {
		return false
	}
	// pytest-xdist parallel worker format: "[gw0] [ 12%] PASSED tests/test_auth.py::test_login"
	if strings.HasPrefix(t, "[gw") {
		if idx := strings.Index(t, "] PASSED "); idx > 0 {
			after := strings.TrimSpace(t[idx+len("] PASSED "):])
			if colonIdx := strings.Index(after, "::"); colonIdx > 0 {
				modPart := after[:colonIdx]
				return strings.HasSuffix(modPart, ".py") && !strings.ContainsAny(modPart, " \t")
			}
		}
		return false
	}
	colonIdx := strings.Index(t, "::")
	if colonIdx <= 0 {
		return false
	}
	modPart := t[:colonIdx]
	if !strings.HasSuffix(modPart, ".py") || strings.ContainsAny(modPart, " \t") {
		return false
	}
	if strings.HasSuffix(t, " PASSED") {
		return true
	}
	if !strings.HasSuffix(t, "%]") {
		return false
	}
	idx := strings.LastIndex(t, " PASSED ")
	if idx < 0 {
		return false
	}
	pct := strings.TrimSpace(t[idx+len(" PASSED "):])
	if len(pct) < 4 || pct[0] != '[' || pct[len(pct)-2] != '%' || pct[len(pct)-1] != ']' {
		return false
	}
	inner := strings.TrimSpace(pct[1 : len(pct)-2])
	return isAllASCIIDigits(inner)
}

func isCargoTestPassLine(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "test ") || !strings.HasSuffix(t, " ... ok") {
		return false
	}
	mid := t[len("test ") : len(t)-len(" ... ok")]
	if mid == "" || strings.ContainsRune(mid, '\t') {
		return false
	}
	if !strings.ContainsRune(mid, ' ') {
		return true
	}
	// Cargo doctest pass format: "<path> - <symbol> (line <N>)" (optionally followed by " - compile" etc.).
	dashIdx := strings.Index(mid, " - ")
	if dashIdx <= 0 || strings.ContainsRune(mid[:dashIdx], ' ') {
		return false
	}
	rest := mid[dashIdx+len(" - "):]
	lineIdx := strings.LastIndex(rest, "(line ")
	if lineIdx <= 0 {
		return false
	}
	afterLine := rest[lineIdx+len("(line "):]
	closeIdx := strings.IndexByte(afterLine, ')')
	if closeIdx <= 0 || !isAllASCIIDigits(afterLine[:closeIdx]) {
		return false
	}
	tail := strings.TrimSpace(afterLine[closeIdx+1:])
	return tail == "" || strings.HasPrefix(tail, "- ")
}

func parseJestVitestPassLineEx(line string) (indent string, isFileSummary bool, testCases int, ok bool) {
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	t := strings.TrimSpace(line[lead:])
	var rest string
	switch {
	case strings.HasPrefix(t, "✓ "):
		rest = t[len("✓ "):]
	case strings.HasPrefix(t, "√ "):
		rest = t[len("√ "):]
	default:
		return "", false, 0, false
	}
	if rest == "" || strings.HasPrefix(rest, "Tests ") || strings.HasPrefix(rest, "Test Files ") {
		return "", false, 0, false
	}
	hasTestFile := strings.Contains(rest, ".test.") || strings.Contains(rest, ".spec.") ||
		strings.Contains(rest, "_test.") || strings.Contains(rest, "/__tests__/")
	if hasTestFile {
		if idx := strings.LastIndexByte(rest, '('); idx >= 0 {
			if closeIdx := strings.IndexByte(rest[idx:], ')'); closeIdx > 1 {
				inner := strings.TrimSpace(rest[idx+1 : idx+closeIdx])
				numEnd := 0
				for numEnd < len(inner) && inner[numEnd] >= '0' && inner[numEnd] <= '9' {
					numEnd++
				}
				if numEnd > 0 {
					afterNum := strings.TrimSpace(inner[numEnd:])
					if afterNum == "" || strings.HasPrefix(afterNum, "test") || strings.HasPrefix(afterNum, "|") {
						if n, err := strconv.Atoi(inner[:numEnd]); err == nil && n > 0 {
							testCases = n
						}
						isFileSummary = true
					}
				}
			}
		}
		if !isFileSummary && (strings.HasSuffix(rest, "ms") || strings.HasSuffix(rest, "s")) {
			// Vitest/Jest file summary without explicit count, e.g. "✓ src/a.test.ts 12ms".
			if sp := strings.LastIndexByte(rest, ' '); sp > 0 {
				dur := rest[sp+1:]
				if len(dur) >= 2 && (strings.HasSuffix(dur, "ms") || strings.HasSuffix(dur, "s")) && dur[0] >= '0' && dur[0] <= '9' {
					isFileSummary = true
				}
			}
		}
	}
	return line[:lead], isFileSummary, testCases, true
}

func parseJestVitestPassLine(line string) (indent string, isFileSummary, ok bool) {
	indent, isFileSummary, _, ok = parseJestVitestPassLineEx(line)
	return indent, isFileSummary, ok
}

func isLikelyTestFileToken(tok string) bool {
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return false
	}
	if strings.Contains(tok, ".test.") || strings.Contains(tok, ".spec.") ||
		strings.Contains(tok, "_test.") || strings.Contains(tok, "/__tests__/") {
		return true
	}
	if strings.ContainsRune(tok, '/') {
		for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts"} {
			if strings.HasSuffix(tok, ext) {
				return true
			}
		}
	}
	return false
}

func parseJestSuiteStatusLine(line string) (kind, file string, ok bool) {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	switch {
	case strings.HasPrefix(t, "PASS "):
		kind = "PASS"
		t = strings.TrimSpace(t[len("PASS "):])
	case strings.HasPrefix(t, "FAIL "):
		kind = "FAIL"
		t = strings.TrimSpace(t[len("FAIL "):])
	case strings.HasPrefix(t, "RUNS "):
		kind = "RUNS"
		t = strings.TrimSpace(t[len("RUNS "):])
	default:
		return "", "", false
	}
	if t == "" {
		return "", "", false
	}
	if kind == "PASS" && (strings.Contains(t, "FAIL") || strings.Contains(t, "ERROR")) {
		return "", "", false
	}
	// Jest may emit "<project> <path/to/file.test.ts> (1.23 s)".
	pos := 0
	for i := 0; i < 2; i++ {
		tok, _, nextPos, hasTok := nextTokenSpan(t, pos)
		if !hasTok {
			break
		}
		if isLikelyTestFileToken(tok) {
			return kind, tok, true
		}
		pos = nextPos
	}
	return "", "", false
}

func parseGoTestPkgLine(line string) (kind byte, pkg string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return 0, "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(t, "?\t"), strings.HasPrefix(t, "? "):
		kind = '?'
		rest = t[1:]
	case strings.HasPrefix(t, "ok\t"), strings.HasPrefix(t, "ok "):
		kind = 'o'
		rest = t[2:]
	default:
		return 0, "", false
	}
	if len(rest) == 0 {
		return 0, "", false
	}
	// Go cmd/go separates status from package with spaces + '\t' (or '\t').
	tabIdx := strings.IndexByte(rest, '\t')
	if tabIdx < 0 {
		return 0, "", false
	}
	for i := 0; i < tabIdx; i++ {
		if rest[i] != ' ' {
			return 0, "", false
		}
	}
	afterStatus := rest[tabIdx+1:]
	pkgEnd := strings.IndexAny(afterStatus, " \t")
	if pkgEnd <= 0 {
		return 0, "", false
	}
	pkg = afterStatus[:pkgEnd]
	tail := strings.TrimSpace(afterStatus[pkgEnd:])
	if kind == '?' {
		if tail == "[no test files]" {
			return '?', pkg, true
		}
		return 0, "", false
	}
	if strings.Contains(tail, "[no tests to run]") || strings.Contains(tail, "FAIL") || strings.Contains(tail, "ERROR") {
		return 0, "", false
	}
	if strings.HasPrefix(tail, "(cached)") {
		return 'o', pkg, true
	}
	durEnd := strings.IndexAny(tail, " \t")
	dur := tail
	if durEnd > 0 {
		dur = tail[:durEnd]
	}
	if len(dur) >= 2 && dur[len(dur)-1] == 's' && dur[0] >= '0' && dur[0] <= '9' {
		return 'o', pkg, true
	}
	return 0, "", false
}

func isFoldableGoPassPkgEvent(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	return strings.HasPrefix(t, "=== RUN ") ||
		strings.HasPrefix(t, "=== PAUSE ") ||
		strings.HasPrefix(t, "=== CONT ") ||
		strings.HasPrefix(t, "--- PASS: ") ||
		strings.HasPrefix(t, "... [folded ")
}

func foldGoTestPassingPkgBlocks(lines []string) ([]string, int) {
	if len(lines) < 8 {
		return lines, 0
	}
	type pkgBlock struct {
		start  int
		end    int
		okLine string
	}
	var blocks []pkgBlock
	for i := 0; i < len(lines); {
		if !isFoldableGoPassPkgEvent(lines[i]) {
			i++
			continue
		}
		j := i + 1
		for j < len(lines) && isFoldableGoPassPkgEvent(lines[j]) {
			j++
		}
		if j+1 < len(lines) && strings.TrimSpace(strings.TrimSuffix(lines[j], "\r")) == "PASS" {
			if k, _, ok := parseGoTestPkgLine(lines[j+1]); ok && k == 'o' {
				blocks = append(blocks, pkgBlock{start: i, end: j + 2, okLine: lines[j+1]})
				i = j + 2
				continue
			}
		}
		i = j
	}
	if len(blocks) < 4 {
		return lines, 0
	}
	var out []string
	folded := 0
	cursor := 0
	for bIdx := 0; bIdx < len(blocks); {
		runEnd := bIdx + 1
		for runEnd < len(blocks) && blocks[runEnd].start == blocks[runEnd-1].end {
			runEnd++
		}
		runLen := runEnd - bIdx
		if runLen >= 4 {
			if out == nil {
				out = make([]string, 0, len(lines))
			}
			out = append(out, lines[cursor:blocks[bIdx].start]...)
			firstBlk := blocks[bIdx]
			lastBlk := blocks[runEnd-1]
			out = append(out, firstBlk.okLine)
			omittedLines := lastBlk.end - firstBlk.start - 2
			out = append(out, fmt.Sprintf("... [Babel folded %d passing go test packages (%d lines, %d total)] ...", runLen-2, omittedLines, runLen))
			out = append(out, lastBlk.okLine)
			folded += omittedLines
			cursor = lastBlk.end
			bIdx = runEnd
			continue
		}
		bIdx = runEnd
	}
	if out == nil {
		return lines, 0
	}
	out = append(out, lines[cursor:]...)
	return out, folded
}

func formatGoPkgFoldSummary(okCount, noTestCount, total int) string {
	switch {
	case okCount > 0 && noTestCount > 0:
		return fmt.Sprintf("... [Babel folded %d go test packages (%d ok, %d [no test files], %d total)] ...", total-2, okCount, noTestCount, total)
	case noTestCount > 0:
		return fmt.Sprintf("... [Babel folded %d [no test files] go packages (%d total)] ...", total-2, total)
	default:
		return fmt.Sprintf("... [Babel folded %d passing go test packages (%d total)] ...", total-2, total)
	}
}

// distillTestRunnerLines collapses passing test-runner lines across parallel
// go test (=== RUN / === PAUSE / === CONT / --- PASS:), multi-package go test
// summaries (? [no test files] / ok), pytest, cargo test, and jest/vitest outputs
// while preserving every failure, skip, panic, and log.
func distillTestRunnerLines(lines []string) ([]string, int) {
	if len(lines) < 4 {
		return lines, 0
	}

	// Pass A: parallel/sequential go test passing protocol lines.
	cur := lines
	totalFolded := 0

	goPassCount := 0
	for _, ln := range cur {
		if strings.HasPrefix(strings.TrimSpace(ln), "--- PASS: ") {
			goPassCount++
		}
	}
	if goPassCount >= 4 {
		passedTests := make(map[string]bool, goPassCount)
		failedTests := make(map[string]bool, 4)
		for _, ln := range cur {
			t := strings.TrimSpace(ln)
			if name, ok := extractGoTestNameAfterPrefix(t, "--- FAIL:"); ok {
				markGoTestAncestors(failedTests, name)
			} else if name, ok := extractGoTestNameAfterPrefix(t, "--- SKIP:"); ok {
				markGoTestAncestors(failedTests, name)
			} else if name, ok := extractGoTestNameAfterPrefix(t, "--- PASS:"); ok {
				passedTests[name] = true
			}
		}
		isGoPassProto := make([]bool, len(cur))
		isGoPassResult := make([]bool, len(cur))
		for i, ln := range cur {
			t := strings.TrimSpace(ln)
			var name string
			var ok bool
			switch {
			case strings.HasPrefix(t, "=== RUN "):
				name, ok = extractGoTestNameAfterPrefix(t, "=== RUN")
			case strings.HasPrefix(t, "=== PAUSE "):
				name, ok = extractGoTestNameAfterPrefix(t, "=== PAUSE")
			case strings.HasPrefix(t, "=== CONT "):
				name, ok = extractGoTestNameAfterPrefix(t, "=== CONT")
			case strings.HasPrefix(t, "--- PASS:"):
				name, ok = extractGoTestNameAfterPrefix(t, "--- PASS:")
				if ok {
					isGoPassResult[i] = true
				}
			}
			if ok && passedTests[name] && !failedTests[name] {
				isGoPassProto[i] = true
			}
		}
		nextCur := make([]string, 0, len(cur))
		for i := 0; i < len(cur); {
			if !isGoPassProto[i] {
				nextCur = append(nextCur, cur[i])
				i++
				continue
			}
			j := i + 1
			for j < len(cur) && isGoPassProto[j] {
				j++
			}
			if j-i >= 4 {
				firstKeep := i
				lastKeep := j - 1
				passResultsInRun := 0
				for k := i; k < j; k++ {
					if isGoPassResult[k] {
						if passResultsInRun == 0 {
							firstKeep = k
						}
						lastKeep = k
						passResultsInRun++
					}
				}
				if firstKeep == lastKeep {
					nextCur = append(nextCur, cur[firstKeep])
					nextCur = append(nextCur, fmt.Sprintf("... [folded %d passing go test events] ...", j-i-1))
					totalFolded += j - i - 1
				} else {
					nextCur = append(nextCur, cur[firstKeep])
					if passResultsInRun > 0 {
						nextCur = append(nextCur, fmt.Sprintf("... [folded %d passing go test events (%d passed)] ...", j-i-2, passResultsInRun))
					} else {
						nextCur = append(nextCur, fmt.Sprintf("... [folded %d passing go test events] ...", j-i-2))
					}
					nextCur = append(nextCur, cur[lastKeep])
					totalFolded += j - i - 2
				}
			} else {
				nextCur = append(nextCur, cur[i:j]...)
			}
			i = j
		}
		cur = nextCur
	}

	// Pass A2: multi-package go test -v passing blocks (RUN/PASS/ok \tpkg).
	if goBlkCur, goBlkFolded := foldGoTestPassingPkgBlocks(cur); goBlkFolded > 0 {
		cur = goBlkCur
		totalFolded += goBlkFolded
	}

	// Pre-scan Jest PASS / FAIL suite statuses so RUNS <file> folds only for passing files.
	var passedJestFiles map[string]bool
	var failedJestFiles map[string]bool
	for _, ln := range cur {
		if k, f, ok := parseJestSuiteStatusLine(ln); ok {
			switch k {
			case "PASS":
				if passedJestFiles == nil {
					passedJestFiles = make(map[string]bool, 8)
				}
				passedJestFiles[f] = true
			case "FAIL":
				if failedJestFiles == nil {
					failedJestFiles = make(map[string]bool, 4)
				}
				failedJestFiles[f] = true
			}
		}
	}

	// Pass B: go test pkg summaries, pytest, cargo test, and jest/vitest passing runs.
	var out []string
	for i := 0; i < len(cur); {
		if pkgKind, _, ok := parseGoTestPkgLine(cur[i]); ok {
			okCnt := 0
			noTestCnt := 0
			if pkgKind == 'o' {
				okCnt = 1
			} else {
				noTestCnt = 1
			}
			j := i + 1
			for j < len(cur) {
				k2, _, ok2 := parseGoTestPkgLine(cur[j])
				if !ok2 {
					break
				}
				if k2 == 'o' {
					okCnt++
				} else {
					noTestCnt++
				}
				j++
			}
			if j-i >= 4 {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				out = append(out, cur[i], formatGoPkgFoldSummary(okCnt, noTestCnt, j-i), cur[j-1])
				totalFolded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, cur[i:j]...)
			}
			i = j
			continue
		}
		if isPytestPassLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isPytestPassLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				out = append(out, cur[i], fmt.Sprintf("... [folded %d passing pytest cases (%d total)] ...", j-i-2, j-i), cur[j-1])
				totalFolded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, cur[i:j]...)
			}
			i = j
			continue
		}
		if isCargoTestPassLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isCargoTestPassLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				out = append(out, cur[i], fmt.Sprintf("... [folded %d passing cargo tests (%d total)] ...", j-i-2, j-i), cur[j-1])
				totalFolded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, cur[i:j]...)
			}
			i = j
			continue
		}
		if indent, isSummary, firstCases, ok := parseJestVitestPassLineEx(cur[i]); ok {
			totalCases := firstCases
			j := i + 1
			for j < len(cur) {
				ind2, sum2, cases2, ok2 := parseJestVitestPassLineEx(cur[j])
				if !ok2 || ind2 != indent || sum2 != isSummary {
					break
				}
				totalCases += cases2
				j++
			}
			minRun := 4
			if isSummary {
				minRun = 6
			}
			if j-i >= minRun {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				var summaryLine string
				if isSummary && totalCases > 0 {
					summaryLine = fmt.Sprintf("%s... [Babel folded %d passing test files (%d tests, %d files total)] ...", indent, j-i-2, totalCases, j-i)
				} else {
					summaryLine = fmt.Sprintf("%s... [folded %d passing tests (%d total)] ...", indent, j-i-2, j-i)
				}
				out = append(out, cur[i], summaryLine, cur[j-1])
				totalFolded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, cur[i:j]...)
			}
			i = j
			continue
		}
		if len(passedJestFiles) >= 4 {
			isFoldableJestLine := func(ln string) (isPass bool, ok bool) {
				k, f, ok2 := parseJestSuiteStatusLine(ln)
				if !ok2 {
					return false, false
				}
				if k == "PASS" && !failedJestFiles[f] {
					return true, true
				}
				if k == "RUNS" && passedJestFiles[f] && !failedJestFiles[f] {
					return false, true
				}
				return false, false
			}
			if firstPass, ok := isFoldableJestLine(cur[i]); ok {
				passCount := 0
				firstPassIdx := -1
				lastPassIdx := -1
				if firstPass {
					passCount = 1
					firstPassIdx = i
					lastPassIdx = i
				}
				j := i + 1
				for j < len(cur) {
					p2, ok2 := isFoldableJestLine(cur[j])
					if !ok2 {
						break
					}
					if p2 {
						passCount++
						if firstPassIdx < 0 {
							firstPassIdx = j
						}
						lastPassIdx = j
					}
					j++
				}
				if passCount >= 4 && firstPassIdx >= 0 && lastPassIdx > firstPassIdx {
					if out == nil {
						out = make([]string, 0, len(cur))
						out = append(out, cur[:i]...)
					}
					omitted := j - i - 2
					if omitted > 0 {
						out = append(out, cur[firstPassIdx], fmt.Sprintf("... [Babel folded %d passing jest suites (%d total)] ...", passCount-2, passCount), cur[lastPassIdx])
						totalFolded += omitted
						i = j
						continue
					}
				}
				if out != nil {
					out = append(out, cur[i:j]...)
				}
				i = j
				continue
			}
		}
		if isGenericPassResultLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isGenericPassResultLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				out = append(out, cur[i], fmt.Sprintf("... [folded %d passing lines (%d total)] ...", j-i-2, j-i), cur[j-1])
				totalFolded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, cur[i:j]...)
			}
			i = j
			continue
		}
		if out != nil {
			out = append(out, cur[i])
		}
		i++
	}
	if out == nil {
		return cur, totalFolded
	}
	return out, totalFolded
}

func isGenericPassResultLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if !strings.HasPrefix(t, "PASS ") || len(t) <= len("PASS ") {
		return false
	}
	if hasFoldStopPrefixCI(t) {
		return false
	}
	upper := strings.ToUpper(t)
	return !strings.Contains(upper, "FAIL") &&
		!strings.Contains(upper, "ERROR") &&
		!strings.Contains(upper, "WARN") &&
		!strings.Contains(upper, "PANIC") &&
		!strings.Contains(upper, "FATAL")
}

func isMarkdownTablePipeRow(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "|") && strings.HasSuffix(t, "|") && strings.Count(t, "|") >= 2
}

func isGFMTableSepCell(cell string) bool {
	if len(cell) == 0 {
		return false
	}
	start, end := 0, len(cell)
	if cell[0] == ':' {
		start++
	}
	if end > start && cell[end-1] == ':' {
		end--
	}
	if end-start < 1 {
		return false
	}
	for i := start; i < end; i++ {
		if cell[i] != '-' {
			return false
		}
	}
	return true
}

func isMarkdownTableSepRow(line string) bool {
	t := strings.TrimSpace(line)
	if !isMarkdownTablePipeRow(t) {
		return false
	}
	inner := t[1 : len(t)-1]
	cells := strings.Split(inner, "|")
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		if !isGFMTableSepCell(strings.TrimSpace(c)) {
			return false
		}
	}
	return true
}

func fenceDelimiterRun(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(trimmed[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

// distillLargeMarkdownTablesLines folds oversized (>2KB) Markdown tables
// outside code fences while keeping the header row, separator row, first/last
// sample rows, and any middle rows containing diagnostic markers.
func distillLargeMarkdownTablesLines(lines []string) ([]string, int) {
	if len(lines) < 10 {
		return lines, 0
	}
	out := make([]string, 0, len(lines))
	folded := 0
	var fenceChar byte
	fenceLen := 0

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if fenceChar == 0 {
			if ch, n, ok := fenceDelimiterRun(trimmed); ok {
				fenceChar, fenceLen = ch, n
				out = append(out, lines[i])
				i++
				continue
			}
		} else {
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
				allSame := true
				for k := 0; k < len(trimmed); k++ {
					if trimmed[k] != fenceChar && trimmed[k] != ' ' && trimmed[k] != '\t' {
						allSame = false
						break
					}
				}
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == fenceChar {
					cnt++
				}
				if allSame && cnt >= fenceLen {
					fenceChar, fenceLen = 0, 0
				}
			}
			out = append(out, lines[i])
			i++
			continue
		}

		if i+2 < len(lines) && isMarkdownTablePipeRow(lines[i]) && isMarkdownTableSepRow(lines[i+1]) {
			end := i + 2
			tableBytes := len(lines[i]) + len(lines[i+1]) + 2
			for end < len(lines) && isMarkdownTablePipeRow(lines[end]) && !isMarkdownTableSepRow(lines[end]) {
				tableBytes += len(lines[end]) + 1
				end++
			}
			dataRows := end - (i + 2)
			if tableBytes >= 2048 && dataRows >= 8 {
				out = append(out, lines[i], lines[i+1])
				data := lines[i+2 : end]
				keep := make([]bool, dataRows)
				for k := 0; k < 3 && k < dataRows; k++ {
					keep[k] = true
				}
				for k := dataRows - 2; k < dataRows; k++ {
					if k >= 0 {
						keep[k] = true
					}
				}
				diagKept := 0
				for k := 3; k < dataRows-2 && diagKept < 10; k++ {
					if distillDiagMarkerRE.MatchString(data[k]) {
						keep[k] = true
						diagKept++
					}
				}
				for k := 0; k < dataRows; {
					if keep[k] {
						k++
						continue
					}
					m := k
					for m < dataRows && !keep[m] {
						m++
					}
					if m-k < 2 {
						keep[k] = true
					}
					k = m
				}
				for k := 0; k < dataRows; {
					if keep[k] {
						out = append(out, data[k])
						k++
						continue
					}
					m := k
					for m < dataRows && !keep[m] {
						m++
					}
					out = append(out, fmt.Sprintf("... [folded %d table rows (%d total data rows)] ...", m-k, dataRows))
					folded += m - k
					k = m
				}
				i = end
				continue
			}
		}

		out = append(out, lines[i])
		i++
	}
	return out, folded
}

var (
	columnarAnomalyRE      = regexp.MustCompile(`(?i)(?:CrashLoopBackOff|ImagePullBackOff|ErrImagePull|CreateContainerConfigError|InvalidImageName|RunContainerError|OOMKilled|Evicted|NotReady|NodeLost|Unhealthy|Init:Error|Init:CrashLoopBackOff|Exited\s*\(|ERR_PNPM_|panic|fatal|exception|traceback|assertion|corrupt|timed?\s*out|timeout|--- fail|✖|(?:^|[^a-z])(?:error|fail(?:ed|ure)?|warn(?:ing)?|dead|degraded)(?:[^a-z]|$))`)
	columnarReadyPartialRE = regexp.MustCompile(`(?:^|\s)0/[1-9]\d*(?:\s|$)`)
)

func isAnomalousColumnarRow(row string) bool {
	if columnarAnomalyRE.MatchString(row) {
		return true
	}
	if columnarReadyPartialRE.MatchString(row) && !strings.Contains(row, "Completed") && !strings.Contains(row, "Succeeded") {
		return true
	}
	return false
}

func isPsqlBorderLine(line string) bool {
	t := strings.TrimSpace(line)
	if len(t) < 5 || t[0] != '+' || t[len(t)-1] != '+' {
		return false
	}
	plusCount := 0
	dashCount := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '+':
			plusCount++
		case '-':
			dashCount++
		default:
			return false
		}
	}
	return plusCount >= 2 && dashCount >= 3
}

func isPsqlAlignedSepLine(line string, expectedPipes int) bool {
	t := strings.TrimSpace(line)
	if len(t) < 5 || !strings.ContainsRune(t, '+') || !strings.ContainsRune(t, '-') {
		return false
	}
	if t[0] == '|' || t[0] == '+' {
		return false
	}
	plusCount := 0
	dashCount := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '+':
			plusCount++
		case '-':
			dashCount++
		default:
			return false
		}
	}
	return plusCount == expectedPipes && dashCount >= 3
}

func isPsqlAlignedDataRow(line string, expectedPipes int) bool {
	if !strings.ContainsRune(line, '|') {
		return false
	}
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "... [") || isPsqlAlignedSepLine(line, expectedPipes) {
		return false
	}
	return strings.Count(line, "|") == expectedPipes
}

func countMultiSpaceColsValid(line string, validateHeader bool) int {
	t := strings.TrimSpace(line)
	if t == "" || !strings.Contains(t, "  ") {
		return 0
	}
	cols := 0
	start := 0
	for i := 0; i < len(t); {
		if t[i] == ' ' && i+1 < len(t) && t[i+1] == ' ' {
			if validateHeader && !isColumnarHeaderCol(t[start:i]) {
				return 0
			}
			cols++
			for i < len(t) && t[i] == ' ' {
				i++
			}
			start = i
			continue
		}
		i++
	}
	if start < len(t) {
		if validateHeader && !isColumnarHeaderCol(t[start:]) {
			return 0
		}
		cols++
	}
	return cols
}

func isColumnarHeaderCol(col string) bool {
	if col == "" || len(col) > 28 {
		return false
	}
	hasUpper := false
	inParens := false
	for i := 0; i < len(col); i++ {
		c := col[i]
		if c == '(' {
			inParens = true
			continue
		}
		if c == ')' {
			inParens = false
			continue
		}
		if inParens {
			continue
		}
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= '0' && c <= '9', c == ' ', c == '-', c == '_', c == '/', c == '.', c == '%':
		default:
			return false
		}
	}
	return hasUpper && !inParens
}

func isColumnarSpaceHeader(line string) bool {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return false
	}
	switch line[0] {
	case '|', '+', '-', '#', '[', '$', '{', '/':
		return false
	}
	if !strings.Contains(line, "  ") || strings.Contains(line, "://") {
		return false
	}
	return countMultiSpaceColsValid(line, true) >= 3
}

func isColumnarSpaceDataRow(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "... [") || strings.HasPrefix(t, "===") || strings.HasPrefix(t, "---") {
		return false
	}
	if t[0] == '{' || t[0] == '[' || t[0] == '|' {
		return false
	}
	if isColumnarSpaceHeader(line) {
		return false
	}
	return countMultiSpaceColsValid(line, false) >= 2
}

func foldColumnarRows(data []string, out []string) ([]string, int) {
	dataRows := len(data)
	keep := make([]bool, dataRows)
	for k := 0; k < 2 && k < dataRows; k++ {
		keep[k] = true
	}
	for k := dataRows - 2; k < dataRows; k++ {
		if k >= 0 {
			keep[k] = true
		}
	}
	diagKept := 0
	for k := 2; k < dataRows-2 && diagKept < 15; k++ {
		if isAnomalousColumnarRow(data[k]) {
			keep[k] = true
			diagKept++
		}
	}
	for k := 0; k < dataRows; {
		if keep[k] {
			k++
			continue
		}
		m := k
		for m < dataRows && !keep[m] {
			m++
		}
		if m-k < 2 {
			keep[k] = true
		}
		k = m
	}
	folded := 0
	for k := 0; k < dataRows; {
		if keep[k] {
			out = append(out, data[k])
			k++
			continue
		}
		m := k
		for m < dataRows && !keep[m] {
			m++
		}
		out = append(out, fmt.Sprintf("... [folded %d table rows (%d total)] ...", m-k, dataRows))
		folded += m - k
		k = m
	}
	return out, folded
}

// distillColumnarTablesLines folds large space-aligned CLI tables (kubectl, docker ps)
// and psql/mysql aligned or bordered tables while preserving headers, separators,
// head/tail sample rows, and all middle anomalous rows.
func distillColumnarTablesLines(lines []string) ([]string, int) {
	if len(lines) < 10 {
		return lines, 0
	}
	var out []string
	ensureOut := func(upTo int) {
		if out == nil {
			out = make([]string, 0, len(lines))
			out = append(out, lines[:upTo]...)
		}
	}
	folded := 0
	var fenceChar byte
	fenceLen := 0

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if fenceChar == 0 {
			if ch, n, ok := fenceDelimiterRun(trimmed); ok {
				fenceChar, fenceLen = ch, n
				if out != nil {
					out = append(out, lines[i])
				}
				i++
				continue
			}
		} else {
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
				allSame := true
				for k := 0; k < len(trimmed); k++ {
					if trimmed[k] != fenceChar && trimmed[k] != ' ' && trimmed[k] != '\t' {
						allSame = false
						break
					}
				}
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == fenceChar {
					cnt++
				}
				if allSame && cnt >= fenceLen {
					fenceChar, fenceLen = 0, 0
				}
			}
			if out != nil {
				out = append(out, lines[i])
			}
			i++
			continue
		}

		// 1) psql/mysql bordered tables (+---+ header +---+ rows +---+)
		if i+3 < len(lines) && isPsqlBorderLine(lines[i]) && isMarkdownTablePipeRow(lines[i+1]) && isPsqlBorderLine(lines[i+2]) {
			end := i + 3
			for end < len(lines) && isMarkdownTablePipeRow(lines[end]) {
				end++
			}
			dataRows := end - (i + 3)
			if dataRows >= 8 {
				ensureOut(i)
				out = append(out, lines[i], lines[i+1], lines[i+2])
				var f int
				out, f = foldColumnarRows(lines[i+3:end], out)
				folded += f
				if end < len(lines) && isPsqlBorderLine(lines[end]) {
					out = append(out, lines[end])
					end++
				}
				i = end
				continue
			}
		}

		// 2) psql aligned tables (col | col \n ---+--- \n rows)
		if i+2 < len(lines) && strings.ContainsRune(lines[i], '|') && !isMarkdownTablePipeRow(lines[i]) {
			pipes := strings.Count(lines[i], "|")
			if pipes >= 1 && isPsqlAlignedSepLine(lines[i+1], pipes) {
				end := i + 2
				for end < len(lines) && isPsqlAlignedDataRow(lines[end], pipes) {
					end++
				}
				dataRows := end - (i + 2)
				if dataRows >= 8 {
					ensureOut(i)
					out = append(out, lines[i], lines[i+1])
					var f int
					out, f = foldColumnarRows(lines[i+2:end], out)
					folded += f
					i = end
					continue
				}
			}
		}

		// 3) Space-aligned CLI tables (kubectl, docker ps)
		if i+8 < len(lines) && isColumnarSpaceHeader(lines[i]) {
			end := i + 1
			for end < len(lines) && isColumnarSpaceDataRow(lines[end]) {
				end++
			}
			dataRows := end - (i + 1)
			if dataRows >= 8 {
				ensureOut(i)
				out = append(out, lines[i])
				var f int
				out, f = foldColumnarRows(lines[i+1:end], out)
				folded += f
				i = end
				continue
			}
		}

		if out != nil {
			out = append(out, lines[i])
		}
		i++
	}
	if out == nil {
		return lines, 0
	}
	return out, folded
}

func isGrepFilePath(s string) bool {
	if s == "" || len(s) > 260 || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	switch s[0] {
	case '-', '+', '#', '[', '{', '|', '.', '/':
		// Allow relative ./ or ../ or /abs paths, reject --, +++, ###, etc.
		if strings.HasPrefix(s, "---") || strings.HasPrefix(s, "+++") || strings.HasPrefix(s, "..") && !strings.HasPrefix(s, "../") {
			return false
		}
		if s[0] == '-' || s[0] == '+' || s[0] == '#' || s[0] == '[' || s[0] == '{' || s[0] == '|' {
			return false
		}
	}
	if strings.Contains(s, "://") || isAllASCIIDigits(s) {
		return false
	}
	return strings.ContainsAny(s, "/\\.")
}

func isHeadingGrepFilePath(s string) bool {
	if !isGrepFilePath(s) {
		return false
	}
	searchFrom := 0
	if hasWindowsDrivePrefix(s) {
		searchFrom = 2
	}
	return strings.IndexByte(s[searchFrom:], ':') < 0
}

func parseFlatGrepMatchLine(raw string) (file, lineNo, body string, isCompilerLike, ok bool) {
	line := strings.TrimSuffix(raw, "\r")
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", "", false, false
	}
	searchFrom := 0
	if hasWindowsDrivePrefix(line) {
		searchFrom = 2
	}
	relC1 := strings.IndexByte(line[searchFrom:], ':')
	if relC1 <= 0 {
		return "", "", "", false, false
	}
	c1 := searchFrom + relC1
	file = line[:c1]
	if !isGrepFilePath(file) {
		return "", "", "", false, false
	}
	rest := line[c1+1:]
	c2 := strings.IndexByte(rest, ':')
	if c2 <= 0 || c2 > 8 || !isAllASCIIDigits(rest[:c2]) {
		return "", "", "", false, false
	}
	lineNo = rest[:c2]
	afterLn := rest[c2+1:]
	// Optional :col: (e.g. rg --column / --vimgrep) or :col - error/warning (tsc default format)
	if c3 := strings.IndexByte(afterLn, ':'); c3 > 0 && c3 <= 6 && isAllASCIIDigits(afterLn[:c3]) {
		lineNo = lineNo + ":" + afterLn[:c3]
		body = afterLn[c3+1:]
	} else {
		body = afterLn
		if sp := strings.IndexByte(afterLn, ' '); sp > 0 && sp <= 6 && isAllASCIIDigits(afterLn[:sp]) {
			restCol := afterLn[sp:]
			if strings.HasPrefix(restCol, " - error ") || strings.HasPrefix(restCol, " - warning ") {
				isCompilerLike = true
			}
		}
	}
	trimmedBody := strings.TrimSpace(body)
	if strings.HasPrefix(trimmedBody, "error:") || strings.HasPrefix(trimmedBody, "warning:") ||
		strings.HasPrefix(trimmedBody, "note:") || strings.HasPrefix(trimmedBody, "fatal error:") ||
		strings.HasPrefix(trimmedBody, "- error TS") || strings.HasPrefix(trimmedBody, "- warning TS") ||
		strings.HasPrefix(trimmedBody, "cannot use ") || strings.HasPrefix(trimmedBody, "undefined: ") {
		isCompilerLike = true
	}
	if !isCompilerLike {
		if _, _, _, _, _, okGL := parseGolangciLintLine(line); okGL {
			isCompilerLike = true
		} else if _, isFmtB, okRuff := parseRuffHeaderLine(line); okRuff && !isFmtB {
			isCompilerLike = true
		}
	}
	return file, lineNo, body, isCompilerLike, true
}

func parseHeadingGrepMatchLine(raw string) (lineNo, body string, ok bool) {
	line := strings.TrimSuffix(raw, "\r")
	if line == "" || line[0] < '0' || line[0] > '9' {
		return "", "", false
	}
	c1 := strings.IndexByte(line, ':')
	if c1 <= 0 || c1 > 8 || !isAllASCIIDigits(line[:c1]) {
		return "", "", false
	}
	lineNo = line[:c1]
	afterLn := line[c1+1:]
	if c2 := strings.IndexByte(afterLn, ':'); c2 > 0 && c2 <= 6 && isAllASCIIDigits(afterLn[:c2]) {
		lineNo = lineNo + ":" + afterLn[:c2]
		body = afterLn[c2+1:]
	} else {
		body = afterLn
	}
	return lineNo, body, true
}

func looksLikeGrepOutput(cleaned string) bool {
	if strings.Count(cleaned, "\n") < 9 {
		return false
	}
	if strings.Contains(cleaned, "diff --git ") || strings.Contains(cleaned, "Traceback (most recent call last):") || strings.Contains(cleaned, "--- PASS:") {
		return false
	}
	flatMatches := 0
	compilerLike := 0
	headingFiles := 0
	headingMatches := 0
	nonSeqGaps := 0
	nonEmpty := 0
	inHeadingFile := false
	prevHeadingLineNo := -1
	pos := 0
	for scanned := 0; scanned < 220 && pos <= len(cleaned); scanned++ {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		if strings.TrimSpace(line) != "" {
			nonEmpty++
		}
		if _, _, _, compLike, ok := parseFlatGrepMatchLine(line); ok {
			flatMatches++
			if compLike {
				compilerLike++
			}
			inHeadingFile = false
		} else if lnStr, _, ok := parseHeadingGrepMatchLine(line); ok && inHeadingFile {
			headingMatches++
			curLn := 0
			if colon := strings.IndexByte(lnStr, ':'); colon > 0 {
				for k := 0; k < colon; k++ {
					curLn = curLn*10 + int(lnStr[k]-'0')
				}
			} else {
				for k := 0; k < len(lnStr); k++ {
					curLn = curLn*10 + int(lnStr[k]-'0')
				}
			}
			if prevHeadingLineNo >= 0 && curLn != prevHeadingLineNo+1 {
				nonSeqGaps++
			}
			prevHeadingLineNo = curLn
		} else if isHeadingGrepFilePath(line) {
			inHeadingFile = true
			headingFiles++
			prevHeadingLineNo = -1
		} else if strings.TrimSpace(line) == "" || line == "--" {
			// Keep heading state across "--" context separator; reset on blank line.
			if strings.TrimSpace(line) == "" {
				inHeadingFile = false
				prevHeadingLineNo = -1
			}
		} else {
			inHeadingFile = false
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	if nonEmpty == 0 || compilerLike >= 3 {
		return false
	}
	if flatMatches >= 8 && flatMatches*2 >= nonEmpty && compilerLike*3 < flatMatches {
		return true
	}
	if headingMatches >= 8 && (headingFiles >= 2 || nonSeqGaps >= 2) && (headingMatches+headingFiles)*2 >= nonEmpty {
		return true
	}
	return false
}

func truncateOversizedGrepLine(raw string) (string, bool) {
	const maxRunes = 280
	const keepRunes = 200
	if len(raw) <= maxRunes {
		return raw, false
	}
	runes := []rune(raw)
	if len(runes) <= maxRunes {
		return raw, false
	}
	return fmt.Sprintf("%s... [truncated %d chars]", string(runes[:keepRunes]), len(runes)-keepRunes), true
}

func formatGrepLineSamples(locs []string) string {
	if len(locs) <= 24 {
		return strings.Join(locs, ", ")
	}
	return strings.Join(locs[:12], ", ") + ", ..., " + strings.Join(locs[len(locs)-8:], ", ")
}

// distillGrepSearchLines losslessly distills flooded ripgrep/grep search outputs
// while preserving every matched file path, head/tail matches per file, omitted
// line numbers, and bounding ultra-long minified matched lines.
func distillGrepSearchLines(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	type grepItem struct {
		raw    string
		file   string
		lineNo string
	}
	out := make([]string, 0, len(lines))
	folded := 0
	truncated := 0

	flushRun := func(run []grepItem, headingMode bool) {
		if len(run) == 0 {
			return
		}
		if len(run) <= 6 {
			for _, it := range run {
				s, tr := truncateOversizedGrepLine(it.raw)
				if tr {
					truncated++
				}
				out = append(out, s)
			}
			return
		}
		for k := 0; k < 3; k++ {
			s, tr := truncateOversizedGrepLine(run[k].raw)
			if tr {
				truncated++
			}
			out = append(out, s)
		}
		omitted := len(run) - 5
		locs := make([]string, 0, omitted)
		for k := 3; k < len(run)-2; k++ {
			locs = append(locs, run[k].lineNo)
		}
		target := run[0].file
		if headingMode && target == "" {
			target = "file"
		}
		out = append(out, fmt.Sprintf("... [folded %d more matches in %s at lines %s (%d total)] ...", omitted, target, formatGrepLineSamples(locs), len(run)))
		folded += omitted
		for k := len(run) - 2; k < len(run); k++ {
			s, tr := truncateOversizedGrepLine(run[k].raw)
			if tr {
				truncated++
			}
			out = append(out, s)
		}
	}

	curHeadingFile := ""
	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if f, ln, _, compLike, ok := parseFlatGrepMatchLine(lines[i]); ok && !compLike {
			run := []grepItem{{raw: lines[i], file: f, lineNo: ln}}
			j := i + 1
			for j < len(lines) {
				f2, ln2, _, compLike2, ok2 := parseFlatGrepMatchLine(lines[j])
				if !ok2 || compLike2 || f2 != f {
					break
				}
				run = append(run, grepItem{raw: lines[j], file: f2, lineNo: ln2})
				j++
			}
			flushRun(run, false)
			curHeadingFile = ""
			i = j
			continue
		}
		if curHeadingFile != "" {
			if ln, _, ok := parseHeadingGrepMatchLine(lines[i]); ok {
				run := []grepItem{{raw: lines[i], file: curHeadingFile, lineNo: ln}}
				j := i + 1
				for j < len(lines) {
					ln2, _, ok2 := parseHeadingGrepMatchLine(lines[j])
					if !ok2 {
						break
					}
					run = append(run, grepItem{raw: lines[j], file: curHeadingFile, lineNo: ln2})
					j++
				}
				flushRun(run, true)
				i = j
				continue
			}
		}
		if isHeadingGrepFilePath(trimmed) && i+1 < len(lines) {
			if _, _, ok := parseHeadingGrepMatchLine(lines[i+1]); ok {
				curHeadingFile = trimmed
				out = append(out, lines[i])
				i++
				continue
			}
		}
		if trimmed == "" {
			curHeadingFile = ""
		}
		out = append(out, lines[i])
		i++
	}

	if folded == 0 && truncated == 0 {
		return ""
	}
	header := fmt.Sprintf("[Babel 历史工具输出蒸馏：grep/rg search 原 %d 行 / %d 字，保留全部文件与首尾匹配，已折叠 %d 条重复匹配]", len(lines), origRunes, folded)
	if folded == 0 && truncated > 0 {
		header = fmt.Sprintf("[Babel 历史工具输出蒸馏：grep/rg search 原 %d 行 / %d 字，已截断 %d 条超长行]", len(lines), origRunes, truncated)
	}
	return header + "\n" + strings.Join(out, "\n")
}

func parseRustArrowLocation(line string) (file, lineCol string, ok bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "--> ") {
		return "", "", false
	}
	loc := strings.TrimSpace(t[4:])
	lastC := strings.LastIndexByte(loc, ':')
	if lastC <= 0 {
		return "", "", false
	}
	seg := loc[lastC+1:]
	if !isAllASCIIDigits(seg) {
		return "", "", false
	}
	prevC := strings.LastIndexByte(loc[:lastC], ':')
	if prevC > 0 && isAllASCIIDigits(loc[prevC+1:lastC]) {
		return loc[:prevC], loc[prevC+1:], true
	}
	return loc[:lastC], seg, true
}

func parseRustDiagHeader(line string) (codeOrKind string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return "", false
	}
	if strings.HasPrefix(t, "error[") {
		if end := strings.Index(t, "]: "); end > len("error[") && end <= 24 {
			return "error[" + t[len("error["):end] + "]", true
		}
	}
	if strings.HasPrefix(t, "warning[") {
		if end := strings.Index(t, "]: "); end > len("warning[") && end <= 32 {
			return "warning[" + t[len("warning["):end] + "]", true
		}
	}
	if strings.HasPrefix(t, "error: ") && !strings.HasPrefix(t, "error: could not compile") && !strings.HasPrefix(t, "error: aborting due to") {
		return "error", true
	}
	if strings.HasPrefix(t, "warning: ") && !strings.Contains(t, " warning emitted") && !strings.Contains(t, " warnings emitted") {
		return "warning", true
	}
	return "", false
}

func isRustSnippetLine(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if strings.HasPrefix(t, " ") {
		st := strings.TrimLeft(t, " ")
		return strings.HasPrefix(st, "|") || strings.HasPrefix(st, "= ")
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	return i > 0 && i < len(t) && strings.HasPrefix(t[i:], " | ") || (i > 0 && strings.HasSuffix(t, " |"))
}

func formatRustLocList(locs []string) string {
	if len(locs) <= 36 {
		return strings.Join(locs, ", ")
	}
	// Preserve every unique file path at least once, plus head/tail samples.
	var b strings.Builder
	seenFile := make(map[string]bool, 16)
	included := make([]bool, len(locs))
	for i, loc := range locs {
		f := loc
		if c := strings.IndexByte(loc, ':'); c > 0 {
			f = loc[:c]
		}
		if i < 12 || i >= len(locs)-8 || !seenFile[f] {
			included[i] = true
			seenFile[f] = true
		}
	}
	first := true
	omitting := false
	for i, loc := range locs {
		if !included[i] {
			if !omitting {
				b.WriteString(", ...")
				omitting = true
			}
			continue
		}
		omitting = false
		if !first {
			b.WriteString(", ")
		}
		b.WriteString(loc)
		first = false
	}
	return b.String()
}

func parseESLintStylishItem(line string) (lineCol, kind, msg, rule string, ok bool) {
	if len(line) < 8 || line[0] != ' ' {
		return "", "", "", "", false
	}
	lc, _, pos, ok := nextTokenSpan(line, 0)
	if !ok {
		return "", "", "", "", false
	}
	colon := strings.IndexByte(lc, ':')
	if colon <= 0 || !isAllASCIIDigits(lc[:colon]) || !isAllASCIIDigits(lc[colon+1:]) {
		return "", "", "", "", false
	}
	k, _, pos, ok := nextTokenSpan(line, pos)
	if !ok || (k != "error" && k != "warning") {
		return "", "", "", "", false
	}
	rest := strings.TrimSpace(line[pos:])
	if rest == "" {
		return "", "", "", "", false
	}
	// Rule name at the end is separated by >=2 spaces.
	if idx := strings.LastIndex(rest, "  "); idx > 0 {
		candidateRule := strings.TrimSpace(rest[idx:])
		if candidateRule != "" && !strings.ContainsAny(candidateRule, " \t") {
			return lc, k, strings.TrimSpace(rest[:idx]), candidateRule, true
		}
	}
	return lc, k, rest, "", true
}

// distillCompilerBlocksLines folds repeated Rust/Clippy multi-line diagnostic
// blocks and ESLint stylish per-file diagnostic runs while preserving every unique
// error code, rule name, file path, line:col location, diagnostic message, and count.
func distillCompilerBlocksLines(lines []string) ([]string, int) {
	if len(lines) < 6 {
		return lines, 0
	}

	// Stage 1: Rust / Cargo Clippy multi-line diagnostic blocks.
	type rustBlock struct {
		startIdx int
		endIdx   int
		codeKind string
		fileLoc  string
		sig      string
	}
	var blocks []rustBlock
	sigToGroup := make(map[string]int, 8)
	var groups [][]int

	for i := 0; i < len(lines); {
		codeKind, ok := parseRustDiagHeader(lines[i])
		if !ok || i+1 >= len(lines) {
			i++
			continue
		}
		file, lc, locOK := parseRustArrowLocation(lines[i+1])
		if !locOK {
			i++
			continue
		}
		end := i + 2
		var sigBuf strings.Builder
		sigBuf.WriteString(strings.TrimSuffix(lines[i], "\r"))
		for end < len(lines) {
			ln := strings.TrimSuffix(lines[end], "\r")
			if isRustSnippetLine(ln) || strings.HasPrefix(ln, "help: ") || strings.HasPrefix(ln, "note: ") {
				trimmed := strings.TrimSpace(ln)
				if strings.HasPrefix(trimmed, "= ") || strings.HasPrefix(trimmed, "help: ") || strings.HasPrefix(trimmed, "note: ") {
					sigBuf.WriteByte('\n')
					sigBuf.WriteString(trimmed)
				} else if caretIdx := strings.Index(trimmed, "^"); caretIdx >= 0 {
					afterCarets := strings.TrimLeft(trimmed[caretIdx:], "^")
					if strings.TrimSpace(afterCarets) != "" {
						sigBuf.WriteByte('\n')
						sigBuf.WriteString(strings.TrimSpace(afterCarets))
					}
				}
				end++
				continue
			}
			break
		}
		if end == i+2 {
			i++
			continue
		}
		sig := sigBuf.String()
		gid, exists := sigToGroup[sig]
		if !exists {
			gid = len(groups)
			sigToGroup[sig] = gid
			groups = append(groups, nil)
		}
		bIdx := len(blocks)
		blocks = append(blocks, rustBlock{
			startIdx: i,
			endIdx:   end,
			codeKind: codeKind,
			fileLoc:  file + ":" + lc,
			sig:      sig,
		})
		groups[gid] = append(groups[gid], bIdx)
		i = end
	}

	cur := lines
	folded := 0
	if len(blocks) >= 3 {
		hasFoldable := false
		for _, grp := range groups {
			if len(grp) >= 3 {
				hasFoldable = true
				break
			}
		}
		if hasFoldable {
			out := make([]string, 0, len(cur))
			bCursor := 0
			for i := 0; i < len(cur); {
				for bCursor < len(blocks) && blocks[bCursor].startIdx < i {
					bCursor++
				}
				if bCursor < len(blocks) && blocks[bCursor].startIdx == i {
					ent := blocks[bCursor]
					gid := sigToGroup[ent.sig]
					grp := groups[gid]
					if len(grp) >= 3 {
						if grp[0] == bCursor {
							out = append(out, cur[ent.startIdx:ent.endIdx]...)
							locs := make([]string, 0, len(grp)-1)
							for _, gIdx := range grp[1:] {
								locs = append(locs, blocks[gIdx].fileLoc)
							}
							out = append(out, fmt.Sprintf("[... +%d more %s at %s (%d total)]", len(grp)-1, ent.codeKind, formatRustLocList(locs), len(grp)))
							folded += len(grp) - 1
						}
						bCursor++
						i = ent.endIdx
						continue
					}
					out = append(out, cur[ent.startIdx:ent.endIdx]...)
					bCursor++
					i = ent.endIdx
					continue
				}
				out = append(out, cur[i])
				i++
			}
			cur = out
		}
	}

	// Stage 2: ESLint / Biome stylish blocks (unindented file path + indented line:col items).
	var eslintOut []string
	ensureEslintOut := func(upTo int) {
		if eslintOut == nil {
			eslintOut = make([]string, 0, len(cur))
			eslintOut = append(eslintOut, cur[:upTo]...)
		}
	}
	for i := 0; i < len(cur); {
		hdr := strings.TrimSuffix(cur[i], "\r")
		if isHeadingGrepFilePath(hdr) && i+1 < len(cur) {
			if _, _, _, _, ok := parseESLintStylishItem(cur[i+1]); ok {
				j := i + 1
				type esItem struct {
					raw     string
					lineCol string
					key     string
					label   string
				}
				var items []esItem
				keyToGroup := make(map[string]int, 4)
				var esGroups [][]int
				for j < len(cur) {
					lc, kind, msg, rule, ok2 := parseESLintStylishItem(cur[j])
					if !ok2 {
						break
					}
					key := kind + "|" + rule + "|" + msg
					lbl := rule
					if lbl == "" {
						lbl = kind
					}
					gid, exists := keyToGroup[key]
					if !exists {
						gid = len(esGroups)
						keyToGroup[key] = gid
						esGroups = append(esGroups, nil)
					}
					idx := len(items)
					items = append(items, esItem{raw: cur[j], lineCol: lc, key: key, label: lbl})
					esGroups[gid] = append(esGroups[gid], idx)
					j++
				}
				hasFold := false
				for _, g := range esGroups {
					if len(g) >= 3 {
						hasFold = true
						break
					}
				}
				if hasFold {
					ensureEslintOut(i)
					eslintOut = append(eslintOut, cur[i])
					for idx, it := range items {
						grp := esGroups[keyToGroup[it.key]]
						if len(grp) >= 3 {
							if grp[0] == idx {
								eslintOut = append(eslintOut, it.raw)
								locs := make([]string, 0, len(grp)-1)
								for _, gIdx := range grp[1:] {
									locs = append(locs, items[gIdx].lineCol)
								}
								eslintOut = append(eslintOut, fmt.Sprintf("  [... +%d more %s in %s at %s (%d total)]", len(grp)-1, it.label, hdr, formatLocSampleList(locs), len(grp)))
								folded += len(grp) - 1
							}
							continue
						}
						eslintOut = append(eslintOut, it.raw)
					}
					i = j
					continue
				}
			}
		}
		if eslintOut != nil {
			eslintOut = append(eslintOut, cur[i])
		}
		i++
	}
	if eslintOut != nil {
		cur = eslintOut
	}

	// Stage 3: Ruff multi-line diagnostic blocks (file:line:col: RULE msg + code frame / = help:).
	var ruffFolded int
	cur, ruffFolded = foldRuffCheckBlocks(cur)
	folded += ruffFolded

	// Stage 4: Biome check multi-line diagnostic blocks (file:line:col lint/... ━━━ + code frame / fix diff).
	var biomeFolded int
	cur, biomeFolded = foldBiomeCheckBlocks(cur)
	folded += biomeFolded

	return cur, folded
}

func isRuffRuleCode(tok string) bool {
	if tok == "invalid-syntax" || tok == "syntax-error" {
		return true
	}
	if len(tok) < 4 || len(tok) > 10 {
		return false
	}
	i := 0
	for i < len(tok) && tok[i] >= 'A' && tok[i] <= 'Z' {
		i++
	}
	if i == 0 || i > 6 {
		return false
	}
	digits := len(tok) - i
	if digits < 3 || digits > 4 {
		return false
	}
	return isAllASCIIDigits(tok[i:])
}

func parseRuffHeaderLine(line string) (ruleCode string, isFormatB bool, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return "", false, false
	}
	// Format A: path/file.py:12:8: F401 [*] `os` imported but unused
	if _, _, code, msg, okDiag := parseCompilerDiagLine(t); okDiag && code == "" && msg != "" {
		tok := msg
		if sp := strings.IndexByte(tok, ' '); sp > 0 {
			tok = tok[:sp]
		}
		if isRuffRuleCode(tok) && len(msg) > len(tok)+1 {
			return tok, false, true
		}
	}
	// Format B (Ruff 0.10+): F401 [*] `os` imported but unused  (next line: " --> file.py:12:8")
	if sp := strings.IndexByte(t, ' '); sp >= 4 && sp <= 14 {
		tok := t[:sp]
		if isRuffRuleCode(tok) && strings.TrimSpace(t[sp+1:]) != "" {
			return tok, true, true
		}
	}
	return "", false, false
}

func isRuffArrowLocationLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	for _, pfx := range [...]string{"--> ", "┌─> ", "┌─ "} {
		if strings.HasPrefix(t, pfx) {
			loc := strings.TrimSpace(t[len(pfx):])
			return strings.Contains(loc, ":")
		}
	}
	return false
}

func isRuffSnippetOrHelpLine(line string) (isHelp bool, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	trimmed := strings.TrimSpace(t)
	if trimmed == "" {
		return false, false
	}
	if strings.HasPrefix(trimmed, "= help:") || strings.HasPrefix(trimmed, "help:") {
		return true, true
	}
	if strings.HasPrefix(trimmed, "= note:") || strings.HasPrefix(trimmed, "note:") || strings.HasPrefix(trimmed, "info:") {
		return false, true
	}
	if trimmed == "|" || trimmed == "│" ||
		strings.HasPrefix(trimmed, "| ") || strings.HasPrefix(trimmed, "│ ") ||
		strings.HasPrefix(trimmed, "┌─") || strings.HasPrefix(trimmed, "╰─") ||
		strings.HasPrefix(trimmed, "└─") || strings.HasPrefix(trimmed, "├─") {
		return false, true
	}
	// Numbered source snippet line: "12 | import os" or "  12 │ import os"
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i < len(trimmed) {
		afterNum := trimmed[i:]
		if afterNum == " |" || afterNum == " │" || strings.HasPrefix(afterNum, " | ") || strings.HasPrefix(afterNum, " │ ") {
			return false, true
		}
	}
	return false, false
}

func foldRuffCheckBlocks(lines []string) ([]string, int) {
	type ruffBlock struct {
		startIdx      int
		headerEndIdx  int
		endIdx        int
		ruleCode      string
		helpLine      string
		foldableLines int
	}
	var blocks []ruffBlock
	totalFoldable := 0

	for i := 0; i < len(lines); {
		rule, isFmtB, ok := parseRuffHeaderLine(lines[i])
		if !ok {
			i++
			continue
		}
		headerEnd := i + 1
		if isFmtB {
			if headerEnd >= len(lines) || !isRuffArrowLocationLine(lines[headerEnd]) {
				i++
				continue
			}
			headerEnd++
		}
		j := headerEnd
		helpLine := ""
		for j < len(lines) {
			isHelp, okFrame := isRuffSnippetOrHelpLine(lines[j])
			if !okFrame {
				break
			}
			if isHelp && helpLine == "" {
				helpLine = lines[j]
			}
			j++
		}
		frameLen := j - headerEnd
		if frameLen < 2 {
			i++
			continue
		}
		blocks = append(blocks, ruffBlock{
			startIdx:      i,
			headerEndIdx:  headerEnd,
			endIdx:        j,
			ruleCode:      rule,
			helpLine:      helpLine,
			foldableLines: frameLen,
		})
		totalFoldable += frameLen
		i = j
	}
	if len(blocks) < 3 || totalFoldable < 4 {
		return lines, 0
	}

	out := make([]string, 0, len(lines))
	folded := 0
	seenRule := make(map[string]bool, len(blocks))
	bCursor := 0
	lastBlockEnd := blocks[len(blocks)-1].endIdx
	emittedSummary := false

	for i := 0; i < len(lines); {
		for bCursor < len(blocks) && blocks[bCursor].startIdx < i {
			bCursor++
		}
		if bCursor < len(blocks) && blocks[bCursor].startIdx == i {
			blk := blocks[bCursor]
			out = append(out, lines[blk.startIdx:blk.headerEndIdx]...)
			keptHelp := 0
			if !seenRule[blk.ruleCode] {
				seenRule[blk.ruleCode] = true
				if blk.helpLine != "" {
					out = append(out, blk.helpLine)
					keptHelp = 1
				}
			}
			folded += blk.foldableLines - keptHelp
			i = blk.endIdx
			bCursor++
			// Collapse single blank separator line between consecutive folded Ruff blocks.
			if i < len(lines) && strings.TrimSpace(lines[i]) == "" && bCursor < len(blocks) && blocks[bCursor].startIdx == i+1 {
				folded++
				i++
			}
			if i >= lastBlockEnd && !emittedSummary {
				out = append(out, fmt.Sprintf("... [Babel folded %d Ruff code-frame/help lines across %d diagnostics] ...", folded, len(blocks)))
				emittedSummary = true
			}
			continue
		}
		out = append(out, lines[i])
		i++
	}
	if folded == 0 {
		return lines, 0
	}
	return out, folded
}

func isBiomeRuleName(tok string) bool {
	if strings.HasPrefix(tok, "lint/") || strings.HasPrefix(tok, "assist/") || strings.HasPrefix(tok, "suppressions/") || strings.HasPrefix(tok, "internalError/") {
		return len(tok) > 5
	}
	switch tok {
	case "format", "parse", "organizeImports":
		return true
	default:
		return false
	}
}

func parseBiomeHeaderLine(line string) (compactHeader, rule string, hasBar bool, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return "", "", false, false
	}
	sp := strings.IndexByte(t, ' ')
	if sp <= 3 {
		return "", "", false, false
	}
	loc := t[:sp]
	rest := strings.TrimSpace(t[sp+1:])
	if rest == "" {
		return "", "", false, false
	}
	// Verify loc is <file>:<line>:<col> (with optional Windows drive letter).
	searchFrom := 0
	if hasWindowsDrivePrefix(loc) {
		searchFrom = 2
	}
	lastColon := strings.LastIndexByte(loc, ':')
	if lastColon <= searchFrom {
		return "", "", false, false
	}
	col := loc[lastColon+1:]
	if !isAllASCIIDigits(col) {
		return "", "", false, false
	}
	prevColon := strings.LastIndexByte(loc[:lastColon], ':')
	if prevColon <= searchFrom {
		return "", "", false, false
	}
	ln := loc[prevColon+1 : lastColon]
	if !isAllASCIIDigits(ln) {
		return "", "", false, false
	}
	file := loc[:prevColon]
	if !strings.ContainsAny(file, "./\\") {
		return "", "", false, false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || !isBiomeRuleName(fields[0]) {
		return "", "", false, false
	}
	rule = fields[0]
	compactHeader = loc + " " + rule
	for _, f := range fields[1:] {
		if f == "FIXABLE" || f == "INTERNAL" {
			compactHeader += " " + f
		} else if strings.Contains(f, "━") || strings.Contains(f, "─") {
			hasBar = true
		}
	}
	return compactHeader, rule, hasBar, true
}

func isBiomeSummaryBoundaryLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if t == "" {
		return false
	}
	return strings.HasPrefix(t, "Checked ") ||
		strings.HasPrefix(t, "Found ") ||
		strings.HasPrefix(t, "The number of diagnostics") ||
		strings.HasPrefix(t, "... [Babel folded ")
}

func foldBiomeCheckBlocks(lines []string) ([]string, int) {
	type biomeBlock struct {
		startIdx      int
		endIdx        int
		compactHeader string
		rule          string
		msgLines      []string
		infoLine      string
		foldableLines int
	}
	var blocks []biomeBlock
	totalFoldable := 0

	for i := 0; i < len(lines); {
		compactHdr, rule, hasBar, ok := parseBiomeHeaderLine(lines[i])
		if !ok {
			i++
			continue
		}
		j := i + 1
		var msgLines []string
		infoLine := ""
		hasFrameOrFix := false
		for j < len(lines) {
			if _, _, _, isNextHdr := parseBiomeHeaderLine(lines[j]); isNextHdr {
				break
			}
			if isBiomeSummaryBoundaryLine(lines[j]) {
				break
			}
			raw := strings.TrimSuffix(lines[j], "\r")
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				j++
				continue
			}
			// Stop at unindented non-Biome lines.
			if raw[0] != ' ' && raw[0] != '\t' {
				break
			}
			if strings.HasPrefix(trimmed, "× ") || strings.HasPrefix(trimmed, "! ") || strings.HasPrefix(trimmed, "✖ ") {
				msgLines = append(msgLines, lines[j])
			} else if strings.HasPrefix(trimmed, "i ") || strings.HasPrefix(trimmed, "ℹ ") {
				if strings.HasPrefix(trimmed, "i Safe fix:") || strings.HasPrefix(trimmed, "i Unsafe fix:") ||
					strings.HasPrefix(trimmed, "ℹ Safe fix:") || strings.HasPrefix(trimmed, "ℹ Unsafe fix:") {
					hasFrameOrFix = true
				} else if infoLine == "" {
					infoLine = lines[j]
				} else {
					hasFrameOrFix = true
				}
			} else if strings.Contains(trimmed, "│") || strings.Contains(trimmed, "|") || strings.HasPrefix(trimmed, ">") {
				hasFrameOrFix = true
			}
			j++
		}
		// Trim trailing blank lines from this block unless followed by another Biome block.
		blockEnd := j
		for blockEnd > i+1 && strings.TrimSpace(lines[blockEnd-1]) == "" {
			blockEnd--
		}
		bodyLines := blockEnd - (i + 1)
		if !hasFrameOrFix && !hasBar {
			i = j
			continue
		}
		foldable := bodyLines - len(msgLines)
		if foldable < 0 {
			foldable = 0
		}
		if hasBar && foldable == 0 {
			foldable = 1
		}
		if foldable > 0 {
			blocks = append(blocks, biomeBlock{
				startIdx:      i,
				endIdx:        blockEnd,
				compactHeader: compactHdr,
				rule:          rule,
				msgLines:      msgLines,
				infoLine:      infoLine,
				foldableLines: foldable,
			})
			totalFoldable += foldable
		}
		i = blockEnd
	}
	if len(blocks) < 2 || totalFoldable < 4 {
		return lines, 0
	}

	out := make([]string, 0, len(lines))
	folded := 0
	seenRule := make(map[string]bool, len(blocks))
	bCursor := 0
	lastBlockEnd := blocks[len(blocks)-1].endIdx
	emittedSummary := false

	for i := 0; i < len(lines); {
		for bCursor < len(blocks) && blocks[bCursor].startIdx < i {
			bCursor++
		}
		if bCursor < len(blocks) && blocks[bCursor].startIdx == i {
			blk := blocks[bCursor]
			out = append(out, blk.compactHeader)
			out = append(out, blk.msgLines...)
			keptInfo := 0
			if !seenRule[blk.rule] {
				seenRule[blk.rule] = true
				if blk.infoLine != "" {
					out = append(out, blk.infoLine)
					keptInfo = 1
				}
			}
			fCount := blk.foldableLines - keptInfo
			if fCount < 0 {
				fCount = 0
			}
			folded += fCount
			i = blk.endIdx
			bCursor++
			// Collapse blank lines between consecutive folded Biome blocks.
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" && bCursor < len(blocks) && blocks[bCursor].startIdx > i {
				folded++
				i++
			}
			if i >= lastBlockEnd && !emittedSummary {
				out = append(out, fmt.Sprintf("... [Babel folded %d Biome code-frame/explanation lines across %d diagnostics] ...", folded, len(blocks)))
				emittedSummary = true
			}
			continue
		}
		out = append(out, lines[i])
		i++
	}
	if folded == 0 {
		return lines, 0
	}
	return out, folded
}

func looksLikeMultiPkgTestSummary(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") {
		return false
	}
	// If local_compress.go's Pass 2c will already invoke distillTestRunnerLines,
	// let distillLogOutputDeterministic handle it unless it is a large Vitest file
	// matrix alongside a failing trace that Pass 4 would otherwise slice.
	goPkgLines := 0
	jestPassLines := 0
	vitestFileLines := 0
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		if _, _, ok := parseGoTestPkgLine(line); ok {
			goPkgLines++
			if goPkgLines >= 6 {
				return true
			}
		} else if k, _, ok := parseJestSuiteStatusLine(line); ok && k == "PASS" {
			jestPassLines++
			if jestPassLines >= 6 {
				return true
			}
		} else if _, isSummary, _, ok := parseJestVitestPassLineEx(line); ok && isSummary {
			vitestFileLines++
			if vitestFileLines >= 8 {
				return true
			}
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return false
}

func parseBuildKitStepLine(line string) (stepID string, kind uint8, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if len(t) < 4 || t[0] != '#' {
		return "", 0, false
	}
	i := 1
	for i < len(t) && i <= 6 && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(t) || t[i] != ' ' {
		return "", 0, false
	}
	stepID = t[1:i]
	rest := strings.TrimSpace(t[i+1:])
	if rest == "" {
		return "", 0, false
	}
	// Classify errors/warnings first so failing steps are never folded.
	if hasFoldStopPrefixCI(rest) ||
		strings.Contains(rest, " ERROR:") ||
		strings.Contains(rest, " did not complete successfully") ||
		strings.Contains(rest, "exit code:") ||
		strings.Contains(rest, "failed to ") {
		return stepID, 2, true
	}
	// Preserve final image export, manifest, tag, and digest lines.
	if strings.HasPrefix(rest, "naming to ") ||
		strings.HasPrefix(rest, "writing image ") ||
		strings.HasPrefix(rest, "exporting to ") ||
		strings.HasPrefix(rest, "exporting layers") ||
		strings.HasPrefix(rest, "exporting manifest") ||
		strings.HasPrefix(rest, "unpacking to ") ||
		strings.HasPrefix(rest, "pushing ") {
		return stepID, 3, true
	}
	// Foldable BuildKit cached / internal / metadata / DONE lines.
	if rest == "CACHED" ||
		strings.HasPrefix(rest, "DONE ") ||
		strings.HasPrefix(rest, "[internal]") ||
		(rest[0] == '[' && strings.Contains(rest, "] ")) ||
		strings.HasPrefix(rest, "transferring ") ||
		strings.HasPrefix(rest, "resolve ") ||
		strings.HasPrefix(rest, "sha256:") ||
		strings.HasPrefix(rest, "pulling ") ||
		strings.HasPrefix(rest, "extracting ") ||
		strings.HasPrefix(rest, "waiting ") ||
		strings.HasPrefix(rest, "verifying ") ||
		strings.HasPrefix(rest, "load ") ||
		strings.HasPrefix(rest, "FROM ") {
		return stepID, 1, true
	}
	return stepID, 4, true
}

func parseBuildKitTimedBodyLine(line string) (stepID, sec, body string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if len(t) < 8 || t[0] != '#' {
		return "", "", "", false
	}
	i := 1
	for i < len(t) && i <= 6 && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(t) || t[i] != ' ' {
		return "", "", "", false
	}
	stepID = t[1:i]
	j := i + 1
	for j < len(t) && t[j] == ' ' {
		j++
	}
	secStart := j
	dotIdx := -1
	for j < len(t) && t[j] != ' ' {
		c := t[j]
		if c == '.' {
			if dotIdx >= 0 {
				return "", "", "", false
			}
			dotIdx = j
		} else if c < '0' || c > '9' {
			return "", "", "", false
		}
		j++
	}
	if dotIdx <= secStart || dotIdx >= j-1 || j >= len(t) {
		return "", "", "", false
	}
	sec = t[secStart:j]
	body = strings.TrimSpace(t[j:])
	if body == "" {
		return "", "", "", false
	}
	return stepID, sec, body, true
}

func isBuildKitErrorOrSummaryBody(body string) bool {
	t := strings.TrimSpace(body)
	if t == "" {
		return false
	}
	lower := strings.ToLower(t)
	// Preserve npm ERR!/error, apt E:, dpkg error, exit codes, fatal/panic/fail, and summaries.
	// Note: npm warn / npm WARN deprecation spam is explicitly foldable inside BuildKit RUN bodies.
	isNpmWarn := strings.HasPrefix(lower, "npm warn ")
	if !isNpmWarn && hasFoldStopPrefixCI(t) {
		return true
	}
	if strings.HasPrefix(t, "E: ") ||
		strings.HasPrefix(t, "ERR!") ||
		strings.HasPrefix(t, "ERR_PNPM_") ||
		strings.HasPrefix(lower, "npm err") ||
		strings.HasPrefix(lower, "npm error") ||
		strings.HasPrefix(t, "FAIL ") ||
		strings.HasPrefix(t, "--- FAIL:") ||
		strings.HasPrefix(t, "Traceback (") ||
		strings.Contains(t, " ERROR:") ||
		strings.Contains(lower, ": error:") ||
		strings.Contains(lower, "error[") ||
		strings.Contains(lower, "dpkg: error") ||
		strings.Contains(lower, "exit code") ||
		strings.Contains(lower, "exit status") ||
		strings.Contains(lower, "did not complete successfully") ||
		strings.Contains(lower, "failed to ") ||
		strings.Contains(lower, "build failed") ||
		strings.Contains(lower, "fatal:") ||
		strings.Contains(lower, "panic:") ||
		strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "no such file or directory") ||
		strings.Contains(lower, "command not found") {
		return true
	}
	// Preserve final step summary lines.
	if (strings.HasPrefix(t, "added ") && strings.Contains(lower, " package")) ||
		strings.HasPrefix(t, "Successfully installed") ||
		strings.HasPrefix(t, "Successfully built") ||
		strings.HasPrefix(t, "Done in ") ||
		strings.HasPrefix(t, "Finished ") ||
		strings.Contains(t, " upgraded, ") ||
		strings.Contains(t, " newly installed") ||
		isUVSummaryLine(t) {
		return true
	}
	return false
}

func isAptGetHitIgnLine(t string) bool {
	for _, pfx := range [...]string{"Get:", "Hit:", "Ign:"} {
		if strings.HasPrefix(t, pfx) && len(t) > len(pfx) && t[len(pfx)] >= '0' && t[len(pfx)] <= '9' {
			return true
		}
	}
	return false
}

func isAlpineApkProgressLine(t string) bool {
	if strings.HasPrefix(t, "fetch http://") || strings.HasPrefix(t, "fetch https://") {
		return true
	}
	if len(t) >= 8 && t[0] == '(' {
		slash := strings.IndexByte(t, '/')
		closeP := strings.IndexByte(t, ')')
		if slash > 1 && closeP > slash+1 && closeP+2 < len(t) &&
			isAllASCIIDigits(t[1:slash]) && isAllASCIIDigits(t[slash+1:closeP]) && t[closeP+1] == ' ' {
			rest := t[closeP+2:]
			return strings.HasPrefix(rest, "Installing ") || strings.HasPrefix(rest, "Upgrading ") || strings.HasPrefix(rest, "Purging ")
		}
	}
	return false
}

func isBuildKitFoldableBody(body string) bool {
	if isBuildKitErrorOrSummaryBody(body) {
		return false
	}
	if _, ok := packageManagerProgressKind(body); ok {
		return true
	}
	t := strings.TrimSpace(body)
	lower := strings.ToLower(t)
	if strings.HasPrefix(lower, "npm warn ") {
		return true
	}
	if isAptGetHitIgnLine(t) || isAlpineApkProgressLine(t) {
		return true
	}
	for _, pfx := range [...]string{
		"Reading package lists",
		"Building dependency tree",
		"Reading state information",
		"Selecting previously unselected package ",
		"Preparing to unpack ",
		"Unpacking ",
		"Setting up ",
		"Processing triggers for ",
		"(Reading database ",
		"Fetched ",
		"debconf: ",
		"The following NEW packages will be installed:",
		"The following additional packages will be installed:",
		"Need to get ",
		"After this operation,",
		"Installing : ",
		"Downloading Packages:",
		"Running transaction",
	} {
		if strings.HasPrefix(t, pfx) {
			return true
		}
	}
	return false
}

func isTerraformKnownAfterApplyLine(line string) bool {
	raw := strings.TrimSuffix(line, "\r")
	if len(raw) == 0 || (raw[0] != ' ' && raw[0] != '\t') {
		return false
	}
	t := strings.TrimSpace(raw)
	if !strings.HasPrefix(t, "+ ") || !strings.HasSuffix(t, "= (known after apply)") {
		return false
	}
	if strings.Contains(t, "->") || hasFoldStopPrefixCI(t) {
		return false
	}
	lower := strings.ToLower(t)
	if strings.Contains(lower, "forces replacement") || strings.Contains(lower, "must be replaced") {
		return false
	}
	return true
}

func isClassicDockerBuildStepHeader(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if !strings.HasPrefix(t, "Step ") {
		return false
	}
	rest := t[len("Step "):]
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || !isAllASCIIDigits(rest[:slash]) {
		return false
	}
	afterSlash := rest[slash+1:]
	colon := strings.Index(afterSlash, " : ")
	if colon <= 0 || !isAllASCIIDigits(afterSlash[:colon]) {
		return false
	}
	return true
}

func isClassicDockerArrowMetaLine(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if !strings.HasPrefix(t, " ---> ") {
		return false
	}
	rest := strings.TrimSpace(t[len(" ---> "):])
	if rest == "Using cache" || strings.HasPrefix(rest, "Running in ") {
		return true
	}
	// Hex image/layer ID (12+ hex chars).
	if len(rest) >= 12 && len(rest) <= 64 {
		for i := 0; i < len(rest); i++ {
			c := rest[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
		return true
	}
	return false
}

func isTerraformProgressLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if t == "" || hasFoldStopPrefixCI(t) {
		return false
	}
	if strings.HasPrefix(t, "+") || strings.HasPrefix(t, "-") || strings.HasPrefix(t, "~") || strings.HasPrefix(t, "#") {
		return false
	}
	colon := strings.Index(t, ": ")
	if colon <= 0 {
		return false
	}
	addr := t[:colon]
	if strings.ContainsAny(addr, " \t") || !strings.ContainsRune(addr, '.') {
		return false
	}
	after := t[colon+2:]
	return strings.HasPrefix(after, "Refreshing state...") ||
		after == "Reading..." ||
		strings.HasPrefix(after, "Read complete after ") ||
		strings.HasPrefix(after, "Still reading...") ||
		strings.HasPrefix(after, "Still creating...") ||
		strings.HasPrefix(after, "Still modifying...") ||
		strings.HasPrefix(after, "Still destroying...")
}

func isPulumiUnchangedLine(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if len(t) < 10 || t[0] != ' ' {
		return false
	}
	trimmed := strings.TrimSpace(t)
	if trimmed == "" || hasFoldStopPrefixCI(trimmed) {
		return false
	}
	tok1, _, pos, ok1 := nextTokenSpan(trimmed, 0)
	if !ok1 || strings.Count(tok1, ":") < 2 {
		return false
	}
	_, _, pos, ok2 := nextTokenSpan(trimmed, pos)
	if !ok2 {
		return false
	}
	tok3, _, pos, ok3 := nextTokenSpan(trimmed, pos)
	if !ok3 || (tok3 != "unchanged" && tok3 != "refreshing") {
		return false
	}
	_, _, _, hasMore := nextTokenSpan(trimmed, pos)
	return !hasMore
}

func looksLikeBuildKitOrInfraPlan(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") {
		return false
	}
	bkFoldable := 0
	bkBodyFoldable := 0
	classicSteps := 0
	tfProgress := 0
	tfKnownAfterApply := 0
	pulumiUnchanged := 0
	gradleFoldable := 0
	mavenFoldable := 0
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		if _, kind, ok := parseBuildKitStepLine(line); ok {
			if kind == 1 {
				bkFoldable++
				if bkFoldable >= 6 {
					return true
				}
			} else if kind == 4 {
				if _, _, body, okBody := parseBuildKitTimedBodyLine(line); okBody && isBuildKitFoldableBody(body) {
					bkBodyFoldable++
					if bkBodyFoldable >= 6 {
						return true
					}
				}
			}
		} else if isClassicDockerBuildStepHeader(line) {
			classicSteps++
			if classicSteps >= 6 {
				return true
			}
		} else if isTerraformProgressLine(line) {
			tfProgress++
			if tfProgress >= 6 {
				return true
			}
		} else if isTerraformKnownAfterApplyLine(line) {
			tfKnownAfterApply++
			if tfKnownAfterApply >= 6 {
				return true
			}
		} else if isPulumiUnchangedLine(line) {
			pulumiUnchanged++
			if pulumiUnchanged >= 6 {
				return true
			}
		} else if isGradleFoldableTaskLine(line) {
			gradleFoldable++
			if gradleFoldable >= 4 {
				return true
			}
		} else if isMavenFoldableInfoLine(line) {
			mavenFoldable++
			if mavenFoldable >= 4 {
				return true
			}
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return false
}

func distillBuildKitAndInfraLines(lines []string) (out []string, folded int, label string) {
	if len(lines) < 6 {
		return lines, 0, ""
	}
	cur := lines

	// Stage 1: Docker BuildKit (#N CACHED / [stage ...] / DONE).
	stepPreserve := make(map[string]bool, 16)
	bkLineStep := make([]string, len(cur))
	bkLineKind := make([]uint8, len(cur))
	bkCount := 0
	for i, ln := range cur {
		if sid, kind, ok := parseBuildKitStepLine(ln); ok {
			bkLineStep[i] = sid
			bkLineKind[i] = kind
			bkCount++
			if kind != 1 {
				stepPreserve[sid] = true
			}
		}
	}
	if bkCount >= 6 {
		var next []string
		for i := 0; i < len(cur); {
			isFoldableBK := bkLineKind[i] == 1 && !stepPreserve[bkLineStep[i]]
			if !isFoldableBK {
				if next != nil {
					next = append(next, cur[i])
				}
				i++
				continue
			}
			j := i + 1
			lastNonEmpty := i
			nonEmptyCnt := 1
			cachedSteps := make(map[string]bool, 8)
			totalSteps := make(map[string]bool, 16)
			totalSteps[bkLineStep[i]] = true
			if strings.HasSuffix(strings.TrimSpace(cur[i]), "CACHED") {
				cachedSteps[bkLineStep[i]] = true
			}
			for j < len(cur) {
				if bkLineKind[j] == 1 && !stepPreserve[bkLineStep[j]] {
					nonEmptyCnt++
					lastNonEmpty = j
					totalSteps[bkLineStep[j]] = true
					if strings.HasSuffix(strings.TrimSpace(cur[j]), "CACHED") {
						cachedSteps[bkLineStep[j]] = true
					}
					j++
					continue
				}
				if strings.TrimSpace(cur[j]) == "" && j+1 < len(cur) && bkLineKind[j+1] == 1 && !stepPreserve[bkLineStep[j+1]] {
					j++
					continue
				}
				break
			}
			if nonEmptyCnt >= 4 && len(totalSteps) >= 2 && lastNonEmpty > i {
				if next == nil {
					next = make([]string, 0, len(cur))
					next = append(next, cur[:i]...)
				}
				omitted := (lastNonEmpty + 1 - i) - 2
				next = append(next,
					cur[i],
					fmt.Sprintf("... [Babel folded %d BuildKit step lines (%d cached, %d steps)] ...", omitted, len(cachedSteps), len(totalSteps)),
					cur[lastNonEmpty],
				)
				folded += omitted
				label = "Docker BuildKit"
				i = lastNonEmpty + 1
				continue
			}
			if next != nil {
				next = append(next, cur[i:j]...)
			}
			i = j
		}
		if next != nil {
			cur = next
		}

		// Stage 1b: Fold repetitive BuildKit `#N <sec> <body>` RUN step body floods
		// (apt Get:/Preparing to unpack/Unpacking/Setting up, npm warn, Downloading,
		// package-manager progress, normalized template repeats, and long non-error runs)
		// while preserving errors, exit codes, ERROR, step headers, and DONE summaries.
		var bodyOut []string
		for i := 0; i < len(cur); {
			sid, _, body, ok := parseBuildKitTimedBodyLine(cur[i])
			if !ok || isBuildKitErrorOrSummaryBody(body) {
				if bodyOut != nil {
					bodyOut = append(bodyOut, cur[i])
				}
				i++
				continue
			}
			// 1) Known foldable progress/package-manager/apt/npm-warn run (>= 4 lines).
			if isBuildKitFoldableBody(body) {
				j := i + 1
				for j < len(cur) {
					sid2, _, body2, ok2 := parseBuildKitTimedBodyLine(cur[j])
					if !ok2 || sid2 != sid || !isBuildKitFoldableBody(body2) {
						break
					}
					j++
				}
				if j-i >= 4 {
					if bodyOut == nil {
						bodyOut = make([]string, 0, len(cur))
						bodyOut = append(bodyOut, cur[:i]...)
					}
					bodyOut = append(bodyOut,
						cur[i],
						fmt.Sprintf("... [Babel folded %d BuildKit #%s step body lines (%d total)] ...", j-i-2, sid, j-i),
						cur[j-1],
					)
					folded += j - i - 2
					if label == "" {
						label = "Docker BuildKit"
					}
					i = j
					continue
				}
			}
			// 2) Consecutive non-error timed body lines in the same step sharing normalized template (>= 4 lines).
			tmpl := normalizeLogSignatureText(body)
			j := i + 1
			for j < len(cur) {
				sid2, _, body2, ok2 := parseBuildKitTimedBodyLine(cur[j])
				if !ok2 || sid2 != sid || isBuildKitErrorOrSummaryBody(body2) || isPass4DiagnosticLine(body2) || normalizeLogSignatureText(body2) != tmpl {
					break
				}
				j++
			}
			if j-i >= 4 {
				if bodyOut == nil {
					bodyOut = make([]string, 0, len(cur))
					bodyOut = append(bodyOut, cur[:i]...)
				}
				bodyOut = append(bodyOut,
					cur[i],
					fmt.Sprintf("... [Babel folded %d BuildKit #%s step body lines (%d total)] ...", j-i-2, sid, j-i),
					cur[j-1],
				)
				folded += j - i - 2
				if label == "" {
					label = "Docker BuildKit"
				}
				i = j
				continue
			}
			// 3) Long heterogeneous non-error/non-diagnostic timed body run within the same step (>= 12 lines).
			if !isPass4DiagnosticLine(body) {
				k := i + 1
				for k < len(cur) {
					sid2, _, body2, ok2 := parseBuildKitTimedBodyLine(cur[k])
					if !ok2 || sid2 != sid || isBuildKitErrorOrSummaryBody(body2) || isPass4DiagnosticLine(body2) {
						break
					}
					k++
				}
				if k-i >= 12 {
					if bodyOut == nil {
						bodyOut = make([]string, 0, len(cur))
						bodyOut = append(bodyOut, cur[:i]...)
					}
					bodyOut = append(bodyOut,
						cur[i], cur[i+1], cur[i+2],
						fmt.Sprintf("... [Babel folded %d BuildKit #%s step body lines (%d total)] ...", k-i-6, sid, k-i),
						cur[k-3], cur[k-2], cur[k-1],
					)
					folded += k - i - 6
					if label == "" {
						label = "Docker BuildKit"
					}
					i = k
					continue
				}
			}
			if bodyOut != nil {
				bodyOut = append(bodyOut, cur[i])
			}
			i++
		}
		if bodyOut != nil {
			cur = bodyOut
		}
	}

	// Stage 2: Classic `docker build` Step X/Y + ` ---> Using cache` / ` ---> <hash>`.
	type classicStep struct {
		start  int
		end    int
		cached bool
	}
	var cSteps []classicStep
	for i := 0; i < len(cur); {
		if !isClassicDockerBuildStepHeader(cur[i]) {
			i++
			continue
		}
		j := i + 1
		hasCache := false
		onlyArrowMeta := true
		for j < len(cur) && isClassicDockerArrowMetaLine(cur[j]) {
			if strings.Contains(cur[j], "Using cache") {
				hasCache = true
			}
			j++
		}
		if j < len(cur) && !isClassicDockerBuildStepHeader(cur[j]) && strings.TrimSpace(cur[j]) != "" &&
			!strings.HasPrefix(cur[j], "Successfully ") {
			onlyArrowMeta = false
		}
		if onlyArrowMeta && j > i+1 {
			cSteps = append(cSteps, classicStep{start: i, end: j, cached: hasCache})
		}
		i = j
	}
	if len(cSteps) >= 4 {
		var next []string
		cursor := 0
		for b := 0; b < len(cSteps); {
			runEnd := b + 1
			for runEnd < len(cSteps) && cSteps[runEnd].start == cSteps[runEnd-1].end {
				runEnd++
			}
			if runEnd-b >= 4 {
				if next == nil {
					next = make([]string, 0, len(cur))
				}
				next = append(next, cur[cursor:cSteps[b].start]...)
				cachedCnt := 0
				for k := b; k < runEnd; k++ {
					if cSteps[k].cached {
						cachedCnt++
					}
				}
				first := cSteps[b]
				last := cSteps[runEnd-1]
				omitted := (last.end - first.start) - (first.end - first.start) - (last.end - last.start)
				next = append(next, cur[first.start:first.end]...)
				next = append(next, fmt.Sprintf("... [Babel folded %d docker build steps (%d cached)] ...", (runEnd-b)-2, cachedCnt))
				next = append(next, cur[last.start:last.end]...)
				folded += omitted
				if label == "" {
					label = "docker build"
				}
				cursor = last.end
				b = runEnd
				continue
			}
			b = runEnd
		}
		if next != nil {
			next = append(next, cur[cursor:]...)
			cur = next
		}
	}

	// Stage 3: Terraform/OpenTofu refresh/read progress & Pulumi unchanged resource runs.
	var infraOut []string
	for i := 0; i < len(cur); {
		if isTerraformProgressLine(cur[i]) {
			j := i + 1
			nonEmpty := 1
			lastIdx := i
			for j < len(cur) {
				if isTerraformProgressLine(cur[j]) {
					nonEmpty++
					lastIdx = j
					j++
					continue
				}
				if strings.TrimSpace(cur[j]) == "" && j+1 < len(cur) && isTerraformProgressLine(cur[j+1]) {
					j++
					continue
				}
				break
			}
			if nonEmpty >= 4 && lastIdx > i {
				if infraOut == nil {
					infraOut = make([]string, 0, len(cur))
					infraOut = append(infraOut, cur[:i]...)
				}
				omitted := (lastIdx + 1 - i) - 2
				infraOut = append(infraOut, cur[i], fmt.Sprintf("... [Babel folded %d Terraform refresh/read steps (%d total)] ...", nonEmpty-2, nonEmpty), cur[lastIdx])
				folded += omitted
				if label == "" {
					label = "Terraform/OpenTofu"
				}
				i = lastIdx + 1
				continue
			}
			if infraOut != nil {
				infraOut = append(infraOut, cur[i:j]...)
			}
			i = j
			continue
		}
		if isTerraformKnownAfterApplyLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isTerraformKnownAfterApplyLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if infraOut == nil {
					infraOut = make([]string, 0, len(cur))
					infraOut = append(infraOut, cur[:i]...)
				}
				rawFirst := strings.TrimSuffix(cur[i], "\r")
				indent := rawFirst[:len(rawFirst)-len(strings.TrimLeft(rawFirst, " \t"))]
				infraOut = append(infraOut,
					cur[i],
					fmt.Sprintf("%s... [Babel folded %d Terraform (known after apply) attributes (%d total)] ...", indent, j-i-2, j-i),
					cur[j-1],
				)
				folded += j - i - 2
				if label == "" {
					label = "Terraform/OpenTofu"
				}
				i = j
				continue
			}
			if infraOut != nil {
				infraOut = append(infraOut, cur[i:j]...)
			}
			i = j
			continue
		}
		if isPulumiUnchangedLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isPulumiUnchangedLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if infraOut == nil {
					infraOut = make([]string, 0, len(cur))
					infraOut = append(infraOut, cur[:i]...)
				}
				infraOut = append(infraOut, cur[i], fmt.Sprintf("... [Babel folded %d unchanged Pulumi resources (%d total)] ...", j-i-2, j-i), cur[j-1])
				folded += j - i - 2
				if label == "" {
					label = "Pulumi"
				}
				i = j
				continue
			}
			if infraOut != nil {
				infraOut = append(infraOut, cur[i:j]...)
			}
			i = j
			continue
		}
		if isGradleFoldableTaskLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isGradleFoldableTaskLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if infraOut == nil {
					infraOut = make([]string, 0, len(cur))
					infraOut = append(infraOut, cur[:i]...)
				}
				infraOut = append(infraOut, cur[i], fmt.Sprintf("... [Babel folded %d Gradle up-to-date/cached tasks (%d total)] ...", j-i-2, j-i), cur[j-1])
				folded += j - i - 2
				if label == "" {
					label = "Gradle"
				}
				i = j
				continue
			}
			if infraOut != nil {
				infraOut = append(infraOut, cur[i:j]...)
			}
			i = j
			continue
		}
		if isMavenFoldableInfoLine(cur[i]) {
			j := i + 1
			for j < len(cur) && isMavenFoldableInfoLine(cur[j]) {
				j++
			}
			if j-i >= 4 {
				if infraOut == nil {
					infraOut = make([]string, 0, len(cur))
					infraOut = append(infraOut, cur[:i]...)
				}
				infraOut = append(infraOut, cur[i], fmt.Sprintf("... [Babel folded %d Maven download/plugin steps (%d total)] ...", j-i-2, j-i), cur[j-1])
				folded += j - i - 2
				if label == "" {
					label = "Maven"
				}
				i = j
				continue
			}
			if infraOut != nil {
				infraOut = append(infraOut, cur[i:j]...)
			}
			i = j
			continue
		}
		if infraOut != nil {
			infraOut = append(infraOut, cur[i])
		}
		i++
	}
	if infraOut != nil {
		cur = infraOut
	}
	return cur, folded, label
}

func distillSpecializedTestOrInfraLines(lines []string, origRunes int) string {
	text := strings.Join(lines, "\n")
	if looksLikeGrepOutput(text) || looksLikeCodeToolOutput(text) {
		return ""
	}
	isTest := looksLikeMultiPkgTestSummary(text)
	isInfra := looksLikeBuildKitOrInfraPlan(text)
	if !isTest && !isInfra {
		return ""
	}
	return distillSpecializedTestOrInfraLinesCore(lines, origRunes, isTest, isInfra)
}

func distillSpecializedTestOrInfraLinesCore(lines []string, origRunes int, isTest, isInfra bool) string {
	if len(lines) == 0 || strings.HasPrefix(lines[0], "[Babel ") {
		return ""
	}
	if !isTest && !isInfra {
		return ""
	}
	cur := lines
	totalFolded := 0
	label := "test runner"

	if isInfra {
		var infraFolded int
		var infraLabel string
		cur, infraFolded, infraLabel = distillBuildKitAndInfraLines(cur)
		totalFolded += infraFolded
		if infraLabel != "" {
			label = infraLabel
		}
	}
	var stackFolded int
	cur, stackFolded = foldStackTracesInLines(cur)
	totalFolded += stackFolded

	if isTest {
		var testFolded int
		cur, testFolded = distillTestRunnerLines(cur)
		totalFolded += testFolded
	}

	var blockFolded int
	cur, blockFolded = distillCompilerBlocksLines(cur)
	totalFolded += blockFolded

	var diagFolded int
	cur, diagFolded = foldCompilerDiagsAndRepeats(cur)
	totalFolded += diagFolded

	if totalFolded == 0 {
		return ""
	}
	// Do not early-return with an uncompressed verbose infra body when specialized
	// step folding only trimmed a tiny slice of a large output.
	if isInfra && len(cur) >= 80 && len(cur)*100 > len(lines)*75 {
		keep := make([]bool, len(cur))
		headEnd := distillLogHeadLines
		if headEnd > len(cur) {
			headEnd = len(cur)
		}
		for i := 0; i < headEnd; i++ {
			keep[i] = true
		}
		tailStart := len(cur) - distillLogTailLines
		if tailStart < headEnd {
			tailStart = headEnd
		}
		for i := tailStart; i < len(cur); i++ {
			keep[i] = true
		}
		diagCount := 0
		for i := headEnd; i < tailStart; i++ {
			if isUnconditionalInfraKeepLine(cur[i]) {
				keep[i] = true
				continue
			}
			if diagCount < distillLogMaxDiagLines && isPass4DiagnosticLine(cur[i]) {
				keep[i] = true
				diagCount++
			}
		}
		var trimmed []string
		extraOmitted := 0
		for i := 0; i < len(cur); {
			if keep[i] {
				trimmed = append(trimmed, cur[i])
				i++
				continue
			}
			j := i
			for j < len(cur) && !keep[j] {
				j++
			}
			if j-i < 3 {
				trimmed = append(trimmed, cur[i:j]...)
			} else {
				trimmed = append(trimmed, fmt.Sprintf("... [omitted %d lines] ...", j-i))
				extraOmitted += j - i
			}
			i = j
		}
		if extraOmitted > 0 {
			cur = trimmed
			totalFolded += extraOmitted
		}
	}
	return fmt.Sprintf("[Babel 历史工具输出蒸馏：%s 原 %d 行 / %d 字，已折叠 %d 处重复步骤与通过项]\n%s", label, len(lines), origRunes, totalFolded, strings.Join(cur, "\n"))
}

func isUnconditionalInfraKeepLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if t == "" {
		return false
	}
	if strings.Contains(t, "[Babel folded") || strings.Contains(t, "[folded ") {
		return true
	}
	// Terraform / OpenTofu destroys, updates, replacements, warnings, errors, and Plan summary.
	if strings.HasPrefix(t, "Plan:") ||
		strings.HasPrefix(t, "Warning:") ||
		strings.HasPrefix(t, "Error:") ||
		strings.HasPrefix(t, "│ Error:") ||
		strings.HasPrefix(t, "│ Warning:") ||
		strings.HasPrefix(t, "-/+ ") ||
		strings.HasPrefix(t, "+/- ") ||
		strings.HasPrefix(t, "- ") ||
		strings.HasPrefix(t, "~ ") {
		return true
	}
	lower := strings.ToLower(t)
	if strings.Contains(lower, "forces replacement") ||
		strings.Contains(lower, "must be replaced") ||
		strings.Contains(lower, "will be destroyed") ||
		strings.Contains(lower, "exit status") ||
		strings.Contains(lower, "exit code") {
		return true
	}
	// BuildKit step headers (#N [...]), DONE summaries (#N DONE ...), errors/warnings,
	// image exports, and timed error/summary body lines.
	if sid, kind, ok := parseBuildKitStepLine(line); ok {
		if kind == 2 || kind == 3 {
			return true
		}
		rest := strings.TrimSpace(t[1+len(sid):])
		if strings.HasPrefix(rest, "DONE ") || strings.HasPrefix(rest, "[") {
			return true
		}
		if _, _, body, okBody := parseBuildKitTimedBodyLine(line); okBody && isBuildKitErrorOrSummaryBody(body) {
			return true
		}
	}
	if hasFoldStopPrefixCI(t) {
		return true
	}
	return false
}

func looksLikePureNDJSON(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") {
		return false
	}
	nonEmpty := 0
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		t := strings.TrimSpace(strings.TrimSuffix(cleaned[pos:end], "\r"))
		if t != "" {
			if !isNDJSONLineCandidate(t) {
				return false
			}
			nonEmpty++
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return nonEmpty >= 2
}

func isValidDataURIMediaHeaderByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') ||
		b == '/' || b == '+' || b == '.' || b == '-' || b == ';' || b == '=' || b == ' '
}

func isBase64DataPayloadByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') ||
		b == '+' || b == '/' || b == '=' || b == '-' || b == '_'
}

func isASCIIHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isSourceMappingURLPrefix(s string, dataPos int) bool {
	const key = "sourceMappingURL="
	i := dataPos
	for i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
		i--
	}
	return i >= len(key) && strings.EqualFold(s[i-len(key):i], key)
}

func findNextOversizedDataURI(s string, from int) (uriStart, payloadStart, uriEnd int, isBase64, ok bool) {
	const minDataURIBytes = 1024
	const maxHeaderBytes = 128

	pos := from
	for pos < len(s) {
		rel := strings.Index(s[pos:], "data:")
		if rel < 0 {
			return 0, 0, 0, false, false
		}
		start := pos + rel
		if start > 0 {
			prev := s[start-1]
			if (prev >= 'A' && prev <= 'Z') || (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') || prev == '_' {
				pos = start + len("data:")
				continue
			}
		}
		hdrStart := start + len("data:")
		hdrLimit := hdrStart + maxHeaderBytes
		if hdrLimit > len(s) {
			hdrLimit = len(s)
		}
		comma := -1
		validHdr := true
		for i := hdrStart; i < hdrLimit; i++ {
			b := s[i]
			if b == ',' {
				comma = i
				break
			}
			if !isValidDataURIMediaHeaderByte(b) {
				validHdr = false
				break
			}
		}
		if !validHdr || comma < 0 {
			pos = hdrStart
			continue
		}
		hdr := s[hdrStart:comma]
		hasBase64 := strings.HasSuffix(strings.ToLower(hdr), ";base64")
		isSrcMap := isSourceMappingURLPrefix(s, start)
		if !hasBase64 && !isSrcMap {
			pos = comma + 1
			continue
		}
		pStart := comma + 1
		pEnd := pStart
		if hasBase64 {
			for pEnd < len(s) {
				b := s[pEnd]
				if isBase64DataPayloadByte(b) {
					pEnd++
					continue
				}
				if b == '%' && pEnd+2 < len(s) && isASCIIHexByte(s[pEnd+1]) && isASCIIHexByte(s[pEnd+2]) {
					pEnd += 3
					continue
				}
				break
			}
		} else {
			for pEnd < len(s) {
				b := s[pEnd]
				if b <= 0x20 || b >= 0x7f || b == '"' || b == '\'' || b == '`' || b == '<' || b == '>' {
					break
				}
				if b == '*' && pEnd+1 < len(s) && s[pEnd+1] == '/' {
					break
				}
				pEnd++
			}
		}
		if pEnd-start >= minDataURIBytes && pEnd-pStart >= minDataURIBytes-maxHeaderBytes {
			return start, pStart, pEnd, hasBase64, true
		}
		if pEnd > comma+1 {
			pos = pEnd
		} else {
			pos = comma + 1
		}
	}
	return 0, 0, 0, false, false
}

func hasFoldableBase64DataURI(cleaned string) bool {
	if !strings.Contains(cleaned, "data:") || looksLikePureNDJSON(cleaned) {
		return false
	}
	_, _, _, _, ok := findNextOversizedDataURI(cleaned, 0)
	return ok
}

func foldOversizedBase64DataURIs(text string) (folded string, count int, omittedChars int) {
	if !strings.Contains(text, "data:") {
		return text, 0, 0
	}
	var b strings.Builder
	last := 0
	pos := 0
	for {
		_, pStart, pEnd, isB64, ok := findNextOversizedDataURI(text, pos)
		if !ok {
			break
		}
		if count == 0 {
			b.Grow(len(text) / 4)
		}
		b.WriteString(text[last:pStart])
		n := pEnd - pStart
		if isB64 {
			fmt.Fprintf(&b, "[Babel omitted %d chars base64 data URI]", n)
		} else {
			fmt.Fprintf(&b, "[Babel omitted %d chars source-map data URI]", n)
		}
		count++
		omittedChars += n
		last = pEnd
		pos = pEnd
	}
	if count == 0 {
		return text, 0, 0
	}
	b.WriteString(text[last:])
	return b.String(), count, omittedChars
}

func isGradleFoldableTaskLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if !strings.HasPrefix(t, "> Task :") {
		return false
	}
	return strings.HasSuffix(t, " UP-TO-DATE") ||
		strings.HasSuffix(t, " FROM-CACHE") ||
		strings.HasSuffix(t, " NO-SOURCE")
}

func isMavenFoldableInfoLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if !strings.HasPrefix(t, "[INFO] ") {
		return false
	}
	return strings.HasPrefix(t, "[INFO] Downloading from ") ||
		strings.HasPrefix(t, "[INFO] Downloaded from ") ||
		(strings.HasPrefix(t, "[INFO] --- ") && strings.HasSuffix(t, " ---"))
}

func looksLikeK8sOutput(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") {
		return false
	}
	return strings.Contains(cleaned, "managedFields:") ||
		strings.Contains(cleaned, "kubectl.kubernetes.io/last-applied-configuration:") ||
		(strings.Contains(cleaned, "Events:") && strings.Contains(cleaned, "Normal"))
}

func colAtOffset(raw string, byteOffset int) int {
	if byteOffset > len(raw) {
		byteOffset = len(raw)
	}
	cols := 0
	for i := 0; i < byteOffset; i++ {
		if raw[i] == '\t' {
			cols += 4 - (cols % 4)
		} else {
			cols++
		}
	}
	return cols
}

func isYAMLBlockScalarHeader(s string) bool {
	if len(s) == 0 || (s[0] != '|' && s[0] != '>') {
		return false
	}
	i := 1
	seenChomp := false
	seenIndent := false
	for i < len(s) {
		c := s[i]
		if (c == '-' || c == '+') && !seenChomp {
			seenChomp = true
			i++
			continue
		}
		if c >= '1' && c <= '9' && !seenIndent {
			seenIndent = true
			i++
			continue
		}
		break
	}
	rest := strings.TrimSpace(s[i:])
	return rest == "" || strings.HasPrefix(rest, "#")
}

func yamlQuotedScalarClosesOnLine(s string, quote byte, start int) bool {
	if quote == '"' {
		for p := start; p < len(s); p++ {
			if s[p] == '\\' {
				p++
				continue
			}
			if s[p] == '"' {
				return true
			}
		}
		return false
	}
	for p := start; p < len(s); p++ {
		if s[p] == '\'' {
			if p+1 < len(s) && s[p+1] == '\'' {
				p++
				continue
			}
			return true
		}
	}
	return false
}

func isK8sCriticalNormalEvent(reason, rest string) bool {
	lr := strings.ToLower(reason)
	if strings.HasPrefix(lr, "err") {
		return true
	}
	for _, bad := range []string{
		"kill", "unhealthy", "backoff", "fail", "evict", "oom", "preempt",
		"exceeded", "probe", "notready", "error", "warn", "crash", "restart",
		"reboot", "pressure", "outof", "terminat", "timeout", "timedout",
		"sandboxchanged", "invalid", "shutdown", "drain", "cordon",
		"notschedulable", "reject", "denied", "forbidden", "unauthorized",
		"panic", "fatal",
	} {
		if strings.Contains(lr, bad) {
			return true
		}
	}
	lm := strings.ToLower(rest)
	for _, badMsg := range []string{
		"failed liveness", "failed readiness", "failed startup",
		"liveness probe", "readiness probe", "startup probe",
		"oomkilled", "out of memory", "will be restarted",
		"stopping container", "back-off",
	} {
		if strings.Contains(lm, badMsg) {
			return true
		}
	}
	return false
}

func isK8sNormalEventLine(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if len(t) == 0 || (t[0] != ' ' && t[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(t)
	if !strings.HasPrefix(trimmed, "Normal") || len(trimmed) <= len("Normal")+2 {
		return false
	}
	after := trimmed[len("Normal"):]
	if !strings.HasPrefix(after, "  ") && !strings.HasPrefix(after, "\t") {
		return false
	}
	rest := strings.TrimLeft(after, " \t")
	if rest == "" {
		return false
	}
	reasonEnd := strings.IndexAny(rest, " \t")
	var reason, msg string
	if reasonEnd < 0 {
		reason = rest
	} else {
		reason = rest[:reasonEnd]
		msg = rest[reasonEnd:]
	}
	return !isK8sCriticalNormalEvent(reason, msg)
}

func distillK8sLines(lines []string) ([]string, int) {
	if len(lines) < 4 {
		return lines, 0
	}
	var out []string
	folded := 0
	inEvents := false
	eventsIndent := -1
	for i := 0; i < len(lines); {
		raw := strings.TrimSuffix(lines[i], "\r")
		trimmed := strings.TrimSpace(raw)

		if trimmed == "Events:" {
			inEvents = true
			eventsIndent = leadingIndentCols(raw)
			if out != nil {
				out = append(out, lines[i])
			}
			i++
			continue
		}
		if inEvents && trimmed != "" && leadingIndentCols(raw) <= eventsIndent {
			inEvents = false
			eventsIndent = -1
		}

		// Fold metadata.managedFields block in K8s YAML.
		if trimmed == "managedFields:" {
			baseIndent := leadingIndentCols(raw)
			j := i + 1
			for j < len(lines) {
				nxt := strings.TrimSuffix(lines[j], "\r")
				if strings.TrimSpace(nxt) != "" && leadingIndentCols(nxt) <= baseIndent {
					break
				}
				j++
			}
			for j > i+1 && strings.TrimSpace(lines[j-1]) == "" {
				j--
			}
			if j-i >= 3 {
				if out == nil {
					out = make([]string, 0, len(lines))
					out = append(out, lines[:i]...)
				}
				indent := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
				out = append(out, fmt.Sprintf("%smanagedFields: ... [Babel folded %d managedFields lines] ...", indent, j-i-1))
				folded += j - i - 1
				i = j
				continue
			}
		}

		// Fold kubectl.kubernetes.io/last-applied-configuration JSON blobs (block scalar, multi-line quoted/wrapped, or single-line).
		if idx := strings.Index(raw, "kubectl.kubernetes.io/last-applied-configuration:"); idx >= 0 {
			keyEnd := idx + len("kubectl.kubernetes.io/last-applied-configuration:")
			after := strings.TrimSpace(raw[keyEnd:])
			if !strings.Contains(after, "[Babel folded") {
				keyCol := colAtOffset(raw, idx)
				if isYAMLBlockScalarHeader(after) {
					j := i + 1
					for j < len(lines) {
						nxt := strings.TrimSuffix(lines[j], "\r")
						if strings.TrimSpace(nxt) != "" && leadingIndentCols(nxt) <= keyCol {
							break
						}
						j++
					}
					for j > i+1 && strings.TrimSpace(lines[j-1]) == "" {
						j--
					}
					if j-i >= 2 {
						if out == nil {
							out = make([]string, 0, len(lines))
							out = append(out, lines[:i]...)
						}
						out = append(out, raw[:keyEnd]+" [Babel folded last-applied-configuration]")
						folded += j - i - 1
						i = j
						continue
					}
				} else if len(after) > 0 && (after[0] == '"' || after[0] == '\'') {
					quote := after[0]
					if yamlQuotedScalarClosesOnLine(after, quote, 1) {
						if len(after) >= 100 && strings.Contains(after, "{") {
							if out == nil {
								out = make([]string, 0, len(lines))
								out = append(out, lines[:i]...)
							}
							out = append(out, fmt.Sprintf("%s [Babel folded last-applied-configuration (%d chars)]", raw[:keyEnd], len(after)))
							folded++
							i++
							continue
						}
					} else {
						j := i + 1
						closed := false
						hasBrace := strings.Contains(after, "{")
						for j < len(lines) && j < i+256 {
							nxt := strings.TrimSuffix(lines[j], "\r")
							nt := strings.TrimSpace(nxt)
							if nt != "" && leadingIndentCols(nxt) < keyCol {
								break
							}
							if strings.Contains(nt, "{") {
								hasBrace = true
							}
							if yamlQuotedScalarClosesOnLine(nxt, quote, 0) {
								closed = true
								j++
								break
							}
							j++
						}
						if !closed {
							j = i + 1
							for j < len(lines) && j < i+256 {
								nxt := strings.TrimSuffix(lines[j], "\r")
								if strings.TrimSpace(nxt) != "" && leadingIndentCols(nxt) <= keyCol {
									break
								}
								j++
							}
						}
						for j > i+1 && strings.TrimSpace(lines[j-1]) == "" {
							j--
						}
						if j-i >= 2 && hasBrace {
							if out == nil {
								out = make([]string, 0, len(lines))
								out = append(out, lines[:i]...)
							}
							out = append(out, raw[:keyEnd]+" [Babel folded last-applied-configuration]")
							folded += j - i - 1
							i = j
							continue
						}
					}
				} else if after == "" || strings.HasPrefix(after, "{") {
					j := i + 1
					hasBrace := strings.HasPrefix(after, "{")
					for j < len(lines) && j < i+256 {
						nxt := strings.TrimSuffix(lines[j], "\r")
						nt := strings.TrimSpace(nxt)
						if nt != "" && leadingIndentCols(nxt) <= keyCol {
							break
						}
						if strings.Contains(nt, "{") {
							hasBrace = true
						}
						j++
					}
					for j > i+1 && strings.TrimSpace(lines[j-1]) == "" {
						j--
					}
					if j-i >= 2 && hasBrace {
						if out == nil {
							out = make([]string, 0, len(lines))
							out = append(out, lines[:i]...)
						}
						out = append(out, raw[:keyEnd]+" [Babel folded last-applied-configuration]")
						folded += j - i - 1
						i = j
						continue
					}
					if len(after) >= 100 && hasBrace {
						if out == nil {
							out = make([]string, 0, len(lines))
							out = append(out, lines[:i]...)
						}
						out = append(out, fmt.Sprintf("%s [Babel folded last-applied-configuration (%d chars)]", raw[:keyEnd], len(after)))
						folded++
						i++
						continue
					}
				}
			}
		}

		// Fold >= 3 consecutive benign Normal rows strictly inside kubectl describe Events while preserving Warning & critical Normal rows.
		if inEvents && isK8sNormalEventLine(lines[i]) {
			j := i + 1
			for j < len(lines) {
				nxtRaw := strings.TrimSuffix(lines[j], "\r")
				if strings.TrimSpace(nxtRaw) != "" && leadingIndentCols(nxtRaw) <= eventsIndent {
					break
				}
				if !isK8sNormalEventLine(lines[j]) {
					break
				}
				j++
			}
			if j-i >= 3 {
				if out == nil {
					out = make([]string, 0, len(lines))
					out = append(out, lines[:i]...)
				}
				indent := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
				out = append(out, lines[i], fmt.Sprintf("%s... [Babel folded %d Normal events (%d total)] ...", indent, j-i-2, j-i), lines[j-1])
				folded += j - i - 2
				i = j
				continue
			}
			if out != nil {
				out = append(out, lines[i:j]...)
			}
			i = j
			continue
		}

		if out != nil {
			out = append(out, lines[i])
		}
		i++
	}
	if out == nil {
		return lines, 0
	}
	return out, folded
}

func isHTTPStatusOrRequestStart(line string) bool {
	t := strings.TrimSuffix(line, "\r")
	if strings.HasPrefix(t, "< ") {
		t = t[2:]
	}
	if strings.HasPrefix(t, "HTTP/1.") || strings.HasPrefix(t, "HTTP/2") || strings.HasPrefix(t, "HTTP/3") {
		return true
	}
	if strings.HasPrefix(line, "> ") {
		rest := t[2:]
		for _, m := range []string{"GET ", "POST ", "PUT ", "PATCH ", "DELETE ", "HEAD ", "OPTIONS "} {
			if strings.HasPrefix(rest, m) && strings.Contains(rest, " HTTP/") {
				return true
			}
		}
	}
	return false
}

func parseHTTPDumpHeaderLine(line string) (prefix, origKey, lowerKey, val string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	switch {
	case strings.HasPrefix(t, "< "):
		prefix = "< "
		t = t[2:]
	case strings.HasPrefix(t, "> "):
		prefix = "> "
		t = t[2:]
	}
	if t == "" || t[0] == ' ' || t[0] == '\t' || t[0] == '{' || t[0] == '[' {
		return "", "", "", "", false
	}
	colon := strings.IndexByte(t, ':')
	if colon <= 0 {
		return "", "", "", "", false
	}
	origKey = t[:colon]
	for i := 0; i < len(origKey); i++ {
		c := origKey[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return "", "", "", "", false
		}
	}
	return prefix, origKey, strings.ToLower(origKey), t[colon+1:], true
}

func isVerboseFoldableHTTPHeader(prefix, lowerKey string) bool {
	if strings.HasPrefix(lowerKey, "x-ratelimit-") ||
		strings.HasPrefix(lowerKey, "ratelimit-") ||
		lowerKey == "retry-after" ||
		lowerKey == "x-github-request-id" ||
		lowerKey == "x-github-sso" ||
		lowerKey == "content-security-policy" ||
		lowerKey == "content-security-policy-report-only" ||
		lowerKey == "strict-transport-security" {
		return false
	}
	if strings.HasPrefix(lowerKey, "x-github-") {
		return true
	}
	switch lowerKey {
	case "report-to", "nel", "reporting-endpoints", "alt-svc", "accept-ch", "critical-ch":
		return true
	}
	return prefix == "> " && lowerKey == "user-agent"
}

func compactSetCookieHeaderVal(val string) (string, bool) {
	trimmed := strings.TrimLeft(val, " \t")
	lead := val[:len(val)-len(trimmed)]
	nameVal := trimmed
	attrs := ""
	if semi := strings.IndexByte(trimmed, ';'); semi >= 0 {
		nameVal = trimmed[:semi]
		attrs = trimmed[semi:]
	}
	eq := strings.IndexByte(nameVal, '=')
	if eq <= 0 {
		return val, false
	}
	cookieVal := strings.TrimSpace(nameVal[eq+1:])
	if len(cookieVal) <= 64 || strings.Contains(cookieVal, "[Babel folded") {
		return val, false
	}
	return fmt.Sprintf("%s%s=[Babel folded value (%d chars)]%s", lead, nameVal[:eq], len(cookieVal), attrs), true
}

func looksLikeHTTPDumpLines(lines []string) bool {
	for i := 0; i < len(lines); i++ {
		if !isHTTPStatusOrRequestStart(lines[i]) {
			continue
		}
		hdrs := 0
		for j := i + 1; j < len(lines) && j < i+40; j++ {
			t := strings.TrimSpace(strings.TrimSuffix(lines[j], "\r"))
			if t == "" || t == "<" || t == ">" {
				break
			}
			if _, _, _, _, ok := parseHTTPDumpHeaderLine(lines[j]); ok {
				hdrs++
				if hdrs >= 3 {
					return true
				}
			}
		}
	}
	return false
}

func distillHTTPDumpLines(lines []string) ([]string, int) {
	if len(lines) < 4 {
		return lines, 0
	}
	var out []string
	folded := 0
	for i := 0; i < len(lines); {
		if !isHTTPStatusOrRequestStart(lines[i]) {
			if out != nil {
				out = append(out, lines[i])
			}
			i++
			continue
		}
		if out != nil {
			out = append(out, lines[i])
		}
		j := i + 1
		for j < len(lines) {
			t := strings.TrimSuffix(lines[j], "\r")
			trimmed := strings.TrimSpace(t)
			if trimmed == "" || trimmed == "<" || trimmed == ">" {
				break
			}
			if isHTTPStatusOrRequestStart(t) {
				if out != nil {
					out = append(out, lines[j])
				}
				j++
				continue
			}
			if strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "{ ") || strings.HasPrefix(t, "} ") {
				if out != nil {
					out = append(out, lines[j])
				}
				j++
				continue
			}
			prefix, origKey, lowerKey, val, ok := parseHTTPDumpHeaderLine(lines[j])
			if !ok {
				break
			}
			if isVerboseFoldableHTTPHeader(prefix, lowerKey) {
				k := j + 1
				for k < len(lines) {
					p2, _, lk2, _, ok2 := parseHTTPDumpHeaderLine(lines[k])
					if !ok2 || p2 != prefix || !isVerboseFoldableHTTPHeader(p2, lk2) {
						break
					}
					k++
				}
				if k-j >= 2 {
					if out == nil {
						out = make([]string, 0, len(lines))
						out = append(out, lines[:j]...)
					}
					out = append(out, fmt.Sprintf("%s... [Babel folded %d verbose HTTP headers] ...", prefix, k-j))
					folded += k - j
					j = k
					continue
				}
				if len(val) > 100 && !strings.Contains(val, "[Babel folded") {
					if out == nil {
						out = make([]string, 0, len(lines))
						out = append(out, lines[:j]...)
					}
					out = append(out, fmt.Sprintf("%s%s: [Babel folded %d chars]", prefix, origKey, len(strings.TrimSpace(val))))
					folded++
					j++
					continue
				}
			} else if lowerKey == "set-cookie" {
				if compacted, ok := compactSetCookieHeaderVal(val); ok {
					if out == nil {
						out = make([]string, 0, len(lines))
						out = append(out, lines[:j]...)
					}
					out = append(out, prefix+origKey+":"+compacted)
					folded++
					j++
					continue
				}
			}
			if out != nil {
				out = append(out, lines[j])
			}
			j++
		}
		i = j
	}
	if out == nil {
		return lines, 0
	}
	return out, folded
}

func isBundlerAssetTableLine(line string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if t == "" {
		return false
	}
	if strings.Contains(t, "│ gzip:") || strings.Contains(t, "| gzip:") {
		return strings.Contains(t, "dist/") || strings.Contains(t, "assets/") ||
			strings.Contains(t, ".js") || strings.Contains(t, ".css") || strings.Contains(t, ".html")
	}
	if (strings.HasPrefix(t, "┌ ") || strings.HasPrefix(t, "├ ") || strings.HasPrefix(t, "└ ")) &&
		(strings.HasSuffix(t, " kB") || strings.HasSuffix(t, " B") || strings.HasSuffix(t, " MB")) {
		return true
	}
	return false
}

func looksLikeBundlerTableLines(lines []string) bool {
	cnt := 0
	for _, ln := range lines {
		if isBundlerAssetTableLine(ln) {
			cnt++
			if cnt >= 4 {
				return true
			}
		}
	}
	return false
}

func distillBundlerTableLines(lines []string) ([]string, int) {
	if len(lines) < 4 {
		return lines, 0
	}
	var out []string
	folded := 0
	for i := 0; i < len(lines); {
		if !isBundlerAssetTableLine(lines[i]) {
			if out != nil {
				out = append(out, lines[i])
			}
			i++
			continue
		}
		j := i + 1
		for j < len(lines) && isBundlerAssetTableLine(lines[j]) {
			j++
		}
		if j-i >= 4 {
			if out == nil {
				out = make([]string, 0, len(lines))
				out = append(out, lines[:i]...)
			}
			out = append(out, lines[i], fmt.Sprintf("... [Babel folded %d bundler asset/route lines (%d total)] ...", j-i-2, j-i), lines[j-1])
			folded += j - i - 2
			i = j
			continue
		}
		if out != nil {
			out = append(out, lines[i:j]...)
		}
		i = j
	}
	if out == nil {
		return lines, 0
	}
	return out, folded
}

// --- git status distiller ---

func isGitStatusPorcelainConflict(line string) bool {
	if len(line) < 4 || line[2] != ' ' {
		return false
	}
	switch line[:2] {
	case "UU", "AA", "DD", "AU", "UA", "DU", "UD":
		return true
	default:
		return false
	}
}

func parseGitStatusPorcelainLine(line string) (code string, isConflict bool, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if len(t) < 4 || t[2] != ' ' || strings.TrimSpace(t[3:]) == "" {
		return "", false, false
	}
	xy := t[:2]
	if isGitStatusPorcelainConflict(t) {
		return xy, true, true
	}
	switch xy {
	case " M", "M ", "MM", " A", "A ", "AM", " D", "D ", "MD", " R", "R ", "RM", " C", "C ", "??", "!!":
		return xy, false, true
	default:
		return "", false, false
	}
}

func isGitStatusConflictLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, "\r")))
	if lower == "" {
		return false
	}
	return strings.HasPrefix(lower, "both modified:") ||
		strings.HasPrefix(lower, "both added:") ||
		strings.HasPrefix(lower, "both deleted:") ||
		strings.HasPrefix(lower, "deleted by us:") ||
		strings.HasPrefix(lower, "deleted by them:") ||
		strings.HasPrefix(lower, "added by us:") ||
		strings.HasPrefix(lower, "added by them:") ||
		strings.Contains(lower, "unmerged")
}

func gitStatusSectionKind(line string) (string, bool) {
	t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	switch t {
	case "Unmerged paths:":
		return "unmerged", true
	case "Changes to be committed:":
		return "staged", true
	case "Changes not staged for commit:":
		return "unstaged", true
	case "Untracked files:":
		return "untracked", true
	case "Ignored files:":
		return "ignored", true
	default:
		return "", false
	}
}

func looksLikeGitStatus(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") || strings.HasPrefix(strings.TrimSpace(cleaned), "[Babel ") {
		return false
	}
	hasBranchHdr := strings.Contains(cleaned, "On branch ") ||
		strings.Contains(cleaned, "HEAD detached at ") ||
		strings.Contains(cleaned, "HEAD detached from ") ||
		strings.Contains(cleaned, "Not currently on any branch.")
	if hasBranchHdr && (strings.Contains(cleaned, "Changes to be committed:") ||
		strings.Contains(cleaned, "Changes not staged for commit:") ||
		strings.Contains(cleaned, "Untracked files:") ||
		strings.Contains(cleaned, "Unmerged paths:")) {
		return true
	}
	// Short porcelain format: `git status -sb` ("## branch..." + >= 8 status lines).
	firstNonEmpty := ""
	porcelainCount := 0
	nonEmpty := 0
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		ln := strings.TrimSuffix(cleaned[pos:end], "\r")
		if strings.TrimSpace(ln) != "" {
			nonEmpty++
			if firstNonEmpty == "" {
				firstNonEmpty = ln
			} else if _, _, ok := parseGitStatusPorcelainLine(ln); ok {
				porcelainCount++
			}
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return strings.HasPrefix(firstNonEmpty, "## ") && porcelainCount >= 8 && porcelainCount*5 >= (nonEmpty-1)*4
}

func isGitStatusFoldableEntryLine(line, section string) bool {
	if section == "" || section == "unmerged" {
		return false
	}
	raw := strings.TrimSuffix(line, "\r")
	if raw == "" || isGitStatusConflictLine(raw) {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "(") || strings.HasPrefix(trimmed, "... [Babel folded") {
		return false
	}
	// Long `git status` file lines are tab-indented (or indented by >= 4 spaces when tabs expanded).
	if raw[0] != '\t' && !strings.HasPrefix(raw, "    ") {
		return false
	}
	return true
}

func distillGitStatusLines(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(strings.TrimSpace(lines[0]), "[Babel ") {
		return ""
	}
	// Check porcelain (`git status -sb`) format first.
	firstNonEmptyIdx := -1
	for i, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			firstNonEmptyIdx = i
			break
		}
	}
	if firstNonEmptyIdx >= 0 && strings.HasPrefix(strings.TrimSuffix(lines[firstNonEmptyIdx], "\r"), "## ") {
		out := make([]string, 0, len(lines))
		folded := 0
		for i := 0; i < len(lines); {
			code, isConflict, ok := parseGitStatusPorcelainLine(lines[i])
			if !ok || isConflict {
				out = append(out, lines[i])
				i++
				continue
			}
			j := i + 1
			for j < len(lines) {
				c2, conf2, ok2 := parseGitStatusPorcelainLine(lines[j])
				if !ok2 || conf2 || c2 != code {
					break
				}
				j++
			}
			if j-i >= 8 {
				out = append(out,
					lines[i], lines[i+1], lines[i+2],
					fmt.Sprintf("... [Babel folded %d git status %q entries (%d total)] ...", j-i-5, strings.TrimSpace(code), j-i),
					lines[j-2], lines[j-1],
				)
				folded += j - i - 5
				i = j
				continue
			}
			out = append(out, lines[i:j]...)
			i = j
		}
		if folded == 0 {
			return ""
		}
		return fmt.Sprintf("[Babel 历史工具输出蒸馏：git status 原 %d 行 / %d 字，保留分支、冲突与首尾文件样本，已折叠 %d 条重复状态行]\n%s", len(lines), origRunes, folded, strings.Join(out, "\n"))
	}

	// Standard long `git status` format.
	out := make([]string, 0, len(lines))
	folded := 0
	section := ""
	for i := 0; i < len(lines); {
		if sec, ok := gitStatusSectionKind(lines[i]); ok {
			section = sec
			out = append(out, lines[i])
			i++
			continue
		}
		raw := strings.TrimSuffix(lines[i], "\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && raw[0] != ' ' && raw[0] != '\t' {
			section = ""
			out = append(out, lines[i])
			i++
			continue
		}
		if isGitStatusFoldableEntryLine(lines[i], section) {
			j := i + 1
			for j < len(lines) && isGitStatusFoldableEntryLine(lines[j], section) {
				j++
			}
			if j-i >= 8 {
				indent := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
				out = append(out,
					lines[i], lines[i+1], lines[i+2],
					fmt.Sprintf("%s... [Babel folded %d %s entries (%d total)] ...", indent, j-i-5, section, j-i),
					lines[j-2], lines[j-1],
				)
				folded += j - i - 5
				i = j
				continue
			}
			out = append(out, lines[i:j]...)
			i = j
			continue
		}
		out = append(out, lines[i])
		i++
	}
	if folded == 0 {
		return ""
	}
	return fmt.Sprintf("[Babel 历史工具输出蒸馏：git status 原 %d 行 / %d 字，保留分支、冲突与各区首尾样本，已折叠 %d 条文件项]\n%s", len(lines), origRunes, folded, strings.Join(out, "\n"))
}

// --- git log distiller ---

func isGitHexHash(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func parseGitLogCommitHeader(line string) (hash, decorations string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if !strings.HasPrefix(t, "commit ") {
		return "", "", false
	}
	rest := t[len("commit "):]
	hash = rest
	if sp := strings.IndexByte(rest, ' '); sp > 0 {
		hash = rest[:sp]
		decorations = strings.TrimSpace(rest[sp+1:])
		if !strings.HasPrefix(decorations, "(") || !strings.HasSuffix(decorations, ")") {
			return "", "", false
		}
	}
	if !isGitHexHash(hash) {
		return "", "", false
	}
	return hash, decorations, true
}

func parseGitLogOneline(line string) (hash, rest string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if t == "" || t[0] == ' ' || t[0] == '\t' {
		return "", "", false
	}
	sp := strings.IndexByte(t, ' ')
	if sp < 7 || sp > 40 {
		return "", "", false
	}
	// Reject columnar table rows (e.g. `docker ps` hex container IDs followed by >= 2 spaces
	// or wide column alignment padding). `git log --oneline` always separates hash and subject
	// with a single space.
	if sp+1 >= len(t) || t[sp+1] == ' ' || t[sp+1] == '\t' || strings.Contains(t[sp+1:], "   ") {
		return "", "", false
	}
	hash = t[:sp]
	if !isGitHexHash(hash) {
		return "", "", false
	}
	rest = strings.TrimSpace(t[sp+1:])
	if rest == "" || strings.Contains(rest, " | ") {
		return "", "", false
	}
	// Reject hex dumps like "00000000 48 65 6c 6c ...".
	hasAlphaWord := false
	for _, f := range strings.Fields(rest) {
		if len(f) >= 3 {
			letters := 0
			for i := 0; i < len(f); i++ {
				if (f[i] >= 'g' && f[i] <= 'z') || (f[i] >= 'G' && f[i] <= 'Z') {
					letters++
				}
			}
			if letters > 0 {
				hasAlphaWord = true
				break
			}
		}
	}
	if !hasAlphaWord {
		return "", "", false
	}
	return hash, rest, true
}

func looksLikeGitLog(cleaned string) bool {
	if !strings.Contains(cleaned, "\n") || strings.HasPrefix(strings.TrimSpace(cleaned), "[Babel ") {
		return false
	}
	commitHeaders := 0
	metaHeaders := 0
	onelineCount := 0
	nonEmpty := 0
	firstNonEmptyIsOneline := false
	pos := 0
	for pos <= len(cleaned) {
		rel := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if rel >= 0 {
			end = pos + rel
		}
		ln := strings.TrimSuffix(cleaned[pos:end], "\r")
		if strings.TrimSpace(ln) != "" {
			nonEmpty++
			if _, _, ok := parseGitLogCommitHeader(ln); ok {
				commitHeaders++
			} else if strings.HasPrefix(ln, "Author:") || strings.HasPrefix(ln, "Date:") || strings.HasPrefix(ln, "AuthorDate:") {
				metaHeaders++
			} else if _, _, ok := parseGitLogOneline(ln); ok {
				if nonEmpty == 1 {
					firstNonEmptyIsOneline = true
				}
				onelineCount++
			}
		}
		if commitHeaders >= 4 && metaHeaders >= 2 {
			return true
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return firstNonEmptyIsOneline && onelineCount >= 12 && nonEmpty > 0 && onelineCount*5 >= nonEmpty*4
}

func shortGitHash(h string) string {
	if len(h) > 10 {
		return h[:10]
	}
	return h
}

func distillGitLogLines(lines []string, origRunes int) string {
	if len(lines) == 0 || strings.HasPrefix(strings.TrimSpace(lines[0]), "[Babel ") {
		return ""
	}
	// Format A: multi-line `git log` parsed into whole commit records (never cut mid-header).
	type gitCommit struct {
		start       int
		end         int
		hash        string
		decorations string
		subject     string
	}
	var commits []gitCommit
	for i := 0; i < len(lines); i++ {
		if h, dec, ok := parseGitLogCommitHeader(lines[i]); ok {
			if len(commits) > 0 {
				commits[len(commits)-1].end = i
			}
			commits = append(commits, gitCommit{
				start:       i,
				end:         len(lines),
				hash:        h,
				decorations: dec,
			})
		}
	}
	if len(commits) >= 4 {
		for idx := range commits {
			c := &commits[idx]
			seenBlank := false
			for k := c.start + 1; k < c.end; k++ {
				raw := strings.TrimSuffix(lines[k], "\r")
				tr := strings.TrimSpace(raw)
				if tr == "" {
					seenBlank = true
					continue
				}
				if seenBlank && c.subject == "" {
					c.subject = tr
					break
				}
			}
		}
		out := make([]string, 0, len(commits)+32)
		if commits[0].start > 0 {
			out = append(out, lines[:commits[0].start]...)
		}
		formatOneLine := func(c gitCommit) string {
			s := shortGitHash(c.hash)
			if c.decorations != "" {
				s += " " + c.decorations
			}
			if c.subject != "" {
				s += " " + c.subject
			}
			return s
		}
		const keepRecentFull = 3
		compactedCount := 0
		foldedCount := 0
		if len(commits) <= 25 {
			for i, c := range commits {
				if i < keepRecentFull {
					out = append(out, lines[c.start:c.end]...)
				} else {
					out = append(out, formatOneLine(c))
					compactedCount++
				}
			}
		} else {
			const headCompactEnd = 12
			const tailKeep = 5
			for i := 0; i < keepRecentFull; i++ {
				out = append(out, lines[commits[i].start:commits[i].end]...)
			}
			for i := keepRecentFull; i < headCompactEnd; i++ {
				out = append(out, formatOneLine(commits[i]))
				compactedCount++
			}
			midStart := headCompactEnd
			midEnd := len(commits) - tailKeep
			foldedCount = midEnd - midStart
			out = append(out, fmt.Sprintf("... [Babel folded %d older commits (%s..%s, %d total commits)] ...",
				foldedCount, shortGitHash(commits[midStart].hash), shortGitHash(commits[midEnd-1].hash), len(commits)))
			for i := midEnd; i < len(commits); i++ {
				out = append(out, formatOneLine(commits[i]))
				compactedCount++
			}
		}
		if compactedCount == 0 && foldedCount == 0 {
			return ""
		}
		return fmt.Sprintf("[Babel 历史工具输出蒸馏：git log 原 %d commits / %d 行 / %d 字，完整保留最近 %d 条提交，压缩 %d 条 / 折叠 %d 条历史提交]\n%s",
			len(commits), len(lines), origRunes, keepRecentFull, compactedCount, foldedCount, strings.Join(out, "\n"))
	}

	// Format B: `git log --oneline` (>= 16 commits).
	type onelineItem struct {
		idx  int
		hash string
	}
	var items []onelineItem
	for i, ln := range lines {
		if h, _, ok := parseGitLogOneline(ln); ok {
			items = append(items, onelineItem{idx: i, hash: h})
		}
	}
	if len(items) < 16 {
		return ""
	}
	const keepHead = 8
	const keepTail = 4
	midStart := keepHead
	midEnd := len(items) - keepTail
	if midEnd-midStart < 4 {
		return ""
	}
	out := make([]string, 0, keepHead+keepTail+4)
	out = append(out, lines[:items[midStart].idx]...)
	out = append(out, fmt.Sprintf("... [Babel folded %d commits (%s..%s, %d total)] ...",
		midEnd-midStart, shortGitHash(items[midStart].hash), shortGitHash(items[midEnd-1].hash), len(items)))
	out = append(out, lines[items[midEnd].idx:]...)
	return fmt.Sprintf("[Babel 历史工具输出蒸馏：git log 原 %d 条提交 / %d 字，保留首尾提交，已折叠 %d 条中间提交]\n%s",
		len(items), origRunes, midEnd-midStart, strings.Join(out, "\n"))
}
