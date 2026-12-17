package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

// LiteralComposition captures the token breakdown across protected literals and rewritable prose.
type LiteralComposition struct {
	OriginalTokens  int     `json:"original_tokens"`
	ProtectedTokens int     `json:"protected_tokens"`
	JSONTokens      int     `json:"json_tokens"`
	CodeTokens      int     `json:"code_tokens"`
	TechnicalTokens int     `json:"technical_tokens"`
	ProseTokens     int     `json:"prose_tokens"`
	ProtectedRatio  float64 `json:"protected_ratio"`
	JSONRatio       float64 `json:"json_ratio"`
}

// PromptAnalysis summarizes pre-flight, zero-LLM cost characteristics of a prompt.
type PromptAnalysis struct {
	OriginalTokens          int                `json:"original_tokens"`
	OriginalChars           int                `json:"original_chars"`
	Lines                   int                `json:"lines"`
	MeasurementKind         string             `json:"measurement_kind"`
	MeasurementEncoding     string             `json:"measurement_encoding"`
	Language                string             `json:"language"` // en | zh | mixed
	ProtectedTokens         int                `json:"protected_tokens"`
	JSONTokens              int                `json:"json_tokens"`
	CodeTokens              int                `json:"code_tokens"`
	TechnicalTokens         int                `json:"technical_tokens"`
	ProseTokens             int                `json:"prose_tokens"`
	ProtectedRatio          float64            `json:"protected_ratio"`
	JSONRatio               float64            `json:"json_ratio"`
	LocalFastTokens         int                `json:"local_fast_tokens"`
	LocalFastSavedTokens    int                `json:"local_fast_saved_tokens"`
	LocalFastSavedPct       float64            `json:"local_fast_saved_pct"`
	LocalFastChanged        bool               `json:"local_fast_changed"`
	RecommendedStrategy     string             `json:"recommended_strategy"` // passthrough | local_fast | llm_compile | llm_parallel
	Reasons                 []string           `json:"reasons"`
	SuggestedDomains        []DomainSuggestion `json:"suggested_domains,omitempty"`
	EstimatedBreakEvenTurns int                `json:"estimated_break_even_turns"`
	BreakEvenBasis          string             `json:"break_even_basis,omitempty"`
}

var (
	analyzeAllCapsConstRE = regexp.MustCompile(`\b[A-Z][A-Z0-9_]{2,}\b`)
	analyzeNumThresholdRE = regexp.MustCompile(`(?:<=|>=|!=|==|<|>)\s*-?\d+(?:\.\d+)?(?:\s*(?:%|ms|s|min|h|d|px|KB|MB|GB|TB|KiB|MiB|GiB|USD|CNY|元|天|小时|分钟|秒|次|req/s))?|-?\d+(?:\.\d+)?(?:%|ms|s|min|h|d|px|KB|MB|GB|TB|KiB|MiB|GiB|req/s)\b|(?i)\bp\d{2,3}\b|\b\d+xx\b|\b\d+(?:\.\d+)?\b`)
)

func detectAnalysisLanguage(text string) string {
	if isEnglishOnlySource(text) {
		return "en"
	}
	for _, r := range text {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return "mixed"
		}
	}
	return "zh"
}

func markMaskSpan(mask []bool, start, end int) {
	if start < 0 {
		start = 0
	}
	if end > len(mask) {
		end = len(mask)
	}
	for i := start; i < end; i++ {
		mask[i] = true
	}
}

func maskHasAnyTrue(mask []bool, start, end int) bool {
	if start < 0 {
		start = 0
	}
	if end > len(mask) {
		end = len(mask)
	}
	for i := start; i < end; i++ {
		if mask[i] {
			return true
		}
	}
	return false
}

func findCodeAndFrontmatterMasks(text string) (codeMask []bool, fmEnd int) {
	codeMask = make([]bool, len(text))
	fmEnd = frontmatterEndOffset(text)
	for _, code := range codeLiterals(text) {
		markMaskSpan(codeMask, code.start, code.end)
	}
	for _, fence := range outlineFenceRE.FindAllStringIndex(text, -1) {
		opener := fence[0]
		for opener < fence[1] && text[opener] == ' ' {
			opener++
		}
		if opener < len(codeMask) && !codeMask[opener] {
			markMaskSpan(codeMask, fence[0], len(text))
			break
		}
	}
	return codeMask, fmEnd
}

func findValidJSONSpansOutsideFences(text string, skipMask, codeMask []bool, fmEnd int) [][2]int {
	if !strings.Contains(text, "{") && !strings.Contains(text, "[") {
		return nil
	}
	var spans [][2]int
	budget := jsonDocScanBudget(len(text))
	for i := 0; i < len(text); {
		if i < fmEnd {
			i = fmEnd
			continue
		}
		if skipMask != nil && i < len(skipMask) && skipMask[i] {
			i++
			continue
		}
		b := text[i]
		if b != '{' && b != '[' {
			i++
			continue
		}
		if budget <= 0 {
			break
		}
		end, steps, ok, onlyOpenPrefix := scanBalancedJSONEndBudgetDepth(text, i, budget)
		budget -= steps
		if !ok {
			if onlyOpenPrefix && steps > 1 {
				i += steps - 1
			} else {
				i++
			}
			continue
		}
		if end-i < 4 || maskHasAnyTrue(codeMask, i, end) {
			i++
			continue
		}
		cand := text[i:end]
		looksStructural := (b == '{' && strings.Contains(cand, ":")) ||
			(b == '[' && (strings.Contains(cand, ",") || strings.Contains(cand, `"`)))
		if looksStructural && json.Valid([]byte(cand)) {
			spans = append(spans, [2]int{i, end})
			i = end
			continue
		}
		i++
	}
	return spans
}

