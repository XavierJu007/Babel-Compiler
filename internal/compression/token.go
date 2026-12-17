package compression

import (
	"fmt"
	"unicode/utf8"
)

// TokenCounterFunc counts tokens in text under a caller-chosen tokenizer
// (for example, exact BPE o200k_base/cl100k_base or heuristic estimation).
type TokenCounterFunc func(text string) (int, error)

const (
	heuristicByteOther uint8 = iota
	heuristicByteWord
	heuristicByteSpace
	heuristicByteNonASCII
)

// heuristicByteClass classifies every byte value in a single table lookup
// (0..127 ASCII classes + 128..255 non-ASCII sentinel) with zero bounds checks.
var heuristicByteClass = func() [256]uint8 {
	var tbl [256]uint8
	for c := 'a'; c <= 'z'; c++ {
		tbl[c] = heuristicByteWord
	}
	for c := 'A'; c <= 'Z'; c++ {
		tbl[c] = heuristicByteWord
	}
	for c := '0'; c <= '9'; c++ {
		tbl[c] = heuristicByteWord
	}
	tbl['_'] = heuristicByteWord
	tbl[' '] = heuristicByteSpace
	tbl['\n'] = heuristicByteSpace
	tbl['\t'] = heuristicByteSpace
	for b := 128; b < 256; b++ {
		tbl[b] = heuristicByteNonASCII
	}
	return tbl
}()

func countTokensHeuristicCore(s string, validateUTF8 bool) (int, bool) {
	var total float64
	n := len(s)
	for i := 0; i < n; {
		switch heuristicByteClass[s[i]] {
		case heuristicByteWord:
			start := i
			i++
			for i < n && heuristicByteClass[s[i]] == heuristicByteWord {
				i++
			}
			run := i - start
			total += float64(run) / 3.8
			if run < 3 {
				total += 0.35
			}
		case heuristicByteSpace:
			total += 0.35
			i++
		case heuristicByteOther:
			total += 1.0
			i++
		default:
			r, w := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && w == 1 {
				if validateUTF8 {
					return 0, false
				}
				// Match legacy range-over-string + utf8.RuneLen(utf8.RuneError) == 3 -> 3 * 0.75.
				total += 2.25
				i++
				continue
			}
			if r >= 0x4E00 && r <= 0x9FFF {
				total += 1.45
			} else if r >= 0x2500 && r <= 0x257F {
				total += 2.5
			} else if r >= 0x2190 && r <= 0x22FF {
				total += 2.0
			} else {
				total += float64(w) * 0.75
			}
			i += w
		}
	}
	return int(total + 0.5), true
}

// EstimateTokensHeuristic estimates token count deterministically without
// external tokenizer state, matching Babel's built-in heuristic-v2 formula.
func EstimateTokensHeuristic(s string) int {
	n, _ := countTokensHeuristicCore(s, false)
	return n
}

// CountTokensHeuristic validates UTF-8 and returns EstimateTokensHeuristic(text)
// in a single pass.
func CountTokensHeuristic(text string) (int, error) {
	n, ok := countTokensHeuristicCore(text, true)
	if !ok {
		return 0, fmt.Errorf("cannot count tokens: text is not valid UTF-8")
	}
	return n, nil
}

func resolveTokenCounter(fn TokenCounterFunc) TokenCounterFunc {
	if fn != nil {
		return fn
	}
	return CountTokensHeuristic
}
