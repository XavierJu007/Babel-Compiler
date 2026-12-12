package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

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
	mask, codeMask = outlineLiteralMaskWithCode(text, wantCodeMask)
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
		if body[i] == '|' && !bodyMask[i] && (i == 0 || body[i-1] != '\\') {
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

func compactInlineJSONSpansWithMaskDiff(text string) (string, []bool, bool, string, string) {
	return compactInlineJSONSpansWithMaskDiffCore(text, true, true)
}

func compactInlineJSONSpansWithMaskDiffCore(text string, wantMask, wantDiff bool) (string, []bool, bool, string, string) {
	if !strings.Contains(text, "{") && !strings.Contains(text, "[") {
		return text, nil, false, "", ""
	}
	skipMask, codeMask, fmEnd := buildLocalProtectionAndCodeMasks(text, true)
	spans := findValidJSONSpansOutsideFences(text, skipMask, codeMask, fmEnd)
	return compactInlineJSONSpansFromPrecomputedCore(text, skipMask, spans, wantMask, wantDiff, true)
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
func localCompressDeterministic(original, encoding string, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	return localCompressDeterministicWithPrecomputed(original, encoding, requiredKeywords, 0, false, nil, 0, nil)
}

func localCompressDeterministicWithPrecomputed(original, encoding string, requiredKeywords []string, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (compressed string, origTok, compTok int, changed bool) {
	if hasPrecomputed {
		origTok = preOrigTok
	} else {
		origCount, err := measureTokens(original, encoding)
		if err != nil {
			return original, 0, 0, false
		}
		origTok = origCount.Tokens
	}

	trimmed := strings.TrimSpace(original)
	if trimmed == "" {
		return original, origTok, origTok, false
	}

	// 1) Pure JSON fast-path: minify whitespace cleanly when valid, unless the
	// document begins with a CommonMark 4-space/tab indented code block.
	first, last := trimmed[0], trimmed[len(trimmed)-1]
	if !hasMarkdownIndentedCodePrefix(firstNonBlankLine(original)) && ((first == '{' && last == '}') || (first == '[' && last == ']')) && json.Valid([]byte(trimmed)) {
		var buf bytes.Buffer
		if json.Compact(&buf, []byte(trimmed)) == nil {
			cand := buf.String()
			if cand != "" && cand != original && hasRequiredKeywordsFold(cand, requiredKeywords) {
				if after, mErr := measureTokens(cand, encoding); mErr == nil && after.Tokens < origTok {
					return cand, origTok, after.Tokens, true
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
	if hasPrecomputed {
		work, mask, _ = compactInlineJSONSpansFromPrecomputed(original, preSkipMask, preJSONSpans)
	} else {
		work, mask, _ = compactInlineJSONSpansWithMask(original)
	}
	var fmEnd int
	if mask == nil {
		mask, _, fmEnd = buildLocalProtectionAndCodeMasks(work, false)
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
		prevNonBlankWasList = listPrefixLen(lineText[lTrim:]) > 0

		// Table formatting vs ordinary inline spacing & boilerplate cleanup.
		if len(trimmedLine) >= 2 && trimmedLine[0] == '|' && trimmedLine[len(trimmedLine)-1] == '|' {
			lineText = compactMarkdownTableLine(lineText, lineMask)
		} else {
			if !wasPrevRawBlank {
				shifted, shiftedMask := compactOverIndentedListLine(lineText, lineMask)
				if shifted != lineText {
					needsFullGuard = true
				}
				lineText, lineMask = shifted, shiftedMask
			}
			formatted := compactUnmaskedATXHeading(lineText, lineMask)
			if len(formatted) != len(lineText) {
				lineMask = lineMask[:len(formatted)]
			}
			collapsed, collapsedMask := collapseUnmaskedInlineSpacesCore(formatted, lineMask, true, collapseMaskBuf)
			if collapsed != formatted {
				collapseMaskBuf = collapsedMask
			}
			lineText, _, stripMaskBuf = stripUnmaskedBoilerplateCore(collapsed, collapsedMask, false, stripMaskBuf)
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
	candidate := string(outBuf)
	if strings.TrimSpace(candidate) == "" || candidate == original {
		return original, origTok, origTok, false
	}
	if !hasRequiredKeywordsFold(candidate, requiredKeywords) {
		return original, origTok, origTok, false
	}
	afterCount, err := measureTokens(candidate, encoding)
	if err != nil || afterCount.Tokens >= origTok {
		return original, origTok, origTok, false
	}
	if needsFullGuard {
		if len(checkDeterministicInvariants(original, candidate, requiredKeywords)) > 0 {
			return original, origTok, origTok, false
		}
	} else if diffOrig.Len() > 0 {
		if len(checkDeterministicInvariants(diffOrig.String(), diffComp.String(), nil)) > 0 {
			return original, origTok, origTok, false
		}
	}
	return candidate, origTok, afterCount.Tokens, true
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
	if !strings.Contains(text, "\r") {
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
					mask = buildLocalProtectionMask(text)
					fmEnd = frontmatterEndOffset(text)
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
	if !strings.Contains(original, "\x1b") {
		return original
	}
	noCSI := localANSIEscapeRE.ReplaceAllString(original, "")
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

func tryToolResultCandidate(baseline, original, work, encoding string, origTokens int, requiredKeywords []string) (string, int, bool) {
	if cand, _, compTok, changed := localCompressDeterministic(work, encoding, requiredKeywords); changed && compTok < origTokens {
		if work == baseline || len(checkDeterministicInvariants(baseline, cand, requiredKeywords)) == 0 {
			return cand, compTok, true
		}
	}
	if work != original && strings.TrimSpace(work) != "" {
		if after, mErr := measureTokens(work, encoding); mErr == nil && after.Tokens < origTokens {
			if len(checkDeterministicInvariants(baseline, work, requiredKeywords)) == 0 {
				return work, after.Tokens, true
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
		if ch == '"' || (ch == '\'' && (i == 0 || !isASCIIIdentifier(rest[i-1]))) {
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
func localCompressToolResult(original, encoding string, requiredKeywords []string) (string, int, int, bool) {
	origCount, err := measureTokens(original, encoding)
	if err != nil || strings.TrimSpace(original) == "" {
		return original, 0, 0, false
	}
	baseline := stripANSIBaselineForToolResult(original)
	cleanedANSI := baseline
	if strings.Contains(original, "\x1b]") {
		cleanedANSI = localANSIEscapeRE.ReplaceAllString(localANSIOSCRE.ReplaceAllString(original, ""), "")
	}
	afterCR := resolveTerminalCRProgress(cleanedANSI)
	withCR := compactEmbeddedJSONBlocks(afterCR)
	enhanced := compactWideAlignedColumns(collapseRepeatedToolLines(compactDecorativeBannerLines(withCR)))
	if enhanced != withCR {
		if cand, compTok, ok := tryToolResultCandidate(baseline, original, enhanced, encoding, origCount.Tokens, requiredKeywords); ok {
			return cand, origCount.Tokens, compTok, true
		}
	}
	if cand, compTok, ok := tryToolResultCandidate(baseline, original, withCR, encoding, origCount.Tokens, requiredKeywords); ok {
		return cand, origCount.Tokens, compTok, true
	}
	if afterCR != cleanedANSI {
		withoutCR := compactEmbeddedJSONBlocks(cleanedANSI)
		if withoutCR != withCR {
			if cand, compTok, ok := tryToolResultCandidate(baseline, original, withoutCR, encoding, origCount.Tokens, requiredKeywords); ok {
				return cand, origCount.Tokens, compTok, true
			}
		}
	}
	return original, origCount.Tokens, origCount.Tokens, false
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
	return hasPrunableJSONSchemaNodeWithOptions(schema, "", 0, false)
}

func hasPrunableJSONSchemaWithOptions(schema map[string]any, compactDescs bool) bool {
	return hasPrunableJSONSchemaNodeWithOptions(schema, "", 0, compactDescs)
}

func hasPrunableJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	return hasPrunableJSONSchemaNodeWithOptions(node, propKey, depth, false)
}

func hasPrunableJSONSchemaNodeWithOptions(node map[string]any, propKey string, depth int, compactDescs bool) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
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
	if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
		return true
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
		return hasPrunableJSONSchemaNodeWithOptions(child, key, depth+1, compactDescs)
	})
}

// compactJSONSchemaLossless prunes strictly zero-semantics schema boilerplate (empty
// descriptions, empty examples arrays, empty titles/formats, empty required/allOf arrays,
// false-default flags like deprecated/readOnly/writeOnly/uniqueItems/nullable/exclusive*,
// zero-default minLength/minItems/minProperties, empty $defs/definitions/patternProperties/
// dependentSchemas/dependencies maps, and empty $comment) while preserving $schema
// dialect URIs, additionalProperties booleans, and non-empty $comment guidance.
func compactJSONSchemaLossless(schema map[string]any) bool {
	return compactJSONSchemaNodeWithOptions(schema, "", 0, false)
}

func compactJSONSchemaLosslessWithOptions(schema map[string]any, compactDescs bool) bool {
	return compactJSONSchemaNodeWithOptions(schema, "", 0, compactDescs)
}

func compactJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	return compactJSONSchemaNodeWithOptions(node, propKey, depth, false)
}

func compactJSONSchemaNodeWithOptions(node map[string]any, propKey string, depth int, compactDescs bool) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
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
	if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
		delete(node, "required")
		mutated = true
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
		return compactJSONSchemaNodeWithOptions(child, key, depth+1, compactDescs)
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
	work, mask, _ := compactInlineJSONSpansWithMask(desc)
	if mask == nil {
		mask = buildLocalProtectionMask(work)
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
	if len(checkDeterministicInvariants(desc, out, nil)) > 0 {
		return desc, false
	}
	return out, true
}

const (
	minToolResultDistillRunes       = 2000
	distillCodeHeadLines            = 15
	distillCodeTailLines            = 10
	distillCodeMaxAnchors           = 80
	distillLogHeadLines             = 20
	distillLogTailLines             = 20
	distillLogMaxDiagLines          = 60
	distillJSONArraySampleKeepTotal = 5
	distillJSONMaxKeys              = 20
	distillJSONKeepKeys             = 15
	distillJSONMaxStringRunes       = 240
	distillJSONKeepStringRunes      = 160
	distillJSONMaxDepth             = 6
)

var (
	codeStructuralRE    = regexp.MustCompile(`^\s*(?:\d+[:|]\s*)?(?:package\s+\S+|import\s+|from\s+\S+\s+import|func\s+|async\s+def\s+|def\s+|class\s+|type\s+\S+\s+(?:struct|interface|enum|=)|export\s+(?:default\s+|async\s+)?(?:function|class|const|interface|type|enum)\b|(?:pub\s+)?(?:async\s+)?fn\s+|impl\b|trait\b|enum\b|const\s+\S+\s*=|var\s+\S+\s*=|Showing lines\b|(?:mux|router|app)\.(?:Handle|HandleFunc|Get|Post|Put|Delete|Use)\b|CREATE\s+TABLE\b|##\s|//\s*---|/\*.*?\*/|<!--.*?-->|TODO\b|FIXME\b|ERROR\b|FAIL\b|PANIC\b)`)
	codeLineSyntaxRE    = regexp.MustCompile(`^\s*(?:\d+[:|]\s*)?(?:func\s+|type\s+|import\s+|package\s+|class\s+|def\s+|function\s+|export\s+|const\s+|var\s+|return\b|if\s+.*\{|\}\s*(?:else\b.*)?)`)
	distillDiagMarkerRE = regexp.MustCompile(`(?i)(?:error|fail(?:ed|ure)?|panic|fatal|warn(?:ing)?|exception|traceback|assertion|exit\s+code|status=|summary|total|passed|--- fail|^ok\t|✔|✖|CrashLoopBackOff|ImagePullBackOff|OOMKilled|Exited\s*\(|ERR_PNPM_)`)
)

func parseNumberedLineNo(line string) (int, bool) {
	i := 0
	for i < len(line) && isRE2ASCIIWhitespace(line[i]) {
		i++
	}
	start := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == start || i >= len(line) || (line[i] != ':' && line[i] != '|') {
		return 0, false
	}
	n, err := strconv.Atoi(line[start:i])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func isPythonTracebackFileLine(line string) bool {
	if len(line) < 12 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, `File "`) && strings.Contains(trimmed, `", line `)
}

func isPythonDepFrame(fileLine string) bool {
	return strings.Contains(fileLine, "site-packages") ||
		strings.Contains(fileLine, ".venv") ||
		strings.Contains(fileLine, "dist-packages") ||
		strings.Contains(fileLine, "/lib/python3.") ||
		strings.Contains(fileLine, `\lib\python3.`) ||
		strings.Contains(fileLine, "<frozen ")
}

func isPythonCaretLine(line string) bool {
	if len(line) == 0 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	hasCaret := false
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case '^':
			hasCaret = true
		case '~', ' ', '\t':
		default:
			return false
		}
	}
	return hasCaret
}

func looksLikeCodeToolOutput(cleaned string) bool {
	if strings.Count(cleaned, "\n") < 29 {
		return false
	}
	numberedCount := 0
	codeSyntaxCount := 0
	hasTracebackHeader := false
	pyFrameCount := 0
	jsFrameCount := 0
	goPanicCount := 0
	compilerDiagCount := 0
	pos := 0
	for lineNo := 0; lineNo < 200 && pos <= len(cleaned); lineNo++ {
		relNL := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if relNL >= 0 {
			end = pos + relNL
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Traceback (most recent call last):") {
			hasTracebackHeader = true
		}
		if isPythonTracebackFileLine(line) {
			pyFrameCount++
		}
		if isJSStackFrameLine(line) {
			jsFrameCount++
		}
		if strings.HasPrefix(trimmed, "panic:") || (strings.HasPrefix(trimmed, "goroutine ") && strings.Contains(trimmed, "]:")) {
			goPanicCount++
		}
		if _, _, _, _, ok := parseCompilerDiagLine(line); ok {
			compilerDiagCount++
		} else if _, _, ok := parseRustArrowLocation(line); ok {
			compilerDiagCount++
		}
		if lineNo < 120 && numberedCount < 8 && codeSyntaxCount < 3 {
			if _, ok := parseNumberedLineNo(line); ok {
				numberedCount++
			}
			if codeLineSyntaxRE.MatchString(line) {
				codeSyntaxCount++
			}
		}
		if relNL < 0 {
			break
		}
		pos = end + 1
	}
	if (hasTracebackHeader && pyFrameCount >= 1) || pyFrameCount >= 2 || jsFrameCount >= 4 || goPanicCount >= 1 || compilerDiagCount >= 3 {
		return false
	}
	return numberedCount >= 8 || codeSyntaxCount >= 3
}

func isBabelOmittedJSONMarker(val any) bool {
	m, ok := val.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	_, has := m["_babel_omitted_items"]
	return has
}

func jsonNumberFloat(val any) (float64, bool) {
	switch n := val.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func isNonEmptyJSONErrVal(val any) bool {
	switch v := val.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		s := strings.TrimSpace(v)
		return s != "" && !strings.EqualFold(s, "none") && !strings.EqualFold(s, "null") && !strings.EqualFold(s, "nil") && !strings.EqualFold(s, "ok")
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		if f, ok := jsonNumberFloat(val); ok {
			return f != 0
		}
		return true
	}
}

func isAnomalousJSONLevel(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "error", "err", "fatal", "panic", "critical", "crit", "warn", "warning", "fail", "failed", "alert", "emerg":
		return true
	default:
		return false
	}
}

func isASCIILetterByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasJSONAnomalyText(s string) bool {
	n := len(s)
	if n < 4 {
		return false
	}
	matchWord := func(pos int, kw string) bool {
		end := pos + len(kw)
		if end > n || !strings.EqualFold(s[pos:end], kw) {
			return false
		}
		if pos > 0 && isASCIILetterByte(s[pos-1]) {
			return false
		}
		if end < n && isASCIILetterByte(s[end]) {
			return false
		}
		return true
	}
	matchSub := func(pos int, kw string) bool {
		end := pos + len(kw)
		return end <= n && strings.EqualFold(s[pos:end], kw)
	}
	for i := 0; i < n; i++ {
		switch s[i] | 0x20 {
		case 'c':
			if matchSub(i, "crashloopbackoff") || matchSub(i, "createcontainerconfigerror") {
				return true
			}
		case 'd':
			if matchSub(i, "degraded") {
				return true
			}
		case 'e':
			if matchWord(i, "error") || matchSub(i, "errimagepull") || matchSub(i, "err_pnpm_") || matchSub(i, "evicted") || matchSub(i, "exception") {
				return true
			}
			if matchSub(i, "exited") {
				j := i + len("exited")
				for j < n && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if j+1 < n && s[j] == '(' && s[j+1] >= '1' && s[j+1] <= '9' {
					return true
				}
			}
		case 'f':
			if matchWord(i, "fail") || matchWord(i, "failed") || matchWord(i, "failure") || matchSub(i, "fatal") {
				return true
			}
		case 'i':
			if matchSub(i, "imagepullbackoff") {
				return true
			}
		case 'o':
			if matchSub(i, "oomkilled") {
				return true
			}
		case 'p':
			if matchSub(i, "panic") {
				return true
			}
		case 's':
			if matchSub(i, "status") {
				j := i + len("status")
				if j < n && (s[j] == '=' || s[j] == ':' || s[j] == ' ' || s[j] == '\t') {
					for j < n && (s[j] == '=' || s[j] == ':' || s[j] == ' ' || s[j] == '\t') {
						j++
					}
					if j+2 < n && (s[j] == '4' || s[j] == '5') && s[j+1] >= '0' && s[j+1] <= '9' && s[j+2] >= '0' && s[j+2] <= '9' {
						return true
					}
				}
			}
		case 't':
			if matchSub(i, "timeout") || matchSub(i, "traceback") {
				return true
			}
			if matchSub(i, "timed") {
				j := i + len("timed")
				for j < n && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if matchSub(j, "out") {
					return true
				}
			}
		case 'u':
			if matchSub(i, "unhealthy") {
				return true
			}
		case 'w':
			if matchWord(i, "warn") || matchWord(i, "warning") {
				return true
			}
		}
	}
	return false
}

func isAnomalousJSONItem(val any, depth int) bool {
	if depth > 3 || val == nil {
		return false
	}
	switch v := val.(type) {
	case string:
		return hasJSONAnomalyText(v)
	case map[string]any:
		if len(v) == 1 {
			if _, ok := v["_babel_omitted_items"]; ok {
				return false
			}
		}
		for k, item := range v {
			switch strings.ToLower(k) {
			case "error", "err", "exception", "traceback", "stack", "failure", "failures":
				if isNonEmptyJSONErrVal(item) {
					return true
				}
			case "ok", "success", "healthy", "ready":
				if b, ok := item.(bool); ok && !b {
					return true
				}
				if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "false") {
					return true
				}
			case "status", "status_code", "http_status", "statuscode":
				if f, ok := jsonNumberFloat(item); ok && f >= 400 {
					return true
				}
			case "exit_code", "exitcode":
				if f, ok := jsonNumberFloat(item); ok && f != 0 {
					return true
				}
			case "level", "severity", "lvl":
				if s, ok := item.(string); ok && isAnomalousJSONLevel(s) {
					return true
				}
			}
			if isAnomalousJSONItem(item, depth+1) {
				return true
			}
		}
		return false
	case []any:
		limit := len(v)
		if limit > 32 {
			limit = 32
		}
		for i := 0; i < limit; i++ {
			if isAnomalousJSONItem(v[i], depth+1) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func distillJSONNode(val any, depth int) any {
	if depth >= distillJSONMaxDepth {
		switch v := val.(type) {
		case map[string]any:
			return map[string]any{"_babel_omitted_object_keys": len(v)}
		case []any:
			return []any{map[string]any{"_babel_omitted_items": len(v)}}
		}
	}
	switch v := val.(type) {
	case string:
		if len(v) <= distillJSONMaxStringRunes {
			return v
		}
		runes := []rune(v)
		if len(runes) > distillJSONMaxStringRunes {
			omitted := len(runes) - distillJSONKeepStringRunes
			return fmt.Sprintf("%s... [%d chars omitted]", string(runes[:distillJSONKeepStringRunes]), omitted)
		}
		return v
	case []any:
		if len(v) <= distillJSONArraySampleKeepTotal {
			out := make([]any, len(v))
			for i, item := range v {
				out[i] = distillJSONNode(item, depth+1)
			}
			return out
		}
		keep := make([]bool, len(v))
		keep[0] = true
		keep[1] = true
		keep[len(v)-1] = true
		keptAnomalies := 0
		for i := 2; i < len(v)-1; i++ {
			if isBabelOmittedJSONMarker(v[i]) {
				keep[i] = true
				continue
			}
			if keptAnomalies < 15 && isAnomalousJSONItem(v[i], 0) {
				keep[i] = true
				keptAnomalies++
			}
		}
		for i := 0; i < len(v); {
			if keep[i] {
				i++
				continue
			}
			j := i
			for j < len(v) && !keep[j] {
				j++
			}
			if j-i == 1 {
				keep[i] = true
			}
			i = j
		}
		out := make([]any, 0, 8+keptAnomalies)
		for i := 0; i < len(v); {
			if keep[i] {
				out = append(out, distillJSONNode(v[i], depth+1))
				i++
				continue
			}
			j := i
			for j < len(v) && !keep[j] {
				j++
			}
			out = append(out, map[string]any{"_babel_omitted_items": j - i})
			i = j
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, min(len(keys), distillJSONKeepKeys)+1)
		limit := len(keys)
		if len(keys) > distillJSONMaxKeys {
			limit = distillJSONKeepKeys
			out["_babel_omitted_keys"] = len(keys) - distillJSONKeepKeys
		}
		for i := 0; i < limit; i++ {
			k := keys[i]
			out[k] = distillJSONNode(v[k], depth+1)
		}
		return out
	default:
		return val
	}
}

func distillToolResultCode(lines []string, origRunes int) string {
	total := len(lines)
	keep := make([]bool, total)
	headEnd := distillCodeHeadLines
	if headEnd > total {
		headEnd = total
	}
	for i := 0; i < headEnd; i++ {
		keep[i] = true
	}
	tailStart := total - distillCodeTailLines
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for i := tailStart; i < total; i++ {
		keep[i] = true
	}
	anchors := 0
	for i := headEnd; i < tailStart && anchors < distillCodeMaxAnchors; i++ {
		if codeStructuralRE.MatchString(lines[i]) {
			keep[i] = true
			anchors++
		}
	}
	// Do not emit a marker for tiny 1..2 line gaps; keep those lines instead.
	for i := 0; i < total; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		if j-i < 3 {
			for k := i; k < j; k++ {
				keep[k] = true
			}
		}
		i = j
	}
	omittedTotal := 0
	for i := 0; i < total; i++ {
		if !keep[i] {
			omittedTotal++
		}
	}
	if omittedTotal == 0 {
		return ""
	}
	var out []string
	out = append(out, fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与结构签名，原 %d 行 / %d 字，已折叠 %d 行细节；如需细节可按行号重读]", total, origRunes, omittedTotal))
	for i := 0; i < total; {
		if keep[i] {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		startLine := i + 1
		endLine := j
		if ln, ok := parseNumberedLineNo(lines[i]); ok {
			startLine = ln
		}
		if ln, ok := parseNumberedLineNo(lines[j-1]); ok {
			endLine = ln
		}
		out = append(out, fmt.Sprintf("... [omitted %d lines (L%d-L%d)] ...", j-i, startLine, endLine))
		i = j
	}
	return strings.Join(out, "\n")
}

func isNDJSONLineCandidate(trimmed string) bool {
	if len(trimmed) < 2 {
		return false
	}
	return (trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') ||
		(trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')
}

func normalizeLogSignatureText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	inDigits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if !inDigits {
				b.WriteByte('#')
				inDigits = true
			}
			continue
		}
		inDigits = false
		b.WriteByte(c)
	}
	return b.String()
}

var ndjsonClassifierKeys = []string{
	"level", "severity", "lvl", "type", "event", "kind", "action", "op",
	"method", "path", "route", "service", "component", "module",
	"status", "status_code", "code", "ok", "success",
	"error", "err", "msg", "message", "note", "reason", "state", "stage", "phase",
}

const (
	ndjFieldLevel = iota
	ndjFieldSeverity
	ndjFieldLvl
	ndjFieldType
	ndjFieldEvent
	ndjFieldKind
	ndjFieldAction
	ndjFieldOp
	ndjFieldMethod
	ndjFieldPath
	ndjFieldRoute
	ndjFieldService
	ndjFieldComponent
	ndjFieldModule
	ndjFieldStatus
	ndjFieldStatusCode
	ndjFieldCode
	ndjFieldOk
	ndjFieldSuccess
	ndjFieldError
	ndjFieldErr
	ndjFieldMsg
	ndjFieldMessage
	ndjFieldNote
	ndjFieldReason
	ndjFieldState
	ndjFieldStage
	ndjFieldPhase
	ndjFieldException
	ndjFieldTraceback
	ndjFieldStack
	ndjFieldCount
)

var (
	rawJSONTrue  = json.RawMessage("true")
	rawJSONFalse = json.RawMessage("false")

	ndjsonErrLevelFields   = [...]int{ndjFieldLevel, ndjFieldSeverity, ndjFieldLvl}
	ndjsonErrStatusFields  = [...]int{ndjFieldStatus, ndjFieldStatusCode}
	ndjsonErrBoolFields    = [...]int{ndjFieldOk, ndjFieldSuccess}
	ndjsonErrPayloadFields = [...]int{ndjFieldError, ndjFieldErr, ndjFieldException, ndjFieldTraceback, ndjFieldStack}

	ndjsonClassifierFieldIDs = [...]int{
		ndjFieldLevel, ndjFieldSeverity, ndjFieldLvl, ndjFieldType, ndjFieldEvent,
		ndjFieldKind, ndjFieldAction, ndjFieldOp, ndjFieldMethod, ndjFieldPath,
		ndjFieldRoute, ndjFieldService, ndjFieldComponent, ndjFieldModule,
		ndjFieldStatus, ndjFieldStatusCode, ndjFieldCode, ndjFieldOk, ndjFieldSuccess,
		ndjFieldError, ndjFieldErr, ndjFieldMsg, ndjFieldMessage, ndjFieldNote,
		ndjFieldReason, ndjFieldState, ndjFieldStage, ndjFieldPhase,
	}
)

func ndjsonFieldIDFromBytes(k []byte) int {
	switch string(k) {
	case "level":
		return ndjFieldLevel
	case "severity":
		return ndjFieldSeverity
	case "lvl":
		return ndjFieldLvl
	case "type":
		return ndjFieldType
	case "event":
		return ndjFieldEvent
	case "kind":
		return ndjFieldKind
	case "action":
		return ndjFieldAction
	case "op":
		return ndjFieldOp
	case "method":
		return ndjFieldMethod
	case "path":
		return ndjFieldPath
	case "route":
		return ndjFieldRoute
	case "service":
		return ndjFieldService
	case "component":
		return ndjFieldComponent
	case "module":
		return ndjFieldModule
	case "status":
		return ndjFieldStatus
	case "status_code":
		return ndjFieldStatusCode
	case "code":
		return ndjFieldCode
	case "ok":
		return ndjFieldOk
	case "success":
		return ndjFieldSuccess
	case "error":
		return ndjFieldError
	case "err":
		return ndjFieldErr
	case "msg":
		return ndjFieldMsg
	case "message":
		return ndjFieldMessage
	case "note":
		return ndjFieldNote
	case "reason":
		return ndjFieldReason
	case "state":
		return ndjFieldState
	case "stage":
		return ndjFieldStage
	case "phase":
		return ndjFieldPhase
	case "exception":
		return ndjFieldException
	case "traceback":
		return ndjFieldTraceback
	case "stack":
		return ndjFieldStack
	default:
		return -1
	}
}

type ndjsonObjCapture struct {
	keySpans  [][2]int
	unescKeys []string
	keyOrder  []int
	rawData   []byte
	fields    [ndjFieldCount]json.RawMessage
	has       [ndjFieldCount]bool
}

func (c *ndjsonObjCapture) keyBytes(idx int) []byte {
	sp := c.keySpans[idx]
	if sp[0] >= 0 {
		return c.rawData[sp[0]:sp[1]]
	}
	return []byte(c.unescKeys[-sp[0]-1])
}

func (c *ndjsonObjCapture) UnmarshalJSON(data []byte) error {
	// encoding/json has already validated data as a single valid JSON object.
	c.keySpans = c.keySpans[:0]
	c.unescKeys = c.unescKeys[:0]
	c.has = [ndjFieldCount]bool{}
	c.rawData = data

	i := 1
	limit := len(data) - 1
	for i < limit {
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i >= limit {
			break
		}
		if data[i] == ',' {
			i++
			for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
				i++
			}
			if i >= limit {
				break
			}
		}
		keyQuoteStart := i
		i++
		kStart := i
		hasEsc := false
		for i < limit {
			b := data[i]
			if b == '\\' {
				hasEsc = true
				i += 2
				continue
			}
			if b == '"' {
				break
			}
			i++
		}
		kEnd := i
		if i < limit {
			i++
		}
		fIdx := -1
		if !hasEsc {
			c.keySpans = append(c.keySpans, [2]int{kStart, kEnd})
			fIdx = ndjsonFieldIDFromBytes(data[kStart:kEnd])
		} else {
			var ks string
			if err := json.Unmarshal(data[keyQuoteStart:kEnd+1], &ks); err != nil {
				return err
			}
			c.unescKeys = append(c.unescKeys, ks)
			c.keySpans = append(c.keySpans, [2]int{-len(c.unescKeys), 0})
			fIdx = ndjsonFieldIDFromBytes([]byte(ks))
		}
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i < limit && data[i] == ':' {
			i++
		}
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		vStart := i
		switch data[i] {
		case '"':
			i++
			for i < limit {
				b := data[i]
				if b == '\\' {
					i += 2
					continue
				}
				if b == '"' {
					i++
					break
				}
				i++
			}
		case '{', '[':
			depth := 0
			inStr := false
			for i < limit {
				b := data[i]
				if inStr {
					if b == '\\' {
						i += 2
						continue
					}
					if b == '"' {
						inStr = false
					}
					i++
					continue
				}
				if b == '"' {
					inStr = true
				} else if b == '{' || b == '[' {
					depth++
				} else if b == '}' || b == ']' {
					depth--
					if depth == 0 {
						i++
						break
					}
				}
				i++
			}
		default:
			for i < limit {
				b := data[i]
				if b == ',' || b == '}' || b == ' ' || b == '\t' || b == '\r' || b == '\n' {
					break
				}
				i++
			}
		}
		if fIdx >= 0 {
			c.fields[fIdx] = data[vStart:i]
			c.has[fIdx] = true
		}
	}
	return nil
}

type ndjsonArrCounter struct {
	count int
}

func (a *ndjsonArrCounter) UnmarshalJSON(data []byte) error {
	// encoding/json has already validated data as a single valid JSON array.
	i := 1
	limit := len(data) - 1
	for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
		i++
	}
	if i >= limit {
		a.count = 0
		return nil
	}
	count := 1
	depth := 0
	inStr := false
	for i < limit {
		b := data[i]
		if inStr {
			if b == '\\' {
				i += 2
				continue
			}
			if b == '"' {
				inStr = false
			}
			i++
			continue
		}
		switch b {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 0 {
				count++
			}
		}
		i++
	}
	a.count = count
	return nil
}

func rawJSONStringToBuf(raw json.RawMessage, buf []byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return buf[:0], false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return append(buf[:0], inner...), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return buf[:0], false
	}
	return append(buf[:0], s...), true
}

func isNDJSONErrorLevelBytes(b []byte) bool {
	trimmed := bytes.TrimSpace(b)
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] >= 0x80 {
			switch strings.ToLower(string(trimmed)) {
			case "error", "err", "fatal", "panic", "critical", "crit", "alert", "emerg", "fail", "failed":
				return true
			default:
				return false
			}
		}
	}
	s := string(trimmed)
	switch len(trimmed) {
	case 3:
		return strings.EqualFold(s, "err")
	case 4:
		return strings.EqualFold(s, "fail") || strings.EqualFold(s, "crit")
	case 5:
		return strings.EqualFold(s, "error") || strings.EqualFold(s, "fatal") ||
			strings.EqualFold(s, "panic") || strings.EqualFold(s, "alert") ||
			strings.EqualFold(s, "emerg")
	case 6:
		return strings.EqualFold(s, "failed")
	case 8:
		return strings.EqualFold(s, "critical")
	default:
		return false
	}
}

func isNDJSONErrorRecordCapture(c *ndjsonObjCapture, strBuf []byte) (bool, []byte) {
	for _, fid := range ndjsonErrLevelFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) >= 2 && raw[0] == '"' {
				var okStr bool
				strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
				if okStr && isNDJSONErrorLevelBytes(strBuf) {
					return true, strBuf
				}
			}
		}
	}
	for _, fid := range ndjsonErrStatusFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) > 0 && (raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')) {
				if iv, err := strconv.ParseInt(string(raw), 10, 64); err == nil && iv >= 400 {
					return true, strBuf
				}
			}
		}
	}
	for _, fid := range ndjsonErrBoolFields {
		if c.has[fid] {
			if bytes.Equal(c.fields[fid], rawJSONFalse) {
				return true, strBuf
			}
		}
	}
	for _, fid := range ndjsonErrPayloadFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) >= 2 && raw[0] == '"' {
				var okStr bool
				strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
				if okStr && len(bytes.TrimSpace(strBuf)) > 0 {
					return true, strBuf
				}
			} else if len(raw) >= 2 && raw[0] == '{' && raw[len(raw)-1] == '}' {
				if len(bytes.TrimSpace(raw[1:len(raw)-1])) > 0 {
					return true, strBuf
				}
			}
		}
	}
	return false, strBuf
}

