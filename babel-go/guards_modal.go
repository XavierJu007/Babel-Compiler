package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Constraint guards reject explicit conflicts for the same lexical action.
// Unmatched or reordered clauses remain unknown and must be compared by the
// model; a local non-failure never proves that a constraint was preserved.
var constraintMarkerRegex = regexp.MustCompile(`(?i)\b(?:must\s+not|shall\s+not|should\s+not|may\s+not|not\s+required\s+to|must|shall|should|may|cannot|never|not|no)\b|不得不|不能不|不允许|不可以|禁止|不得|严禁|绝不|不能|不可|无需|无须|不必|必须|务必|应当|须|建议|允许|可以|仅可|才可|尚未|未经|未曾|未|不`)

type constraintClause struct {
	Kind, Body, Marker, Scope string
	ScopeKnown                bool
}

func constraintKind(marker string) string {
	m := marker
	if len(marker) > 0 && marker[0] < utf8.RuneSelf {
		needsNorm := false
		for i := 0; i < len(marker); i++ {
			b := marker[i]
			if (b >= 'A' && b <= 'Z') || b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' {
				needsNorm = true
				break
			}
		}
		if needsNorm {
			m = strings.ToLower(strings.Join(strings.Fields(marker), " "))
		}
	}
	switch m {
	case "cannot", "may not", "not", "no", "不", "未", "未经":
		// Bare negation can be a statement, an imperative or part of a modal
		// phrase. Do not call "do not X" -> "MUST NOT X" a factual conflict.
		// A prerequisite such as 未经审批 is not a standalone action either.
		// Contextual comparison must still decide scope and modal equivalence.
		return "ambiguous"
	case "must not", "shall not", "never", "不允许", "不可以", "禁止", "不得", "严禁", "绝不", "不能", "不可":
		return "prohibition"
	case "must", "shall", "必须", "务必", "应当", "须", "不得不", "不能不":
		return "obligation"
	case "may", "允许", "可以", "仅可", "才可":
		return "permission"
	case "should", "建议":
		return "recommendation"
	case "should not":
		return "negative_recommendation"
	case "not required to", "无需", "无须", "不必":
		return "exemption"
	default:
		return "factual_negation"
	}
}

func normalizeClause(s string) string {
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
				continue
			}
			switch r {
			case '`', '"', '\'', ':', '(', ')', '[', ']':
				continue
			}
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			out.WriteByte(byte(r))
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '：', '（', '）', '【', '】':
			continue
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return strings.Trim(out.String(), "，,。.;；、&∧ ")
}

func localClausePrefix(s string) string {
	if boundary := strings.LastIndexAny(s, ",，;；。.!！?？\n\r"); boundary >= 0 {
		_, size := utf8.DecodeRuneInString(s[boundary:])
		return s[boundary+size:]
	}
	return s
}

func localModalScope(s string, position int) (string, bool) {
	prefix := s[:position]
	lineStart := strings.LastIndexAny(prefix, "\n\r") + 1
	linePrefix := prefix[lineStart:]
	scopeKnown := true
	if linePrefix != "" {
		first, _ := utf8.DecodeRuneInString(linePrefix)
		if unicode.IsSpace(first) || first >= '─' && first <= '╿' {
			scopeKnown = false // Indentation/tree branches may inherit a parent.
		}
	}
	if lineStart > 0 {
		previous := strings.TrimSpace(prefix[:lineStart])
		if strings.HasSuffix(previous, ":") || strings.HasSuffix(previous, "：") {
			scopeKnown = false
		}
	}
	// Keep preceding comma-separated conditions and actors. Treating every
	// comma as a fresh scope confuses different amount tiers with the same act.
	if boundary := strings.LastIndexAny(prefix, ";；。!！?？\n\r"); boundary >= 0 {
		_, width := utf8.DecodeRuneInString(prefix[boundary:])
		prefix = prefix[boundary+width:]
	}
	scopePrefix := strings.TrimRight(strings.TrimSpace(prefix), "→⇒ ")
	for strings.HasSuffix(scopePrefix, "->") {
		scopePrefix = strings.TrimSpace(strings.TrimSuffix(scopePrefix, "->"))
		scopePrefix = strings.TrimRight(scopePrefix, "→⇒ ")
	}
	return normalizeClause(scopePrefix), scopeKnown
}

var coordinatedModalSplitRE = regexp.MustCompile(`(?i)[、|/]|以及|[和及或]|\s+(?:and|or)\s+`)

func mightHaveCoordinatedModal(rawBody string) bool {
	if strings.ContainsAny(rawBody, "、|/和及或") {
		return true
	}
	hasSpace := false
	for i := 0; i < len(rawBody); i++ {
		if isRE2Space(rawBody[i]) {
			hasSpace = true
			break
		}
	}
	if !hasSpace {
		return false
	}
	return containsASCIIFold(rawBody, "and") || containsASCIIFold(rawBody, "or")
}

