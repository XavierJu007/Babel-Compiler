package compression

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
	"unsafe"

	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

const maxPooledBoolMaskBytes = 256 * 1024

var localBoolMaskPool = sync.Pool{
	New: func() any {
		s := make([]bool, 0)
		return &s
	},
}

func acquireBoolMask(minCap int) (*[]bool, []bool) {
	p := localBoolMaskPool.Get().(*[]bool)
	buf := *p
	if cap(buf) < minCap {
		buf = make([]bool, 0, minCap)
	} else {
		buf = buf[:0]
	}
	*p = buf
	return p, buf
}

func releaseBoolMask(p *[]bool, buf []bool, usedLen int) {
	if p == nil {
		return
	}
	if cap(buf) == 0 || cap(buf) > maxPooledBoolMaskBytes {
		*p = nil
		return
	}
	if usedLen > cap(buf) {
		usedLen = cap(buf)
	}
	if usedLen > 0 {
		clear(buf[:usedLen])
	}
	*p = buf[:0]
	localBoolMaskPool.Put(p)
}

const (
	// 短文本经过 LLM 重写成巴别语时，结构标签反而容易造成 token 膨胀且白等数秒；
	// 仅当文本达到最小长度和最小 token 收益门槛时才值得交给 LLM 编译。
	autoMinLLMRunes  = 180
	autoMinLLMTokens = 80
)

var (
	localHRRuleRE     = regexp.MustCompile(`^(?:-[ \t]*){3,}$|^(?:=[ \t]*){3,}$|^(?:\*[ \t]*){3,}$|^(?:_[ \t]*){3,}$|^(?:─[ \t]*){3,}$|^(?:═[ \t]*){3,}$|^(?:━[ \t]*){3,}$`)
	localListPrefixRE = regexp.MustCompile(`^(?:[-*+]\s+|\d+[.)]\s+)`)
	localURLRE        = regexp.MustCompile(`https?://[^\s<>()]+`)
	localANSIEscapeRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	localANSIOSCRE    = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
)

func isHRRuleLine(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var glyph rune
	count := 0
	for i := 0; i < len(trimmed); {
		r, w := utf8.DecodeRuneInString(trimmed[i:])
		if r == ' ' || r == '\t' {
			if count == 0 {
				return false
			}
			i += w
			continue
		}
		switch r {
		case '-', '=', '*', '_', '─', '═', '━':
			if count == 0 {
				glyph = r
			} else if r != glyph {
				return false
			}
			count++
		default:
			return false
		}
		i += w
	}
	return count >= 3
}

func isRE2ASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func listPrefixLen(s string) int {
	if len(s) < 2 {
		return 0
	}
	if strings.HasPrefix(s, "（") {
		j := len("（")
		digitStart := j
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j > digitStart && strings.HasPrefix(s[j:], "）") {
			j += len("）")
			for j < len(s) && isRE2ASCIIWhitespace(s[j]) {
				j++
			}
			return j
		}
		return 0
	}
	i := 0
	switch s[0] {
	case '-', '*', '+':
		i = 1
	default:
		if s[0] < '0' || s[0] > '9' {
			return 0
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i < len(s) && strings.HasPrefix(s[i:], "、") {
			i += len("、")
			for i < len(s) && isRE2ASCIIWhitespace(s[i]) {
				i++
			}
			return i
		}
		if i >= len(s) || (s[i] != '.' && s[i] != ')') {
			return 0
		}
		i++
	}
	wsStart := i
	for i < len(s) && isRE2ASCIIWhitespace(s[i]) {
		i++
	}
	if i == wsStart {
		return 0
	}
	return i
}

func isXMLWrapperTagLine(trimmed string) bool {
	if len(trimmed) < 8 || trimmed[0] != '<' || trimmed[len(trimmed)-1] != '>' {
		return false
	}
	inner := trimmed[1 : len(trimmed)-1]
	if strings.HasPrefix(inner, "/") {
		inner = inner[1:]
	}
	switch inner {
	case "instructions", "rules", "context", "examples", "constraints", "system":
		return true
	default:
		return false
	}
}

func compactTableSepCell(cell string) (string, bool) {
	if len(cell) < 3 {
		return "", false
	}
	start, end := 0, len(cell)
	hasLeft := cell[0] == ':'
	if hasLeft {
		start++
	}
	hasRight := end > start && cell[end-1] == ':'
	if hasRight {
		end--
	}
	if end-start < 3 {
		return "", false
	}
	for i := start; i < end; i++ {
		if cell[i] != '-' {
			return "", false
		}
	}
	if end-start == 3 {
		return cell, true
	}
	switch {
	case hasLeft && hasRight:
		return ":---:", true
	case hasLeft:
		return ":---", true
	case hasRight:
		return "---:", true
	default:
		return "---", true
	}
}

type localBoilerplateRule struct {
	prefix      string
	replacement string
	lowerRep    string
	lineStart   bool
	caseFold    bool
}

var localBoilerplateRules = []localBoilerplateRule{
	{prefix: "It is important to note that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "It should be noted that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "Please be advised that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "Please be aware that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "Please note that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "Kindly note that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "Keep in mind that ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "As a reminder, ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "In order to ", replacement: "To ", lineStart: true, caseFold: true},
	{prefix: "Due to the fact that ", replacement: "Because ", lineStart: true, caseFold: true},
	{prefix: "With respect to ", replacement: "Regarding ", lineStart: true, caseFold: true},
	{prefix: "For the purpose of ", replacement: "For ", lineStart: true, caseFold: true},
	{prefix: "In the event that ", replacement: "If ", lineStart: true, caseFold: true},
	{prefix: "Prior to ", replacement: "Before ", lineStart: true, caseFold: true},
	{prefix: "Subsequent to ", replacement: "After ", lineStart: true, caseFold: true},
	{prefix: "At this point in time, ", replacement: "Now, ", lineStart: true, caseFold: true},
	{prefix: "At this point in time ", replacement: "Now ", lineStart: true, caseFold: true},
	{prefix: "需要注意的是，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要注意的是,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要注意的是：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要注意的是:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "值得注意的是，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "值得注意的是,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "值得注意的是：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "值得注意的是:", replacement: "", lineStart: true, caseFold: false},
	{prefix: " in order to ", replacement: " to ", lineStart: false, caseFold: false},
	{prefix: " due to the fact that ", replacement: " because ", lineStart: false, caseFold: false},
	{prefix: " for the purpose of ", replacement: " for ", lineStart: false, caseFold: false},
	{prefix: " at this point in time", replacement: " now", lineStart: false, caseFold: false},
	{prefix: " on a daily basis", replacement: " daily", lineStart: false, caseFold: false},
	{prefix: " prior to ", replacement: " before ", lineStart: false, caseFold: false},
	{prefix: " subsequent to ", replacement: " after ", lineStart: false, caseFold: false},
	{prefix: " in the event that ", replacement: " if ", lineStart: false, caseFold: false},
	{prefix: " with respect to ", replacement: " regarding ", lineStart: false, caseFold: false},
}

var lineStartBoilerplateByByte [256][]localBoilerplateRule

func init() {
	for i := range localBoilerplateRules {
		r := localBoilerplateRules[i]
		if !r.lineStart || r.prefix == "" {
			continue
		}
		if r.caseFold && r.replacement != "" && r.replacement[0] >= 'A' && r.replacement[0] <= 'Z' {
			r.lowerRep = string(r.replacement[0]+('a'-'A')) + r.replacement[1:]
		} else {
			r.lowerRep = r.replacement
		}
		localBoilerplateRules[i] = r
		first := r.prefix[0]
		lineStartBoilerplateByByte[first] = append(lineStartBoilerplateByByte[first], r)
		if r.caseFold {
			if first >= 'A' && first <= 'Z' {
				alt := first + ('a' - 'A')
				lineStartBoilerplateByByte[alt] = append(lineStartBoilerplateByByte[alt], r)
			} else if first >= 'a' && first <= 'z' {
				alt := first - ('a' - 'A')
				lineStartBoilerplateByByte[alt] = append(lineStartBoilerplateByByte[alt], r)
			}
		}
	}
}

func isMarkdownATXHeading(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#") {
		return false
	}
	hashes := 0
	for hashes < len(trimmed) && trimmed[hashes] == '#' {
		hashes++
	}
	return hashes >= 1 && hashes <= 6 && (hashes == len(trimmed) || trimmed[hashes] == ' ' || trimmed[hashes] == '\t')
}

