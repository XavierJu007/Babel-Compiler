package compression

import "strings"

// TextFeatureMask summarizes structural and lexical traits discovered in a single
// linear byte scan over an input text block so deterministic compressors can
// skip inapplicable passes and exit immediately on clean no-op inputs.
type TextFeatureMask uint32

const (
	FeatNonASCII TextFeatureMask = 1 << iota
	FeatCR
	FeatTab
	FeatMultiSpace       // 2+ consecutive ' ' bytes ("  ")
	FeatTrailingSpace    // ' ' right before '\n' or end of string, or leading ' ' on blank-only text
	FeatLeadingNewline   // text begins with '\n'
	FeatTrailingNewline  // text ends with '\n'
	FeatTripleNewline    // "\n\n\n" (more than one consecutive blank line)
	FeatJSONBrace        // '{' or '['
	FeatPipe             // '|' (possible Markdown table or banner)
	FeatATXClosingHash   // '#' at the end of any line (possible "## Heading ##")
	FeatHRRule           // >= 3 '-', '*', or '_' on a single line (or YAML '---')
	FeatXMLWrapper       // '<' and '>' on a single line (possible wrapper tag + blank suppression)
	FeatASCIIBoilerplate // candidate English boilerplate phrase
	FeatANSI             // '\x1b' escape sequence
	FeatBannerPunct      // 3+ repeated '-', '=', '_', '.', '|', or '~'
)

// TextFeatures holds bitmask flags and lightweight line/byte counters extracted
// in one pass.
type TextFeatures struct {
	Mask      TextFeatureMask
	LineCount int
}

// CanTriggerDeterministicLocal reports whether any rule in
// localCompressDeterministicWithPrecomputed can possibly mutate the text.
// Callers may short-circuit immediately when this returns false.
func (f TextFeatures) CanTriggerDeterministicLocal() bool {
	return f.Mask&(FeatNonASCII|
		FeatCR|
		FeatTab|
		FeatMultiSpace|
		FeatTrailingSpace|
		FeatLeadingNewline|
		FeatTrailingNewline|
		FeatTripleNewline|
		FeatJSONBrace|
		FeatPipe|
		FeatATXClosingHash|
		FeatHRRule|
		FeatXMLWrapper|
		FeatASCIIBoilerplate) != 0
}

func hasASCIIBoilerplateInText(s string) bool {
	if len(s) < 7 {
		return false
	}
	// Check line-start rules (case-insensitive) at line starts after optional leading
	// spaces and list prefixes, plus mid-line rules (" in order to ", etc.).
	pos := 0
	for pos < len(s) {
		relNL := strings.IndexByte(s[pos:], '\n')
		end := len(s)
		if relNL >= 0 {
			end = pos + relNL
		}
		line := s[pos:end]
		lead := 0
		for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') {
			lead++
		}
		prefixEnd := lead + listPrefixLen(line[lead:])
		if prefixEnd < len(line) {
			for _, rule := range lineStartBoilerplateByByte[line[prefixEnd]] {
				candEnd := prefixEnd + len(rule.prefix)
				if candEnd < len(line) && asciiEqualFold(line[prefixEnd:candEnd], rule.prefix) {
					return true
				}
			}
		}
		sub := line[prefixEnd:]
		if len(sub) >= 10 {
			for _, mid := range [...]string{
				" in order to ",
				" in the event that ",
				" due to the fact that ",
				" for the purpose of ",
				" at this point in time",
				" on a daily basis",
				" prior to ",
				" subsequent to ",
				" with respect to ",
			} {
				if strings.Contains(sub, mid) {
					return true
				}
			}
		}
		if relNL < 0 {
			break
		}
		pos = end + 1
	}
	return false
}

const (
	featClassPlain    uint8 = 0 // ordinary non-NUL ASCII byte with no line-start boilerplate rule
	featClassBoiler   uint8 = 1 // ordinary ASCII byte that can start an ASCII line-start boilerplate rule
	featClassSpecial  uint8 = 2 // NUL or structural/whitespace/punctuation byte needing switch dispatch
	featClassNonASCII uint8 = 3 // >= 0x80
)

var (
	featCharClass      [256]uint8
	featMidBoilerFirst [256]bool
)

func init() {
	for b := 0x80; b < 256; b++ {
		featCharClass[b] = featClassNonASCII
	}
	for _, r := range localBoilerplateRules {
		if !r.lineStart || r.prefix == "" || r.prefix[0] >= 0x80 {
			continue
		}
		first := r.prefix[0]
		featCharClass[first] = featClassBoiler
		if r.caseFold {
			if first >= 'A' && first <= 'Z' {
				featCharClass[first+('a'-'A')] = featClassBoiler
			} else if first >= 'a' && first <= 'z' {
				featCharClass[first-('a'-'A')] = featClassBoiler
			}
		}
	}
	for _, b := range [...]byte{
		0x00, '\n', ' ', '\r', '\t', '\v', '\f',
		'{', '[', '|', '<', '>', '\x1b',
		'-', '*', '_', '=', '~', '.',
	} {
		featCharClass[b] = featClassSpecial
	}
	for _, b := range [...]byte{'i', 'd', 'f', 'a', 'o', 'p', 's', 'w'} {
		featMidBoilerFirst[b] = true
	}
}