func appendNormalizedLogSignature(dst, s []byte) []byte {
	inDigits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if !inDigits {
				dst = append(dst, '#')
				inDigits = true
			}
			continue
		}
		inDigits = false
		dst = append(dst, c)
	}
	return dst
}

func isNDJSONLabelField(fid int) bool {
	switch fid {
	case ndjFieldLevel, ndjFieldSeverity, ndjFieldStatus, ndjFieldComponent, ndjFieldService, ndjFieldEvent, ndjFieldType:
		return true
	default:
		return false
	}
}

func appendNDJSONObjectSignature(c *ndjsonObjCapture, isErr bool, sigBuf, strBuf []byte) (int, []byte, []byte) {
	numKeys := len(c.keySpans)
	c.keyOrder = c.keyOrder[:0]
	for i := 0; i < numKeys; i++ {
		c.keyOrder = append(c.keyOrder, i)
	}
	if numKeys <= 32 {
		for i := 1; i < numKeys; i++ {
			cur := c.keyOrder[i]
			curB := c.keyBytes(cur)
			j := i - 1
			for j >= 0 && bytes.Compare(c.keyBytes(c.keyOrder[j]), curB) > 0 {
				c.keyOrder[j+1] = c.keyOrder[j]
				j--
			}
			c.keyOrder[j+1] = cur
		}
	} else {
		sort.Slice(c.keyOrder, func(i, j int) bool {
			return bytes.Compare(c.keyBytes(c.keyOrder[i]), c.keyBytes(c.keyOrder[j])) < 0
		})
	}

	sigBuf = append(sigBuf[:0], "obj:"...)
	uniqueKeys := 0
	var prevKey []byte
	for _, idx := range c.keyOrder {
		kb := c.keyBytes(idx)
		if uniqueKeys > 0 && bytes.Equal(kb, prevKey) {
			continue
		}
		if uniqueKeys > 0 {
			sigBuf = append(sigBuf, 0)
		}
		sigBuf = append(sigBuf, kb...)
		prevKey = kb
		uniqueKeys++
	}
	for i, fid := range ndjsonClassifierFieldIDs {
		if !c.has[fid] {
			continue
		}
		raw := c.fields[fid]
		if len(raw) == 0 {
			continue
		}
		k := ndjsonClassifierKeys[i]
		switch {
		case raw[0] == '"':
			var okStr bool
			strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
			if !okStr {
				continue
			}
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, 0)
			if !isErr && (fid == ndjFieldMsg || fid == ndjFieldMessage || fid == ndjFieldNote || fid == ndjFieldReason) {
				sigBuf = appendNormalizedLogSignature(sigBuf, strBuf)
			} else {
				sigBuf = append(sigBuf, strBuf...)
			}
		case bytes.Equal(raw, rawJSONTrue):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, "\x00true"...)
		case bytes.Equal(raw, rawJSONFalse):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, "\x00false"...)
		case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, 0)
			sigBuf = append(sigBuf, raw...)
		}
	}
	return uniqueKeys, sigBuf, strBuf
}