func measureMaskTokens(text string, mask []bool, encoding string) int {
	if len(mask) != len(text) {
		return 0
	}
	var (
		b        strings.Builder
		firstSeg string
		firstEnd = -1
		prevEnd  = -1
		segStart = -1
	)
	appendSeg := func(start, end int) {
		seg := strings.TrimSpace(text[start:end])
		if seg == "" {
			return
		}
		if firstEnd < 0 {
			firstSeg = seg
			firstEnd = end
			prevEnd = end
			return
		}
		if b.Len() == 0 {
			b.Grow(len(firstSeg) + len(seg) + 64)
			b.WriteString(firstSeg)
		}
		if strings.ContainsRune(text[prevEnd:start], '\n') {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
		b.WriteString(seg)
		prevEnd = end
	}
	for i, on := range mask {
		if on && segStart < 0 {
			segStart = i
		} else if !on && segStart >= 0 {
			appendSeg(segStart, i)
			segStart = -1
		}
	}
	if segStart >= 0 {
		appendSeg(segStart, len(text))
	}
	if firstEnd < 0 {
		return 0
	}
	target := firstSeg
	if b.Len() > 0 {
		target = b.String()
	}
	c, err := measureTokens(target, encoding)
	if err != nil {
		return 0
	}
	return c.Tokens
}

// scanTechnicalProtectedSpans scans s in a single O(N) ASCII pass with zero
// allocations, emitting every [start, end) span that technicalTokenRegex +
// isTechnicalProtectedToken would mark in measureLiteralCompositionWithPrecomputed.
// Reuses the character tables and scanTechRelPath helper from guards_literal.go.
func scanTechnicalProtectedSpans(s string, mark func(start, end int)) {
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
				verCamel := false
				for p < n && isASCIIAlpha(s[p]) {
					if s[p-1] >= 'a' && s[p-1] <= 'z' && s[p] >= 'A' && s[p] <= 'Z' {
						verCamel = true
					}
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
						hasCamel = verCamel
					}
				}
			}
			if !matched {
				end = i + 1
				seenUnderAfterNon := false
				for end < n && isASCIIIdentifier(s[end]) {
					c := s[end]
					if c == '_' {
						seenUnderAfterNon = true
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
			i = end
			continue
		}
		if isPath {
			tok := s[i:end]
			if s[i] != '/' || strings.IndexByte(tok[1:], '/') >= 0 || strings.IndexByte(tok[1:], '.') >= 0 {
				mark(i, end)
			}
		} else if isVersion {
			if hasCamel {
				mark(i, end)
			}
		} else if hasCamel || hasInnerUnder {
			mark(i, end)
		}
		i = end
	}
}

// scanTechnicalHeaderSpans scans s in O(N) without allocations, emitting exact
// byte spans matching technicalHeaderRegex.FindAllStringIndex(s, -1).
func scanTechnicalHeaderSpans(s string, mark func(start, end int)) {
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
		if start > 0 && isASCIIIdentifier(s[start-1]) {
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
		lastValidEnd := 0
		if firstSegLen >= 3 && (p == n || !isASCIIIdentifier(s[p])) {
			lastValidEnd = p
		}
		for p+1 < n && s[p] == '-' && isASCIIAlnum(s[p+1]) {
			p += 2
			for p < n && isASCIIAlnum(s[p]) {
				p++
			}
			if p == n || !isASCIIIdentifier(s[p]) {
				lastValidEnd = p
			}
		}
		if lastValidEnd > 0 {
			mark(start, lastValidEnd)
			pos = lastValidEnd
		} else {
			pos = start + 2
		}
	}
}

// scanTechnicalCLIFlagSpans scans s in O(N) without allocations, emitting exact
// capture group spans matching technicalCLIFlagRegex.FindAllStringSubmatchIndex(s, -1).
func scanTechnicalCLIFlagSpans(s string, mark func(start, end int)) {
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
		mark(start, end)
		pos = end
	}
}

// scanAnalyzeAllCapsConstSpans scans s in O(N) without allocations, emitting exact
// byte spans matching analyzeAllCapsConstRE (`\b[A-Z][A-Z0-9_]{2,}\b`).
func scanAnalyzeAllCapsConstSpans(s string, mark func(start, end int)) {
	n := len(s)
	for i := 0; i < n; {
		b := s[i]
		if !isASCIIIdentifier(b) {
			i++
			continue
		}
		if b < 'A' || b > 'Z' {
			for i < n && isASCIIIdentifier(s[i]) {
				i++
			}
			continue
		}
		end := i + 1
		allValid := true
		for end < n && isASCIIIdentifier(s[end]) {
			c := s[end]
			if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				allValid = false
			}
			end++
		}
		if allValid && end-i >= 3 {
			mark(i, end)
		}
		i = end
	}
}

