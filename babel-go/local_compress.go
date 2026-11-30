package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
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
	localHRRuleRE        = regexp.MustCompile(`^(?:-[ \t]*){3,}$|^(?:=[ \t]*){3,}$|^(?:\*[ \t]*){3,}$|^(?:_[ \t]*){3,}$|^(?:─[ \t]*){3,}$|^(?:═[ \t]*){3,}$|^(?:━[ \t]*){3,}$`)
	localTableSepCellRE  = regexp.MustCompile(`^(:?)-{3,}(:?)$`)
	localListPrefixRE    = regexp.MustCompile(`^(?:[-*+]\s+|\d+[.)]\s+)`)
	localURLRE           = regexp.MustCompile(`https?://[^\s<>()]+`)
	localANSIEscapeRE    = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	localANSIOSCRE       = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	localXMLWrapperTagRE = regexp.MustCompile(`^<(/?)(?:instructions|rules|context|examples|constraints|system)>$`)
)

type localBoilerplateRule struct {
	prefix      string
	replacement string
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
	{prefix: "For your reference, ", replacement: "", lineStart: true, caseFold: true},
	{prefix: "In order to ", replacement: "To ", lineStart: true, caseFold: false},
	{prefix: "需要注意的是，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要注意的是,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "需要提醒的是,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意，", replacement: "", lineStart: true, caseFold: false},
	{prefix: "请注意,", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "温馨提示:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "友情提示:", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明：", replacement: "", lineStart: true, caseFold: false},
	{prefix: "特别说明:", replacement: "", lineStart: true, caseFold: false},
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

func buildLocalProtectionMask(text string) []bool {
	mask := outlineLiteralMask(text)
	for _, span := range localURLRE.FindAllStringIndex(text, -1) {
		for i := span[0]; i < span[1] && i < len(mask); i++ {
			mask[i] = true
		}
	}
	return mask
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

	type cellSlice struct {
		text     string
		unmasked bool
	}
	var cells []cellSlice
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
				unmasked: isUnmaskedRange(segMask, l, r),
			})
			cellStart = i + 1
		}
	}
	if len(cells) < 2 {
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
		if !c.unmasked || !localTableSepCellRE.MatchString(c.text) {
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
			cellText = localTableSepCellRE.ReplaceAllString(cellText, "${1}---${2}")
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
	return strings.ContainsRune("，。；：！？（）【】、", r)
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func stripUnmaskedBoilerplate(line string, lineMask []bool) string {
	cur := line
	curMask := lineMask
	for pass := 0; pass < 8; pass++ {
		if pass > 0 {
			curMask = buildLocalProtectionMask(cur)
		}
		next, changed := stripUnmaskedBoilerplatePass(cur, curMask)
		if !changed {
			return cur
		}
		cur = next
	}
	return cur
}

func stripUnmaskedBoilerplatePass(line string, lineMask []bool) (string, bool) {
	if len(lineMask) != len(line) {
		return line, false
	}
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	prefixEnd := lead
	if loc := localListPrefixRE.FindStringIndex(line[lead:]); loc != nil && loc[0] == 0 {
		prefixEnd = lead + loc[1]
	}

	// Only rewrite exact leading phrase at content start if that span is unmasked.
	for _, rule := range localBoilerplateRules {
		if !rule.lineStart {
			continue
		}
		candStart := prefixEnd
		candEnd := candStart + len(rule.prefix)
		if candEnd >= len(line) || !isUnmaskedRange(lineMask, candStart, candEnd) {
			continue
		}
		matched := false
		if rule.caseFold {
			matched = strings.EqualFold(line[candStart:candEnd], rule.prefix)
		} else {
			matched = line[candStart:candEnd] == rule.prefix
		}
		if !matched {
			continue
		}
		rest := line[candEnd:]
		if strings.TrimSpace(rest) == "" {
			continue
		}
		// Avoid altering capitalization awkwardly when dropping an uppercase English lead-in
		// would leave a lowercase letter unless a replacement capitalizes it.
		return line[:candStart] + rule.replacement + rest, true
	}

	// Safe mid-sentence literal replacement (" in order to " -> " to ") only when unmasked.
	for _, rule := range localBoilerplateRules {
		if rule.lineStart {
			continue
		}
		idx := strings.Index(line[prefixEnd:], rule.prefix)
		for idx >= 0 {
			absStart := prefixEnd + idx
			absEnd := absStart + len(rule.prefix)
			if absEnd < len(line) && isUnmaskedRange(lineMask, absStart, absEnd) {
				updated := line[:absStart] + rule.replacement + line[absEnd:]
				// Mask lengths shift after rewrite; one safe match per pass avoids mask drift.
				return updated, true
			}
			nextOffset := absEnd
			if nextOffset >= len(line) {
				break
			}
			rel := strings.Index(line[nextOffset:], rule.prefix)
			if rel < 0 {
				break
			}
			idx = (nextOffset - prefixEnd) + rel
		}
	}
	return line, false
}

func collapseUnmaskedInlineSpaces(line string, lineMask []bool) string {
	if len(lineMask) != len(line) {
		return line
	}
	lead := 0
	for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
		lead++
	}
	var b strings.Builder
	b.Grow(len(line))
	b.WriteString(line[:lead])
	var prevRune rune
	pendingSpace := false
	pendingHasASCII := false
	for i := lead; i < len(line); {
		r, w := utf8.DecodeRuneInString(line[i:])
		unmasked := isUnmaskedRange(lineMask, i, i+w)
		if unmasked && (r == ' ' || r == '\t' || r == '\u3000') {
			pendingSpace = true
			if r != '\u3000' {
				pendingHasASCII = true
			}
			i += w
			continue
		}
		if pendingSpace {
			suppressForCJK := (prevRune != 0 && isCJKPunct(prevRune)) || (unmasked && isCJKPunct(r))
			if prevRune != 0 && !suppressForCJK && (pendingHasASCII || (isASCIIAlphaNum(prevRune) && isASCIIAlphaNum(r))) {
				b.WriteByte(' ')
			}
			pendingSpace = false
			pendingHasASCII = false
		}
		b.WriteString(line[i : i+w])
		prevRune = r
		i += w
	}
	return b.String()
}

// compactInlineJSONSpans minifies valid JSON objects/arrays embedded inline or on their own lines
// outside YAML frontmatter, quotes, and Markdown code fences, preserving exact key order and numbers.
func compactInlineJSONSpans(text string) string {
	if !strings.Contains(text, "{") && !strings.Contains(text, "[") {
		return text
	}
	codeMask, fmEnd := findCodeAndFrontmatterMasks(text)
	skipMask := buildLocalProtectionMask(text)
	spans := findValidJSONSpansOutsideFences(text, skipMask, codeMask, fmEnd)
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	last := 0
	changed := false
	for _, span := range spans {
		cand := text[span[0]:span[1]]
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(cand)); err == nil && compact.Len() < len(cand) {
			out.WriteString(text[last:span[0]])
			out.Write(compact.Bytes())
			last = span[1]
			changed = true
		}
	}
	if !changed {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

// localCompressDeterministic 在毫秒内执行零 LLM、严格保真（避开代码围栏/引文/URL/字面量/数字/否定）
// 的本地确定性压缩；仅当本地不变量全部通过且目标 Token 严格减少时才会采用。
func localCompressDeterministic(original, encoding string, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	origCount, err := measureTokens(original, encoding)
	if err != nil {
		return original, 0, 0, false
	}
	origTok = origCount.Tokens

	trimmed := strings.TrimSpace(original)
	if trimmed == "" {
		return original, origTok, origTok, false
	}

	// 1) Pure JSON fast-path: minify whitespace cleanly when valid.
	first, last := trimmed[0], trimmed[len(trimmed)-1]
	if ((first == '{' && last == '}') || (first == '[' && last == ']')) && json.Valid([]byte(trimmed)) {
		var buf bytes.Buffer
		if json.Compact(&buf, []byte(trimmed)) == nil {
			cand := buf.String()
			if cand != "" && cand != original && len(checkDeterministicInvariants(original, cand, requiredKeywords)) == 0 {
				if after, mErr := measureTokens(cand, encoding); mErr == nil && after.Tokens < origTok {
					return cand, origTok, after.Tokens, true
				}
			}
		}
		return original, origTok, origTok, false
	}

	// 2) Prose / Markdown lossless pass with full literal mask protection.
	work := stripUnmaskedHTMLComments(original)
	work = compactInlineJSONSpans(work)
	mask := buildLocalProtectionMask(work)
	type rawLine struct {
		start int
		end   int
		text  string
		mask  []bool
	}
	var lines []rawLine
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
		lines = append(lines, rawLine{
			start: pos,
			end:   contentEnd,
			text:  work[pos:contentEnd],
			mask:  mask[pos:contentEnd],
		})
		if relNL < 0 {
			break
		}
		pos = end + 1
	}

	outLines := make([]string, 0, len(lines))
	blankRun := 0
	inFrontmatter := false
	prevRawBlank := true
	for idx, ln := range lines {
		lineText := ln.text
		lineMask := ln.mask

		// Strip trailing horizontal whitespace while unmasked.
		tEnd := len(lineText)
		for tEnd > 0 && (lineText[tEnd-1] == ' ' || lineText[tEnd-1] == '\t') && !lineMask[tEnd-1] {
			tEnd--
		}
		lineText = lineText[:tEnd]
		lineMask = lineMask[:tEnd]

		allUnmasked := isUnmaskedRange(lineMask, 0, len(lineMask))
		trimmedLine := strings.TrimSpace(lineText)

		// Preserve YAML frontmatter delimiters and contents intact.
		if idx == 0 && allUnmasked && trimmedLine == "---" {
			inFrontmatter = true
			prevRawBlank = false
			outLines = append(outLines, lineText)
			continue
		}
		if inFrontmatter {
			if allUnmasked && (trimmedLine == "---" || trimmedLine == "...") {
				inFrontmatter = false
			}
			prevRawBlank = trimmedLine == ""
			outLines = append(outLines, lineText)
			continue
		}

		// Drop standalone decorative horizontal rules when preceded by a blank line
		// (preserving Setext H1/H2 underlines like "Heading\n---").
		if prevRawBlank && allUnmasked && trimmedLine != "" && localHRRuleRE.MatchString(trimmedLine) {
			prevRawBlank = true
			continue
		}
		prevRawBlank = trimmedLine == ""

		// Collapse excess unmasked blank lines (keep at most 1 blank line between blocks,
		// and omit blank lines immediately inside standalone opening XML wrapper tags).
		if trimmedLine == "" && allUnmasked {
			if len(outLines) == 0 {
				continue
			}
			prevLine := outLines[len(outLines)-1]
			if localXMLWrapperTagRE.MatchString(prevLine) && !strings.HasPrefix(prevLine, "</") {
				continue
			}
			blankRun++
			if blankRun > 1 {
				continue
			}
			outLines = append(outLines, "")
			continue
		}
		blankRun = 0

		// Table formatting vs ordinary inline spacing & boilerplate cleanup.
		if allUnmasked && localXMLWrapperTagRE.MatchString(trimmedLine) {
			if strings.HasPrefix(trimmedLine, "</") && len(outLines) > 0 && outLines[len(outLines)-1] == "" {
				outLines = outLines[:len(outLines)-1]
			}
			outLines = append(outLines, trimmedLine)
			continue
		}
		if strings.HasPrefix(trimmedLine, "|") && strings.HasSuffix(trimmedLine, "|") && strings.Count(trimmedLine, "|") >= 2 {
			lineText = compactMarkdownTableLine(lineText, lineMask)
		} else {
			lineText, lineMask = compactOverIndentedListLine(lineText, lineMask)
			formatted := compactUnmaskedATXHeading(lineText, lineMask)
			if len(formatted) != len(lineText) {
				lineMask = lineMask[:len(formatted)]
			}
			collapsed := collapseUnmaskedInlineSpaces(formatted, lineMask)
			if len(collapsed) == len(formatted) {
				// Mask offsets remain valid when no bytes were removed.
				lineText = stripUnmaskedBoilerplate(collapsed, lineMask)
			} else {
				// Recompute slice-local mask after collapsing spaces so boilerplate check stays aligned.
				subMask := buildLocalProtectionMask(collapsed)
				lineText = stripUnmaskedBoilerplate(collapsed, subMask)
			}
		}
		outLines = append(outLines, lineText)
	}

	for len(outLines) > 0 && outLines[len(outLines)-1] == "" {
		outLines = outLines[:len(outLines)-1]
	}

	candidate := strings.Join(outLines, "\n")
	if strings.TrimSpace(candidate) == "" || candidate == original {
		return original, origTok, origTok, false
	}
	if len(checkDeterministicInvariants(original, candidate, requiredKeywords)) > 0 {
		return original, origTok, origTok, false
	}
	afterCount, err := measureTokens(candidate, encoding)
	if err != nil || afterCount.Tokens >= origTok {
		return original, origTok, origTok, false
	}
	return candidate, origTok, afterCount.Tokens, true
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
	if !localListPrefixRE.MatchString(line[lead:]) {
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
// standing on their own lines outside Markdown code fences.
func compactEmbeddedJSONBlocks(text string) string {
	if !strings.Contains(text, "\n") || (!strings.Contains(text, "{") && !strings.Contains(text, "[")) {
		return text
	}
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
				jsonStart := i + ws
				jsonEnd, steps, ok := scanBalancedJSONEndBudget(text, jsonStart, budget)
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
	if start >= len(text) || maxSteps <= 0 || (text[start] != '{' && text[start] != '[') {
		return 0, 0, false
	}
	limit := len(text)
	if start+maxInlineJSONSpanBytes < limit {
		limit = start + maxInlineJSONSpanBytes
	}
	if start+maxSteps < limit {
		limit = start + maxSteps
	}
	stack := make([]byte, 0, 16)
	inString := false
	escaped := false
	steps := 0
	for i := start; i < limit; i++ {
		steps++
		b := text[i]
		if inString {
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
			inString = true
		case '{':
			if len(stack) >= maxJSONScanDepth {
				return 0, steps, false
			}
			stack = append(stack, '}')
		case '[':
			if len(stack) >= maxJSONScanDepth {
				return 0, steps, false
			}
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != b {
				return 0, steps, false
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, steps, true
			}
		}
	}
	return 0, steps, false
}

func stripANSIBaselineForToolResult(original string) string {
	noCSI := localANSIEscapeRE.ReplaceAllString(original, "")
	return localANSIOSCRE.ReplaceAllStringFunc(noCSI, func(seq string) string {
		if urls := localURLRE.FindAllString(seq, -1); len(urls) > 0 {
			return " " + strings.Join(urls, " ") + " "
		}
		return ""
	})
}

func tryToolResultCandidate(baseline, original, work, encoding string, origTokens int, requiredKeywords []string) (string, int, bool) {
	if cand, _, compTok, changed := localCompressDeterministic(work, encoding, requiredKeywords); changed && compTok < origTokens {
		if len(checkDeterministicInvariants(baseline, cand, requiredKeywords)) == 0 {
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
	if !strings.Contains(rest, "   ") {
		return line, false
	}
	// Protect bytes masked by fenced/inline code as well as line-local inline code and balanced quotes.
	protected := make([]bool, len(rest))
	for i := 0; i < len(rest); i++ {
		if lead+i < len(lineCodeMask) && lineCodeMask[lead+i] {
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
	for i := 0; i < len(rest); {
		if rest[i] == ' ' && !protected[i] {
			j := i
			for j < len(rest) && rest[j] == ' ' && !protected[j] {
				j++
			}
			if j-i >= 3 {
				b.WriteString("  ")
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
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			prev = ""
			run = 0
			continue
		}
		if trimmed == prev {
			run++
			if run >= 3 {
				return true
			}
		} else {
			prev = trimmed
			run = 1
		}
	}
	return false
}

// collapseRepeatedToolLines folds >= 3 consecutive identical non-empty lines
// outside YAML frontmatter and Markdown code fences into the first line plus
// an explicit exact repeat-count marker.
func collapseRepeatedToolLines(text string) string {
	if !hasConsecutiveRepeatedLines(text) {
		return text
	}
	codeMask, fmEnd := findCodeAndFrontmatterMasks(text)
	rawLines := strings.Split(text, "\n")
	if len(rawLines) < 3 {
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
		if off < fmEnd || (off < len(codeMask) && codeMask[off]) {
			return "", "", "", false
		}
		raw := rawLines[idx]
		trimmedCR := strings.TrimSuffix(raw, "\r")
		cr := ""
		if len(trimmedCR) != len(raw) {
			cr = "\r"
		}
		trimmed := strings.TrimSpace(trimmedCR)
		if trimmed == "" {
			return "", "", "", false
		}
		lead := 0
		for lead < len(trimmedCR) && (trimmedCR[lead] == ' ' || trimmedCR[lead] == '\t') {
			lead++
		}
		return trimmed, trimmedCR[:lead], cr, true
	}

	out := make([]string, 0, len(rawLines))
	changed := false
	for i := 0; i < len(rawLines); {
		trimmed, indent, cr, ok := lineEligible(i)
		if !ok {
			out = append(out, rawLines[i])
			i++
			continue
		}
		j := i + 1
		for j < len(rawLines) {
			nextTrimmed, _, _, nextOK := lineEligible(j)
			if !nextOK || nextTrimmed != trimmed {
				break
			}
			j++
		}
		if runLen := j - i; runLen >= 3 {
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
	cleanedANSI := localANSIEscapeRE.ReplaceAllString(localANSIOSCRE.ReplaceAllString(original, ""), "")
	withCR := compactEmbeddedJSONBlocks(resolveTerminalCRProgress(cleanedANSI))
	enhanced := collapseRepeatedToolLines(compactWideAlignedColumns(compactDecorativeBannerLines(withCR)))
	if enhanced != withCR {
		if cand, compTok, ok := tryToolResultCandidate(baseline, original, enhanced, encoding, origCount.Tokens, requiredKeywords); ok {
			return cand, origCount.Tokens, compTok, true
		}
	}
	if cand, compTok, ok := tryToolResultCandidate(baseline, original, withCR, encoding, origCount.Tokens, requiredKeywords); ok {
		return cand, origCount.Tokens, compTok, true
	}
	withoutCR := compactEmbeddedJSONBlocks(cleanedANSI)
	if withoutCR != withCR {
		if cand, compTok, ok := tryToolResultCandidate(baseline, original, withoutCR, encoding, origCount.Tokens, requiredKeywords); ok {
			return cand, origCount.Tokens, compTok, true
		}
	}
	return original, origCount.Tokens, origCount.Tokens, false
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
	if props, ok := node["properties"].(map[string]any); ok {
		for k, rawChild := range props {
			if child, ok := rawChild.(map[string]any); ok && check(child, k) {
				return true
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok && check(items, "") {
		return true
	}
	if addl, ok := node["additionalProperties"].(map[string]any); ok && check(addl, "") {
		return true
	}
	for _, combiner := range []string{"anyOf", "oneOf", "allOf"} {
		if list, ok := node[combiner].([]any); ok {
			for _, rawItem := range list {
				if itemMap, ok := rawItem.(map[string]any); ok && check(itemMap, "") {
					return true
				}
			}
		}
	}
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := node[defsKey].(map[string]any); ok {
			for k, rawDef := range defs {
				if defMap, ok := rawDef.(map[string]any); ok && check(defMap, k) {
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
	return hasPrunableJSONSchemaNode(schema, "", 0)
}

func hasPrunableJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
	}
	if s, ok := node["$schema"].(string); ok && s != "" {
		return true
	}
	if desc, ok := node["description"].(string); ok && strings.TrimSpace(desc) == "" {
		return true
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		return true
	}
	if propKey != "" {
		if title, ok := node["title"].(string); ok && strings.EqualFold(strings.TrimSpace(title), propKey) {
			return true
		}
	}
	if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
		return true
	}
	if dep, ok := node["deprecated"].(bool); ok && !dep {
		return true
	}
	if _, ok := node["$comment"].(string); ok {
		return true
	}
	return visitSchemaChildren(node, true, func(child map[string]any, key string) bool {
		return hasPrunableJSONSchemaNode(child, key, depth+1)
	})
}

// compactJSONSchemaLossless prunes strictly zero-semantics schema boilerplate ($schema URI,
// empty descriptions, empty examples arrays, and titles identical to their property key).
func compactJSONSchemaLossless(schema map[string]any) bool {
	return compactJSONSchemaNode(schema, "", 0)
}

func compactJSONSchemaNode(node map[string]any, propKey string, depth int) bool {
	if node == nil || depth > maxSchemaTraversalDepth {
		return false
	}
	mutated := false
	if s, ok := node["$schema"].(string); ok && s != "" {
		delete(node, "$schema")
		mutated = true
	}
	if desc, ok := node["description"].(string); ok && strings.TrimSpace(desc) == "" {
		delete(node, "description")
		mutated = true
	}
	if ex, ok := node["examples"].([]any); ok && len(ex) == 0 {
		delete(node, "examples")
		mutated = true
	}
	if propKey != "" {
		if title, ok := node["title"].(string); ok && strings.EqualFold(strings.TrimSpace(title), propKey) {
			delete(node, "title")
			mutated = true
		}
	}
	if reqs, ok := node["required"].([]any); ok && len(reqs) == 0 {
		delete(node, "required")
		mutated = true
	}
	if dep, ok := node["deprecated"].(bool); ok && !dep {
		delete(node, "deprecated")
		mutated = true
	}
	if _, ok := node["$comment"].(string); ok {
		delete(node, "$comment")
		mutated = true
	}
	if visitSchemaChildren(node, false, func(child map[string]any, key string) bool {
		return compactJSONSchemaNode(child, key, depth+1)
	}) {
		mutated = true
	}
	return mutated
}

func normalizeCompileStrategy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "local", "deep":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func validateCompileStrategy(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "local", "deep":
		return nil
	default:
		return fmt.Errorf("未知编译策略 %q；仅支持 auto / local / deep", raw)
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