// ScanTextFeatures inspects s in a single linear pass and sets conservative feature
// flags used to fast-skip unnecessary compression phases and cleanly short-circuit no-ops.
func ScanTextFeatures(s string) TextFeatures {
	n := len(s)
	if n == 0 {
		return TextFeatures{}
	}
	var mask TextFeatureMask
	if s[0] == '\n' {
		mask |= FeatLeadingNewline
	}
	if s[n-1] == '\n' {
		mask |= FeatTrailingNewline
	}
	if s[n-1] == ' ' {
		mask |= FeatTrailingSpace
	}

	lineCount := 1
	consecutiveNL := 0
	prevSpace := false
	hasLT := false
	hasGT := false
	lineHRChars := 0
	var lastByte byte
	var lastNonSpaceByte byte
	var punctRunByte byte
	punctRun := 0
	candidateBoiler := false

	for i := 0; i < n; i++ {
		b := s[i]
		cls := featCharClass[b]
		if cls <= featClassBoiler {
			if cls == featClassBoiler && !candidateBoiler && (lastByte == 0 || lastByte == '\n' || lastByte == '\t' || prevSpace) {
				candidateBoiler = true
			}
			for i+1 < n && featCharClass[s[i+1]] <= featClassBoiler {
				i++
			}
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = s[i]
			lastNonSpaceByte = lastByte
			continue
		}
		if cls == featClassNonASCII {
			mask |= FeatNonASCII
			for i+1 < n && s[i+1] >= 0x80 {
				i++
			}
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = s[i]
			lastNonSpaceByte = lastByte
			consecutiveNL = 0
			continue
		}
		switch b {
		case '\n':
			lineCount++
			if prevSpace {
				mask |= FeatTrailingSpace
			}
			if lastNonSpaceByte == '#' {
				mask |= FeatATXClosingHash
			}
			if hasLT && hasGT {
				mask |= FeatXMLWrapper
			}
			if lineHRChars >= 3 {
				mask |= FeatHRRule
			}
			consecutiveNL++
			if consecutiveNL >= 3 {
				mask |= FeatTripleNewline
			}
			hasLT = false
			hasGT = false
			lineHRChars = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = b
			lastNonSpaceByte = 0
		case ' ':
			consecutiveNL = 0
			if prevSpace {
				mask |= FeatMultiSpace
			}
			prevSpace = true
			// Quick hint for mid-line boilerplate (" in order to ", " prior to ", etc.)
			if !candidateBoiler && i+9 < n && featMidBoilerFirst[s[i+1]] {
				candidateBoiler = true
			}
			lastByte = ' '
		case '\r':
			mask |= FeatCR
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = '\r'
		case '\t':
			mask |= FeatTab
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = '\t'
		case '\v', '\f':
			mask |= FeatTrailingSpace
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = b
		case '{', '[':
			mask |= FeatJSONBrace
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastNonSpaceByte = b
			lastByte = b
		case '|':
			mask |= FeatPipe
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == '|' {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = '|'
				punctRun = 1
			}
			lastNonSpaceByte = '|'
			lastByte = '|'
		case '<':
			hasLT = true
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastNonSpaceByte = '<'
			lastByte = '<'
		case '>':
			hasGT = true
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastNonSpaceByte = '>'
			lastByte = '>'
		case '\x1b':
			mask |= FeatANSI
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastNonSpaceByte = '\x1b'
			lastByte = '\x1b'
		case '-', '*', '_', '=':
			lineHRChars++
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == b {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = b
				punctRun = 1
			}
			lastNonSpaceByte = b
			lastByte = b
		case '~', '.':
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == b {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = b
				punctRun = 1
			}
			lastNonSpaceByte = b
			lastByte = b
		case 0:
			consecutiveNL = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastNonSpaceByte = 0
			lastByte = 0
		}
	}
	if lastNonSpaceByte == '#' {
		mask |= FeatATXClosingHash
	}
	if hasLT && hasGT {
		mask |= FeatXMLWrapper
	}
	if lineHRChars >= 3 {
		mask |= FeatHRRule
	}
	if mask == 0 && s[0] == ' ' {
		// Edge case: entire text is single spaces? covered if trailing/only whitespace.
		if strings.TrimSpace(s) == "" {
			mask |= FeatTrailingSpace
		}
	}
	if candidateBoiler && mask&(FeatASCIIBoilerplate) == 0 {
		// Only run exact line-by-line boilerplate check if nothing else triggered yet, OR let it flag.
		if hasASCIIBoilerplateInText(s) {
			mask |= FeatASCIIBoilerplate
		}
	}
	return TextFeatures{
		Mask:      mask,
		LineCount: lineCount,
	}
}
