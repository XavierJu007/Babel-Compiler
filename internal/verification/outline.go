package verification

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// These are deliberately narrow layout recognizers, not a Markdown parser or
// a density score. Uncertain text keeps its numbers and reaches semantic review.
var outlineLabelRE = regexp.MustCompile(`^([ ]{0,3})(?:#{1,6}[ \t]+)?([0-9]{1,3}|[一二三四五六七八九十百零〇]+)(\\?[.)、．])([ \t]*)(.+)$`)
var outlineMarkdownHeadingRE = regexp.MustCompile(`^#{1,6}[ \t]+`)
var outlineTreeNumberRE = regexp.MustCompile(`^(?:[0-9]{1,3}|[一二三四五六七八九十百零〇]+)[ \t]+(.+)$`)
var outlineFenceRE = regexp.MustCompile("(?m)^ {0,3}(`{3,}|~{3,})[^\\r\\n]*")
var outlineReferenceRE = regexp.MustCompile(`(?i)\b(?:step|section|chapter|item|rule|clause|paragraph|point)\s+(?:no\.?\s*)?[0-9]+|第\s*[0-9一二三四五六七八九十百零〇]+\s*(?:步|章|节|条|项|段|句|部分)|(?:步骤|章节|条款)\s*[0-9一二三四五六七八九十百零〇]+|(?:参见|详见|见)\s*[(（]?[0-9一二三四五六七八九十百零〇]+[.、)）]|\b(?:see|refer\s+to)\s+[(#]?[0-9]+(?:[.)]|$)`)
var outlineSectionHeadingPrefixRE = regexp.MustCompile(`(?i)^[ \t]*(?:#{1,6}[ \t]+)?(?:第\s*[0-9一二三四五六七八九十百零〇]+\s*[章节条部分]|(?:chapter|section|part|article)\s+(?:no\.?\s*)?[0-9]+)(?:[ \t]*[:：.\-][ \t]*|[ \t]+)(.+)$`)
var outlinePreserveRE = regexp.MustCompile(`(?i)(?:原样保留|保留原|保持原|维持原|沿用原|必须保留|须保留|保留全部|保留所有).{0,12}(?:编号|序号|章节|提纲)|(?:不要|不得|禁止)(?:修改|改变|更改|删除|重排).{0,12}(?:编号|序号|章节)|(?:输出|回答|返回)(?:的)?(?:格式|模板|结构)\s*[:：]|(?:按|按照)(?:以下|下面|原有|指定).{0,12}(?:格式|模板).{0,8}(?:输出|回答|返回)|\b(?:preserve|retain|keep)\s+(?:the\s+)?(?:original\s+)?(?:numbering|numbers|section\s+numbers|outline)|\b(?:output|response|return)\s+(?:format|template|schema)\s*:`)
var outlineDateOrUnitRE = regexp.MustCompile(`(?i)^(?:january|february|march|april|may|june|july|august|september|october|november|december|jan|feb|mar|apr|jun|jul|aug|sep|oct|nov|dec)(?:\b|\.)|^(?:元|万元|秒|分钟|小时|天|月|年|次|件|笔|位|毫秒|kg|g|ms|seconds?|minutes?|hours?|days?|mb|gb|tb|usd|cny)(?:$|\s)`)
var outlineActionRE = regexp.MustCompile(`(?i)^(?:if|when|unless|only|must|shall|please|check|verify|run|execute|send|wait|record|return|use|keep|preserve|ensure|allow|deny|open|save|read|write|delete|clear|retry)\b|^(?:如果|仅当|否则|必须|不得|允许|禁止|请|若|先|再|打开|保存|读取|写入|检查|校验|验证|记录|调用|发送|等待|修改|删除|重试|将)`)

type numberedOutlineLine struct {
	start, end int // Byte span of the label itself, excluding punctuation.
	body       string
	family     string
	number     int  // Zero for Chinese labels; only Arabic labels feed numeric guards.
	digitBody  bool // True when body starts with a digit (requires non-digit siblings in sequence).
}

