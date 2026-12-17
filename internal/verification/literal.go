package verification

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Code and recognizable technical tokens are hard guards. Ordinary quoted
// descriptions, unmarked commands and ambiguous paths still need model review.
// technicalTokenRegex, technicalHeaderRegex, and technicalCLIFlagRegex are kept
// for analyze.go literal composition accounting; technicalTokens uses single-pass
// ASCII scanners with identical semantics.
var technicalTokenRegex = regexp.MustCompile("(?:[A-Za-z][A-Za-z0-9+.-]*://|[A-Za-z]:[\\\\/]|\\.\\.?/|~/|/)[A-Za-z0-9._~!$&*+,;=:@%/?#\\\\-]+|[A-Za-z0-9_.-]+(?:[\\\\/][A-Za-z0-9_.-]+)*[\\\\/][A-Za-z0-9_.-]+\\.[A-Za-z0-9_-]+|[A-Za-z]+\\d+(?:\\.\\d+)+|[A-Za-z_][A-Za-z0-9_]*")
var technicalHeaderRegex = regexp.MustCompile(`\bX-[A-Z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)+\b|\bX-[A-Z][A-Za-z0-9]{2,}\b`)
var technicalCLIFlagRegex = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(--[A-Za-z][A-Za-z0-9_-]+)`)

var techURLBodyChar = [256]bool{
	'.': true, '_': true, '~': true, '!': true, '$': true, '&': true, '*': true,
	'+': true, ',': true, ';': true, '=': true, ':': true, '@': true, '%': true,
	'/': true, '?': true, '#': true, '\\': true, '-': true,
	'0': true, '1': true, '2': true, '3': true, '4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true, 'I': true, 'J': true,
	'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true, 'Q': true, 'R': true, 'S': true, 'T': true,
	'U': true, 'V': true, 'W': true, 'X': true, 'Y': true, 'Z': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true, 'i': true, 'j': true,
	'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true, 'q': true, 'r': true, 's': true, 't': true,
	'u': true, 'v': true, 'w': true, 'x': true, 'y': true, 'z': true,
}

var techPathSegChar = [256]bool{
	'.': true, '_': true, '-': true,
	'0': true, '1': true, '2': true, '3': true, '4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true, 'I': true, 'J': true,
	'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true, 'Q': true, 'R': true, 'S': true, 'T': true,
	'U': true, 'V': true, 'W': true, 'X': true, 'Y': true, 'Z': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true, 'i': true, 'j': true,
	'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true, 'q': true, 'r': true, 's': true, 't': true,
	'u': true, 'v': true, 'w': true, 'x': true, 'y': true, 'z': true,
}

var techSchemeContChar = [256]bool{
	'+': true, '.': true, '-': true,
	'0': true, '1': true, '2': true, '3': true, '4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true, 'I': true, 'J': true,
	'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true, 'Q': true, 'R': true, 'S': true, 'T': true,
	'U': true, 'V': true, 'W': true, 'X': true, 'Y': true, 'Z': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true, 'i': true, 'j': true,
	'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true, 'q': true, 'r': true, 's': true, 't': true,
	'u': true, 'v': true, 'w': true, 'x': true, 'y': true, 'z': true,
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// scanTechnicalHeaders scans s for HTTP-style X-* headers matching technicalHeaderRegex
// and its boundary guards without regexp backtracking.
func scanTechnicalHeaders(s string, add func(string)) {
	n := len(s)
	for pos := 0; pos+5 <= n; {
		rel := strings.Index(s[pos:], "X-")
		if rel < 0 {
			return
		}
		start := pos + rel
		if start+5 > n {
			return
		}
		if start > 0 && (isASCIIIdentifier(s[start-1]) || s[start-1] == '-') {
			pos = start + 2
			continue
		}
		c := s[start+2]
		if c < 'A' || c > 'Z' {
			pos = start + 2
			continue
		}
		p := start + 3
		for p < n && isASCIIAlnum(s[p]) {
			p++
		}
		firstSegLen := p - (start + 2)
		segs := 0
		for p+1 < n && s[p] == '-' && isASCIIAlnum(s[p+1]) {
			p += 2
			for p < n && isASCIIAlnum(s[p]) {
				p++
			}
			segs++
		}
		if (segs > 0 || firstSegLen >= 3) && (p == n || (!isASCIIIdentifier(s[p]) && s[p] != '-')) {
			add(s[start:p])
		}
		pos = p
	}
}

// scanTechnicalCLIFlags scans s for --flag CLI tokens matching technicalCLIFlagRegex
// and its boundary guards without regexp backtracking.
func scanTechnicalCLIFlags(s string, add func(string)) {
	n := len(s)
	for pos := 0; pos+4 <= n; {
		rel := strings.Index(s[pos:], "--")
		if rel < 0 {
			return
		}
		start := pos + rel
		if start+4 > n {
			return
		}
		if start > 0 && (isASCIIIdentifier(s[start-1]) || s[start-1] == '-') {
			pos = start + 2
			continue
		}
		if !isASCIIAlpha(s[start+2]) {
			pos = start + 2
			continue
		}
		end := start + 3
		if !isASCIIIdentifier(s[end]) && s[end] != '-' {
			pos = end
			continue
		}
		end++
		for end < n && (isASCIIIdentifier(s[end]) || s[end] == '-') {
			end++
		}
		add(s[start:end])
		pos = end
	}
}

type codeLiteral struct {
	start, end int
	body       string
}

func codeLiterals(s string) []codeLiteral {
	hasBT := strings.IndexByte(s, '`') >= 0
	hasTilde := strings.Contains(s, "~~~")
	if !hasBT && !hasTilde {
		return nil
	}
	var markBuf [64][2]int
	marks := markBuf[:0]
	for p := 0; p < len(s); {
		btRel := -1
		if hasBT {
			btRel = strings.IndexByte(s[p:], '`')
			if btRel < 0 {
				hasBT = false
			}
		}
		tildeRel := -1
		if hasTilde {
			tildeRel = strings.Index(s[p:], "~~~")
			if tildeRel < 0 {
				hasTilde = false
			}
		}
		if btRel >= 0 && (tildeRel < 0 || btRel < tildeRel) {
			start := p + btRel
			end := start + 1
			for end < len(s) && s[end] == '`' {
				end++
			}
			marks = append(marks, [2]int{start, end})
			p = end
		} else if tildeRel >= 0 {
			start := p + tildeRel
			end := start + 3
			for end < len(s) && s[end] == '~' {
				end++
			}
			marks = append(marks, [2]int{start, end})
			p = end
		} else {
			break
		}
	}
	var result []codeLiteral
	for i := 0; i < len(marks); i++ {
		start, end := marks[i][0], marks[i][1]
		marker := s[start:end]
		backslashes := 0
		for at := start - 1; at >= 0 && s[at] == '\\'; at-- {
			backslashes++
		}
		if marker[0] == '`' && backslashes%2 != 0 {
			continue // Markdown escaping applies to openers, not code contents.
		}
		lineStart := strings.LastIndexByte(s[:start], '\n') + 1
		indent := s[lineStart:start]
		isFence := len(marker) >= 3 && len(indent) <= 3 && strings.Trim(indent, " ") == ""
		newline := strings.IndexByte(s[end:], '\n')
		lineEnd := len(s)
		if newline >= 0 {
			lineEnd = end + newline
		}
		if marker[0] == '`' && strings.Contains(s[end:lineEnd], "`") {
			isFence = false // A same-line closing run denotes inline code.
		}
		if marker[0] == '~' && !isFence {
			continue
		}
		bodyStart := end
		if isFence {
			if newline < 0 {
				continue
			}
			bodyStart = end + newline + 1
		}
		for j := i + 1; j < len(marks); j++ {
			closeStart, closeEnd := marks[j][0], marks[j][1]
			closing := s[closeStart:closeEnd]
			if closeStart < bodyStart || closing[0] != marker[0] {
				continue
			}
			bodyEnd := closeStart
			if isFence {
				closeLine := strings.LastIndexByte(s[:closeStart], '\n') + 1
				prefix := s[closeLine:closeStart]
				lineEnd := strings.IndexByte(s[closeEnd:], '\n')
				if lineEnd < 0 {
					lineEnd = len(s) - closeEnd
				}
				if len(closing) < len(marker) || len(prefix) > 3 || strings.Trim(prefix, " ") != "" || strings.TrimSpace(s[closeEnd:closeEnd+lineEnd]) != "" {
					continue
				}
				bodyEnd = closeLine
				// The newline before the closing fence belongs to its framing.
				if bodyEnd > bodyStart && s[bodyEnd-1] == '\n' {
					bodyEnd--
					if bodyEnd > bodyStart && s[bodyEnd-1] == '\r' {
						bodyEnd--
					}
				}
			} else if closing != marker {
				continue
			}
			result = append(result, codeLiteral{start, closeEnd, s[bodyStart:bodyEnd]})
			i = j
			break
		}
	}
	return result
}

