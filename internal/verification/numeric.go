package verification

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Boundaries are inspected without consuming separators, so adjacent values such
// as "1,2,3" are all checked. These are lexical guards, not relation proofs.

type numberOccurrence struct {
	Value    string
	Operator string
	Unit     string
	Subject  string
}

func isASCIIOperatorSymbol(b byte) bool {
	switch b {
	case '<', '>', '=', '!', '+', '-':
		return true
	}
	return false
}

func isRE2Space(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isNumberSubjectASCIIByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func isNumberSubjectStartByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func toLowerASCIIFast(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			buf := make([]byte, len(s))
			copy(buf, s[:i])
			for j := i; j < len(s); j++ {
				c := s[j]
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				buf[j] = c
			}
			return string(buf)
		}
	}
	return s
}

// matchEnglishOpWords matches a sequence of lowercased ASCII words separated
// by one or more RE2 spaces, ending at end, with a left \b word boundary.
func matchEnglishOpWords(s string, end int, words ...string) (int, bool) {
	pos := end
	for i := len(words) - 1; i >= 0; i-- {
		w := words[i]
		if pos < len(w) || !hasASCIIFoldAt(s, pos-len(w), w) {
			return -1, false
		}
		pos -= len(w)
		if i > 0 {
			if pos == 0 || !isRE2Space(s[pos-1]) {
				return -1, false
			}
			for pos > 0 && isRE2Space(s[pos-1]) {
				pos--
			}
		}
	}
	if pos > 0 && isASCIIIdentifier(s[pos-1]) {
		return -1, false
	}
	return pos, true
}

func isUnicodeOperatorSymbolAt(s string, end int) int {
	if end >= 3 && s[end-3] == 0xE2 && s[end-2] == 0x89 {
		b := s[end-1]
		if b == 0xA4 || b == 0xA5 || b == 0xA0 { // ≤, ≥, ≠
			return 3
		}
	}
	return 0
}