func buildNDJSONObjectLabel(c *ndjsonObjCapture, keysCount int, lblBuf, strBuf []byte) ([]byte, []byte) {
	lblBuf = lblBuf[:0]
	lblCount := 0
	for i, fid := range ndjsonClassifierFieldIDs {
		if lblCount >= 3 {
			break
		}
		if !isNDJSONLabelField(fid) || !c.has[fid] {
			continue
		}
		raw := c.fields[fid]
		if len(raw) == 0 {
			continue
		}
		var val []byte
		switch {
		case raw[0] == '"':
			var okStr bool
			strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
			if !okStr {
				continue
			}
			val = strBuf
		case bytes.Equal(raw, rawJSONTrue):
			val = rawJSONTrue
		case bytes.Equal(raw, rawJSONFalse):
			val = rawJSONFalse
		case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
			val = raw
		default:
			continue
		}
		if len(lblBuf) > 0 {
			lblBuf = append(lblBuf, ' ')
		}
		lblBuf = append(lblBuf, ndjsonClassifierKeys[i]...)
		lblBuf = append(lblBuf, '=')
		lblBuf = append(lblBuf, val...)
		lblCount++
	}
	if len(lblBuf) == 0 {
		lblBuf = strconv.AppendInt(lblBuf, int64(keysCount), 10)
		lblBuf = append(lblBuf, " keys"...)
	}
	return lblBuf, strBuf
}