func scanTechRelPath(s string, i int) (end int, chainEnd int) {
	n := len(s)
	p := i
	for p < n && techPathSegChar[s[p]] {
		p++
	}
	lastValidEnd := -1
	for p < n && (s[p] == '/' || s[p] == '\\') && p+1 < n && techPathSegChar[s[p+1]] {
		segStart := p + 1
		segEnd := segStart + 1
		for segEnd < n && techPathSegChar[s[segEnd]] {
			segEnd++
		}
		t := segEnd
		for t > segStart && s[t-1] == '.' {
			t--
		}
		for k := t - 1; k > segStart; k-- {
			if s[k] == '.' {
				lastValidEnd = t
				break
			}
		}
		p = segEnd
	}
	return lastValidEnd, p
}

func technicalTokens(s string) map[string]bool {
	var tokens map[string]bool
	addToken := func(tok string) {
		if tok == "" {
			return
		}
		if tokens == nil {
			tokens = make(map[string]bool)
		}
		tokens[tok] = true
	}

	n := len(s)
	noSchemeBefore := 0
	noPathBefore := 0
	for i := 0; i < n; {
		b := s[i]
		if !techPathSegChar[b] && b != '/' && b != '~' {
			i++
			continue
		}

		matched := false
		isPath := false
		isVersion := false
		end := i
		hasCamel := false
		hasInnerUnder := false

		switch {
		case b == '/':
			if i+1 < n && techURLBodyChar[s[i+1]] {
				end = i + 2
				for end < n && techURLBodyChar[s[end]] {
					end++
				}
				matched = true
				isPath = true
			}
		case b == '~':
			if i+2 < n && s[i+1] == '/' && techURLBodyChar[s[i+2]] {
				end = i + 3
				for end < n && techURLBodyChar[s[end]] {
					end++
				}
				matched = true
				isPath = true
			}
		case b == '.':
			if i+3 < n && s[i+1] == '.' && s[i+2] == '/' && techURLBodyChar[s[i+3]] {
				end = i + 4
				for end < n && techURLBodyChar[s[end]] {
					end++
				}
				matched = true
				isPath = true
			} else if i+2 < n && s[i+1] == '/' && techURLBodyChar[s[i+2]] {
				end = i + 3
				for end < n && techURLBodyChar[s[end]] {
					end++
				}
				matched = true
				isPath = true
			} else if i >= noPathBefore {
				relEnd, chainEnd := scanTechRelPath(s, i)
				if relEnd > i {
					end = relEnd
					matched = true
					isPath = true
				} else {
					noPathBefore = chainEnd
				}
			}
		case isASCIIDigit(b), b == '-':
			if i >= noPathBefore {
				relEnd, chainEnd := scanTechRelPath(s, i)
				if relEnd > i {
					end = relEnd
					matched = true
					isPath = true
				} else {
					noPathBefore = chainEnd
				}
			}
		case b == '_':
			if i >= noPathBefore {
				relEnd, chainEnd := scanTechRelPath(s, i)
				if relEnd > i {
					end = relEnd
					matched = true
					isPath = true
				} else {
					noPathBefore = chainEnd
				}
			}
			if !matched {
				end = i + 1
				seenNonUnder := false
				seenUnderAfterNon := false
				for end < n && isASCIIIdentifier(s[end]) {
					c := s[end]
					if c == '_' {
						if seenNonUnder {
							seenUnderAfterNon = true
						}
					} else {
						seenNonUnder = true
						if seenUnderAfterNon {
							hasInnerUnder = true
						}
						prev := s[end-1]
						if prev >= 'a' && prev <= 'z' && c >= 'A' && c <= 'Z' {
							hasCamel = true
						}
					}
					end++
				}
				matched = true
			}
		default: // isASCIIAlpha(b)
			if i >= noSchemeBefore {
				p := i + 1
				for p < n && techSchemeContChar[s[p]] {
					p++
				}
				if p+3 < n && s[p] == ':' && s[p+1] == '/' && s[p+2] == '/' && techURLBodyChar[s[p+3]] {
					end = p + 4
					for end < n && techURLBodyChar[s[end]] {
						end++
					}
					matched = true
					isPath = true
				} else {
					noSchemeBefore = p + 1
				}
			}
			if !matched && i+3 < n && s[i+1] == ':' && (s[i+2] == '/' || s[i+2] == '\\') && techURLBodyChar[s[i+3]] {
				end = i + 4
				for end < n && techURLBodyChar[s[end]] {
					end++
				}
				matched = true
				isPath = true
			}
			if !matched && i >= noPathBefore {
				relEnd, chainEnd := scanTechRelPath(s, i)
				if relEnd > i {
					end = relEnd
					matched = true
					isPath = true
				} else {
					noPathBefore = chainEnd
				}
			}
			if !matched {
				p := i + 1
				for p < n && isASCIIAlpha(s[p]) {
					p++
				}
				if p < n && isASCIIDigit(s[p]) {
					for p < n && isASCIIDigit(s[p]) {
						p++
					}
					groups := 0
					for p+1 < n && s[p] == '.' && isASCIIDigit(s[p+1]) {
						p += 2
						for p < n && isASCIIDigit(s[p]) {
							p++
						}
						groups++
					}
					if groups > 0 {
						end = p
						matched = true
						isVersion = true
					}
				}
			}
			if !matched {
				end = i + 1
				seenNonUnder := true
				seenUnderAfterNon := false
				for end < n && isASCIIIdentifier(s[end]) {
					c := s[end]
					if c == '_' {
						if seenNonUnder {
							seenUnderAfterNon = true
						}
					} else {
						if seenUnderAfterNon {
							hasInnerUnder = true
						}
						prev := s[end-1]
						if prev >= 'a' && prev <= 'z' && c >= 'A' && c <= 'Z' {
							hasCamel = true
						}
					}
					end++
				}
				matched = true
			}
		}

		if !matched {
			i++
			continue
		}
		if i > 0 && isASCIIIdentifier(s[i-1]) {
			i = end // Do not turn the slash in natural "and/or" into a path.
			continue
		}
		if isPath {
			token := s[i:end]
			// Bare prose may place punctuation immediately after a path. Quoted
			// strings and code separately preserve any literal trailing punctuation.
			token = strings.TrimRight(token, ".,;")
			if strings.HasSuffix(token, ":") {
				trail := n == end
				if !trail {
					r, _ := utf8.DecodeRuneInString(s[end:])
					trail = unicode.IsSpace(r) || r > unicode.MaxASCII || strings.ContainsRune(".,;", r)
				}
				if trail {
					token = strings.TrimRight(strings.TrimSuffix(token, ":"), ".,;")
				}
			}
			if !(strings.HasPrefix(token, "/") && strings.Count(token, "/") == 1 && !strings.Contains(token, ".")) {
				addToken(token)
			}
		} else if isVersion {
			addToken(s[i:end])
		} else if hasCamel || hasInnerUnder {
			if !(end-i == 3 && s[i+1] == 'i' && s[i+2] == 'B' && (s[i] == 'K' || s[i] == 'M' || s[i] == 'G' || s[i] == 'T' || s[i] == 'P')) {
				addToken(s[i:end])
			}
		}
		i = end
	}

	scanTechnicalHeaders(s, addToken)
	scanTechnicalCLIFlags(s, addToken)
	return tokens
}

