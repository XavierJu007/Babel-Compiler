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
var technicalTokenRegex = regexp.MustCompile("(?:[A-Za-z][A-Za-z0-9+.-]*://|[A-Za-z]:[\\\\/]|\\.\\.?/|~/|/)[A-Za-z0-9._~!$&*+,;=:@%/?#\\\\-]+|[A-Za-z0-9_.-]+(?:[\\\\/][A-Za-z0-9_.-]+)*[\\\\/][A-Za-z0-9_.-]+\\.[A-Za-z0-9_-]+|[A-Za-z]+\\d+(?:\\.\\d+)+|[A-Za-z_][A-Za-z0-9_]*")
var technicalHeaderRegex = regexp.MustCompile(`\bX-[A-Z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)+\b|\bX-[A-Z][A-Za-z0-9]{2,}\b`)
var technicalCLIFlagRegex = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(--[A-Za-z][A-Za-z0-9_-]+)`)

type codeLiteral struct {
	start, end int
	body       string
}

func codeLiterals(s string) []codeLiteral {
	if !strings.Contains(s, "`") && !strings.Contains(s, "~~~") {
		return nil
	}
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
			// Bare prose may place punctuation immediately after a path. Quoted
			// strings and code separately preserve any literal trailing punctuation.
			token = strings.TrimRight(token, ".,;")
			if strings.HasSuffix(token, ":") {
				trail := len(s) == end
				if !trail {
					r, _ := utf8.DecodeRuneInString(s[end:])
					trail = unicode.IsSpace(r) || r > unicode.MaxASCII || strings.ContainsRune(".,;", r)
				}
				if trail {
					token = strings.TrimRight(strings.TrimSuffix(token, ":"), ".,;")
				}
			}
			if strings.HasPrefix(token, "/") && strings.Count(token, "/") == 1 && !strings.Contains(token, ".") {
				continue // Bare /name can also be division; leave it to model review.
			}
		} else {
			switch token {
			case "KiB", "MiB", "GiB", "TiB", "PiB":
				continue // Binary byte units are validated together with their numeric values.
			}
			identifier := strings.Contains(strings.Trim(token, "_"), "_") || strings.ContainsRune(token, '.')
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
	if strings.Contains(s, "X-") {
		for _, loc := range technicalHeaderRegex.FindAllStringIndex(s, -1) {
			start, end := loc[0], loc[1]
			if (start > 0 && (isASCIIIdentifier(s[start-1]) || s[start-1] == '-')) ||
				(end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-')) {
				continue
			}
			tokens[s[start:end]] = true
		}
	}
	if strings.Contains(s, "--") {
		for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(s, -1) {
			start, end := loc[2], loc[3]
			if end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-') {
				continue
			}
			tokens[s[start:end]] = true
		}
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