func isRE2Whitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r'
}

func scanAnalyzeFloatDigits(s string, pos int) (end int, dotPos int) {
	n := len(s)
	end = pos
	for end < n && isASCIIDigit(s[end]) {
		end++
	}
	dotPos = -1
	if end+1 < n && s[end] == '.' && isASCIIDigit(s[end+1]) {
		dotPos = end
		end += 2
		for end < n && isASCIIDigit(s[end]) {
			end++
		}
	}
	return end, dotPos
}

func matchAnalyzeThresholdUnit(s string, pos int, includeCurrencyAndCJK bool) (unitLen int, lastIsWord bool) {
	rem := s[pos:]
	switch rem[0] {
	case '%':
		return 1, false
	case 'm':
		if strings.HasPrefix(rem, "ms") {
			return 2, true
		}
		if strings.HasPrefix(rem, "min") {
			return 3, true
		}
	case 's', 'h', 'd':
		return 1, true
	case 'p':
		if strings.HasPrefix(rem, "px") {
			return 2, true
		}
	case 'K':
		if strings.HasPrefix(rem, "KB") {
			return 2, true
		}
		if strings.HasPrefix(rem, "KiB") {
			return 3, true
		}
	case 'M':
		if strings.HasPrefix(rem, "MB") {
			return 2, true
		}
		if strings.HasPrefix(rem, "MiB") {
			return 3, true
		}
	case 'G':
		if strings.HasPrefix(rem, "GB") {
			return 2, true
		}
		if strings.HasPrefix(rem, "GiB") {
			return 3, true
		}
	case 'T':
		if strings.HasPrefix(rem, "TB") {
			return 2, true
		}
	case 'r':
		if strings.HasPrefix(rem, "req/s") {
			return 5, true
		}
	}
	if !includeCurrencyAndCJK {
		return 0, false
	}
	switch rem[0] {
	case 'U':
		if strings.HasPrefix(rem, "USD") {
			return 3, true
		}
	case 'C':
		if strings.HasPrefix(rem, "CNY") {
			return 3, true
		}
	case 0xE5: // 元, 天, 小时, 分钟
		switch {
		case strings.HasPrefix(rem, "元"), strings.HasPrefix(rem, "天"):
			return 3, false
		case strings.HasPrefix(rem, "小时"), strings.HasPrefix(rem, "分钟"):
			return 6, false
		}
	case 0xE6: // 次
		if strings.HasPrefix(rem, "次") {
			return 3, false
		}
	case 0xE7: // 秒
		if strings.HasPrefix(rem, "秒") {
			return 3, false
		}
	}
	return 0, false
}

