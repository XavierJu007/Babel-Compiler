package main

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Boundaries are inspected without consuming separators, so adjacent values such
// as "1,2,3" are all checked. These are lexical guards, not relation proofs.
var standaloneNumRegex = regexp.MustCompile(`[+-]?\d+(?:\.\d+)*(?:[eE][+-]?\d+)?%?`)
var numberUnitRegex = regexp.MustCompile(`(?i)^\s*(milliseconds?|seconds?|minutes?|hours?|days?|weeks?|months?|years?|bytes?|reqs/s|req/s|ops/s|reqs/min|req/min|reqs/h|req/h|次/秒|次/s|次/分钟|次/min|次/小时|次/h|次/天|次/d|kbps|mbps|gbps|bps|qps|rps|tps|rpm|fps|khz|mhz|ghz|reqs|req|hz|px|pt|rem|em|ms|min|sec|kib|mib|gib|tib|kb|mb|gb|tb|usd|cny|rmb|eur|gbp|jpy|°c|°f|℃|℉|s|h|d|b|毫秒|分钟|小时|字节|个月|周|年|秒|天|次|(?:千|万|亿)?元)`)
var perSecondPrefixRE = regexp.MustCompile(`(?i)(?:每秒|per\s+second|/\s*s)$`)
var numberOperatorRegex = regexp.MustCompile(`(?i)([<>=!≤≥≠+\-]+|大于(?:或)?等于|小于(?:或)?等于|不低于|不少于|不小于|至少|未超过|不得超过|不超过|不高于|不大于|至多|最多|超过|高于|大于|低于|小于|等于|\b(?:at\s+least|at\s+most|no\s+less\s+than|no\s+more\s+than|greater\s+than(?:\s+or\s+equal\s+to)?|less\s+than(?:\s+or\s+equal\s+to)?|more\s+than|fewer\s+than))\s*$`)
var numberTrailingOperatorRegex = regexp.MustCompile(`^\s*([<>=!≤≥≠+\-]+)`)

type numberOccurrence struct {
	Value    string
	Operator string
	Unit     string
	Subject  string
}

var numberSubjectTokenRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]{1,31}|[\p{Han}]{2,8})\s*$`)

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
			for start > 0 && isASCIIOperatorSymbol(before[start-1]) {
				start--
			}
			if start == 0 || before[start-1] < 0x80 {
				return before[start:trimEnd], start, trimEnd, true
			}
		} else {
			if trimEnd < 2 {
				return "", -1, trimEnd, false
			}
			c1 := before[trimEnd-2] | 0x20
			c2 := last | 0x20
			if !((c1 == 's' && c2 == 't') || (c1 == 'a' && c2 == 'n') || (c1 == 't' && c2 == 'o')) {
				return "", -1, trimEnd, false
			}
		}
	}
	if idx := numberOperatorRegex.FindStringSubmatchIndex(before[:trimEnd]); len(idx) >= 4 {
		return before[idx[2]:idx[3]], idx[2], trimEnd, true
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
	if after[i] < 0x80 {
		if !isASCIIOperatorSymbol(after[i]) {
			return ""
		}
		j := i + 1
		for j < len(after) && isASCIIOperatorSymbol(after[j]) {
			j++
		}
		if j == len(after) || after[j] < 0x80 {
			return after[i:j]
		}
	}
	if m := numberTrailingOperatorRegex.FindStringSubmatch(after); len(m) > 1 {
		return m[1]
	}
	return ""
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

func normalizeNumberOperator(op string) string {
	switch strings.ToLower(strings.Join(strings.Fields(op), " ")) {
	case "≥", "不低于", "不少于", "不小于", "至少", "大于等于", "大于或等于", "at least", "no less than", "greater than or equal to":
		return ">="
	case "≤", "未超过", "不得超过", "不超过", "不高于", "不大于", "至多", "最多", "小于等于", "小于或等于", "at most", "no more than", "less than or equal to":
		return "<="
	case "≠":
		return "!="
	case "超过", "高于", "大于", "greater than", "more than":
		return ">"
	case "低于", "小于", "less than", "fewer than":
		return "<"
	case "等于", "==":
		return "="
	case ">=", "<=", "!=", ">", "<", "=":
		return op
	default:
		return "" // An arrow or an unsupported operator is not a comparison.
	}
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
	if scopePrefix != "" {
		for offset := 0; offset < len(scopePrefix); {
			loc := constraintMarkerRegex.FindStringIndex(scopePrefix[offset:])
			if loc == nil {
				break
			}
			marker := scopePrefix[offset+loc[0] : offset+loc[1]]
			switch constraintKind(marker) {
			case "prohibition", "factual_negation", "negative_recommendation", "exemption", "ambiguous":
				return "", opStart, trimEnd
			}
			if loc[1] == 0 {
				offset++
			} else {
				offset += loc[1]
			}
		}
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
	if unit == "B" {
		return "byte"
	}
	switch strings.ToLower(unit) {
	case "millisecond", "milliseconds", "ms", "毫秒":
		return "ms"
	case "second", "seconds", "sec", "s", "秒":
		return "s"
	case "minute", "minutes", "min", "分钟":
		return "min"
	case "hour", "hours", "h", "小时":
		return "h"
	case "day", "days", "d", "天":
		return "d"
	case "week", "weeks", "周":
		return "week"
	case "month", "months", "个月":
		return "month"
	case "year", "years", "年":
		return "year"
	case "byte", "bytes", "字节":
		return "byte"
	case "kib":
		return "KiB"
	case "mib":
		return "MiB"
	case "gib":
		return "GiB"
	case "tib":
		return "TiB"
	case "°c", "℃":
		return "°C"
	case "°f", "℉":
		return "°F"
	case "req/s", "reqs/s", "qps", "rps", "次/秒", "次/s":
		return "req/s"
	case "req/min", "reqs/min", "rpm", "次/分钟", "次/min":
		return "req/min"
	case "req/h", "reqs/h", "次/小时", "次/h":
		return "req/h"
	case "次/天", "次/d":
		return "req/d"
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

func numberOccurrencesWithMask(s string, maskPtr *[]bool) []numberOccurrence {
	if !hasASCIIDigit(s) {
		return nil
	}
	locs := standaloneNumRegex.FindAllStringIndex(s, -1)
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
	var result []numberOccurrence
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
		if idx := numberUnitRegex.FindStringSubmatchIndex(s[end:unitLimit]); len(idx) >= 4 {
			unit = s[end+idx[2] : end+idx[3]]
			unitEnd = end + idx[1]
			unitAdjacent = idx[2] == 0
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
				prefixTrimmed = strings.TrimSpace(numberOperatorRegex.ReplaceAllString(strings.TrimSpace(prefix), ""))
			} else if opStart >= 0 {
				prefixTrimmed = strings.TrimSpace(prefix[:opStart])
			} else {
				prefixTrimmed = strings.TrimSpace(prefix)
			}
			switch {
			case strings.Contains(localPrefix, "每秒") || strings.Contains(localPrefix, "每s") || perSecondPrefixRE.MatchString(prefixTrimmed):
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