func firstNonBlankLine(s string) string {
	pos := 0
	for pos <= len(s) {
		rel := strings.IndexByte(s[pos:], '\n')
		end := len(s)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSuffix(s[pos:end], "\r")
		if strings.TrimSpace(line) != "" {
			return line
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return ""
}

func markIndentedCodeBlocks(text string, mask []bool) {
	markIndentedCodeBlocksWithFM(text, mask, frontmatterEndOffset(text))
}

func markIndentedCodeBlocksWithFM(text string, mask []bool, fmEnd int) {
	if len(mask) != len(text) {
		return
	}
	pos := 0
	prevAllowsIndented := true
	prevWasList := false
	inIndented := false
	for pos <= len(text) {
		relNL := strings.IndexByte(text[pos:], '\n')
		end := len(text)
		if relNL >= 0 {
			end = pos + relNL
		}
		raw := text[pos:end]
		line := strings.TrimSuffix(raw, "\r")
		if pos < fmEnd {
			prevAllowsIndented = strings.TrimSpace(line) == ""
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}
		trimmed := strings.TrimSpace(line)
		// Do not reclassify lines already inside fenced code blocks or HTML comments.
		leadingMasked := len(line) > 0 && pos < len(mask) && mask[pos]
		if leadingMasked {
			inIndented = false
			prevAllowsIndented = true
			prevWasList = false
		} else if trimmed == "" {
			prevAllowsIndented = true
		} else {
			if inIndented {
				if !hasMarkdownIndentedCodePrefix(line) {
					inIndented = false
				}
			} else if prevAllowsIndented && !prevWasList && hasMarkdownIndentedCodePrefix(line) {
				inIndented = true
			}
			if inIndented {
				for i := pos; i < end && i < len(mask); i++ {
					mask[i] = true
				}
				prevAllowsIndented = false
			} else {
				isHR := isHRRuleLine(trimmed)
				prevWasList = !isHR && listPrefixLen(strings.TrimLeft(line, " \t")) > 0
				// Per CommonMark §4.4, indented code blocks cannot interrupt a paragraph,
				// but can immediately follow blank lines, ATX headings, or thematic breaks.
				prevAllowsIndented = isMarkdownATXHeading(trimmed) || isHR
			}
		}
		if relNL < 0 {
			break
		}
		pos = end + 1
	}
}

func buildLocalProtectionMask(text string) []bool {
	mask, _, _ := buildLocalProtectionAndCodeMasks(text, false)
	return mask
}

func markURLSpans(text string, mask []bool) {
	n := len(text)
	for pos := 0; pos+8 <= n; {
		rel := strings.Index(text[pos:], "http")
		if rel < 0 {
			return
		}
		start := pos + rel
		p := start + 4
		if p < n && text[p] == 's' {
			p++
		}
		if p+3 >= n || text[p] != ':' || text[p+1] != '/' || text[p+2] != '/' {
			pos = start + 4
			continue
		}
		p += 3
		if isRE2ASCIIWhitespace(text[p]) || text[p] == '<' || text[p] == '>' || text[p] == '(' || text[p] == ')' {
			pos = p
			continue
		}
		end := p + 1
		for end < n {
			b := text[end]
			if isRE2ASCIIWhitespace(b) || b == '<' || b == '>' || b == '(' || b == ')' {
				break
			}
			end++
		}
		for i := start; i < end && i < len(mask); i++ {
			mask[i] = true
		}
		pos = end
	}
}

func buildLocalProtectionAndCodeMasks(text string, wantCodeMask bool) (mask, codeMask []bool, fmEnd int) {
	return buildLocalProtectionAndCodeMasksInto(text, wantCodeMask, nil, nil)
}

func buildLocalProtectionAndCodeMasksInto(text string, wantCodeMask bool, maskBuf, codeMaskBuf []bool) (mask, codeMask []bool, fmEnd int) {
	mask, codeMask = verification.OutlineLiteralMaskWithCodeInto(text, wantCodeMask, maskBuf, codeMaskBuf)
	markURLSpans(text, mask)
	// Protect HTML comments (including multi-line blocks and unclosed comments)
	// so directive comments in prompts are never mutated by spacing/boilerplate rules.
	if strings.Contains(text, "<!--") {
		for pos := 0; pos < len(text); {
			rel := strings.Index(text[pos:], "<!--")
			if rel < 0 {
				break
			}
			open := pos + rel
			if open < len(mask) && mask[open] {
				pos = open + 4
				continue
			}
			end := len(text)
			if closeRel := strings.Index(text[open+4:], "-->"); closeRel >= 0 {
				end = open + 4 + closeRel + 3
			}
			for i := open; i < end && i < len(mask); i++ {
				mask[i] = true
			}
			pos = end
		}
	}
	fmEnd = frontmatterEndOffset(text)
	// Protect CommonMark 4-space / tab indented code blocks uniformly before
	// inline JSON, XML wrapper, wide-column, or per-line prose compaction.
	markIndentedCodeBlocksWithFM(text, mask, fmEnd)
	return mask, codeMask, fmEnd
}

func isUnmaskedRange(mask []bool, start, end int) bool {
	if start < 0 || end > len(mask) {
		return false
	}
	for i := start; i < end; i++ {
		if mask[i] {
			return false
		}
	}
	return true
}

func isEscapedByteAt(s string, idx int) bool {
	bs := 0
	for k := idx - 1; k >= 0 && s[k] == '\\'; k-- {
		bs++
	}
	return bs%2 == 1
}

func compactMarkdownTableLine(line string, lineMask []bool) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "|") || !strings.HasSuffix(trimmed, "|") || strings.Count(trimmed, "|") < 2 {
		return line
	}
	// Preserve leading indentation exactly; compact only cell padding adjacent to unmasked pipes.
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	indent := line[:lead]
	body := line[lead:]
	bodyMask := lineMask[lead:]
	trailEnd := len(body)
	for trailEnd > 0 && (body[trailEnd-1] == ' ' || body[trailEnd-1] == '\t') && !bodyMask[trailEnd-1] {
		trailEnd--
	}
	body = body[:trailEnd]
	bodyMask = bodyMask[:trailEnd]
	// Both outer table pipes must be unmasked; never drop protected content (such as
	// an HTML comment or quoted literal) that precedes the first unmasked pipe.
	if len(body) < 2 || body[0] != '|' || bodyMask[0] || body[len(body)-1] != '|' || bodyMask[len(body)-1] {
		return line
	}

	type cellSlice struct {
		text     string
		mask     []bool
		unmasked bool
	}
	var cellsBuf [12]cellSlice
	cells := cellsBuf[:0]
	cellStart := 0
	for i := 0; i < len(body); i++ {
		if body[i] == '|' && !bodyMask[i] && !isEscapedByteAt(body, i) {
			seg := body[cellStart:i]
			segMask := bodyMask[cellStart:i]
			l := 0
			for l < len(seg) && (seg[l] == ' ' || seg[l] == '\t') && !segMask[l] {
				l++
			}
			r := len(seg)
			for r > l && (seg[r-1] == ' ' || seg[r-1] == '\t') && !segMask[r-1] {
				r--
			}
			cells = append(cells, cellSlice{
				text:     seg[l:r],
				mask:     segMask[l:r],
				unmasked: isUnmaskedRange(segMask, l, r),
			})
			cellStart = i + 1
		}
	}
	if len(cells) < 2 || cells[0].text != "" || !cells[0].unmasked {
		return line
	}
	// Trailing text after the closing pipe should be empty because trimmed ended with '|'.
	tail := body[cellStart:]
	if strings.TrimSpace(tail) != "" {
		return line
	}
	inner := cells[1:] // cells[0] before leading '|' is empty.
	allSep := len(inner) > 0
	for _, c := range inner {
		if !c.unmasked {
			allSep = false
			break
		}
		if _, ok := compactTableSepCell(c.text); !ok {
			allSep = false
			break
		}
	}
	var out strings.Builder
	out.Grow(len(line))
	out.WriteString(indent)
	out.WriteByte('|')
	for _, c := range inner {
		cellText := c.text
		if allSep {
			if collapsedSep, ok := compactTableSepCell(cellText); ok {
				cellText = collapsedSep
			}
		} else if len(cellText) > 0 {
			cellText = collapseUnmaskedInlineSpaces(cellText, c.mask)
		}
		out.WriteString(cellText)
		out.WriteByte('|')
	}
	return out.String()
}

func frontmatterEndOffset(text string) int {
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return 0
	}
	pos := strings.IndexByte(text, '\n') + 1
	for pos < len(text) {
		rel := strings.IndexByte(text[pos:], '\n')
		end := len(text)
		if rel >= 0 {
			end = pos + rel
		}
		line := strings.TrimSpace(strings.TrimSuffix(text[pos:end], "\r"))
		if line == "---" || line == "..." {
			if rel >= 0 {
				return end + 1
			}
			return end
		}
		if rel < 0 {
			break
		}
		pos = end + 1
	}
	return 0
}

func stripUnmaskedHTMLComments(text string) string {
	scanStart := frontmatterEndOffset(text)
	if !strings.Contains(text[scanStart:], "<!--") {
		return text
	}
	mask := buildLocalProtectionMask(text)
	var b strings.Builder
	b.Grow(len(text))
	b.WriteString(text[:scanStart])
	pos := scanStart
	for pos < len(text) {
		openRel := strings.Index(text[pos:], "<!--")
		if openRel < 0 {
			b.WriteString(text[pos:])
			break
		}
		open := pos + openRel
		closeRel := strings.Index(text[open+4:], "-->")
		if closeRel < 0 {
			b.WriteString(text[pos:])
			break
		}
		closeIdx := open + 4 + closeRel + 3
		if isUnmaskedRange(mask, open, closeIdx) {
			b.WriteString(text[pos:open])
			pos = closeIdx
			continue
		}
		b.WriteString(text[pos : open+4])
		pos = open + 4
	}
	return b.String()
}

func compactUnmaskedATXHeading(line string, lineMask []bool) string {
	if len(lineMask) != len(line) {
		return line
	}
	lead := 0
	for lead < len(line) && lead < 4 && line[lead] == ' ' {
		lead++
	}
	if lead > 3 || lead >= len(line) || line[lead] != '#' {
		return line
	}
	hashes := 0
	for lead+hashes < len(line) && hashes < 7 && line[lead+hashes] == '#' {
		hashes++
	}
	if hashes < 1 || hashes > 6 || lead+hashes >= len(line) {
		return line
	}
	if line[lead+hashes] != ' ' && line[lead+hashes] != '\t' {
		return line
	}
	if !isUnmaskedRange(lineMask, lead, lead+hashes+1) {
		return line
	}
	end := len(line)
	for end > lead+hashes+1 && line[end-1] == '#' && !lineMask[end-1] {
		end--
	}
	if end == len(line) {
		return line
	}
	spaceEnd := end
	for spaceEnd > lead+hashes+1 && (line[spaceEnd-1] == ' ' || line[spaceEnd-1] == '\t') && !lineMask[spaceEnd-1] {
		spaceEnd--
	}
	if spaceEnd == end || strings.TrimSpace(line[lead+hashes+1:spaceEnd]) == "" {
		return line
	}
	return line[:spaceEnd]
}

func isCJKPunct(r rune) bool {
	switch r {
	case '，', '。', '；', '：', '！', '？', '（', '）', '【', '】', '、', '《', '》':
		return true
	default:
		return false
	}
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func stripUnmaskedBoilerplateWithMask(line string, lineMask []bool) (string, []bool) {
	cleaned, outMask, _ := stripUnmaskedBoilerplateCore(line, lineMask, true, nil)
	return cleaned, outMask
}

func stripUnmaskedBoilerplateCore(line string, lineMask []bool, wantMask bool, maskScratch []bool) (string, []bool, []bool) {
	cur := line
	curMask := lineMask
	copiedMask := false
	strippedLeadAt0 := false
	for pass := 0; pass < 8; pass++ {
		start, end, rep, strippedEmptyAtStart, changed := stripUnmaskedBoilerplatePassBounds(cur, curMask, strippedLeadAt0)
		if !changed {
			if wantMask {
				return cur, curMask, nil
			}
			if copiedMask {
				return cur, nil, curMask
			}
			return cur, nil, maskScratch
		}
		if strippedEmptyAtStart {
			strippedLeadAt0 = true
		}
		cur = cur[:start] + rep + cur[end:]
		if !copiedMask {
			if !wantMask {
				curMask = append(maskScratch[:0], curMask...)
			} else {
				cp := make([]bool, len(curMask))
				copy(cp, curMask)
				curMask = cp
			}
			copiedMask = true
		}
		spanLen := end - start
		if len(rep) <= spanLen {
			copy(curMask[start+len(rep):], curMask[end:])
			for i := start; i < start+len(rep); i++ {
				curMask[i] = false
			}
			curMask = curMask[:len(curMask)-(spanLen-len(rep))]
		} else {
			grow := len(rep) - spanLen
			oldLen := len(curMask)
			curMask = append(curMask, make([]bool, grow)...)
			copy(curMask[end+grow:], curMask[end:oldLen])
			for i := start; i < start+len(rep); i++ {
				curMask[i] = false
			}
		}
	}
	if wantMask {
		return cur, curMask, nil
	}
	if copiedMask {
		return cur, nil, curMask
	}
	return cur, nil, maskScratch
}

func spliceLineWithMask(line string, lineMask []bool, start, end int, replacement string) (string, []bool) {
	updated := line[:start] + replacement + line[end:]
	updatedMask := make([]bool, 0, len(updated))
	updatedMask = append(updatedMask, lineMask[:start]...)
	for i := 0; i < len(replacement); i++ {
		updatedMask = append(updatedMask, false)
	}
	updatedMask = append(updatedMask, lineMask[end:]...)
	return updated, updatedMask
}

func stripUnmaskedBoilerplatePass(line string, lineMask []bool) (string, []bool, bool) {
	start, end, rep, _, ok := stripUnmaskedBoilerplatePassBounds(line, lineMask, false)
	if !ok {
		return line, lineMask, false
	}
	updated, updatedMask := spliceLineWithMask(line, lineMask, start, end, rep)
	return updated, updatedMask, true
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca != cb {
			if ca >= 'A' && ca <= 'Z' {
				ca += 'a' - 'A'
			}
			if cb >= 'A' && cb <= 'Z' {
				cb += 'a' - 'A'
			}
			if ca != cb {
				return false
			}
		}
	}
	return true
}

func isBlankText(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			return strings.TrimSpace(s[i:]) == ""
		}
		switch b {
		case ' ', '\t', '\n', '\r', '\v', '\f':
		default:
			return false
		}
	}
	return true
}

