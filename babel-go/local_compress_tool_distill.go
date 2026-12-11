package main

import (
	"fmt"
	"regexp"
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

	for _, rawLine := range lines {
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
				out = append(out, rawLine)
				hunkHasChanges = true
				continue
			}
			if len(line) > 0 && line[0] == ' ' {
				ctxRun = append(ctxRun, rawLine)
				continue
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

func looksLikeDirListing(cleaned string) bool {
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
func distillDirListingLines(lines []string, origRunes int) string {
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
	colonIdx := strings.Index(t, "::")
	if colonIdx <= 0 {
		return false
	}
	modPart := t[:colonIdx]
	if !strings.HasSuffix(modPart, ".py") || strings.ContainsAny(modPart, " \t") {
		return false
	}
	if strings.Contains(t, "FAILED") || strings.Contains(t, "ERROR") || strings.Contains(t, "XFAIL") || strings.Contains(t, "SKIPPED") {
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
	return mid != "" && !strings.ContainsAny(mid, " \t")
}

func parseJestVitestPassLine(line string) (indent string, isFileSummary, ok bool) {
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
		return "", false, false
	}
	if rest == "" || strings.HasPrefix(rest, "Tests ") || strings.HasPrefix(rest, "Test Files ") {
		return "", false, false
	}
	isFileSummary = (strings.Contains(rest, ".test.") || strings.Contains(rest, ".spec.")) &&
		(strings.Contains(rest, " test)") || strings.Contains(rest, " tests)"))
	return line[:lead], isFileSummary, true
}

// distillTestRunnerLines collapses passing test-runner lines across parallel
// go test (=== RUN / === PAUSE / === CONT / --- PASS:), pytest, cargo test,
// and jest/vitest outputs while preserving every failure, skip, panic, and log.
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

	// Pass B: pytest, cargo test, and jest/vitest passing runs.
	var out []string
	for i := 0; i < len(cur); {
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
		if indent, isSummary, ok := parseJestVitestPassLine(cur[i]); ok {
			j := i + 1
			for j < len(cur) {
				ind2, sum2, ok2 := parseJestVitestPassLine(cur[j])
				if !ok2 || ind2 != indent || sum2 != isSummary {
					break
				}
				j++
			}
			minRun := 4
			if isSummary {
				minRun = 8
			}
			if j-i >= minRun {
				if out == nil {
					out = make([]string, 0, len(cur))
					out = append(out, cur[:i]...)
				}
				out = append(out, cur[i], fmt.Sprintf("%s... [folded %d passing tests (%d total)] ...", indent, j-i-2, j-i), cur[j-1])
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