// scanAnalyzeNumThresholdSpans scans s in O(N) without allocations, emitting exact
// byte spans matching analyzeNumThresholdRE.FindAllStringIndex(s, -1).
func scanAnalyzeNumThresholdSpans(s string, mark func(start, end int)) {
	n := len(s)
	for i := 0; i < n; {
		b := s[i]
		// Alt 1: (?:<=|>=|!=|==|<|>)\s*-?\d+(?:\.\d+)?(?:\s*(?:unit))?
		if b == '<' || b == '>' || b == '!' || b == '=' {
			opLen := 0
			if (b == '<' || b == '>') && i+1 < n && s[i+1] == '=' {
				opLen = 2
			} else if (b == '!' || b == '=') && i+1 < n && s[i+1] == '=' {
				opLen = 2
			} else if b == '<' || b == '>' {
				opLen = 1
			}
			if opLen > 0 {
				p := i + opLen
				for p < n && isRE2Whitespace(s[p]) {
					p++
				}
				if p < n && s[p] == '-' {
					p++
				}
				if p < n && isASCIIDigit(s[p]) {
					end, _ := scanAnalyzeFloatDigits(s, p)
					u := end
					for u < n && isRE2Whitespace(s[u]) {
						u++
					}
					if u < n {
						if uLen, _ := matchAnalyzeThresholdUnit(s, u, true); uLen > 0 {
							end = u + uLen
						}
					}
					mark(i, end)
					i = end
					continue
				}
			}
			i++
			continue
		}

		// Alt 2 (leading '-'): -\d+(?:\.\d+)?(?:unit)\b
		if b == '-' {
			if i+1 < n && isASCIIDigit(s[i+1]) {
				numEnd, _ := scanAnalyzeFloatDigits(s, i+1)
				if numEnd < n {
					if uLen, lastIsWord := matchAnalyzeThresholdUnit(s, numEnd, false); uLen > 0 {
						uEnd := numEnd + uLen
						var boundaryOK bool
						if lastIsWord {
							boundaryOK = uEnd == n || !isASCIIIdentifier(s[uEnd])
						} else {
							boundaryOK = uEnd < n && isASCIIIdentifier(s[uEnd])
						}
						if boundaryOK {
							mark(i, uEnd)
							i = uEnd
							continue
						}
					}
				}
			}
			i++
			continue
		}

		// Alt 3: (?i)\bp\d{2,3}\b
		if (b == 'p' || b == 'P') && (i == 0 || !isASCIIIdentifier(s[i-1])) {
			p := i + 1
			for p < n && p < i+4 && isASCIIDigit(s[p]) {
				p++
			}
			if p >= i+3 && (p == n || !isASCIIIdentifier(s[p])) {
				mark(i, p)
				i = p
				continue
			}
		}

		// Alt 2 (digit), Alt 4 (\b\d+xx\b, case-insensitive after (?i)), Alt 5 (\b\d+(?:\.\d+)?\b)
		if isASCIIDigit(b) {
			numEnd, dotPos := scanAnalyzeFloatDigits(s, i)
			if numEnd < n {
				if uLen, lastIsWord := matchAnalyzeThresholdUnit(s, numEnd, false); uLen > 0 {
					uEnd := numEnd + uLen
					var boundaryOK bool
					if lastIsWord {
						boundaryOK = uEnd == n || !isASCIIIdentifier(s[uEnd])
					} else {
						boundaryOK = uEnd < n && isASCIIIdentifier(s[uEnd])
					}
					if boundaryOK {
						mark(i, uEnd)
						i = uEnd
						continue
					}
				}
			}
			if i == 0 || !isASCIIIdentifier(s[i-1]) {
				// Alt 4: \b\d+xx\b (note: (?i) precedes this branch in analyzeNumThresholdRE)
				dEnd := numEnd
				if dotPos >= 0 {
					dEnd = dotPos
				}
				if dEnd+2 <= n && (s[dEnd] == 'x' || s[dEnd] == 'X') && (s[dEnd+1] == 'x' || s[dEnd+1] == 'X') &&
					(dEnd+2 == n || !isASCIIIdentifier(s[dEnd+2])) {
					mark(i, dEnd+2)
					i = dEnd + 2
					continue
				}
				// Alt 5: \b\d+(?:\.\d+)?\b (backtracks (?:\.\d+)? if trailing word char blocks \b)
				if numEnd == n || !isASCIIIdentifier(s[numEnd]) {
					mark(i, numEnd)
					i = numEnd
					continue
				}
				if dotPos >= 0 {
					mark(i, dotPos)
					i = dotPos
					continue
				}
			}
		}
		i++
	}
}

// measureLiteralComposition computes token counts and ratios of non-rewritable structural regions
// (inline & embedded JSON, code spans/fences, quoted literals, URLs, technical tokens, numeric bounds).
func measureLiteralComposition(text, encoding string) LiteralComposition {
	origCount, err := measureTokens(text, encoding)
	if err != nil || origCount.Tokens <= 0 {
		return LiteralComposition{}
	}
	comp, _, _, _ := measureLiteralCompositionWithPrecomputed(text, encoding, origCount.Tokens, false)
	return comp
}

func measureLiteralCompositionWithPrecomputed(text, encoding string, origTok int, keepLocalMasks bool) (comp LiteralComposition, localMask []bool, fmEnd int, jsonSpans [][2]int) {
	if origTok <= 0 {
		return LiteralComposition{}, nil, 0, nil
	}
	baseMask, codeMask, fmEnd := buildLocalProtectionAndCodeMasks(text, true)
	jsonSpans = findValidJSONSpansOutsideFences(text, baseMask, codeMask, fmEnd)

	var protMask []bool
	if keepLocalMasks && len(baseMask) == len(text) {
		protMask = make([]bool, len(text))
		copy(protMask, baseMask)
	} else {
		protMask = baseMask
		if len(protMask) != len(text) {
			protMask = make([]bool, len(text))
		}
	}
	markMaskSpan(protMask, 0, fmEnd)

	var jsonMask []bool
	if len(jsonSpans) > 0 {
		jsonMask = make([]bool, len(text))
		for _, span := range jsonSpans {
			markMaskSpan(jsonMask, span[0], span[1])
			markMaskSpan(protMask, span[0], span[1])
		}
	}

	techMask := make([]bool, len(text))
	markTech := func(start, end int) {
		if maskHasAnyTrue(protMask, start, end) {
			return
		}
		markMaskSpan(techMask, start, end)
		markMaskSpan(protMask, start, end)
	}
	if strings.Contains(text, "X-") {
		scanTechnicalHeaderSpans(text, markTech)
	}
	if strings.Contains(text, "--") {
		scanTechnicalCLIFlagSpans(text, markTech)
	}
	scanTechnicalProtectedSpans(text, markTech)
	scanAnalyzeAllCapsConstSpans(text, markTech)
	scanAnalyzeNumThresholdSpans(text, markTech)

	codeTok := measureMaskTokens(text, codeMask, encoding)
	jsonTok := 0
	if len(jsonSpans) > 0 {
		jsonTok = measureMaskTokens(text, jsonMask, encoding)
	}
	techTok := measureMaskTokens(text, techMask, encoding)
	protTok := measureMaskTokens(text, protMask, encoding)

	if jsonTok > origTok {
		jsonTok = origTok
	}
	if codeTok > origTok {
		codeTok = origTok
	}
	if protTok > origTok {
		protTok = origTok
	}
	if techTok > protTok {
		techTok = protTok
	}
	proseTok := origTok - protTok
	protRatio := math.Round(float64(protTok)/float64(origTok)*1000.0) / 1000.0
	jsonRatio := math.Round(float64(jsonTok)/float64(origTok)*1000.0) / 1000.0
	comp = LiteralComposition{
		OriginalTokens:  origTok,
		ProtectedTokens: protTok,
		JSONTokens:      jsonTok,
		CodeTokens:      codeTok,
		TechnicalTokens: techTok,
		ProseTokens:     proseTok,
		ProtectedRatio:  protRatio,
		JSONRatio:       jsonRatio,
	}
	if keepLocalMasks {
		return comp, baseMask, fmEnd, jsonSpans
	}
	return comp, nil, fmEnd, nil
}