// Multi-section prose has a fixed tree-format contract. This checks visible
// organization only; semantic validation must still assess the relationships.
func babelStructureIssues(original, candidate string) []string {
	origMask := outlineLiteralMask(original)
	if outlineLabelsProtectedWithMask(original, origMask) || outlineHasOnlyRelationBodyWithMask(original, origMask) {
		return nil
	}
	originalTitles := outlineSourceTitlesWithMask(original, origMask)
	if len(originalTitles) < 2 {
		return nil
	}
	candMask := outlineLiteralMask(candidate)
	var issues []string
	if titles := inheritedOutlineTitlesFromTitles(originalTitles, candidate, candMask); len(titles) > 0 {
		issues = append(issues, "候选仍复刻原章节标题: "+strings.Join(titles, "、"))
	}
	hasTree := treeBranchCountWithMask(candidate, candMask) >= 2
	if !hasTree && isEnglishOnlySource(original) {
		hasTree = bulletBranchCountWithMask(candidate, candMask) >= 2
	}
	if !hasTree {
		issues = append(issues, "多分支正文未组织为树：需至少两个带正文的树分支（├ / └ / ╰）")
	}
	return issues
}

func bulletBranchCount(text string) int {
	return bulletBranchCountWithMask(text, outlineLiteralMask(text))
}

func bulletBranchCountWithMask(text string, mask []bool) int {
	count, offset := 0, 0
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		if line != "" {
			start := offset + len(raw) - len(line)
			if start < len(mask) && !mask[start] && len(line) >= 2 &&
				(line[0] == '-' || line[0] == '*') && (line[1] == ' ' || line[1] == '\t') &&
				strings.TrimSpace(line[2:]) != "" {
				count++
			}
		}
		offset += len(raw) + 1
	}
	return count
}

var unnumberedATXHeadingRE = regexp.MustCompile(`^[ ]{0,3}(#{2,6})[ \t]+(.+?)(?:[ \t]+#+[ \t]*)?$`)

func unnumberedMarkdownHeadingLabel(line string) string {
	m := unnumberedATXHeadingRE.FindStringSubmatch(strings.TrimRight(line, "\r"))
	if len(m) < 3 {
		return ""
	}
	return outlineHeadingLabel(strings.TrimSpace(m[2]))
}

func outlineSourceTitles(text string) map[string]bool {
	return outlineSourceTitlesWithMask(text, outlineLiteralMask(text))
}

func outlineSourceTitlesWithMask(text string, mask []bool) map[string]bool {
	titles := make(map[string]bool)
	for _, line := range numberedOutlineLinesWithMask(text, mask) {
		if title := standaloneOutlineTitle(outlineHeadingLabel(line.body)); title != "" {
			titles[title] = true
		}
	}
	offset := 0
	for _, raw := range strings.Split(text, "\n") {
		if offset < len(mask) && !mask[offset] {
			if body := unnumberedMarkdownHeadingLabel(raw); body != "" {
				if title := standaloneOutlineTitle(body); title != "" {
					titles[title] = true
				}
			}
		}
		offset += len(raw) + 1
	}
	return titles
}

func treeBranchCount(text string) int {
	return treeBranchCountWithMask(text, outlineLiteralMask(text))
}

func treeBranchCountWithMask(text string, mask []bool) int {
	count, offset := 0, 0
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimLeftFunc(raw, func(r rune) bool {
			return unicode.IsSpace(r) || r == '│' || r == '┃'
		})
		if line != "" {
			branch, width := utf8.DecodeRuneInString(line)
			start := offset + len(raw) - len(line)
			if (branch == '├' || branch == '└' || branch == '╰') && start < len(mask) && !mask[start] {
				body := strings.TrimLeftFunc(line[width:], func(r rune) bool {
					return unicode.IsSpace(r) || r >= '─' && r <= '╿'
				})
				if body != "" {
					count++
				}
			}
		}
		offset += len(raw) + 1
	}
	return count
}