func stripUnmaskedBoilerplatePassBounds(line string, lineMask []bool, allowCapitalizeAt0 bool) (int, int, string, bool, bool) {
	if len(lineMask) != len(line) {
		return 0, 0, "", false, false
	}
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	prefixEnd := lead + listPrefixLen(line[lead:])

	// Only rewrite exact leading phrase at content start if that span is unmasked.
	if prefixEnd < len(line) {
		for _, rule := range lineStartBoilerplateByByte[line[prefixEnd]] {
			candStart := prefixEnd
			candEnd := candStart + len(rule.prefix)
			if candEnd >= len(line) {
				continue
			}
			var matched bool
			if rule.caseFold {
				matched = asciiEqualFold(line[candStart:candEnd], rule.prefix)
			} else {
				matched = line[candStart:candEnd] == rule.prefix
			}
			if !matched || !isUnmaskedRange(lineMask, candStart, candEnd) {
				continue
			}
			if isBlankText(line[candEnd:]) {
				continue
			}
			rep := rule.replacement
			if rep == "" {
				for candEnd < len(line) && (line[candEnd] == ' ' || line[candEnd] == '\t') && !lineMask[candEnd] {
					candEnd++
				}
			} else if rule.caseFold && line[candStart] >= 'a' && line[candStart] <= 'z' && (candStart > 0 || !allowCapitalizeAt0) {
				rep = rule.lowerRep
			}
			return candStart, candEnd, rep, candStart == 0 && rep == "", true
		}
	}

	// Safe mid-sentence literal replacement (" in order to " -> " to ") only when unmasked.
	sub := line[prefixEnd:]
	if len(sub) >= 10 {
		bestRule := 9
		bestStart := 0
		bestEnd := 0
		bestRep := ""
		limit := len(sub) - 10
		for i := 0; i <= limit; i++ {
			if sub[i] != ' ' {
				continue
			}
			switch sub[i+1] {
			case 'i':
				if bestRule > 0 && i+13 <= len(sub) && sub[i:i+13] == " in order to " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+13) {
					return prefixEnd + i, prefixEnd + i + 13, " to ", false, true
				}
				if bestRule > 7 && i+19 <= len(sub) && sub[i:i+19] == " in the event that " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+19) {
					bestRule, bestStart, bestEnd, bestRep = 7, prefixEnd+i, prefixEnd+i+19, " if "
				}
			case 'd':
				if bestRule > 1 && i+22 <= len(sub) && sub[i:i+22] == " due to the fact that " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+22) {
					bestRule, bestStart, bestEnd, bestRep = 1, prefixEnd+i, prefixEnd+i+22, " because "
				}
			case 'f':
				if bestRule > 2 && i+20 <= len(sub) && sub[i:i+20] == " for the purpose of " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+20) {
					bestRule, bestStart, bestEnd, bestRep = 2, prefixEnd+i, prefixEnd+i+20, " for "
				}
			case 'a':
				if bestRule > 3 && i+22 <= len(sub) && sub[i:i+22] == " at this point in time" && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+22) {
					bestRule, bestStart, bestEnd, bestRep = 3, prefixEnd+i, prefixEnd+i+22, " now"
				}
			case 'o':
				if bestRule > 4 && i+17 <= len(sub) && sub[i:i+17] == " on a daily basis" && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+17) {
					bestRule, bestStart, bestEnd, bestRep = 4, prefixEnd+i, prefixEnd+i+17, " daily"
				}
			case 'p':
				if bestRule > 5 && i+10 <= len(sub) && sub[i:i+10] == " prior to " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+10) {
					bestRule, bestStart, bestEnd, bestRep = 5, prefixEnd+i, prefixEnd+i+10, " before "
				}
			case 's':
				if bestRule > 6 && i+15 <= len(sub) && sub[i:i+15] == " subsequent to " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+15) {
					bestRule, bestStart, bestEnd, bestRep = 6, prefixEnd+i, prefixEnd+i+15, " after "
				}
			case 'w':
				if bestRule > 8 && i+17 <= len(sub) && sub[i:i+17] == " with respect to " && isUnmaskedRange(lineMask, prefixEnd+i, prefixEnd+i+17) {
					bestRule, bestStart, bestEnd, bestRep = 8, prefixEnd+i, prefixEnd+i+17, " regarding "
				}
			}
		}
		if bestRule < 9 {
			return bestStart, bestEnd, bestRep, false, true
		}
	}
	return 0, 0, "", false, false
}

func collapseUnmaskedInlineSpaces(line string, lineMask []bool) string {
	collapsed, _ := collapseUnmaskedInlineSpacesCore(line, lineMask, false, nil)
	return collapsed
}

func collapseUnmaskedInlineSpacesWithMask(line string, lineMask []bool) (string, []bool) {
	return collapseUnmaskedInlineSpacesCore(line, lineMask, true, nil)
}

func collapseUnmaskedInlineSpacesCore(line string, lineMask []bool, wantMask bool, maskBuf []bool) (string, []bool) {
	if len(lineMask) != len(line) {
		return line, lineMask
	}
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	if lead == len(line) {
		return line, lineMask
	}
	// Fast-path when no unmasked tab, \u3000, consecutive/trailing space, or CJK-adjacent space exists.
	needsSlow := false
	for i := lead; i < len(line); i++ {
		b := line[i]
		if b > ' ' && b != 0xE3 {
			continue
		}
		if b == '\t' && !lineMask[i] {
			needsSlow = true
			break
		}
		if b == 0xE3 && i+2 < len(line) && line[i+1] == 0x80 && line[i+2] == 0x80 && isUnmaskedRange(lineMask, i, i+3) {
			needsSlow = true
			break
		}
		if b == ' ' && !lineMask[i] {
			if i == lead || i+1 >= len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
				needsSlow = true
				break
			}
			if line[i-1] >= 0x80 {
				prevRune, _ := utf8.DecodeLastRuneInString(line[lead:i])
				if isCJKPunct(prevRune) {
					needsSlow = true
					break
				}
			}
			if line[i+1] >= 0x80 {
				nextRune, nw := utf8.DecodeRuneInString(line[i+1:])
				if nextRune == '\u3000' || (isCJKPunct(nextRune) && isUnmaskedRange(lineMask, i+1, i+1+nw)) {
					needsSlow = true
					break
				}
			}
		}
	}
	if !needsSlow {
		return line, lineMask
	}
	var b strings.Builder
	b.Grow(len(line))
	var outMask []bool
	if wantMask {
		if cap(maskBuf) >= len(line) {
			outMask = maskBuf[:0]
		} else {
			outMask = make([]bool, 0, len(line))
		}
		outMask = append(outMask, lineMask[:lead]...)
	}
	b.WriteString(line[:lead])
	var prevRune rune
	pendingSpace := false
	pendingHasASCII := false
	for i := lead; i < len(line); {
		bByte := line[i]
		if bByte < utf8.RuneSelf {
			unmasked := !lineMask[i]
			if unmasked && (bByte == ' ' || bByte == '\t') {
				pendingSpace = true
				pendingHasASCII = true
				i++
				continue
			}
			if pendingSpace {
				suppressForCJK := prevRune != 0 && isCJKPunct(prevRune)
				if prevRune != 0 && !suppressForCJK && (pendingHasASCII || (isASCIIAlphaNum(prevRune) && isASCIIAlphaNum(rune(bByte))) || prevRune == utf8.RuneError) {
					b.WriteByte(' ')
					if wantMask {
						outMask = append(outMask, false)
					}
				}
				pendingSpace = false
				pendingHasASCII = false
			}
			b.WriteByte(bByte)
			if wantMask {
				outMask = append(outMask, lineMask[i])
			}
			prevRune = rune(bByte)
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(line[i:])
		unmasked := isUnmaskedRange(lineMask, i, i+w)
		if unmasked && r == '\u3000' {
			pendingSpace = true
			i += w
			continue
		}
		if pendingSpace {
			suppressForCJK := (prevRune != 0 && isCJKPunct(prevRune)) || (unmasked && isCJKPunct(r))
			if prevRune != 0 && !suppressForCJK && (pendingHasASCII || (isASCIIAlphaNum(prevRune) && isASCIIAlphaNum(r)) || prevRune == utf8.RuneError || r == utf8.RuneError) {
				b.WriteByte(' ')
				if wantMask {
					outMask = append(outMask, false)
				}
			}
			pendingSpace = false
			pendingHasASCII = false
		}
		b.WriteString(line[i : i+w])
		if wantMask {
			outMask = append(outMask, lineMask[i:i+w]...)
		}
		prevRune = r
		i += w
	}
	return b.String(), outMask
}

// compactInlineJSONSpans minifies valid JSON objects/arrays embedded inline or on their own lines
// outside YAML frontmatter, quotes, and Markdown code fences, preserving exact key order and numbers.
func compactInlineJSONSpans(text string) string {
	out, _, _, _, _ := compactInlineJSONSpansWithMaskDiffCore(text, false, false)
	return out
}

func compactInlineJSONSpansWithMask(text string) (string, []bool, bool) {
	work, mask, changed, _, _ := compactInlineJSONSpansWithMaskDiffCore(text, true, false)
	return work, mask, changed
}

func compactInlineJSONSpansWithMaskInto(text string, skipMaskBuf []bool) (string, []bool, bool) {
	work, mask, changed, _, _ := compactInlineJSONSpansWithMaskDiffInto(text, true, false, skipMaskBuf)
	return work, mask, changed
}

func compactInlineJSONSpansWithMaskDiff(text string) (string, []bool, bool, string, string) {
	return compactInlineJSONSpansWithMaskDiffCore(text, true, true)
}

func compactInlineJSONSpansWithMaskDiffCore(text string, wantMask, wantDiff bool) (string, []bool, bool, string, string) {
	return compactInlineJSONSpansWithMaskDiffInto(text, wantMask, wantDiff, nil)
}

func compactInlineJSONSpansWithMaskDiffInto(text string, wantMask, wantDiff bool, skipMaskBuf []bool) (string, []bool, bool, string, string) {
	if !strings.Contains(text, "{") && !strings.Contains(text, "[") {
		return text, nil, false, "", ""
	}
	var skipPoolPtr *[]bool
	if !wantMask && skipMaskBuf == nil {
		skipPoolPtr, skipMaskBuf = acquireBoolMask(len(text))
	}
	codePoolPtr, codeMaskBuf := acquireBoolMask(len(text))
	skipMask, codeMask, fmEnd := buildLocalProtectionAndCodeMasksInto(text, true, skipMaskBuf, codeMaskBuf)
	spans := findValidJSONSpansOutsideFences(text, skipMask, codeMask, fmEnd)
	releaseBoolMask(codePoolPtr, codeMask, len(text))
	res, outMask, changed, origDiff, compDiff := compactInlineJSONSpansFromPrecomputedCore(text, skipMask, spans, wantMask, wantDiff, true)
	if skipPoolPtr != nil {
		releaseBoolMask(skipPoolPtr, skipMaskBuf, len(text))
	}
	return res, outMask, changed, origDiff, compDiff
}

func compactInlineJSONSpansFromPrecomputed(text string, skipMask []bool, spans [][2]int) (string, []bool, bool) {
	work, mask, changed, _, _ := compactInlineJSONSpansFromPrecomputedCore(text, skipMask, spans, true, false, false)
	return work, mask, changed
}

func compactInlineJSONSpansFromPrecomputedWithDiff(text string, skipMask []bool, spans [][2]int) (string, []bool, bool, string, string) {
	return compactInlineJSONSpansFromPrecomputedCore(text, skipMask, spans, true, true, false)
}

