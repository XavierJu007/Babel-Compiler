package compression

import (
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

const (
	// MinFileReadDeltaBytes is the minimum raw byte length for cross-turn file-read
	// delta and superseded-read compression.
	MinFileReadDeltaBytes = 320
	// MinFileReadDeltaLines is the minimum number of lines a file read must contain
	// before participating in cross-turn file-read delta or superseded-read folding.
	MinFileReadDeltaLines = 8
	// MaxFileReadDiffLines caps per-side diff line count to guarantee <1ms worst-case
	// latency with zero quadratic blowup.
	MaxFileReadDiffLines = 4000
	// MinFileReadSavingsBytes is the minimum byte savings required before adopting a
	// file-read delta, sub-range reference, or superseded-read fold.
	MinFileReadSavingsBytes = 120
	// MinFileReadSavingsPct is the minimum percentage byte reduction required (30%).
	MinFileReadSavingsPct = 30
	// MinFileReadMatchPct is the minimum unchanged-line match ratio for unified_delta (60%).
	MinFileReadMatchPct = 60
	// MaxFileReadChangedPct is the maximum changed-line ratio for unified_delta (35%).
	MaxFileReadChangedPct = 35

	// FileReadDeltaKindUnified identifies a lossless unified-diff delta against an
	// earlier confirmed-verbatim anchor.
	FileReadDeltaKindUnified = "unified_delta"
	// FileReadDeltaKindSubrange identifies a lossless 1-line sub-range reference
	// pointing back to an earlier confirmed-verbatim anchor.
	FileReadDeltaKindSubrange = "subrange_ref"
	// FileReadDeltaKindSuperseded identifies a distilled 1-line stub folding an older
	// read whose range is completely superseded by a newer read of the same file.
	FileReadDeltaKindSuperseded = "superseded"

	maxFileReadScanBytes      = 2 * 1024 * 1024
	fileReadUnifiedContext    = 3
	fileReadMyersMaxD         = 256
	fileReadMaxDiffWorkBudget = 250000
)

// FileReadTarget identifies the normalized file path and optional 1-based inclusive
// line range requested by a coding-agent file-read tool call.
type FileReadTarget struct {
	Path      string // normalized path (forward slashes, no leading "./")
	StartLine int    // 1-based inclusive start line (0 if unspecified)
	EndLine   int    // 1-based inclusive end line (0 if unspecified / to EOF)
}

// FileReadTurn describes a single tool-result occurrence participating in
// cross-turn file-read delta and superseded-read compression.
type FileReadTurn struct {
	Text                string
	Target              FileReadTarget
	TurnIndex           int    // 1-based logical tool turn index
	SlotGroup           int    // distinct tool output slot group
	CallID              string // optional tool_call_id / tool_use_id
	ToolName            string // optional tool name (e.g. "Read", "read_file")
	Mutable             bool   // true iff outside cache_control prefix and outside keep_recent
	ImmutableAnchorOnly bool   // true iff locked in an immutable prefix (e.g. cache_control) before mutable turns
	Epoch               int    // 0 if uncommitted / non-epoch; >=1 for committed epoch buckets
	Skip                bool   // true if already folded by whole-string or code-block dedup
	ProtectedAnchor     bool   // true if already referenced as an anchor (must remain verbatim)
}

// FileReadDeltaFold records a single cross-turn file-read delta, sub-range reference,
// or superseded-read fold.
type FileReadDeltaFold struct {
	TurnIdx       int
	AnchorTurnIdx int
	Kind          string // "unified_delta", "subrange_ref", or "superseded"
	FilePath      string
	StartLine     int
	EndLine       int
	AnchorStart   int
	AnchorEnd     int
	AddedLines    int
	RemovedLines  int
	Unchanged     int
	SavedBytes    int
	Rewritten     string
}

// FileReadDeltaResult captures rewritten tool outputs, verbatim anchor bookkeeping,
// and detailed fold metadata.
type FileReadDeltaResult struct {
	Rewritten    map[int]string
	UsedAsAnchor map[int]bool
	Folds        []FileReadDeltaFold
	FoldByTurn   map[int]FileReadDeltaFold
}

// NormalizeFileReadPath normalizes a file path from tool-call arguments for exact
// cross-turn matching, rejecting empty values, directories, globs (* / ?), and
// control characters.
func NormalizeFileReadPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 1024 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '*' || c == '?' || c == '\n' || c == '\r' || c == 0 {
			return ""
		}
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if strings.HasSuffix(s, "/") {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "" || cleaned == "." || cleaned == ".." || cleaned == "/" {
		return ""
	}
	for strings.HasPrefix(cleaned, "./") {
		cleaned = strings.TrimPrefix(cleaned, "./")
	}
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

const gutterLColon gutterStyle = 100

func parseFileNumberedLine(line string) (parsedNumberedLine, bool) {
	if p, ok := parseNumberedCodeLine(line); ok {
		return p, true
	}
	// Support Codex / editor "L123: code" or "  L123: code" gutter format.
	n := len(line)
	if n < 3 {
		return parsedNumberedLine{}, false
	}
	i := 0
	for i < n && i < 16 && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= n || line[i] != 'L' {
		return parsedNumberedLine{}, false
	}
	i++
	digitStart := i
	for i < n && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	digitLen := i - digitStart
	if digitLen == 0 || digitLen > 7 || i >= n || line[i] != ':' {
		return parsedNumberedLine{}, false
	}
	if digitLen > 1 && line[digitStart] == '0' {
		return parsedNumberedLine{}, false
	}
	lineNo, err := strconv.Atoi(line[digitStart:i])
	if err != nil || lineNo <= 0 {
		return parsedNumberedLine{}, false
	}
	return parsedNumberedLine{
		lineNo:      lineNo,
		style:       gutterLColon,
		rawAfterSep: line[i+1:],
	}, true
}

func finalizeFileNumberedLines(parsed []parsedNumberedLine) []string {
	if len(parsed) == 0 {
		return nil
	}
	style := parsed[0].style
	if style != gutterLColon {
		out, _ := finalizeNumberedCodeLines(parsed)
		return out
	}
	hasNonEmpty := false
	allHaveSpace := true
	for _, p := range parsed {
		if len(p.rawAfterSep) == 0 {
			continue
		}
		hasNonEmpty = true
		if p.rawAfterSep[0] != ' ' {
			allHaveSpace = false
			break
		}
	}
	stripSpace := hasNonEmpty && allHaveSpace
	out := make([]string, len(parsed))
	for i, p := range parsed {
		s := p.rawAfterSep
		if stripSpace && len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
		out[i] = s
	}
	return out
}

func containsForbiddenBabelMarker(s string) bool {
	if !strings.Contains(s, "[Babel ") && !strings.Contains(s, "[babel-ref:") {
		return false
	}
	return strings.Contains(s, "[babel-ref:") ||
		strings.Contains(s, "[Babel 跨轮") ||
		strings.Contains(s, "[Babel 过期") ||
		strings.Contains(s, "[Babel 历史") ||
		strings.Contains(s, "[Babel duplicate")
}

func isRecognizedXMLTrailer(suffix string) bool {
	s := strings.TrimSpace(suffix)
	if s == "" {
		return true
	}
	for s != "" {
		if strings.HasPrefix(s, contextXMLBackrefPrefix) {
			end := strings.IndexByte(s, ']')
			if end < 0 {
				return false
			}
			s = strings.TrimSpace(s[end+1:])
			continue
		}
		if strings.HasPrefix(s, "<system-reminder>") {
			end := strings.Index(s, "</system-reminder>")
			if end < 0 {
				return false
			}
			s = strings.TrimSpace(s[end+len("</system-reminder>"):])
			continue
		}
		if strings.HasPrefix(s, "<environment_context>") {
			end := strings.Index(s, "</environment_context>")
			if end < 0 {
				return false
			}
			s = strings.TrimSpace(s[end+len("</environment_context>"):])
			continue
		}
		return false
	}
	return true
}

func looksLikeFileReadError(text string, rawLines []codeTextLine) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	if hasASCIIPrefixFold(trimmed, "<tool_use_error>") || strings.Contains(trimmed[:min(len(trimmed), 256)], "<tool_use_error>") {
		return true
	}
	if trimmed[0] == '{' {
		head := trimmed[:min(len(trimmed), 240)]
		if strings.Contains(head, `"error"`) || strings.Contains(head, `"is_error":true`) || strings.Contains(head, `"is_error": true`) {
			return true
		}
	}
	checked := 0
	for _, rl := range rawLines {
		line := strings.TrimSpace(rl.raw)
		if line == "" {
			continue
		}
		checked++
		if hasASCIIPrefixFold(line, "error:") ||
			hasASCIIPrefixFold(line, "err:") ||
			hasASCIIPrefixFold(line, "fatal:") ||
			hasASCIIPrefixFold(line, "exception:") ||
			hasASCIIPrefixFold(line, "traceback (most recent call last):") ||
			hasASCIIPrefixFold(line, "file not found") ||
			hasASCIIPrefixFold(line, "no such file") ||
			hasASCIIPrefixFold(line, "permission denied") ||
			hasASCIIPrefixFold(line, "is a directory") ||
			hasASCIIPrefixFold(line, "cannot read") ||
			hasASCIIPrefixFold(line, "cannot open") ||
			hasASCIIPrefixFold(line, "failed to read") ||
			hasASCIIPrefixFold(line, "unable to read") ||
			hasASCIIPrefixFold(line, "access denied") {
			return true
		}
		if strings.Contains(line, "ENOENT") ||
			strings.Contains(line, "EACCES") ||
			strings.Contains(line, "EPERM") ||
			strings.Contains(line, "EISDIR") ||
			strings.Contains(line, "ENOTDIR") ||
			strings.Contains(line, "No such file or directory") ||
			strings.Contains(line, "no such file or directory") ||
			strings.Contains(line, "Permission denied") ||
			strings.Contains(line, "permission denied") ||
			strings.Contains(line, "File does not exist") ||
			strings.Contains(line, "file does not exist") ||
			strings.Contains(line, "<tool_use_error>") {
			return true
		}
		if checked >= 3 {
			break
		}
	}
	return false
}

type parsedFileRead struct {
	normPath         string
	lines            []string
	effStart         int
	effEnd           int
	reqStart         int
	reqEnd           int
	hasExplicitRange bool
	isFullFile       bool
	hasNumbered      bool
	trailer          string // optional trailing <system-reminder>/<environment_context> preserved verbatim
}

func parseFileReadContent(text string, target FileReadTarget) (parsedFileRead, bool) {
	normPath := NormalizeFileReadPath(target.Path)
	if normPath == "" {
		return parsedFileRead{}, false
	}
	if len(text) < MinFileReadDeltaBytes || len(text) > maxFileReadScanBytes {
		return parsedFileRead{}, false
	}
	if containsForbiddenBabelMarker(text) {
		return parsedFileRead{}, false
	}
	rawLines := scanCodeTextLines(text)
	if len(rawLines) < MinFileReadDeltaLines || len(rawLines) > MaxFileReadDiffLines {
		return parsedFileRead{}, false
	}

	// Quick prefix error check before numbered-gutter scanning.
	trimmedHead := strings.TrimSpace(text[:min(len(text), 256)])
	if hasASCIIPrefixFold(trimmedHead, "<tool_use_error>") {
		return parsedFileRead{}, false
	}

	// Attempt to recognize a single contiguous line-numbered span (optionally preceded
	// by a matching file path header and/or followed by a recognized XML reminder trailer).
	bodyStart := 0
	if _, ok := parseFileNumberedLine(rawLines[0].raw); !ok {
		if _, hdrNorm, okHdr := extractCodeHeaderFilePath(rawLines[0].raw); okHdr && hdrNorm == normPath {
			nextIdx := 1
			if nextIdx < len(rawLines) && strings.TrimSpace(rawLines[nextIdx].raw) == "" {
				nextIdx++
			}
			if nextIdx < len(rawLines) {
				if _, okNum := parseFileNumberedLine(rawLines[nextIdx].raw); okNum {
					bodyStart = nextIdx
				}
			}
		}
	}

	var bodyLines []string
	gutterStart := 0
	hasNumbered := false
	trailer := ""

	if first, ok := parseFileNumberedLine(rawLines[bodyStart].raw); ok {
		parsed := make([]parsedNumberedLine, 0, len(rawLines)-bodyStart)
		parsed = append(parsed, first)
		j := bodyStart + 1
		for j < len(rawLines) {
			next, okNext := parseFileNumberedLine(rawLines[j].raw)
			if !okNext || next.style != first.style || next.lineNo != parsed[len(parsed)-1].lineNo+1 {
				break
			}
			parsed = append(parsed, next)
			j++
		}
		if len(parsed) >= MinFileReadDeltaLines {
			if j == len(rawLines) {
				hasNumbered = true
				gutterStart = parsed[0].lineNo
				bodyLines = finalizeFileNumberedLines(parsed)
			} else {
				rest := text[rawLines[j].start:]
				if isRecognizedXMLTrailer(rest) {
					hasNumbered = true
					gutterStart = parsed[0].lineNo
					bodyLines = finalizeFileNumberedLines(parsed)
					trailer = strings.TrimLeft(rest, "\r\n")
				}
			}
		}
	}

	if !hasNumbered {
		// Unnumbered file output: reject any Babel marker (including XML backref)
		// or error text.
		if strings.Contains(text, "[Babel ") || strings.Contains(text, "[babel-ref:") {
			return parsedFileRead{}, false
		}
		if looksLikeFileReadError(text, rawLines) {
			return parsedFileRead{}, false
		}
		bodyLines = make([]string, len(rawLines))
		for i, rl := range rawLines {
			bodyLines[i] = rl.raw
		}
	}

	if len(bodyLines) < MinFileReadDeltaLines || len(bodyLines) > MaxFileReadDiffLines {
		return parsedFileRead{}, false
	}

	reqStart, reqEnd := target.StartLine, target.EndLine
	if reqStart < 0 {
		reqStart = 0
	}
	if reqEnd < 0 || (reqStart > 0 && reqEnd > 0 && reqEnd < reqStart) {
		reqStart, reqEnd = 0, 0
	}
	hasExplicitRange := reqStart > 0 && reqEnd >= reqStart

	var effStart, effEnd int
	if gutterStart > 0 {
		effStart = gutterStart
		effEnd = gutterStart + len(bodyLines) - 1
	} else {
		effStart = reqStart
		if effStart <= 0 {
			effStart = 1
		}
		effEnd = effStart + len(bodyLines) - 1
	}

	isFullFile := effStart == 1 && ((reqStart <= 1 && reqEnd == 0) || (reqStart <= 1 && reqEnd > 0 && effEnd < reqEnd))

	return parsedFileRead{
		normPath:         normPath,
		lines:            bodyLines,
		effStart:         effStart,
		effEnd:           effEnd,
		reqStart:         reqStart,
		reqEnd:           reqEnd,
		hasExplicitRange: hasExplicitRange,
		isFullFile:       isFullFile,
		hasNumbered:      hasNumbered,
		trailer:          trailer,
	}, true
}

func isCrossTurnFileRead(a, b FileReadTurn, idxA, idxB int) bool {
	if idxA == idxB {
		return false
	}
	if a.TurnIndex > 0 && b.TurnIndex > 0 {
		return a.TurnIndex != b.TurnIndex
	}
	if a.SlotGroup != 0 || b.SlotGroup != 0 {
		return a.SlotGroup != b.SlotGroup
	}
	return true
}

func formatFileReadAnchorLoc(t FileReadTurn) string {
	switch {
	case t.CallID != "" && t.TurnIndex > 0:
		return fmt.Sprintf("call_id=%s turn=%d", t.CallID, t.TurnIndex)
	case t.TurnIndex > 0:
		return fmt.Sprintf("turn=%d", t.TurnIndex)
	case t.CallID != "":
		return fmt.Sprintf("call_id=%s", t.CallID)
	case t.ToolName != "":
		return fmt.Sprintf("tool=%s", t.ToolName)
	default:
		return "earlier_turn"
	}
}

func fileReadRangesOverlap(a, b parsedFileRead) bool {
	return a.effStart <= b.effEnd && b.effStart <= a.effEnd
}

// isRangeSupersededBy reports whether older's line range is covered/superseded by newer.
// Non-overlapping ranges (e.g. L1-L200 vs L300-L500) ALWAYS return false.
func isRangeSupersededBy(older, newer parsedFileRead) bool {
	if older.normPath != newer.normPath || !fileReadRangesOverlap(older, newer) {
		return false
	}
	if older.isFullFile && newer.isFullFile {
		return true
	}
	if newer.effStart <= older.effStart && older.effEnd <= newer.effEnd {
		return true
	}
	if older.hasExplicitRange && newer.hasExplicitRange &&
		newer.reqStart <= older.reqStart && older.reqEnd <= newer.reqEnd {
		return true
	}
	return false
}

// matchSubRangeRead checks whether victim is an exact contiguous line-for-line
// sub-range of anchor.
func matchSubRangeRead(victim, anchor parsedFileRead) bool {
	if victim.normPath != anchor.normPath {
		return false
	}
	if anchor.effStart > victim.effStart || victim.effEnd > anchor.effEnd {
		return false
	}
	lo := victim.effStart - anchor.effStart
	hi := lo + len(victim.lines)
	if lo < 0 || hi > len(anchor.lines) {
		return false
	}
	// O(1) boundary fast-fail before full line scan.
	if anchor.lines[lo] != victim.lines[0] || anchor.lines[hi-1] != victim.lines[len(victim.lines)-1] {
		return false
	}
	for i := 1; i < len(victim.lines)-1; i++ {
		if anchor.lines[lo+i] != victim.lines[i] {
			return false
		}
	}
	return true
}

// selectAnchorBaseSlice picks the exact contiguous base slice of anchor to diff
// against victim for unified_delta. Returns false if ranges are non-overlapping or
// incompatible (preventing misleading diffs across disjoint file windows).
func selectAnchorBaseSlice(anchor, victim parsedFileRead) (baseLines []string, baseStart, baseEnd int, ok bool) {
	if anchor.normPath != victim.normPath || !fileReadRangesOverlap(anchor, victim) {
		return nil, 0, 0, false
	}
	// Case 1: Same starting line (e.g., full-file re-read or same offset window).
	if anchor.effStart == victim.effStart {
		// If victim is a strict smaller prefix slice (e.g. anchor is L1-200, victim is L1-60),
		// slice anchor to match victim's window so unchanged lines 61-200 aren't marked deleted.
		if !victim.isFullFile && len(victim.lines)*100 < len(anchor.lines)*65 {
			hi := min(len(anchor.lines), len(victim.lines))
			return anchor.lines[:hi], anchor.effStart, anchor.effStart + hi - 1, true
		}
		return anchor.lines, anchor.effStart, anchor.effEnd, true
	}
	// Case 2: Victim starts inside anchor's span and overlaps substantially (>= 65% of victim).
	if victim.effStart > anchor.effStart && victim.effStart <= anchor.effEnd {
		lo := victim.effStart - anchor.effStart
		hi := min(len(anchor.lines), victim.effEnd-anchor.effStart+1)
		if lo < hi {
			overlap := hi - lo
			if overlap*100 >= len(victim.lines)*65 {
				return anchor.lines[lo:hi], anchor.effStart + lo, anchor.effStart + hi - 1, true
			}
		}
	}
	return nil, 0, 0, false
}

// ---- O(N) Anchored (Patience) + Bounded Myers Line Diff Engine ----

type diffOpKind uint8

const (
	diffOpEqual diffOpKind = iota
	diffOpDelete
	diffOpInsert
)

type diffOp struct {
	kind  diffOpKind
	count int
}

type lineDiffSummary struct {
	ops       []diffOp
	unchanged int
	added     int
	removed   int
	aborted   bool // true if similarity pre-check failed early
}

func appendDiffOp(ops []diffOp, kind diffOpKind, count int) []diffOp {
	if count <= 0 {
		return ops
	}
	if n := len(ops); n > 0 && ops[n-1].kind == kind {
		ops[n-1].count += count
		return ops
	}
	return append(ops, diffOp{kind: kind, count: count})
}

func internDiffLines(oldLines, newLines []string) (oldIDs, newIDs []int32, numIDs int32) {
	idMap := make(map[string]int32, len(oldLines)+len(newLines)/4+8)
	oldIDs = make([]int32, len(oldLines))
	for i, s := range oldLines {
		id, ok := idMap[s]
		if !ok {
			id = numIDs
			idMap[s] = id
			numIDs++
		}
		oldIDs[i] = id
	}
	newIDs = make([]int32, len(newLines))
	for i, s := range newLines {
		id, ok := idMap[s]
		if !ok {
			id = numIDs
			idMap[s] = id
			numIDs++
		}
		newIDs[i] = id
	}
	return oldIDs, newIDs, numIDs
}

func multisetLineOverlap(oldIDs, newIDs []int32, numIDs int32) int {
	oldCnt := make([]int32, numIDs)
	for _, id := range oldIDs {
		oldCnt[id]++
	}
	overlap := 0
	for _, id := range newIDs {
		if oldCnt[id] > 0 {
			oldCnt[id]--
			overlap++
		}
	}
	return overlap
}

type uniqueAnchorPair struct {
	aIdx int
	bIdx int
}

// findPatienceAnchors returns a strictly increasing sequence of (aIdx, bIdx) offsets
// relative to a and b for lines appearing exactly once in both slices.
func findPatienceAnchors(a, b []int32, numIDs int32) []uniqueAnchorPair {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	// Track positions in a: 0 = unseen, >0 = 1-based pos, -1 = duplicate.
	aPos := make([]int32, numIDs)
	for i, id := range a {
		if aPos[id] == 0 {
			aPos[id] = int32(i + 1)
		} else {
			aPos[id] = -1
		}
	}
	bPos := make([]int32, numIDs)
	for j, id := range b {
		if aPos[id] <= 0 {
			continue
		}
		if bPos[id] == 0 {
			bPos[id] = int32(j + 1)
		} else {
			bPos[id] = -1
		}
	}

	var candidates []uniqueAnchorPair
	for i, id := range a {
		if aPos[id] > 0 && bPos[id] > 0 {
			candidates = append(candidates, uniqueAnchorPair{
				aIdx: i,
				bIdx: int(bPos[id] - 1),
			})
		}
	}
	if len(candidates) <= 1 {
		return candidates
	}

	// O(K log K) Longest Increasing Subsequence over bIdx.
	k := len(candidates)
	tailIdx := make([]int, 0, k)
	prevIdx := make([]int, k)
	for i := 0; i < k; i++ {
		bVal := candidates[i].bIdx
		pos := sort.Search(len(tailIdx), func(m int) bool {
			return candidates[tailIdx[m]].bIdx >= bVal
		})
		if pos > 0 {
			prevIdx[i] = tailIdx[pos-1]
		} else {
			prevIdx[i] = -1
		}
		if pos == len(tailIdx) {
			tailIdx = append(tailIdx, i)
		} else {
			tailIdx[pos] = i
		}
	}

	lisLen := len(tailIdx)
	res := make([]uniqueAnchorPair, lisLen)
	cur := tailIdx[lisLen-1]
	for p := lisLen - 1; p >= 0; p-- {
		res[p] = candidates[cur]
		cur = prevIdx[cur]
	}
	return res
}

// myersBoundedDiff runs Myers O((n+m)*D) shortest-edit-script diff capped at maxD
// and a shared workBudget. Returns (ops, true) on exact completion, or (nil, false)
// if either cap is exceeded.
func myersBoundedDiff(a, b []int32, maxD int, workBudget *int) ([]diffOp, bool) {
	n, m := len(a), len(b)
	if n == 0 {
		if m == 0 {
			return nil, true
		}
		return []diffOp{{kind: diffOpInsert, count: m}}, true
	}
	if m == 0 {
		return []diffOp{{kind: diffOpDelete, count: n}}, true
	}
	if maxD > n+m {
		maxD = n + m
	}

	// d = 0 snake
	var x int32
	for int(x) < n && int(x) < m && a[x] == b[x] {
		x++
	}
	*workBudget -= int(x) + 1
	if int(x) >= n && int(x) >= m {
		return []diffOp{{kind: diffOpEqual, count: n}}, true
	}

	trace := make([][]int32, 1, min(maxD+1, 32))
	trace[0] = []int32{x}

	finalD := -1
	for d := 1; d <= maxD; d++ {
		if *workBudget <= 0 {
			return nil, false
		}
		prev := trace[d-1]
		cur := make([]int32, 2*d+1)
		*workBudget -= d + 1
		for k := -d; k <= d; k += 2 {
			var cx int32
			if k == -d || (k != d && prev[(k-1)+(d-1)] < prev[(k+1)+(d-1)]) {
				cx = prev[(k+1)+(d-1)] // down (insert)
			} else {
				cx = prev[(k-1)+(d-1)] + 1 // right (delete)
			}
			cy := cx - int32(k)
			snakeStart := cx
			for int(cx) < n && int(cy) < m && a[cx] == b[cy] {
				cx++
				cy++
			}
			*workBudget -= int(cx - snakeStart)
			cur[k+d] = cx
			if int(cx) >= n && int(cy) >= m {
				finalD = d
				break
			}
		}
		trace = append(trace, cur)
		if finalD >= 0 {
			break
		}
	}
	if finalD < 0 {
		return nil, false
	}

	// Backtrack from (n, m) to (0, 0) in reverse, then reverse.
	rev := make([]diffOp, 0, finalD*2+2)
	bx, by := int32(n), int32(m)
	for step := finalD; step > 0; step-- {
		prev := trace[step-1]
		k := int(bx - by)
		var prevK int
		if k == -step || (k != step && prev[(k-1)+(step-1)] < prev[(k+1)+(step-1)]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := prev[prevK+(step-1)]
		prevY := prevX - int32(prevK)

		eqCount := 0
		for bx > prevX && by > prevY {
			bx--
			by--
			eqCount++
		}
		if eqCount > 0 {
			rev = appendDiffOp(rev, diffOpEqual, eqCount)
		}
		if bx > prevX {
			bx--
			rev = appendDiffOp(rev, diffOpDelete, 1)
		} else {
			by--
			rev = appendDiffOp(rev, diffOpInsert, 1)
		}
	}
	if bx > 0 && by > 0 {
		rev = appendDiffOp(rev, diffOpEqual, int(bx))
	}

	// Reverse ops in place.
	for l, r := 0, len(rev)-1; l < r; l, r = l+1, r-1 {
		rev[l], rev[r] = rev[r], rev[l]
	}
	return rev, true
}

func diffGapBounded(a, b []int32, ops []diffOp, workBudget *int) []diffOp {
	// Trim common prefix and suffix inside the gap first.
	aLo, aHi := 0, len(a)
	bLo, bHi := 0, len(b)
	for aLo < aHi && bLo < bHi && a[aLo] == b[bLo] {
		aLo++
		bLo++
	}
	prefixLen := aLo
	for aHi > aLo && bHi > bLo && a[aHi-1] == b[bHi-1] {
		aHi--
		bHi--
	}
	suffixLen := len(a) - aHi

	if prefixLen > 0 {
		ops = appendDiffOp(ops, diffOpEqual, prefixLen)
	}
	ga := a[aLo:aHi]
	gb := b[bLo:bHi]
	switch {
	case len(ga) == 0 && len(gb) == 0:
		// exact match
	case len(ga) == 0:
		ops = appendDiffOp(ops, diffOpInsert, len(gb))
	case len(gb) == 0:
		ops = appendDiffOp(ops, diffOpDelete, len(ga))
	default:
		if subOps, ok := myersBoundedDiff(ga, gb, fileReadMyersMaxD, workBudget); ok {
			for _, op := range subOps {
				ops = appendDiffOp(ops, op.kind, op.count)
			}
		} else {
			// Bounded fallback: lossless delete+insert guarantees <1ms worst case.
			ops = appendDiffOp(ops, diffOpDelete, len(ga))
			ops = appendDiffOp(ops, diffOpInsert, len(gb))
		}
	}
	if suffixLen > 0 {
		ops = appendDiffOp(ops, diffOpEqual, suffixLen)
	}
	return ops
}

func computeLineDiff(oldLines, newLines []string, requireHighSimilarity bool) lineDiffSummary {
	n, m := len(oldLines), len(newLines)
	if n == m {
		allEq := true
		for i := 0; i < n; i++ {
			if oldLines[i] != newLines[i] {
				allEq = false
				break
			}
		}
		if allEq {
			return lineDiffSummary{
				ops:       []diffOp{{kind: diffOpEqual, count: n}},
				unchanged: n,
			}
		}
	}

	// Fast O(N) outer common prefix & suffix trimming before allocating maps.
	aLo, aHi := 0, n
	bLo, bHi := 0, m
	for aLo < aHi && bLo < bHi && oldLines[aLo] == newLines[bLo] {
		aLo++
		bLo++
	}
	for aHi > aLo && bHi > bLo && oldLines[aHi-1] == newLines[bHi-1] {
		aHi--
		bHi--
	}
	prefixLen := aLo
	suffixLen := n - aHi

	midOld := oldLines[aLo:aHi]
	midNew := newLines[bLo:bHi]

	// Pure single-point insertion or deletion (most common edit pattern!) — O(N) zero-map fast path!
	if len(midOld) == 0 || len(midNew) == 0 {
		ops := make([]diffOp, 0, 3)
		if prefixLen > 0 {
			ops = appendDiffOp(ops, diffOpEqual, prefixLen)
		}
		if len(midOld) > 0 {
			ops = appendDiffOp(ops, diffOpDelete, len(midOld))
		}
		if len(midNew) > 0 {
			ops = appendDiffOp(ops, diffOpInsert, len(midNew))
		}
		if suffixLen > 0 {
			ops = appendDiffOp(ops, diffOpEqual, suffixLen)
		}
		return lineDiffSummary{
			ops:       ops,
			unchanged: prefixLen + suffixLen,
			added:     len(midNew),
			removed:   len(midOld),
		}
	}

	oldIDs, newIDs, numIDs := internDiffLines(midOld, midNew)
	overlap := multisetLineOverlap(oldIDs, newIDs, numIDs)
	maxLines := max(n, m)
	if requireHighSimilarity && (prefixLen+suffixLen+overlap)*100 < maxLines*MinFileReadMatchPct {
		return lineDiffSummary{aborted: true}
	}

	ops := make([]diffOp, 0, 16)
	if prefixLen > 0 {
		ops = appendDiffOp(ops, diffOpEqual, prefixLen)
	}

	workBudget := fileReadMaxDiffWorkBudget
	anchors := findPatienceAnchors(oldIDs, newIDs, numIDs)
	curA, curB := 0, 0
	for _, anc := range anchors {
		ops = diffGapBounded(oldIDs[curA:anc.aIdx], newIDs[curB:anc.bIdx], ops, &workBudget)
		ops = appendDiffOp(ops, diffOpEqual, 1)
		curA = anc.aIdx + 1
		curB = anc.bIdx + 1
	}
	ops = diffGapBounded(oldIDs[curA:], newIDs[curB:], ops, &workBudget)

	if suffixLen > 0 {
		ops = appendDiffOp(ops, diffOpEqual, suffixLen)
	}

	unchanged, added, removed := 0, 0, 0
	for _, op := range ops {
		switch op.kind {
		case diffOpEqual:
			unchanged += op.count
		case diffOpInsert:
			added += op.count
		case diffOpDelete:
			removed += op.count
		}
	}
	return lineDiffSummary{
		ops:       ops,
		unchanged: unchanged,
		added:     added,
		removed:   removed,
	}
}

type flatDiffLine struct {
	kind   diffOpKind
	oldIdx int
	newIdx int
}

// formatUnifiedDiffHunks renders standard unified diff hunks (`@@ -oldStart,oldCount +newStart,newCount @@`)
// using actual 1-based starting line numbers oldStart and newStart.
func formatUnifiedDiffHunks(oldLines, newLines []string, oldStart, newStart int, ops []diffOp, contextLines int) string {
	// Expand compact ops into positioned lines only for changed spans; fast check first.
	hasChange := false
	totalLines := 0
	for _, op := range ops {
		totalLines += op.count
		if op.kind != diffOpEqual {
			hasChange = true
		}
	}
	if !hasChange {
		return ""
	}

	flat := make([]flatDiffLine, 0, totalLines)
	oi, ni := 0, 0
	for _, op := range ops {
		switch op.kind {
		case diffOpEqual:
			for k := 0; k < op.count; k++ {
				flat = append(flat, flatDiffLine{kind: diffOpEqual, oldIdx: oi, newIdx: ni})
				oi++
				ni++
			}
		case diffOpDelete:
			for k := 0; k < op.count; k++ {
				flat = append(flat, flatDiffLine{kind: diffOpDelete, oldIdx: oi, newIdx: ni})
				oi++
			}
		case diffOpInsert:
			for k := 0; k < op.count; k++ {
				flat = append(flat, flatDiffLine{kind: diffOpInsert, oldIdx: oi, newIdx: ni})
				ni++
			}
		}
	}

	type hunkRange struct {
		start int
		end   int // exclusive index in flat
	}
	var hunks []hunkRange
	i := 0
	for i < len(flat) {
		if flat[i].kind == diffOpEqual {
			i++
			continue
		}
		hStart := i - contextLines
		if hStart < 0 {
			hStart = 0
		}
		j := i
		for j < len(flat) {
			if flat[j].kind != diffOpEqual {
				j++
				continue
			}
			// Measure run of consecutive Equal lines.
			eqStart := j
			for j < len(flat) && flat[j].kind == diffOpEqual {
				j++
			}
			if j == len(flat) || j-eqStart > contextLines*2 {
				end := eqStart + contextLines
				if end > len(flat) {
					end = len(flat)
				}
				hunks = append(hunks, hunkRange{start: hStart, end: end})
				i = end
				goto nextHunk
			}
		}
		hunks = append(hunks, hunkRange{start: hStart, end: len(flat)})
		i = len(flat)
	nextHunk:
	}

	var b strings.Builder
	for hi, h := range hunks {
		if hi > 0 {
			b.WriteByte('\n')
		}
		first := flat[h.start]
		oldCount, newCount := 0, 0
		for p := h.start; p < h.end; p++ {
			switch flat[p].kind {
			case diffOpEqual:
				oldCount++
				newCount++
			case diffOpDelete:
				oldCount++
			case diffOpInsert:
				newCount++
			}
		}
		hOldStart := oldStart + first.oldIdx
		if oldCount == 0 && hOldStart > 0 {
			hOldStart--
		}
		hNewStart := newStart + first.newIdx
		if newCount == 0 && hNewStart > 0 {
			hNewStart--
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@", hOldStart, oldCount, hNewStart, newCount)
		for p := h.start; p < h.end; p++ {
			b.WriteByte('\n')
			switch flat[p].kind {
			case diffOpEqual:
				b.WriteByte(' ')
				b.WriteString(oldLines[flat[p].oldIdx])
			case diffOpDelete:
				b.WriteByte('-')
				b.WriteString(oldLines[flat[p].oldIdx])
			case diffOpInsert:
				b.WriteByte('+')
				b.WriteString(newLines[flat[p].newIdx])
			}
		}
	}
	return b.String()
}

func formatSubrangeRefText(victim parsedFileRead, anchorTurn FileReadTurn) string {
	sum := hashNormalizedCodeLines(victim.lines)
	sumHex := hex.EncodeToString(sum[:4])
	loc := formatFileReadAnchorLoc(anchorTurn)
	ref := fmt.Sprintf("[Babel 跨轮文件引用：%s:%d-%d（%d 行，sha256:%s）与较早 %s 原文完全一致，无需重读]",
		victim.normPath, victim.effStart, victim.effEnd, len(victim.lines), sumHex, loc)
	if victim.trailer != "" {
		return ref + "\n" + victim.trailer
	}
	return ref
}

func formatUnifiedDeltaText(victim parsedFileRead, anchorTurn FileReadTurn, baseStart, baseEnd, added, removed int, hunks string) string {
	loc := formatFileReadAnchorLoc(anchorTurn)
	hdr := fmt.Sprintf("[Babel 跨轮文件增量：%s（基于较早 %s L%d-%d，现 L%d-%d，+%d/-%d 行，未变更行与原文完全一致）]",
		victim.normPath, loc, baseStart, baseEnd, victim.effStart, victim.effEnd, added, removed)
	if victim.trailer != "" {
		return hdr + "\n" + hunks + "\n" + victim.trailer
	}
	return hdr + "\n" + hunks
}

func formatSupersededReadStub(older, newer parsedFileRead, newerTurn FileReadTurn, added, removed int) string {
	loc := formatFileReadAnchorLoc(newerTurn)
	return fmt.Sprintf("[Babel 过期文件读取已折叠：%s:%d-%d（%d 行）已被较新 %s 读取（L%d-%d，差异 +%d/-%d 行）覆盖]",
		older.normPath, older.effStart, older.effEnd, len(older.lines), loc, newer.effStart, newer.effEnd, added, removed)
}

func passesFileReadSavingsGate(origLen, compLen int) bool {
	saved := origLen - compLen
	if saved < MinFileReadSavingsBytes {
		return false
	}
	return saved*100 >= origLen*MinFileReadSavingsPct
}

// tryBuildSubrangeOrUnifiedDelta attempts to compress victim against an earlier
// guaranteed-verbatim anchor via lossless subrange_ref or unified_delta.
func tryBuildSubrangeOrUnifiedDelta(
	victimIdx int,
	victimTurn FileReadTurn,
	victim parsedFileRead,
	anchorIdx int,
	anchorTurn FileReadTurn,
	anchor parsedFileRead,
) (FileReadDeltaFold, bool) {
	if !isCrossTurnFileRead(victimTurn, anchorTurn, victimIdx, anchorIdx) {
		return FileReadDeltaFold{}, false
	}
	// (a) Exact contiguous sub-range reference (1-line lossless).
	if matchSubRangeRead(victim, anchor) {
		rewritten := formatSubrangeRefText(victim, anchorTurn)
		if passesFileReadSavingsGate(len(victimTurn.Text), len(rewritten)) {
			return FileReadDeltaFold{
				TurnIdx:       victimIdx,
				AnchorTurnIdx: anchorIdx,
				Kind:          FileReadDeltaKindSubrange,
				FilePath:      victim.normPath,
				StartLine:     victim.effStart,
				EndLine:       victim.effEnd,
				AnchorStart:   anchor.effStart,
				AnchorEnd:     anchor.effEnd,
				Unchanged:     len(victim.lines),
				SavedBytes:    len(victimTurn.Text) - len(rewritten),
				Rewritten:     rewritten,
			}, true
		}
		return FileReadDeltaFold{}, false
	}

	// (b) Lossless unified delta against compatible range.
	baseLines, baseStart, baseEnd, ok := selectAnchorBaseSlice(anchor, victim)
	if !ok {
		return FileReadDeltaFold{}, false
	}
	diff := computeLineDiff(baseLines, victim.lines, true)
	if diff.aborted {
		return FileReadDeltaFold{}, false
	}
	if diff.added == 0 && diff.removed == 0 {
		// Identical to base slice (e.g. shifted range or unnumbered exact match).
		rewritten := formatSubrangeRefText(victim, anchorTurn)
		if passesFileReadSavingsGate(len(victimTurn.Text), len(rewritten)) {
			return FileReadDeltaFold{
				TurnIdx:       victimIdx,
				AnchorTurnIdx: anchorIdx,
				Kind:          FileReadDeltaKindSubrange,
				FilePath:      victim.normPath,
				StartLine:     victim.effStart,
				EndLine:       victim.effEnd,
				AnchorStart:   baseStart,
				AnchorEnd:     baseEnd,
				Unchanged:     diff.unchanged,
				SavedBytes:    len(victimTurn.Text) - len(rewritten),
				Rewritten:     rewritten,
			}, true
		}
		return FileReadDeltaFold{}, false
	}

	maxLines := max(len(baseLines), len(victim.lines))
	if maxLines <= 0 {
		return FileReadDeltaFold{}, false
	}
	// Match >= 60% AND changed <= 35%.
	if diff.unchanged*100 < maxLines*MinFileReadMatchPct {
		return FileReadDeltaFold{}, false
	}
	if (maxLines-diff.unchanged)*100 > maxLines*MaxFileReadChangedPct {
		return FileReadDeltaFold{}, false
	}
	if (diff.added+diff.removed)*100 > (len(baseLines)+len(victim.lines))*MaxFileReadChangedPct {
		return FileReadDeltaFold{}, false
	}

	hunks := formatUnifiedDiffHunks(baseLines, victim.lines, baseStart, victim.effStart, diff.ops, fileReadUnifiedContext)
	if hunks == "" {
		return FileReadDeltaFold{}, false
	}
	rewritten := formatUnifiedDeltaText(victim, anchorTurn, baseStart, baseEnd, diff.added, diff.removed, hunks)
	if !passesFileReadSavingsGate(len(victimTurn.Text), len(rewritten)) {
		return FileReadDeltaFold{}, false
	}
	return FileReadDeltaFold{
		TurnIdx:       victimIdx,
		AnchorTurnIdx: anchorIdx,
		Kind:          FileReadDeltaKindUnified,
		FilePath:      victim.normPath,
		StartLine:     victim.effStart,
		EndLine:       victim.effEnd,
		AnchorStart:   baseStart,
		AnchorEnd:     baseEnd,
		AddedLines:    diff.added,
		RemovedLines:  diff.removed,
		Unchanged:     diff.unchanged,
		SavedBytes:    len(victimTurn.Text) - len(rewritten),
		Rewritten:     rewritten,
	}, true
}

// hasMinUnnumberedOverlap verifies that at least minPct percent of victim's lines
// (ignoring blank lines when non-blank lines exist) appear in anchor.
func hasMinUnnumberedOverlap(victimLines, anchorLines []string, minPct int) bool {
	vFiltered := make([]string, 0, len(victimLines))
	for _, l := range victimLines {
		if strings.TrimSpace(l) != "" {
			vFiltered = append(vFiltered, l)
		}
	}
	aFiltered := make([]string, 0, len(anchorLines))
	for _, l := range anchorLines {
		if strings.TrimSpace(l) != "" {
			aFiltered = append(aFiltered, l)
		}
	}
	if len(vFiltered) == 0 {
		vFiltered = victimLines
		aFiltered = anchorLines
	}
	if len(vFiltered) == 0 || len(aFiltered) == 0 {
		return false
	}
	oldIDs, newIDs, numIDs := internDiffLines(vFiltered, aFiltered)
	overlap := multisetLineOverlap(oldIDs, newIDs, numIDs)
	return overlap*100 >= len(vFiltered)*minPct
}

// tryBuildSupersededFold folds an older read whose path & line range are superseded
// by a newer read into a compact 1-line stub including +added/-removed summary.
func tryBuildSupersededFold(
	olderIdx int,
	olderTurn FileReadTurn,
	older parsedFileRead,
	newerIdx int,
	newerTurn FileReadTurn,
	newer parsedFileRead,
) (FileReadDeltaFold, bool) {
	if !isCrossTurnFileRead(olderTurn, newerTurn, olderIdx, newerIdx) {
		return FileReadDeltaFold{}, false
	}
	if !isRangeSupersededBy(older, newer) {
		return FileReadDeltaFold{}, false
	}
	// Defense-in-depth: when BOTH reads defaulted to isFullFile=true without line-number
	// gutters or explicit range bounds, require at least modest line overlap (>= 15% of
	// victim lines) so completely disjoint unnumbered outputs can never collapse each other.
	if older.isFullFile && newer.isFullFile &&
		!older.hasNumbered && !newer.hasNumbered &&
		!older.hasExplicitRange && !newer.hasExplicitRange &&
		!hasMinUnnumberedOverlap(older.lines, newer.lines, 15) {
		return FileReadDeltaFold{}, false
	}
	// Compare older against the corresponding slice of newer when older is a strict
	// sub-range of newer so +added/-removed reflects changes within older's window.
	cmpNewLines := newer.lines
	if !older.isFullFile && newer.effStart <= older.effStart && older.effEnd <= newer.effEnd &&
		(older.effStart > newer.effStart || older.effEnd < newer.effEnd) {
		lo := older.effStart - newer.effStart
		hi := min(len(newer.lines), older.effEnd-newer.effStart+1)
		if lo >= 0 && lo < hi {
			cmpNewLines = newer.lines[lo:hi]
		}
	}
	diff := computeLineDiff(older.lines, cmpNewLines, false)
	stub := formatSupersededReadStub(older, newer, newerTurn, diff.added, diff.removed)
	if !passesFileReadSavingsGate(len(olderTurn.Text), len(stub)) {
		return FileReadDeltaFold{}, false
	}
	return FileReadDeltaFold{
		TurnIdx:       olderIdx,
		AnchorTurnIdx: newerIdx,
		Kind:          FileReadDeltaKindSuperseded,
		FilePath:      older.normPath,
		StartLine:     older.effStart,
		EndLine:       older.effEnd,
		AnchorStart:   newer.effStart,
		AnchorEnd:     newer.effEnd,
		AddedLines:    diff.added,
		RemovedLines:  diff.removed,
		Unchanged:     diff.unchanged,
		SavedBytes:    len(olderTurn.Text) - len(stub),
		Rewritten:     stub,
	}, true
}

// findExistingFileDeltaProtectedTurns protects any turn referenced by pre-existing
// echoed Babel file-read delta/ref/superseded markers so chained references never dangle.
func findExistingFileDeltaProtectedTurns(turns []FileReadTurn) map[int]bool {
	var refTurns map[int]bool
	var refCalls map[string]bool
	markers := [...]string{"[Babel 跨轮文件引用：", "[Babel 跨轮文件增量：", "[Babel 过期文件读取已折叠："}
	for _, turn := range turns {
		matched := false
		for _, m := range markers {
			if strings.Contains(turn.Text, m) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		s := turn.Text
		for {
			idx := strings.Index(s, "[Babel ")
			if idx < 0 {
				break
			}
			s = s[idx+len("[Babel "):]
			end := strings.IndexByte(s, ']')
			if end < 0 {
				break
			}
			body := s[:end]
			if ti := strings.Index(body, "turn="); ti >= 0 {
				rest := body[ti+len("turn="):]
				k := 0
				for k < len(rest) && rest[k] >= '0' && rest[k] <= '9' {
					k++
				}
				if k > 0 {
					if n, err := strconv.Atoi(rest[:k]); err == nil && n > 0 {
						if refTurns == nil {
							refTurns = make(map[int]bool)
						}
						refTurns[n] = true
					}
				}
			}
			if ci := strings.Index(body, "call_id="); ci >= 0 {
				rest := body[ci+len("call_id="):]
				k := 0
				for k < len(rest) && rest[k] != ' ' && rest[k] != ']' && rest[k] != ',' && rest[k] < 0x80 {
					k++
				}
				if k > 0 {
					if refCalls == nil {
						refCalls = make(map[string]bool)
					}
					refCalls[rest[:k]] = true
				}
			}
			s = s[end+1:]
		}
	}
	if len(refTurns) == 0 && len(refCalls) == 0 {
		return nil
	}
	protected := make(map[int]bool, len(refTurns)+len(refCalls))
	for i, turn := range turns {
		if (turn.TurnIndex > 0 && refTurns[turn.TurnIndex]) || (turn.CallID != "" && refCalls[turn.CallID]) {
			protected[i] = true
		}
	}
	return protected
}

// FileReadEpochDeltaResolver resolves cross-turn file-read deltas, sub-range
// references, and same-epoch superseded reads strictly epoch-by-epoch in ascending
// order (1, 2, ...) so earlier committed epochs and prompt-cache prefixes are 100%
// immutable across turns.
type FileReadEpochDeltaResolver struct {
	turns                  []FileReadTurn
	parsed                 []parsedFileRead
	valid                  []bool
	confirmedAnchorsByPath map[string][]int
	committedByEpoch       map[int][]int
	epochNums              []int
	probeMutation          func(string) EpochTurnMutation
	lockedVerbatim         map[int]bool
	existingRefProtected   map[int]bool

	// Per-epoch pending promotion bookkeeping resolved on CommitEpoch.
	pendingVerbatim  map[int]map[int]bool // ep -> turnIdx guaranteed verbatim if not rewritten
	pendingTentative map[int]map[int]bool // ep -> turnIdx verbatim only if locked as an adopted anchor
	pendingAnchors   map[int]map[int]int  // ep -> victimIdx -> anchorIdx
}

// NewFileReadEpochDeltaResolver constructs a FileReadEpochDeltaResolver using the
// default ProbeEpochTurnMutation probe.
func NewFileReadEpochDeltaResolver(turns []FileReadTurn) *FileReadEpochDeltaResolver {
	return NewFileReadEpochDeltaResolverWithMutationProbe(turns, nil)
}

// NewFileReadEpochDeltaResolverWithMutationProbe constructs a FileReadEpochDeltaResolver
// using a custom mutation probe (matching the caller's exact token encoding and memo
// cache) to ensure cross-epoch anchors are guaranteed byte-for-byte verbatim.
func NewFileReadEpochDeltaResolverWithMutationProbe(turns []FileReadTurn, probe func(string) EpochTurnMutation) *FileReadEpochDeltaResolver {
	if probe == nil {
		probe = func(text string) EpochTurnMutation {
			return ProbeEpochTurnMutation(text, nil)
		}
	}
	r := &FileReadEpochDeltaResolver{
		turns:                  turns,
		parsed:                 make([]parsedFileRead, len(turns)),
		valid:                  make([]bool, len(turns)),
		confirmedAnchorsByPath: make(map[string][]int),
		committedByEpoch:       make(map[int][]int),
		probeMutation:          probe,
		lockedVerbatim:         make(map[int]bool),
		pendingVerbatim:        make(map[int]map[int]bool),
		pendingTentative:       make(map[int]map[int]bool),
		pendingAnchors:         make(map[int]map[int]int),
	}
	if len(turns) < 2 {
		return r
	}

	pathCounts := make(map[string]int)
	for i, turn := range turns {
		if turn.Skip {
			continue
		}
		if p, ok := parseFileReadContent(turn.Text, turn.Target); ok {
			r.parsed[i] = p
			r.valid[i] = true
			pathCounts[p.normPath]++
		}
	}
	hasRepeatPath := false
	for _, c := range pathCounts {
		if c >= 2 {
			hasRepeatPath = true
			break
		}
	}
	if !hasRepeatPath {
		return r
	}

	r.existingRefProtected = findExistingFileDeltaProtectedTurns(turns)

	firstCommittedIdx := len(turns)
	for i, turn := range turns {
		if turn.Skip || turn.Epoch <= 0 || !turn.Mutable {
			continue
		}
		if i < firstCommittedIdx {
			firstCommittedIdx = i
		}
		if _, exists := r.committedByEpoch[turn.Epoch]; !exists {
			r.epochNums = append(r.epochNums, turn.Epoch)
		}
		r.committedByEpoch[turn.Epoch] = append(r.committedByEpoch[turn.Epoch], i)
	}
	if len(r.epochNums) == 0 {
		return r
	}
	sort.Ints(r.epochNums)

	// Seed confirmed anchors from earlier frozen prefix turns (e.g. cache_control).
	for i := 0; i < firstCommittedIdx; i++ {
		if turns[i].Skip || !turns[i].ImmutableAnchorOnly || !r.valid[i] {
			continue
		}
		np := r.parsed[i].normPath
		r.confirmedAnchorsByPath[np] = append(r.confirmedAnchorsByPath[np], i)
	}
	return r
}

// Epochs returns the sorted ascending list of committed epoch numbers.
func (r *FileReadEpochDeltaResolver) Epochs() []int {
	if r == nil {
		return nil
	}
	return r.epochNums
}

// MarkLockedVerbatim records that turnIdx was already locked byte-for-byte verbatim
// by an earlier pass (e.g. code-block dedup setting skipLocalCompress=true, distillMode="").
func (r *FileReadEpochDeltaResolver) MarkLockedVerbatim(turnIdx int) {
	if r == nil || turnIdx < 0 || turnIdx >= len(r.turns) {
		return
	}
	r.lockedVerbatim[turnIdx] = true
}

// UpdateTurnText updates a turn's text in place (e.g. when code-block dedup only
// deduplicated a trailing XML <system-reminder> tag without touching the file body).
func (r *FileReadEpochDeltaResolver) UpdateTurnText(turnIdx int, text string) {
	if r == nil || turnIdx < 0 || turnIdx >= len(r.turns) {
		return
	}
	r.turns[turnIdx].Text = text
	if p, ok := parseFileReadContent(text, r.turns[turnIdx].Target); ok {
		r.parsed[turnIdx] = p
		r.valid[turnIdx] = true
	} else {
		r.parsed[turnIdx] = parsedFileRead{}
		r.valid[turnIdx] = false
	}
}

// ResolveEpoch resolves file-read deltas, sub-range references, and same-epoch
// superseded reads for committed epoch ep, seeing ONLY earlier immutable prefix
// turns and confirmed anchors from epochs < ep plus turns within ep itself.
func (r *FileReadEpochDeltaResolver) ResolveEpoch(ep int, skip, protectedAnchor []bool) FileReadDeltaResult {
	res := FileReadDeltaResult{
		Rewritten:    make(map[int]string),
		UsedAsAnchor: make(map[int]bool),
		FoldByTurn:   make(map[int]FileReadDeltaFold),
	}
	if r == nil {
		return res
	}
	indices := r.committedByEpoch[ep]
	if len(indices) == 0 {
		return res
	}

	isSkipped := func(idx int) bool {
		return r.turns[idx].Skip || (idx < len(skip) && skip[idx]) || !r.valid[idx]
	}
	isProtected := func(idx int) bool {
		return r.turns[idx].ProtectedAnchor || (idx < len(protectedAnchor) && protectedAnchor[idx]) || r.existingRefProtected[idx]
	}

	foldedInEp := make(map[int]bool)
	usedAnchorInEp := make(map[int]bool)
	epochLocalAnchorsByPath := make(map[string][]int)

	recordFold := func(f FileReadDeltaFold) {
		res.Rewritten[f.TurnIdx] = f.Rewritten
		res.UsedAsAnchor[f.AnchorTurnIdx] = true
		res.Folds = append(res.Folds, f)
		res.FoldByTurn[f.TurnIdx] = f
		foldedInEp[f.TurnIdx] = true
		usedAnchorInEp[f.AnchorTurnIdx] = true
		// Only lossless delta/subrange folds lock their same-epoch anchor verbatim
		// and may promote a tentative anchor into confirmed cross-epoch anchors.
		// Superseded-read stubs allow their historical anchor to distill normally.
		if f.Kind != FileReadDeltaKindSuperseded {
			if r.pendingAnchors[ep] == nil {
				r.pendingAnchors[ep] = make(map[int]int)
			}
			r.pendingAnchors[ep][f.TurnIdx] = f.AnchorTurnIdx
		}
	}

	// Pass 1 (newest -> oldest within epoch ep):
	//  (a)/(b) Against earlier confirmed verbatim anchors (< ep or frozen prefix):
	//          emit lossless subrange_ref or unified_delta.
	//  (c) Within the same epoch ep: fold older reads superseded by a newer read in ep.
	for p := len(indices) - 1; p >= 0; p-- {
		tIdx := indices[p]
		if isSkipped(tIdx) {
			continue
		}
		turn := r.turns[tIdx]
		pr := r.parsed[tIdx]
		canFold := turn.Mutable && !isProtected(tIdx)

		if canFold {
			// Prefer the most recent earlier confirmed-verbatim anchor with compatible range.
			if earlier := r.confirmedAnchorsByPath[pr.normPath]; len(earlier) > 0 {
				var bestFold FileReadDeltaFold
				hasBest := false
				for ai := len(earlier) - 1; ai >= 0; ai-- {
					aIdx := earlier[ai]
					if f, ok := tryBuildSubrangeOrUnifiedDelta(tIdx, turn, pr, aIdx, r.turns[aIdx], r.parsed[aIdx]); ok {
						// Prefer lossless subrange_ref immediately; otherwise keep best savings.
						if f.Kind == FileReadDeltaKindSubrange {
							bestFold = f
							hasBest = true
							break
						}
						if !hasBest || f.SavedBytes > bestFold.SavedBytes {
							bestFold = f
							hasBest = true
						}
					}
				}
				if hasBest {
					recordFold(bestFold)
					continue
				}
			}

			// Check same-epoch newer reads for superseded_read folding (newest first).
			if localNewer := epochLocalAnchorsByPath[pr.normPath]; len(localNewer) > 0 {
				folded := false
				for _, aIdx := range localNewer {
					if f, ok := tryBuildSupersededFold(tIdx, turn, pr, aIdx, r.turns[aIdx], r.parsed[aIdx]); ok {
						recordFold(f)
						folded = true
						break
					}
				}
				if folded {
					continue
				}
			}
		}

		// Unfolded turn in epoch ep: becomes available as a same-epoch anchor for older turns in ep.
		epochLocalAnchorsByPath[pr.normPath] = append(epochLocalAnchorsByPath[pr.normPath], tIdx)
	}

	// Pass 2 (oldest -> newest within epoch ep):
	// Handle same-epoch smaller sub-range or edited sub-range reads that follow an earlier
	// wider read in the SAME epoch (e.g. Read L1-120 then Read L10-45 in epoch ep).
	sameEpochEarlierByPath := make(map[string][]int)
	for _, tIdx := range indices {
		if isSkipped(tIdx) || foldedInEp[tIdx] {
			continue
		}
		turn := r.turns[tIdx]
		pr := r.parsed[tIdx]
		canFold := turn.Mutable && !isProtected(tIdx) && !usedAnchorInEp[tIdx]
		if canFold {
			if earlier := sameEpochEarlierByPath[pr.normPath]; len(earlier) > 0 {
				var bestFold FileReadDeltaFold
				hasBest := false
				for ai := len(earlier) - 1; ai >= 0; ai-- {
					aIdx := earlier[ai]
					if f, ok := tryBuildSubrangeOrUnifiedDelta(tIdx, turn, pr, aIdx, r.turns[aIdx], r.parsed[aIdx]); ok {
						// Never lock a distillable same-epoch anchor verbatim unless the delta
						// fold itself saves more than distilling the anchor would.
						if !r.lockedVerbatim[aIdx] && r.probeMutation(r.turns[aIdx].Text).WillDistill && f.SavedBytes <= len(r.turns[aIdx].Text)*65/100 {
							continue
						}
						if f.Kind == FileReadDeltaKindSubrange {
							bestFold = f
							hasBest = true
							break
						}
						if !hasBest || f.SavedBytes > bestFold.SavedBytes {
							bestFold = f
							hasBest = true
						}
					}
				}
				if hasBest {
					recordFold(bestFold)
					continue
				}
			}
		}
		sameEpochEarlierByPath[pr.normPath] = append(sameEpochEarlierByPath[pr.normPath], tIdx)
	}

	// Classify unfolded valid turns in epoch ep for CommitEpoch promotion to epochs > ep.
	for _, tIdx := range indices {
		if isSkipped(tIdx) || foldedInEp[tIdx] {
			continue
		}
		if r.lockedVerbatim[tIdx] {
			if r.pendingVerbatim[ep] == nil {
				r.pendingVerbatim[ep] = make(map[int]bool)
			}
			r.pendingVerbatim[ep][tIdx] = true
			continue
		}
		mut := r.probeMutation(r.turns[tIdx].Text)
		if !mut.WillDistill && !mut.WillLocalCompact {
			if r.pendingVerbatim[ep] == nil {
				r.pendingVerbatim[ep] = make(map[int]bool)
			}
			r.pendingVerbatim[ep][tIdx] = true
		} else {
			if r.pendingTentative[ep] == nil {
				r.pendingTentative[ep] = make(map[int]bool)
			}
			r.pendingTentative[ep][tIdx] = true
		}
	}

	sort.Slice(res.Folds, func(i, j int) bool {
		return res.Folds[i].TurnIdx < res.Folds[j].TurnIdx
	})
	return res
}

// CommitEpoch promotes guaranteed-verbatim turns from epoch ep into the confirmed
// cross-epoch anchor index for subsequent epochs (> ep):
//   - turns that neither distill nor locally compact (and were not rewritten), plus
//   - pending distillable/compactable turns that were locked verbatim because an
//     adopted fold in epoch ep referenced them as its anchor.
func (r *FileReadEpochDeltaResolver) CommitEpoch(ep int, adoptedRewritten map[int]bool) {
	if r == nil {
		return
	}
	verbatim := r.pendingVerbatim[ep]
	tentative := r.pendingTentative[ep]
	anchorsByVictim := r.pendingAnchors[ep]
	delete(r.pendingVerbatim, ep)
	delete(r.pendingTentative, ep)
	delete(r.pendingAnchors, ep)

	if len(verbatim) == 0 && len(tentative) == 0 {
		return
	}
	promoted := make(map[int]bool, len(verbatim))
	for tIdx := range verbatim {
		if !adoptedRewritten[tIdx] {
			promoted[tIdx] = true
		}
	}
	for victimIdx, anchorIdx := range anchorsByVictim {
		if !adoptedRewritten[victimIdx] {
			continue
		}
		if tentative[anchorIdx] && !adoptedRewritten[anchorIdx] {
			promoted[anchorIdx] = true
		}
	}
	if len(promoted) == 0 {
		return
	}
	keys := make([]int, 0, len(promoted))
	for tIdx := range promoted {
		keys = append(keys, tIdx)
	}
	sort.Ints(keys)
	for _, tIdx := range keys {
		if !r.valid[tIdx] {
			continue
		}
		np := r.parsed[tIdx].normPath
		r.confirmedAnchorsByPath[np] = append(r.confirmedAnchorsByPath[np], tIdx)
	}
}

// RevokeCodeBlockEpochAnchors removes any code-block or XML anchors pointing to
// turns in revokedTurns from a CodeBlockEpochDeduper so later epochs never emit
// dangling code-block references to a turn subsequently folded by file-read delta.
func RevokeCodeBlockEpochAnchors(d *CodeBlockEpochDeduper, revokedTurns map[int]bool) {
	if d == nil || len(revokedTurns) == 0 {
		return
	}
	for h, refs := range d.anchorsByHash {
		kept := refs[:0]
		for _, ref := range refs {
			if !revokedTurns[ref.turnIdx] {
				kept = append(kept, ref)
			}
		}
		if len(kept) == 0 {
			delete(d.anchorsByHash, h)
		} else {
			d.anchorsByHash[h] = kept
		}
	}
	if len(d.numberedAnchors) > 0 {
		kept := d.numberedAnchors[:0]
		for _, ref := range d.numberedAnchors {
			if !revokedTurns[ref.turnIdx] {
				kept = append(kept, ref)
			}
		}
		d.numberedAnchors = kept
	}
	for h, refs := range d.xmlAnchorsByHash {
		kept := refs[:0]
		for _, ref := range refs {
			if !revokedTurns[ref.turnIdx] {
				kept = append(kept, ref)
			}
		}
		if len(kept) == 0 {
			delete(d.xmlAnchorsByHash, h)
		} else {
			d.xmlAnchorsByHash[h] = kept
		}
	}
}

// ResolveFileReadDeltas runs cross-turn file-read delta & superseded-read
// compression in either prompt-cache-safe epoch mode (epochMode=true) or
// newest-first aggressive mode (epochMode=false).
func ResolveFileReadDeltas(turns []FileReadTurn, epochMode bool) FileReadDeltaResult {
	res := FileReadDeltaResult{
		Rewritten:    make(map[int]string),
		UsedAsAnchor: make(map[int]bool),
		FoldByTurn:   make(map[int]FileReadDeltaFold),
	}
	if len(turns) < 2 {
		return res
	}
	if epochMode {
		r := NewFileReadEpochDeltaResolver(turns)
		for _, ep := range r.Epochs() {
			epRes := r.ResolveEpoch(ep, nil, nil)
			adopted := make(map[int]bool, len(epRes.Rewritten))
			for tIdx, rw := range epRes.Rewritten {
				res.Rewritten[tIdx] = rw
				adopted[tIdx] = true
			}
			for aIdx := range epRes.UsedAsAnchor {
				res.UsedAsAnchor[aIdx] = true
			}
			for _, f := range epRes.Folds {
				res.Folds = append(res.Folds, f)
				res.FoldByTurn[f.TurnIdx] = f
			}
			r.CommitEpoch(ep, adopted)
		}
		return res
	}

	// Non-epoch / Aggressive mode:
	parsed := make([]parsedFileRead, len(turns))
	valid := make([]bool, len(turns))
	pathCounts := make(map[string]int)
	for i, turn := range turns {
		if turn.Skip {
			continue
		}
		if p, ok := parseFileReadContent(turn.Text, turn.Target); ok {
			parsed[i] = p
			valid[i] = true
			pathCounts[p.normPath]++
		}
	}
	hasRepeatPath := false
	for _, c := range pathCounts {
		if c >= 2 {
			hasRepeatPath = true
			break
		}
	}
	if !hasRepeatPath {
		return res
	}

	existingRefProtected := findExistingFileDeltaProtectedTurns(turns)

	// Pass 1 (newest -> oldest across ALL turns, including protected keep_recent anchors):
	// keep newest read verbatim and fold older mutable reads superseded by it.
	newerByPath := make(map[string][]int)
	for tIdx := len(turns) - 1; tIdx >= 0; tIdx-- {
		if turns[tIdx].Skip || !valid[tIdx] {
			continue
		}
		turn := turns[tIdx]
		pr := parsed[tIdx]
		canFold := turn.Mutable && !turn.ProtectedAnchor && !existingRefProtected[tIdx]
		if canFold {
			if newer := newerByPath[pr.normPath]; len(newer) > 0 {
				folded := false
				for _, aIdx := range newer {
					if f, ok := tryBuildSupersededFold(tIdx, turn, pr, aIdx, turns[aIdx], parsed[aIdx]); ok {
						res.Rewritten[tIdx] = f.Rewritten
						res.UsedAsAnchor[aIdx] = true
						res.Folds = append(res.Folds, f)
						res.FoldByTurn[tIdx] = f
						folded = true
						break
					}
				}
				if folded {
					continue
				}
			}
		}
		newerByPath[pr.normPath] = append(newerByPath[pr.normPath], tIdx)
	}

	// Pass 2 (oldest -> newest): if an earlier cache_control prefix turn (ImmutableAnchorOnly)
	// stays verbatim, allow remaining unfolded & unanchored mutable turns to fold losslessly
	// backward against it via subrange_ref or unified_delta without mutating the cached prefix.
	prefixByPath := make(map[string][]int)
	for tIdx := 0; tIdx < len(turns); tIdx++ {
		if turns[tIdx].Skip || !valid[tIdx] {
			continue
		}
		turn := turns[tIdx]
		pr := parsed[tIdx]
		if turn.ImmutableAnchorOnly {
			prefixByPath[pr.normPath] = append(prefixByPath[pr.normPath], tIdx)
			continue
		}
		if !turn.Mutable || turn.ProtectedAnchor || existingRefProtected[tIdx] || res.UsedAsAnchor[tIdx] || res.Rewritten[tIdx] != "" {
			continue
		}
		if earlier := prefixByPath[pr.normPath]; len(earlier) > 0 {
			var bestFold FileReadDeltaFold
			hasBest := false
			for ai := len(earlier) - 1; ai >= 0; ai-- {
				aIdx := earlier[ai]
				if f, ok := tryBuildSubrangeOrUnifiedDelta(tIdx, turn, pr, aIdx, turns[aIdx], parsed[aIdx]); ok {
					if f.Kind == FileReadDeltaKindSubrange {
						bestFold = f
						hasBest = true
						break
					}
					if !hasBest || f.SavedBytes > bestFold.SavedBytes {
						bestFold = f
						hasBest = true
					}
				}
			}
			if hasBest {
				res.Rewritten[tIdx] = bestFold.Rewritten
				res.UsedAsAnchor[bestFold.AnchorTurnIdx] = true
				res.Folds = append(res.Folds, bestFold)
				res.FoldByTurn[tIdx] = bestFold
			}
		}
	}

	sort.Slice(res.Folds, func(i, j int) bool {
		return res.Folds[i].TurnIdx < res.Folds[j].TurnIdx
	})
	return res
}