func isLiteralDominatedForAuto(comp LiteralComposition) bool {
	if comp.OriginalTokens <= 0 {
		return false
	}
	if comp.ProtectedRatio >= 0.78 {
		return true
	}
	if comp.ProtectedRatio >= 0.65 && comp.ProseTokens < 60 {
		return true
	}
	if comp.JSONRatio >= 0.42 && comp.ProseTokens < 55 {
		return true
	}
	if comp.ProtectedRatio >= 0.60 && comp.JSONRatio >= 0.30 && comp.ProseTokens < 55 {
		return true
	}
	return false
}

func estimateBreakEvenTurns(origTok, proseTok int, strat string, p *Profile) (int, string) {
	if strat == "passthrough" || strat == "local_fast" {
		return 0, cliText("零 LLM 成本，无需回本轮次", "zero LLM cost; immediate break-even")
	}
	if proseTok <= 0 {
		proseTok = origTok
	}
	compIn := float64(origTok + 550)
	compOut := math.Max(30, float64(origTok)*0.75)
	expectedSavedPerTurn := math.Max(10, float64(proseTok)*0.28)

	compInPrice, compOutPrice, consPrice := 0.14, 0.28, 3.0
	basis := cliText(
		"按参考单价 (编 $0.14/$0.28 -> 消 $3.0/1M) 与预估散文节省(~28%)估算",
		"estimated using reference rates (compiler $0.14/$0.28 -> consumer $3.0/1M) and ~28% prose savings",
	)
	if p != nil && (p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0 || p.ConsumerInputUSDPer1M > 0) {
		if p.ConsumerInputUSDPer1M <= 0 {
			turns := int(math.Ceil((compIn + compOut) / expectedSavedPerTurn))
			if turns < 1 {
				turns = 1
			}
			return turns, cliText(
				"当前方案未填消费单价，按净 Token 盈亏比与预估散文节省(~28%)估算",
				"consumer input price unset; estimated by net token break-even and ~28% prose savings",
			)
		}
		compInPrice = p.CompilerInputUSDPer1M
		compOutPrice = p.CompilerOutputUSDPer1M
		consPrice = p.ConsumerInputUSDPer1M
		basis = cliText(
			"按当前方案美元单价与预估散文压缩率(~28%)估算",
			"estimated using profile USD pricing and ~28% prose reduction",
		)
	}
	compileCost := compIn*compInPrice + compOut*compOutPrice
	savedPerTurn := expectedSavedPerTurn * consPrice
	if savedPerTurn <= 0 {
		return 1, basis
	}
	turns := int(math.Ceil(compileCost / savedPerTurn))
	if turns < 1 {
		turns = 1
	}
	return turns, basis
}