func compactInlineJSONSpansFromPrecomputedCore(text string, skipMask []bool, spans [][2]int, wantMask, wantDiff, mutateMask bool) (string, []bool, bool, string, string) {
	if len(spans) == 0 {
		if !wantMask {
			return text, nil, false, "", ""
		}
		return text, skipMask, false, "", ""
	}
	maxSpanLen := 0
	for _, span := range spans {
		if l := span[1] - span[0]; l > maxSpanLen {
			maxSpanLen = l
		}
	}
	var out, jsonOrig, jsonComp strings.Builder
	var compact bytes.Buffer
	compact.Grow(maxSpanLen)
	candBuf := make([]byte, 0, maxSpanLen)
	canSpliceMask := wantMask && len(skipMask) == len(text)
	var outMask []bool
	maskWritePos := 0
	last := 0
	changed := false
	for _, span := range spans {
		cand := text[span[0]:span[1]]
		candBuf = append(candBuf[:0], cand...)
		compact.Reset()
		if err := json.Compact(&compact, candBuf); err == nil && compact.Len() < len(cand) {
			if !changed {
				out.Grow(len(text))
				if canSpliceMask {
					if mutateMask {
						outMask = skipMask
					} else {
						outMask = make([]bool, 0, len(text))
					}
				}
			}
			out.WriteString(text[last:span[0]])
			cBytes := compact.Bytes()
			out.Write(cBytes)
			if wantDiff {
				jsonOrig.WriteString(cand)
				jsonOrig.WriteByte('\n')
				jsonComp.Write(cBytes)
				jsonComp.WriteByte('\n')
			}
			if canSpliceMask {
				if mutateMask {
					prefixLen := span[0] - last
					if prefixLen > 0 {
						if maskWritePos != last {
							copy(outMask[maskWritePos:maskWritePos+prefixLen], skipMask[last:span[0]])
						}
						maskWritePos += prefixLen
					}
					ci := 0
					for mi := 0; mi < len(cBytes); mi++ {
						cb := cBytes[mi]
						for ci < len(cand) && cand[ci] != cb {
							if cand[ci] == ' ' || cand[ci] == '\t' || cand[ci] == '\r' || cand[ci] == '\n' {
								ci++
								continue
							}
							canSpliceMask = false
							break
						}
						if !canSpliceMask || ci >= len(cand) {
							canSpliceMask = false
							break
						}
						outMask[maskWritePos] = skipMask[span[0]+ci]
						maskWritePos++
						ci++
					}
				} else {
					outMask = append(outMask, skipMask[last:span[0]]...)
					ci := 0
					for mi := 0; mi < len(cBytes); mi++ {
						cb := cBytes[mi]
						for ci < len(cand) && cand[ci] != cb {
							if cand[ci] == ' ' || cand[ci] == '\t' || cand[ci] == '\r' || cand[ci] == '\n' {
								ci++
								continue
							}
							canSpliceMask = false
							break
						}
						if !canSpliceMask || ci >= len(cand) {
							canSpliceMask = false
							break
						}
						outMask = append(outMask, skipMask[span[0]+ci])
						ci++
					}
				}
			}
			last = span[1]
			changed = true
		}
	}
	if !changed {
		if !wantMask {
			return text, nil, false, "", ""
		}
		return text, skipMask, false, "", ""
	}
	out.WriteString(text[last:])
	res := out.String()
	var origStr, compStr string
	if wantDiff {
		origStr = jsonOrig.String()
		compStr = jsonComp.String()
	}
	if canSpliceMask {
		if mutateMask {
			tailLen := len(text) - last
			if tailLen > 0 {
				copy(outMask[maskWritePos:maskWritePos+tailLen], skipMask[last:])
				maskWritePos += tailLen
			}
			outMask = outMask[:maskWritePos]
		} else {
			outMask = append(outMask, skipMask[last:]...)
		}
		if len(outMask) == len(res) {
			return res, outMask, true, origStr, compStr
		}
	}
	return res, nil, true, origStr, compStr
}

func hasRequiredKeywordsFold(text string, requiredKeywords []string) bool {
	if len(requiredKeywords) == 0 {
		return true
	}
	lower := ""
	for _, kw := range requiredKeywords {
		trimmed := strings.TrimSpace(kw)
		if trimmed == "" {
			continue
		}
		if lower == "" {
			lower = strings.ToLower(text)
		}
		if !strings.Contains(lower, strings.ToLower(trimmed)) {
			return false
		}
	}
	return true
}

func containsASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func hasDigitNearBoilerplateEdit(origLine, compLine string) bool {
	if !containsASCIIDigit(compLine) {
		return false
	}
	minLen := len(origLine)
	if len(compLine) < minLen {
		minLen = len(compLine)
	}
	firstDiff := 0
	for firstDiff < minLen && origLine[firstDiff] == compLine[firstDiff] {
		firstDiff++
	}
	// A boilerplate word replacement can only affect a number's adjacent Subject/Operator
	// if a digit appears within 16 bytes of the edit (before any clause boundary).
	limit := firstDiff + 16
	if limit > len(compLine) {
		limit = len(compLine)
	}
	for i := firstDiff; i < limit; i++ {
		b := compLine[i]
		if b == ',' || b == '.' || b == ';' || b == ':' || b == '(' || b == ')' {
			break
		}
		if b >= '0' && b <= '9' {
			return true
		}
	}
	return false
}

// localCompressDeterministic 在毫秒内执行零 LLM、严格保真（避开代码围栏/引文/URL/字面量/数字/否定）
// 的本地确定性压缩；仅当本地不变量全部通过且目标 Token 严格减少时才会采用。
func localCompressDeterministic(original string, countTokens TokenCounterFunc, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	return localCompressDeterministicWithPrecomputed(original, countTokens, requiredKeywords, 0, false, nil, 0, nil)
}

func localCompressDeterministicWithPrecomputed(original string, countTokens TokenCounterFunc, requiredKeywords []string, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (compressed string, origTok, compTok int, changed bool) {
	return localCompressDeterministicCore(original, countTokens, requiredKeywords, preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans, true)
}

func localCompressDeterministicCore(original string, countTokens TokenCounterFunc, requiredKeywords []string, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int, allowFastExit bool) (compressed string, origTok, compTok int, changed bool) {
	counter := resolveTokenCounter(countTokens)
	if hasPrecomputed {
		origTok = preOrigTok
	} else {
		measured, err := counter(original)
		if err != nil {
			return original, 0, 0, false
		}
		origTok = measured
	}

	if allowFastExit && original == "" {
		return original, origTok, origTok, false
	}
	var feats TextFeatures
	if allowFastExit {
		feats = ScanTextFeatures(original)
		if !feats.CanTriggerDeterministicLocal() {
			return original, origTok, origTok, false
		}
	}

	trimmed := strings.TrimSpace(original)
	if trimmed == "" {
		return original, origTok, origTok, false
	}

	// 1) Pure JSON fast-path: minify whitespace cleanly when valid, unless the
	// document begins with a CommonMark 4-space/tab indented code block.
	first, last := trimmed[0], trimmed[len(trimmed)-1]
	if (!allowFastExit || feats.Mask&FeatJSONBrace != 0) && !hasMarkdownIndentedCodePrefix(firstNonBlankLine(original)) && ((first == '{' && last == '}') || (first == '[' && last == ']')) && json.Valid([]byte(trimmed)) {
		var buf bytes.Buffer
		if json.Compact(&buf, []byte(trimmed)) == nil {
			cand := buf.String()
			if cand != "" && cand != original && hasRequiredKeywordsFold(cand, requiredKeywords) {
				if afterTok, mErr := counter(cand); mErr == nil && afterTok < origTok {
					return cand, origTok, afterTok, true
				}
			}
		}
		return original, origTok, origTok, false
	}

	// 2) Prose / Markdown lossless pass with full literal mask protection.
	// Never strip HTML comments (`<!-- ... -->`) in local_fast because LLM prompts
	// routinely embed operational constraints/directives inside comment tags.
	var work string
	var mask []bool
	var maskPoolPtr *[]bool
	var maskPoolBuf []bool
	var maskPoolUsed int
	defer func() {
		if maskPoolPtr != nil {
			releaseBoolMask(maskPoolPtr, maskPoolBuf, maskPoolUsed)
		}
	}()
	if hasPrecomputed {
		work, mask, _ = compactInlineJSONSpansFromPrecomputed(original, preSkipMask, preJSONSpans)
	} else if !allowFastExit || feats.Mask&FeatJSONBrace != 0 {
		maskPoolPtr, maskPoolBuf = acquireBoolMask(len(original))
		maskPoolUsed = len(original)
		work, mask, _ = compactInlineJSONSpansWithMaskInto(original, maskPoolBuf)
	} else {
		work = original
	}
	var fmEnd int
	if mask == nil {
		if maskPoolPtr == nil {
			maskPoolPtr, maskPoolBuf = acquireBoolMask(len(work))
			maskPoolUsed = len(work)
		} else if len(work) > maskPoolUsed {
			maskPoolUsed = len(work)
		}
		mask, _, fmEnd = buildLocalProtectionAndCodeMasksInto(work, false, maskPoolBuf, nil)
		if cap(mask) > cap(maskPoolBuf) {
			maskPoolBuf = mask
		}
	} else if hasPrecomputed && len(work) == len(original) {
		fmEnd = preFMEnd
	} else {
		fmEnd = frontmatterEndOffset(work)
	}
	// Small inputs or EOF-masked inputs use full invariant check;
	// on >2KB markdown prompts without EOF masks, check changed non-whitespace spans directly.
	needsFullGuard := len(original) <= 2048 || (len(mask) > 0 && mask[len(mask)-1])
	var diffOrig, diffComp strings.Builder

	outBuf := make([]byte, 0, len(work))
	lineCount := 0
	lastLineBlank := false
	lastLineOpeningXML := false
	nonBlankEnd := 0
	appendLine := func(s string, hardBreak, isOpeningXML bool) {
		if lineCount > 0 {
			outBuf = append(outBuf, '\n')
		}
		outBuf = append(outBuf, s...)
		if hardBreak {
			outBuf = append(outBuf, ' ', ' ')
		}
		lineCount++
		if s == "" && !hardBreak {
			lastLineBlank = true
			lastLineOpeningXML = false
		} else {
			lastLineBlank = false
			lastLineOpeningXML = isOpeningXML
			nonBlankEnd = len(outBuf)
		}
	}

	var collapseMaskBuf, stripMaskBuf []bool
	blankRun := 0
	inFrontmatter := false
	inIndentedCode := false
	prevRawBlank := true
	prevNonBlankWasList := false
	inListBlock := false
	listRootIndent := 0
	listIndentStep := 0 // 0=undecided, 4=confirmed 4-space nested Markdown list, -1=do not compact
	pos := 0
	for idx := 0; pos <= len(work); idx++ {
		relNL := strings.IndexByte(work[pos:], '\n')
		end := len(work)
		if relNL >= 0 {
			end = pos + relNL
		}
		contentEnd := end
		if contentEnd > pos && work[contentEnd-1] == '\r' && !mask[contentEnd-1] {
			contentEnd--
		}
		lineText := work[pos:contentEnd]
		lineMask := mask[pos:contentEnd]
		allUnmasked := isUnmaskedRange(lineMask, 0, len(lineMask))
		trimmedRaw := strings.TrimSpace(lineText)

		// Preserve YAML frontmatter delimiters and contents intact only when a closing delimiter exists.
		if idx == 0 && fmEnd > 0 && allUnmasked && trimmedRaw == "---" {
			tEnd := len(lineText)
			for tEnd > 0 && (lineText[tEnd-1] == ' ' || lineText[tEnd-1] == '\t') && !lineMask[tEnd-1] {
				tEnd--
			}
			inFrontmatter = true
			prevRawBlank = false
			appendLine(lineText[:tEnd], false, false)
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}
		if inFrontmatter {
			tEnd := len(lineText)
			for tEnd > 0 && (lineText[tEnd-1] == ' ' || lineText[tEnd-1] == '\t') && !lineMask[tEnd-1] {
				tEnd--
			}
			lineText = lineText[:tEnd]
			trimmedLine := strings.TrimSpace(lineText)
			if allUnmasked && (trimmedLine == "---" || trimmedLine == "...") {
				inFrontmatter = false
			}
			prevRawBlank = trimmedLine == ""
			appendLine(lineText, false, false)
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}

		// Standalone XML wrapper tags take precedence over 4-space indented code blocks.
		if allUnmasked && isXMLWrapperTagLine(trimmedRaw) {
			inIndentedCode = false
			prevRawBlank = false
			prevNonBlankWasList = false
			inListBlock = false
			listIndentStep = 0
			blankRun = 0
			isClosing := strings.HasPrefix(trimmedRaw, "</")
			if isClosing && lastLineBlank {
				outBuf = outBuf[:nonBlankEnd]
				lineCount--
				lastLineBlank = false
			}
			appendLine(trimmedRaw, false, !isClosing)
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}

		// Preserve CommonMark 4-space / tab indented code blocks verbatim.
		if trimmedRaw != "" {
			if inIndentedCode {
				if !hasMarkdownIndentedCodePrefix(lineText) {
					inIndentedCode = false
				}
			} else if prevRawBlank && !prevNonBlankWasList && allUnmasked && hasMarkdownIndentedCodePrefix(lineText) {
				inIndentedCode = true
			}
			if inIndentedCode {
				prevRawBlank = false
				inListBlock = false
				listIndentStep = 0
				blankRun = 0
				appendLine(lineText, false, false)
				if relNL < 0 {
					break
				}
				pos = end + 1
				continue
			}
		}

		// Strip trailing horizontal whitespace while unmasked, preserving
		// CommonMark 2-space hard line breaks before a non-blank continuation line.
		rawLen := len(lineText)
		tEnd := rawLen
		for tEnd > 0 && (lineText[tEnd-1] == ' ' || lineText[tEnd-1] == '\t') && !lineMask[tEnd-1] {
			tEnd--
		}
		hardBreak := false
		if tEnd > 0 && rawLen-tEnd >= 2 && strings.HasSuffix(lineText, "  ") && relNL >= 0 {
			nextPos := end + 1
			nextRelNL := strings.IndexByte(work[nextPos:], '\n')
			nextEnd := len(work)
			if nextRelNL >= 0 {
				nextEnd = nextPos + nextRelNL
			}
			nextContentEnd := nextEnd
			if nextContentEnd > nextPos && work[nextContentEnd-1] == '\r' && !mask[nextContentEnd-1] {
				nextContentEnd--
			}
			hardBreak = !isBlankText(work[nextPos:nextContentEnd])
		}
		lineText = lineText[:tEnd]
		lineMask = lineMask[:tEnd]

		if !allUnmasked && tEnd < rawLen {
			allUnmasked = isUnmaskedRange(lineMask, 0, len(lineMask))
		}
		trimmedLine := strings.TrimSpace(lineText)

		// Drop standalone decorative horizontal rules when preceded by a blank line
		// (preserving Setext H1/H2 underlines like "Heading\n---").
		if prevRawBlank && allUnmasked && trimmedLine != "" && isHRRuleLine(trimmedLine) {
			prevRawBlank = true
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}
		wasPrevRawBlank := prevRawBlank
		prevRawBlank = trimmedLine == ""

		// Collapse excess unmasked blank lines (keep at most 1 blank line between blocks,
		// and omit blank lines immediately inside standalone opening XML wrapper tags).
		if trimmedLine == "" && allUnmasked {
			inListBlock = false
			listIndentStep = 0
			if lineCount == 0 || lastLineOpeningXML {
				if relNL < 0 {
					break
				}
				pos = end + 1
				continue
			}
			blankRun++
			if blankRun > 1 {
				if relNL < 0 {
					break
				}
				pos = end + 1
				continue
			}
			appendLine("", false, false)
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}
		blankRun = 0
		lTrim := 0
		for lTrim < len(lineText) && (lineText[lTrim] == ' ' || lineText[lTrim] == '\t') {
			lTrim++
		}
		isCurrentList := listPrefixLen(lineText[lTrim:]) > 0
		prevNonBlankWasList = isCurrentList

		// Table formatting vs ordinary inline spacing & boilerplate cleanup.
		if len(trimmedLine) >= 2 && trimmedLine[0] == '|' && trimmedLine[len(trimmedLine)-1] == '|' {
			inListBlock = false
			listIndentStep = 0
			lineText = compactMarkdownTableLine(lineText, lineMask)
		} else {
			shouldCompactList := false
			if isCurrentList {
				rawLeadSpaces := 0
				for rawLeadSpaces < len(lineText) && lineText[rawLeadSpaces] == ' ' {
					rawLeadSpaces++
				}
				if rawLeadSpaces == lTrim {
					if !inListBlock {
						inListBlock = true
						listRootIndent = rawLeadSpaces
						listIndentStep = 0
					} else {
						delta := rawLeadSpaces - listRootIndent
						if delta < 0 {
							listRootIndent = rawLeadSpaces
							listIndentStep = 0
						} else if delta > 0 {
							if listIndentStep == 0 {
								if listRootIndent == 0 && delta == 4 {
									listIndentStep = 4
								} else {
									listIndentStep = -1
								}
							}
							if listIndentStep == 4 && delta%4 == 0 {
								shouldCompactList = true
							} else if delta%4 != 0 {
								listIndentStep = -1
							}
						}
					}
				} else {
					inListBlock = false
					listIndentStep = 0
				}
			} else {
				inListBlock = false
				listIndentStep = 0
			}
			if shouldCompactList && !wasPrevRawBlank && (!allowFastExit || feats.Mask&FeatMultiSpace != 0) {
				shifted, shiftedMask := compactOverIndentedListLine(lineText, lineMask)
				if shifted != lineText {
					needsFullGuard = true
				}
				lineText, lineMask = shifted, shiftedMask
			}
			formatted := lineText
			if !allowFastExit || feats.Mask&FeatATXClosingHash != 0 {
				formatted = compactUnmaskedATXHeading(lineText, lineMask)
				if len(formatted) != len(lineText) {
					lineMask = lineMask[:len(formatted)]
				}
			}
			collapsed := formatted
			collapsedMask := lineMask
			if !allowFastExit || feats.Mask&(FeatMultiSpace|FeatTrailingSpace|FeatTab|FeatNonASCII) != 0 {
				collapsed, collapsedMask = collapseUnmaskedInlineSpacesCore(formatted, lineMask, true, collapseMaskBuf)
				if collapsed != formatted {
					collapseMaskBuf = collapsedMask
				}
			}
			lineText = collapsed
			if !allowFastExit || feats.Mask&(FeatASCIIBoilerplate|FeatNonASCII) != 0 || collapsed != formatted {
				lineText, _, stripMaskBuf = stripUnmaskedBoilerplateCore(collapsed, collapsedMask, false, stripMaskBuf)
			}
			if !needsFullGuard && lineText != collapsed {
				if hasDigitNearBoilerplateEdit(collapsed, lineText) {
					needsFullGuard = true
				} else if containsASCIIDigit(collapsed) {
					diffOrig.WriteString(collapsed)
					diffOrig.WriteByte('\n')
					diffComp.WriteString(lineText)
					diffComp.WriteByte('\n')
				}
			}
		}
		appendLine(lineText, hardBreak, false)
		if relNL < 0 {
			break
		}
		pos = end + 1
	}

	outBuf = outBuf[:nonBlankEnd]
	// outBuf is freshly allocated and never mutated or pooled after this point.
	var candidate string
	if len(outBuf) > 0 {
		if int64(len(outBuf))*4 >= int64(cap(outBuf))*3 {
			candidate = unsafe.String(unsafe.SliceData(outBuf), len(outBuf))
		} else {
			candidate = string(outBuf)
		}
	}
	if strings.TrimSpace(candidate) == "" || candidate == original {
		return original, origTok, origTok, false
	}
	if !hasRequiredKeywordsFold(candidate, requiredKeywords) {
		return original, origTok, origTok, false
	}
	afterTok, err := counter(candidate)
	if err != nil || afterTok >= origTok {
		return original, origTok, origTok, false
	}
	if needsFullGuard {
		if len(verification.CheckDeterministicInvariants(original, candidate, requiredKeywords)) > 0 {
			return original, origTok, origTok, false
		}
	} else if diffOrig.Len() > 0 {
		if len(verification.CheckDeterministicInvariants(diffOrig.String(), diffComp.String(), nil)) > 0 {
			return original, origTok, origTok, false
		}
	}
	return candidate, origTok, afterTok, true
}

func hasMarkdownIndentedCodePrefix(line string) bool {
	cols := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 4 - (cols % 4)
		default:
			return false
		}
		if cols >= 4 {
			return true
		}
	}
	return false
}

