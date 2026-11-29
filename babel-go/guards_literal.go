package main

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
var codeDelimiterRegex = regexp.MustCompile("`+|~{3,}")
var technicalTokenRegex = regexp.MustCompile("(?:[A-Za-z][A-Za-z0-9+.-]*://|[A-Za-z]:[\\\\/]|\\.\\.?/|~/|/)[A-Za-z0-9._~!$&*+,;=:@%/?#\\\\-]+|[A-Za-z0-9_.-]+(?:[\\\\/][A-Za-z0-9_.-]+)*[\\\\/][A-Za-z0-9_.-]+\\.[A-Za-z0-9_-]+|[A-Za-z_][A-Za-z0-9_]*")
var technicalHeaderRegex = regexp.MustCompile(`\bX-[A-Z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)+\b|\bX-[A-Z][A-Za-z0-9]{2,}\b`)
var technicalCLIFlagRegex = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(--[A-Za-z][A-Za-z0-9_-]+)`)

type codeLiteral struct {
	start, end int
	body       string
}

func codeLiterals(s string) []codeLiteral {
	marks := codeDelimiterRegex.FindAllStringIndex(s, -1)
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

func technicalTokens(s string) map[string]bool {
	tokens := make(map[string]bool)
	for _, loc := range technicalTokenRegex.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && isASCIIIdentifier(s[start-1]) {
			continue // Do not turn the slash in natural "and/or" into a path.
		}
		token := s[start:end]
		isPath := strings.ContainsAny(token, "/\\")
		if isPath {
			if end < len(s) {
				r, _ := utf8.DecodeRuneInString(s[end:])
				if r > unicode.MaxASCII && unicode.IsLetter(r) {
					continue // The end of a mixed-script path is lexically ambiguous.
				}
			}
			// Bare prose may place punctuation immediately after a path. Quoted
			// strings and code separately preserve any literal trailing punctuation.
			token = strings.TrimRight(token, ".,;")
			if strings.HasPrefix(token, "/") && strings.Count(token, "/") == 1 && !strings.Contains(token, ".") {
				continue // Bare /name can also be division; leave it to model review.
			}
		} else {
			switch token {
			case "KiB", "MiB", "GiB", "TiB", "PiB":
				continue // Binary byte units are validated together with their numeric values.
			}
			identifier := strings.Contains(strings.Trim(token, "_"), "_")
			for i := 1; i < len(token); i++ {
				identifier = identifier || token[i-1] >= 'a' && token[i-1] <= 'z' && token[i] >= 'A' && token[i] <= 'Z'
			}
			if !identifier {
				continue
			}
		}
		if token != "" {
			tokens[token] = true
		}
	}
	for _, loc := range technicalHeaderRegex.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		if (start > 0 && (isASCIIIdentifier(s[start-1]) || s[start-1] == '-')) ||
			(end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-')) {
			continue
		}
		tokens[s[start:end]] = true
	}
	for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[2], loc[3]
		if end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-') {
			continue
		}
		tokens[s[start:end]] = true
	}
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
		if (start == 0 || !isASCIIIdentifier(literal[0]) || !isASCIIIdentifier(s[start-1])) &&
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
			(s[end] == '.' && (end+1 == len(s) || s[end+1] >= 0x80 || strings.ContainsRune(dotFollowDelims, rune(s[end+1]))))
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func checkLiteralInvariants(orig, comp string) []string {
	var failures []string
	missing := make(map[string]bool)
	reportMissing := func(literal string) {
		if missing[literal] {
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
	candidateCode := make(map[string]bool)
	outsideCode := []byte(comp)
	for _, code := range codeLiterals(comp) {
		candidateCode[code.body] = true
		for i := code.start; i < code.end; i++ {
			outsideCode[i] = ' '
		}
	}
	plainCandidate := string(outsideCode)
	for _, code := range codeLiterals(orig) {
		if strings.TrimSpace(code.body) != "" && !candidateCode[code.body] && !containsLiteral(plainCandidate, code.body) {
			reportMissing(code.body)
		}
	}
	candidateTokens := technicalTokens(comp)
	var originalTokens []string
	for token := range technicalTokens(orig) {
		originalTokens = append(originalTokens, token)
	}
	sort.Strings(originalTokens)
	for _, token := range originalTokens {
		if !candidateTokens[token] && !containsTechnicalToken(comp, token) {
			reportMissing(token)
		}
	}
	return failures
}

func checkDeterministicInvariants(orig, comp string, requiredKeywords []string) []string {
	failures := checkLiteralInvariants(orig, comp)
	candidateNumbers := numberOccurrences(comp)
	seenNumbers := make(map[numberOccurrence]bool)
	for _, number := range numberOccurrences(orig) {
		if seenNumbers[number] {
			continue
		}
		seenNumbers[number] = true
		valueFound, compatible := false, false
		for _, candidate := range candidateNumbers {
			if candidate.Value != number.Value {
				continue
			}
			valueFound = true
			// An unrecognized unit scope or comparison is unknown, not a proven
			// omission. Only reject conflicts between two locally known values;
			// full relation/scope preservation still requires model comparison.
			unitConflict := number.Unit != "" && candidate.Unit != "" && number.Unit != candidate.Unit
			operatorConflict := number.Operator != "" && candidate.Operator != "" && number.Operator != candidate.Operator
			if !unitConflict && !operatorConflict {
				compatible = true
				break
			}
		}
		if !valueFound {
			failures = append(failures, fmt.Sprintf("未保留数值字面量: %s", number.Value))
		} else if !compatible {
			failures = append(failures, fmt.Sprintf("同值数值的已知比较符/单位冲突: %s%s%s", number.Operator, number.Value, number.Unit))
		}
	}

	candidateClauses := constraintClauses(comp)
	for _, original := range constraintClauses(orig) {
		if original.Kind == "ambiguous" || !original.ScopeKnown {
			continue
		}
		compatible, conflict := false, false
		for _, candidate := range candidateClauses {
			if candidate.Body != original.Body || candidate.Kind == "ambiguous" || !candidate.ScopeKnown || candidate.Scope != original.Scope {
				continue
			}
			if candidate.Kind == original.Kind {
				compatible = true
			} else {
				conflict = true
			}
		}
		if conflict && !compatible {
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
	if header := hasNewlyAddedLegendHeader(orig, comp); header != "" {
		failures = append(failures, fmt.Sprintf("违背无图例自解释原则，新增图例/码表段落: %s", header))
	}
	return failures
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
	headers := make(map[string]bool)
	mask := outlineLiteralMask(text)
	offset := 0
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offset + len(raw) - len(line)
		if line != "" && (start >= len(mask) || !mask[start]) {
			if label := extractLegendHeaderLabel(line); label != "" {
				headers[label] = true
			}
		}
		offset += len(raw) + 1
	}
	return headers
}

func hasNewlyAddedLegendHeader(orig, comp string) string {
	origHeaders := unmaskedLegendHeaders(orig)
	mask := outlineLiteralMask(comp)
	offset := 0
	for _, raw := range strings.Split(comp, "\n") {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		start := offset + len(raw) - len(line)
		if line != "" && (start >= len(mask) || !mask[start]) {
			if label := extractLegendHeaderLabel(line); label != "" && !origHeaders[label] {
				return strings.TrimRight(label, ":：")
			}
		}
		offset += len(raw) + 1
	}
	return ""
}