// analyzePrompt computes deterministic token composition, Tier-0/0.5 lossless savings,
// recommended compile strategy, domain suggestions, and break-even estimate with zero LLM calls.
func analyzePrompt(text, encoding string, p *Profile) (PromptAnalysis, error) {
	if strings.TrimSpace(text) == "" {
		return PromptAnalysis{}, fmt.Errorf("%s", cliText("分析文本不能为空", "input text cannot be empty"))
	}
	enc := strings.TrimSpace(encoding)
	if enc == "" && p != nil {
		enc = p.TokenEncoding
	}
	enc = normalizeTokenEncoding(enc)

	origCount, err := measureTokens(text, enc)
	if err != nil {
		return PromptAnalysis{}, &TokenMeasurementError{Encoding: enc, Err: err}
	}
	origTok := origCount.Tokens
	origChars := utf8.RuneCountInString(text)
	lines := strings.Count(text, "\n") + 1

	comp, localMask, fmEnd, jsonSpans := measureLiteralCompositionWithPrecomputed(text, enc, origTok, true)
	protTok, protRatio, proseTok := comp.ProtectedTokens, comp.ProtectedRatio, comp.ProseTokens

	_, _, localTok, localChanged := localCompressDeterministicWithPrecomputed(text, enc, nil, origTok, true, localMask, fmEnd, jsonSpans)
	if !localChanged || localTok >= origTok {
		localTok = origTok
		localChanged = false
	}
	toolOnlySaved := 0
	if !localChanged && (strings.Contains(text, "\x1b") || strings.Contains(text, "\r")) {
		if _, _, toolTok, toolChanged := localCompressToolResult(text, enc, nil); toolChanged && toolTok < origTok {
			toolOnlySaved = origTok - toolTok
		}
	}
	localSaved := origTok - localTok
	localPct := 0.0
	if origTok > 0 && localSaved > 0 {
		localPct = math.Round(float64(localSaved)/float64(origTok)*1000.0) / 10.0
	}

	suggestions := suggestDomainsForText(text, 2)
	isNonProse := isNonProsePayload(text)
	trimmedRunes := utf8.RuneCountInString(strings.TrimSpace(text))
	willParallel := shouldCompileInChunks(CompileReq{Text: text, Strategy: "deep", ParallelChunks: true})

	strat := "llm_compile"
	var reasons []string
	switch {
	case isNonProse:
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"识别为纯 JSON/结构化载荷，本地无损压缩可立即节省 %d tok (-%.1f%%)",
				"Detected structured/JSON payload; deterministic local compaction saves %d tok (-%.1f%%)",
			), localSaved, localPct))
		} else {
			strat = "passthrough"
			reasons = append(reasons, cliText(
				"识别为紧凑非散文载荷（代码围栏或已紧凑 JSON），建议原样直通 (<1ms)",
				"Detected already-compact non-prose payload (code fence or minified JSON); passthrough recommended (<1ms)",
			))
		}
	case trimmedRunes < autoMinLLMRunes || origTok < autoMinLLMTokens:
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"短文本 (<%d 字或 <%d tok) 存在冗余格式，推荐 local_fast (<1ms) 节省 %d tok",
				"Short text (<%d chars or <%d tok) has formatting overhead; local_fast (<1ms) saves %d tok",
			), autoMinLLMRunes, autoMinLLMTokens, localSaved))
		} else {
			strat = "passthrough"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"短文本 (<%d 字或 <%d tok) 低于 LLM 压缩收益阈值，建议原样直通避免膨胀与往返耗时",
				"Short text (<%d chars or <%d tok) is below the LLM compression threshold; passthrough avoids overhead",
			), autoMinLLMRunes, autoMinLLMTokens))
		}
	case isLiteralDominatedForAuto(comp):
		if localChanged {
			strat = "local_fast"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"受保护字面量/JSON 占比较高 (%.1f%%，含 JSON %.1f%%，散文仅 %d tok)，推荐 local_fast (<1ms) 节省 %d tok",
				"High protected literal/JSON ratio (%.1f%%, JSON %.1f%%, prose %d tok); local_fast (<1ms) saves %d tok",
			), protRatio*100, comp.JSONRatio*100, proseTok, localSaved))
		} else {
			strat = "passthrough"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"受保护字面量/JSON 占比偏高 (%.1f%%，含 JSON %.1f%%，可改写散文仅 %d tok)，自动直通避免低收益 LLM 往返（可用 deep 强制编译）",
				"High protected literal/JSON ratio (%.1f%%, JSON %.1f%%, rewritable prose %d tok); auto-passthrough avoids low-yield LLM compile (use deep to force)",
			), protRatio*100, comp.JSONRatio*100, proseTok))
		}
	default:
		if willParallel {
			strat = "llm_parallel"
			reasons = append(reasons, cliText(
				"长文本超过并行分块阈值，推荐并行语义编译并配合缓存复用",
				"Long prompt exceeds parallel chunk threshold; parallel semantic compilation with cache reuse recommended",
			))
		} else {
			strat = "llm_compile"
			reasons = append(reasons, fmt.Sprintf(cliText(
				"可压缩散文 %d tok，适合高密度巴别语编译",
				"%d tokens of compressible prose; well suited for semantic Babel compilation",
			), proseTok))
		}
		if protRatio >= 0.55 || comp.JSONRatio >= 0.25 {
			reasons = append(reasons, fmt.Sprintf(cliText(
				"提示: %.1f%% 内容属于受保护字面量（其中 JSON %d tok），净降幅主要来自其余 %d tok 散文",
				"Note: %.1f%% consists of protected literals (JSON %d tok); savings come mainly from the remaining %d prose tokens",
			), protRatio*100, comp.JSONTokens, proseTok))
		}
		if localChanged {
			reasons = append(reasons, fmt.Sprintf(cliText(
				"仅本地无损预清理即可先省 %d tok (-%.1f%%)",
				"Deterministic local pre-compaction alone saves %d tok (-%.1f%%)",
			), localSaved, localPct))
		}
	}
	if toolOnlySaved > 0 {
		reasons = append(reasons, fmt.Sprintf(cliText(
			"检测到 ANSI/终端进度输出：经透明代理工具结果瘦身路径可额外节省 %d tok（常规 -strategy local 不启用工具结果专用清理）",
			"ANSI/terminal progress output detected: proxy tool-result compaction can save an additional %d tok",
		), toolOnlySaved))
	}

	turns, basis := estimateBreakEvenTurns(origTok, proseTok, strat, p)
	return PromptAnalysis{
		OriginalTokens:          origTok,
		OriginalChars:           origChars,
		Lines:                   lines,
		MeasurementKind:         origCount.Kind,
		MeasurementEncoding:     origCount.Encoding,
		Language:                detectAnalysisLanguage(text),
		ProtectedTokens:         protTok,
		JSONTokens:              comp.JSONTokens,
		CodeTokens:              comp.CodeTokens,
		TechnicalTokens:         comp.TechnicalTokens,
		ProseTokens:             proseTok,
		ProtectedRatio:          protRatio,
		JSONRatio:               comp.JSONRatio,
		LocalFastTokens:         localTok,
		LocalFastSavedTokens:    localSaved,
		LocalFastSavedPct:       localPct,
		LocalFastChanged:        localChanged,
		RecommendedStrategy:     strat,
		Reasons:                 reasons,
		SuggestedDomains:        suggestions,
		EstimatedBreakEvenTurns: turns,
		BreakEvenBasis:          basis,
	}, nil
}