func compactOverIndentedListLine(line string, lineMask []bool) (string, []bool) {
	if len(lineMask) != len(line) {
		return line, lineMask
	}
	lead := 0
	for lead < len(line) && line[lead] == ' ' {
		lead++
	}
	if lead < 4 || !isUnmaskedRange(lineMask, 0, lead) {
		return line, lineMask
	}
	if listPrefixLen(line[lead:]) == 0 {
		return line, lineMask
	}
	// Convert 4-space nested list steps cleanly to 2-space steps.
	compactLead := (lead/4)*2 + (lead % 4)
	if compactLead >= lead {
		return line, lineMask
	}
	return line[lead-compactLead:], lineMask[lead-compactLead:]
}

// resolveTerminalCRProgress collapses carriage-return redraw frames on a line
// while preserving CRLF line endings (\r\n).
func resolveTerminalCRProgress(text string) string {
	if strings.IndexByte(text, '\r') < 0 {
		return text
	}
	hasBareCR := false
	for pos := 0; pos < len(text); {
		rel := strings.IndexByte(text[pos:], '\r')
		if rel < 0 {
			break
		}
		idx := pos + rel
		if idx+1 >= len(text) || text[idx+1] != '\n' {
			hasBareCR = true
			break
		}
		pos = idx + 2
	}
	if !hasBareCR {
		return text
	}
	lines := strings.Split(text, "\n")
	changed := false
	for i, line := range lines {
		trailingCR := ""
		body := line
		if i < len(lines)-1 && strings.HasSuffix(line, "\r") {
			trailingCR = "\r"
			body = strings.TrimSuffix(line, "\r")
		}
		if !strings.Contains(body, "\r") {
			continue
		}
		frames := strings.Split(body, "\r")
		kept := frames[len(frames)-1]
		for j := len(frames) - 1; j >= 0; j-- {
			if strings.TrimSpace(frames[j]) != "" {
				kept = frames[j]
				break
			}
		}
		if kept+trailingCR != line {
			lines[i] = kept + trailingCR
			changed = true
		}
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

const (
	maxInlineJSONSpanBytes = 64 * 1024
	maxJSONScanDepth       = 64
	minJSONDocScanBudget   = 256 * 1024
)

func jsonDocScanBudget(textLen int) int {
	budget := textLen * 2
	if budget < minJSONDocScanBudget {
		return minJSONDocScanBudget
	}
	return budget
}

// compactEmbeddedJSONBlocks minifies multi-line balanced JSON objects/arrays
// standing on their own lines outside YAML frontmatter, Markdown fences, HTML comments,
// and CommonMark 4-space/tab indented code blocks.
func compactEmbeddedJSONBlocks(text string) string {
	if !strings.Contains(text, "\n") || (!strings.Contains(text, "{") && !strings.Contains(text, "[")) {
		return text
	}
	var mask []bool
	var maskPoolPtr *[]bool
	defer func() {
		if maskPoolPtr != nil {
			releaseBoolMask(maskPoolPtr, mask, len(text))
		}
	}()
	fmEnd := -1
	var out strings.Builder
	out.Grow(len(text))
	budget := jsonDocScanBudget(len(text))
	inFence := false
	i := 0
	for i < len(text) {
		lineEnd := strings.IndexByte(text[i:], '\n')
		hasNewline := lineEnd >= 0
		var lineSlice string
		var nextLine int
		if hasNewline {
			lineSlice = text[i : i+lineEnd]
			nextLine = i + lineEnd + 1
		} else {
			lineSlice = text[i:]
			nextLine = len(text)
		}

		trimmedLine := strings.TrimSpace(strings.TrimSuffix(lineSlice, "\r"))
		if strings.HasPrefix(trimmedLine, "```") || strings.HasPrefix(trimmedLine, "~~~") {
			inFence = !inFence
			out.WriteString(lineSlice)
			if hasNewline {
				out.WriteByte('\n')
			}
			i = nextLine
			continue
		}

		if !inFence && budget > 0 {
			ws := 0
			for ws < len(lineSlice) && (lineSlice[ws] == ' ' || lineSlice[ws] == '\t') {
				ws++
			}
			if ws < len(lineSlice) && (lineSlice[ws] == '{' || lineSlice[ws] == '[') {
				// Lazily build the protection mask only when a line actually starts a candidate JSON block.
				if mask == nil {
					var maskBuf []bool
					maskPoolPtr, maskBuf = acquireBoolMask(len(text))
					mask, _, fmEnd = buildLocalProtectionAndCodeMasksInto(text, false, maskBuf, nil)
				}
				if i >= fmEnd && !mask[i] && !mask[i+ws] {
					jsonStart := i + ws
					jsonEnd, steps, ok, onlyOpenPrefix := scanBalancedJSONEndBudgetDepth(text, jsonStart, budget)
					budget -= steps
					if ok {
						after := jsonEnd
						for after < len(text) && (text[after] == ' ' || text[after] == '\t') {
							after++
						}
						atLineEnd := after == len(text) || text[after] == '\n' || (text[after] == '\r' && after+1 < len(text) && text[after+1] == '\n')
						candidate := text[jsonStart:jsonEnd]
						if atLineEnd && strings.Contains(candidate, "\n") {
							var compact bytes.Buffer
							if err := json.Compact(&compact, []byte(candidate)); err == nil && compact.Len() < len(candidate) {
								out.WriteString(lineSlice[:ws])
								out.Write(compact.Bytes())
								if after < len(text) {
									if text[after] == '\r' && after+1 < len(text) && text[after+1] == '\n' {
										out.WriteString("\r\n")
										after += 2
									} else if text[after] == '\n' {
										out.WriteByte('\n')
										after++
									}
								}
								i = after
								continue
							}
						}
					} else if onlyOpenPrefix && steps > 1 {
						targetLineStart := jsonStart + steps - 1
						for targetLineStart > i && text[targetLineStart-1] != '\n' {
							targetLineStart--
						}
						if targetLineStart > i {
							out.WriteString(text[i:targetLineStart])
							i = targetLineStart
							continue
						}
					}
				}
			}
		}

		out.WriteString(lineSlice)
		if hasNewline {
			out.WriteByte('\n')
		}
		i = nextLine
	}
	return out.String()
}

func scanBalancedJSONEnd(text string, start int) (int, bool) {
	end, _, ok := scanBalancedJSONEndBudget(text, start, maxInlineJSONSpanBytes)
	return end, ok
}

func scanBalancedJSONEndBudget(text string, start, maxSteps int) (int, int, bool) {
	end, steps, ok, _ := scanBalancedJSONEndBudgetStatus(text, start, maxSteps)
	return end, steps, ok
}

func scanBalancedJSONEndBudgetDepth(text string, start, maxSteps int) (int, int, bool, bool) {
	end, steps, ok, _, onlyOpenPrefix := scanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
	return end, steps, ok, onlyOpenPrefix
}

func scanBalancedJSONEndBudgetStatus(text string, start, maxSteps int) (int, int, bool, bool) {
	end, steps, ok, limitHit, _ := scanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
	return end, steps, ok, limitHit
}

func scanBalancedJSONEndBudgetStatusEx(text string, start, maxSteps int) (int, int, bool, bool, bool) {
	if start >= len(text) || (text[start] != '{' && text[start] != '[') {
		return 0, 0, false, false, false
	}
	if maxSteps <= 0 {
		return 0, 0, false, true, false
	}
	limit := len(text)
	truncatedByCap := false
	if start+maxInlineJSONSpanBytes < limit {
		limit = start + maxInlineJSONSpanBytes
		truncatedByCap = true
	}
	if start+maxSteps < limit {
		limit = start + maxSteps
		truncatedByCap = true
	}
	var stackBuf [maxJSONScanDepth]byte
	stack := stackBuf[:0]
	inString := false
	escaped := false
	onlyOpenPrefix := true
	steps := 0
	for i := start; i < limit; i++ {
		steps++
		b := text[i]
		if inString {
			onlyOpenPrefix = false
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			onlyOpenPrefix = false
			inString = true
		case '{':
			if len(stack) >= maxJSONScanDepth {
				return 0, steps, false, true, onlyOpenPrefix
			}
			stack = append(stack, '}')
		case '[':
			if len(stack) >= maxJSONScanDepth {
				return 0, steps, false, true, onlyOpenPrefix
			}
			stack = append(stack, ']')
		case '}', ']':
			onlyOpenPrefix = false
			if len(stack) == 0 || stack[len(stack)-1] != b {
				return 0, steps, false, false, false
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, steps, true, false, false
			}
		case ' ', '\t', '\r', '\n':
		default:
			onlyOpenPrefix = false
		}
	}
	return 0, steps, false, truncatedByCap, false
}

func stripANSIBaselineForToolResult(original string) string {
	if strings.IndexByte(original, '\x1b') < 0 {
		return original
	}
	noCSI := stripANSICSI(original)
	if !strings.Contains(noCSI, "\x1b]") {
		return noCSI
	}
	return localANSIOSCRE.ReplaceAllStringFunc(noCSI, func(seq string) string {
		if urls := localURLRE.FindAllString(seq, -1); len(urls) > 0 {
			return " " + strings.Join(urls, " ") + " "
		}
		return ""
	})
}

func tryToolResultCandidate(baseline, original, work string, counter TokenCounterFunc, origTokens int, requiredKeywords []string) (string, int, bool) {
	if cand, _, compTok, changed := localCompressDeterministic(work, counter, requiredKeywords); changed && compTok < origTokens {
		if work == baseline || len(verification.CheckDeterministicInvariants(baseline, cand, requiredKeywords)) == 0 {
			return cand, compTok, true
		}
	}
	if work != original && strings.TrimSpace(work) != "" {
		if afterTok, mErr := counter(work); mErr == nil && afterTok < origTokens {
			if len(verification.CheckDeterministicInvariants(baseline, work, requiredKeywords)) == 0 {
				return work, afterTok, true
			}
		}
	}
	return "", 0, false
}

func isBannerGlyph(r rune) bool {
	switch r {
	case '=', '-', '*', '_', '~', '─', '═', '━':
		return true
	default:
		return false
	}
}

func isPureBannerLine(trimmed string) bool {
	if utf8.RuneCountInString(trimmed) < 8 {
		return false
	}
	var first rune
	for i, r := range trimmed {
		if i == 0 {
			if !isBannerGlyph(r) {
				return false
			}
			first = r
			continue
		}
		if r != first {
			return false
		}
	}
	return true
}

func shortenBannerLine(trimmed, prevTrimmed string) (string, bool) {
	if isPureBannerLine(trimmed) {
		r, _ := utf8.DecodeRuneInString(trimmed)
		if (r == '=' || r == '-') && prevTrimmed != "" && !isPureBannerLine(prevTrimmed) {
			return trimmed, false // Preserve Setext heading underlines.
		}
		return strings.Repeat(string(r), 3), true
	}
	firstRune, _ := utf8.DecodeRuneInString(trimmed)
	if !isBannerGlyph(firstRune) {
		return trimmed, false
	}
	leftBytes, leftRunes := 0, 0
	for leftBytes < len(trimmed) {
		r, w := utf8.DecodeRuneInString(trimmed[leftBytes:])
		if r != firstRune {
			break
		}
		leftBytes += w
		leftRunes++
	}
	rightStart, rightRunes := len(trimmed), 0
	for rightStart > leftBytes {
		r, w := utf8.DecodeLastRuneInString(trimmed[leftBytes:rightStart])
		if r != firstRune {
			break
		}
		rightStart -= w
		rightRunes++
	}
	if leftRunes < 6 || rightRunes < 6 {
		return trimmed, false
	}
	middle := strings.TrimSpace(trimmed[leftBytes:rightStart])
	if middle == "" || strings.Contains(middle, "\n") {
		return trimmed, false
	}
	bar := strings.Repeat(string(firstRune), 3)
	return bar + " " + middle + " " + bar, true
}

func hasCandidateBannerLine(text string) bool {
	if len(text) < 4 {
		return false
	}
	var prev byte
	run := 0
	symCount := 0
	boxE2Count := 0
	for i := 0; i < len(text); i++ {
		b := text[i]
		if b == '\n' {
			prev = 0
			run = 0
			symCount = 0
			boxE2Count = 0
			continue
		}
		if b == 0xE2 {
			boxE2Count++
			if boxE2Count >= 3 {
				return true
			}
		}
		switch b {
		case '-', '=', '_', '*', '~', '#', '+':
			symCount++
			if symCount >= 6 {
				return true
			}
			if b == prev {
				run++
				if run >= 3 {
					return true
				}
			} else {
				prev = b
				run = 1
			}
		case '.', '|':
			if b == prev {
				run++
				if run >= 3 {
					return true
				}
			} else {
				prev = b
				run = 1
			}
		default:
			prev = 0
			run = 0
		}
	}
	return false
}

// compactDecorativeBannerLines shortens long divider bars and test-runner banners
// outside YAML frontmatter and Markdown code fences while preserving Setext headings.
func compactDecorativeBannerLines(text string) string {
	if !hasCandidateBannerLine(text) {
		return text
	}
	codeMask, fmEnd := findCodeAndFrontmatterMasks(text)
	rawLines := strings.Split(text, "\n")
	out := make([]string, len(rawLines))
	offset, prevTrimmed, changed := 0, "", false
	for i, rawLine := range rawLines {
		lineLen := len(rawLine)
		trimmedCR := strings.TrimSuffix(rawLine, "\r")
		cr := ""
		if len(trimmedCR) != len(rawLine) {
			cr = "\r"
		}
		trimmed := strings.TrimSpace(trimmedCR)
		inProtected := offset < fmEnd || (offset < len(codeMask) && codeMask[offset])
		if inProtected || trimmed == "" {
			out[i] = rawLine
			prevTrimmed = trimmed
			offset += lineLen + 1
			continue
		}
		lead := 0
		for lead < len(trimmedCR) && (trimmedCR[lead] == ' ' || trimmedCR[lead] == '\t') {
			lead++
		}
		if shortened, ok := shortenBannerLine(trimmed, prevTrimmed); ok && len(shortened) < len(trimmed) {
			out[i] = trimmedCR[:lead] + shortened + cr
			changed = true
		} else {
			out[i] = rawLine
		}
		prevTrimmed = trimmed
		offset += lineLen + 1
	}
	if !changed {
		return text
	}
	return strings.Join(out, "\n")
}

func compactWideSpacesInLine(line string, lineCodeMask []bool) (string, bool) {
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	if lead >= len(line) {
		return line, false
	}
	rest := line[lead:]
	var lsNameStart int
	isLsLine := false
	if isLsLongEntryPrefix(rest) {
		if ent, ok := parseLsLongEntry(rest); ok {
			isLsLine = true
			lsNameStart = ent.nameStart
		}
	}
	if !isLsLine && !strings.Contains(rest, "   ") {
		return line, false
	}
	// Protect bytes masked by fenced/inline code as well as line-local inline code and balanced quotes.
	protected := make([]bool, len(rest))
	for i := 0; i < len(rest); i++ {
		if (lead+i < len(lineCodeMask) && lineCodeMask[lead+i]) || (isLsLine && i >= lsNameStart) {
			protected[i] = true
		}
	}
	for i := 0; i < len(rest); {
		ch := rest[i]
		if ch == '`' {
			end := i + 1
			for end < len(rest) && rest[end] != '`' {
				end++
			}
			if end < len(rest) {
				end++
			}
			for k := i; k < end; k++ {
				protected[k] = true
			}
			i = end
			continue
		}
		if ch == '"' || (ch == '\'' && (i == 0 || !verification.IsASCIIIdentifier(rest[i-1]))) {
			quote, end, escaped := ch, i+1, false
			for end < len(rest) {
				if escaped {
					escaped = false
					end++
					continue
				}
				if rest[end] == '\\' {
					escaped = true
					end++
					continue
				}
				if rest[end] == quote {
					end++
					break
				}
				end++
			}
			for k := i; k < end; k++ {
				protected[k] = true
			}
			i = end
			continue
		}
		i++
	}
	var b strings.Builder
	b.Grow(len(line))
	b.WriteString(line[:lead])
	changed := false
	minRun := 3
	repSpaces := "  "
	if isLsLine {
		minRun = 2
		repSpaces = " "
	}
	for i := 0; i < len(rest); {
		if rest[i] == ' ' && !protected[i] {
			j := i
			for j < len(rest) && rest[j] == ' ' && !protected[j] {
				j++
			}
			if j-i >= minRun {
				b.WriteString(repSpaces)
				changed = true
			} else {
				b.WriteString(rest[i:j])
			}
			i = j
			continue
		}
		b.WriteByte(rest[i])
		i++
	}
	if !changed {
		return line, false
	}
	return b.String(), true
}

// compactWideAlignedColumns collapses horizontal alignment padding (>= 3 spaces)
// outside code fences and inline quoted/backtick spans down to 2 spaces.
func compactWideAlignedColumns(text string) string {
	if !strings.Contains(text, "   ") {
		return text
	}
	codeMask, fmEnd := findCodeAndFrontmatterMasks(text)
	markIndentedCodeBlocks(text, codeMask)
	rawLines := strings.Split(text, "\n")
	out := make([]string, len(rawLines))
	offset, changed := 0, false
	for i, rawLine := range rawLines {
		lineLen := len(rawLine)
		if offset < fmEnd {
			out[i] = rawLine
			offset += lineLen + 1
			continue
		}
		trimmedCR := strings.TrimSuffix(rawLine, "\r")
		cr := ""
		if len(trimmedCR) != len(rawLine) {
			cr = "\r"
		}
		var lineMask []bool
		if offset < len(codeMask) {
			maskEnd := offset + len(trimmedCR)
			if maskEnd > len(codeMask) {
				maskEnd = len(codeMask)
			}
			lineMask = codeMask[offset:maskEnd]
		}
		if compacted, ok := compactWideSpacesInLine(trimmedCR, lineMask); ok {
			out[i] = compacted + cr
			changed = true
		} else {
			out[i] = rawLine
		}
		offset += lineLen + 1
	}
	if !changed {
		return text
	}
	return strings.Join(out, "\n")
}

func hasConsecutiveRepeatedLines(text string) bool {
	if !strings.Contains(text, "\n") {
		return false
	}
	prev := ""
	run := 0
	start := 0
	for start <= len(text) {
		relEnd := strings.IndexByte(text[start:], '\n')
		var raw string
		if relEnd < 0 {
			raw = text[start:]
			start = len(text) + 1
		} else {
			raw = text[start : start+relEnd]
			start += relEnd + 1
		}
		trimmedCR := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(trimmedCR) == "" {
			prev = ""
			run = 0
			continue
		}
		if trimmedCR == prev {
			run++
			if run >= 3 || (run == 2 && len(strings.TrimSpace(trimmedCR)) >= 48) {
				return true
			}
		} else {
			prev = trimmedCR
			run = 1
		}
	}
	return false
}

// Require an explicit diagnostic/log severity tag (optionally preceded by a
// whitespace-separated timestamp) so structured CSV/TSV rows beginning with
// bare timestamps like "12:00:00,alpha,ok" are never misclassified as logs.
var foldableRepeatedLogLineRE = regexp.MustCompile(`(?i)^(?:(?:\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?|\d{2}:\d{2}:\d{2}(?:[.,]\d+)?)[ \t]+)?(?:\[(?:INFO|WARN|WARNING|ERROR|ERR|DEBUG|TRACE|NOTICE|FATAL|DEPRECATION|RETRY|SKIP|PASS|FAIL|OK)\b|(?:DEPRECATION\s+WARNING|WARNING|WARN|ERROR|INFO|DEBUG|TRACE|NOTICE|FATAL|RETRYING|RETRY|SKIPPED|PASSED|FAILED)(?:[ \t]*[:!\-]|[ \t]+\S))`)

func isFoldableRepeatedLogLine(trimmed string) bool {
	return foldableRepeatedLogLineRE.MatchString(trimmed)
}

// collapseRepeatedToolLines folds >= 3 consecutive identical non-empty diagnostic/log
// lines (or >= 2 when the trimmed line is >= 48 bytes; exact original text and indentation,
// outside YAML frontmatter, protected masks, and 4-space indented code blocks) into the
// first line plus an explicit repeat marker.
func collapseRepeatedToolLines(text string) string {
	if !hasConsecutiveRepeatedLines(text) {
		return text
	}
	mask := buildLocalProtectionMask(text)
	fmEnd := frontmatterEndOffset(text)
	rawLines := strings.Split(text, "\n")
	if len(rawLines) < 2 {
		return text
	}
	offsets := make([]int, len(rawLines))
	pos := 0
	for i, ln := range rawLines {
		offsets[i] = pos
		pos += len(ln) + 1
	}
	lineEligible := func(idx int) (string, string, string, bool) {
		off := offsets[idx]
		raw := rawLines[idx]
		trimmedCR := strings.TrimSuffix(raw, "\r")
		if off < fmEnd || !isUnmaskedRange(mask, off, off+len(trimmedCR)) {
			return "", "", "", false
		}
		if hasMarkdownIndentedCodePrefix(trimmedCR) {
			return "", "", "", false
		}
		cr := ""
		if len(trimmedCR) != len(raw) {
			cr = "\r"
		}
		trimmed := strings.TrimSpace(trimmedCR)
		if trimmed == "" || !isFoldableRepeatedLogLine(trimmed) {
			return "", "", "", false
		}
		lead := 0
		for lead < len(trimmedCR) && (trimmedCR[lead] == ' ' || trimmedCR[lead] == '\t') {
			lead++
		}
		return trimmedCR, trimmedCR[:lead], cr, true
	}

	out := make([]string, 0, len(rawLines))
	changed := false
	for i := 0; i < len(rawLines); {
		exactLine, indent, cr, ok := lineEligible(i)
		if !ok {
			out = append(out, rawLines[i])
			i++
			continue
		}
		j := i + 1
		for j < len(rawLines) {
			nextLine, _, _, nextOK := lineEligible(j)
			if !nextOK || nextLine != exactLine {
				break
			}
			j++
		}
		if runLen := j - i; runLen >= 3 || (runLen == 2 && len(strings.TrimSpace(exactLine)) >= 48) {
			out = append(out, rawLines[i], fmt.Sprintf("%s[... repeated %d more times]%s", indent, runLen-1, cr))
			changed = true
			i = j
			continue
		}
		for k := i; k < j; k++ {
			out = append(out, rawLines[k])
		}
		i = j
	}
	if !changed {
		return text
	}
	return strings.Join(out, "\n")
}

// localCompressToolResult cleans historical tool/function output without LLM calls:
// strips ANSI CSI/OSC escape codes, collapses CR progress frames, compacts embedded JSON,
// folds decorative banners / wide aligned columns / repeated lines, or runs Tier-0 deterministic
// markdown cleanup while enforcing deterministic invariants.
func localCompressToolResult(original string, countTokens TokenCounterFunc, requiredKeywords []string) (string, int, int, bool) {
	counter := resolveTokenCounter(countTokens)
	origTok, err := counter(original)
	if err != nil || strings.TrimSpace(original) == "" {
		return original, 0, 0, false
	}
	feats := ScanTextFeatures(original)
	baseline := original
	cleanedANSI := original
	if feats.Mask&FeatANSI != 0 {
		baseline = stripANSIBaselineForToolResult(original)
		cleanedANSI = baseline
		if strings.Contains(original, "\x1b]") {
			cleanedANSI = stripANSICSI(stripANSIOSC(original))
		}
	}
	afterCR := cleanedANSI
	if feats.Mask&FeatCR != 0 {
		afterCR = resolveTerminalCRProgress(cleanedANSI)
	}
	withCR := afterCR
	if feats.Mask&FeatJSONBrace != 0 && feats.LineCount > 1 {
		withCR = compactEmbeddedJSONBlocks(afterCR)
	}
	bannerFree := withCR
	if feats.Mask&FeatBannerPunct != 0 {
		bannerFree = compactDecorativeBannerLines(withCR)
	}
	enhanced := compactWideAlignedColumns(collapseRepeatedToolLines(bannerFree))
	if enhanced != withCR {
		if cand, compTok, ok := tryToolResultCandidate(baseline, original, enhanced, counter, origTok, requiredKeywords); ok {
			return cand, origTok, compTok, true
		}
	}
	if cand, compTok, ok := tryToolResultCandidate(baseline, original, withCR, counter, origTok, requiredKeywords); ok {
		return cand, origTok, compTok, true
	}
	if afterCR != cleanedANSI {
		withoutCR := compactEmbeddedJSONBlocks(cleanedANSI)
		if withoutCR != withCR {
			if cand, compTok, ok := tryToolResultCandidate(baseline, original, withoutCR, counter, origTok, requiredKeywords); ok {
				return cand, origTok, compTok, true
			}
		}
	}
	return original, origTok, origTok, false
}

var (
	schemaChildMapKeys          = []string{"properties", "patternProperties", "dependentSchemas", "$defs", "definitions"}
	schemaChildListKeys         = []string{"prefixItems", "anyOf", "oneOf", "allOf"}
	prunableFalseBoolSchemaKeys = []string{"deprecated", "readOnly", "writeOnly", "uniqueItems", "nullable", "exclusiveMinimum", "exclusiveMaximum"}
	prunableEmptyMapSchemaKeys  = []string{"$defs", "definitions", "patternProperties", "dependentSchemas", "dependencies"}
	prunableZeroIntSchemaKeys   = []string{"minLength", "minItems", "minProperties"}
)

func isJSONZeroInt(v any) bool {
	switch n := v.(type) {
	case int:
		return n == 0
	case int64:
		return n == 0
	case float64:
		return n == 0
	case json.Number:
		if iv, err := n.Int64(); err == nil {
			return iv == 0
		}
		if fv, err := n.Float64(); err == nil {
			return fv == 0
		}
		return false
	default:
		return false
	}
}

func visitSchemaChildren(node map[string]any, stopOnFirst bool, visit func(child map[string]any, propKey string) bool) bool {
	matched := false
	check := func(child map[string]any, key string) bool {
		if child != nil && visit(child, key) {
			matched = true
			return stopOnFirst
		}
		return false
	}
	for _, mapKey := range schemaChildMapKeys {
		if m, ok := node[mapKey].(map[string]any); ok {
			for k, rawChild := range m {
				if child, ok := rawChild.(map[string]any); ok && check(child, k) {
					return true
				}
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok && check(items, "") {
		return true
	}
	if addl, ok := node["additionalProperties"].(map[string]any); ok && check(addl, "") {
		return true
	}
	for _, listKey := range schemaChildListKeys {
		if list, ok := node[listKey].([]any); ok {
			for _, rawItem := range list {
				if itemMap, ok := rawItem.(map[string]any); ok && check(itemMap, "") {
					return true
				}
			}
		}
	}
	return matched
}

// hasPrunableJSONSchema checks without mutation whether any subtree up to
// maxSchemaTraversalDepth contains prunable schema boilerplate.
func hasPrunableJSONSchema(schema map[string]any) bool {
	return hasPrunableJSONSchemaNodeWithStrict(schema, "", 0, false, false)
}

func hasPrunableJSONSchemaWithOptions(schema map[string]any, compactDescs bool) bool {
	return hasPrunableJSONSchemaNodeWithStrict(schema, "", 0, compactDescs, false)
}

// HasPrunableJSONSchemaWithStrict reports whether schema contains prunable
// zero-semantics boilerplate keys, preserving "required": [] when strict is
// true (or when any ancestor/node sets "strict": true).
func HasPrunableJSONSchemaWithStrict(schema map[string]any, compactDescs, strict bool) bool {
	return hasPrunableJSONSchemaNodeWithStrict(schema, "", 0, compactDescs, strict)
}

func hasPrunableJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	return hasPrunableJSONSchemaNodeWithStrict(node, propKey, depth, false, false)
}

func hasPrunableJSONSchemaNodeWithOptions(node map[string]any, propKey string, depth int, compactDescs bool) bool {
	return hasPrunableJSONSchemaNodeWithStrict(node, propKey, depth, compactDescs, false)
}

func hasPrunableJSONSchemaNodeWithStrict(node map[string]any, propKey string, depth int, compactDescs, strict bool) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
	}
	if isStrict, ok := node["strict"].(bool); ok && isStrict {
		strict = true
	}
	if desc, ok := node["description"].(string); ok {
		if strings.TrimSpace(desc) == "" {
			return true
		}
		if compactDescs {
			if _, changed := localCompactToolDescription(desc); changed {
				return true
			}
		}
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		return true
	}
	if title, ok := node["title"].(string); ok && strings.TrimSpace(title) == "" {
		return true
	}
	if format, ok := node["format"].(string); ok && strings.TrimSpace(format) == "" {
		return true
	}
	if !strict {
		if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
			return true
		}
	}
	if allOf, ok := node["allOf"].([]any); ok && len(allOf) == 0 {
		return true
	}
	for _, boolKey := range prunableFalseBoolSchemaKeys {
		if v, ok := node[boolKey].(bool); ok && !v {
			return true
		}
	}
	for _, intKey := range prunableZeroIntSchemaKeys {
		if isJSONZeroInt(node[intKey]) {
			return true
		}
	}
	for _, mapKey := range prunableEmptyMapSchemaKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) == 0 {
			return true
		}
	}
	if comment, ok := node["$comment"].(string); ok && strings.TrimSpace(comment) == "" {
		return true
	}
	return visitSchemaChildren(node, true, func(child map[string]any, key string) bool {
		return hasPrunableJSONSchemaNodeWithStrict(child, key, depth+1, compactDescs, strict)
	})
}

