package compression

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
	"unsafe"
)

const (
	// MinCodeBlockDedupLines is the minimum number of lines a code block must contain
	// before it is eligible for cross-turn fingerprint deduplication (Rule 3).
	MinCodeBlockDedupLines = 8
	// MinCodeBlockDedupBytes is the minimum byte size a code block must contain
	// before it is eligible for cross-turn fingerprint deduplication (Rule 3).
	MinCodeBlockDedupBytes = 160
	// MinContextXMLDedupRunes is the minimum rune length for exact cross-turn
	// deduplication of <system-reminder> and <environment_context> XML blocks.
	MinContextXMLDedupRunes = 200

	maxExtractedCodeBlocksPerOutput = 128
	maxExtractedContextXMLPerOutput = 64
	maxCodeBlockScanBytes           = 2 * 1024 * 1024
	contextXMLBackrefPrefix         = "[Babel deduplicated identical "
)

// CodeBlockKind classifies how a code span was delimited in a tool output.
type CodeBlockKind string

const (
	CodeBlockKindNumbered CodeBlockKind = "numbered"
	CodeBlockKindFenced   CodeBlockKind = "fenced"
)

// ExtractedCodeBlock represents a deterministic code/file span extracted from a tool output.
type ExtractedCodeBlock struct {
	Kind             CodeBlockKind
	FilePath         string   // normalized path if known (forward slashes, no leading ./), else ""
	DisplayPath      string   // display path for back-reference labels
	Lang             string   // optional fenced language tag (e.g. "go", "ts")
	StartLine        int      // 1-based start line number for numbered blocks, 0 if unnumbered
	EndLine          int      // 1-based end line number for numbered blocks, 0 if unnumbered
	LineCount        int      // number of code lines inside the block
	StartOffset      int      // inclusive byte offset in original text to replace
	EndOffset        int      // exclusive byte offset in original text to replace
	NormalizedBody   string   // \r\n->\n normalized code lines joined by \n
	Lines            []string // normalized code lines
	Hash             [32]byte // exact SHA-256 of NormalizedBody
	gutterStyle      gutterStyle
	strippedSepSpace bool
}

// CodeBlockTurn describes a single tool-result message/item participating in
// cross-turn code-block deduplication.
type CodeBlockTurn struct {
	Text                string // original tool output text
	TurnIndex           int    // 1-based logical tool turn index
	SlotGroup           int    // distinct tool output slot group
	CallID              string // optional tool_call_id / tool_use_id
	ToolName            string // optional tool name (e.g. "codegraph_explore", "Read")
	Mutable             bool   // true iff outside cache_control prefix and outside keep_recent
	ImmutableAnchorOnly bool   // true iff locked in an immutable prefix (e.g. cache_control) before mutable turns
	Epoch               int    // 0 if uncommitted / non-epoch; >=1 for committed epoch buckets
	Skip                bool   // true if already whole-string folded
	ProtectedAnchor     bool   // true if already referenced as a whole-string anchor (must remain verbatim)
}

// CodeBlockFold records a single code-block back-reference replacement.
type CodeBlockFold struct {
	TurnIdx       int
	AnchorTurnIdx int
	FilePath      string
	StartLine     int
	EndLine       int
	LineCount     int
	HashHex       string
	Pointer       string
	SavedBytes    int
}

// CodeBlockDedupResult captures rewritten tool outputs and verbatim anchor bookkeeping.
type CodeBlockDedupResult struct {
	Rewritten    map[int]string
	UsedAsAnchor map[int]bool
	Folds        []CodeBlockFold
}

type codeTextLine struct {
	start int    // inclusive byte offset in original text
	end   int    // exclusive byte offset in original text (excluding trailing \r and \n)
	raw   string // text[start:end]
}

const (
	maxPooledCodeTextLines     = 4096
	maxPooledParsedNumberLines = 2048
)

type codeBlockHasher struct {
	h   hash.Hash
	buf []byte
}

var (
	codeBlockHasherPool = sync.Pool{
		New: func() any {
			return &codeBlockHasher{
				h:   sha256.New(),
				buf: make([]byte, 0, 4096),
			}
		},
	}
	codeTextLinePool       sync.Pool
	parsedNumberedLinePool sync.Pool
)

func sha256CodeStringSum(s string) [32]byte {
	if len(s) == 0 {
		return sha256.Sum256(nil)
	}
	return sha256.Sum256(unsafe.Slice(unsafe.StringData(s), len(s)))
}

const (
	codeBlockMemoMaxEntries       = 256
	codeBlockMemoMaxTextBytes     = 256 * 1024
	codeBlockMemoMaxRetainedBytes = 16 * 1024 * 1024
)

type codeBlockMemoKey struct {
	length int
	sum    [32]byte
}

type codeBlockMemoNode struct {
	key           codeBlockMemoKey
	blocks        []ExtractedCodeBlock // immutable, capacity-clipped slices
	retainedBytes int
	prev, next    *codeBlockMemoNode
}

// codeBlockExtractLRUCache is a small bounded thread-safe LRU memo around
// ExtractCodeBlocks for multi-turn coding-agent conversations, turning repeated
// O(T^2) historical turn re-parsing into O(T) steady-state hash lookups.
type codeBlockExtractLRUCache struct {
	mu            sync.Mutex
	maxEntries    int
	maxRetained   int
	retainedBytes int
	entries       map[codeBlockMemoKey]*codeBlockMemoNode
	head, tail    *codeBlockMemoNode
}

var defaultCodeBlockExtractMemo = newCodeBlockExtractLRUCache(codeBlockMemoMaxEntries, codeBlockMemoMaxRetainedBytes)

func newCodeBlockExtractLRUCache(maxEntries, maxRetained int) *codeBlockExtractLRUCache {
	return &codeBlockExtractLRUCache{
		maxEntries:  maxEntries,
		maxRetained: maxRetained,
		entries:     make(map[codeBlockMemoKey]*codeBlockMemoNode, maxEntries),
	}
}

func (c *codeBlockExtractLRUCache) moveToFrontLocked(n *codeBlockMemoNode) {
	if c.head == n {
		return
	}
	c.unlinkLocked(n)
	c.pushFrontLocked(n)
}

func (c *codeBlockExtractLRUCache) pushFrontLocked(n *codeBlockMemoNode) {
	n.prev = nil
	n.next = c.head
	if c.head != nil {
		c.head.prev = n
	} else {
		c.tail = n
	}
	c.head = n
}

func (c *codeBlockExtractLRUCache) unlinkLocked(n *codeBlockMemoNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		c.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		c.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (c *codeBlockExtractLRUCache) evictTailLocked() {
	n := c.tail
	if n == nil {
		return
	}
	c.unlinkLocked(n)
	delete(c.entries, n.key)
	c.retainedBytes -= n.retainedBytes
}

func clipExtractedCodeBlocks(blocks []ExtractedCodeBlock) []ExtractedCodeBlock {
	if len(blocks) == 0 {
		return nil
	}
	clipped := blocks[:len(blocks):len(blocks)]
	for i := range clipped {
		if len(clipped[i].Lines) > 0 {
			clipped[i].Lines = clipped[i].Lines[:len(clipped[i].Lines):len(clipped[i].Lines)]
		}
	}
	return clipped
}

func cloneExtractedCodeBlocks(src []ExtractedCodeBlock) []ExtractedCodeBlock {
	if len(src) == 0 {
		return nil
	}
	out := make([]ExtractedCodeBlock, len(src))
	copy(out, src)
	for i := range out {
		if len(src[i].Lines) > 0 {
			linesCopy := make([]string, len(src[i].Lines))
			copy(linesCopy, src[i].Lines)
			out[i].Lines = linesCopy
		}
	}
	return out
}

// getOrExtractReadOnly returns an immutable, capacity-clipped slice of code blocks
// extracted from text. Callers inside this package treat the returned slice and its
// Lines as strictly read-only.
func (c *codeBlockExtractLRUCache) getOrExtractReadOnly(text string) []ExtractedCodeBlock {
	if len(text) < MinCodeBlockDedupBytes || len(text) > maxCodeBlockScanBytes {
		return nil
	}
	if len(text) > codeBlockMemoMaxTextBytes {
		return ExtractCodeBlocks(text)
	}
	key := codeBlockMemoKey{
		length: len(text),
		sum:    sha256CodeStringSum(text),
	}

	c.mu.Lock()
	if node, ok := c.entries[key]; ok {
		c.moveToFrontLocked(node)
		blks := node.blocks
		c.mu.Unlock()
		return blks
	}
	c.mu.Unlock()

	blks := clipExtractedCodeBlocks(ExtractCodeBlocks(text))
	retained := 0
	if len(blks) > 0 {
		// Lines slice into text; account for text plus any freshly allocated NormalizedBody strings.
		retained = len(text)
		for i := range blks {
			retained += len(blks[i].NormalizedBody)
		}
	}

	c.mu.Lock()
	if existing, ok := c.entries[key]; ok {
		c.moveToFrontLocked(existing)
		out := existing.blocks
		c.mu.Unlock()
		return out
	}
	if retained <= c.maxRetained {
		for len(c.entries) >= c.maxEntries || (retained > 0 && c.retainedBytes+retained > c.maxRetained && len(c.entries) > 0) {
			c.evictTailLocked()
		}
		node := &codeBlockMemoNode{
			key:           key,
			blocks:        blks,
			retainedBytes: retained,
		}
		c.entries[key] = node
		c.pushFrontLocked(node)
		c.retainedBytes += retained
	}
	c.mu.Unlock()
	return blks
}

// hashNormalizedCodeLines streams lines separated by '\n' directly into a pooled
// sha256.Hash using a fixed 4KB scratch buffer, eliminating []byte(strings.Join(...)) copies.
func hashNormalizedCodeLines(lines []string) [32]byte {
	ch := codeBlockHasherPool.Get().(*codeBlockHasher)
	ch.h.Reset()
	buf := ch.buf[:0]
	for i, line := range lines {
		if i > 0 {
			if len(buf) == cap(buf) {
				_, _ = ch.h.Write(buf)
				buf = buf[:0]
			}
			buf = append(buf, '\n')
		}
		if len(buf)+len(line) > cap(buf) && len(buf) > 0 {
			_, _ = ch.h.Write(buf)
			buf = buf[:0]
		}
		if len(line) > cap(buf) {
			for off := 0; off < len(line); {
				n := copy(buf[:cap(buf)], line[off:])
				_, _ = ch.h.Write(buf[:n])
				off += n
			}
		} else {
			buf = append(buf, line...)
		}
	}
	if len(buf) > 0 {
		_, _ = ch.h.Write(buf)
	}
	var sum [32]byte
	ch.h.Sum(sum[:0])
	ch.buf = buf[:0]
	codeBlockHasherPool.Put(ch)
	return sum
}

func scanCodeTextLinesInto(text string, dst []codeTextLine) []codeTextLine {
	if len(text) == 0 {
		return dst[:0]
	}
	est := strings.Count(text, "\n") + 1
	var lines []codeTextLine
	if cap(dst) >= est {
		lines = dst[:0]
	} else {
		lines = make([]codeTextLine, 0, est)
	}
	pos := 0
	for pos <= len(text) {
		relNL := strings.IndexByte(text[pos:], '\n')
		lineEnd := len(text)
		if relNL >= 0 {
			lineEnd = pos + relNL
		}
		rawEnd := lineEnd
		if rawEnd > pos && text[rawEnd-1] == '\r' {
			rawEnd--
		}
		lines = append(lines, codeTextLine{
			start: pos,
			end:   rawEnd,
			raw:   text[pos:rawEnd],
		})
		if relNL < 0 {
			break
		}
		pos = lineEnd + 1
		if pos == len(text) {
			break
		}
	}
	return lines
}

func scanCodeTextLines(text string) []codeTextLine {
	return scanCodeTextLinesInto(text, nil)
}

type gutterStyle uint8

const (
	gutterNone gutterStyle = iota
	gutterArrow
	gutterTab
	gutterPipe
	gutterColon
)

type parsedNumberedLine struct {
	lineNo      int
	style       gutterStyle
	rawAfterSep string
}

func parseNumberedCodeLine(line string) (parsedNumberedLine, bool) {
	n := len(line)
	if n < 2 {
		return parsedNumberedLine{}, false
	}
	i := 0
	for i < n && i < 16 && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	digitStart := i
	for i < n && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	digitLen := i - digitStart
	if digitLen == 0 || digitLen > 7 || i >= n {
		return parsedNumberedLine{}, false
	}
	// Reject leading-zero IDs (e.g. "01\t...", "001: ...") so numeric ID tables are not
	// stripped as source line numbers.
	if digitLen > 1 && line[digitStart] == '0' {
		return parsedNumberedLine{}, false
	}
	lineNo, err := strconv.Atoi(line[digitStart:i])
	if err != nil || lineNo <= 0 {
		return parsedNumberedLine{}, false
	}
	// Arrow format (Claude Code Read: "    10→code").
	if i+3 <= n && line[i] == 0xe2 && line[i+1] == 0x86 && line[i+2] == 0x92 {
		return parsedNumberedLine{
			lineNo:      lineNo,
			style:       gutterArrow,
			rawAfterSep: line[i+3:],
		}, true
	}
	// Tab format (cat -n / codegraph: "10\tcode").
	if line[i] == '\t' {
		return parsedNumberedLine{
			lineNo:      lineNo,
			style:       gutterTab,
			rawAfterSep: line[i+1:],
		}, true
	}
	// Colon format ("10: code" or "10:").
	if line[i] == ':' {
		return parsedNumberedLine{
			lineNo:      lineNo,
			style:       gutterColon,
			rawAfterSep: line[i+1:],
		}, true
	}
	// Pipe format ("10| code" or "10 | code").
	j := i
	for j < n && j-i <= 4 && line[j] == ' ' {
		j++
	}
	if j < n && line[j] == '|' {
		return parsedNumberedLine{
			lineNo:      lineNo,
			style:       gutterPipe,
			rawAfterSep: line[j+1:],
		}, true
	}
	return parsedNumberedLine{}, false
}

func finalizeNumberedCodeLines(parsed []parsedNumberedLine) ([]string, bool) {
	if len(parsed) == 0 {
		return nil, false
	}
	stripSingleSpace := false
	style := parsed[0].style
	if style == gutterColon || style == gutterPipe {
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
		stripSingleSpace = hasNonEmpty && allHaveSpace
	}
	out := make([]string, len(parsed))
	for i, p := range parsed {
		s := p.rawAfterSep
		if stripSingleSpace && len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
		out[i] = s
	}
	return out, stripSingleSpace
}

func isDataFenceLang(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "tsv", "csv", "psv", "table", "json", "yaml", "yml", "toml", "xml", "sql", "ini":
		return true
	default:
		return false
	}
}

