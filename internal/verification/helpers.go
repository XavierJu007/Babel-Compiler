package verification

import (
	"unicode"
	"unicode/utf8"
)

const (
	MaxInlineJSONSpanBytes = 64 * 1024
	MaxJSONScanDepth       = 64
	MinJSONDocScanBudget   = 256 * 1024
)

func isEnglishOnlySource(text string) bool {
	hasASCIIAlpha := false
	for i := 0; i < len(text); {
		b := text[i]
		if b < utf8.RuneSelf {
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
				hasASCIIAlpha = true
			}
			i++
			continue
		}
		r, width := utf8.DecodeRuneInString(text[i:])
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return false
		}
		i += width
	}
	return hasASCIIAlpha
}

// ContainsASCIIFold reports whether s contains lowerNeedle (which must already be lowercase ASCII).
func ContainsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerNeedle[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b |= 0x20
		}
		if b != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c |= 0x20
			}
			if c != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// JSONDocScanBudget bounds linear JSON scanning work on untrusted documents.
func JSONDocScanBudget(textLen int) int {
	budget := textLen * 2
	if budget < MinJSONDocScanBudget {
		return MinJSONDocScanBudget
	}
	return budget
}

// ScanBalancedJSONEndBudgetStatus scans a balanced JSON object/array starting at start within maxSteps.
func ScanBalancedJSONEndBudgetStatus(text string, start, maxSteps int) (int, int, bool, bool) {
	end, steps, ok, limitHit, _ := ScanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
	return end, steps, ok, limitHit
}

// ScanBalancedJSONEndBudgetStatusEx scans balanced JSON brackets while enforcing depth and step caps.
func ScanBalancedJSONEndBudgetStatusEx(text string, start, maxSteps int) (int, int, bool, bool, bool) {
	if start >= len(text) || (text[start] != '{' && text[start] != '[') {
		return 0, 0, false, false, false
	}
	if maxSteps <= 0 {
		return 0, 0, false, true, false
	}
	limit := len(text)
	truncatedByCap := false
	if start+MaxInlineJSONSpanBytes < limit {
		limit = start + MaxInlineJSONSpanBytes
		truncatedByCap = true
	}
	if start+maxSteps < limit {
		limit = start + maxSteps
		truncatedByCap = true
	}
	var stackBuf [MaxJSONScanDepth]byte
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
			if len(stack) >= MaxJSONScanDepth {
				return 0, steps, false, true, onlyOpenPrefix
			}
			stack = append(stack, '}')
		case '[':
			if len(stack) >= MaxJSONScanDepth {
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
