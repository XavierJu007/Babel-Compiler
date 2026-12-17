package verification

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var exactQuoteContext = regexp.MustCompile(`(?i)逐字|原样|不得改写|不可改写|不翻译|保留为|\b(?:verbatim|literal|exact(?:ly)?|do not translate|don't translate)\b`)
var optionalExactQuoteContext = regexp.MustCompile(`(?:无需|无须|不必|不用|不需要|不要求)\s*(?:(?:保持|保留)\s*)?(?:逐字|原样)(?:\s*保留(?:为)?)?`)
var exactQuoteSuffix = regexp.MustCompile(`(?i)^\s*(?:(?:必须|需要|需|须|应|要|请)\s*)?(?:(?:保持|保留)\s*)?(?:逐字|原样|不得改写|不可改写|不翻译)|^\s*(?:must\s+be\s+)?(?:kept\s+)?(?:verbatim|exact(?:ly)?)\b`)
var fixedQuoteContext = regexp.MustCompile(`(?i)(?:返回|回复|输出)(?:固定(?:字符串|文本|值)?|字符串|字面量|文本|值)?\s*(?:为|是)?\s*(?::|：)?\s*$|(?:枚举(?:值)?|状态码|错误码|字符串)\s*(?:为|是|包括|取值为|取|含)?\s*(?::|：)?\s*$|\b(?:return|reply|output|header|payload|label|status|enum|string)\s*(?:value\s*)?(?:is|as|to)?\s*(?:=|:)?\s*$`)
var quoteListSeparator = regexp.MustCompile(`(?i)^\s*(?:[,，、/|]|或|和|及|与|and|or)\s*$`)
var fieldValueSuffix = regexp.MustCompile("(?i)^\\s*(?:写入|存入|赋值给)\\s*[A-Za-z_`\\p{Han}]")

type quotedText struct {
	start, end int
	raw, value string
}

// scanASCIIQuotedEnd matches "(?:\\[^\r\n]|[^"\\\r\n])*" (or single-quote equivalent)
// starting at start. When unclosed before \r/\n/EOF, failPos records the stop index so
// subsequent occurrences of the same quote byte before failPos can be skipped in O(1).
func scanASCIIQuotedEnd(s string, start int, quote byte) (end int, failPos int, ok bool) {
	n := len(s)
	for j := start + 1; j < n; {
		c := s[j]
		if c == quote {
			return j + 1, 0, true
		}
		if c == '\r' || c == '\n' {
			return 0, j, false
		}
		if c == '\\' {
			if j+1 >= n || s[j+1] == '\r' || s[j+1] == '\n' {
				return 0, j, false
			}
			j += 2
			continue
		}
		j++
	}
	return 0, n, false
}

// scanCJKQuotedEnd matches a 3-byte UTF-8 CJK/typographic quote pair whose closing
// delimiter has bytes (close0, 0x80, close2) with no intervening \r or \n.
func scanCJKQuotedEnd(s string, start int, close0, close2 byte) (end int, failPos int, ok bool) {
	n := len(s)
	for j := start + 3; j < n; j++ {
		c := s[j]
		if c == '\r' || c == '\n' {
			return 0, j, false
		}
		if c == close0 && j+2 < n && s[j+1] == 0x80 && s[j+2] == close2 {
			return j + 3, 0, true
		}
	}
	return 0, n, false
}

func quotedTexts(s string) []quotedText {
	n := len(s)
	if n < 2 {
		return nil
	}
	var result []quotedText
	doubleFailUntil := -1
	singleFailUntil := -1
	ldqFailUntil := -1 // “ ”
	lsqFailUntil := -1 // ‘ ’
	lcjFailUntil := -1 // 「 」
	lcwFailUntil := -1 // 『 』
	for i := 0; i < n; {
		switch s[i] {
		case '"':
			if i >= doubleFailUntil {
				if end, failPos, ok := scanASCIIQuotedEnd(s, i, '"'); ok {
					result = append(result, quotedText{i, end, s[i:end], s[i+1 : end-1]})
					i = end
					continue
				} else {
					doubleFailUntil = failPos
				}
			}
			i++
		case '\'':
			if i >= singleFailUntil {
				if end, failPos, ok := scanASCIIQuotedEnd(s, i, '\''); ok {
					if (i > 0 && isASCIIIdentifier(s[i-1])) || (end < n && isASCIIIdentifier(s[end])) {
						i++ // An English apostrophe may precede a real quote.
						continue
					}
					result = append(result, quotedText{i, end, s[i:end], s[i+1 : end-1]})
					i = end
					continue
				} else {
					singleFailUntil = failPos
				}
			}
			i++
		case 0xe2:
			if i+2 < n && s[i+1] == 0x80 {
				switch s[i+2] {
				case 0x9c: // “
					if i >= ldqFailUntil {
						if end, failPos, ok := scanCJKQuotedEnd(s, i, 0xe2, 0x9d); ok {
							result = append(result, quotedText{i, end, s[i:end], s[i+3 : end-3]})
							i = end
							continue
						} else {
							ldqFailUntil = failPos
						}
					}
					i += 3
					continue
				case 0x98: // ‘
					if i >= lsqFailUntil {
						if end, failPos, ok := scanCJKQuotedEnd(s, i, 0xe2, 0x99); ok {
							result = append(result, quotedText{i, end, s[i:end], s[i+3 : end-3]})
							i = end
							continue
						} else {
							lsqFailUntil = failPos
						}
					}
					i += 3
					continue
				}
			}
			i++
		case 0xe3:
			if i+2 < n && s[i+1] == 0x80 {
				switch s[i+2] {
				case 0x8c: // 「
					if i >= lcjFailUntil {
						if end, failPos, ok := scanCJKQuotedEnd(s, i, 0xe3, 0x8d); ok {
							result = append(result, quotedText{i, end, s[i:end], s[i+3 : end-3]})
							i = end
							continue
						} else {
							lcjFailUntil = failPos
						}
					}
					i += 3
					continue
				case 0x8e: // 『
					if i >= lcwFailUntil {
						if end, failPos, ok := scanCJKQuotedEnd(s, i, 0xe3, 0x8f); ok {
							result = append(result, quotedText{i, end, s[i:end], s[i+3 : end-3]})
							i = end
							continue
						} else {
							lcwFailUntil = failPos
						}
					}
					i += 3
					continue
				}
			}
			i++
		default:
			i++
		}
	}
	return result
}