func containsHyphenToken(s, token string) bool {
	for offset := 0; token != "" && offset <= len(s)-len(token); {
		found := strings.Index(s[offset:], token)
		if found < 0 {
			return false
		}
		start, end := offset+found, offset+found+len(token)
		leftOK := start == 0 || (!isASCIIIdentifier(s[start-1]) && s[start-1] != '-')
		rightOK := end == len(s) || (!isASCIIIdentifier(s[end]) && s[end] != '-')
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func containsLiteral(s, literal string) bool {
	for offset := 0; literal != "" && offset <= len(s)-len(literal); {
		found := strings.Index(s[offset:], literal)
		if found < 0 {
			return false
		}
		start, end := offset+found, offset+found+len(literal)
		dotVersionCont := strings.ContainsRune(literal, '.') && end+1 < len(s) && s[end] == '.' && s[end+1] >= '0' && s[end+1] <= '9'
		if (start == 0 || !isASCIIIdentifier(literal[0]) || !isASCIIIdentifier(s[start-1])) &&
			!dotVersionCont &&
			(end == len(s) || !isASCIIIdentifier(literal[len(literal)-1]) || !isASCIIIdentifier(s[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func containsTechnicalToken(s, token string) bool {
	if token == "" {
		return false
	}
	if !strings.ContainsAny(token, "/\\") {
		if strings.HasPrefix(token, "--") || strings.Contains(token, "-") {
			return containsHyphenToken(s, token)
		}
		return containsLiteral(s, token)
	}
	const leftDelims = " \t\r\n|,;([{\"'`+="
	const rightDelims = " \t\r\n|,;)]}\"'`+"
	const dotFollowDelims = " \t\r\n|,;)]}\"'`"
	for offset := 0; offset <= len(s)-len(token); {
		found := strings.Index(s[offset:], token)
		if found < 0 {
			return false
		}
		start, end := offset+found, offset+found+len(token)
		leftOK := start == 0 || s[start-1] >= 0x80 ||
			strings.ContainsRune(leftDelims, rune(s[start-1])) ||
			(s[start-1] == ':' && !strings.HasPrefix(token, "/") && !strings.HasPrefix(token, "\\"))
		rightOK := end == len(s) || s[end] >= 0x80 ||
			strings.ContainsRune(rightDelims, rune(s[end])) ||
			(s[end] == ':' && (end+1 == len(s) || s[end+1] >= 0x80 || isRE2Space(s[end+1]))) ||
			((s[end] == '!' || s[end] == '?') && (end+1 == len(s) || s[end+1] >= 0x80 || isRE2Space(s[end+1]))) ||
			(s[end] == '.' && (end+1 == len(s) || s[end+1] >= 0x80 || strings.ContainsRune(dotFollowDelims, rune(s[end+1]))))
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// scanStrictTechnicalLiterals extracts unambiguous coding-agent literals not covered by
// technicalTokens/numberOccurrences: hex literals (0x1f / -0x10), compiler diagnostic codes
// (TS2345 / E0308 / SA1019), and semver pre-release tags (v2.1.3-rc.1 / 1.2.3-alpha).
func scanStrictTechnicalLiterals(s string, add func(tok string, hyphenBound bool)) {
	n := len(s)
	for i := 0; i < n; {
		b := s[i]
		// 1. Hex literals: 0x[0-9a-fA-F]+ (with optional unary '-' when not a range separator).
		if b == '0' && i+2 < n && (s[i+1] == 'x' || s[i+1] == 'X') && isASCIIHexDigit(s[i+2]) {
			if i == 0 || !isASCIIIdentifier(s[i-1]) {
				end := i + 3
				for end < n && isASCIIHexDigit(s[end]) {
					end++
				}
				if end == n || !isASCIIIdentifier(s[end]) {
					if i > 0 && s[i-1] == '-' && (i == 1 || !isASCIIIdentifier(s[i-2])) {
						add(s[i-1:end], true)
					} else {
						add(s[i:end], false)
					}
					i = end
					continue
				}
			}
		}

		// 2. Strict compiler diagnostic codes: TS\d{4,5}, E\d{4}, SA\d{4}.
		if (b == 'T' || b == 'E' || b == 'S') && (i == 0 || !isASCIIIdentifier(s[i-1])) {
			pfxLen := 0
			minDig, maxDig := 4, 4
			if b == 'T' && i+5 < n && s[i+1] == 'S' && isASCIIDigit(s[i+2]) {
				pfxLen = 2
				maxDig = 5
			} else if b == 'S' && i+5 < n && s[i+1] == 'A' && isASCIIDigit(s[i+2]) {
				pfxLen = 2
			} else if b == 'E' && i+4 < n && isASCIIDigit(s[i+1]) {
				pfxLen = 1
			}
			if pfxLen > 0 {
				end := i + pfxLen
				for end < n && isASCIIDigit(s[end]) {
					end++
				}
				digits := end - (i + pfxLen)
				if digits >= minDig && digits <= maxDig && (end == n || !isASCIIIdentifier(s[end])) {
					add(s[i:end], false)
					i = end
					continue
				}
			}
		}

		// 3. Semver pre-release tags: v?\d+\.\d+\.\d+-[A-Za-z0-9][A-Za-z0-9.-]*
		if ((b == 'v' || b == 'V') || isASCIIDigit(b)) && (i == 0 || !isASCIIIdentifier(s[i-1])) {
			p := i
			if b == 'v' || b == 'V' {
				p++
			}
			if p < n && isASCIIDigit(s[p]) {
				for p < n && isASCIIDigit(s[p]) {
					p++
				}
				if p+1 < n && s[p] == '.' && isASCIIDigit(s[p+1]) {
					p++
					for p < n && isASCIIDigit(s[p]) {
						p++
					}
					if p+1 < n && s[p] == '.' && isASCIIDigit(s[p+1]) {
						p++
						for p < n && isASCIIDigit(s[p]) {
							p++
						}
						if p+1 < n && s[p] == '-' && isASCIIAlnum(s[p+1]) {
							end := p + 2
							for end < n && (isASCIIAlnum(s[end]) || s[end] == '.' || s[end] == '-') {
								end++
							}
							for end > p+1 && (s[end-1] == '.' || s[end-1] == '-') {
								end--
							}
							if end > p+1 && (end == n || (!isASCIIIdentifier(s[end]) && s[end] != '-')) {
								add(s[i:end], true)
								i = end
								continue
							}
						}
					}
				}
			}
		}

		i++
	}
}

func checkLiteralInvariants(orig, comp string) []string {
	var failures []string
	var missing map[string]bool
	reportMissing := func(literal string) {
		if missing == nil {
			missing = make(map[string]bool)
		} else if missing[literal] {
			return
		}
		missing[literal] = true
		display := []rune(literal)
		if len(display) > 120 {
			display = append(display[:120], '…')
		}
		failures = append(failures, fmt.Sprintf("未保留技术字面量: %q", string(display)))
	}
	for _, literal := range protectedQuotedLiterals(orig) {
		if !containsLiteral(comp, literal) {
			reportMissing(literal)
		}
	}
	if origCodes := codeLiterals(orig); len(origCodes) > 0 {
		var candidateCode map[string]bool
		plainCandidate := comp
		if compCodes := codeLiterals(comp); len(compCodes) > 0 {
			candidateCode = make(map[string]bool, len(compCodes))
			outsideCode := []byte(comp)
			for _, code := range compCodes {
				candidateCode[code.body] = true
				for i := code.start; i < code.end; i++ {
					outsideCode[i] = ' '
				}
			}
			plainCandidate = string(outsideCode)
		}
		for _, code := range origCodes {
			if strings.TrimSpace(code.body) != "" && !candidateCode[code.body] && !containsLiteral(plainCandidate, code.body) {
				reportMissing(code.body)
			}
		}
	}
	if origTokens := technicalTokens(orig); len(origTokens) > 0 {
		candidateTokens := technicalTokens(comp)
		originalTokens := make([]string, 0, len(origTokens))
		for token := range origTokens {
			originalTokens = append(originalTokens, token)
		}
		sort.Strings(originalTokens)
		for _, token := range originalTokens {
			if !candidateTokens[token] && !containsTechnicalToken(comp, token) {
				reportMissing(token)
			}
		}
	}
	scanStrictTechnicalLiterals(orig, func(tok string, hyphenBound bool) {
		if hyphenBound {
			if !containsHyphenToken(comp, tok) {
				reportMissing(tok)
			}
			return
		}
		if !containsLiteral(comp, tok) {
			reportMissing(tok)
		}
	})
	return failures
}

func checkDeterministicInvariants(orig, comp string, requiredKeywords []string) []string {
	failures := checkLiteralInvariants(orig, comp)
	var origMask, compMask []bool
	candidateNumbers := numberOccurrencesWithMask(comp, &compMask)
	candByValue := make(map[string][]numberOccurrence, len(candidateNumbers))
	candBySubject := make(map[string][]numberOccurrence, len(candidateNumbers))
	for _, cand := range candidateNumbers {
		candByValue[cand.Value] = append(candByValue[cand.Value], cand)
		if cand.Subject != "" {
			candBySubject[cand.Subject] = append(candBySubject[cand.Subject], cand)
		}
	}
	seenNumbers := make(map[numberOccurrence]bool)
	for _, number := range numberOccurrencesWithMask(orig, &origMask) {
		if seenNumbers[number] {
			continue
		}
		seenNumbers[number] = true
		cands := candByValue[number.Value]
		if len(cands) == 0 {
			failures = append(failures, fmt.Sprintf("未保留数值字面量: %s", number.Value))
			continue
		}
		compatible := false
		subjectConflictSeen := false
		for _, candidate := range cands {
			// An unrecognized unit scope, subject, or comparison is unknown, not a proven
			// omission. Only reject conflicts between two locally known values;
			// full relation/scope preservation still requires model comparison.
			unitConflict := number.Unit != "" && candidate.Unit != "" && number.Unit != candidate.Unit
			operatorConflict := number.Operator != "" && candidate.Operator != "" && number.Operator != candidate.Operator
			// Cross-subject value/operator swap (e.g. 退款额<=500元；运费<=200元 -> 退款额<=200元；运费<=500元):
			// only treat as a proven conflict when both subjects are explicitly bound, disjoint
			// (not a shortened paraphrase like 金额 vs 报销金额), and the original subject still
			// appears explicitly in the candidate bound to another value/operator.
			subjectConflict := number.Subject != "" &&
				candidate.Subject != "" &&
				number.Subject != candidate.Subject &&
				!strings.Contains(number.Subject, candidate.Subject) &&
				!strings.Contains(candidate.Subject, number.Subject) &&
				len(candBySubject[number.Subject]) > 0
			if subjectConflict {
				subjectConflictSeen = true
			}
			if !unitConflict && !operatorConflict && !subjectConflict {
				compatible = true
				break
			}
		}
		if !compatible {
			if subjectConflictSeen {
				failures = append(failures, fmt.Sprintf("同对象数值的已知比较符/单位或绑定值冲突: %s %s%s%s", number.Subject, number.Operator, number.Value, number.Unit))
			} else {
				failures = append(failures, fmt.Sprintf("同值数值的已知比较符/单位冲突: %s%s%s", number.Operator, number.Value, number.Unit))
			}
		}
	}

	candidateClauses := constraintClausesInvariant(comp)
	type modalClauseKey struct {
		body  string
		scope string
	}
	candKinds := make(map[modalClauseKey]map[string]bool, len(candidateClauses))
	for _, candidate := range candidateClauses {
		if candidate.Kind == "ambiguous" || !candidate.ScopeKnown {
			continue
		}
		key := modalClauseKey{body: candidate.Body, scope: candidate.Scope}
		kinds := candKinds[key]
		if kinds == nil {
			kinds = make(map[string]bool, 2)
			candKinds[key] = kinds
		}
		kinds[candidate.Kind] = true
	}
	for _, original := range constraintClausesInvariant(orig) {
		if original.Kind == "ambiguous" || !original.ScopeKnown {
			continue
		}
		kinds := candKinds[modalClauseKey{body: original.Body, scope: original.Scope}]
		if len(kinds) > 0 && !kinds[original.Kind] {
			failures = append(failures, fmt.Sprintf("同一动作的模态发生冲突: %s%s", original.Marker, original.Body))
		}
	}

	compLower := strings.ToLower(comp)
	for _, keyword := range requiredKeywords {
		kw := strings.TrimSpace(keyword)
		if kw != "" && !strings.Contains(compLower, strings.ToLower(kw)) {
			failures = append(failures, fmt.Sprintf("缺失协议保留词: %s", kw))
		}
	}
	for _, sym := range []string{"π@", "α@", "β@"} {
		if !strings.Contains(orig, sym) && strings.Contains(comp, sym) {
			failures = append(failures, fmt.Sprintf("新增可疑私有代号: %s", sym))
		}
	}
	if header := hasNewlyAddedLegendHeaderWithMasks(orig, comp, &origMask, &compMask); header != "" {
		failures = append(failures, fmt.Sprintf("违背无图例自解释原则，新增图例/码表段落: %s", header))
	}
	return failures
}

func hasASCIIFoldAt(s string, pos int, lowerNeedle string) bool {
	if pos+len(lowerNeedle) > len(s) {
		return false
	}
	for i := 0; i < len(lowerNeedle); i++ {
		c := s[pos+i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerNeedle[i] {
			return false
		}
	}
	return true
}

func containsAnyLegendKeyword(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] | 0x20 {
		case 'l':
			if hasASCIIFoldAt(s, i, "legend") {
				return true
			}
		case 'g':
			if hasASCIIFoldAt(s, i, "glossary") {
				return true
			}
		case 'c':
			if hasASCIIFoldAt(s, i, "codebook") {
				return true
			}
		}
	}
	return strings.Contains(s, "图例") ||
		strings.Contains(s, "码表") ||
		strings.Contains(s, "符号说明") ||
		strings.Contains(s, "缩写对照")
}

var legendHeaderLabels = []string{
	"图例:",
	"图例：",
	"符号说明:",
	"符号说明：",
	"缩写对照:",
	"缩写对照：",
	"legend:",
	"glossary:",
	"codebook:",
}

func extractLegendHeaderLabel(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	for len(trimmed) > 0 && trimmed[0] == '#' {
		trimmed = strings.TrimSpace(trimmed[1:])
	}
	trimmed = strings.TrimLeft(trimmed, "*_`")
	trimmed = strings.TrimSpace(trimmed)
	lower := strings.ToLower(trimmed)
	for _, label := range legendHeaderLabels {
		if strings.HasPrefix(lower, label) {
			return label
		}
		// Allow optional bold marker immediately before colon, e.g. "**Legend**:".
		plain := strings.TrimSuffix(strings.TrimSuffix(label, ":"), "：")
		for _, sep := range []string{"**:", "**：", "__:", "__："} {
			if strings.HasPrefix(lower, plain+sep) {
				return label
			}
		}
	}
	return ""
}

func unmaskedLegendHeaders(text string) map[string]bool {
	if !containsAnyLegendKeyword(text) {
		return nil
	}
	headers := make(map[string]bool)
	mask := outlineLiteralMask(text)
	offset := 0
	for offset <= len(text) {
		nl := strings.IndexByte(text[offset:], '\n')
		end := len(text)
		if nl >= 0 {
			end = offset + nl
		}
		raw := text[offset:end]
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offset + len(raw) - len(line)
		if line != "" && (start >= len(mask) || !mask[start]) {
			if label := extractLegendHeaderLabel(line); label != "" {
				headers[label] = true
			}
		}
		if nl < 0 {
			break
		}
		offset = end + 1
	}
	return headers
}

var standaloneLegendHeadingNames = map[string]string{
	"图例":   "图例",
	"码表":   "码表",
	"符号说明": "符号说明",
	"缩写对照": "缩写对照",
	"legend":   "legend",
	"glossary": "glossary",
	"codebook": "codebook",
}

var codebookEntryRE = regexp.MustCompile(`^[ \t]*(?:[-*•][ \t]+)?([A-Za-z][A-Za-z0-9_]{0,4})[ \t]*(?:=|:=|:|：|→|⇒)[ \t]*\S+`)

func extractStandaloneLegendHeading(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimLeft(trimmed, "#")
	trimmed = strings.TrimRight(trimmed, "#")
	trimmed = strings.TrimSpace(trimmed)
	for _, wrap := range []string{"**", "__", "`"} {
		if len(trimmed) >= 2*len(wrap) && strings.HasPrefix(trimmed, wrap) && strings.HasSuffix(trimmed, wrap) {
			trimmed = strings.TrimSpace(trimmed[len(wrap) : len(trimmed)-len(wrap)])
		}
	}
	trimmed = strings.TrimRight(trimmed, ":：")
	if canon, ok := standaloneLegendHeadingNames[strings.ToLower(strings.TrimSpace(trimmed))]; ok {
		return canon
	}
	return ""
}

func unmaskedStandaloneLegendHeadings(text string) map[string]bool {
	if !containsAnyLegendKeyword(text) {
		return nil
	}
	headings := make(map[string]bool)
	mask := outlineLiteralMask(text)
	offset := 0
	for offset <= len(text) {
		nl := strings.IndexByte(text[offset:], '\n')
		end := len(text)
		if nl >= 0 {
			end = offset + nl
		}
		raw := text[offset:end]
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offset + len(raw) - len(line)
		if line != "" && (start >= len(mask) || !mask[start]) {
			if heading := extractStandaloneLegendHeading(line); heading != "" {
				headings[heading] = true
			}
		}
		if nl < 0 {
			break
		}
		offset = end + 1
	}
	return headings
}

func collectUnmaskedLegendSets(text string, maskPtr *[]bool) (headers map[string]bool, standalone map[string]bool) {
	if !containsAnyLegendKeyword(text) {
		return nil, nil
	}
	var mask []bool
	if maskPtr != nil {
		if *maskPtr == nil {
			*maskPtr = outlineLiteralMask(text)
		}
		mask = *maskPtr
	} else {
		mask = outlineLiteralMask(text)
	}
	headers = make(map[string]bool)
	standalone = make(map[string]bool)
	offset := 0
	for offset <= len(text) {
		nl := strings.IndexByte(text[offset:], '\n')
		end := len(text)
		if nl >= 0 {
			end = offset + nl
		}
		raw := text[offset:end]
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offset + len(raw) - len(line)
		if line != "" && (start >= len(mask) || !mask[start]) {
			if label := extractLegendHeaderLabel(line); label != "" {
				headers[label] = true
			}
			if heading := extractStandaloneLegendHeading(line); heading != "" {
				standalone[heading] = true
			}
		}
		if nl < 0 {
			break
		}
		offset = end + 1
	}
	return headers, standalone
}

func hasNewlyAddedLegendHeader(orig, comp string) string {
	return hasNewlyAddedLegendHeaderWithMasks(orig, comp, nil, nil)
}

func hasNewlyAddedLegendHeaderWithMasks(orig, comp string, origMaskPtr, compMaskPtr *[]bool) string {
	if !containsAnyLegendKeyword(comp) {
		return ""
	}
	origHeaders, origStandalone := collectUnmaskedLegendSets(orig, origMaskPtr)
	var mask []bool
	if compMaskPtr != nil {
		if *compMaskPtr == nil {
			*compMaskPtr = outlineLiteralMask(comp)
		}
		mask = *compMaskPtr
	} else {
		mask = outlineLiteralMask(comp)
	}
	compLines := strings.Split(comp, "\n")
	offsets := make([]int, len(compLines))
	offset := 0
	for i, raw := range compLines {
		offsets[i] = offset
		offset += len(raw) + 1
	}
	for i, raw := range compLines {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offsets[i] + len(raw) - len(line)
		if line == "" || (start < len(mask) && mask[start]) {
			continue
		}
		if label := extractLegendHeaderLabel(line); label != "" && !origHeaders[label] {
			return strings.TrimRight(label, ":：")
		}
		if heading := extractStandaloneLegendHeading(line); heading != "" &&
			!origHeaders[heading+":"] && !origHeaders[heading+"："] &&
			!origStandalone[heading] {
			// Require a newly introduced short code mapping within the next 3 non-blank lines
			// so ordinary domain titles without newly coined codes are never falsely rejected.
			checked := 0
			for j := i + 1; j < len(compLines) && checked < 3; j++ {
				nextLine := strings.TrimSpace(compLines[j])
				if nextLine == "" {
					continue
				}
				checked++
				if m := codebookEntryRE.FindStringSubmatch(nextLine); len(m) > 1 {
					code := m[1]
					if !containsTechnicalToken(orig, code) {
						return heading
					}
				}
			}
		}
	}
	return ""
}
