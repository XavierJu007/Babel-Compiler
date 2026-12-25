package verification

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// These are deliberately narrow layout recognizers, not a Markdown parser or
// a density score. Uncertain text keeps its numbers and reaches semantic review.
var outlineMarkdownHeadingRE = regexp.MustCompile(`^#{1,6}[ \t]+`)
var outlineTreeNumberRE = regexp.MustCompile(`^(?:[0-9]{1,3}|[一二三四五六七八九十百零〇]+)[ \t]+(.+)$`)
var outlineFenceRE = regexp.MustCompile("(?m)^ {0,3}(`{3,}|~{3,})[^\\r\\n]*")
var outlineSectionHeadingPrefixRE = regexp.MustCompile(`(?i)^[ \t]*(?:#{1,6}[ \t]+)?(?:第\s*[0-9一二三四五六七八九十百零〇]+\s*[章节条部分]|(?:chapter|section|part|article)\s+(?:no\.?\s*)?[0-9]+)(?:[ \t]*[:：.\-][ \t]*|[ \t]+)(.+)$`)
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
	if m, ok := parseOutlineLabel(line); ok {
		line = line[m.bodyStart:]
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
		if m, ok := parseOutlineLabel(line); ok {
			body := line[m.bodyStart:]
			if standaloneOutlineTitle(strings.TrimSpace(body)) != "" {
				continue
			}
			line = body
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

type outlineLabelMatch struct {
	indentEnd  int // group 1: line[0:indentEnd]
	labelStart int // group 2: line[labelStart:labelEnd]
	labelEnd   int
	punctStart int // group 3: line[punctStart:punctEnd]
	punctEnd   int
	spaceStart int // group 4: line[spaceStart:spaceEnd]
	spaceEnd   int
	bodyStart  int // group 5: line[bodyStart:]
	arabicNum  int
	arabic     bool
}

func isOutlineLabelCJKNumeral(r rune) bool {
	switch r {
	case '一', '二', '三', '四', '五', '六', '七', '八', '九', '十', '百', '零', '〇':
		return true
	}
	return false
}

// parseOutlineLabel is a zero-allocation deterministic prefix scanner matching
// `^([ ]{0,3})(?:#{1,6}[ \t]+)?([0-9]{1,3}|[一二三四五六七八九十百零〇]+)(\\?[.)、．])([ \t]*)(.+)$`
// with exact RE2 group-index parity.
func parseOutlineLabel(line string) (outlineLabelMatch, bool) {
	n := len(line)
	if n == 0 {
		return outlineLabelMatch{}, false
	}
	p := 0
	for p < n && p < 3 && line[p] == ' ' {
		p++
	}
	indentEnd := p
	if p >= n {
		return outlineLabelMatch{}, false
	}
	if line[p] == '#' {
		hStart := p
		for p < n && p-hStart < 6 && line[p] == '#' {
			p++
		}
		spStart := p
		for p < n && (line[p] == ' ' || line[p] == '\t') {
			p++
		}
		if p == spStart || p >= n {
			return outlineLabelMatch{}, false
		}
	}
	labelStart := p
	arabic := false
	arabicNum := 0
	if b := line[p]; b >= '0' && b <= '9' {
		arabic = true
		dEnd := p
		for dEnd < n && dEnd-p < 3 && line[dEnd] >= '0' && line[dEnd] <= '9' {
			arabicNum = arabicNum*10 + int(line[dEnd]-'0')
			dEnd++
		}
		p = dEnd
	} else if b >= utf8.RuneSelf {
		for p < n && line[p] >= utf8.RuneSelf {
			r, w := utf8.DecodeRuneInString(line[p:])
			if !isOutlineLabelCJKNumeral(r) {
				break
			}
			p += w
		}
		if p == labelStart {
			return outlineLabelMatch{}, false
		}
	} else {
		return outlineLabelMatch{}, false
	}
	labelEnd := p
	if p >= n {
		return outlineLabelMatch{}, false
	}
	punctStart := p
	if line[p] == '\\' {
		p++
		if p >= n {
			return outlineLabelMatch{}, false
		}
	}
	switch line[p] {
	case '.', ')':
		p++
	case 0xe3:
		// '、' = U+3001 = E3 80 81
		if p+3 <= n && line[p+1] == 0x80 && line[p+2] == 0x81 {
			p += 3
		} else {
			return outlineLabelMatch{}, false
		}
	case 0xef:
		// '．' = U+FF0E = EF BC 8E
		if p+3 <= n && line[p+1] == 0xbc && line[p+2] == 0x8e {
			p += 3
		} else {
			return outlineLabelMatch{}, false
		}
	default:
		return outlineLabelMatch{}, false
	}
	punctEnd := p
	spaceStart := p
	for p < n && (line[p] == ' ' || line[p] == '\t') {
		p++
	}
	if p == n {
		if p == spaceStart {
			return outlineLabelMatch{}, false
		}
		// Match RE2 greedy backtracking: ([ \t]*) yields 1 byte to satisfy (.+).
		p--
	} else if strings.IndexByte(line[p:], '\n') >= 0 {
		return outlineLabelMatch{}, false
	}
	return outlineLabelMatch{
		indentEnd:  indentEnd,
		labelStart: labelStart,
		labelEnd:   labelEnd,
		punctStart: punctStart,
		punctEnd:   punctEnd,
		spaceStart: spaceStart,
		spaceEnd:   p,
		bodyStart:  p,
		arabicNum:  arabicNum,
		arabic:     arabic,
	}, true
}

// matchOutlineRE2FoldPrefix matches an ASCII lowercase literal at the start of s
// with Go RE2 (?i) Unicode SimpleFold parity (including U+017F 'ſ' -> 's' and U+212A 'K' -> 'k').
func matchOutlineRE2FoldPrefix(s, lower string) (int, bool) {
	pos := 0
	for i := 0; i < len(lower); i++ {
		if pos >= len(s) {
			return 0, false
		}
		b := s[pos]
		want := lower[i]
		if b < utf8.RuneSelf {
			if b >= 'A' && b <= 'Z' {
				b |= 0x20
			}
			if b != want {
				return 0, false
			}
			pos++
			continue
		}
		if want == 's' && pos+2 <= len(s) && b == 0xc5 && s[pos+1] == 0xbf {
			pos += 2
			continue
		}
		if want == 'k' && pos+3 <= len(s) && b == 0xe2 && s[pos+1] == 0x84 && s[pos+2] == 0xaa {
			pos += 3
			continue
		}
		return 0, false
	}
	return pos, true
}

func matchOutlineMonth(s, lower string) bool {
	end, ok := matchOutlineRE2FoldPrefix(s, lower)
	if !ok {
		return false
	}
	return end == len(s) || !isOutlineWordByte(s[end])
}

func matchOutlineUnit(s, lower string) bool {
	end, ok := matchOutlineRE2FoldPrefix(s, lower)
	if !ok {
		return false
	}
	return end == len(s) || isOutlineRE2Space(s[end])
}

func matchOutlineUnitOptS(s, lower string) bool {
	end, ok := matchOutlineRE2FoldPrefix(s, lower)
	if !ok {
		return false
	}
	if end == len(s) || isOutlineRE2Space(s[end]) {
		return true
	}
	b := s[end]
	if b == 's' || b == 'S' {
		end++
		return end == len(s) || isOutlineRE2Space(s[end])
	}
	if end+2 <= len(s) && b == 0xc5 && s[end+1] == 0xbf {
		end += 2
		return end == len(s) || isOutlineRE2Space(s[end])
	}
	return false
}

// matchesOutlineDateOrUnit is a zero-allocation deterministic prefix scanner matching
// `(?i)^(?:january|...|dec)(?:\b|\.)|^(?:元|万元|...|cny)(?:$|\s)` with exact RE2 parity.
func matchesOutlineDateOrUnit(s string) bool {
	n := len(s)
	if n == 0 {
		return false
	}
	b := s[0]
	if b < utf8.RuneSelf {
		if b >= 'A' && b <= 'Z' {
			b |= 0x20
		}
		switch b {
		case 'a':
			return matchOutlineMonth(s, "april") || matchOutlineMonth(s, "apr") ||
				matchOutlineMonth(s, "august") || matchOutlineMonth(s, "aug")
		case 'c':
			return matchOutlineUnit(s, "cny")
		case 'd':
			return matchOutlineMonth(s, "december") || matchOutlineMonth(s, "dec") ||
				matchOutlineUnitOptS(s, "day")
		case 'f':
			return matchOutlineMonth(s, "february") || matchOutlineMonth(s, "feb")
		case 'g':
			return matchOutlineUnit(s, "gb") || matchOutlineUnit(s, "g")
		case 'h':
			return matchOutlineUnitOptS(s, "hour")
		case 'j':
			return matchOutlineMonth(s, "january") || matchOutlineMonth(s, "jan") ||
				matchOutlineMonth(s, "june") || matchOutlineMonth(s, "jun") ||
				matchOutlineMonth(s, "july") || matchOutlineMonth(s, "jul")
		case 'k':
			return matchOutlineUnit(s, "kg")
		case 'm':
			return matchOutlineMonth(s, "march") || matchOutlineMonth(s, "mar") ||
				matchOutlineMonth(s, "may") || matchOutlineUnit(s, "ms") ||
				matchOutlineUnit(s, "mb") || matchOutlineUnitOptS(s, "minute")
		case 'n':
			return matchOutlineMonth(s, "november") || matchOutlineMonth(s, "nov")
		case 'o':
			return matchOutlineMonth(s, "october") || matchOutlineMonth(s, "oct")
		case 's':
			return matchOutlineMonth(s, "september") || matchOutlineMonth(s, "sep") ||
				matchOutlineUnitOptS(s, "second")
		case 't':
			return matchOutlineUnit(s, "tb")
		case 'u':
			return matchOutlineUnit(s, "usd")
		default:
			return false
		}
	}
	r, w := utf8.DecodeRuneInString(s)
	switch r {
	case '元', '秒', '天', '月', '年', '次', '件', '笔', '位':
		return w == n || isOutlineRE2Space(s[w])
	case '万':
		return strings.HasPrefix(s[w:], "元") && (w+len("元") == n || isOutlineRE2Space(s[w+len("元")]))
	case '分':
		return strings.HasPrefix(s[w:], "钟") && (w+len("钟") == n || isOutlineRE2Space(s[w+len("钟")]))
	case '小':
		return strings.HasPrefix(s[w:], "时") && (w+len("时") == n || isOutlineRE2Space(s[w+len("时")]))
	case '毫':
		return strings.HasPrefix(s[w:], "秒") && (w+len("秒") == n || isOutlineRE2Space(s[w+len("秒")]))
	case '\u017f': // 'ſ' folds with 's'
		return matchOutlineMonth(s, "september") || matchOutlineMonth(s, "sep") ||
			matchOutlineUnitOptS(s, "second")
	case '\u212a': // 'K' folds with 'k'
		return matchOutlineUnit(s, "kg")
	default:
		return false
	}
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
		if m, ok := parseOutlineLabel(line); ok {
			punctStart := m.punctStart
			if line[punctStart] == '\\' {
				punctStart++
			}
			punctuation := line[punctStart:m.punctEnd]
			hasSpace := m.spaceEnd > m.spaceStart
			body := strings.TrimSpace(line[m.bodyStart:])
			first, _ := utf8.DecodeRuneInString(body)
			digitBody := unicode.IsDigit(first)
			start, stop := offset+m.labelStart, offset+m.labelEnd
			if body != "" && (!digitBody || hasSpace) && !matchesOutlineDateOrUnit(body) &&
				!(m.arabic && (punctuation == "." || punctuation == "．") && !hasSpace) &&
				!outlineSpanProtected(protected, start, stop) {
				family := punctuation
				if m.indentEnd > 0 {
					family = line[:m.indentEnd] + punctuation
				}
				result = append(result, numberedOutlineLine{start, stop, body, family, m.arabicNum, digitBody})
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

func couldBeSectionHeadingLine(line string) bool {
	n := len(line)
	p := 0
	for p < n && (line[p] == ' ' || line[p] == '\t') {
		p++
	}
	if p >= n {
		return false
	}
	if line[p] == '#' {
		hStart := p
		for p < n && p-hStart < 6 && line[p] == '#' {
			p++
		}
		spStart := p
		for p < n && (line[p] == ' ' || line[p] == '\t') {
			p++
		}
		if p == spStart || p >= n {
			return false
		}
	}
	b := line[p]
	if b == 0xe7 { // lead byte of 第 (E7 AC AC)
		return true
	}
	switch b | 0x20 {
	case 'c', 's', 'p', 'a':
		return true
	}
	return false
}

func stripStandaloneSectionHeadingLines(unquoted string) string {
	var b strings.Builder
	changed := false
	pos := 0
	for pos <= len(unquoted) {
		rel := strings.IndexByte(unquoted[pos:], '\n')
		end := len(unquoted)
		if rel >= 0 {
			end = pos + rel
		}
		raw := unquoted[pos:end]
		line := strings.TrimSuffix(raw, "\r")
		strip := false
		if couldBeSectionHeadingLine(line) {
			if m := outlineSectionHeadingPrefixRE.FindStringSubmatch(line); len(m) == 2 {
				if standaloneOutlineTitle(outlineHeadingLabel(strings.TrimSpace(m[1]))) != "" {
					strip = true
				}
			}
		}
		if strip {
			if !changed {
				changed = true
				b.Grow(len(unquoted))
				b.WriteString(unquoted[:pos])
			}
		} else if changed {
			b.WriteString(raw)
		}
		if rel < 0 {
			break
		}
		if changed {
			b.WriteByte('\n')
		}
		pos = end + 1
	}
	if !changed {
		return unquoted
	}
	return b.String()
}

func outlineLabelsProtected(text string) bool {
	return outlineLabelsProtectedWithMask(text, outlineLiteralMask(text))
}

func isOutlineRE2Space(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isOutlineWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasOutlineASCIIPrefixFold(s, lowerPrefix string) bool {
	n := len(lowerPrefix)
	if len(s) < n {
		return false
	}
	for i := 0; i < n; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c |= 0x20
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func hasOutlineASCIISuffixFold(s, lowerSuffix string) bool {
	n := len(lowerSuffix)
	if len(s) < n {
		return false
	}
	off := len(s) - n
	for i := 0; i < n; i++ {
		c := s[off+i]
		if c >= 'A' && c <= 'Z' {
			c |= 0x20
		}
		if c != lowerSuffix[i] {
			return false
		}
	}
	return true
}

func isOutlineCJKNumeral(r rune) bool {
	if r >= '0' && r <= '9' {
		return true
	}
	switch r {
	case '一', '二', '三', '四', '五', '六', '七', '八', '九', '十', '百', '零', '〇':
		return true
	}
	return false
}

func matchesOutlineRefKeywordBefore(s string, numStart int) bool {
	checkKW := func(p int) bool {
		kwEnd := p
		for kwEnd > 0 && isOutlineRE2Space(s[kwEnd-1]) {
			kwEnd--
		}
		if kwEnd == p || kwEnd == 0 {
			return false
		}
		var kwLen int
		switch s[kwEnd-1] | 0x20 {
		case 'p':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "step") {
				kwLen = 4
			}
		case 'n':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "section") {
				kwLen = 7
			}
		case 'r':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "chapter") {
				kwLen = 7
			}
		case 'm':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "item") {
				kwLen = 4
			}
		case 'e':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "rule") {
				kwLen = 4
			} else if hasOutlineASCIISuffixFold(s[:kwEnd], "clause") {
				kwLen = 6
			}
		case 'h':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "paragraph") {
				kwLen = 9
			}
		case 't':
			if hasOutlineASCIISuffixFold(s[:kwEnd], "point") {
				kwLen = 5
			}
		}
		if kwLen == 0 {
			return false
		}
		kwStart := kwEnd - kwLen
		return kwStart == 0 || !isOutlineWordByte(s[kwStart-1])
	}
	if checkKW(numStart) {
		return true
	}
	p := numStart
	for p > 0 && isOutlineRE2Space(s[p-1]) {
		p--
	}
	if p > 0 && s[p-1] == '.' {
		p--
	}
	if hasOutlineASCIISuffixFold(s[:p], "no") {
		return checkKW(p - 2)
	}
	return false
}

func matchesOutlineSeeRefBefore(s string, numStart int) bool {
	p := numStart
	if p > 0 && (s[p-1] == '(' || s[p-1] == '#') {
		p--
	}
	kwEnd := p
	for kwEnd > 0 && isOutlineRE2Space(s[kwEnd-1]) {
		kwEnd--
	}
	if kwEnd == p || kwEnd == 0 {
		return false
	}
	if hasOutlineASCIISuffixFold(s[:kwEnd], "see") {
		start := kwEnd - 3
		return start == 0 || !isOutlineWordByte(s[start-1])
	}
	if hasOutlineASCIISuffixFold(s[:kwEnd], "to") {
		toStart := kwEnd - 2
		rEnd := toStart
		for rEnd > 0 && isOutlineRE2Space(s[rEnd-1]) {
			rEnd--
		}
		if rEnd < toStart && hasOutlineASCIISuffixFold(s[:rEnd], "refer") {
			rStart := rEnd - 5
			return rStart == 0 || !isOutlineWordByte(s[rStart-1])
		}
	}
	return false
}

// matchesOutlineReference is an exact linear/anchor-indexed replacement for:
// (?i)\b(?:step|section|chapter|item|rule|clause|paragraph|point)\s+(?:no\.?\s*)?[0-9]+|
// 第\s*[0-9一二三四五六七八九十百零〇]+\s*(?:步|章|节|条|项|段|句|部分)|
// (?:步骤|章节|条款)\s*[0-9一二三四五六七八九十百零〇]+|
// (?:参见|详见|见)\s*[(（]?[0-9一二三四五六七八九十百零〇]+[.、)）]|
// \b(?:see|refer\s+to)\s+[(#]?[0-9]+(?:[.)]|$)
func matchesOutlineReference(s string, hasNonASCII bool) bool {
	n := len(s)
	for i := 0; i < n; {
		b := s[i]
		if b < '0' || b > '9' {
			i++
			continue
		}
		numStart := i
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		numEnd := i
		if matchesOutlineRefKeywordBefore(s, numStart) {
			return true
		}
		if (numEnd == n || s[numEnd] == '.' || s[numEnd] == ')') && matchesOutlineSeeRefBefore(s, numStart) {
			return true
		}
	}
	if !hasNonASCII {
		return false
	}
	// CJK branch 1: 第\s*[0-9一二三四五六七八九十百零〇]+\s*(?:步|章|节|条|项|段|句|部分)
	for off := 0; off < n; {
		rel := strings.Index(s[off:], "第")
		if rel < 0 {
			break
		}
		p := off + rel + len("第")
		off = p
		for p < n && isOutlineRE2Space(s[p]) {
			p++
		}
		numStart := p
		for p < n {
			r, w := utf8.DecodeRuneInString(s[p:])
			if !isOutlineCJKNumeral(r) {
				break
			}
			p += w
		}
		if p == numStart {
			continue
		}
		for p < n && isOutlineRE2Space(s[p]) {
			p++
		}
		if p < n {
			r, _ := utf8.DecodeRuneInString(s[p:])
			switch r {
			case '步', '章', '节', '条', '项', '段', '句':
				return true
			case '部':
				if strings.HasPrefix(s[p:], "部分") {
					return true
				}
			}
		}
	}
	// CJK branch 2: (?:步骤|章节|条款)\s*[0-9一二三四五六七八九十百零〇]+
	for _, kw := range [...]string{"步骤", "章节", "条款"} {
		for off := 0; off < n; {
			rel := strings.Index(s[off:], kw)
			if rel < 0 {
				break
			}
			p := off + rel + len(kw)
			off = p
			for p < n && isOutlineRE2Space(s[p]) {
				p++
			}
			if p < n {
				r, _ := utf8.DecodeRuneInString(s[p:])
				if isOutlineCJKNumeral(r) {
					return true
				}
			}
		}
	}
	// CJK branch 3: (?:参见|详见|见)\s*[(（]?[0-9一二三四五六七八九十百零〇]+[.、)）]
	// Because both 参见 and 详见 end with 见, anchoring on 见 matches identically.
	for off := 0; off < n; {
		rel := strings.Index(s[off:], "见")
		if rel < 0 {
			break
		}
		p := off + rel + len("见")
		off = p
		for p < n && isOutlineRE2Space(s[p]) {
			p++
		}
		if p < n {
			if s[p] == '(' {
				p++
			} else if strings.HasPrefix(s[p:], "（") {
				p += len("（")
			}
		}
		numStart := p
		for p < n {
			r, w := utf8.DecodeRuneInString(s[p:])
			if !isOutlineCJKNumeral(r) {
				break
			}
			p += w
		}
		if p == numStart || p >= n {
			continue
		}
		if s[p] == '.' || s[p] == ')' || strings.HasPrefix(s[p:], "、") || strings.HasPrefix(s[p:], "）") {
			return true
		}
	}
	return false
}

func matchesOutlinePreserveVerbBefore(s string, targetStart int, allowSection bool) bool {
	skipReqSpace := func(pos int) (int, bool) {
		q := pos
		for q > 0 && isOutlineRE2Space(s[q-1]) {
			q--
		}
		return q, q < pos
	}
	q, ok := skipReqSpace(targetStart)
	if !ok {
		return false
	}
	if allowSection && hasOutlineASCIISuffixFold(s[:q], "section") {
		if prev, ok2 := skipReqSpace(q - len("section")); ok2 {
			q = prev
		}
	}
	if hasOutlineASCIISuffixFold(s[:q], "original") {
		if prev, ok2 := skipReqSpace(q - len("original")); ok2 {
			q = prev
		}
	}
	if hasOutlineASCIISuffixFold(s[:q], "the") {
		if prev, ok2 := skipReqSpace(q - len("the")); ok2 {
			q = prev
		}
	}
	var verbLen int
	switch {
	case hasOutlineASCIISuffixFold(s[:q], "keep"):
		verbLen = 4
	case hasOutlineASCIISuffixFold(s[:q], "retain"):
		verbLen = 6
	case hasOutlineASCIISuffixFold(s[:q], "preserve"):
		verbLen = 8
	default:
		return false
	}
	vStart := q - verbLen
	return vStart == 0 || !isOutlineWordByte(s[vStart-1])
}

func hasOutlinePreserveCJKPrefix(before string, allowModify bool) bool {
	if strings.HasSuffix(before, "原样保留") ||
		strings.HasSuffix(before, "保留原") ||
		strings.HasSuffix(before, "保持原") ||
		strings.HasSuffix(before, "维持原") ||
		strings.HasSuffix(before, "沿用原") ||
		strings.HasSuffix(before, "须保留") ||
		strings.HasSuffix(before, "保留全部") ||
		strings.HasSuffix(before, "保留所有") {
		return true
	}
	if !allowModify || len(before) < 12 {
		return false
	}
	// (?:不要|不得|禁止)(?:修改|改变|更改|删除|重排) — each verb and negation is 6 UTF-8 bytes.
	if strings.HasSuffix(before, "修改") ||
		strings.HasSuffix(before, "改变") ||
		strings.HasSuffix(before, "更改") ||
		strings.HasSuffix(before, "删除") ||
		strings.HasSuffix(before, "重排") {
		pre := before[:len(before)-6]
		return strings.HasSuffix(pre, "不要") || strings.HasSuffix(pre, "不得") || strings.HasSuffix(pre, "禁止")
	}
	return false
}

func hasOutlinePreserveCJKFormatPrefix(before string) bool {
	// (?:按|按照)(?:以下|下面|原有|指定) — each noun is 6 UTF-8 bytes.
	if len(before) < 9 {
		return false
	}
	if strings.HasSuffix(before, "以下") ||
		strings.HasSuffix(before, "下面") ||
		strings.HasSuffix(before, "原有") ||
		strings.HasSuffix(before, "指定") {
		pre := before[:len(before)-6]
		return strings.HasSuffix(pre, "按") || strings.HasSuffix(pre, "按照")
	}
	return false
}

// matchesOutlinePreserve is an exact linear/anchor-indexed replacement for outlinePreserveRE
// avoiding Thompson NFA state explosion on .{0,12} clauses.
func matchesOutlinePreserve(s string, hasNonASCII bool) bool {
	n := len(s)
	// ASCII branch 6: \b(?:output|response|return)\s+(?:format|template|schema)\s*:
	for off := 0; off < n; {
		rel := strings.IndexByte(s[off:], ':')
		if rel < 0 {
			break
		}
		colonPos := off + rel
		off = colonPos + 1
		nounEnd := colonPos
		for nounEnd > 0 && isOutlineRE2Space(s[nounEnd-1]) {
			nounEnd--
		}
		var nounLen int
		if nounEnd >= 6 {
			switch s[nounEnd-1] | 0x20 {
			case 't':
				if hasOutlineASCIISuffixFold(s[:nounEnd], "format") {
					nounLen = 6
				}
			case 'e':
				if hasOutlineASCIISuffixFold(s[:nounEnd], "template") {
					nounLen = 8
				}
			case 'a':
				if hasOutlineASCIISuffixFold(s[:nounEnd], "schema") {
					nounLen = 6
				}
			}
		}
		if nounLen == 0 {
			continue
		}
		nounStart := nounEnd - nounLen
		verbEnd := nounStart
		for verbEnd > 0 && isOutlineRE2Space(s[verbEnd-1]) {
			verbEnd--
		}
		if verbEnd == nounStart || verbEnd < 6 {
			continue
		}
		var verbLen int
		switch s[verbEnd-1] | 0x20 {
		case 't':
			if hasOutlineASCIISuffixFold(s[:verbEnd], "output") {
				verbLen = 6
			}
		case 'e':
			if hasOutlineASCIISuffixFold(s[:verbEnd], "response") {
				verbLen = 8
			}
		case 'n':
			if hasOutlineASCIISuffixFold(s[:verbEnd], "return") {
				verbLen = 6
			}
		}
		if verbLen > 0 {
			vStart := verbEnd - verbLen
			if vStart == 0 || !isOutlineWordByte(s[vStart-1]) {
				return true
			}
		}
	}
	// ASCII branch 5: \b(?:preserve|retain|keep)\s+(?:the\s+)?(?:original\s+)?(?:numbering|numbers|section\s+numbers|outline)
	for i := 0; i <= n-7; i++ {
		c := s[i] | 0x20
		if c == 'n' {
			if hasOutlineASCIIPrefixFold(s[i:], "numbers") {
				if matchesOutlinePreserveVerbBefore(s, i, true) {
					return true
				}
			} else if hasOutlineASCIIPrefixFold(s[i:], "numbering") {
				if matchesOutlinePreserveVerbBefore(s, i, false) {
					return true
				}
			}
		} else if c == 'o' {
			if hasOutlineASCIIPrefixFold(s[i:], "outline") {
				if matchesOutlinePreserveVerbBefore(s, i, false) {
					return true
				}
			}
		}
	}
	if !hasNonASCII {
		return false
	}
	// CJK branches 1 & 2: anchor on 编号|序号|章节|提纲 and scan back 0..12 runes (not crossing \n).
	for _, suf := range [...]string{"编号", "序号", "章节", "提纲"} {
		allowModify := suf != "提纲"
		for off := 0; off < n; {
			rel := strings.Index(s[off:], suf)
			if rel < 0 {
				break
			}
			idx := off + rel
			off = idx + len(suf)
			pos := idx
			for rCount := 0; rCount <= 12; rCount++ {
				if hasOutlinePreserveCJKPrefix(s[:pos], allowModify) {
					return true
				}
				if pos == 0 || rCount == 12 {
					break
				}
				r, w := utf8.DecodeLastRuneInString(s[:pos])
				if r == '\n' {
					break
				}
				pos -= w
			}
		}
	}
	// CJK branches 3 & 4: anchor on 格式|模板|结构.
	for _, mid := range [...]string{"格式", "模板", "结构"} {
		for off := 0; off < n; {
			rel := strings.Index(s[off:], mid)
			if rel < 0 {
				break
			}
			idx := off + rel
			afterMid := idx + len(mid)
			off = afterMid
			// Branch 3: (?:输出|回答|返回)(?:的)?(?:格式|模板|结构)\s*[:：]
			p := afterMid
			for p < n && isOutlineRE2Space(s[p]) {
				p++
			}
			if p < n && (s[p] == ':' || strings.HasPrefix(s[p:], "：")) {
				b := idx
				if strings.HasSuffix(s[:b], "的") {
					b -= len("的")
				}
				if strings.HasSuffix(s[:b], "输出") || strings.HasSuffix(s[:b], "回答") || strings.HasSuffix(s[:b], "返回") {
					return true
				}
			}
			// Branch 4: (?:按|按照)(?:以下|下面|原有|指定).{0,12}(?:格式|模板).{0,8}(?:输出|回答|返回)
			if mid != "结构" {
				matchedLeft := false
				pos := idx
				for rCount := 0; rCount <= 12; rCount++ {
					if hasOutlinePreserveCJKFormatPrefix(s[:pos]) {
						matchedLeft = true
						break
					}
					if pos == 0 || rCount == 12 {
						break
					}
					r, w := utf8.DecodeLastRuneInString(s[:pos])
					if r == '\n' {
						break
					}
					pos -= w
				}
				if matchedLeft {
					fPos := afterMid
					for rCount := 0; rCount <= 8; rCount++ {
						if strings.HasPrefix(s[fPos:], "输出") || strings.HasPrefix(s[fPos:], "回答") || strings.HasPrefix(s[fPos:], "返回") {
							return true
						}
						if fPos >= n || rCount == 8 {
							break
						}
						r, w := utf8.DecodeRuneInString(s[fPos:])
						if r == '\n' {
							break
						}
						fPos += w
					}
				}
			}
		}
	}
	return false
}

func buildUnquotedOutlineText(text string, mask []bool) (string, bool) {
	maskLen := len(mask)
	if maskLen > len(text) {
		maskLen = len(text)
	}
	firstMasked := -1
	hasNonASCII := false
	for i := 0; i < maskLen; i++ {
		if mask[i] {
			firstMasked = i
			break
		}
		if text[i] >= utf8.RuneSelf {
			hasNonASCII = true
		}
	}
	if firstMasked < 0 {
		for i := maskLen; i < len(text); i++ {
			if text[i] >= utf8.RuneSelf {
				hasNonASCII = true
				break
			}
		}
		return text, hasNonASCII
	}
	var b strings.Builder
	b.Grow(len(text))
	b.WriteString(text[:firstMasked])
	for i := firstMasked; i < maskLen; {
		if mask[i] {
			b.WriteByte(' ')
			i++
			continue
		}
		start := i
		for i < maskLen && !mask[i] {
			if text[i] >= utf8.RuneSelf {
				hasNonASCII = true
			}
			i++
		}
		b.WriteString(text[start:i])
	}
	if maskLen < len(text) {
		for i := maskLen; i < len(text); i++ {
			if text[i] >= utf8.RuneSelf {
				hasNonASCII = true
				break
			}
		}
		b.WriteString(text[maskLen:])
	}
	return b.String(), hasNonASCII
}

func outlineLabelsProtectedWithMask(text string, mask []bool) bool {
	unquotedStr, hasNonASCII := buildUnquotedOutlineText(text, mask)
	refText := stripStandaloneSectionHeadingLines(unquotedStr)
	if matchesOutlineReference(refText, hasNonASCII) {
		return true
	}
	return matchesOutlinePreserve(unquotedStr, hasNonASCII)
}

func outlineSpanProtected(mask []bool, start, end int) bool {
	for _, protected := range mask[start:end] {
		if protected {
			return true
		}
	}
	return false
}

const (
	delimFlagBacktick uint8 = 1 << iota
	delimFlagIndentSpaces
	delimFlagRestEmpty
	delimFlagHasLaterBT
	delimFlagEscaped
	delimFlagHasNextLine
)

const (
	maxPooledOutlineCodeDelims = 4096
	maxPooledOutlineScratch    = 4096
)

// outlineCodeDelimCompact fits in 16 bytes (down from 40 bytes for outlineCodeDelim)
// when len(text) <= math.MaxUint32, cutting delimiter buffer memory by 60%.
type outlineCodeDelimCompact struct {
	start uint32
	end   uint32
	col   uint32 // start - lineStart; lineStart == start - col
	flags uint8
}

var (
	outlineCodeDelimPool sync.Pool
	outlineInt32Pool     sync.Pool
	outlineUint32Pool    sync.Pool
)

func growCompactOutlineDelims(delims []outlineCodeDelimCompact, pooled **[]outlineCodeDelimCompact, textLen, curEnd int) []outlineCodeDelimCompact {
	oldLen := len(delims)
	// First overflow off the stack buffer: try reusing a pooled slice before allocating.
	if *pooled == nil {
		if v := outlineCodeDelimPool.Get(); v != nil {
			p := v.(*[]outlineCodeDelimCompact)
			if cap(*p) > oldLen {
				*pooled = p
				next := (*p)[:oldLen]
				copy(next, delims)
				return next
			}
			outlineCodeDelimPool.Put(p)
		}
	}
	// Estimate total delimiters from observed density so pathological dense inputs
	// allocate once instead of doubling repeatedly.
	newCap := cap(delims) * 2
	if newCap < 256 {
		newCap = 256
	}
	if curEnd > 0 && textLen > curEnd {
		est := int((int64(oldLen)*int64(textLen))/int64(curEnd)) + 64
		maxReasonable := textLen/2 + 64
		if est > maxReasonable {
			est = maxReasonable
		}
		if oldLen < maxPooledOutlineCodeDelims {
			// Keep the first heap step within the pool cap so small front-loaded
			// clusters stay poolable without retaining oversized buffers.
			if est > maxPooledOutlineCodeDelims {
				est = maxPooledOutlineCodeDelims
			}
		}
		if est > newCap {
			newCap = est
		}
	}
	next := make([]outlineCodeDelimCompact, oldLen, newCap)
	copy(next, delims)
	// If we are moving past the poolable cap and previously borrowed a pooled slice,
	// return that smaller slice to the pool immediately.
	if *pooled != nil && newCap > maxPooledOutlineCodeDelims {
		outlineCodeDelimPool.Put(*pooled)
		*pooled = nil
	}
	return next
}

func releaseCompactOutlineDelims(heapBuf []outlineCodeDelimCompact, pooled *[]outlineCodeDelimCompact) {
	if cap(heapBuf) == 0 || cap(heapBuf) > maxPooledOutlineCodeDelims {
		if pooled != nil && cap(*pooled) <= maxPooledOutlineCodeDelims {
			outlineCodeDelimPool.Put(pooled)
		}
		return
	}
	if pooled == nil {
		pooled = new([]outlineCodeDelimCompact)
	}
	*pooled = heapBuf[:0]
	outlineCodeDelimPool.Put(pooled)
}

func acquireOutlineInt32(n int) ([]int32, *[]int32) {
	if n <= maxPooledOutlineScratch {
		if v := outlineInt32Pool.Get(); v != nil {
			p := v.(*[]int32)
			if cap(*p) >= n {
				return (*p)[:n], p
			}
			outlineInt32Pool.Put(p)
		}
	}
	return make([]int32, n), nil
}

func releaseOutlineInt32(buf []int32, pooled *[]int32) {
	if cap(buf) == 0 || cap(buf) > maxPooledOutlineScratch {
		if pooled != nil && cap(*pooled) <= maxPooledOutlineScratch {
			outlineInt32Pool.Put(pooled)
		}
		return
	}
	if pooled == nil {
		pooled = new([]int32)
	}
	*pooled = buf[:0]
	outlineInt32Pool.Put(pooled)
}

func acquireOutlineUint32(n int) ([]uint32, *[]uint32) {
	if n <= maxPooledOutlineScratch {
		if v := outlineUint32Pool.Get(); v != nil {
			p := v.(*[]uint32)
			if cap(*p) >= n {
				return (*p)[:n], p
			}
			outlineUint32Pool.Put(p)
		}
	}
	return make([]uint32, n), nil
}

func releaseOutlineUint32(buf []uint32, pooled *[]uint32) {
	if cap(buf) == 0 || cap(buf) > maxPooledOutlineScratch {
		if pooled != nil && cap(*pooled) <= maxPooledOutlineScratch {
			outlineUint32Pool.Put(pooled)
		}
		return
	}
	if pooled == nil {
		pooled = new([]uint32)
	}
	*pooled = buf[:0]
	outlineUint32Pool.Put(pooled)
}

type fenceCloserListCompact struct {
	indices      []int32
	indicesPool  *[]int32
	suffixMaxLen []uint32
	suffixPool   *[]uint32
	cursor       int
}

func (l *fenceCloserListCompact) appendIdx(idx int32, totalDelims int) {
	if len(l.indices) == cap(l.indices) {
		oldLen := len(l.indices)
		if l.indicesPool == nil {
			if v := outlineInt32Pool.Get(); v != nil {
				p := v.(*[]int32)
				if cap(*p) > oldLen {
					l.indicesPool = p
					next := (*p)[:oldLen]
					copy(next, l.indices)
					l.indices = next
				} else {
					outlineInt32Pool.Put(p)
				}
			}
		}
		if len(l.indices) == cap(l.indices) {
			newCap := cap(l.indices) * 2
			if newCap < 32 {
				newCap = 32
			}
			if idx > 0 && totalDelims > int(idx) {
				est := int((int64(oldLen+1)*int64(totalDelims))/int64(idx+1)) + 32
				if est > totalDelims {
					est = totalDelims
				}
				if oldLen < maxPooledOutlineScratch && est > maxPooledOutlineScratch {
					est = maxPooledOutlineScratch
				}
				if est > newCap {
					newCap = est
				}
			}
			next := make([]int32, oldLen, newCap)
			copy(next, l.indices)
			if l.indicesPool != nil && newCap > maxPooledOutlineScratch {
				outlineInt32Pool.Put(l.indicesPool)
				l.indicesPool = nil
			}
			l.indices = next
		}
	}
	l.indices = append(l.indices, idx)
}

func (l *fenceCloserListCompact) release() {
	if l.indices != nil {
		releaseOutlineInt32(l.indices, l.indicesPool)
	}
	if l.suffixMaxLen != nil {
		releaseOutlineUint32(l.suffixMaxLen, l.suffixPool)
	}
	l.indices = nil
	l.indicesPool = nil
	l.suffixMaxLen = nil
	l.suffixPool = nil
}

func (l *fenceCloserListCompact) finalizeCompact(delims []outlineCodeDelimCompact) {
	n := len(l.indices)
	if n == 0 {
		return
	}
	l.suffixMaxLen, l.suffixPool = acquireOutlineUint32(n)
	var maxL uint32
	for k := n - 1; k >= 0; k-- {
		d := delims[l.indices[k]]
		if dl := d.end - d.start; dl > maxL {
			maxL = dl
		}
		l.suffixMaxLen[k] = maxL
	}
}

func (l *fenceCloserListCompact) finalizeWide(delims []outlineCodeDelim) {
	n := len(l.indices)
	if n == 0 {
		return
	}
	l.suffixMaxLen, l.suffixPool = acquireOutlineUint32(n)
	var maxL uint32
	for k := n - 1; k >= 0; k-- {
		d := delims[l.indices[k]]
		if dl := uint32(d.end - d.start); dl > maxL {
			maxL = dl
		}
		l.suffixMaxLen[k] = maxL
	}
}

func (l *fenceCloserListCompact) nextMatchCompact(delims []outlineCodeDelimCompact, openIdx int32, minLen uint32) int {
	for l.cursor < len(l.indices) && l.indices[l.cursor] <= openIdx {
		l.cursor++
	}
	if l.cursor >= len(l.indices) || l.suffixMaxLen[l.cursor] < minLen {
		return -1
	}
	for k := l.cursor; k < len(l.indices); k++ {
		idx := l.indices[k]
		if delims[idx].end-delims[idx].start >= minLen {
			l.cursor = k + 1
			return int(idx)
		}
	}
	return -1
}

func (l *fenceCloserListCompact) nextMatchWide(delims []outlineCodeDelim, openIdx int32, minLen uint32) int {
	for l.cursor < len(l.indices) && l.indices[l.cursor] <= openIdx {
		l.cursor++
	}
	if l.cursor >= len(l.indices) || l.suffixMaxLen[l.cursor] < minLen {
		return -1
	}
	for k := l.cursor; k < len(l.indices); k++ {
		idx := l.indices[k]
		if uint32(delims[idx].end-delims[idx].start) >= minLen {
			l.cursor = k + 1
			return int(idx)
		}
	}
	return -1
}

// scanOutlineCodeDelimsCompact collects backtick runs (>=1) and tilde runs (>=3)
// into compact 16-byte descriptors for strings with len(text) <= math.MaxUint32.
// When delims overflows dst, heapBuf is non-nil and must be released via releaseCompactOutlineDelims.
func scanOutlineCodeDelimsCompact(text string, dst []outlineCodeDelimCompact) (delims []outlineCodeDelimCompact, heapBuf []outlineCodeDelimCompact, pooled *[]outlineCodeDelimCompact) {
	hasBT := strings.IndexByte(text, '`') >= 0
	hasTilde := strings.Contains(text, "~~~")
	if !hasBT && !hasTilde {
		return nil, nil, nil
	}
	delims = dst[:0]
	curLineStart := 0
	lastLineStart := -1
	scannedForNL := 0
	textLen := len(text)
	for p := 0; p < textLen; {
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
		var start, end int
		var flags uint8
		if btRel >= 0 && (tildeRel < 0 || btRel < tildeRel) {
			start = p + btRel
			end = start + 1
			for end < textLen && text[end] == '`' {
				end++
			}
			flags |= delimFlagBacktick
		} else if tildeRel >= 0 {
			start = p + tildeRel
			end = start + 3
			for end < textLen && text[end] == '~' {
				end++
			}
		} else {
			break
		}
		if nl := strings.LastIndexByte(text[scannedForNL:start], '\n'); nl >= 0 {
			curLineStart = scannedForNL + nl + 1
		}
		scannedForNL = end
		firstOnLine := lastLineStart != curLineStart
		lastLineStart = curLineStart
		indentSpaces := firstOnLine && isAllASCIISpaces(text[curLineStart:start])
		if indentSpaces {
			flags |= delimFlagIndentSpaces
		}
		if flags&delimFlagBacktick != 0 {
			backslashes := 0
			for at := start - 1; at >= 0 && text[at] == '\\'; at-- {
				backslashes++
			}
			if backslashes%2 != 0 {
				flags |= delimFlagEscaped
			}
		}
		if indentSpaces && end-start >= 3 {
			lineEnd := textLen
			if nl := strings.IndexByte(text[end:], '\n'); nl >= 0 {
				lineEnd = end + nl
				flags |= delimFlagHasNextLine
			}
			restEmpty := isAllTrimSpaceEmpty(text[end:lineEnd])
			if restEmpty {
				flags |= delimFlagRestEmpty
			} else if flags&delimFlagBacktick != 0 && strings.IndexByte(text[end:lineEnd], '`') >= 0 {
				flags |= delimFlagHasLaterBT
			}
		}
		if len(delims) == cap(delims) {
			heapBuf = growCompactOutlineDelims(delims, &pooled, textLen, end)
			delims = heapBuf
		}
		delims = append(delims, outlineCodeDelimCompact{
			start: uint32(start),
			end:   uint32(end),
			col:   uint32(start - curLineStart),
			flags: flags,
		})
		p = end
	}
	return delims, heapBuf, pooled
}

func matchOutlineCodeDelimsCompact(delims []outlineCodeDelimCompact, onMatch func(openIdx, closeIdx int, isFence bool)) {
	n := len(delims)
	if n < 2 {
		return
	}
	var btClosers, tildeClosers fenceCloserListCompact
	var indentedTildeClosers map[uint32]*fenceCloserListCompact

	hasAnyBT := false
	for idx, d := range delims {
		isBT := d.flags&delimFlagBacktick != 0
		if isBT {
			hasAnyBT = true
		}
		if d.flags&(delimFlagIndentSpaces|delimFlagRestEmpty) != (delimFlagIndentSpaces|delimFlagRestEmpty) || d.end-d.start < 3 {
			continue
		}
		if isBT {
			if d.col <= 3 {
				btClosers.appendIdx(int32(idx), n)
			}
		} else {
			if d.col <= 3 {
				tildeClosers.appendIdx(int32(idx), n)
			} else {
				if indentedTildeClosers == nil {
					indentedTildeClosers = make(map[uint32]*fenceCloserListCompact)
				}
				cl := indentedTildeClosers[d.col]
				if cl == nil {
					cl = &fenceCloserListCompact{}
					indentedTildeClosers[d.col] = cl
				}
				cl.appendIdx(int32(idx), n)
			}
		}
	}
	btClosers.finalizeCompact(delims)
	tildeClosers.finalizeCompact(delims)
	for _, cl := range indentedTildeClosers {
		cl.finalizeCompact(delims)
	}

	var nextSameBTStack [64]int32
	var nextSameBT []int32
	if hasAnyBT {
		if n <= len(nextSameBTStack) {
			nextSameBT = nextSameBTStack[:n]
		} else {
			pooledBuf, pooledPtr := acquireOutlineInt32(n)
			defer releaseOutlineInt32(pooledBuf, pooledPtr)
			nextSameBT = pooledBuf
		}
		var lastSmallBT [16]int32
		for k := range lastSmallBT {
			lastSmallBT[k] = -1
		}
		var lastLargeBT map[uint32]int32
		for idx := n - 1; idx >= 0; idx-- {
			d := delims[idx]
			if d.flags&delimFlagBacktick == 0 {
				nextSameBT[idx] = -1
				continue
			}
			dl := d.end - d.start
			if dl < uint32(len(lastSmallBT)) {
				nextSameBT[idx] = lastSmallBT[dl]
				lastSmallBT[dl] = int32(idx)
			} else {
				if prev, ok := lastLargeBT[dl]; ok {
					nextSameBT[idx] = prev
				} else {
					nextSameBT[idx] = -1
				}
				if lastLargeBT == nil {
					lastLargeBT = make(map[uint32]int32)
				}
				lastLargeBT[dl] = int32(idx)
			}
		}
	}

	for i := 0; i < n; i++ {
		d := delims[i]
		isBT := d.flags&delimFlagBacktick != 0
		markerLen := d.end - d.start
		if isBT && d.flags&delimFlagEscaped != 0 {
			continue // Markdown escaping applies to openers, not code contents.
		}
		isIndent := d.flags&delimFlagIndentSpaces != 0
		isStdFence := markerLen >= 3 && isIndent && d.col <= 3
		if isBT && isStdFence && d.flags&delimFlagHasLaterBT != 0 {
			isStdFence = false // A same-line closing run denotes inline code.
		}
		isIndentedTildeFence := !isBT && markerLen >= 3 && isIndent && d.col > 3
		if !isBT && !isStdFence && !isIndentedTildeFence {
			continue
		}
		if isStdFence || isIndentedTildeFence {
			if d.flags&delimFlagHasNextLine == 0 {
				continue
			}
			j := -1
			if isBT {
				j = btClosers.nextMatchCompact(delims, int32(i), markerLen)
			} else if isStdFence {
				j = tildeClosers.nextMatchCompact(delims, int32(i), markerLen)
			} else if cl := indentedTildeClosers[d.col]; cl != nil {
				j = cl.nextMatchCompact(delims, int32(i), markerLen)
			}
			if j >= 0 {
				onMatch(i, j, true)
				i = j
			}
			continue
		}
		if hasAnyBT {
			if j := int(nextSameBT[i]); j >= 0 {
				onMatch(i, j, false)
				i = j
			}
		}
	}
	btClosers.release()
	tildeClosers.release()
	for _, cl := range indentedTildeClosers {
		cl.release()
	}
}

type outlineCodeDelim struct {
	start            int
	end              int
	lineStart        int
	lineEnd          int
	indentSpaces     bool
	restEmpty        bool
	hasLaterBTOnLine bool
	escaped          bool
}

type fenceCloserList struct {
	indices      []int
	suffixMaxLen []int
	cursor       int
}

func (l *fenceCloserList) finalize(delims []outlineCodeDelim) {
	n := len(l.indices)
	if n == 0 {
		return
	}
	l.suffixMaxLen = make([]int, n)
	maxL := 0
	for k := n - 1; k >= 0; k-- {
		d := delims[l.indices[k]]
		if dl := d.end - d.start; dl > maxL {
			maxL = dl
		}
		l.suffixMaxLen[k] = maxL
	}
}

func (l *fenceCloserList) nextMatch(delims []outlineCodeDelim, openIdx, minLen int) int {
	for l.cursor < len(l.indices) && l.indices[l.cursor] <= openIdx {
		l.cursor++
	}
	if l.cursor >= len(l.indices) || l.suffixMaxLen[l.cursor] < minLen {
		return -1
	}
	for k := l.cursor; k < len(l.indices); k++ {
		idx := l.indices[k]
		if delims[idx].end-delims[idx].start >= minLen {
			l.cursor = k + 1
			return idx
		}
	}
	return -1
}

// scanOutlineCodeDelims collects backtick runs (>=1) and tilde runs (>=3) along with
// per-delimiter line and fence metadata in a single O(N) pass over text.
func scanOutlineCodeDelims(text string) []outlineCodeDelim {
	if uint64(len(text)) > math.MaxUint32 {
		return scanOutlineCodeDelimsWide(text)
	}
	var stackBuf [64]outlineCodeDelimCompact
	compact, heapBuf, pooled := scanOutlineCodeDelimsCompact(text, stackBuf[:0])
	if len(compact) == 0 {
		releaseCompactOutlineDelims(heapBuf, pooled)
		return nil
	}
	out := make([]outlineCodeDelim, len(compact))
	textLen := len(text)
	for i, c := range compact {
		start := int(c.start)
		end := int(c.end)
		indentSpaces := c.flags&delimFlagIndentSpaces != 0
		lineEnd := textLen
		if indentSpaces && end-start >= 3 && c.flags&delimFlagHasNextLine != 0 {
			if nl := strings.IndexByte(text[end:], '\n'); nl >= 0 {
				lineEnd = end + nl
			}
		}
		out[i] = outlineCodeDelim{
			start:            start,
			end:              end,
			lineStart:        int(c.start - c.col),
			lineEnd:          lineEnd,
			indentSpaces:     indentSpaces,
			restEmpty:        c.flags&delimFlagRestEmpty != 0,
			hasLaterBTOnLine: c.flags&delimFlagHasLaterBT != 0,
			escaped:          c.flags&delimFlagEscaped != 0,
		}
	}
	releaseCompactOutlineDelims(heapBuf, pooled)
	return out
}

func scanOutlineCodeDelimsWide(text string) []outlineCodeDelim {
	hasBT := strings.IndexByte(text, '`') >= 0
	hasTilde := strings.Contains(text, "~~~")
	if !hasBT && !hasTilde {
		return nil
	}
	var delims []outlineCodeDelim
	curLineStart := 0
	lastLineStart := -1
	scannedForNL := 0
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
		var start, end int
		if btRel >= 0 && (tildeRel < 0 || btRel < tildeRel) {
			start = p + btRel
			end = start + 1
			for end < len(text) && text[end] == '`' {
				end++
			}
		} else if tildeRel >= 0 {
			start = p + tildeRel
			end = start + 3
			for end < len(text) && text[end] == '~' {
				end++
			}
		} else {
			break
		}
		if nl := strings.LastIndexByte(text[scannedForNL:start], '\n'); nl >= 0 {
			curLineStart = scannedForNL + nl + 1
		}
		scannedForNL = end
		firstOnLine := lastLineStart != curLineStart
		lastLineStart = curLineStart
		indentSpaces := firstOnLine && isAllASCIISpaces(text[curLineStart:start])
		escaped := false
		if text[start] == '`' {
			backslashes := 0
			for at := start - 1; at >= 0 && text[at] == '\\'; at-- {
				backslashes++
			}
			escaped = backslashes%2 != 0
		}
		lineEnd := len(text)
		restEmpty := false
		hasLaterBTOnLine := false
		if indentSpaces && end-start >= 3 {
			if nl := strings.IndexByte(text[end:], '\n'); nl >= 0 {
				lineEnd = end + nl
			}
			restEmpty = isAllTrimSpaceEmpty(text[end:lineEnd])
			if text[start] == '`' && !restEmpty {
				hasLaterBTOnLine = strings.IndexByte(text[end:lineEnd], '`') >= 0
			}
		}
		delims = append(delims, outlineCodeDelim{
			start:            start,
			end:              end,
			lineStart:        curLineStart,
			lineEnd:          lineEnd,
			indentSpaces:     indentSpaces,
			restEmpty:        restEmpty,
			hasLaterBTOnLine: hasLaterBTOnLine,
			escaped:          escaped,
		})
		p = end
	}
	return delims
}

