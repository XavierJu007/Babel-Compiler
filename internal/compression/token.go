package compression

import (
	"fmt"
	"unicode/utf8"
)

// TokenCounterFunc counts tokens in text under a caller-chosen tokenizer
// (for example, exact BPE o200k_base/cl100k_base or heuristic estimation).
type TokenCounterFunc func(text string) (int, error)

// EstimateTokensHeuristic estimates token count deterministically without
// external tokenizer state, matching Babel's built-in heuristic-v2 formula.
func EstimateTokensHeuristic(s string) int {
	var total float64
	asciiWordRun := 0

	flushWord := func() {
		if asciiWordRun > 0 {
			total += float64(asciiWordRun) / 3.8
			if asciiWordRun < 3 {
				total += 0.35
			}
			asciiWordRun = 0
		}
	}

	for _, r := range s {
		bLen := utf8.RuneLen(r)
		if bLen == 1 {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
				asciiWordRun++
			} else {
				flushWord()
				if r == ' ' || r == '\n' || r == '\t' {
					total += 0.35
				} else {
					total += 1.0
				}
			}
		} else {
			flushWord()
			if r >= 0x4E00 && r <= 0x9FFF {
				total += 1.45
			} else if r >= 0x2500 && r <= 0x257F {
				total += 2.5
			} else if r >= 0x2190 && r <= 0x22FF {
				total += 2.0
			} else {
				total += float64(bLen) * 0.75
			}
		}
	}
	flushWord()
	return int(total + 0.5)
}

// CountTokensHeuristic validates UTF-8 and returns EstimateTokensHeuristic(text).
func CountTokensHeuristic(text string) (int, error) {
	if !utf8.ValidString(text) {
		return 0, fmt.Errorf("cannot count tokens: text is not valid UTF-8")
	}
	return EstimateTokensHeuristic(text), nil
}

func resolveTokenCounter(fn TokenCounterFunc) TokenCounterFunc {
	if fn != nil {
		return fn
	}
	return CountTokensHeuristic
}