// inheritedOutlineTitles detects reuse of the source's chapter organization.
// Removing numbering or decorating the same headings does not reorganize it.
func inheritedOutlineTitles(original, candidate string) []string {
	origMask := outlineLiteralMask(original)
	if outlineLabelsProtectedWithMask(original, origMask) || outlineHasOnlyRelationBodyWithMask(original, origMask) {
		return nil
	}
	originalTitles := outlineSourceTitlesWithMask(original, origMask)
	if len(originalTitles) < 2 {
		return nil
	}
	return inheritedOutlineTitlesFromTitles(originalTitles, candidate, outlineLiteralMask(candidate))
}

func inheritedOutlineTitlesFromTitles(originalTitles map[string]bool, candidate string, candMask []bool) []string {
	plain := []byte(candidate)
	for i, protected := range candMask {
		if protected && plain[i] != '\n' && plain[i] != '\r' {
			plain[i] = ' '
		}
	}
	var copied []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(plain), "\n") {
		body := candidateOutlineHeading(line)
		title := standaloneOutlineTitle(body)
		if title != "" && originalTitles[title] && !seen[title] {
			copied = append(copied, body)
			seen[title] = true
		}
	}
	if len(copied) < 2 {
		return nil
	}
	return copied
}

// Match only a known source heading at the start of a candidate line. Tree
// strokes, Markdown styling and inline label:value bodies can disguise the
// same parallel chapters; their presence alone is not a restructuring signal.
func candidateOutlineHeading(raw string) string {
	line := strings.TrimSpace(raw)
	withoutTree := strings.TrimLeftFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || r >= '─' && r <= '╿'
	})
	hasTree := withoutTree != line
	if !hasTree && (strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t")) {
		return "" // Preserve ordinary indented code.
	}
	line = withoutTree
	if len(line) >= 2 && strings.ContainsRune("-*+", rune(line[0])) && (line[1] == ' ' || line[1] == '\t') {
		line = strings.TrimSpace(line[2:])
	}
	line = outlineMarkdownHeadingRE.ReplaceAllString(line, "")
	if parts := outlineLabelRE.FindStringSubmatch(line); len(parts) != 0 {
		line = parts[5]
	} else if hasTree {
		if parts := outlineTreeNumberRE.FindStringSubmatch(line); len(parts) != 0 {
			line = parts[1]
		}
	}
	line = outlineHeadingLabel(line)
	if colon := strings.IndexAny(line, ":："); colon >= 0 {
		line = line[:colon]
	}
	return outlineHeadingLabel(line)
}

func outlineHeadingLabel(body string) string {
	for {
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(body), ":"), "："))
		for _, marker := range []string{"**", "__"} {
			if len(trimmed) >= 2*len(marker) && strings.HasPrefix(trimmed, marker) && strings.HasSuffix(trimmed, marker) {
				trimmed = strings.TrimSpace(trimmed[len(marker) : len(trimmed)-len(marker)])
			}
		}
		if trimmed == body {
			return body
		}
		body = trimmed
	}
}

// An already compact source need not be restructured when every substantive
// body line expresses a relation or a simple label:value. This exemption is
// for the source, not decoration added to copied candidate chapters.
func outlineHasOnlyRelationBody(text string) bool {
	return outlineHasOnlyRelationBodyWithMask(text, outlineLiteralMask(text))
}