// matchOutlineCodeDelims pairs fenced code blocks (including indented tilde fences
// inside list items) and inline backtick spans in worst-case O(N) time.
func matchOutlineCodeDelims(text string, delims []outlineCodeDelim, onMatch func(openIdx, closeIdx int, isFence bool)) {
	n := len(delims)
	if n < 2 {
		return
	}
	if uint64(len(text)) > math.MaxUint32 || n > math.MaxInt32 {
		matchOutlineCodeDelimsWide(text, delims, onMatch)
		return
	}
	var btClosers, tildeClosers fenceCloserListCompact
	var indentedTildeClosers map[int]*fenceCloserListCompact
	hasAnyBT := false
	for idx, d := range delims {
		if text[d.start] == '`' {
			hasAnyBT = true
		}
		if !d.indentSpaces || !d.restEmpty || d.end-d.start < 3 {
			continue
		}
		indent := d.start - d.lineStart
		if text[d.start] == '`' {
			if indent <= 3 {
				btClosers.appendIdx(int32(idx), n)
			}
		} else {
			if indent <= 3 {
				tildeClosers.appendIdx(int32(idx), n)
			} else {
				if indentedTildeClosers == nil {
					indentedTildeClosers = make(map[int]*fenceCloserListCompact)
				}
				cl := indentedTildeClosers[indent]
				if cl == nil {
					cl = &fenceCloserListCompact{}
					indentedTildeClosers[indent] = cl
				}
				cl.appendIdx(int32(idx), n)
			}
		}
	}
	btClosers.finalizeWide(delims)
	tildeClosers.finalizeWide(delims)
	for _, cl := range indentedTildeClosers {
		cl.finalizeWide(delims)
	}

	var nextSameBTStack [64]int32
	var nextSameBT []int32
	if hasAnyBT {
		if n <= len(nextSameBTStack) {
			nextSameBT = nextSameBTStack[:n]
		} else {
			pooledBuf, pooledPtr := acquireOutlineInt32(n)
			defer releaseOutlineInt32(pooledBuf, pooledPtr)
			nextSameBT = pooledBuf
		}
		var lastSmallBT [16]int32
		for k := range lastSmallBT {
			lastSmallBT[k] = -1
		}
		var lastLargeBT map[int]int32
		for idx := n - 1; idx >= 0; idx-- {
			d := delims[idx]
			if text[d.start] != '`' {
				nextSameBT[idx] = -1
				continue
			}
			dl := d.end - d.start
			if dl < len(lastSmallBT) {
				nextSameBT[idx] = lastSmallBT[dl]
				lastSmallBT[dl] = int32(idx)
			} else {
				if prev, ok := lastLargeBT[dl]; ok {
					nextSameBT[idx] = prev
				} else {
					nextSameBT[idx] = -1
				}
				if lastLargeBT == nil {
					lastLargeBT = make(map[int]int32)
				}
				lastLargeBT[dl] = int32(idx)
			}
		}
	}

	for i := 0; i < n; i++ {
		d := delims[i]
		markerCh := text[d.start]
		markerLen := d.end - d.start
		if markerCh == '`' && d.escaped {
			continue // Markdown escaping applies to openers, not code contents.
		}
		indent := d.start - d.lineStart
		isStdFence := markerLen >= 3 && d.indentSpaces && indent <= 3
		if markerCh == '`' && isStdFence && d.hasLaterBTOnLine {
			isStdFence = false // A same-line closing run denotes inline code.
		}
		isIndentedTildeFence := markerCh == '~' && markerLen >= 3 && d.indentSpaces && indent > 3
		if markerCh == '~' && !isStdFence && !isIndentedTildeFence {
			continue
		}
		if isStdFence || isIndentedTildeFence {
			if d.lineEnd >= len(text) {
				continue
			}
			j := -1
			if markerCh == '`' {
				j = btClosers.nextMatchWide(delims, int32(i), uint32(markerLen))
			} else if isStdFence {
				j = tildeClosers.nextMatchWide(delims, int32(i), uint32(markerLen))
			} else if cl := indentedTildeClosers[indent]; cl != nil {
				j = cl.nextMatchWide(delims, int32(i), uint32(markerLen))
			}
			if j >= 0 {
				onMatch(i, j, true)
				i = j
			}
			continue
		}
		if hasAnyBT {
			if j := int(nextSameBT[i]); j >= 0 {
				onMatch(i, j, false)
				i = j
			}
		}
	}
	btClosers.release()
	tildeClosers.release()
	for _, cl := range indentedTildeClosers {
		cl.release()
	}
}