func distillNDJSONRun(lines []string) ([]string, int) {
	n := len(lines)
	if n < 6 {
		return nil, 0
	}
	type parsedRec struct {
		sigID int
		isErr bool
	}
	recs := make([]parsedRec, n)
	sigToID := make(map[string]int, 8)
	labels := make([]string, 0, 8)

	var objCap ndjsonObjCapture
	var arrCap ndjsonArrCounter
	var lineBuf, sigBuf, strBuf, lblBuf []byte

	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if !isNDJSONLineCandidate(t) {
			return nil, 0
		}
		lineBuf = append(lineBuf[:0], t...)
		isErr := false
		uniqueKeys := 0
		if t[0] == '{' {
			if err := json.Unmarshal(lineBuf, &objCap); err != nil {
				return nil, 0
			}
			isErr, strBuf = isNDJSONErrorRecordCapture(&objCap, strBuf)
			uniqueKeys, sigBuf, strBuf = appendNDJSONObjectSignature(&objCap, isErr, sigBuf, strBuf)
		} else {
			if err := json.Unmarshal(lineBuf, &arrCap); err != nil {
				return nil, 0
			}
			sigBuf = append(sigBuf[:0], "arr:"...)
			sigBuf = strconv.AppendInt(sigBuf, int64(arrCap.count), 10)
		}

		sigID, exists := sigToID[string(sigBuf)]
		if !exists {
			if t[0] == '{' {
				lblBuf, strBuf = buildNDJSONObjectLabel(&objCap, uniqueKeys, lblBuf, strBuf)
			} else {
				lblBuf = append(lblBuf[:0], "array["...)
				lblBuf = strconv.AppendInt(lblBuf, int64(arrCap.count), 10)
				lblBuf = append(lblBuf, ']')
			}
			sigID = len(labels)
			sigToID[string(sigBuf)] = sigID
			labels = append(labels, string(lblBuf))
		}
		recs[i] = parsedRec{
			sigID: sigID,
			isErr: isErr,
		}
	}

	keep := make([]bool, n)
	keep[0] = true
	keep[n-1] = true
	errSigCount := make([]int, len(labels))
	normSigCount := make([]int, len(labels))
	keptErrUnique := 0
	keptNormUnique := 0
	for i := 0; i < n; i++ {
		r := recs[i]
		if r.isErr {
			errSigCount[r.sigID]++
			if errSigCount[r.sigID] <= 2 && keptErrUnique < 25 {
				if errSigCount[r.sigID] == 1 {
					keptErrUnique++
				}
				keep[i] = true
			}
		} else {
			normSigCount[r.sigID]++
			if normSigCount[r.sigID] == 1 && keptNormUnique < 12 {
				keptNormUnique++
				keep[i] = true
			}
		}
	}

	// Avoid emitting a fold marker for a single-line gap.
	for i := 0; i < n; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < n && !keep[j] {
			j++
		}
		if j-i < 2 {
			keep[i] = true
		}
		i = j
	}

	foldedTotal := 0
	for i := 0; i < n; i++ {
		if !keep[i] {
			foldedTotal++
		}
	}
	if foldedTotal == 0 {
		return nil, 0
	}

	out := make([]string, 0, n-foldedTotal+8)
	for i := 0; i < n; {
		if keep[i] {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		label := labels[recs[i].sigID]
		for j < n && !keep[j] {
			j++
		}
		out = append(out, fmt.Sprintf("... [folded %d NDJSON records (%s)] ...", j-i, label))
		i = j
	}
	return out, foldedTotal
}