func coordinatedModalItems(rawBody string) []string {
	if !mightHaveCoordinatedModal(rawBody) {
		return nil
	}
	parts := coordinatedModalSplitRE.Split(rawBody, -1)
	if len(parts) < 2 {
		return nil
	}
	return parts
}

var shortProhibitCompounds = []string{
	"禁止", "禁用", "禁令", "禁区", "禁忌", "禁烟", "禁售", "禁闭", "禁言", "禁食", "禁毒", "禁赛", "禁运", "禁书", "禁词",
}

var shortExemptCompounds = []string{
	"免费", "免税", "免除", "免于", "免得", "免受", "免疫", "免职", "免责", "免签", "免单", "免息", "免押", "免邮",
	"免打扰", "免考", "免试", "免赔", "免罚", "免洗", "免拆", "免冠",
}

func isShortModalBoundaryBefore(s string, pos int) bool {
	if pos <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	return unicode.IsSpace(r) || strings.ContainsRune("，,。.;；!！?？:：→⇒|├└╰─━()（）[]【】、", r)
}

func isShortProhibitBoundaryBefore(s string, pos int) bool {
	if isShortModalBoundaryBefore(s, pos) {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	if unicode.Is(unicode.Han, r) {
		return !strings.ContainsRune("严封解违门查监囚幽宵海软党书报关开设定不无非自被禁", r)
	}
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func hasAnyPrefixString(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func startsWithCJKAction(s string) bool {
	trimmed := strings.TrimSpace(s)
	cjk := 0
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) {
			cjk++
			if cjk >= 2 {
				return true
			}
		} else {
			break
		}
	}
	return false
}

const (
	maxShortModalClauses    = 128
	maxShortModalSliceBytes = 256
	maxConstraintClauses    = 256
)

func boundedLocalModalScope(s string, pos int) (string, bool) {
	start := 0
	if pos > maxShortModalSliceBytes {
		start = pos - maxShortModalSliceBytes
		for start < pos && !utf8.RuneStart(s[start]) {
			start++
		}
	}
	return localModalScope(s[start:], pos-start)
}

func extractModalClauseBody(rawBody string) string {
	if stop := strings.IndexAny(rawBody, "，,。;；\n\r！？"); stop >= 0 {
		rawBody = rawBody[:stop]
	}
	rawBody = strings.TrimSpace(rawBody)
	if rawBody == "" {
		return ""
	}
	for _, suffix := range []string{"并且", "而且", "并", "且", "and", "or", "&", "∧"} {
		if strings.HasSuffix(rawBody, suffix) {
			rawBody = strings.TrimSpace(strings.TrimSuffix(rawBody, suffix))
		}
	}
	return rawBody
}

func appendShortModalClauses(s string, clauses []constraintClause) []constraintClause {
	return appendShortModalClausesCore(s, clauses, false)
}

func appendShortModalClausesCore(s string, clauses []constraintClause, includeDisable bool) []constraintClause {
	nextJin := strings.Index(s, "禁")
	nextMian := strings.Index(s, "免")
	if nextJin < 0 && nextMian < 0 {
		return clauses
	}
	type shortMatch struct {
		pos         int
		width       int
		kind        string
		marker      string
		requireCJK2 bool
	}
	const markerLen = 3 // len("禁") == len("免") == 3
	var matches []shortMatch
	for len(matches) < maxShortModalClauses && (nextJin >= 0 || nextMian >= 0) {
		var pos int
		var isJin bool
		if nextJin >= 0 && (nextMian < 0 || nextJin < nextMian) {
			pos = nextJin
			isJin = true
		} else {
			pos = nextMian
			isJin = false
		}
		if isJin {
			restFromMarker := s[pos:]
			if includeDisable && strings.HasPrefix(restFromMarker, "禁用") && isShortProhibitBoundaryBefore(s, pos) {
				matches = append(matches, shortMatch{pos: pos, width: len("禁用"), kind: "prohibition", marker: "禁用", requireCJK2: false})
			} else if isShortProhibitBoundaryBefore(s, pos) && !hasAnyPrefixString(restFromMarker, shortProhibitCompounds) {
				matches = append(matches, shortMatch{pos: pos, width: markerLen, kind: "prohibition", marker: "禁", requireCJK2: true})
			}
		} else if isShortModalBoundaryBefore(s, pos) {
			restFromMarker := s[pos:]
			if !hasAnyPrefixString(restFromMarker, shortExemptCompounds) {
				matches = append(matches, shortMatch{pos: pos, width: markerLen, kind: "exemption", marker: "免", requireCJK2: true})
			}
		}
		nextPos := pos + markerLen
		if isJin {
			if idx := strings.Index(s[nextPos:], "禁"); idx >= 0 {
				nextJin = nextPos + idx
			} else {
				nextJin = -1
			}
		} else {
			if idx := strings.Index(s[nextPos:], "免"); idx >= 0 {
				nextMian = nextPos + idx
			} else {
				nextMian = -1
			}
		}
	}
	for idx, m := range matches {
		bodyStart := m.pos + m.width
		bodyEnd := len(s)
		if idx+1 < len(matches) && matches[idx+1].pos < bodyEnd {
			bodyEnd = matches[idx+1].pos
		}
		if bodyStart+maxShortModalSliceBytes < bodyEnd {
			bodyEnd = bodyStart + maxShortModalSliceBytes
			for bodyEnd > bodyStart && !utf8.RuneStart(s[bodyEnd]) {
				bodyEnd--
			}
		}
		rawBody := extractModalClauseBody(s[bodyStart:bodyEnd])
		if m.requireCJK2 && !startsWithCJKAction(rawBody) {
			continue
		}
		body := normalizeClause(rawBody)
		if body == "" {
			continue
		}
		scope, known := boundedLocalModalScope(s, m.pos)
		clauses = append(clauses, constraintClause{
			Kind: m.kind, Body: body, Marker: m.marker, Scope: scope, ScopeKnown: known,
		})
	}
	return clauses
}

func mightHaveConstraintMarker(s string) bool {
	if s == "" {
		return false
	}
	hasNonASCII := false
	prevWord := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			hasNonASCII = true
			prevWord = false
			continue
		}
		curWord := isASCIIIdentifier(b)
		if !prevWord && curWord && i+1 < len(s) {
			c2 := s[i+1] | 0x20
			switch b | 0x20 {
			case 'm':
				if c2 == 'a' || c2 == 'u' {
					return true
				}
			case 's':
				if c2 == 'h' {
					return true
				}
			case 'c':
				if c2 == 'a' {
					return true
				}
			case 'n':
				if c2 == 'e' || c2 == 'o' {
					return true
				}
			}
		}
		prevWord = curWord
	}
	if !hasNonASCII {
		return false
	}
	return strings.Contains(s, "不") ||
		strings.Contains(s, "未") ||
		strings.Contains(s, "须") ||
		strings.Contains(s, "可") ||
		strings.Contains(s, "禁止") ||
		strings.Contains(s, "严禁") ||
		strings.Contains(s, "务必") ||
		strings.Contains(s, "应当") ||
		strings.Contains(s, "建议") ||
		strings.Contains(s, "允许") ||
		strings.Contains(s, "无需")
}