func matchNumberOperator(before string) (op string, opStart int, trimEnd int, ok bool) {
	trimEnd = len(before)
	for trimEnd > 0 && isRE2Space(before[trimEnd-1]) {
		trimEnd--
	}
	if trimEnd == 0 {
		return "", -1, 0, false
	}
	last := before[trimEnd-1]
	if last < 0x80 {
		if isASCIIOperatorSymbol(last) {
			start := trimEnd - 1
			for start > 0 {
				if before[start-1] < 0x80 {
					if isASCIIOperatorSymbol(before[start-1]) {
						start--
						continue
					}
					break
				}
				if w := isUnicodeOperatorSymbolAt(before, start); w > 0 {
					start -= w
					continue
				}
				break
			}
			return before[start:trimEnd], start, trimEnd, true
		}
		if trimEnd < 2 {
			return "", -1, trimEnd, false
		}
		c1 := before[trimEnd-2] | 0x20
		c2 := last | 0x20
		switch {
		case c1 == 's' && c2 == 't':
			if start, matched := matchEnglishOpWords(before, trimEnd, "at", "least"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "at", "most"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
		case c1 == 'a' && c2 == 'n':
			if start, matched := matchEnglishOpWords(before, trimEnd, "greater", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "no", "less", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "less", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "no", "more", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "more", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "fewer", "than"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
		case c1 == 't' && c2 == 'o':
			if start, matched := matchEnglishOpWords(before, trimEnd, "greater", "than", "or", "equal", "to"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
			if start, matched := matchEnglishOpWords(before, trimEnd, "less", "than", "or", "equal", "to"); matched {
				return before[start:trimEnd], start, trimEnd, true
			}
		}
		return "", -1, trimEnd, false
	}
	if w := isUnicodeOperatorSymbolAt(before, trimEnd); w > 0 {
		start := trimEnd - w
		for start > 0 {
			if before[start-1] < 0x80 {
				if isASCIIOperatorSymbol(before[start-1]) {
					start--
					continue
				}
				break
			}
			if uw := isUnicodeOperatorSymbolAt(before, start); uw > 0 {
				start -= uw
				continue
			}
			break
		}
		return before[start:trimEnd], start, trimEnd, true
	}
	head := before[:trimEnd]
	switch last {
	case 0x8E: // 于 = E4 BA 8E
		if trimEnd >= 15 {
			if strings.HasSuffix(head, "大于或等于") || strings.HasSuffix(head, "小于或等于") {
				return head[trimEnd-15:], trimEnd - 15, trimEnd, true
			}
		}
		if trimEnd >= 12 {
			if strings.HasSuffix(head, "大于等于") || strings.HasSuffix(head, "小于等于") {
				return head[trimEnd-12:], trimEnd - 12, trimEnd, true
			}
		}
		if trimEnd >= 9 {
			if strings.HasSuffix(head, "不低于") || strings.HasSuffix(head, "不少于") ||
				strings.HasSuffix(head, "不小于") || strings.HasSuffix(head, "不高于") ||
				strings.HasSuffix(head, "不大于") {
				return head[trimEnd-9:], trimEnd - 9, trimEnd, true
			}
		}
		if trimEnd >= 6 {
			if strings.HasSuffix(head, "高于") || strings.HasSuffix(head, "大于") ||
				strings.HasSuffix(head, "低于") || strings.HasSuffix(head, "小于") ||
				strings.HasSuffix(head, "等于") {
				return head[trimEnd-6:], trimEnd - 6, trimEnd, true
			}
		}
	case 0x87: // 过 = E8 BF 87
		if trimEnd >= 12 && strings.HasSuffix(head, "不得超过") {
			return head[trimEnd-12:], trimEnd - 12, trimEnd, true
		}
		if trimEnd >= 9 && (strings.HasSuffix(head, "未超过") || strings.HasSuffix(head, "不超过")) {
			return head[trimEnd-9:], trimEnd - 9, trimEnd, true
		}
		if trimEnd >= 6 && strings.HasSuffix(head, "超过") {
			return head[trimEnd-6:], trimEnd - 6, trimEnd, true
		}
	case 0x91: // 少 = E5 B0 91
		if trimEnd >= 6 && strings.HasSuffix(head, "至少") {
			return head[trimEnd-6:], trimEnd - 6, trimEnd, true
		}
	case 0x9A: // 多 = E5 A4 9A
		if trimEnd >= 6 && (strings.HasSuffix(head, "至多") || strings.HasSuffix(head, "最多")) {
			return head[trimEnd-6:], trimEnd - 6, trimEnd, true
		}
	}
	return "", -1, trimEnd, false
}

func matchTrailingNumberOperator(after string) string {
	i := 0
	for i < len(after) && isRE2Space(after[i]) {
		i++
	}
	if i == len(after) {
		return ""
	}
	j := i
	for j < len(after) {
		if after[j] < 0x80 {
			if isASCIIOperatorSymbol(after[j]) {
				j++
				continue
			}
			break
		}
		if j+2 < len(after) && after[j] == 0xE2 && after[j+1] == 0x89 {
			b := after[j+2]
			if b == 0xA4 || b == 0xA5 || b == 0xA0 { // ≤, ≥, ≠
				j += 3
				continue
			}
		}
		break
	}
	return after[i:j]
}

func adjacentNumberSubjectWithLoc(prefix, op string, opStart int) string {
	if op == "" || opStart < 0 {
		return ""
	}
	beforeOp := strings.TrimSpace(prefix[:opStart])
	beforeOp = strings.TrimSpace(strings.TrimRight(beforeOp, "`\"'"))
	if beforeOp == "" {
		return ""
	}
	last := beforeOp[len(beforeOp)-1]
	if last < 0x80 {
		if !isNumberSubjectASCIIByte(last) {
			return ""
		}
		start := len(beforeOp) - 1
		for start > 0 && isNumberSubjectASCIIByte(beforeOp[start-1]) {
			start--
		}
		run := beforeOp[start:]
		if len(run) < 2 {
			return ""
		}
		if len(run) > 32 {
			run = run[len(run)-32:]
		}
		for i := 0; i <= len(run)-2; i++ {
			if isNumberSubjectStartByte(run[i]) {
				return toLowerASCIIFast(run[i:])
			}
		}
		return ""
	}
	pos := len(beforeOp)
	hanCount := 0
	for pos > 0 && hanCount < 8 {
		r, w := utf8.DecodeLastRuneInString(beforeOp[:pos])
		if !unicode.Is(unicode.Han, r) {
			break
		}
		pos -= w
		hanCount++
	}
	if hanCount >= 2 {
		return beforeOp[pos:]
	}
	return ""
}

func adjacentNumberSubject(prefix, op string) string {
	if op == "" {
		return ""
	}
	_, opStart, _, ok := matchNumberOperator(prefix)
	if !ok {
		return ""
	}
	return adjacentNumberSubjectWithLoc(prefix, op, opStart)
}

func isASCIIIdentifier(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func matchOpPhrase(s string, words ...string) bool {
	i := 0
	for idx, w := range words {
		if idx > 0 {
			if i >= len(s) || !isASCIIWhitespace(s[i]) {
				return false
			}
			for i < len(s) && isASCIIWhitespace(s[i]) {
				i++
			}
		}
		if !hasASCIIFoldAt(s, i, w) {
			return false
		}
		i += len(w)
	}
	return i == len(s)
}

func normalizeNumberOperator(op string) string {
	switch op {
	case ">=", "<=", "!=", ">", "<", "=":
		return op
	case "==":
		return "="
	case "≥", "不低于", "不少于", "不小于", "至少", "大于等于", "大于或等于":
		return ">="
	case "≤", "未超过", "不得超过", "不超过", "不高于", "不大于", "至多", "最多", "小于等于", "小于或等于":
		return "<="
	case "≠":
		return "!="
	case "超过", "高于", "大于":
		return ">"
	case "低于", "小于":
		return "<"
	case "等于":
		return "="
	}
	if op == "" || op[0] >= utf8.RuneSelf {
		return ""
	}
	start, end := 0, len(op)
	for start < end && isASCIIWhitespace(op[start]) {
		start++
	}
	for end > start && isASCIIWhitespace(op[end-1]) {
		end--
	}
	trimmed := op[start:end]
	if trimmed == "" {
		return ""
	}
	switch trimmed[0] | 0x20 {
	case 'a':
		if matchOpPhrase(trimmed, "at", "least") {
			return ">="
		}
		if matchOpPhrase(trimmed, "at", "most") {
			return "<="
		}
	case 'f':
		if matchOpPhrase(trimmed, "fewer", "than") {
			return "<"
		}
	case 'g':
		if matchOpPhrase(trimmed, "greater", "than") {
			return ">"
		}
		if matchOpPhrase(trimmed, "greater", "than", "or", "equal", "to") {
			return ">="
		}
	case 'l':
		if matchOpPhrase(trimmed, "less", "than") {
			return "<"
		}
		if matchOpPhrase(trimmed, "less", "than", "or", "equal", "to") {
			return "<="
		}
	case 'm':
		if matchOpPhrase(trimmed, "more", "than") {
			return ">"
		}
	case 'n':
		if matchOpPhrase(trimmed, "no", "less", "than") {
			return ">="
		}
		if matchOpPhrase(trimmed, "no", "more", "than") {
			return "<="
		}
	}
	return "" // An arrow or an unsupported operator is not a comparison.
}

func reverseNumberOperator(op string) string {
	switch op {
	case ">":
		return "<"
	case ">=":
		return "<="
	case "<":
		return ">"
	case "<=":
		return ">="
	default:
		return op // Equality and inequality are symmetric.
	}
}

// Inspect only whether a public negation may still cover this number. Do not
// invert operators or try to prove Boolean equivalence. Balanced, completed
// negations before an unrelated comparison do not hide that comparison.
func numberNegationUncertain(prefix string) bool {
	if !strings.Contains(prefix, "¬") {
		return false
	}
	localStart := len(prefix) - len(localClausePrefix(prefix))
	for offset := 0; offset < len(prefix); {
		relative := strings.IndexRune(prefix[offset:], '¬')
		if relative < 0 {
			break
		}
		start := offset + relative
		offset = start + len("¬")
		tail := strings.TrimLeftFunc(prefix[offset:], unicode.IsSpace)
		if tail == "" {
			return true
		}
		first, _ := utf8.DecodeRuneInString(tail)
		if !strings.ContainsRune("(（[{", first) {
			if start >= localStart {
				return true // Ungrouped negation has an uncertain local scope.
			}
			continue
		}
		var closers []rune
		for _, r := range tail {
			switch r {
			case '(':
				closers = append(closers, ')')
			case '（':
				closers = append(closers, '）')
			case '[':
				closers = append(closers, ']')
			case '{':
				closers = append(closers, '}')
			case ')', '）', ']', '}':
				if len(closers) == 0 || closers[len(closers)-1] != r {
					return true // Malformed grouping still requires interpretation.
				}
				closers = closers[:len(closers)-1]
			}
			if len(closers) == 0 {
				break
			}
		}
		if len(closers) > 0 {
			return true // The number is inside a possibly multiline negation.
		}
	}
	return false
}

func adjacentNumberOperatorWithLoc(before, after string) (op string, opStart int, trimEnd int) {
	left, right := "", ""
	scopePrefix := before
	var rawOp string
	var hasOp bool
	rawOp, opStart, trimEnd, hasOp = matchNumberOperator(before)
	if hasOp {
		left = normalizeNumberOperator(rawOp)
		scopePrefix = strings.TrimSuffix(strings.TrimSpace(before), rawOp)
	}
	if trailing := matchTrailingNumberOperator(after); trailing != "" {
		// Store the relation with the number on the right: 5 <= x becomes x >= 5.
		right = reverseNumberOperator(normalizeNumberOperator(trailing))
	}
	if left == "" && right == "" {
		return "", opStart, trimEnd
	}
	// Negation can change a comparison's meaning or scope. This lexer does not
	// prove what "not less than" / "cannot exceed" means; leave such clauses to
	// model comparison instead of treating an inner operator as the whole claim.
	if numberNegationUncertain(scopePrefix) {
		return "", opStart, trimEnd // Do not compare an inner operator as if its negation were absent.
	}
	scopePrefix = localClausePrefix(scopePrefix)
	if scopePrefix != "" && hasDisqualifyingConstraintMarker(scopePrefix) {
		return "", opStart, trimEnd
	}
	if left != "" && right != "" && left != right {
		return "", opStart, trimEnd // Two different relations cannot be represented by one operator.
	}
	if left != "" {
		return left, opStart, trimEnd
	}
	return right, opStart, trimEnd
}

func adjacentNumberOperator(before, after string) string {
	op, _, _ := adjacentNumberOperatorWithLoc(before, after)
	return op
}

func normalizeNumberUnit(unit string) string {
	if unit == "" || unit == "s" || unit == "ms" || unit == "min" || unit == "h" || unit == "d" ||
		unit == "req/s" || unit == "req/min" || unit == "req/h" || unit == "byte" ||
		unit == "week" || unit == "month" || unit == "year" {
		return unit
	}
	if unit == "B" {
		return "byte"
	}
	if unit[0] >= utf8.RuneSelf {
		switch unit {
		case "毫秒":
			return "ms"
		case "秒":
			return "s"
		case "分钟":
			return "min"
		case "小时":
			return "h"
		case "天":
			return "d"
		case "周":
			return "week"
		case "个月":
			return "month"
		case "年":
			return "year"
		case "字节":
			return "byte"
		case "°C", "°c", "℃":
			return "°C"
		case "°F", "°f", "℉":
			return "°F"
		case "次/秒", "次/s", "次/S":
			return "req/s"
		case "次/分钟":
			return "req/min"
		case "次/小时":
			return "req/h"
		case "次/天", "次/d", "次/D":
			return "req/d"
		}
		if len(unit) > 4 && strings.HasPrefix(unit, "次/") {
			switch toLowerASCIIFast(unit[len("次/"):]) {
			case "min":
				return "req/min"
			case "h":
				return "req/h"
			case "s":
				return "req/s"
			case "d":
				return "req/d"
			}
		}
		return unit
	}
	switch toLowerASCIIFast(unit) {
	case "millisecond", "milliseconds", "ms":
		return "ms"
	case "second", "seconds", "sec", "s":
		return "s"
	case "minute", "minutes", "min":
		return "min"
	case "hour", "hours", "h":
		return "h"
	case "day", "days", "d":
		return "d"
	case "week", "weeks":
		return "week"
	case "month", "months":
		return "month"
	case "year", "years":
		return "year"
	case "byte", "bytes":
		return "byte"
	case "kib":
		return "KiB"
	case "mib":
		return "MiB"
	case "gib":
		return "GiB"
	case "tib":
		return "TiB"
	case "req/s", "reqs/s", "qps", "rps":
		return "req/s"
	case "req/min", "reqs/min", "rpm":
		return "req/min"
	case "req/h", "reqs/h":
		return "req/h"
	default:
		return unit // Case can distinguish bytes from bits; do not fold it.
	}
}

const maxNumericWindowBytes = 256

func hasASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func hasPotentialNumberedOutline(text string) bool {
	count := 0
	for offset := 0; offset < len(text); {
		nl := strings.IndexByte(text[offset:], '\n')
		end := len(text)
		if nl >= 0 {
			end = offset + nl
		}
		i := offset
		spaces := 0
		for i < end && text[i] == ' ' && spaces < 3 {
			i++
			spaces++
		}
		if i < end && text[i] == '#' {
			hashes := 0
			for i < end && text[i] == '#' && hashes < 6 {
				i++
				hashes++
			}
			for i < end && (text[i] == ' ' || text[i] == '\t') {
				i++
			}
		}
		if i < end && text[i] >= '0' && text[i] <= '9' {
			count++
			if count >= 2 {
				return true
			}
		}
		if nl < 0 {
			break
		}
		offset = end + 1
	}
	return false
}

func structuralNumberSpansWithMask(text string, mask []bool) [][2]int {
	if !hasPotentialNumberedOutline(text) {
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
	if len(spans) == 0 || outlineLabelsProtectedWithMask(text, mask) {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	return spans
}

func numberOccurrences(s string) []numberOccurrence {
	return numberOccurrencesWithMask(s, nil)
}

func appendStandaloneNumberSpans(dst [][2]int, s string) [][2]int {
	for i := 0; i < len(s); {
		start := i
		b := s[i]
		if b == '+' || b == '-' {
			if i+1 >= len(s) || s[i+1] < '0' || s[i+1] > '9' {
				i++
				continue
			}
			i++
		} else if b < '0' || b > '9' {
			i++
			continue
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		for i+1 < len(s) && s[i] == '.' && s[i+1] >= '0' && s[i+1] <= '9' {
			i += 2
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
		}
		if i+1 < len(s) && (s[i] == 'e' || s[i] == 'E') {
			exp := i + 1
			if s[exp] == '+' || s[exp] == '-' {
				exp++
			}
			if exp < len(s) && s[exp] >= '0' && s[exp] <= '9' {
				i = exp + 1
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
			}
		}
		if i < len(s) && s[i] == '%' {
			i++
		}
		dst = append(dst, [2]int{start, i})
	}
	return dst
}

// matchNumberUnit matches numberUnitRegex at the start of s (with optional
// leading RE2 whitespace) using exact leftmost-first regex precedence.
func matchNumberUnit(s string) (unit string, unitEnd int, unitAdjacent bool, ok bool) {
	i := 0
	for i < len(s) && isRE2Space(s[i]) {
		i++
	}
	if i >= len(s) {
		return "", 0, false, false
	}
	rest := s[i:]
	b := rest[0]
	matchLen := 0
	if b < utf8.RuneSelf {
		switch b | 0x20 {
		case 'b':
			switch {
			case hasASCIIFoldAt(rest, 0, "bytes"):
				matchLen = 5
			case hasASCIIFoldAt(rest, 0, "byte"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "bps"):
				matchLen = 3
			default:
				matchLen = 1
			}
		case 'c':
			if hasASCIIFoldAt(rest, 0, "cny") {
				matchLen = 3
			}
		case 'd':
			switch {
			case hasASCIIFoldAt(rest, 0, "days"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "day"):
				matchLen = 3
			default:
				matchLen = 1
			}
		case 'e':
			switch {
			case hasASCIIFoldAt(rest, 0, "eur"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "em"):
				matchLen = 2
			}
		case 'f':
			if hasASCIIFoldAt(rest, 0, "fps") {
				matchLen = 3
			}
		case 'g':
			switch {
			case hasASCIIFoldAt(rest, 0, "gbps"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "ghz"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "gib"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "gb"):
				// Note: regex lists "gb" before "gbp", so "gbp" matches "gb" and
				// is subsequently rejected by the trailing identifier boundary check.
				matchLen = 2
			}
		case 'h':
			switch {
			case hasASCIIFoldAt(rest, 0, "hours"):
				matchLen = 5
			case hasASCIIFoldAt(rest, 0, "hour"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "hz"):
				matchLen = 2
			default:
				matchLen = 1
			}
		case 'j':
			if hasASCIIFoldAt(rest, 0, "jpy") {
				matchLen = 3
			}
		case 'k':
			switch {
			case hasASCIIFoldAt(rest, 0, "kbps"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "khz"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "kib"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "kb"):
				matchLen = 2
			}
		case 'm':
			switch {
			case hasASCIIFoldAt(rest, 0, "milliseconds"):
				matchLen = 12
			case hasASCIIFoldAt(rest, 0, "millisecond"):
				matchLen = 11
			case hasASCIIFoldAt(rest, 0, "minutes"):
				matchLen = 7
			case hasASCIIFoldAt(rest, 0, "minute"):
				matchLen = 6
			case hasASCIIFoldAt(rest, 0, "months"):
				matchLen = 6
			case hasASCIIFoldAt(rest, 0, "month"):
				matchLen = 5
			case hasASCIIFoldAt(rest, 0, "mbps"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "mhz"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "mib"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "min"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "ms"):
				matchLen = 2
			case hasASCIIFoldAt(rest, 0, "mb"):
				matchLen = 2
			}
		case 'o':
			if hasASCIIFoldAt(rest, 0, "ops/s") {
				matchLen = 5
			}
		case 'p':
			if hasASCIIFoldAt(rest, 0, "px") || hasASCIIFoldAt(rest, 0, "pt") {
				matchLen = 2
			}
		case 'q':
			if hasASCIIFoldAt(rest, 0, "qps") {
				matchLen = 3
			}
		case 'r':
			switch {
			case hasASCIIFoldAt(rest, 0, "reqs/min"):
				matchLen = 8
			case hasASCIIFoldAt(rest, 0, "reqs/s"):
				matchLen = 6
			case hasASCIIFoldAt(rest, 0, "reqs/h"):
				matchLen = 6
			case hasASCIIFoldAt(rest, 0, "reqs"):
				matchLen = 4
			case hasASCIIFoldAt(rest, 0, "req/min"):
				matchLen = 7
			case hasASCIIFoldAt(rest, 0, "req/s"):
				matchLen = 5
			case hasASCIIFoldAt(rest, 0, "req/h"):
				matchLen = 5
			case hasASCIIFoldAt(rest, 0, "req"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "rps"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "rpm"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "rem"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "rmb"):
				matchLen = 3
			}
		case 's':
			switch {
			case hasASCIIFoldAt(rest, 0, "seconds"):
				matchLen = 7
			case hasASCIIFoldAt(rest, 0, "second"):
				matchLen = 6
			case hasASCIIFoldAt(rest, 0, "sec"):
				matchLen = 3
			default:
				matchLen = 1
			}
		case 't':
			switch {
			case hasASCIIFoldAt(rest, 0, "tps"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "tib"):
				matchLen = 3
			case hasASCIIFoldAt(rest, 0, "tb"):
				matchLen = 2
			}
		case 'u':
			if hasASCIIFoldAt(rest, 0, "usd") {
				matchLen = 3
			}
		case 'w':
			if hasASCIIFoldAt(rest, 0, "weeks") {
				matchLen = 5
			} else if hasASCIIFoldAt(rest, 0, "week") {
				matchLen = 4
			}
		case 'y':
			if hasASCIIFoldAt(rest, 0, "years") {
				matchLen = 5
			} else if hasASCIIFoldAt(rest, 0, "year") {
				matchLen = 4
			}
		}
	} else {
		switch b {
		case 0xC2: // ° = C2 B0
			if len(rest) >= 3 && rest[1] == 0xB0 {
				c := rest[2] | 0x20
				if c == 'c' || c == 'f' {
					matchLen = 3
				}
			}
		case 0xE2: // ℃ = E2 84 83, ℉ = E2 84 89
			if strings.HasPrefix(rest, "℃") || strings.HasPrefix(rest, "℉") {
				matchLen = 3
			}
		case 0xE4: // 个月, 万元, 亿元
			if strings.HasPrefix(rest, "个月") || strings.HasPrefix(rest, "万元") || strings.HasPrefix(rest, "亿元") {
				matchLen = 6
			}
		case 0xE5: // 分钟, 小时, 字节, 周, 年, 天, 千元, 元
			switch {
			case strings.HasPrefix(rest, "分钟"), strings.HasPrefix(rest, "小时"),
				strings.HasPrefix(rest, "字节"), strings.HasPrefix(rest, "千元"):
				matchLen = 6
			case strings.HasPrefix(rest, "周"), strings.HasPrefix(rest, "年"),
				strings.HasPrefix(rest, "天"), strings.HasPrefix(rest, "元"):
				matchLen = 3
			}
		case 0xE6: // 毫秒, 次/...
			if strings.HasPrefix(rest, "毫秒") {
				matchLen = 6
			} else if strings.HasPrefix(rest, "次") {
				if len(rest) >= 5 && rest[3] == '/' {
					switch {
					case strings.HasPrefix(rest[4:], "秒"), strings.HasPrefix(rest[4:], "天"):
						matchLen = 7
					case strings.HasPrefix(rest[4:], "分钟"), strings.HasPrefix(rest[4:], "小时"):
						matchLen = 10
					case hasASCIIFoldAt(rest, 4, "min"):
						matchLen = 7
					case (rest[4]|0x20) == 's' || (rest[4]|0x20) == 'h' || (rest[4]|0x20) == 'd':
						matchLen = 5
					default:
						matchLen = 3
					}
				} else {
					matchLen = 3
				}
			}
		case 0xE7: // 秒
			if strings.HasPrefix(rest, "秒") {
				matchLen = 3
			}
		}
	}
	if matchLen == 0 {
		return "", 0, false, false
	}
	return rest[:matchLen], i + matchLen, i == 0, true
}

func matchPerSecondSuffix(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasSuffix(s, "每秒") {
		return true
	}
	last := s[len(s)-1] | 0x20
	if last == 's' {
		p := len(s) - 1
		for p > 0 && isRE2Space(s[p-1]) {
			p--
		}
		return p > 0 && s[p-1] == '/'
	}
	if last == 'd' && len(s) >= 10 && hasASCIIFoldAt(s, len(s)-6, "second") {
		p := len(s) - 6
		if p == 0 || !isRE2Space(s[p-1]) {
			return false
		}
		for p > 0 && isRE2Space(s[p-1]) {
			p--
		}
		return p >= 3 && hasASCIIFoldAt(s, p-3, "per")
	}
	return false
}

func numberOccurrencesWithMask(s string, maskPtr *[]bool) []numberOccurrence {
	if !hasASCIIDigit(s) {
		return nil
	}
	var locBuf [64][2]int
	locs := appendStandaloneNumberSpans(locBuf[:0], s)
	if len(locs) == 0 {
		return nil
	}
	var labels [][2]int
	if hasPotentialNumberedOutline(s) {
		if maskPtr != nil {
			if *maskPtr == nil {
				*maskPtr = outlineLiteralMask(s)
			}
			labels = structuralNumberSpansWithMask(s, *maskPtr)
		} else {
			labels = structuralNumberSpans(s)
		}
	}
	result := make([]numberOccurrence, 0, len(locs))
	labelIdx := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		for labelIdx < len(labels) && labels[labelIdx][1] <= start {
			labelIdx++
		}
		if labelIdx < len(labels) && start >= labels[labelIdx][0] && end <= labels[labelIdx][1] {
			continue // Unreferenced list labels are layout, not business values.
		}
		// A hyphen between two numeric endpoints is a range separator.
		if start > 0 && (s[start] == '-' || s[start] == '+') && s[start-1] >= '0' && s[start-1] <= '9' {
			start++
		}
		if start > 0 && isASCIIIdentifier(s[start-1]) {
			continue
		}
		unit, unitEnd := "", end
		unitLimit := end + 32
		if unitLimit >= len(s) {
			unitLimit = len(s)
		} else {
			for unitLimit > end && !utf8.RuneStart(s[unitLimit]) {
				unitLimit--
			}
		}
		unitAdjacent := false
		if u, uEnd, adj, ok := matchNumberUnit(s[end:unitLimit]); ok {
			unit = u
			unitEnd = end + uEnd
			unitAdjacent = adj
			if unitEnd < len(s) && isASCIIIdentifier(s[unitEnd]) {
				unit = ""
				unitEnd = end
				unitAdjacent = false
			}
		}
		if end < len(s) && isASCIIIdentifier(s[end]) && unit == "" {
			continue
		}
		prefixStart := 0
		if start > maxNumericWindowBytes {
			prefixStart = start - maxNumericWindowBytes
			for prefixStart < start && !utf8.RuneStart(s[prefixStart]) {
				prefixStart++
			}
		}
		suffixEnd := len(s)
		if unitEnd+maxNumericWindowBytes < suffixEnd {
			suffixEnd = unitEnd + maxNumericWindowBytes
			for suffixEnd > unitEnd && !utf8.RuneStart(s[suffixEnd]) {
				suffixEnd--
			}
		}
		prefix := s[prefixStart:start]
		suffix := s[unitEnd:suffixEnd]
		op, opStart, trimEnd := adjacentNumberOperatorWithLoc(prefix, suffix)
		subject := adjacentNumberSubjectWithLoc(prefix, op, opStart)
		normUnit := normalizeNumberUnit(unit)
		if unitAdjacent && unit == "D" {
			if unitEnd < len(s) {
				r, _ := utf8.DecodeRuneInString(s[unitEnd:])
				if unicode.Is(unicode.Han, r) || (r >= 'A' && r <= 'Z') || unicode.IsSpace(r) {
					normUnit = "D"
				}
			}
		}
		if normUnit == "次" {
			localPrefix := localClausePrefix(prefix)
			var prefixTrimmed string
			trailingNonASCII := false
			if trimEnd > 0 && prefix[trimEnd-1] >= utf8.RuneSelf {
				if r, _ := utf8.DecodeLastRuneInString(prefix[:trimEnd]); unicode.IsSpace(r) {
					trailingNonASCII = true
				}
			}
			if trailingNonASCII {
				trimmed := strings.TrimSpace(prefix)
				if _, trimmedOpStart, _, matched := matchNumberOperator(trimmed); matched {
					prefixTrimmed = strings.TrimSpace(trimmed[:trimmedOpStart])
				} else {
					prefixTrimmed = trimmed
				}
			} else if opStart >= 0 {
				prefixTrimmed = strings.TrimSpace(prefix[:opStart])
			} else {
				prefixTrimmed = strings.TrimSpace(prefix)
			}
			switch {
			case strings.Contains(localPrefix, "每秒") || strings.Contains(localPrefix, "每s") || matchPerSecondSuffix(prefixTrimmed):
				normUnit = "req/s"
			case strings.Contains(localPrefix, "每分钟") || strings.Contains(localPrefix, "每分") || strings.Contains(localPrefix, "每min"):
				normUnit = "req/min"
			case strings.Contains(localPrefix, "每小时") || strings.Contains(localPrefix, "每h"):
				normUnit = "req/h"
			}
		}
		result = append(result, numberOccurrence{Value: s[start:end], Operator: op, Unit: normUnit, Subject: subject})
	}
	return result
}

func extractStandaloneNumbers(s string) []string {
	var nums []string
	seen := make(map[string]bool)
	for _, n := range numberOccurrences(s) {
		if !seen[n.Value] {
			seen[n.Value] = true
			nums = append(nums, n.Value)
		}
	}
	return nums
}