func formatLocSampleList(locs []string) string {
	if len(locs) <= 36 {
		return strings.Join(locs, ", ")
	}
	var b strings.Builder
	for i := 0; i < 15; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(locs[i])
	}
	b.WriteString(", ..., ")
	for i := len(locs) - 10; i < len(locs); i++ {
		if i > len(locs)-10 {
			b.WriteString(", ")
		}
		b.WriteString(locs[i])
	}
	return b.String()
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseCompilerDiagLine(line string) (file, lineCol, code, msg string, ok bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", "", "", false
	}
	// TypeScript: path/file.ts(line,col): error TS2345: message
	for _, marker := range []string{"): error ", "): warning "} {
		if idx := strings.Index(line, marker); idx > 0 {
			openParen := strings.LastIndexByte(line[:idx], '(')
			if openParen > 0 {
				coords := line[openParen+1 : idx]
				if comma := strings.IndexByte(coords, ','); comma > 0 {
					ln := coords[:comma]
					col := coords[comma+1:]
					if isAllASCIIDigits(ln) && isAllASCIIDigits(col) {
						f := line[:openParen]
						if !strings.ContainsAny(f, " \t") && strings.ContainsAny(f, "./\\") {
							rest := line[idx+2:]
							codeVal := ""
							msgVal := rest
							if sp := strings.IndexByte(rest, ' '); sp > 0 {
								afterKind := rest[sp+1:]
								if colon := strings.Index(afterKind, ": "); colon > 0 && colon <= 16 && !strings.ContainsAny(afterKind[:colon], " \t") {
									codeVal = afterKind[:colon]
									msgVal = afterKind[colon+2:]
								}
							}
							return f, ln + ":" + col, codeVal, msgVal, true
						}
					}
				}
			}
		}
	}
	// Go / GCC / Rust / linter: path/file.go:line:col: message  OR  path/file.go:line: message
	colon1 := strings.IndexByte(line, ':')
	if colon1 <= 0 {
		return "", "", "", "", false
	}
	f := line[:colon1]
	if strings.ContainsAny(f, " \t") || !strings.ContainsAny(f, "./\\") || strings.HasPrefix(f, "http") {
		return "", "", "", "", false
	}
	rest := line[colon1+1:]
	colon2 := strings.IndexByte(rest, ':')
	if colon2 <= 0 || colon2 > 8 || !isAllASCIIDigits(rest[:colon2]) {
		return "", "", "", "", false
	}
	ln := rest[:colon2]
	afterLn := rest[colon2+1:]
	if len(afterLn) > 0 && afterLn[0] == ' ' {
		return f, ln, "", strings.TrimSpace(afterLn), true
	}
	colon3 := strings.IndexByte(afterLn, ':')
	if colon3 > 0 && colon3 <= 8 && isAllASCIIDigits(afterLn[:colon3]) {
		col := afterLn[:colon3]
		afterCol := afterLn[colon3+1:]
		if len(afterCol) > 0 && afterCol[0] == ' ' {
			return f, ln + ":" + col, "", strings.TrimSpace(afterCol), true
		}
	}
	if sp := strings.IndexByte(afterLn, ' '); sp > 0 && sp <= 8 && isAllASCIIDigits(afterLn[:sp]) {
		col := afterLn[:sp]
		afterCol := afterLn[sp:]
		if strings.HasPrefix(afterCol, " - error ") || strings.HasPrefix(afterCol, " - warning ") {
			msgVal := strings.TrimSpace(afterCol)
			codeVal := ""
			if sp2 := strings.IndexByte(msgVal[2:], ' '); sp2 > 0 {
				afterKind := msgVal[2+sp2+1:]
				if colon := strings.Index(afterKind, ": "); colon > 0 && colon <= 16 && !strings.ContainsAny(afterKind[:colon], " \t") {
					codeVal = afterKind[:colon]
					msgVal = afterKind[colon+2:]
				}
			}
			return f, ln + ":" + col, codeVal, msgVal, true
		}
	}
	return "", "", "", "", false
}

func isJSStackFrameLine(line string) bool {
	if len(line) < 6 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "at ")
}

func parseJSStackFrame(line string) (isDep bool, normKey string, loc string) {
	trimmed := strings.TrimSpace(line)
	isDep = strings.Contains(trimmed, "node_modules/") ||
		strings.Contains(trimmed, "node_modules\\") ||
		strings.Contains(trimmed, "(node:") ||
		strings.Contains(trimmed, "internal/") ||
		strings.Contains(trimmed, "<anonymous>") ||
		strings.Contains(trimmed, "webpack://") ||
		strings.Contains(trimmed, "webpack-internal:///") ||
		strings.Contains(trimmed, "/.vite/") ||
		strings.Contains(trimmed, "/.next/") ||
		strings.Contains(trimmed, "/.pnpm/")
	// Strip trailing :line:col (with optional closing ')') so recursive/repeated frames share normKey.
	s := trimmed
	suffix := ""
	if strings.HasSuffix(s, ")") {
		s = s[:len(s)-1]
		suffix = ")"
	}
	lastColon := strings.LastIndexByte(s, ':')
	if lastColon > 0 && isAllASCIIDigits(s[lastColon+1:]) {
		prevColon := strings.LastIndexByte(s[:lastColon], ':')
		if prevColon > 0 && isAllASCIIDigits(s[prevColon+1:lastColon]) {
			loc = s[prevColon+1:]
			normKey = s[:prevColon] + suffix
			return isDep, normKey, loc
		}
		loc = s[lastColon+1:]
		normKey = s[:lastColon] + suffix
		return isDep, normKey, loc
	}
	return isDep, trimmed, ""
}

func isGoStackFramePair(lines []string, idx int) bool {
	if idx+1 >= len(lines) {
		return false
	}
	call := lines[idx]
	fileLine := lines[idx+1]
	if call == "" || call[0] == ' ' || call[0] == '\t' || call[0] == '#' || call[0] == '[' {
		return false
	}
	if strings.HasPrefix(call, "panic:") || strings.HasPrefix(call, "goroutine ") || strings.HasPrefix(call, "exit status ") {
		return false
	}
	if !strings.Contains(call, "(") || !strings.Contains(call, ".") {
		return false
	}
	if !strings.HasPrefix(fileLine, "\t") {
		return false
	}
	return strings.Contains(fileLine, ".go:")
}

func parseGoStackFramePair(call, fileLine string) (isStdlib bool, normCall, filePath, lineNo string) {
	for _, pfx := range []string{"runtime.", "runtime/", "testing.", "net/http.", "sync.", "syscall.", "internal/", "os.", "io.", "reflect."} {
		if strings.HasPrefix(call, pfx) {
			isStdlib = true
			break
		}
	}
	funcPart := call
	if paren := strings.IndexByte(call, '('); paren >= 0 {
		// Handle receiver like (*Router).HandleRequest0(0x...)
		if closeP := strings.Index(call[paren:], ")."); closeP >= 0 {
			nextParen := strings.IndexByte(call[paren+closeP+2:], '(')
			if nextParen >= 0 {
				funcPart = call[:paren+closeP+2+nextParen]
			}
		} else {
			funcPart = call[:paren]
		}
	}
	// Trim trailing digits on symbol name so HandleRequest0..31 fold together.
	end := len(funcPart)
	for end > 0 && funcPart[end-1] >= '0' && funcPart[end-1] <= '9' {
		end--
	}
	if end > 0 && end < len(funcPart) {
		normCall = funcPart[:end] + "*"
	} else {
		normCall = funcPart
	}
	trimmedFile := strings.TrimSpace(fileLine)
	if sp := strings.IndexByte(trimmedFile, ' '); sp > 0 {
		trimmedFile = trimmedFile[:sp]
	}
	if colon := strings.LastIndexByte(trimmedFile, ':'); colon > 0 && isAllASCIIDigits(trimmedFile[colon+1:]) {
		filePath = trimmedFile[:colon]
		lineNo = trimmedFile[colon+1:]
	} else {
		filePath = trimmedFile
	}
	return isStdlib, normCall, filePath, lineNo
}