func isEmbeddedModifierMatch(s string, loc []int) bool {
	marker := s[loc[0]:loc[1]]
	if marker != "不" && marker != "未" && marker != "不可" {
		return false
	}
	if loc[0] <= 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:loc[0]])
	if unicode.IsSpace(r) || strings.ContainsRune("，,。.;；!！?？:：→⇒|├└╰─━()（）[]【】、&∧且并但而或及和也仍则就才", r) {
		return false
	}
	return unicode.Is(unicode.Han, r)
}

func constraintClauses(s string) []constraintClause {
	return constraintClausesCore(s, false)
}

func constraintClausesInvariant(s string) []constraintClause {
	return constraintClausesCore(s, true)
}

func constraintClausesCore(s string, includeDisable bool) []constraintClause {
	var matches [][]int
	if mightHaveConstraintMarker(s) {
		matches = constraintMarkerRegex.FindAllStringIndex(s, maxConstraintClauses)
	}
	clauses := make([]constraintClause, 0, len(matches))
	for i, loc := range matches {
		if len(clauses) >= maxConstraintClauses {
			break
		}
		end := len(s)
		for k := i + 1; k < len(matches); k++ {
			if !isEmbeddedModifierMatch(s, matches[k]) {
				end = matches[k][0]
				break
			}
		}
		if loc[1]+maxShortModalSliceBytes < end {
			end = loc[1] + maxShortModalSliceBytes
			for end > loc[1] && !utf8.RuneStart(s[end]) {
				end--
			}
		}
		rawBody := extractModalClauseBody(s[loc[1]:end])
		marker := s[loc[0]:loc[1]]
		kind := constraintKind(marker)
		body := normalizeClause(rawBody)
		if body != "" {
			// A matching action under a different local condition is not a proven
			// conflict. Mixed-language rewrites may express the original action
			// elsewhere; semantic comparison must decide these scoped cases.
			scope, known := boundedLocalModalScope(s, loc[0])
			clauses = append(clauses, constraintClause{Kind: kind,
				Body: body, Marker: marker, Scope: scope, ScopeKnown: known})
			for _, part := range coordinatedModalItems(rawBody) {
				if len(clauses) >= maxConstraintClauses {
					break
				}
				norm := normalizeClause(part)
				if norm != "" && norm != body && utf8.RuneCountInString(norm) >= 2 {
					clauses = append(clauses, constraintClause{Kind: kind,
						Body: norm, Marker: marker, Scope: scope, ScopeKnown: known})
				}
			}
		}
	}
	return appendShortModalClausesCore(s, clauses, includeDisable)
}