func matchOutlineCodeDelimsWide(text string, delims []outlineCodeDelim, onMatch func(openIdx, closeIdx int, isFence bool)) {
	if len(delims) < 2 {
		return
	}
	var btClosers, tildeClosers fenceCloserList
	var indentedTildeClosers map[int]*fenceCloserList
	hasAnyBT := false
	for idx, d := range delims {
		if text[d.start] == '`' {
			hasAnyBT = true
		}
		if !d.indentSpaces || !d.restEmpty || d.end-d.start < 3 {
			continue
		}
		indent := d.start - d.lineStart
		if text[d.start] == '`' {
			if indent <= 3 {
				btClosers.indices = append(btClosers.indices, idx)
			}
		} else {
			if indent <= 3 {
				tildeClosers.indices = append(tildeClosers.indices, idx)
			} else {
				if indentedTildeClosers == nil {
					indentedTildeClosers = make(map[int]*fenceCloserList)
				}
				cl := indentedTildeClosers[indent]
				if cl == nil {
					cl = &fenceCloserList{}
					indentedTildeClosers[indent] = cl
				}
				cl.indices = append(cl.indices, idx)
			}
		}
	}
	btClosers.finalize(delims)
	tildeClosers.finalize(delims)
	for _, cl := range indentedTildeClosers {
		cl.finalize(delims)
	}

	var nextSameBTBuf [64]int
	var nextSameBT []int
	if hasAnyBT {
		if len(delims) <= len(nextSameBTBuf) {
			nextSameBT = nextSameBTBuf[:len(delims)]
		} else {
			nextSameBT = make([]int, len(delims))
		}
		var lastSmallBT [16]int
		for k := range lastSmallBT {
			lastSmallBT[k] = -1
		}
		var lastLargeBT map[int]int
		for idx := len(delims) - 1; idx >= 0; idx-- {
			d := delims[idx]
			if text[d.start] != '`' {
				nextSameBT[idx] = -1
				continue
			}
			dl := d.end - d.start
			if dl < len(lastSmallBT) {
				nextSameBT[idx] = lastSmallBT[dl]
				lastSmallBT[dl] = idx
			} else {
				if prev, ok := lastLargeBT[dl]; ok {
					nextSameBT[idx] = prev
				} else {
					nextSameBT[idx] = -1
				}
				if lastLargeBT == nil {
					lastLargeBT = make(map[int]int)
				}
				lastLargeBT[dl] = idx
			}
		}
	}

	for i := 0; i < len(delims); i++ {
		d := delims[i]
		markerCh := text[d.start]
		markerLen := d.end - d.start
		if markerCh == '`' && d.escaped {
			continue // Markdown escaping applies to openers, not code contents.
		}
		indent := d.start - d.lineStart
		isStdFence := markerLen >= 3 && d.indentSpaces && indent <= 3
		if markerCh == '`' && isStdFence && d.hasLaterBTOnLine {
			isStdFence = false // A same-line closing run denotes inline code.
		}
		isIndentedTildeFence := markerCh == '~' && markerLen >= 3 && d.indentSpaces && indent > 3
		if markerCh == '~' && !isStdFence && !isIndentedTildeFence {
			continue
		}
		if isStdFence || isIndentedTildeFence {
			if d.lineEnd >= len(text) {
				continue
			}
			j := -1
			if markerCh == '`' {
				j = btClosers.nextMatch(delims, i, markerLen)
			} else if isStdFence {
				j = tildeClosers.nextMatch(delims, i, markerLen)
			} else if cl := indentedTildeClosers[indent]; cl != nil {
				j = cl.nextMatch(delims, i, markerLen)
			}
			if j >= 0 {
				onMatch(i, j, true)
				i = j
			}
			continue
		}
		if hasAnyBT {
			if j := nextSameBT[i]; j >= 0 {
				onMatch(i, j, false)
				i = j
			}
		}
	}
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
	mask, _ := OutlineLiteralMaskWithCodeInto(text, false, nil, nil)
	return mask
}