func leadingIndentCols(line string) int {
	cols := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 4 - (cols % 4)
		default:
			return cols
		}
	}
	return cols
}

func foldStackTracesInLines(lines []string) ([]string, int) {
	out := make([]string, 0, len(lines))
	folded := 0
	for i := 0; i < len(lines); {
		// 0) Python traceback block ("Traceback (most recent call last):")
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "Traceback (most recent call last):") {
			type pyFrame struct {
				fileLine string
				body     []string
				isDep    bool
			}
			var frames []pyFrame
			j := i + 1
			for j < len(lines) && isPythonTracebackFileLine(lines[j]) {
				fileLine := lines[j]
				fileIndent := leadingIndentCols(fileLine)
				b := j + 1
				var body []string
				for b < len(lines) {
					nxt := lines[b]
					if isPythonTracebackFileLine(nxt) {
						break
					}
					trimmedNxt := strings.TrimSpace(nxt)
					if trimmedNxt == "" || leadingIndentCols(nxt) <= fileIndent ||
						strings.HasPrefix(trimmedNxt, "... [folded ") ||
						strings.HasPrefix(trimmedNxt, "[Previous line repeated ") {
						break
					}
					if isPythonCaretLine(nxt) {
						folded++
					} else {
						body = append(body, nxt)
					}
					b++
				}
				frames = append(frames, pyFrame{
					fileLine: fileLine,
					body:     body,
					isDep:    isPythonDepFrame(fileLine),
				})
				j = b
			}
			if len(frames) > 0 {
				out = append(out, lines[i])
				frameIndent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))] + "  "
				for k := 0; k < len(frames); {
					if frames[k].isDep {
						m := k + 1
						for m < len(frames) && frames[m].isDep {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].fileLine)
							out = append(out, frames[k].body...)
							if m == len(frames) && m-k >= 4 {
								out = append(out, fmt.Sprintf("%s... [folded %d site-packages/stdlib frames] ...", frameIndent, m-k-2))
								out = append(out, frames[m-1].fileLine)
								out = append(out, frames[m-1].body...)
								folded += m - k - 2
							} else {
								out = append(out, fmt.Sprintf("%s... [folded %d site-packages/stdlib frames] ...", frameIndent, m-k-1))
								folded += m - k - 1
							}
							k = m
							continue
						}
					}
					out = append(out, frames[k].fileLine)
					out = append(out, frames[k].body...)
					k++
				}
				i = j
				continue
			}
		}

		// 1) JS/TS stack frame run (>= 4 consecutive "    at " frames)
		if isJSStackFrameLine(lines[i]) {
			j := i + 1
			for j < len(lines) && isJSStackFrameLine(lines[j]) {
				j++
			}
			if j-i >= 4 {
				type jsFrame struct {
					raw   string
					isDep bool
					key   string
					loc   string
				}
				frames := make([]jsFrame, j-i)
				for k := i; k < j; k++ {
					isDep, key, loc := parseJSStackFrame(lines[k])
					frames[k-i] = jsFrame{raw: lines[k], isDep: isDep, key: key, loc: loc}
				}
				for k := 0; k < len(frames); {
					if frames[k].isDep {
						m := k + 1
						for m < len(frames) && frames[m].isDep {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].raw, fmt.Sprintf("    ... [folded %d node_modules/runtime frames] ...", m-k-1))
							folded += m - k - 1
							k = m
							continue
						}
					}
					m := k + 1
					for m < len(frames) && !frames[m].isDep && frames[m].key == frames[k].key {
						m++
					}
					if m-k >= 3 {
						locs := make([]string, 0, m-k-2)
						for x := k + 1; x < m-1; x++ {
							if frames[x].loc != "" {
								locs = append(locs, frames[x].loc)
							}
						}
						out = append(out, frames[k].raw)
						if len(locs) > 0 {
							out = append(out, fmt.Sprintf("    ... [folded %d similar frames (%s) at %s (%d total)] ...", m-k-2, frames[k].key, formatLocSampleList(locs), m-k))
						} else {
							out = append(out, fmt.Sprintf("    ... [folded %d repeated frames (%s)] ...", m-k-2, frames[k].key))
						}
						out = append(out, frames[m-1].raw)
						folded += m - k - 2
						k = m
						continue
					}
					for x := k; x < m; x++ {
						out = append(out, frames[x].raw)
					}
					k = m
				}
				i = j
				continue
			}
		}

		// 2) Go panic/goroutine stack frame pairs (>= 4 consecutive pairs)
		if isGoStackFramePair(lines, i) {
			j := i + 2
			for isGoStackFramePair(lines, j) {
				j += 2
			}
			pairCount := (j - i) / 2
			if pairCount >= 4 {
				type goFrame struct {
					call     string
					fileLine string
					isStdlib bool
					normCall string
					filePath string
					lineNo   string
				}
				frames := make([]goFrame, 0, pairCount)
				for k := i; k < j; k += 2 {
					isStd, norm, fp, ln := parseGoStackFramePair(lines[k], lines[k+1])
					frames = append(frames, goFrame{
						call: lines[k], fileLine: lines[k+1],
						isStdlib: isStd, normCall: norm, filePath: fp, lineNo: ln,
					})
				}
				for k := 0; k < len(frames); {
					if frames[k].isStdlib {
						m := k + 1
						for m < len(frames) && frames[m].isStdlib {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].call, frames[k].fileLine, fmt.Sprintf("... [folded %d runtime/stdlib frames] ...", m-k-1))
							folded += m - k - 1
							k = m
							continue
						}
					}
					m := k + 1
					for m < len(frames) && !frames[m].isStdlib && frames[m].normCall == frames[k].normCall && frames[m].filePath == frames[k].filePath {
						m++
					}
					if m-k >= 4 {
						locs := make([]string, 0, m-k-3)
						for x := k + 2; x < m-1; x++ {
							if frames[x].lineNo != "" {
								locs = append(locs, frames[x].lineNo)
							}
						}
						out = append(out,
							frames[k].call, frames[k].fileLine,
							frames[k+1].call, frames[k+1].fileLine,
						)
						if len(locs) > 0 {
							out = append(out, fmt.Sprintf("... [folded %d similar %s frames in %s at lines %s (%d total)] ...", m-k-3, frames[k].normCall, frames[k].filePath, formatLocSampleList(locs), m-k))
						} else {
							out = append(out, fmt.Sprintf("... [folded %d similar %s frames in %s] ...", m-k-3, frames[k].normCall, frames[k].filePath))
						}
						out = append(out, frames[m-1].call, frames[m-1].fileLine)
						folded += m - k - 3
						k = m
						continue
					}
					for x := k; x < m; x++ {
						out = append(out, frames[x].call, frames[x].fileLine)
					}
					k = m
				}
				i = j
				continue
			}
		}

		out = append(out, lines[i])
		i++
	}
	return out, folded
}

func isPipProgressBarLine(t string) bool {
	if !strings.HasPrefix(t, "━━") {
		return false
	}
	for _, r := range t {
		switch {
		case r == '━' || r == ' ' || r == '.' || r == '/' || r == ':' || r == '-' || r == '%':
		case r >= '0' && r <= '9':
		case r == 'k' || r == 'M' || r == 'G' || r == 'B' || r == 's' || r == 'e' || r == 't' || r == 'a' || r == 'i' || r == 'n' || r == 'f':
		default:
			return false
		}
	}
	return true
}

func isPnpmPlusBarLine(t string) bool {
	if len(t) < 8 || t[0] != '+' {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '+' && t[i] != '-' {
			return false
		}
	}
	return true
}

func hasFoldStopPrefixCI(t string) bool {
	// Reject error/warning lines without allocating strings.ToLower(t).
	if (len(t) >= 5 && strings.EqualFold(t[:5], "error")) ||
		(len(t) >= 4 && strings.EqualFold(t[:4], "warn")) ||
		(len(t) >= 7 && strings.EqualFold(t[:7], "npm err")) ||
		(len(t) >= 8 && strings.EqualFold(t[:8], "npm warn")) ||
		strings.HasPrefix(t, "ERR_PNPM_") {
		return true
	}
	for i := 0; i+8 <= len(t); i++ {
		if t[i] == ':' && t[i+1] == ' ' {
			if i+8 <= len(t) && strings.EqualFold(t[i:i+8], ": error:") {
				return true
			}
			if i+10 <= len(t) && strings.EqualFold(t[i:i+10], ": warning:") {
				return true
			}
		}
	}
	return false
}