func parseCodeFenceOpen(line string) (fenceChar byte, fenceLen int, info string, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, "", false
	}
	ch := line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	runLen := i - start
	if runLen < 3 {
		return 0, 0, "", false
	}
	rest := strings.TrimSpace(line[i:])
	if ch == '`' && strings.IndexByte(rest, '`') >= 0 {
		return 0, 0, "", false
	}
	return ch, runLen, rest, true
}

func isCodeFenceClose(line string, fenceChar byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	start := i
	for i < len(line) && line[i] == fenceChar {
		i++
	}
	if i-start < minLen {
		return false
	}
	for i < len(line) {
		if line[i] != ' ' && line[i] != '\t' {
			return false
		}
		i++
	}
	return true
}

func isWellKnownCodeFilename(base string) bool {
	switch base {
	case "Makefile", "GNUmakefile", "Dockerfile", "Containerfile", "Justfile", "Procfile",
		"Gemfile", "Rakefile", "Vagrantfile", "BUILD", "WORKSPACE", "CMakeLists.txt":
		return true
	default:
		return false
	}
}

func stripTrailingLineRange(token string) string {
	s := strings.TrimSpace(token)
	// Strip parenthesized or bracketed suffix attached to token: foo.go(10-90) or foo.go[10-90].
	for _, pair := range [][2]byte{{'(', ')'}, {'[', ']'}} {
		if len(s) > 3 && s[len(s)-1] == pair[1] {
			if open := strings.LastIndexByte(s, pair[0]); open > 0 {
				inner := strings.TrimSpace(s[open+1 : len(s)-1])
				if looksLikeLineRangeExpr(inner) {
					s = strings.TrimSpace(s[:open])
				}
			}
		}
	}
	// Strip trailing :10-90 / :L10-L90 / :10 (preserving Windows drive letter C:\...).
	if colon := strings.LastIndexByte(s, ':'); colon > 1 {
		suffix := strings.TrimSpace(s[colon+1:])
		if looksLikeLineRangeExpr(suffix) {
			s = s[:colon]
		}
	}
	return strings.TrimRight(s, ",;")
}

func trimLeadingLFold(s string) string {
	if len(s) > 0 && (s[0] == 'l' || s[0] == 'L') {
		return s[1:]
	}
	return s
}

func looksLikeLineRangeExpr(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if hasASCIIPrefixFold(s, "lines ") {
		s = s[len("lines "):]
	}
	if hasASCIIPrefixFold(s, "line ") {
		s = s[len("line "):]
	}
	s = trimLeadingLFold(s)
	if s == "" {
		return false
	}
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		left := trimLeadingLFold(strings.TrimSpace(s[:dash]))
		right := trimLeadingLFold(strings.TrimSpace(s[dash+1:]))
		return isAllASCIIDigits(left) && isAllASCIIDigits(right)
	}
	return isAllASCIIDigits(s)
}

func looksLikeCodeFilePath(cand string) bool {
	if len(cand) == 0 || len(cand) > 256 {
		return false
	}
	if strings.Contains(cand, "://") || strings.Contains(cand, "[babel-ref:") {
		return false
	}
	if cand[0] == '[' || cand[0] == '-' || cand[0] == '(' {
		return false
	}
	hasAlphaNum := false
	for i := 0; i < len(cand); i++ {
		c := cand[i]
		if c <= 0x20 || c == 0x7f || c == '"' || c == '\'' || c == '`' || c == '<' || c == '>' || c == '|' || c == '*' || c == '?' {
			return false
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			hasAlphaNum = true
		}
	}
	if !hasAlphaNum {
		return false
	}
	slashIdx := strings.LastIndexAny(cand, `/\`)
	base := cand
	if slashIdx >= 0 {
		base = cand[slashIdx+1:]
		if base == "" {
			return false
		}
	}
	if isWellKnownCodeFilename(base) {
		return true
	}
	if dot := strings.LastIndexByte(base, '.'); dot > 0 && dot < len(base)-1 {
		ext := base[dot+1:]
		if len(ext) >= 1 && len(ext) <= 12 {
			extOK := true
			hasExtAlpha := false
			for i := 0; i < len(ext); i++ {
				c := ext[i]
				if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
					hasExtAlpha = true
				} else if !((c >= '0' && c <= '9') || c == '+' || c == '#') {
					extOK = false
					break
				}
			}
			if extOK && hasExtAlpha {
				return true
			}
		}
	}
	// Accept slash-separated paths with a clean segment basename (e.g. scripts/deploy, /usr/bin/env),
	// rejecting purely numeric dates ("2026/12/17") and prose pairs ("Read/Write", "GET/POST").
	if slashIdx > 0 && len(base) >= 2 {
		hasBaseAlpha := false
		for i := 0; i < len(base); i++ {
			c := base[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				hasBaseAlpha = true
				break
			}
		}
		if !hasBaseAlpha {
			return false
		}
		hasExplicitPrefix := strings.HasPrefix(cand, "./") || strings.HasPrefix(cand, "../") ||
			strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "~/") ||
			strings.HasPrefix(cand, `.\`) || strings.HasPrefix(cand, `..\`)
		slashCount := strings.Count(cand, "/") + strings.Count(cand, `\`)
		if hasExplicitPrefix || slashCount >= 2 {
			return true
		}
		for i := 0; i < len(cand); i++ {
			if cand[i] >= 'A' && cand[i] <= 'Z' {
				return false
			}
		}
		return true
	}
	return false
}

func normalizeCodeFilePath(raw string) (displayPath, normPath string, ok bool) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", "", false
	}
	if len(cleaned) >= 4 && strings.HasPrefix(cleaned, "**") && strings.HasSuffix(cleaned, "**") {
		cleaned = strings.TrimSpace(cleaned[2 : len(cleaned)-2])
	}
	if len(cleaned) >= 2 && ((cleaned[0] == '`' && cleaned[len(cleaned)-1] == '`') ||
		(cleaned[0] == '"' && cleaned[len(cleaned)-1] == '"') ||
		(cleaned[0] == '\'' && cleaned[len(cleaned)-1] == '\'')) {
		cleaned = cleaned[1 : len(cleaned)-1]
	}
	cleaned = stripTrailingLineRange(cleaned)
	if !looksLikeCodeFilePath(cleaned) {
		return "", "", false
	}
	norm := strings.ReplaceAll(cleaned, `\`, "/")
	for strings.HasPrefix(norm, "./") {
		norm = strings.TrimPrefix(norm, "./")
	}
	display := cleaned
	for strings.HasPrefix(display, "./") || strings.HasPrefix(display, `.\`) {
		display = display[2:]
	}
	return display, norm, true
}

func hasASCIIPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func extractFirstPathCandidate(rest string) string {
	s := strings.TrimSpace(rest)
	if s == "" {
		return ""
	}
	// Strip optional leading File:/Path: label inside headings like "## File: foo.go".
	if hasASCIIPrefixFold(s, "file:") {
		s = strings.TrimSpace(s[len("file:"):])
	} else if hasASCIIPrefixFold(s, "path:") {
		s = strings.TrimSpace(s[len("path:"):])
	}
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "**") {
		if end := strings.Index(s[2:], "**"); end > 0 {
			return s[:end+4]
		}
	}
	if s[0] == '`' || s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return s[:end+2]
		}
	}
	if sp := strings.IndexAny(s, " \t"); sp >= 0 {
		return s[:sp]
	}
	return s
}