func outlineHasOnlyRelationBodyWithMask(text string, mask []bool) bool {
	plain := []byte(text)
	for i, protected := range mask {
		if protected {
			plain[i] = ' '
		}
	}
	seenRelation := false
	for _, raw := range strings.Split(string(plain), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if parts := outlineLabelRE.FindStringSubmatch(line); len(parts) != 0 {
			if standaloneOutlineTitle(strings.TrimSpace(parts[5])) != "" {
				continue
			}
			line = parts[5]
		} else if body := unnumberedMarkdownHeadingLabel(raw); body != "" && standaloneOutlineTitle(body) != "" {
			continue
		}
		if strings.ContainsAny(line, "∧∨∀∃∈∉⊆→←⇒⇔=<>≤≥") {
			seenRelation = true
			continue
		}
		if colon := strings.IndexAny(line, ":："); colon > 0 && !strings.ContainsAny(line, "。！？!?，,") {
			seenRelation = true
			continue
		}
		return false
	}
	return seenRelation
}

// structuralNumberSpans ignores only labels in ordinary sequential lists which
// start at 1 and have at least a second item. Values inside item bodies remain
// untouched. References or explicit layout requirements conservatively disable
// this exemption for the whole text.
func structuralNumberSpans(text string) [][2]int {
	mask := outlineLiteralMask(text)
	if outlineLabelsProtectedWithMask(text, mask) {
		return nil
	}
	groups := make(map[string][]numberedOutlineLine)
	for _, line := range numberedOutlineLinesWithMask(text, mask) {
		if line.number > 0 {
			groups[line.family] = append(groups[line.family], line)
		}
	}
	var spans [][2]int
	for _, lines := range groups {
		for i := 0; i < len(lines); {
			if lines[i].number != 1 {
				i++
				continue
			}
			end := i + 1
			for end < len(lines) && lines[end].number == end-i+1 {
				end++
			}
			if end-i >= 2 {
				nonDigitCount := 0
				for _, line := range lines[i:end] {
					if !line.digitBody {
						nonDigitCount++
					}
				}
				if nonDigitCount >= 2 {
					for _, line := range lines[i:end] {
						spans = append(spans, [2]int{line.start, line.end})
					}
				}
			}
			i = end
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	return spans
}

func numberedOutlineLines(text string) []numberedOutlineLine {
	return numberedOutlineLinesWithMask(text, outlineLiteralMask(text))
}

func numberedOutlineLinesWithMask(text string, protected []bool) []numberedOutlineLine {
	var result []numberedOutlineLine
	for offset := 0; offset < len(text); {
		end := strings.IndexByte(text[offset:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += offset
		}
		line := strings.TrimSuffix(text[offset:end], "\r")
		if loc := outlineLabelRE.FindStringSubmatchIndex(line); loc != nil {
			label := line[loc[4]:loc[5]]
			punctuation := strings.TrimPrefix(line[loc[6]:loc[7]], "\\")
			space := line[loc[8]:loc[9]]
			body := strings.TrimSpace(line[loc[10]:loc[11]])
			number, _ := strconv.Atoi(label)
			arabicLabel := label[0] >= '0' && label[0] <= '9'
			first, _ := utf8.DecodeRuneInString(body)
			digitBody := unicode.IsDigit(first)
			start, stop := offset+loc[4], offset+loc[5]
			if body != "" && (!digitBody || space != "") && !outlineDateOrUnitRE.MatchString(body) &&
				!(arabicLabel && (punctuation == "." || punctuation == "．") && space == "") &&
				!outlineSpanProtected(protected, start, stop) {
				result = append(result, numberedOutlineLine{start, stop, body, line[loc[2]:loc[3]] + punctuation, number, digitBody})
			}
		}
		offset = end + 1
	}
	return result
}

func standaloneOutlineTitle(body string) string {
	if strings.ContainsAny(body, "：:，,。.;；!?！？=<>≤≥≠∧∨∀∃∈∉→⇒↔⇔|+{}[]()（）`~\"'“”‘’「」『』") || outlineActionRE.MatchString(body) {
		return ""
	}
	for _, r := range body {
		if unicode.IsDigit(r) {
			return ""
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(body), " "))
}

func stripStandaloneSectionHeadingLines(unquoted string) string {
	lines := strings.Split(unquoted, "\n")
	changed := false
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if m := outlineSectionHeadingPrefixRE.FindStringSubmatch(line); len(m) == 2 {
			if standaloneOutlineTitle(outlineHeadingLabel(strings.TrimSpace(m[1]))) != "" {
				lines[i] = ""
				changed = true
			}
		}
	}
	if !changed {
		return unquoted
	}
	return strings.Join(lines, "\n")
}

func outlineLabelsProtected(text string) bool {
	return outlineLabelsProtectedWithMask(text, outlineLiteralMask(text))
}

func hasOutlinePreserveHint(s string) bool {
	for _, kw := range [...]string{"编号", "序号", "章节", "提纲", "格式", "模板", "结构"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	for _, kw := range [...]string{"numbering", "numbers", "outline", "format", "template", "schema"} {
		if ContainsASCIIFold(s, kw) {
			return true
		}
	}
	return false
}

func outlineLabelsProtectedWithMask(text string, mask []bool) bool {
	unquoted := []byte(text)
	for i, protected := range mask {
		if protected {
			unquoted[i] = ' '
		}
	}
	unquotedStr := string(unquoted)
	refText := stripStandaloneSectionHeadingLines(unquotedStr)
	if outlineReferenceRE.MatchString(refText) {
		return true
	}
	return hasOutlinePreserveHint(unquotedStr) && outlinePreserveRE.Match(unquoted)
}

func outlineSpanProtected(mask []bool, start, end int) bool {
	for _, protected := range mask[start:end] {
		if protected {
			return true
		}
	}
	return false
}

type outlineCodeDelim struct {
	start, end int
}

func isAllASCIISpaces(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			return false
		}
	}
	return true
}

func isAllTrimSpaceEmpty(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			return strings.TrimSpace(s[i:]) == ""
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' && b != '\v' && b != '\f' {
			return false
		}
	}
	return true
}