func packageManagerProgressKind(line string) (kind string, ok bool) {
	t := strings.TrimSpace(line)
	if t == "" || hasFoldStopPrefixCI(t) {
		return "", false
	}
	switch {
	case strings.HasPrefix(t, "npm http ") ||
		strings.HasPrefix(t, "npm timing ") ||
		strings.HasPrefix(t, "npm info ") ||
		strings.HasPrefix(t, "npm verbose ") ||
		strings.HasPrefix(t, "npm verb ") ||
		strings.HasPrefix(t, "npm sill ") ||
		strings.HasPrefix(t, "npm silly ") ||
		strings.HasPrefix(t, "reify:") ||
		strings.HasPrefix(t, "idealTree:"):
		return "npm", true
	case strings.HasPrefix(t, "Progress: resolved ") ||
		strings.HasPrefix(t, "Packages are hard linked") ||
		isPnpmPlusBarLine(t) ||
		(strings.Contains(t, "node_modules/") && (strings.HasSuffix(t, "postinstall: Done") || strings.HasSuffix(t, "prepare: Done") || strings.Contains(t, " postinstall$ ") || strings.Contains(t, " prepare$ "))):
		return "pnpm", true
	case strings.HasPrefix(t, "Collecting ") ||
		strings.HasPrefix(t, "Using cached ") ||
		strings.HasPrefix(t, "Requirement already satisfied: ") ||
		(strings.HasPrefix(t, "Preparing metadata ") && strings.HasSuffix(t, " done")) ||
		(strings.HasPrefix(t, "Getting requirements to build wheel ") && strings.HasSuffix(t, " done")) ||
		(strings.HasPrefix(t, "Building wheel for ") && strings.HasSuffix(t, " done")) ||
		strings.HasPrefix(t, "Created wheel for ") ||
		strings.HasPrefix(t, "Stored in directory: ") ||
		isPipProgressBarLine(t):
		return "pip", true
	case strings.HasPrefix(t, "Compiling ") ||
		strings.HasPrefix(t, "Checking ") ||
		strings.HasPrefix(t, "Downloaded ") ||
		strings.HasPrefix(t, "Fresh ") ||
		strings.HasPrefix(t, "Locking ") ||
		strings.HasPrefix(t, "Updating "):
		return "cargo", true
	case strings.HasPrefix(t, "Downloading ") || strings.HasPrefix(t, "Fetching ") || strings.HasPrefix(t, "Resolving "):
		return "pkg", true
	default:
		return "", false
	}
}

func samePkgProgressGroup(a, b string) (merged string, ok bool) {
	if a == b {
		return a, true
	}
	if a == "pkg" {
		return b, true
	}
	if b == "pkg" {
		return a, true
	}
	return "", false
}

func foldCompilerDiagsAndRepeats(lines []string) ([]string, int) {
	type diagEntry struct {
		startIdx int
		endIdx   int
		file     string
		lineCol  string
		code     string
		groupID  int
	}
	var diags []diagEntry
	var sigToGroup map[string]int
	var groups [][]int
	var sigBuf []byte

	for i := 0; i < len(lines); {
		f, lc, code, msg, ok := parseCompilerDiagLine(lines[i])
		if !ok {
			i++
			continue
		}
		if sigToGroup == nil {
			sigToGroup = make(map[string]int, 8)
		}
		sigBuf = append(sigBuf[:0], f...)
		sigBuf = append(sigBuf, '|')
		sigBuf = append(sigBuf, code...)
		sigBuf = append(sigBuf, '|')
		sigBuf = append(sigBuf, msg...)
		end := i + 1
		for end < len(lines) && end < i+3 {
			nxt := lines[end]
			if !strings.HasPrefix(nxt, "  ") || isJSStackFrameLine(nxt) {
				break
			}
			if _, _, _, _, isNextDiag := parseCompilerDiagLine(nxt); isNextDiag {
				break
			}
			sigBuf = append(sigBuf, '\n')
			sigBuf = append(sigBuf, nxt...)
			end++
		}
		gid, exists := sigToGroup[string(sigBuf)]
		if !exists {
			gid = len(groups)
			sigToGroup[string(sigBuf)] = gid
			groups = append(groups, nil)
		}
		diagIdx := len(diags)
		diags = append(diags, diagEntry{
			startIdx: i,
			endIdx:   end,
			file:     f,
			lineCol:  lc,
			code:     code,
			groupID:  gid,
		})
		groups[gid] = append(groups[gid], diagIdx)
		i = end
	}

	out := make([]string, 0, len(lines))
	folded := 0
	diagCursor := 0
	for i := 0; i < len(lines); {
		for diagCursor < len(diags) && diags[diagCursor].startIdx < i {
			diagCursor++
		}
		if diagCursor < len(diags) && diags[diagCursor].startIdx == i {
			ent := diags[diagCursor]
			grp := groups[ent.groupID]
			if len(grp) >= 3 {
				if grp[0] == diagCursor {
					for k := ent.startIdx; k < ent.endIdx; k++ {
						out = append(out, lines[k])
					}
					locs := make([]string, 0, len(grp)-1)
					for _, gIdx := range grp[1:] {
						locs = append(locs, diags[gIdx].lineCol)
					}
					label := ent.code
					if label == "" {
						label = "similar diagnostics"
					}
					out = append(out, fmt.Sprintf("[... +%d more %s in %s at %s (%d total)]", len(grp)-1, label, ent.file, formatLocSampleList(locs), len(grp)))
					folded += len(grp) - 1
				}
				diagCursor++
				i = ent.endIdx
				continue
			}
			for k := ent.startIdx; k < ent.endIdx; k++ {
				out = append(out, lines[k])
			}
			diagCursor++
			i = ent.endIdx
			continue
		}

		// Fold alternating Go test RUN/PASS pairs (>= 4 pairs = 8 lines)
		if strings.HasPrefix(lines[i], "=== RUN ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "--- PASS: ") {
			j := i + 2
			for j+1 < len(lines) && strings.HasPrefix(lines[j], "=== RUN ") && strings.HasPrefix(lines[j+1], "--- PASS: ") {
				j += 2
			}
			pairs := (j - i) / 2
			if pairs >= 4 {
				out = append(out,
					lines[i], lines[i+1],
					fmt.Sprintf("... [folded %d passing test cases (%d total)] ...", pairs-2, pairs),
					lines[j-2], lines[j-1],
				)
				folded += (pairs - 2) * 2
				i = j
				continue
			}
		}

		// Fold consecutive exact identical non-empty lines (>= 2 in distill mode)
		if strings.TrimSpace(lines[i]) != "" {
			j := i + 1
			for j < len(lines) && lines[j] == lines[i] {
				j++
			}
			if j-i >= 2 {
				out = append(out, lines[i], fmt.Sprintf("[... repeated %d more times]", j-i-1))
				folded += j - i - 1
				i = j
				continue
			}
		}

		// Fold consecutive package-manager / build progress lines (cargo, pip, npm, pnpm; >= 4 lines)
		if kind, ok := packageManagerProgressKind(lines[i]); ok {
			mergedKind := kind
			j := i + 1
			for j < len(lines) {
				nextKind, nextOK := packageManagerProgressKind(lines[j])
				if !nextOK {
					break
				}
				nextMerged, same := samePkgProgressGroup(mergedKind, nextKind)
				if !same {
					break
				}
				mergedKind = nextMerged
				j++
			}
			if j-i >= 4 {
				label := "build/install steps"
				switch mergedKind {
				case "cargo":
					label = "cargo build steps"
				case "pip":
					label = "pip install steps"
				case "npm":
					label = "npm install steps"
				case "pnpm":
					label = "pnpm install steps"
				}
				out = append(out, lines[i], fmt.Sprintf("... [folded %d %s (%d total)] ...", j-i-2, label, j-i), lines[j-1])
				folded += j - i - 2
				i = j
				continue
			}
		}

		// Fold consecutive parameterized passing/info lines (>= 4 consecutive lines sharing normalized template)
		t := strings.TrimSpace(lines[i])
		if t != "" && (strings.HasPrefix(t, "✓ ") || strings.HasPrefix(t, "--- PASS: ") || isFoldableRepeatedLogLine(t)) {
			tmpl := normalizeLogSignatureText(t)
			j := i + 1
			for j < len(lines) {
				nt := strings.TrimSpace(lines[j])
				if nt == "" || normalizeLogSignatureText(nt) != tmpl {
					break
				}
				j++
			}
			if j-i >= 4 {
				out = append(out, lines[i], fmt.Sprintf("... [folded %d similar lines (%d total)] ...", j-i-2, j-i), lines[j-1])
				folded += j - i - 2
				i = j
				continue
			}
		}

		out = append(out, lines[i])
		i++
	}
	return out, folded
}