// Decode actual JSON containers, including strings after null, numbers or
// nested objects. Uses a bounded O(N) per-document scan budget; if the budget
// is exhausted on pathological unclosed braces, the remaining tail is marked
// conservatively as protected so literals are never silently dropped.
func jsonContainerSpans(s string) [][2]int {
	var spans [][2]int
	budget := JSONDocScanBudget(len(s))
	for offset := 0; offset < len(s); {
		at := strings.IndexAny(s[offset:], "[{")
		if at < 0 {
			break
		}
		start := offset + at
		if budget <= 0 {
			spans = append(spans, [2]int{start, len(s)})
			break
		}
		end, steps, ok, limitHit := ScanBalancedJSONEndBudgetStatus(s, start, budget)
		budget -= steps
		if ok && end > start && json.Valid([]byte(s[start:end])) {
			spans = append(spans, [2]int{start, end})
			offset = end
		} else if limitHit || budget <= 0 {
			spans = append(spans, [2]int{start, len(s)})
			break
		} else {
			offset = start + 1
		}
	}
	return spans
}

func lastNonSpaceByteBefore(s string, pos int) byte {
	for pos > 0 {
		r, size := utf8.DecodeLastRuneInString(s[:pos])
		if !unicode.IsSpace(r) {
			if size == 1 {
				return s[pos-1]
			}
			return 0
		}
		pos -= size
	}
	return 0
}

// Quotation marks alone do not make prose a byte-level contract. These narrow
// guards recognize explicit exact wording, fixed outputs and string syntax;
// ordinary descriptions still undergo the same semantic comparison as prose.
func protectedQuotedLiterals(s string) []string {
	quotes := quotedTexts(s)
	if len(quotes) == 0 {
		return nil
	}
	containers := jsonContainerSpans(s)
	containerIndex := 0
	var result []string
	previousProtected, previousSyntax := false, false
	for i, quote := range quotes {
		left, right := 0, len(s)
		if i > 0 {
			left = quotes[i-1].end
		}
		if i+1 < len(quotes) {
			right = quotes[i+1].start
		}
		prefix, suffix := s[left:quote.start], s[quote.end:right]
		// Evidence is local to this clause and cannot leak across another quote.
		if at := strings.LastIndexAny(prefix, "\n\r。！？!?；;，,."); at >= 0 {
			_, size := utf8.DecodeRuneInString(prefix[at:])
			prefix = prefix[at+size:]
		}
		if at := strings.IndexAny(suffix, "\n\r。！？!?；;，,."); at >= 0 {
			suffix = suffix[:at]
		}
		prevByte := lastNonSpaceByteBefore(s, quote.start)
		between := ""
		sameLine := false
		if i > 0 {
			separator := s[quotes[i-1].end:quote.start]
			between = strings.TrimSpace(separator)
			sameLine = !strings.ContainsAny(separator, "\r\n")
		}
		asciiQuote := quote.raw[0] == '"' || quote.raw[0] == '\''
		for containerIndex < len(containers) && quote.start >= containers[containerIndex][1] {
			containerIndex++
		}
		inJSON := containerIndex < len(containers) && quote.start >= containers[containerIndex][0] && quote.end <= containers[containerIndex][1]
		// A prose heading followed by ':' is not JSON. Actual containers above
		// establish JSON string syntax, including multiline objects and arrays.
		syntax := inJSON || asciiQuote && (prevByte == '=' || prevByte == '[' ||
			previousSyntax && sameLine && between == ",")
		// An explicit waiver such as 无需逐字保留 is not a byte contract. Remove
		// only that local phrase so a separate positive requirement still applies.
		exactPrefix := optionalExactQuoteContext.ReplaceAllString(prefix, "")
		exact := syntax || quote.value == "" || strings.Contains(quote.value, "\\") ||
			exactQuoteContext.MatchString(exactPrefix) || exactQuoteSuffix.MatchString(suffix)
		fixed := fixedQuoteContext.MatchString(prefix) || fieldValueSuffix.MatchString(suffix) ||
			previousProtected && sameLine && (between == "" || quoteListSeparator.MatchString(between))
		if exact {
			result = append(result, quote.raw)
		} else if fixed {
			// Decorative delimiters may change; the returned/defined value may not.
			result = append(result, quote.value)
		}
		previousProtected, previousSyntax = exact || fixed, syntax
	}
	return result
}