func outlineLiteralMask(text string) []bool {
	mask, _ := outlineLiteralMaskWithCode(text, false)
	return mask
}

func outlineLiteralMaskWithCode(text string, wantCodeMask bool) ([]bool, []bool) {
	mask := make([]bool, len(text))
	hasBT := strings.IndexByte(text, '`') >= 0
	hasTilde := strings.Contains(text, "~~~")
	if hasBT || hasTilde {
		var delimBuf [64]outlineCodeDelim
		delims := delimBuf[:0]
		for p := 0; p < len(text); {
			btRel := -1
			if hasBT {
				btRel = strings.IndexByte(text[p:], '`')
				if btRel < 0 {
					hasBT = false
				}
			}
			tildeRel := -1
			if hasTilde {
				tildeRel = strings.Index(text[p:], "~~~")
				if tildeRel < 0 {
					hasTilde = false
				}
			}
			if btRel >= 0 && (tildeRel < 0 || btRel < tildeRel) {
				start := p + btRel
				end := start + 1
				for end < len(text) && text[end] == '`' {
					end++
				}
				delims = append(delims, outlineCodeDelim{start: start, end: end})
				p = end
			} else if tildeRel >= 0 {
				start := p + tildeRel
				end := start + 3
				for end < len(text) && text[end] == '~' {
					end++
				}
				delims = append(delims, outlineCodeDelim{start: start, end: end})
				p = end
			} else {
				break
			}
		}
		for i := 0; i < len(delims); i++ {
			start, end := delims[i].start, delims[i].end
			markerCh := text[start]
			markerLen := end - start
			if markerCh == '`' {
				backslashes := 0
				for at := start - 1; at >= 0 && text[at] == '\\'; at-- {
					backslashes++
				}
				if backslashes%2 != 0 {
					continue // Markdown escaping applies to openers, not code contents.
				}
			}
			lineStart := strings.LastIndexByte(text[:start], '\n') + 1
			isFence := markerLen >= 3 && start-lineStart <= 3 && isAllASCIISpaces(text[lineStart:start])
			newline := strings.IndexByte(text[end:], '\n')
			if markerCh == '`' && isFence {
				lineEnd := len(text)
				if newline >= 0 {
					lineEnd = end + newline
				}
				if strings.IndexByte(text[end:lineEnd], '`') >= 0 {
					isFence = false // A same-line closing run denotes inline code.
				}
			}
			if markerCh == '~' && !isFence {
				continue
			}
			bodyStart := end
			if isFence {
				if newline < 0 {
					continue
				}
				bodyStart = end + newline + 1
			}
			for j := i + 1; j < len(delims); j++ {
				closeStart, closeEnd := delims[j].start, delims[j].end
				if closeStart < bodyStart || text[closeStart] != markerCh {
					continue
				}
				if isFence {
					closeLine := strings.LastIndexByte(text[:closeStart], '\n') + 1
					if closeEnd-closeStart < markerLen || closeStart-closeLine > 3 || !isAllASCIISpaces(text[closeLine:closeStart]) {
						continue
					}
					restLineEnd := strings.IndexByte(text[closeEnd:], '\n')
					if restLineEnd < 0 {
						restLineEnd = len(text) - closeEnd
					}
					if !isAllTrimSpaceEmpty(text[closeEnd : closeEnd+restLineEnd]) {
						continue
					}
				} else if closeEnd-closeStart != markerLen {
					continue
				}
				for k := start; k < closeEnd; k++ {
					mask[k] = true
				}
				i = j
				break
			}
		}
		for _, d := range delims {
			if d.end-d.start < 3 || mask[d.start] {
				continue
			}
			lineStart := strings.LastIndexByte(text[:d.start], '\n') + 1
			if d.start-lineStart <= 3 && isAllASCIISpaces(text[lineStart:d.start]) {
				// An unmatched fence is still literal-looking text. Never remove
				// apparent list numbers from its remaining body.
				for k := lineStart; k < len(text); k++ {
					mask[k] = true
				}
				break
			}
		}
	}
	var codeMask []bool
	if wantCodeMask {
		codeMask = make([]bool, len(mask))
		copy(codeMask, mask)
	}
	for i := 0; i < len(text); {
		b := text[i]
		if b < utf8.RuneSelf {
			if mask[i] || (b != '"' && (b != '\'' || (i > 0 && isASCIIIdentifier(text[i-1])))) {
				i++
				continue
			}
			end := len(text)
			if closeIdx := strings.IndexByte(text[i+1:], b); closeIdx >= 0 {
				if strings.IndexByte(text[i+1:i+1+closeIdx], '\\') < 0 {
					end = i + 1 + closeIdx + 1
				} else {
					for j := i + 1; j < len(text); {
						c := text[j]
						if c == '\\' && j+1 < len(text) {
							if text[j+1] < utf8.RuneSelf {
								j += 2
							} else {
								_, escapedWidth := utf8.DecodeRuneInString(text[j+1:])
								j += 1 + escapedWidth
							}
							continue
						}
						if c < utf8.RuneSelf {
							j++
							if c == b {
								end = j
								break
							}
						} else {
							_, w := utf8.DecodeRuneInString(text[j:])
							j += w
						}
					}
				}
			}
			for k := i; k < end; k++ {
				mask[k] = true
			}
			i = end
			continue
		}
		r, width := utf8.DecodeRuneInString(text[i:])
		if mask[i] {
			i += width
			continue
		}
		var closeStr string
		switch r {
		case '“':
			closeStr = "”"
		case '‘':
			closeStr = "’"
		case '「':
			closeStr = "」"
		case '『':
			closeStr = "』"
		}
		if closeStr == "" {
			i += width
			continue
		}
		end := len(text)
		if idx := strings.Index(text[i+width:], closeStr); idx >= 0 {
			end = i + width + idx + len(closeStr)
		}
		for k := i; k < end; k++ {
			mask[k] = true
		}
		i = end
	}
	return mask, codeMask
}