func outlineLiteralMaskWithCode(text string, wantCodeMask bool) ([]bool, []bool) {
	return OutlineLiteralMaskWithCodeInto(text, wantCodeMask, nil, nil)
}

// OutlineLiteralMaskWithCodeInto computes the literal-protection mask (and optionally
// the code-only mask) for text, reusing maskBuf and codeMaskBuf when their capacities
// are at least len(text). Callers passing pooled buffers must not mutate or release
// them while the returned slices are in use.
func OutlineLiteralMaskWithCodeInto(text string, wantCodeMask bool, maskBuf, codeMaskBuf []bool) ([]bool, []bool) {
	n := len(text)
	if n == 0 {
		mask := make([]bool, 0)
		var codeMask []bool
		if wantCodeMask {
			codeMask = make([]bool, 0)
		}
		return mask, codeMask
	}
	var mask []bool
	if cap(maskBuf) >= n {
		mask = maskBuf[:n]
		clear(mask)
	} else {
		mask = make([]bool, n)
	}
	if uint64(n) <= math.MaxUint32 {
		var stackBuf [64]outlineCodeDelimCompact
		delims, heapBuf, pooled := scanOutlineCodeDelimsCompact(text, stackBuf[:0])
		if len(delims) > 0 {
			matchOutlineCodeDelimsCompact(delims, func(openIdx, closeIdx int, _ bool) {
				for k := int(delims[openIdx].start); k < int(delims[closeIdx].end); k++ {
					mask[k] = true
				}
			})
			for _, d := range delims {
				if d.end-d.start < 3 || mask[d.start] {
					continue
				}
				if d.flags&delimFlagIndentSpaces != 0 && d.col <= 3 {
					// An unmatched fence is still literal-looking text. Never remove
					// apparent list numbers from its remaining body.
					for k := int(d.start - d.col); k < n; k++ {
						mask[k] = true
					}
					break
				}
			}
		}
		releaseCompactOutlineDelims(heapBuf, pooled)
	} else if delims := scanOutlineCodeDelimsWide(text); len(delims) > 0 {
		matchOutlineCodeDelimsWide(text, delims, func(openIdx, closeIdx int, _ bool) {
			for k := delims[openIdx].start; k < delims[closeIdx].end; k++ {
				mask[k] = true
			}
		})
		for _, d := range delims {
			if d.end-d.start < 3 || mask[d.start] {
				continue
			}
			if d.indentSpaces && d.start-d.lineStart <= 3 {
				// An unmatched fence is still literal-looking text. Never remove
				// apparent list numbers from its remaining body.
				for k := d.lineStart; k < n; k++ {
					mask[k] = true
				}
				break
			}
		}
	}
	var codeMask []bool
	if wantCodeMask {
		if cap(codeMaskBuf) >= n {
			codeMask = codeMaskBuf[:n]
		} else {
			codeMask = make([]bool, n)
		}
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