// compactJSONSchemaLossless prunes strictly zero-semantics schema boilerplate (empty
// descriptions, empty examples arrays, empty titles/formats, empty required/allOf arrays,
// false-default flags like deprecated/readOnly/writeOnly/uniqueItems/nullable/exclusive*,
// zero-default minLength/minItems/minProperties, empty $defs/definitions/patternProperties/
// dependentSchemas/dependencies maps, and empty $comment) while preserving $schema
// dialect URIs, additionalProperties booleans, non-empty $comment guidance, and
// "required": [] under strict mode ("strict": true).
func compactJSONSchemaLossless(schema map[string]any) bool {
	return compactJSONSchemaNodeWithStrict(schema, "", 0, false, false)
}

func compactJSONSchemaLosslessWithOptions(schema map[string]any, compactDescs bool) bool {
	return compactJSONSchemaNodeWithStrict(schema, "", 0, compactDescs, false)
}

// CompactJSONSchemaLosslessWithStrict prunes zero-semantics schema boilerplate in place
// while preserving "required": [] whenever strict is true (or when any ancestor/node sets
// "strict": true).
func CompactJSONSchemaLosslessWithStrict(schema map[string]any, compactDescs, strict bool) bool {
	return compactJSONSchemaNodeWithStrict(schema, "", 0, compactDescs, strict)
}

func compactJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	return compactJSONSchemaNodeWithStrict(node, propKey, depth, false, false)
}

func compactJSONSchemaNodeWithOptions(node map[string]any, propKey string, depth int, compactDescs bool) bool {
	return compactJSONSchemaNodeWithStrict(node, propKey, depth, compactDescs, false)
}

func compactJSONSchemaNodeWithStrict(node map[string]any, propKey string, depth int, compactDescs, strict bool) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
	}
	if isStrict, ok := node["strict"].(bool); ok && isStrict {
		strict = true
	}
	mutated := false
	if desc, ok := node["description"].(string); ok {
		if strings.TrimSpace(desc) == "" {
			delete(node, "description")
			mutated = true
		} else if compactDescs {
			if trimmed, changed := localCompactToolDescription(desc); changed {
				node["description"] = trimmed
				mutated = true
			}
		}
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		delete(node, "examples")
		mutated = true
	}
	if title, ok := node["title"].(string); ok && strings.TrimSpace(title) == "" {
		delete(node, "title")
		mutated = true
	}
	if format, ok := node["format"].(string); ok && strings.TrimSpace(format) == "" {
		delete(node, "format")
		mutated = true
	}
	if !strict {
		if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
			delete(node, "required")
			mutated = true
		}
	}
	if allOf, ok := node["allOf"].([]any); ok && len(allOf) == 0 {
		delete(node, "allOf")
		mutated = true
	}
	for _, boolKey := range prunableFalseBoolSchemaKeys {
		if v, ok := node[boolKey].(bool); ok && !v {
			delete(node, boolKey)
			mutated = true
		}
	}
	for _, intKey := range prunableZeroIntSchemaKeys {
		if isJSONZeroInt(node[intKey]) {
			delete(node, intKey)
			mutated = true
		}
	}
	for _, mapKey := range prunableEmptyMapSchemaKeys {
		if m, ok := node[mapKey].(map[string]any); ok && len(m) == 0 {
			delete(node, mapKey)
			mutated = true
		}
	}
	if comment, ok := node["$comment"].(string); ok && strings.TrimSpace(comment) == "" {
		delete(node, "$comment")
		mutated = true
	}
	if visitSchemaChildren(node, false, func(child map[string]any, key string) bool {
		return compactJSONSchemaNodeWithStrict(child, key, depth+1, compactDescs, strict)
	}) {
		mutated = true
	}
	return mutated
}