func stripUnicodeBanner(trimmed string) (string, bool) {
	if len(trimmed) == 0 || trimmed[0] < utf8.RuneSelf {
		return "", false
	}
	for _, bar := range [...]string{"──", "══", "━━"} {
		if strings.HasPrefix(trimmed, bar) && strings.HasSuffix(trimmed, bar) && len(trimmed) > len(bar)*2 {
			ch, _ := utf8.DecodeRuneInString(bar)
			inner := strings.TrimFunc(trimmed, func(r rune) bool { return r == ch })
			inner = strings.TrimSpace(inner)
			if inner != "" {
				return inner, true
			}
		}
	}
	return "", false
}

func extractStandaloneCodeHeaderPath(trimmed string) (displayPath, normPath string, ok bool) {
	s := trimmed
	if len(s) >= 4 && strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**") {
		s = strings.TrimSpace(s[2 : len(s)-2])
	}
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return "", "", false
	}
	// Allow optional trailing "(lines 10-45)" / "(10-45)" / "[L10-L45]" separated by whitespace.
	hasExplicitRange := false
	if sp := strings.IndexAny(s, " \t"); sp >= 0 {
		left := s[:sp]
		right := strings.TrimSpace(s[sp+1:])
		if len(right) >= 3 && ((right[0] == '(' && right[len(right)-1] == ')') || (right[0] == '[' && right[len(right)-1] == ']')) {
			if looksLikeLineRangeExpr(right[1 : len(right)-1]) {
				s = left
				hasExplicitRange = true
			} else {
				return "", "", false
			}
		} else {
			return "", "", false
		}
	}
	stripped := stripTrailingLineRange(s)
	if stripped != s {
		hasExplicitRange = true
	}
	// Standalone lines require an explicit path separator, explicit line range, or well-known filename
	// so ordinary single-token prose like "foo.bar" is never misread as a file header.
	if !hasExplicitRange && !strings.ContainsAny(stripped, `/\`) && !isWellKnownCodeFilename(stripped) {
		return "", "", false
	}
	return normalizeCodeFilePath(s)
}

func extractCodeHeaderFilePath(line string) (displayPath, normPath string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || len(trimmed) > 320 {
		return "", "", false
	}
	// 1. Markdown heading: "## path/to/file.go" or "### path/to/file.go:10-90".
	if trimmed[0] == '#' {
		i := 0
		for i < len(trimmed) && i < 6 && trimmed[i] == '#' {
			i++
		}
		if i > 0 && i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
			rest := strings.TrimSpace(trimmed[i:])
			return normalizeCodeFilePath(extractFirstPathCandidate(rest))
		}
	}
	// 2. Banner delimiters: "=== path/to/file.go ===", "--- path/to/file.go ---",
	//    "── path/to/file.go ──", "══ path/to/file.go ══", "━━ path/to/file.go ━━".
	if trimmed[0] == '=' && strings.HasPrefix(trimmed, "===") && strings.HasSuffix(trimmed, "===") {
		if inner := strings.TrimSpace(strings.Trim(trimmed, "=")); inner != "" {
			return normalizeCodeFilePath(extractFirstPathCandidate(inner))
		}
	} else if trimmed[0] == '-' && strings.HasPrefix(trimmed, "---") && strings.HasSuffix(trimmed, "---") {
		if inner := strings.TrimSpace(strings.Trim(trimmed, "-")); inner != "" {
			return normalizeCodeFilePath(extractFirstPathCandidate(inner))
		}
	}
	if inner, isUniBanner := stripUnicodeBanner(trimmed); isUniBanner {
		return normalizeCodeFilePath(extractFirstPathCandidate(inner))
	}
	// 3. Key-value header: "File: path/to/file.go", "Path: ...", "// file: ...".
	check := trimmed
	if strings.HasPrefix(check, "//") {
		check = strings.TrimSpace(check[2:])
	}
	if hasASCIIPrefixFold(check, "file:") {
		return normalizeCodeFilePath(extractFirstPathCandidate(check[len("file:"):]))
	}
	if hasASCIIPrefixFold(check, "path:") {
		return normalizeCodeFilePath(extractFirstPathCandidate(check[len("path:"):]))
	}
	// 4. Standalone path / path:start-end header line (e.g. codegraph_explore / rg --heading).
	return extractStandaloneCodeHeaderPath(trimmed)
}

func parseFenceInfoMeta(info string) (lang, displayPath, normPath string) {
	trimmed := strings.TrimSpace(info)
	if trimmed == "" {
		return "", "", ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", "", ""
	}
	first := fields[0]
	// Handle "go:path/to/file.go" or "ts:src/app.ts".
	if colon := strings.IndexByte(first, ':'); colon > 0 && colon < len(first)-1 {
		prefix := first[:colon]
		suffix := first[colon+1:]
		if d, n, ok := normalizeCodeFilePath(suffix); ok {
			return strings.ToLower(prefix), d, n
		}
	}
	if d, n, ok := normalizeCodeFilePath(first); ok {
		return "", d, n
	}
	lang = strings.ToLower(first)
	for _, f := range fields[1:] {
		val := f
		if eq := strings.IndexByte(f, '='); eq > 0 && eq < len(f)-1 {
			key := strings.ToLower(f[:eq])
			if key == "title" || key == "file" || key == "path" {
				val = f[eq+1:]
			}
		}
		if d, n, ok := normalizeCodeFilePath(val); ok {
			return lang, d, n
		}
	}
	return lang, "", ""
}

func validateDedupBlockLines(lines []string, spanBytes int) (int, bool) {
	if len(lines) < MinCodeBlockDedupLines || spanBytes < MinCodeBlockDedupBytes {
		return 0, false
	}
	normBytes := len(lines) - 1
	for _, l := range lines {
		normBytes += len(l)
		if strings.IndexByte(l, '[') >= 0 && (strings.Contains(l, "[babel-ref:") || strings.Contains(l, "[Babel ")) {
			return 0, false
		}
	}
	if normBytes < MinCodeBlockDedupBytes {
		return 0, false
	}
	return normBytes, true
}

func joinLinesWithExactCap(lines []string, totalBytes int) string {
	var b strings.Builder
	b.Grow(totalBytes)
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
	return b.String()
}

// ExtractCodeBlocks deterministically extracts qualifying code/file blocks from a
// tool output without external dependencies or AST overhead.
//
// Supported formats:
//   - codegraph_explore / codegraph_node file sections ("## path/to/file.go",
//     "=== path/to/file.go ===", "File: path/to/file.go") with numbered lines or fences;
//   - Claude Code / Codex / Gemini Read line-numbered blocks ("<n>→<code>", "<n>\t<code>",
//     "<n>| <code>", "<n>: <code>") with or without a file path header;
//   - Generic fenced code blocks (```lang ... ``` or ~~~lang ... ~~~).
func ExtractCodeBlocks(text string) []ExtractedCodeBlock {
	if len(text) < MinCodeBlockDedupBytes || len(text) > maxCodeBlockScanBytes {
		return nil
	}
	var pooledLinesPtr *[]codeTextLine
	var linesBuf []codeTextLine
	if v := codeTextLinePool.Get(); v != nil {
		pooledLinesPtr = v.(*[]codeTextLine)
		linesBuf = *pooledLinesPtr
	}
	lines := scanCodeTextLinesInto(text, linesBuf)
	defer func() {
		clear(lines)
		if cap(lines) <= maxPooledCodeTextLines {
			if pooledLinesPtr == nil {
				pooledLinesPtr = new([]codeTextLine)
			}
			*pooledLinesPtr = lines[:0]
			codeTextLinePool.Put(pooledLinesPtr)
		}
	}()
	if len(lines) < MinCodeBlockDedupLines {
		return nil
	}

	var pooledParsedPtr *[]parsedNumberedLine
	var parsedScratch []parsedNumberedLine
	if v := parsedNumberedLinePool.Get(); v != nil {
		pooledParsedPtr = v.(*[]parsedNumberedLine)
		parsedScratch = (*pooledParsedPtr)[:0]
	}
	defer func() {
		clear(parsedScratch)
		if cap(parsedScratch) > 0 && cap(parsedScratch) <= maxPooledParsedNumberLines {
			if pooledParsedPtr == nil {
				pooledParsedPtr = new([]parsedNumberedLine)
			}
			*pooledParsedPtr = parsedScratch[:0]
			parsedNumberedLinePool.Put(pooledParsedPtr)
		}
	}()

	var blocks []ExtractedCodeBlock
	pendingDisplay := ""
	pendingNorm := ""
	pendingHeaderIdx := -1
	pendingNonBlankBetween := 0

	clearPending := func() {
		pendingDisplay = ""
		pendingNorm = ""
		pendingHeaderIdx = -1
		pendingNonBlankBetween = 0
	}

	attachPending := func(startIdx int) (display, norm string) {
		if pendingNorm != "" && pendingHeaderIdx >= 0 && startIdx-pendingHeaderIdx <= 3 && pendingNonBlankBetween <= 1 {
			display, norm = pendingDisplay, pendingNorm
		}
		clearPending()
		return display, norm
	}

	for i := 0; i < len(lines) && len(blocks) < maxExtractedCodeBlocksPerOutput; {
		raw := lines[i].raw

		// 1. Check fenced code block first so headings/numbered lines inside a fence stay bound to it.
		if fenceChar, fenceLen, info, ok := parseCodeFenceOpen(raw); ok {
			closeIdx := -1
			for j := i + 1; j < len(lines); j++ {
				if isCodeFenceClose(lines[j].raw, fenceChar, fenceLen) {
					closeIdx = j
					break
				}
			}
			if closeIdx < 0 {
				// Unclosed fence: do not extract truncated/incomplete output.
				clearPending()
				break
			}
			headerDisplay, headerNorm := attachPending(i)
			lang, infoDisplay, infoNorm := parseFenceInfoMeta(info)
			displayPath, normPath := headerDisplay, headerNorm
			if normPath == "" && infoNorm != "" {
				displayPath, normPath = infoDisplay, infoNorm
			}

			innerCount := closeIdx - (i + 1)
			if innerCount >= MinCodeBlockDedupLines {
				// Check whether all inner lines form a single contiguous line-numbered span
				// (skipping data/tabular fences like tsv/csv/json/yaml so leading numeric columns stay raw).
				allNumbered := !isDataFenceLang(lang)
				if allNumbered {
					clear(parsedScratch)
					if cap(parsedScratch) < innerCount {
						parsedScratch = make([]parsedNumberedLine, 0, innerCount)
					} else {
						parsedScratch = parsedScratch[:0]
					}
					for j := i + 1; j < closeIdx; j++ {
						p, okNum := parseNumberedCodeLine(lines[j].raw)
						if !okNum {
							allNumbered = false
							break
						}
						if len(parsedScratch) > 0 {
							prev := parsedScratch[len(parsedScratch)-1]
							if p.style != prev.style || p.lineNo != prev.lineNo+1 {
								allNumbered = false
								break
							}
						}
						parsedScratch = append(parsedScratch, p)
					}
				}

				var bodyLines []string
				startLine, endLine := 0, 0
				gStyle := gutterNone
				strippedSpace := false
				if allNumbered && len(parsedScratch) == innerCount {
					bodyLines, strippedSpace = finalizeNumberedCodeLines(parsedScratch)
					gStyle = parsedScratch[0].style
					startLine = parsedScratch[0].lineNo
					endLine = parsedScratch[len(parsedScratch)-1].lineNo
				} else {
					bodyLines = make([]string, innerCount)
					for k := 0; k < innerCount; k++ {
						bodyLines[k] = lines[i+1+k].raw
					}
				}
				startOff := lines[i].start
				endOff := lines[closeIdx].end
				if normBytes, valid := validateDedupBlockLines(bodyLines, endOff-startOff); valid {
					var normBody string
					if !(allNumbered && len(parsedScratch) == innerCount) && lines[closeIdx-1].end-lines[i+1].start == normBytes {
						// Zero-allocation substring when fenced lines are already LF-normalized.
						normBody = text[lines[i+1].start:lines[closeIdx-1].end]
					} else {
						normBody = joinLinesWithExactCap(bodyLines, normBytes)
					}
					blocks = append(blocks, ExtractedCodeBlock{
						Kind:             CodeBlockKindFenced,
						FilePath:         normPath,
						DisplayPath:      displayPath,
						Lang:             lang,
						StartLine:        startLine,
						EndLine:          endLine,
						LineCount:        len(bodyLines),
						StartOffset:      startOff,
						EndOffset:        endOff,
						NormalizedBody:   normBody,
						Lines:            bodyLines,
						Hash:             sha256CodeStringSum(normBody),
						gutterStyle:      gStyle,
						strippedSepSpace: strippedSpace,
					})
				}
			}
			i = closeIdx + 1
			continue
		}

		// 2. Check file section header (codegraph_explore / codegraph_node / File: ...).
		if disp, norm, ok := extractCodeHeaderFilePath(raw); ok {
			pendingDisplay = disp
			pendingNorm = norm
			pendingHeaderIdx = i
			pendingNonBlankBetween = 0
			i++
			continue
		}

		// 3. Check contiguous line-numbered code run (Read / cat -n / codegraph_explore).
		if first, ok := parseNumberedCodeLine(raw); ok {
			clear(parsedScratch)
			if cap(parsedScratch) < 16 {
				initCap := len(lines) - i
				if initCap > 256 {
					initCap = 256
				}
				if initCap < 16 {
					initCap = 16
				}
				parsedScratch = make([]parsedNumberedLine, 0, initCap)
			} else {
				parsedScratch = parsedScratch[:0]
			}
			parsedScratch = append(parsedScratch, first)
			j := i + 1
			for j < len(lines) {
				next, okNext := parseNumberedCodeLine(lines[j].raw)
				if !okNext || next.style != first.style || next.lineNo != parsedScratch[len(parsedScratch)-1].lineNo+1 {
					break
				}
				parsedScratch = append(parsedScratch, next)
				j++
			}
			if len(parsedScratch) >= MinCodeBlockDedupLines {
				displayPath, normPath := attachPending(i)
				bodyLines, strippedSpace := finalizeNumberedCodeLines(parsedScratch)
				startOff := lines[i].start
				endOff := lines[j-1].end
				if normBytes, valid := validateDedupBlockLines(bodyLines, endOff-startOff); valid {
					normBody := joinLinesWithExactCap(bodyLines, normBytes)
					blocks = append(blocks, ExtractedCodeBlock{
						Kind:             CodeBlockKindNumbered,
						FilePath:         normPath,
						DisplayPath:      displayPath,
						StartLine:        parsedScratch[0].lineNo,
						EndLine:          parsedScratch[len(parsedScratch)-1].lineNo,
						LineCount:        len(bodyLines),
						StartOffset:      startOff,
						EndOffset:        endOff,
						NormalizedBody:   normBody,
						Lines:            bodyLines,
						Hash:             sha256CodeStringSum(normBody),
						gutterStyle:      parsedScratch[0].style,
						strippedSepSpace: strippedSpace,
					})
				}
				i = j
				continue
			}
			// Short numbered run (< 8 lines): advance past it and clear any pending header.
			clearPending()
			i = j
			continue
		}

		// 4. Plain prose / metadata / blank line.
		if strings.TrimSpace(raw) != "" {
			if pendingNorm != "" {
				pendingNonBlankBetween++
				if pendingNonBlankBetween > 1 || len(raw) > 160 {
					clearPending()
				}
			}
		}
		i++
	}
	return blocks
}

// FormatCodeBlockBackRef formats the Rule-1 explicit back-reference pointer naming
// the file/label, line range (if known), line count, SHA-256 prefix, and verbatim anchor turn.
func FormatCodeBlockBackRef(victim, anchor ExtractedCodeBlock, anchorTurn CodeBlockTurn) string {
	dispPath := victim.DisplayPath
	if dispPath == "" {
		dispPath = anchor.DisplayPath
	}
	if dispPath == "" {
		dispPath = victim.FilePath
	}
	if dispPath == "" {
		dispPath = anchor.FilePath
	}
	startLine, endLine := victim.StartLine, victim.EndLine
	if startLine <= 0 && anchor.StartLine > 0 && anchor.LineCount == victim.LineCount {
		startLine, endLine = anchor.StartLine, anchor.EndLine
	}

	var spanLabel string
	switch {
	case dispPath != "" && startLine > 0 && endLine >= startLine:
		spanLabel = fmt.Sprintf("%s:%d-%d", dispPath, startLine, endLine)
	case dispPath != "":
		spanLabel = dispPath
	case startLine > 0 && endLine >= startLine:
		spanLabel = fmt.Sprintf("lines %d-%d", startLine, endLine)
	case victim.Lang != "":
		spanLabel = fmt.Sprintf("%s snippet", victim.Lang)
	default:
		spanLabel = "code"
	}

	var anchorLoc string
	switch {
	case anchorTurn.TurnIndex > 0:
		anchorLoc = fmt.Sprintf("turn %d", anchorTurn.TurnIndex)
	case anchorTurn.CallID != "":
		anchorLoc = fmt.Sprintf("call_id=%s", anchorTurn.CallID)
	case anchorTurn.ToolName != "":
		anchorLoc = fmt.Sprintf("tool=%s", anchorTurn.ToolName)
	default:
		anchorLoc = "another turn"
	}

	sumHex := hex.EncodeToString(victim.Hash[:4])
	return fmt.Sprintf("[babel-ref: duplicate code block (%s, %d lines, sha256:%s) shown verbatim in %s — do not re-read]",
		spanLabel, victim.LineCount, sumHex, anchorLoc)
}

type codeAnchorRef struct {
	turnIdx  int
	blockIdx int
	block    ExtractedCodeBlock
}

func isCrossTurnAnchor(victimTurn, anchorTurn CodeBlockTurn, victimTurnIdx, anchorTurnIdx int) bool {
	if victimTurnIdx == anchorTurnIdx {
		return false
	}
	if victimTurn.TurnIndex > 0 && anchorTurn.TurnIndex > 0 {
		return victimTurn.TurnIndex != anchorTurn.TurnIndex
	}
	if victimTurn.SlotGroup != 0 || anchorTurn.SlotGroup != 0 {
		return victimTurn.SlotGroup != anchorTurn.SlotGroup
	}
	return true
}

func codeBlockPathsCompatible(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	return a == b
}

func codeBlockGuttersCompatible(victim, anchor ExtractedCodeBlock) bool {
	if victim.gutterStyle != gutterNone && victim.gutterStyle == anchor.gutterStyle {
		return victim.strippedSepSpace == anchor.strippedSepSpace
	}
	return true
}

func matchExactCodeAnchor(victim ExtractedCodeBlock, victimTurn CodeBlockTurn, victimTurnIdx int, turns []CodeBlockTurn, candidates []codeAnchorRef) (codeAnchorRef, bool) {
	for _, cand := range candidates {
		if !isCrossTurnAnchor(victimTurn, turns[cand.turnIdx], victimTurnIdx, cand.turnIdx) {
			continue
		}
		if !codeBlockPathsCompatible(victim.FilePath, cand.block.FilePath) {
			continue
		}
		if !codeBlockGuttersCompatible(victim, cand.block) {
			continue
		}
		if victim.StartLine > 0 && (cand.block.StartLine != victim.StartLine || cand.block.EndLine != victim.EndLine) {
			continue
		}
		if cand.block.NormalizedBody == victim.NormalizedBody {
			return cand, true
		}
	}
	return codeAnchorRef{}, false
}

func matchContainedSubRangeAnchor(victim ExtractedCodeBlock, victimTurn CodeBlockTurn, victimTurnIdx int, turns []CodeBlockTurn, numberedAnchors []codeAnchorRef) (codeAnchorRef, bool) {
	if victim.StartLine <= 0 || victim.EndLine < victim.StartLine {
		return codeAnchorRef{}, false
	}
	for _, cand := range numberedAnchors {
		if !isCrossTurnAnchor(victimTurn, turns[cand.turnIdx], victimTurnIdx, cand.turnIdx) {
			continue
		}
		if !codeBlockPathsCompatible(victim.FilePath, cand.block.FilePath) {
			continue
		}
		if !codeBlockGuttersCompatible(victim, cand.block) {
			continue
		}
		if cand.block.StartLine <= 0 || cand.block.StartLine > victim.StartLine || cand.block.EndLine < victim.EndLine {
			continue
		}
		// Exact-range case already checked by matchExactCodeAnchor.
		if cand.block.StartLine == victim.StartLine && cand.block.EndLine == victim.EndLine {
			continue
		}
		expectedLen := cand.block.EndLine - cand.block.StartLine + 1
		if len(cand.block.Lines) != expectedLen {
			continue
		}
		lo := victim.StartLine - cand.block.StartLine
		hi := victim.EndLine - cand.block.StartLine + 1
		if lo < 0 || hi > len(cand.block.Lines) || lo >= hi || hi-lo != len(victim.Lines) {
			continue
		}
		// Zero-allocation exact byte-for-byte line comparison (mathematically equivalent
		// to joining lines and checking SHA-256 + NormalizedBody equality, with O(1) fast-fail).
		if cand.block.Lines[lo] != victim.Lines[0] || cand.block.Lines[hi-1] != victim.Lines[len(victim.Lines)-1] {
			continue
		}
		matched := true
		for k := 1; k < len(victim.Lines)-1; k++ {
			if cand.block.Lines[lo+k] != victim.Lines[k] {
				matched = false
				break
			}
		}
		if matched {
			return cand, true
		}
	}
	return codeAnchorRef{}, false
}

func findMatchingCodeAnchor(
	victim ExtractedCodeBlock,
	victimTurn CodeBlockTurn,
	victimTurnIdx int,
	turns []CodeBlockTurn,
	anchorsByHash map[[32]byte][]codeAnchorRef,
	numberedAnchors []codeAnchorRef,
) (codeAnchorRef, bool) {
	if cand, ok := matchExactCodeAnchor(victim, victimTurn, victimTurnIdx, turns, anchorsByHash[victim.Hash]); ok {
		return cand, true
	}
	return matchContainedSubRangeAnchor(victim, victimTurn, victimTurnIdx, turns, numberedAnchors)
}

type extractedContextXMLBlock struct {
	Tag            string
	StartOffset    int
	EndOffset      int
	RuneCount      int
	LineCount      int
	NormalizedBody string
	Hash           [32]byte
}

type contextXMLAnchorRef struct {
	turnIdx  int
	blockIdx int
	block    extractedContextXMLBlock
}

func spansOverlap(aStart, aEnd, bStart, bEnd int) bool {
	return aStart < bEnd && bStart < aEnd
}

func hasOverlappingReplacement(reps []pendingCodeReplacement, start, end int) bool {
	for _, r := range reps {
		if spansOverlap(r.startOffset, r.endOffset, start, end) {
			return true
		}
	}
	return false
}

// findExistingBackRefProtectedTurns scans turns for pre-existing "[babel-ref: ...]"
// pointers (e.g. from an earlier pass or echoed history) and marks every referenced
// anchor turn (by TurnIndex or CallID) as protected so subsequent passes never delete
// a verbatim block that an existing back-reference points to.
func findExistingBackRefProtectedTurns(turns []CodeBlockTurn) map[int]bool {
	var refTurnIndices map[int]bool
	var refCallIDs map[string]bool
	const refMarker = "[babel-ref:"
	const turnMarker = "shown verbatim in turn "
	const callMarker = "shown verbatim in call_id="

	for _, turn := range turns {
		if !strings.Contains(turn.Text, refMarker) {
			continue
		}
		s := turn.Text
		for {
			idx := strings.Index(s, refMarker)
			if idx < 0 {
				break
			}
			s = s[idx+len(refMarker):]
			end := strings.IndexByte(s, ']')
			if end < 0 {
				break
			}
			body := s[:end]
			if ti := strings.Index(body, turnMarker); ti >= 0 {
				rest := body[ti+len(turnMarker):]
				k := 0
				for k < len(rest) && rest[k] >= '0' && rest[k] <= '9' {
					k++
				}
				if k > 0 {
					if n, err := strconv.Atoi(rest[:k]); err == nil && n > 0 {
						if refTurnIndices == nil {
							refTurnIndices = make(map[int]bool)
						}
						refTurnIndices[n] = true
					}
				}
			} else if ci := strings.Index(body, callMarker); ci >= 0 {
				rest := body[ci+len(callMarker):]
				k := 0
				for k < len(rest) && rest[k] != ' ' && rest[k] != ']' {
					k++
				}
				if k > 0 {
					if refCallIDs == nil {
						refCallIDs = make(map[string]bool)
					}
					refCallIDs[rest[:k]] = true
				}
			}
			s = s[end+1:]
		}
	}
	if len(refTurnIndices) == 0 && len(refCallIDs) == 0 {
		return nil
	}
	protected := make(map[int]bool, len(refTurnIndices)+len(refCallIDs))
	for i, turn := range turns {
		if (turn.TurnIndex > 0 && refTurnIndices[turn.TurnIndex]) ||
			(turn.CallID != "" && refCallIDs[turn.CallID]) {
			protected[i] = true
		}
	}
	return protected
}

func matchContextXMLOpenTag(s string) (tag string, tagLen int, attributed bool, selfClosing bool, ok bool) {
	for _, name := range [...]string{"system-reminder", "environment_context"} {
		pfx := "<" + name
		if !strings.HasPrefix(s, pfx) || len(s) <= len(pfx) {
			continue
		}
		next := s[len(pfx)]
		if next == '>' {
			return name, len(pfx) + 1, false, false, true
		}
		if next != ' ' && next != '\t' && next != '\n' && next != '\r' && next != '/' {
			continue
		}
		// Attributed or self-closing tag (e.g. <system-reminder id="nested-1"> or <system-reminder/>).
		limit := len(s)
		if limit > len(pfx)+512 {
			limit = len(pfx) + 512
		}
		var quote byte
		for i := len(pfx); i < limit; i++ {
			c := s[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				continue
			}
			if c == '<' {
				return "", 0, false, false, false
			}
			if c == '>' {
				sc := i > len(pfx) && s[i-1] == '/'
				return name, i + 1, true, sc, true
			}
		}
		return "", 0, false, false, false
	}
	return "", 0, false, false, false
}

func extractContextXMLBlocks(text string) []extractedContextXMLBlock {
	if len(text) < MinContextXMLDedupRunes || len(text) > maxCodeBlockScanBytes {
		return nil
	}
	if !strings.Contains(text, "<system-reminder>") && !strings.Contains(text, "<environment_context>") {
		return nil
	}

	type openXMLTag struct {
		tag        string
		start      int
		attributed bool
	}
	var stack []openXMLTag
	var blocks []extractedContextXMLBlock

	// Track outer markdown code fences only when no XML context tag is currently open
	// so example XML tags inside fenced code snippets are skipped, while code fences
	// inside an open <system-reminder> remain part of that reminder block.
	inFence := false
	var fenceChar byte
	fenceLen := 0
	atLineStart := true

	for pos := 0; pos < len(text) && len(blocks) < maxExtractedContextXMLPerOutput; {
		if atLineStart && len(stack) == 0 {
			lineEnd := len(text)
			if relNL := strings.IndexByte(text[pos:], '\n'); relNL >= 0 {
				lineEnd = pos + relNL
			}
			rawLine := strings.TrimSuffix(text[pos:lineEnd], "\r")
			if inFence {
				if isCodeFenceClose(rawLine, fenceChar, fenceLen) {
					inFence = false
					fenceChar = 0
					fenceLen = 0
				}
				if lineEnd < len(text) {
					pos = lineEnd + 1
					atLineStart = true
					continue
				}
				break
			}
			if fc, fl, _, ok := parseCodeFenceOpen(rawLine); ok {
				inFence = true
				fenceChar = fc
				fenceLen = fl
				if lineEnd < len(text) {
					pos = lineEnd + 1
					atLineStart = true
					continue
				}
				break
			}
		}

		ch := text[pos]
		if ch == '\n' {
			atLineStart = true
			pos++
			continue
		}
		if ch != '<' {
			atLineStart = false
			// Fast jump to next '<' or '\n'.
			rel := strings.IndexAny(text[pos+1:], "<\n")
			if rel < 0 {
				break
			}
			pos += 1 + rel
			continue
		}
		atLineStart = false

		// Skip angle-bracketed tag names inside Babel's own deduplication markers.
		if pos >= len(contextXMLBackrefPrefix) && text[pos-len(contextXMLBackrefPrefix):pos] == contextXMLBackrefPrefix {
			pos++
			continue
		}

		// Match exact or attributed opening tags (track attributed opens on stack so nested
		// attributed tags balance cleanly without prematurely closing an outer unattributed tag).
		if openName, openLen, attributed, selfClosing, ok := matchContextXMLOpenTag(text[pos:]); ok {
			if !selfClosing {
				stack = append(stack, openXMLTag{tag: openName, start: pos, attributed: attributed})
			}
			pos += openLen
			continue
		}

		// Match exact closing tags.
		var closeTag string
		var closeEnd int
		if strings.HasPrefix(text[pos:], "</system-reminder>") {
			closeTag = "system-reminder"
			closeEnd = pos + len("</system-reminder>")
		} else if strings.HasPrefix(text[pos:], "</environment_context>") {
			closeTag = "environment_context"
			closeEnd = pos + len("</environment_context>")
		}
		if closeTag != "" {
			if len(stack) == 0 {
				pos = closeEnd
				continue
			}
			top := stack[len(stack)-1]
			if top.tag != closeTag {
				// Misnested XML tags: abort open stack to avoid corrupting malformed input.
				stack = stack[:0]
				pos = closeEnd
				continue
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 && !top.attributed {
				rawSpan := text[top.start:closeEnd]
				if !strings.Contains(rawSpan, "[Babel ") && !strings.Contains(rawSpan, "[babel-ref:") {
					runeCount := utf8.RuneCountInString(rawSpan)
					if runeCount >= MinContextXMLDedupRunes {
						norm := rawSpan
						if strings.Contains(rawSpan, "\r\n") {
							norm = strings.ReplaceAll(rawSpan, "\r\n", "\n")
						}
						blocks = append(blocks, extractedContextXMLBlock{
							Tag:            top.tag,
							StartOffset:    top.start,
							EndOffset:      closeEnd,
							RuneCount:      runeCount,
							LineCount:      strings.Count(norm, "\n") + 1,
							NormalizedBody: norm,
							Hash:           sha256CodeStringSum(norm),
						})
					}
				}
			}
			pos = closeEnd
			continue
		}
		pos++
	}
	return blocks
}

func formatContextXMLBackRef(blk extractedContextXMLBlock) string {
	sumHex := hex.EncodeToString(blk.Hash[:4])
	return fmt.Sprintf("[Babel deduplicated identical <%s> (sha256:%s, %d chars)]",
		blk.Tag, sumHex, blk.RuneCount)
}

func matchExactContextXMLAnchor(
	victim extractedContextXMLBlock,
	victimTurn CodeBlockTurn,
	victimTurnIdx int,
	turns []CodeBlockTurn,
	candidates []contextXMLAnchorRef,
) (contextXMLAnchorRef, bool) {
	for _, cand := range candidates {
		if !isCrossTurnAnchor(victimTurn, turns[cand.turnIdx], victimTurnIdx, cand.turnIdx) {
			continue
		}
		if cand.block.Tag != victim.Tag {
			continue
		}
		if cand.block.NormalizedBody == victim.NormalizedBody {
			return cand, true
		}
	}
	return contextXMLAnchorRef{}, false
}

type pendingCodeReplacement struct {
	blockIdx      int
	anchorTurnIdx int
	startOffset   int
	endOffset     int
	pointer       string
	fold          CodeBlockFold
}

func applyTurnCodeReplacements(orig string, reps []pendingCodeReplacement) (string, []pendingCodeReplacement, bool) {
	if len(reps) == 0 {
		return orig, nil, false
	}
	sort.Slice(reps, func(i, j int) bool {
		if reps[i].startOffset != reps[j].startOffset {
			return reps[i].startOffset < reps[j].startOffset
		}
		return reps[i].endOffset > reps[j].endOffset
	})
	var b strings.Builder
	b.Grow(len(orig))
	appliedReps := make([]pendingCodeReplacement, 0, len(reps))
	cursor := 0
	for _, r := range reps {
		if r.startOffset < cursor || r.endOffset > len(orig) || r.startOffset >= r.endOffset {
			continue
		}
		b.WriteString(orig[cursor:r.startOffset])
		b.WriteString(r.pointer)
		cursor = r.endOffset
		appliedReps = append(appliedReps, r)
	}
	if len(appliedReps) == 0 {
		return orig, nil, false
	}
	b.WriteString(orig[cursor:])
	out := b.String()
	if len(out) >= len(orig) {
		return orig, nil, false
	}
	return out, appliedReps, true
}

// EpochTurnMutation describes how an unanchored committed tool output would be
// rewritten by downstream epoch processing (lossy epoch distillation vs lossless
// local tool-result compaction).
type EpochTurnMutation struct {
	WillDistill      bool
	WillLocalCompact bool
}

// ProbeEpochTurnMutation reports whether an unanchored tool output in epoch mode
// would be mutated by lossy epoch distillation or lossless local compaction.
// Turns returning zero values stay byte-for-byte verbatim and can safely serve as
// confirmed cross-epoch code-block anchors without risking dangling references or
// retroactive epoch-prefix drift.
func ProbeEpochTurnMutation(text string, countTokens TokenCounterFunc) EpochTurnMutation {
	if len(text) >= MinToolResultDistillRunes && utf8.RuneCountInString(text) >= MinToolResultDistillRunes {
		if _, _, _, distilled := distillToolResultDeterministic(text, "epoch", countTokens); distilled {
			return EpochTurnMutation{WillDistill: true}
		}
	}
	if _, _, _, compacted := localCompressToolResult(text, countTokens, nil); compacted {
		return EpochTurnMutation{WillLocalCompact: true}
	}
	return EpochTurnMutation{}
}

// CodeBlockEpochDeduper resolves cross-turn code-block and XML context-tag
// deduplication strictly epoch-by-epoch in ascending epoch order so each committed
// epoch depends ONLY on earlier cache_control prefixes and epochs <= E, never on later epochs.
type CodeBlockEpochDeduper struct {
	turns                 []CodeBlockTurn
	extracted             [][]ExtractedCodeBlock
	extractedXML          [][]extractedContextXMLBlock
	anchorsByHash         map[[32]byte][]codeAnchorRef
	xmlAnchorsByHash      map[[32]byte][]contextXMLAnchorRef
	numberedAnchors       []codeAnchorRef
	committedByEpoch      map[int][]int
	epochNums             []int
	probeMutation         func(string) EpochTurnMutation
	pendingEpochUnfold    map[int]map[int][]int
	pendingEpochUnfoldXML map[int]map[int][]int
	pendingEpochAnchors   map[int]map[int][]int
}

// NewCodeBlockEpochDeduper extracts code blocks once, groups committed mutable
// turns by ascending epoch, and seeds immutable cache_control prefix anchors.
func NewCodeBlockEpochDeduper(turns []CodeBlockTurn) *CodeBlockEpochDeduper {
	return NewCodeBlockEpochDeduperWithMutationProbe(turns, nil)
}

// NewCodeBlockEpochDeduperWithMutationProbe constructs a CodeBlockEpochDeduper
// using a custom probe function (typically matching the caller's exact token
// encoding and memo cache) to determine whether an unanchored epoch turn would
// be mutated by downstream distillation or local compaction.
func NewCodeBlockEpochDeduperWithMutationProbe(turns []CodeBlockTurn, probe func(string) EpochTurnMutation) *CodeBlockEpochDeduper {
	if probe == nil {
		probe = func(text string) EpochTurnMutation {
			return ProbeEpochTurnMutation(text, nil)
		}
	}
	d := &CodeBlockEpochDeduper{
		turns:                 turns,
		extracted:             make([][]ExtractedCodeBlock, len(turns)),
		extractedXML:          make([][]extractedContextXMLBlock, len(turns)),
		anchorsByHash:         make(map[[32]byte][]codeAnchorRef),
		xmlAnchorsByHash:      make(map[[32]byte][]contextXMLAnchorRef),
		committedByEpoch:      make(map[int][]int),
		probeMutation:         probe,
		pendingEpochUnfold:    make(map[int]map[int][]int),
		pendingEpochUnfoldXML: make(map[int]map[int][]int),
		pendingEpochAnchors:   make(map[int]map[int][]int),
	}
	if len(turns) < 2 {
		return d
	}
	turnsWithBlocks := 0
	for i, turn := range turns {
		if turn.Skip || len(turn.Text) < MinCodeBlockDedupBytes {
			continue
		}
		blks := defaultCodeBlockExtractMemo.getOrExtractReadOnly(turn.Text)
		xmlBlks := extractContextXMLBlocks(turn.Text)
		if len(blks) > 0 {
			d.extracted[i] = blks
		}
		if len(xmlBlks) > 0 {
			d.extractedXML[i] = xmlBlks
		}
		if len(blks) > 0 || len(xmlBlks) > 0 {
			turnsWithBlocks++
		}
	}
	if turnsWithBlocks < 2 {
		return d
	}

	firstCommittedIdx := len(turns)
	for i, turn := range turns {
		if turn.Skip || turn.Epoch <= 0 || !turn.Mutable {
			continue
		}
		if i < firstCommittedIdx {
			firstCommittedIdx = i
		}
		if _, exists := d.committedByEpoch[turn.Epoch]; !exists {
			d.epochNums = append(d.epochNums, turn.Epoch)
		}
		d.committedByEpoch[turn.Epoch] = append(d.committedByEpoch[turn.Epoch], i)
	}
	if len(d.epochNums) == 0 {
		return d
	}
	sort.Ints(d.epochNums)

	for i := 0; i < firstCommittedIdx; i++ {
		if turns[i].Skip || !turns[i].ImmutableAnchorOnly {
			continue
		}
		for bIdx, blk := range d.extracted[i] {
			d.registerAnchor(codeAnchorRef{turnIdx: i, blockIdx: bIdx, block: blk})
		}
		for xIdx, xblk := range d.extractedXML[i] {
			d.registerXMLAnchor(contextXMLAnchorRef{turnIdx: i, blockIdx: xIdx, block: xblk})
		}
	}
	return d
}

func (d *CodeBlockEpochDeduper) registerAnchor(ref codeAnchorRef) {
	d.anchorsByHash[ref.block.Hash] = append(d.anchorsByHash[ref.block.Hash], ref)
	if ref.block.StartLine > 0 {
		d.numberedAnchors = append(d.numberedAnchors, ref)
	}
}

func (d *CodeBlockEpochDeduper) registerXMLAnchor(ref contextXMLAnchorRef) {
	d.xmlAnchorsByHash[ref.block.Hash] = append(d.xmlAnchorsByHash[ref.block.Hash], ref)
}

// Epochs returns the sorted ascending list of committed epoch numbers.
func (d *CodeBlockEpochDeduper) Epochs() []int {
	if d == nil {
		return nil
	}
	return d.epochNums
}

// ResolveEpoch deduplicates code blocks and repeated XML context tags within a single
// committed epoch ep against already-committed earlier anchors and fresher verbatim turns within ep.
// Optional skip/protectedAnchor slices (indexed by turn index) let callers pass
// epoch-local whole-string dedup state before resolving ep's blocks.
func (d *CodeBlockEpochDeduper) ResolveEpoch(ep int, skip, protectedAnchor []bool) CodeBlockDedupResult {
	res := CodeBlockDedupResult{
		Rewritten:    make(map[int]string),
		UsedAsAnchor: make(map[int]bool),
	}
	if d == nil {
		return res
	}
	indices := d.committedByEpoch[ep]
	if len(indices) == 0 {
		return res
	}

	tentativeExactByHash := make(map[[32]byte][]codeAnchorRef)
	tentativeXMLByHash := make(map[[32]byte][]contextXMLAnchorRef)
	var tentativeNumbered []codeAnchorRef
	turnReplacements := make(map[int][]pendingCodeReplacement)
	for p := len(indices) - 1; p >= 0; p-- {
		tIdx := indices[p]
		turn := d.turns[tIdx]
		if turn.Skip || (tIdx < len(skip) && skip[tIdx]) {
			continue
		}
		blks := d.extracted[tIdx]
		xmlBlks := d.extractedXML[tIdx]
		if len(blks) == 0 && len(xmlBlks) == 0 {
			continue
		}
		isProtected := turn.ProtectedAnchor || (tIdx < len(protectedAnchor) && protectedAnchor[tIdx])
		canFoldTurn := turn.Mutable && !isProtected

		// Step A: Try XML context-tag folds first (outermost spans take precedence over
		// nested code blocks inside the same XML wrapper).
		var rawUnfoldedXML []int
		for xIdx, xblk := range xmlBlks {
			if canFoldTurn {
				anchor, ok := matchExactContextXMLAnchor(xblk, turn, tIdx, d.turns, d.xmlAnchorsByHash[xblk.Hash])
				if !ok {
					anchor, ok = matchExactContextXMLAnchor(xblk, turn, tIdx, d.turns, tentativeXMLByHash[xblk.Hash])
				}
				if ok {
					ptr := formatContextXMLBackRef(xblk)
					origSpanBytes := xblk.EndOffset - xblk.StartOffset
					if len(ptr) < origSpanBytes {
						turnReplacements[tIdx] = append(turnReplacements[tIdx], pendingCodeReplacement{
							blockIdx:      xIdx,
							anchorTurnIdx: anchor.turnIdx,
							startOffset:   xblk.StartOffset,
							endOffset:     xblk.EndOffset,
							pointer:       ptr,
							fold: CodeBlockFold{
								TurnIdx:       tIdx,
								AnchorTurnIdx: anchor.turnIdx,
								FilePath:      "<" + xblk.Tag + ">",
								LineCount:     xblk.LineCount,
								HashHex:       hex.EncodeToString(xblk.Hash[:4]),
								Pointer:       ptr,
								SavedBytes:    origSpanBytes - len(ptr),
							},
						})
						continue
					}
				}
			}
			rawUnfoldedXML = append(rawUnfoldedXML, xIdx)
		}

		// Step B: Try code-block folds, skipping any code block already covered by an XML replacement.
		var rawUnfolded []int
		for bIdx, blk := range blks {
			if hasOverlappingReplacement(turnReplacements[tIdx], blk.StartOffset, blk.EndOffset) {
				continue
			}
			if canFoldTurn {
				anchor, ok := findMatchingCodeAnchor(blk, turn, tIdx, d.turns, d.anchorsByHash, d.numberedAnchors)
				if !ok {
					// Exact-match-only lookup against epoch-local tentative anchors from
					// distilling/compacting turns: lossless exact dedup (~95% reduction)
					// beats lossy distillation (~40%), while distinct-length distilling
					// files (e.g. 181L vs 182L) are not sub-range locked.
					anchor, ok = matchExactCodeAnchor(blk, turn, tIdx, d.turns, tentativeExactByHash[blk.Hash])
				}
				if !ok && len(tentativeNumbered) > 0 {
					anchor, ok = matchContainedSubRangeAnchor(blk, turn, tIdx, d.turns, tentativeNumbered)
				}
				if ok {
					ptr := FormatCodeBlockBackRef(blk, anchor.block, d.turns[anchor.turnIdx])
					origSpanBytes := blk.EndOffset - blk.StartOffset
					if len(ptr) < origSpanBytes {
						turnReplacements[tIdx] = append(turnReplacements[tIdx], pendingCodeReplacement{
							blockIdx:      bIdx,
							anchorTurnIdx: anchor.turnIdx,
							startOffset:   blk.StartOffset,
							endOffset:     blk.EndOffset,
							pointer:       ptr,
							fold: CodeBlockFold{
								TurnIdx:       tIdx,
								AnchorTurnIdx: anchor.turnIdx,
								FilePath:      firstNonEmptyString(blk.DisplayPath, anchor.block.DisplayPath),
								StartLine:     blk.StartLine,
								EndLine:       blk.EndLine,
								LineCount:     blk.LineCount,
								HashHex:       hex.EncodeToString(blk.Hash[:4]),
								Pointer:       ptr,
								SavedBytes:    origSpanBytes - len(ptr),
							},
						})
						continue
					}
				}
			}
			rawUnfolded = append(rawUnfolded, bIdx)
		}

		// Step C: Only register unfolded blocks that remain 100% verbatim (no overlapping
		// replacement inside their span) so no downstream epoch can fold against a mutated block.
		reps := turnReplacements[tIdx]
		var unfolded []int
		for _, bIdx := range rawUnfolded {
			if !hasOverlappingReplacement(reps, blks[bIdx].StartOffset, blks[bIdx].EndOffset) {
				unfolded = append(unfolded, bIdx)
			}
		}
		var unfoldedXML []int
		for _, xIdx := range rawUnfoldedXML {
			if !hasOverlappingReplacement(reps, xmlBlks[xIdx].StartOffset, xmlBlks[xIdx].EndOffset) {
				unfoldedXML = append(unfoldedXML, xIdx)
			}
		}

		if len(unfolded) == 0 && len(unfoldedXML) == 0 {
			continue
		}
		mut := d.probeMutation(turn.Text)
		if !mut.WillDistill && !mut.WillLocalCompact {
			// Turn stays byte-for-byte verbatim under epoch distillation and local
			// compaction, so its unfolded blocks are immediately safe confirmed
			// anchors for both epoch ep and subsequent epochs (> ep).
			for _, bIdx := range unfolded {
				d.registerAnchor(codeAnchorRef{turnIdx: tIdx, blockIdx: bIdx, block: blks[bIdx]})
			}
			for _, xIdx := range unfoldedXML {
				d.registerXMLAnchor(contextXMLAnchorRef{turnIdx: tIdx, blockIdx: xIdx, block: xmlBlks[xIdx]})
			}
		} else {
			// Turn would be mutated by downstream epoch distillation or local
			// compaction if left unanchored. Expose its unfolded blocks as
			// epoch-local tentative anchors (exact-only if distilling; exact +
			// sub-range if only locally compacting), and defer cross-epoch
			// promotion until CommitEpoch confirms the turn stayed verbatim.
			for _, bIdx := range unfolded {
				ref := codeAnchorRef{turnIdx: tIdx, blockIdx: bIdx, block: blks[bIdx]}
				tentativeExactByHash[ref.block.Hash] = append(tentativeExactByHash[ref.block.Hash], ref)
				if !mut.WillDistill && ref.block.StartLine > 0 {
					tentativeNumbered = append(tentativeNumbered, ref)
				}
			}
			for _, xIdx := range unfoldedXML {
				xref := contextXMLAnchorRef{turnIdx: tIdx, blockIdx: xIdx, block: xmlBlks[xIdx]}
				tentativeXMLByHash[xref.block.Hash] = append(tentativeXMLByHash[xref.block.Hash], xref)
			}
			if len(unfolded) > 0 {
				if d.pendingEpochUnfold[ep] == nil {
					d.pendingEpochUnfold[ep] = make(map[int][]int)
				}
				d.pendingEpochUnfold[ep][tIdx] = unfolded
			}
			if len(unfoldedXML) > 0 {
				if d.pendingEpochUnfoldXML[ep] == nil {
					d.pendingEpochUnfoldXML[ep] = make(map[int][]int)
				}
				d.pendingEpochUnfoldXML[ep][tIdx] = unfoldedXML
			}
		}
	}

	turnIndices := make([]int, 0, len(turnReplacements))
	for tIdx := range turnReplacements {
		turnIndices = append(turnIndices, tIdx)
	}
	sort.Ints(turnIndices)
	for _, tIdx := range turnIndices {
		reps := turnReplacements[tIdx]
		rewritten, applied, changed := applyTurnCodeReplacements(d.turns[tIdx].Text, reps)
		if !changed {
			continue
		}
		res.Rewritten[tIdx] = rewritten
		for _, r := range applied {
			res.UsedAsAnchor[r.anchorTurnIdx] = true
			res.Folds = append(res.Folds, r.fold)
			if d.pendingEpochAnchors[ep] == nil {
				d.pendingEpochAnchors[ep] = make(map[int][]int)
			}
			d.pendingEpochAnchors[ep][tIdx] = append(d.pendingEpochAnchors[ep][tIdx], r.anchorTurnIdx)
		}
	}
	return res
}

// CommitEpoch exposes unfolded blocks from any pending (distillable/compactable)
// turns in epoch ep that stayed verbatim for epochs > ep — either because their
// partial code-block rewrite was adopted (bypassing downstream distill/compact)
// or because an adopted fold in epoch ep locked them verbatim as an anchor.
func (d *CodeBlockEpochDeduper) CommitEpoch(ep int, adoptedRewritten map[int]bool) {
	if d == nil {
		return
	}
	pending := d.pendingEpochUnfold[ep]
	pendingXML := d.pendingEpochUnfoldXML[ep]
	anchorsByVictim := d.pendingEpochAnchors[ep]
	delete(d.pendingEpochUnfold, ep)
	delete(d.pendingEpochUnfoldXML, ep)
	delete(d.pendingEpochAnchors, ep)
	if len(pending) == 0 && len(pendingXML) == 0 {
		return
	}
	promoted := make(map[int]bool)
	for tIdx := range pending {
		if adoptedRewritten[tIdx] {
			promoted[tIdx] = true
		}
	}
	for tIdx := range pendingXML {
		if adoptedRewritten[tIdx] {
			promoted[tIdx] = true
		}
	}
	for victimIdx, anchorIndices := range anchorsByVictim {
		if !adoptedRewritten[victimIdx] {
			continue
		}
		for _, aIdx := range anchorIndices {
			_, isPending := pending[aIdx]
			_, isPendingXML := pendingXML[aIdx]
			if isPending || isPendingXML {
				promoted[aIdx] = true
			}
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
		if bIndices := pending[tIdx]; len(bIndices) > 0 {
			blks := d.extracted[tIdx]
			for _, bIdx := range bIndices {
				d.registerAnchor(codeAnchorRef{turnIdx: tIdx, blockIdx: bIdx, block: blks[bIdx]})
			}
		}
		if xIndices := pendingXML[tIdx]; len(xIndices) > 0 {
			xblks := d.extractedXML[tIdx]
			for _, xIdx := range xIndices {
				d.registerXMLAnchor(contextXMLAnchorRef{turnIdx: tIdx, blockIdx: xIdx, block: xblks[xIdx]})
			}
		}
	}
}

// DeduplicateCodeBlocksAcrossTurns performs deterministic cross-turn block-level
// SHA-256 fingerprint deduplication (code blocks plus exact repeated <system-reminder>
// and <environment_context> XML blocks) while strictly respecting prompt-cache prefixes,
// keep_recent protection, and epoch prefix stability.
//
// Fold direction rules:
//   - Non-epoch mode (epochMode == false):
//     1. Pass 1 (newest -> oldest): fold duplicated blocks in older mutable turns to
//     point forward to fresher verbatim turns (keeping keep_recent & newest copies verbatim).
//     2. Pass 2 (oldest -> newest): for remaining unfolded blocks in mutable turns not
//     referenced as an anchor, fold backward to point to earlier immutable prefix turns
//     (e.g. cache_control-protected turns) without ever mutating the cached prefix.
//   - Epoch mode (epochMode == true):
//     Seed anchors with earlier cache_control-protected prefix turns (ImmutableAnchorOnly),
//     then process committed epochs (Epoch > 0) in ascending order (newest -> oldest within
//     each epoch). Uncommitted turns (Epoch <= 0) and keep_recent turns are never mutated
//     and never referenced by earlier committed epochs, guaranteeing 100% prefix stability.
func DeduplicateCodeBlocksAcrossTurns(turns []CodeBlockTurn, epochMode bool) CodeBlockDedupResult {
	res := CodeBlockDedupResult{
		Rewritten:    make(map[int]string),
		UsedAsAnchor: make(map[int]bool),
	}
	if len(turns) < 2 {
		return res
	}
	if epochMode {
		d := NewCodeBlockEpochDeduper(turns)
		for _, ep := range d.Epochs() {
			epRes := d.ResolveEpoch(ep, nil, nil)
			adopted := make(map[int]bool, len(epRes.Rewritten))
			for tIdx, rw := range epRes.Rewritten {
				res.Rewritten[tIdx] = rw
				adopted[tIdx] = true
			}
			for aIdx := range epRes.UsedAsAnchor {
				res.UsedAsAnchor[aIdx] = true
			}
			res.Folds = append(res.Folds, epRes.Folds...)
			d.CommitEpoch(ep, adopted)
		}
		return res
	}

	extracted := make([][]ExtractedCodeBlock, len(turns))
	extractedXML := make([][]extractedContextXMLBlock, len(turns))
	turnsWithBlocks := 0
	for i, turn := range turns {
		if turn.Skip || len(turn.Text) < MinCodeBlockDedupBytes {
			continue
		}
		blks := defaultCodeBlockExtractMemo.getOrExtractReadOnly(turn.Text)
		xmlBlks := extractContextXMLBlocks(turn.Text)
		if len(blks) > 0 {
			extracted[i] = blks
		}
		if len(xmlBlks) > 0 {
			extractedXML[i] = xmlBlks
		}
		if len(blks) > 0 || len(xmlBlks) > 0 {
			turnsWithBlocks++
		}
	}
	if turnsWithBlocks < 2 {
		return res
	}

	turnReplacements := make(map[int][]pendingCodeReplacement)
	foldedBlock := make(map[[2]int]bool)
	usedAnchorBlock := make(map[[2]int]bool)
	foldedXMLBlock := make(map[[2]int]bool)
	usedXMLAnchorBlock := make(map[[2]int]bool)
	existingRefProtected := findExistingBackRefProtectedTurns(turns)

	recordFold := func(turnIdx, blockIdx int, victim ExtractedCodeBlock, anchor codeAnchorRef) bool {
		ptr := FormatCodeBlockBackRef(victim, anchor.block, turns[anchor.turnIdx])
		origSpanBytes := victim.EndOffset - victim.StartOffset
		if len(ptr) >= origSpanBytes {
			return false
		}
		foldedBlock[[2]int{turnIdx, blockIdx}] = true
		usedAnchorBlock[[2]int{anchor.turnIdx, anchor.blockIdx}] = true
		turnReplacements[turnIdx] = append(turnReplacements[turnIdx], pendingCodeReplacement{
			blockIdx:      blockIdx,
			anchorTurnIdx: anchor.turnIdx,
			startOffset:   victim.StartOffset,
			endOffset:     victim.EndOffset,
			pointer:       ptr,
			fold: CodeBlockFold{
				TurnIdx:       turnIdx,
				AnchorTurnIdx: anchor.turnIdx,
				FilePath:      firstNonEmptyString(victim.DisplayPath, anchor.block.DisplayPath),
				StartLine:     victim.StartLine,
				EndLine:       victim.EndLine,
				LineCount:     victim.LineCount,
				HashHex:       hex.EncodeToString(victim.Hash[:4]),
				Pointer:       ptr,
				SavedBytes:    origSpanBytes - len(ptr),
			},
		})
		return true
	}

	recordXMLFold := func(turnIdx, blockIdx int, victim extractedContextXMLBlock, anchor contextXMLAnchorRef) bool {
		ptr := formatContextXMLBackRef(victim)
		origSpanBytes := victim.EndOffset - victim.StartOffset
		if len(ptr) >= origSpanBytes {
			return false
		}
		foldedXMLBlock[[2]int{turnIdx, blockIdx}] = true
		usedXMLAnchorBlock[[2]int{anchor.turnIdx, anchor.blockIdx}] = true
		turnReplacements[turnIdx] = append(turnReplacements[turnIdx], pendingCodeReplacement{
			blockIdx:      blockIdx,
			anchorTurnIdx: anchor.turnIdx,
			startOffset:   victim.StartOffset,
			endOffset:     victim.EndOffset,
			pointer:       ptr,
			fold: CodeBlockFold{
				TurnIdx:       turnIdx,
				AnchorTurnIdx: anchor.turnIdx,
				FilePath:      "<" + victim.Tag + ">",
				LineCount:     victim.LineCount,
				HashHex:       hex.EncodeToString(victim.Hash[:4]),
				Pointer:       ptr,
				SavedBytes:    origSpanBytes - len(ptr),
			},
		})
		return true
	}

	{
		// Non-epoch mode:
		// Pass 1 (newest -> oldest): fold older mutable turns pointing forward to fresher verbatim turns.
		newerAnchorsByHash := make(map[[32]byte][]codeAnchorRef)
		newerXMLAnchorsByHash := make(map[[32]byte][]contextXMLAnchorRef)
		var newerNumberedAnchors []codeAnchorRef
		registerNewer := func(ref codeAnchorRef) {
			newerAnchorsByHash[ref.block.Hash] = append(newerAnchorsByHash[ref.block.Hash], ref)
			if ref.block.StartLine > 0 {
				newerNumberedAnchors = append(newerNumberedAnchors, ref)
			}
		}
		hasOverlappingUsedAnchor := func(turnIdx, start, end int) bool {
			for bIdx, blk := range extracted[turnIdx] {
				if usedAnchorBlock[[2]int{turnIdx, bIdx}] && spansOverlap(blk.StartOffset, blk.EndOffset, start, end) {
					return true
				}
			}
			for xIdx, xblk := range extractedXML[turnIdx] {
				if usedXMLAnchorBlock[[2]int{turnIdx, xIdx}] && spansOverlap(xblk.StartOffset, xblk.EndOffset, start, end) {
					return true
				}
			}
			return false
		}

		for tIdx := len(turns) - 1; tIdx >= 0; tIdx-- {
			turn := turns[tIdx]
			blks := extracted[tIdx]
			xmlBlks := extractedXML[tIdx]
			if turn.Skip || (len(blks) == 0 && len(xmlBlks) == 0) {
				continue
			}
			canFoldTurn := turn.Mutable && !turn.ProtectedAnchor && !existingRefProtected[tIdx]
			// Step A: XML blocks first (outermost spans win cleanly over nested code blocks).
			var unfoldedXML []int
			for xIdx, xblk := range xmlBlks {
				if canFoldTurn {
					if anchor, ok := matchExactContextXMLAnchor(xblk, turn, tIdx, turns, newerXMLAnchorsByHash[xblk.Hash]); ok {
						if recordXMLFold(tIdx, xIdx, xblk, anchor) {
							continue
						}
					}
				}
				unfoldedXML = append(unfoldedXML, xIdx)
			}
			// Step B: Code blocks, skipping any span already covered by an XML replacement.
			var unfoldedCode []int
			for bIdx, blk := range blks {
				if hasOverlappingReplacement(turnReplacements[tIdx], blk.StartOffset, blk.EndOffset) {
					continue
				}
				if canFoldTurn {
					if anchor, ok := findMatchingCodeAnchor(blk, turn, tIdx, turns, newerAnchorsByHash, newerNumberedAnchors); ok {
						if recordFold(tIdx, bIdx, blk, anchor) {
							continue
						}
					}
				}
				unfoldedCode = append(unfoldedCode, bIdx)
			}
			// Step C: Register ONLY blocks whose spans stay 100% verbatim (no overlapping replacement).
			reps := turnReplacements[tIdx]
			for _, xIdx := range unfoldedXML {
				xblk := xmlBlks[xIdx]
				if !hasOverlappingReplacement(reps, xblk.StartOffset, xblk.EndOffset) {
					newerXMLAnchorsByHash[xblk.Hash] = append(newerXMLAnchorsByHash[xblk.Hash], contextXMLAnchorRef{turnIdx: tIdx, blockIdx: xIdx, block: xblk})
				}
			}
			for _, bIdx := range unfoldedCode {
				blk := blks[bIdx]
				if !hasOverlappingReplacement(reps, blk.StartOffset, blk.EndOffset) {
					registerNewer(codeAnchorRef{turnIdx: tIdx, blockIdx: bIdx, block: blk})
				}
			}
		}

		// Pass 2 (oldest -> newest): fold remaining uncached mutable duplicates pointing backward
		// to earlier immutable cache_control-protected prefix turns (never mutating the prefix!).
		prefixAnchorsByHash := make(map[[32]byte][]codeAnchorRef)
		prefixXMLAnchorsByHash := make(map[[32]byte][]contextXMLAnchorRef)
		var prefixNumberedAnchors []codeAnchorRef
		for tIdx := 0; tIdx < len(turns); tIdx++ {
			turn := turns[tIdx]
			blks := extracted[tIdx]
			xmlBlks := extractedXML[tIdx]
			if turn.Skip || (len(blks) == 0 && len(xmlBlks) == 0) {
				continue
			}
			if turn.ImmutableAnchorOnly {
				for bIdx, blk := range blks {
					ref := codeAnchorRef{turnIdx: tIdx, blockIdx: bIdx, block: blk}
					prefixAnchorsByHash[blk.Hash] = append(prefixAnchorsByHash[blk.Hash], ref)
					if blk.StartLine > 0 {
						prefixNumberedAnchors = append(prefixNumberedAnchors, ref)
					}
				}
				for xIdx, xblk := range xmlBlks {
					xref := contextXMLAnchorRef{turnIdx: tIdx, blockIdx: xIdx, block: xblk}
					prefixXMLAnchorsByHash[xblk.Hash] = append(prefixXMLAnchorsByHash[xblk.Hash], xref)
				}
				continue
			}
			if !turn.Mutable || turn.ProtectedAnchor || existingRefProtected[tIdx] || (len(prefixAnchorsByHash) == 0 && len(prefixXMLAnchorsByHash) == 0) {
				continue
			}
			// Never fold an XML or code span that overlaps any locked anchor span or existing replacement.
			for xIdx, xblk := range xmlBlks {
				key := [2]int{tIdx, xIdx}
				if foldedXMLBlock[key] || usedXMLAnchorBlock[key] ||
					hasOverlappingUsedAnchor(tIdx, xblk.StartOffset, xblk.EndOffset) ||
					hasOverlappingReplacement(turnReplacements[tIdx], xblk.StartOffset, xblk.EndOffset) {
					continue
				}
				if anchor, ok := matchExactContextXMLAnchor(xblk, turn, tIdx, turns, prefixXMLAnchorsByHash[xblk.Hash]); ok {
					_ = recordXMLFold(tIdx, xIdx, xblk, anchor)
				}
			}
			for bIdx, blk := range blks {
				key := [2]int{tIdx, bIdx}
				if foldedBlock[key] || usedAnchorBlock[key] ||
					hasOverlappingUsedAnchor(tIdx, blk.StartOffset, blk.EndOffset) ||
					hasOverlappingReplacement(turnReplacements[tIdx], blk.StartOffset, blk.EndOffset) {
					continue
				}
				if anchor, ok := findMatchingCodeAnchor(blk, turn, tIdx, turns, prefixAnchorsByHash, prefixNumberedAnchors); ok {
					_ = recordFold(tIdx, bIdx, blk, anchor)
				}
			}
		}
	}

	// Materialize rewritten texts and record only actually-adopted anchors/folds.
	turnIndices := make([]int, 0, len(turnReplacements))
	for tIdx := range turnReplacements {
		turnIndices = append(turnIndices, tIdx)
	}
	sort.Ints(turnIndices)
	for _, tIdx := range turnIndices {
		reps := turnReplacements[tIdx]
		rewritten, applied, changed := applyTurnCodeReplacements(turns[tIdx].Text, reps)
		if !changed {
			continue
		}
		res.Rewritten[tIdx] = rewritten
		for _, r := range applied {
			res.UsedAsAnchor[r.anchorTurnIdx] = true
			res.Folds = append(res.Folds, r.fold)
		}
	}
	return res
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