func runCLIAnalyze(args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	file := fs.String("f", "", cliText("从文件读取待分析文本", "Read input text from file"))
	globPattern := fs.String("glob", "", cliText("批量扫描匹配文件（支持 ** 递归）", "Batch scan files matching glob (supports ** recursion)"))
	encoding := fs.String("encoding", "", cliText("Token 计数编码：estimate | cl100k_base | o200k_base", "Token encoding: estimate | cl100k_base | o200k_base"))
	profileName := fs.String("profile", "", cliText("可选配置方案名称（仅用于继承编码和美元单价，不需要 API Key）", "Optional profile name (inherits encoding and USD pricing; no API key required)"))
	jsonOut := fs.Bool("json", false, cliText("以结构化 JSON 输出分析报告", "Output structured JSON report"))

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("analyze", stdout, stderr)
			return 0
		}
		return 2
	}

	var profilePtr *Profile
	if strings.TrimSpace(*profileName) != "" || strings.TrimSpace(*encoding) == "" {
		cfg := loadConfig()
		if prof, err := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(*profileName)}); err == nil {
			profilePtr = &prof
		} else if strings.TrimSpace(*profileName) != "" {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
	}

	if pattern := strings.TrimSpace(*globPattern); pattern != "" {
		if strings.TrimSpace(*file) != "" || fs.NArg() > 0 {
			return writeCLIError(stderr, stdout, *jsonOut, cliText("-glob 不能与 -f 或位置文本同时使用", "-glob cannot be combined with -f or positional text"))
		}
		matches, err := expandCLIGlob(pattern)
		if err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("解析 -glob 失败", "failed to expand -glob"), err))
		}
		if len(matches) == 0 {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s", cliText("未匹配到任何文件", "no files matched pattern"), pattern))
		}
		type globAnalysisItem struct {
			File     string          `json:"file"`
			Error    string          `json:"error,omitempty"`
			Analysis *PromptAnalysis `json:"analysis,omitempty"`
		}
		items := make([]globAnalysisItem, 0, len(matches))
		totalOrig, totalLocalSaved := 0, 0
		domainCounts := map[string]int{}
		failed := 0
		for _, m := range matches {
			rawBytes, readErr := readBoundedRegularFile(m.fullPath, maxCLIGlobFileBytes)
			if readErr != nil {
				failed++
				items = append(items, globAnalysisItem{File: m.relPath, Error: readErr.Error()})
				continue
			}
			a, aErr := analyzePrompt(string(rawBytes), *encoding, profilePtr)
			if aErr != nil {
				failed++
				items = append(items, globAnalysisItem{File: m.relPath, Error: aErr.Error()})
				continue
			}
			totalOrig += a.OriginalTokens
			totalLocalSaved += a.LocalFastSavedTokens
			for _, d := range a.SuggestedDomains {
				domainCounts[d.Name]++
			}
			items = append(items, globAnalysisItem{File: m.relPath, Analysis: &a})
		}
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"total_files":             len(matches),
				"failed":                  failed,
				"total_original_tokens":   totalOrig,
				"total_local_fast_saved":  totalLocalSaved,
				"suggested_domain_counts": domainCounts,
				"files":                   items,
			})
		} else {
			fmt.Fprintf(stdout, cliText("Babel Analyze 批量诊断 (%d 文件)\n", "Babel Analyze Batch Report (%d files)\n"), len(matches))
			for _, item := range items {
				if item.Error != "" {
					fmt.Fprintf(stdout, "  [ERR] %-32s %s\n", item.File, item.Error)
					continue
				}
				a := item.Analysis
				domNames := "common"
				if len(a.SuggestedDomains) > 0 {
					var names []string
					for _, d := range a.SuggestedDomains {
						names = append(names, d.Name)
					}
					domNames = strings.Join(names, ",")
				}
				fmt.Fprintf(stdout, cliText(
					"  %-32s %5d tok | 保护%4.0f%% | 本地-%d tok | 建议:%-12s | 领域:%s\n",
					"  %-32s %5d tok | prot %4.0f%% | local -%d tok | strategy:%-12s | domains:%s\n",
				), item.File, a.OriginalTokens, a.ProtectedRatio*100, a.LocalFastSavedTokens, a.RecommendedStrategy, domNames)
			}
			fmt.Fprintf(stdout, cliText(
				"\n汇总: 原文 %d tok | 零成本本地可即省 %d tok\n",
				"\nSummary: original %d tok | zero-cost local savings %d tok\n",
			), totalOrig, totalLocalSaved)
		}
		if failed > 0 {
			return 1
		}
		return 0
	}

	var input string
	switch {
	case strings.TrimSpace(*file) != "":
		rawBytes, readErr := readBoundedRegularFile(*file, maxCLIGlobFileBytes)
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("无法读取文件 %s: %v", "failed to read file %s: %v"), *file, readErr))
		}
		input = string(rawBytes)
	case fs.NArg() > 0:
		input = strings.Join(fs.Args(), " ")
	case !stdinIsTTY:
		rawBytes, readErr := io.ReadAll(stdin)
		if readErr != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("读取 stdin 失败", "failed to read stdin"), readErr))
		}
		input = string(rawBytes)
	default:
		printSubcommandHelp("analyze", stderr, stderr)
		return 2
	}

	res, err := analyzePrompt(input, *encoding, profilePtr)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		return 0
	}

	fmt.Fprintln(stdout, cliText("Babel Analyze 压缩潜力诊断 (0 LLM / 0 API Key)", "Babel Analyze Prompt Diagnostics (0 LLM / 0 API Key)"))
	fmt.Fprintf(stdout, cliText(
		"  文本规模: %d tok [%s/%s] · %d 字符 · %d 行 · 语言 %s\n",
		"  Size:      %d tok [%s/%s] · %d chars · %d lines · lang %s\n",
	), res.OriginalTokens, res.MeasurementEncoding, res.MeasurementKind, res.OriginalChars, res.Lines, res.Language)
	jsonExtra := ""
	if res.JSONTokens > 0 {
		jsonExtra = fmt.Sprintf(cliText("，含 JSON %d tok (%.1f%%)", ", incl. JSON %d tok (%.1f%%)"), res.JSONTokens, res.JSONRatio*100)
	}
	fmt.Fprintf(stdout, cliText(
		"  结构构成: 受保护字面量 %d tok (%.1f%%%s) | 可压缩散文 %d tok\n",
		"  Structure: protected literals %d tok (%.1f%%%s) | compressible prose %d tok\n",
	), res.ProtectedTokens, res.ProtectedRatio*100, jsonExtra, res.ProseTokens)
	if res.LocalFastChanged {
		fmt.Fprintf(stdout, cliText(
			"  本地无损: %d -> %d tok (确定性节省 %d tok, -%.1f%%)\n",
			"  Local:     %d -> %d tok (deterministic savings %d tok, -%.1f%%)\n",
		), res.OriginalTokens, res.LocalFastTokens, res.LocalFastSavedTokens, res.LocalFastSavedPct)
	} else {
		fmt.Fprintln(stdout, cliText(
			"  本地无损: 0 tok（无冗余空白、注释或未紧凑 JSON）",
			"  Local:     0 tok (no redundant whitespace, comments, or unminified JSON)",
		))
	}
	fmt.Fprintf(stdout, cliText("  推荐策略: %s\n", "  Strategy:  %s\n"), res.RecommendedStrategy)
	for _, r := range res.Reasons {
		fmt.Fprintf(stdout, "    - %s\n", r)
	}
	if res.EstimatedBreakEvenTurns > 0 {
		fmt.Fprintf(stdout, cliText(
			"  预估回本: 约 %d 轮复用 (%s)\n",
			"  BreakEven: ~%d reused turn(s) (%s)\n",
		), res.EstimatedBreakEvenTurns, res.BreakEvenBasis)
	} else {
		fmt.Fprintf(stdout, cliText(
			"  预估回本: 0 轮 (%s)\n",
			"  BreakEven: 0 turns (%s)\n",
		), res.BreakEvenBasis)
	}
	if len(res.SuggestedDomains) > 0 {
		var tags []string
		var names []string
		for _, d := range res.SuggestedDomains {
			tags = append(tags, fmt.Sprintf("%s(score=%d)", d.Name, d.Score))
			names = append(names, d.Name)
		}
		fmt.Fprintf(stdout, cliText(
			"  推荐领域: %s (可传 -domains %s 或 -domains auto)\n",
			"  Domains:   %s (pass -domains %s or -domains auto)\n",
		), strings.Join(tags, ", "), strings.Join(names, ","))
	} else {
		fmt.Fprintln(stdout, cliText(
			"  推荐领域: common（基础公共逻辑）",
			"  Domains:   common (base domain pack)",
		))
	}
	return 0
}
