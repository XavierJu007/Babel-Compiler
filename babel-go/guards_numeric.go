package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Boundaries are inspected without consuming separators, so adjacent values such
// as "1,2,3" are all checked. These are lexical guards, not relation proofs.
var standaloneNumRegex = regexp.MustCompile(`[+-]?\d+(?:\.\d+)*(?:[eE][+-]?\d+)?%?`)
var numberUnitRegex = regexp.MustCompile(`(?i)^\s*(milliseconds?|seconds?|minutes?|hours?|days?|weeks?|months?|years?|bytes?|reqs/s|req/s|ops/s|次/秒|次/s|kbps|mbps|gbps|bps|qps|rps|tps|rpm|fps|khz|mhz|ghz|reqs|req|hz|px|pt|rem|em|ms|min|sec|kib|mib|gib|tib|kb|mb|gb|tb|usd|cny|rmb|eur|gbp|jpy|°c|°f|℃|℉|s|h|d|b|毫秒|分钟|小时|字节|个月|周|年|秒|天|次|(?:千|万|亿)?元)`)
var perSecondPrefixRE = regexp.MustCompile(`(?i)(?:每秒|per\s+second|/\s*s)$`)
var numberOperatorRegex = regexp.MustCompile(`(?i)([<>=!≤≥≠+\-]+|大于(?:或)?等于|小于(?:或)?等于|不低于|不少于|至少|未超过|不超过|不高于|至多|超过|高于|大于|低于|小于|等于|\b(?:at\s+least|at\s+most|no\s+less\s+than|no\s+more\s+than|greater\s+than(?:\s+or\s+equal\s+to)?|less\s+than(?:\s+or\s+equal\s+to)?|more\s+than|fewer\s+than))\s*$`)
var numberTrailingOperatorRegex = regexp.MustCompile(`^\s*([<>=!≤≥≠+\-]+)`)

type numberOccurrence struct {
	Value    string
	Operator string
	Unit     string
	Subject  string
}

var numberSubjectTokenRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]{1,31}|[\p{Han}]{2,8})\s*$`)

func adjacentNumberSubject(prefix, op string) string {
	if op == "" {
		return ""
	}
	loc := numberOperatorRegex.FindStringIndex(prefix)
	if loc == nil {
		return ""
	}
	beforeOp := strings.TrimSpace(prefix[:loc[0]])
	if beforeOp == "" {
		return ""
	}
	if m := numberSubjectTokenRE.FindStringSubmatch(beforeOp); len(m) > 1 {
		return strings.ToLower(strings.TrimSpace(m[1]))
	}
	return ""
}

func isASCIIIdentifier(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func normalizeNumberOperator(op string) string {
	switch strings.ToLower(strings.Join(strings.Fields(op), " ")) {
	case "≥", "不低于", "不少于", "至少", "大于等于", "大于或等于", "at least", "no less than", "greater than or equal to":
		return ">="
	case "≤", "未超过", "不超过", "不高于", "至多", "小于等于", "小于或等于", "at most", "no more than", "less than or equal to":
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

func adjacentNumberOperator(before, after string) string {
	left, right := "", ""
	scopePrefix := before
	if m := numberOperatorRegex.FindStringSubmatch(before); len(m) > 1 {
		left = normalizeNumberOperator(m[1])
		scopePrefix = strings.TrimSuffix(strings.TrimSpace(before), m[1])
	}
	if m := numberTrailingOperatorRegex.FindStringSubmatch(after); len(m) > 1 {
		// Store the relation with the number on the right: 5 <= x becomes x >= 5.
		right = reverseNumberOperator(normalizeNumberOperator(m[1]))
	}
	// Negation can change a comparison's meaning or scope. This lexer does not
	// prove what "not less than" / "cannot exceed" means; leave such clauses to
	// model comparison instead of treating an inner operator as the whole claim.
	if numberNegationUncertain(scopePrefix) {
		return "" // Do not compare an inner operator as if its negation were absent.
	}
	scopePrefix = localClausePrefix(scopePrefix)
	for _, marker := range constraintMarkerRegex.FindAllString(scopePrefix, -1) {
		switch constraintKind(marker) {
		case "prohibition", "factual_negation", "negative_recommendation", "exemption", "ambiguous":
			return ""
		}
	}
	if left != "" && right != "" && left != right {
		return "" // Two different relations cannot be represented by one operator.
	}
	if left != "" {
		return left
	}
	return right
}

func normalizeNumberUnit(unit string) string {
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
	default:
		return unit // Case can distinguish bytes from bits; do not fold it.
	}
}

const maxNumericWindowBytes = 256

func numberOccurrences(s string) []numberOccurrence {
	var result []numberOccurrence
	labels := structuralNumberSpans(s)
	labelIdx := 0
	for _, loc := range standaloneNumRegex.FindAllStringIndex(s, -1) {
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
		if m := numberUnitRegex.FindStringSubmatch(s[end:]); len(m) > 1 {
			unit = m[1]
			unitEnd = end + len(m[0])
			if unitEnd < len(s) && isASCIIIdentifier(s[unitEnd]) {
				unit = ""
				unitEnd = end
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
		op := adjacentNumberOperator(prefix, suffix)
		subject := adjacentNumberSubject(prefix, op)
		normUnit := normalizeNumberUnit(unit)
		if normUnit == "次" {
			prefixTrimmed := strings.TrimSpace(numberOperatorRegex.ReplaceAllString(strings.TrimSpace(prefix), ""))
			if strings.HasSuffix(prefixTrimmed, "每秒") || perSecondPrefixRE.MatchString(prefixTrimmed) {
				normUnit = "req/s"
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