func nextNonBlankIsMaskedIndentedCode(work string, mask []bool, pos int) bool {
	for pos <= len(work) {
		relNL := strings.IndexByte(work[pos:], '\n')
		end := len(work)
		if relNL >= 0 {
			end = pos + relNL
		}
		contentEnd := end
		if contentEnd > pos && work[contentEnd-1] == '\r' && contentEnd-1 < len(mask) && !mask[contentEnd-1] {
			contentEnd--
		}
		line := work[pos:contentEnd]
		if strings.TrimSpace(line) != "" {
			return pos < len(mask) && mask[pos] && hasMarkdownIndentedCodePrefix(line)
		}
		if relNL < 0 {
			break
		}
		pos = end + 1
	}
	return false
}

// localCompactToolDescription losslessly trims redundant whitespace, blank lines,
// inline JSON whitespace, ATX heading suffixes, and safe boilerplate lead-ins/phrases
// inside tool schema descriptions while preserving code blocks, inline backticks,
// and all literal invariants.
func localCompactToolDescription(desc string) (string, bool) {
	if strings.TrimSpace(desc) == "" || strings.ContainsAny(desc, "├└│") {
		return desc, false
	}
	maskPoolPtr, maskPoolBuf := acquireBoolMask(len(desc))
	defer func() {
		releaseBoolMask(maskPoolPtr, maskPoolBuf, len(desc))
	}()
	work, mask, _ := compactInlineJSONSpansWithMaskInto(desc, maskPoolBuf)
	if mask == nil {
		mask, _, _ = buildLocalProtectionAndCodeMasksInto(work, false, maskPoolBuf, nil)
	}
	if len(mask) != len(work) {
		return desc, false
	}
	outLines := make([]string, 0, strings.Count(work, "\n")+1)
	checkedBlankRun := false
	pos := 0
	for pos <= len(work) {
		relNL := strings.IndexByte(work[pos:], '\n')
		end := len(work)
		if relNL >= 0 {
			end = pos + relNL
		}
		contentEnd := end
		if contentEnd > pos && work[contentEnd-1] == '\r' && !mask[contentEnd-1] {
			contentEnd--
		}
		lineText := work[pos:contentEnd]
		lineMask := mask[pos:contentEnd]
		nlMasked := end < len(work) && mask[end]

		if strings.TrimSpace(lineText) == "" && isUnmaskedRange(lineMask, 0, len(lineMask)) && !nlMasked {
			if !checkedBlankRun && len(outLines) > 0 && outLines[len(outLines)-1] != "" && relNL >= 0 && nextNonBlankIsMaskedIndentedCode(work, mask, end+1) {
				outLines = append(outLines, "")
			}
			checkedBlankRun = true
			if relNL < 0 {
				break
			}
			pos = end + 1
			continue
		}
		checkedBlankRun = false

		tEnd := len(lineText)
		for tEnd > 0 && (lineText[tEnd-1] == ' ' || lineText[tEnd-1] == '\t' || lineText[tEnd-1] == '\r') && !lineMask[tEnd-1] {
			tEnd--
		}
		lineText = lineText[:tEnd]
		lineMask = lineMask[:tEnd]

		lead := 0
		for lead < len(lineText) && (lineText[lead] == ' ' || lineText[lead] == '\t' || lineText[lead] == '\r') && !lineMask[lead] {
			lead++
		}
		if lead > 0 && listPrefixLen(lineText[lead:]) == 0 {
			lineText = lineText[lead:]
			lineMask = lineMask[lead:]
		}

		formatted := compactUnmaskedATXHeading(lineText, lineMask)
		if len(formatted) != len(lineText) {
			lineMask = lineMask[:len(formatted)]
		}
		collapsed, collapsedMask := collapseUnmaskedInlineSpacesWithMask(formatted, lineMask)
		cleaned, cleanedMask := stripUnmaskedBoilerplateWithMask(collapsed, collapsedMask)
		if cleaned != collapsed {
			reformatted := compactUnmaskedATXHeading(cleaned, cleanedMask)
			if len(reformatted) != len(cleaned) {
				cleanedMask = cleanedMask[:len(reformatted)]
			}
			cleaned = reformatted
		}
		cEnd := len(cleaned)
		for cEnd > 0 && (cleaned[cEnd-1] == ' ' || cleaned[cEnd-1] == '\t' || cleaned[cEnd-1] == '\r') && cEnd <= len(cleanedMask) && !cleanedMask[cEnd-1] {
			cEnd--
		}
		cleaned = cleaned[:cEnd]
		outLines = append(outLines, cleaned)

		if relNL < 0 {
			break
		}
		pos = end + 1
	}
	for len(outLines) > 0 && outLines[len(outLines)-1] == "" {
		outLines = outLines[:len(outLines)-1]
	}
	out := strings.Join(outLines, "\n")
	if out == "" || out == desc {
		return desc, false
	}
	if len(verification.CheckDeterministicInvariants(desc, out, nil)) > 0 {
		return desc, false
	}
	return out, true
}

func normalizeCompileStrategy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "local", "deep":
		return strings.ToLower(strings.TrimSpace(raw))
	case "local_fast":
		return "local"
	default:
		return ""
	}
}

func validateCompileStrategy(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "local", "local_fast", "deep":
		return nil
	default:
		return fmt.Errorf("未知编译策略 %q；仅支持 auto / local / local_fast / deep", raw)
	}
}

const maxSchemaTraversalDepth = 16

func markMaskSpan(mask []bool, start, end int) {
	if start < 0 {
		start = 0
	}
	if end > len(mask) {
		end = len(mask)
	}
	for i := start; i < end; i++ {
		mask[i] = true
	}
}

func maskHasAnyTrue(mask []bool, start, end int) bool {
	if start < 0 {
		start = 0
	}
	if end > len(mask) {
		end = len(mask)
	}
	for i := start; i < end; i++ {
		if mask[i] {
			return true
		}
	}
	return false
}

func findCodeAndFrontmatterMasks(text string) (codeMask []bool, fmEnd int) {
	codeMask = make([]bool, len(text))
	fmEnd = frontmatterEndOffset(text)
	for _, code := range verification.CodeLiterals(text) {
		markMaskSpan(codeMask, code.Start, code.End)
	}
	for _, fence := range verification.OutlineFenceRE.FindAllStringIndex(text, -1) {
		opener := fence[0]
		for opener < fence[1] && text[opener] == ' ' {
			opener++
		}
		if opener < len(codeMask) && !codeMask[opener] {
			markMaskSpan(codeMask, fence[0], len(text))
			break
		}
	}
	return codeMask, fmEnd
}

func findValidJSONSpansOutsideFences(text string, skipMask, codeMask []bool, fmEnd int) [][2]int {
	if !strings.Contains(text, "{") && !strings.Contains(text, "[") {
		return nil
	}
	var spans [][2]int
	budget := jsonDocScanBudget(len(text))
	for i := 0; i < len(text); {
		if i < fmEnd {
			i = fmEnd
			continue
		}
		if skipMask != nil && i < len(skipMask) && skipMask[i] {
			i++
			continue
		}
		b := text[i]
		if b != '{' && b != '[' {
			i++
			continue
		}
		if budget <= 0 {
			break
		}
		end, steps, ok, onlyOpenPrefix := scanBalancedJSONEndBudgetDepth(text, i, budget)
		budget -= steps
		if !ok {
			if onlyOpenPrefix && steps > 1 {
				i += steps - 1
			} else {
				i++
			}
			continue
		}
		if end-i < 4 || maskHasAnyTrue(codeMask, i, end) {
			i++
			continue
		}
		cand := text[i:end]
		looksStructural := (b == '{' && strings.Contains(cand, ":")) ||
			(b == '[' && (strings.Contains(cand, ",") || strings.Contains(cand, `"`)))
		if looksStructural && json.Valid([]byte(cand)) {
			spans = append(spans, [2]int{i, end})
			i = end
			continue
		}
		i++
	}
	return spans
}