func distillLogOutputDeterministic(cleaned string, origRunes int) string {
	lines := strings.Split(cleaned, "\n")
	if len(lines) < 10 {
		runes := []rune(cleaned)
		if len(runes) <= 1300 {
			return ""
		}
		omitted := len(runes) - 1200
		return fmt.Sprintf("%s\n... [Babel 已折叠中间 %d 字] ...\n%s", string(runes[:800]), omitted, string(runes[len(runes)-400:]))
	}

	// Pass 1: Line-wise NDJSON/JSONL folding (both pure NDJSON streams and embedded NDJSON runs).
	cur := make([]string, 0, len(lines))
	totalFolded := 0
	pureNDJSON := false
	for i := 0; i < len(lines); {
		if isNDJSONLineCandidate(strings.TrimSpace(lines[i])) {
			j := i
			for j < len(lines) && isNDJSONLineCandidate(strings.TrimSpace(lines[j])) {
				j++
			}
			if j-i >= 6 {
				if foldedRun, count := distillNDJSONRun(lines[i:j]); count > 0 {
					cur = append(cur, foldedRun...)
					totalFolded += count
					if i == 0 && j == len(lines) {
						pureNDJSON = true
					}
					i = j
					continue
				}
			}
		}
		cur = append(cur, lines[i])
		i++
	}
	if pureNDJSON && totalFolded > 0 {
		header := fmt.Sprintf("[Babel NDJSON 蒸馏：原 %d 条记录 / %d 字，保留首尾、唯一结构与异常记录，已折叠 %d 条重复记录]", len(lines), origRunes, totalFolded)
		return header + "\n" + strings.Join(cur, "\n")
	}

	// Pass 2: Stack-trace folding (JS/TS node_modules/runtime/recursive & Go stdlib/repeated frames).
	var stackFolded int
	cur, stackFolded = foldStackTracesInLines(cur)
	totalFolded += stackFolded

	// Pass 2b: Large Markdown table (>2KB) folding outside code fences.
	if len(cleaned) >= 2048 && strings.Contains(cleaned, "|") {
		var tableFolded int
		cur, tableFolded = distillLargeMarkdownTablesLines(cur)
		totalFolded += tableFolded
	}

	// Pass 2c: Test-runner passing-run folding (parallel go test, pytest, cargo test, jest/vitest).
	if strings.Contains(cleaned, "--- PASS:") || strings.Contains(cleaned, "PASSED") || strings.Contains(cleaned, " ... ok") || strings.Contains(cleaned, "✓ ") || strings.Contains(cleaned, "√ ") {
		var testFolded int
		cur, testFolded = distillTestRunnerLines(cur)
		totalFolded += testFolded
	}

	// Pass 2d: Anomaly-preserving columnar table folding (kubectl, docker ps, psql/mysql).
	if len(cur) >= 10 && (strings.Contains(cleaned, "  ") || strings.Contains(cleaned, "|")) {
		var colFolded int
		cur, colFolded = distillColumnarTablesLines(cur)
		totalFolded += colFolded
	}

	// Pass 2e: Multi-line Rust/Clippy diagnostic blocks and ESLint stylish runs.
	if len(cur) >= 6 && (strings.Contains(cleaned, "--> ") || strings.Contains(cleaned, " error ") || strings.Contains(cleaned, " warning ")) {
		var blockFolded int
		cur, blockFolded = distillCompilerBlocksLines(cur)
		totalFolded += blockFolded
	}

	// Pass 3: Compiler diagnostic deduplication & repeated warning/retry/test folding.
	var diagFolded int
	cur, diagFolded = foldCompilerDiagsAndRepeats(cur)
	totalFolded += diagFolded

	if totalFolded > 0 && len(cur) < 55 {
		header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
		return header + "\n" + strings.Join(cur, "\n")
	}

	// Pass 4: Long unstructured log fallback (preserve head, tail, and diagnostic lines).
	total := len(cur)
	if total < 10 {
		if totalFolded > 0 {
			header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
			return header + "\n" + strings.Join(cur, "\n")
		}
		return ""
	}
	keep := make([]bool, total)
	headEnd := distillLogHeadLines
	if headEnd > total {
		headEnd = total
	}
	for i := 0; i < headEnd; i++ {
		keep[i] = true
	}
	tailStart := total - distillLogTailLines
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for i := tailStart; i < total; i++ {
		keep[i] = true
	}
	diagCount := 0
	for i := headEnd; i < tailStart && diagCount < distillLogMaxDiagLines; i++ {
		if distillDiagMarkerRE.MatchString(cur[i]) {
			keep[i] = true
			diagCount++
		}
	}
	for i := 0; i < total; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		if j-i < 3 {
			for k := i; k < j; k++ {
				keep[k] = true
			}
		}
		i = j
	}
	omittedTotal := 0
	for i := 0; i < total; i++ {
		if !keep[i] {
			omittedTotal++
		}
	}
	if omittedTotal == 0 {
		if totalFolded > 0 {
			header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
			return header + "\n" + strings.Join(cur, "\n")
		}
		return ""
	}
	var out []string
	out = append(out, fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与关键诊断行，原 %d 行 / %d 字，已折叠 %d 行]", len(lines), origRunes, omittedTotal+totalFolded))
	for i := 0; i < total; {
		if keep[i] {
			out = append(out, cur[i])
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		out = append(out, fmt.Sprintf("... [omitted %d lines] ...", j-i))
		i = j
	}
	return strings.Join(out, "\n")
}

func distillToolResultLogOrText(cleaned string, origRunes int) string {
	return distillLogOutputDeterministic(cleaned, origRunes)
}

// distillToolResultDeterministic performs <1ms structural distillation of oversized
// historical tool_result payloads (large source files, JSON arrays/objects, or long
// build/test logs). It runs strictly after turn/prefix guards and enforces minimum
// token savings gates (>=40% in epoch mode so cache rewrites pay off rapidly; >=25%
// in aggressive mode).
func distillToolResultDeterministic(original, encoding, mode string) (string, int, int, bool) {
	if mode != "epoch" && mode != "aggressive" {
		return original, 0, 0, false
	}
	trimmedOrig := strings.TrimSpace(original)
	if strings.HasPrefix(trimmedOrig, "[Babel ") {
		return original, 0, 0, false
	}
	origRunes := utf8.RuneCountInString(trimmedOrig)
	if origRunes < minToolResultDistillRunes {
		return original, 0, 0, false
	}
	origCount, err := measureTokens(original, encoding)
	if err != nil || origCount.Tokens <= 0 {
		return original, 0, 0, false
	}
	cleaned := original
	if strings.IndexByte(cleaned, '\x1b') >= 0 {
		if strings.Contains(cleaned, "\x1b]") {
			cleaned = localANSIOSCRE.ReplaceAllString(cleaned, "")
		}
		if strings.Contains(cleaned, "\x1b[") {
			cleaned = localANSIEscapeRE.ReplaceAllString(cleaned, "")
		}
	}
	if strings.IndexByte(cleaned, '\r') >= 0 {
		cleaned = resolveTerminalCRProgress(cleaned)
	}
	trimmed := strings.TrimSpace(cleaned)

	var distilled string
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		var parsed any
		if dec.Decode(&parsed) == nil {
			var extra any
			if dec.Decode(&extra) == io.EOF {
				if marshaled, mErr := json.Marshal(distillJSONNode(parsed, 0)); mErr == nil {
					distilled = string(marshaled)
				}
			}
		}
	}
	if distilled == "" {
		if looksLikeGitDiff(cleaned) {
			distilled = distillGitDiffLines(strings.Split(cleaned, "\n"))
		} else {
			if looksLikeDirListing(cleaned) {
				distilled = distillDirListingLines(strings.Split(cleaned, "\n"), origRunes)
			}
			if distilled == "" {
				isGrep := looksLikeGrepOutput(cleaned)
				if isGrep {
					distilled = distillGrepSearchLines(strings.Split(cleaned, "\n"), origRunes)
				}
				if distilled == "" && !isGrep {
					if looksLikeCodeToolOutput(cleaned) {
						distilled = distillToolResultCode(strings.Split(cleaned, "\n"), origRunes)
					} else {
						distilled = distillToolResultLogOrText(cleaned, origRunes)
					}
				}
			}
		}
	}
	if strings.TrimSpace(distilled) == "" || distilled == original {
		return original, origCount.Tokens, origCount.Tokens, false
	}
	compCount, err := measureTokens(distilled, encoding)
	if err != nil || compCount.Tokens <= 0 || compCount.Tokens >= origCount.Tokens {
		return original, origCount.Tokens, origCount.Tokens, false
	}
	if mode == "epoch" {
		if compCount.Tokens*100 > origCount.Tokens*60 {
			return original, origCount.Tokens, origCount.Tokens, false
		}
	} else if compCount.Tokens*100 > origCount.Tokens*75 {
		return original, origCount.Tokens, origCount.Tokens, false
	}
	return distilled, origCount.Tokens, compCount.Tokens, true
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

// buildLocalFastCompileResp 构造短文本直通或本地无损压缩的完整 CompileResp。
func buildLocalFastCompileResp(original, compiled, dialectName, encoding, strategy, reason string, cacheHit bool) (CompileResp, error) {
	out := CompileResp{
		Compiled:   compiled,
		Dialect:    dialectName,
		CacheHit:   cacheHit,
		Strategy:   strategy,
		Reason:     reason,
		Validation: newValidation("passed", "local_fast"),
	}
	if err := fillCompileStats(&out, original, encoding); err != nil {
		return out, err
	}
	out.Audit = fmt.Sprintf("[PASS] %s；无需模型往返", reason)
	return out, nil
}

// tryFastCompileStrategy 根据 CompileReq.Strategy 决定是否走 <1ms 本地压缩 / 短文本直通：
//   - Strategy == "" 或 "deep"：返回 handled=false，保持现有 LLM 编译与单测/eval 行为完全一致。
//   - Strategy == "local"：永远只做 Tier-0 本地压缩，零 LLM 调用。
//   - Strategy == "auto"：非自然语言载荷、短于 180 runes 或短于 80 tokens 时走 Tier-0 / 直通，跳过 LLM 避免等待与膨胀。
func tryFastCompileStrategy(req CompileReq, p Profile, dialect Dialect) (CompileResp, bool, error) {
	strategy := normalizeCompileStrategy(req.Strategy)
	if strategy != "local" && strategy != "auto" {
		return CompileResp{}, false, nil
	}

	trimmed := strings.TrimSpace(req.Text)
	origCount, err := measureTokens(req.Text, p.TokenEncoding)
	if err != nil {
		return CompileResp{}, true, &TokenMeasurementError{Encoding: p.TokenEncoding, Err: err}
	}

	if strategy == "local" {
		comp, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, comp, dialect.Name, p.TokenEncoding,
				"local_fast", "极速本地无损压缩（<1ms，零 LLM 调用）", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", "原文已足够紧凑，原样直通（<1ms）", false,
		)
		return resp, true, buildErr
	}

	// strategy == "auto"
	runeLen := utf8.RuneCountInString(trimmed)
	if isNonProsePayload(req.Text) || runeLen < autoMinLLMRunes || origCount.Tokens < autoMinLLMTokens {
		comp, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, comp, dialect.Name, p.TokenEncoding,
				"local_fast", "短文本/结构化内容采用本地无损压缩（<1ms），跳过 LLM 避免耗时与膨胀", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", fmt.Sprintf("短文本低于 LLM 压缩收益阈值（<%d 字或 <%d token），原样直通（<1ms）", autoMinLLMRunes, autoMinLLMTokens), false,
		)
		return resp, true, buildErr
	}
	if comp := measureLiteralComposition(req.Text, p.TokenEncoding); isLiteralDominatedForAuto(comp) {
		c, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, c, dialect.Name, p.TokenEncoding,
				"local_fast", "字面量/JSON 占比较高，采用本地无损压缩（<1ms），跳过低收益 LLM 往返", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", fmt.Sprintf("受保护字面量/JSON 占比偏高 (%.1f%%，含 JSON %.1f%%，可改写散文仅 %d tok)，自动直通避免低收益 LLM 往返（可用 deep 强制编译）", comp.ProtectedRatio*100, comp.JSONRatio*100, comp.ProseTokens), false,
		)
		return resp, true, buildErr
	}
	return CompileResp{}, false, nil
}
