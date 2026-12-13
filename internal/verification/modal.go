package verification

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Constraint guards reject explicit conflicts for the same lexical action.
// Unmatched or reordered clauses remain unknown and must be compared by the
// model; a local non-failure never proves that a constraint was preserved.

type constraintClause struct {
	Kind, Body, Marker, Scope string
	ScopeKnown                bool
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func matchFoldedWords2(s, w1, w2 string) bool {
	if !hasASCIIFoldAt(s, 0, w1) {
		return false
	}
	i := len(w1)
	if i >= len(s) || !isASCIIWhitespace(s[i]) {
		return false
	}
	for i < len(s) && isASCIIWhitespace(s[i]) {
		i++
	}
	return len(s)-i == len(w2) && hasASCIIFoldAt(s, i, w2)
}

func matchFoldedWords3(s, w1, w2, w3 string) bool {
	if !hasASCIIFoldAt(s, 0, w1) {
		return false
	}
	i := len(w1)
	if i >= len(s) || !isASCIIWhitespace(s[i]) {
		return false
	}
	for i < len(s) && isASCIIWhitespace(s[i]) {
		i++
	}
	if !hasASCIIFoldAt(s, i, w2) {
		return false
	}
	i += len(w2)
	if i >= len(s) || !isASCIIWhitespace(s[i]) {
		return false
	}
	for i < len(s) && isASCIIWhitespace(s[i]) {
		i++
	}
	return len(s)-i == len(w3) && hasASCIIFoldAt(s, i, w3)
}

func constraintKind(marker string) string {
	if marker == "" {
		return "factual_negation"
	}
	if marker[0] < utf8.RuneSelf {
		start, end := 0, len(marker)
		for start < end && isASCIIWhitespace(marker[start]) {
			start++
		}
		for end > start && isASCIIWhitespace(marker[end-1]) {
			end--
		}
		m := marker[start:end]
		if m == "" {
			return "factual_negation"
		}
		switch m[0] | 0x20 {
		case 'c':
			if len(m) == 6 && hasASCIIFoldAt(m, 0, "cannot") {
				return "ambiguous"
			}
		case 'm':
			if len(m) == 4 && hasASCIIFoldAt(m, 0, "must") {
				return "obligation"
			}
			if len(m) == 3 && hasASCIIFoldAt(m, 0, "may") {
				return "permission"
			}
			if matchFoldedWords2(m, "must", "not") {
				return "prohibition"
			}
			if matchFoldedWords2(m, "may", "not") {
				return "ambiguous"
			}
		case 'n':
			if len(m) == 3 && hasASCIIFoldAt(m, 0, "not") {
				return "ambiguous"
			}
			if len(m) == 2 && hasASCIIFoldAt(m, 0, "no") {
				return "ambiguous"
			}
			if len(m) == 5 && hasASCIIFoldAt(m, 0, "never") {
				return "prohibition"
			}
			if matchFoldedWords3(m, "not", "required", "to") {
				return "exemption"
			}
		case 's':
			if len(m) == 5 && hasASCIIFoldAt(m, 0, "shall") {
				return "obligation"
			}
			if len(m) == 6 && hasASCIIFoldAt(m, 0, "should") {
				return "recommendation"
			}
			if matchFoldedWords2(m, "shall", "not") {
				return "prohibition"
			}
			if matchFoldedWords2(m, "should", "not") {
				return "negative_recommendation"
			}
		}
		return "factual_negation"
	}
	switch marker {
	case "不", "未", "未经":
		// Bare negation can be a statement, an imperative or part of a modal
		// phrase. Do not call "do not X" -> "MUST NOT X" a factual conflict.
		// A prerequisite such as 未经审批 is not a standalone action either.
		// Contextual comparison must still decide scope and modal equivalence.
		return "ambiguous"
	case "不允许", "不可以", "禁止", "不得", "严禁", "绝不", "不能", "不可":
		return "prohibition"
	case "必须", "务必", "应当", "须", "不得不", "不能不":
		return "obligation"
	case "允许", "可以", "仅可", "才可":
		return "permission"
	case "建议":
		return "recommendation"
	case "无需", "无须", "不必":
		return "exemption"
	default:
		return "factual_negation"
	}
}

func normalizeClause(s string) string {
	if s == "" {
		return ""
	}
	var stack [128]byte
	buf := stack[:0]
	if len(s) > len(stack) {
		buf = make([]byte, 0, len(s))
	}
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			i++
			switch b {
			case ' ', '\t', '\n', '\r', '\v', '\f', '`', '"', '\'', ':', '(', ')', '[', ']':
				continue
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			buf = append(buf, b)
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		i += w
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '：', '（', '）', '【', '】':
			continue
		}
		lr := unicode.ToLower(r)
		if lr < utf8.RuneSelf {
			buf = append(buf, byte(lr))
		} else {
			buf = utf8.AppendRune(buf, lr)
		}
	}
	// Trim leading/trailing "，,。.;；、&∧ " identically to strings.Trim.
	start := 0
	for start < len(buf) {
		r, w := utf8.DecodeRune(buf[start:])
		if !isClauseTrimRune(r) {
			break
		}
		start += w
	}
	end := len(buf)
	for end > start {
		r, w := utf8.DecodeLastRune(buf[start:end])
		if !isClauseTrimRune(r) {
			break
		}
		end -= w
	}
	if start >= end {
		return ""
	}
	return string(buf[start:end])
}

func isClauseTrimRune(r rune) bool {
	switch r {
	case '，', ',', '。', '.', ';', '；', '、', '&', '∧', ' ':
		return true
	}
	return false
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
	return ContainsASCIIFold(rawBody, "and") || ContainsASCIIFold(rawBody, "or")
}

func appendCoordinatedModalItems(dst []string, rawBody string) []string {
	if !mightHaveCoordinatedModal(rawBody) {
		return nil
	}
	segStart := 0
	found := false
	for i := 0; i < len(rawBody); {
		b := rawBody[i]
		if b < utf8.RuneSelf {
			if b == '|' || b == '/' {
				dst = append(dst, rawBody[segStart:i])
				i++
				segStart = i
				found = true
				continue
			}
			if isRE2Space(b) {
				j := i + 1
				for j < len(rawBody) && isRE2Space(rawBody[j]) {
					j++
				}
				wordLen := 0
				if hasASCIIFoldAt(rawBody, j, "and") {
					wordLen = 3
				} else if hasASCIIFoldAt(rawBody, j, "or") {
					wordLen = 2
				}
				if wordLen > 0 && j+wordLen < len(rawBody) && isRE2Space(rawBody[j+wordLen]) {
					k := j + wordLen + 1
					for k < len(rawBody) && isRE2Space(rawBody[k]) {
						k++
					}
					dst = append(dst, rawBody[segStart:i])
					i = k
					segStart = k
					found = true
					continue
				}
				i = j
				continue
			}
			i++
			continue
		}
		switch b {
		case 0xE3: // 、 = E3 80 81
			if strings.HasPrefix(rawBody[i:], "、") {
				dst = append(dst, rawBody[segStart:i])
				i += len("、")
				segStart = i
				found = true
				continue
			}
		case 0xE4: // 以 = E4 BB A5
			if strings.HasPrefix(rawBody[i:], "以及") {
				dst = append(dst, rawBody[segStart:i])
				i += len("以及")
				segStart = i
				found = true
				continue
			}
		case 0xE5: // 和 = E5 92 8C, 及 = E5 8F 8A
			if strings.HasPrefix(rawBody[i:], "和") || strings.HasPrefix(rawBody[i:], "及") {
				dst = append(dst, rawBody[segStart:i])
				i += 3
				segStart = i
				found = true
				continue
			}
		case 0xE6: // 或 = E6 88 96
			if strings.HasPrefix(rawBody[i:], "或") {
				dst = append(dst, rawBody[segStart:i])
				i += len("或")
				segStart = i
				found = true
				continue
			}
		}
		_, w := utf8.DecodeRuneInString(rawBody[i:])
		i += w
	}
	if !found {
		return nil
	}
	dst = append(dst, rawBody[segStart:])
	return dst
}

func coordinatedModalItems(rawBody string) []string {
	return appendCoordinatedModalItems(nil, rawBody)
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
	var matchBuf [16]shortMatch
	matches := matchBuf[:0]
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

// scanConstraintMarkerAt returns the end byte offset (> i) if a constraint
// marker begins at byte i in s, or 0 otherwise. Semantics match
// constraintMarkerRegex identically (leftmost-first with RE2 \b and \s).
func scanConstraintMarkerAt(s string, i int) int {
	b := s[i]
	if b < utf8.RuneSelf {
		if !isASCIIIdentifier(b) || (i > 0 && isASCIIIdentifier(s[i-1])) {
			return 0
		}
		switch b | 0x20 {
		case 'c':
			if hasASCIIFoldAt(s, i, "cannot") && (i+6 == len(s) || !isASCIIIdentifier(s[i+6])) {
				return i + 6
			}
		case 'm':
			if hasASCIIFoldAt(s, i, "must") {
				j := i + 4
				if j == len(s) || !isASCIIIdentifier(s[j]) {
					if j < len(s) && isRE2Space(s[j]) {
						k := j + 1
						for k < len(s) && isRE2Space(s[k]) {
							k++
						}
						if hasASCIIFoldAt(s, k, "not") && (k+3 == len(s) || !isASCIIIdentifier(s[k+3])) {
							return k + 3
						}
					}
					return j
				}
			}
			if hasASCIIFoldAt(s, i, "may") {
				j := i + 3
				if j == len(s) || !isASCIIIdentifier(s[j]) {
					if j < len(s) && isRE2Space(s[j]) {
						k := j + 1
						for k < len(s) && isRE2Space(s[k]) {
							k++
						}
						if hasASCIIFoldAt(s, k, "not") && (k+3 == len(s) || !isASCIIIdentifier(s[k+3])) {
							return k + 3
						}
					}
					return j
				}
			}
		case 'n':
			if hasASCIIFoldAt(s, i, "never") && (i+5 == len(s) || !isASCIIIdentifier(s[i+5])) {
				return i + 5
			}
			if hasASCIIFoldAt(s, i, "not") {
				j := i + 3
				if j == len(s) || !isASCIIIdentifier(s[j]) {
					if j < len(s) && isRE2Space(s[j]) {
						k := j + 1
						for k < len(s) && isRE2Space(s[k]) {
							k++
						}
						if hasASCIIFoldAt(s, k, "required") && k+8 < len(s) && isRE2Space(s[k+8]) {
							m := k + 9
							for m < len(s) && isRE2Space(s[m]) {
								m++
							}
							if hasASCIIFoldAt(s, m, "to") && (m+2 == len(s) || !isASCIIIdentifier(s[m+2])) {
								return m + 2
							}
						}
					}
					return j
				}
			}
			if hasASCIIFoldAt(s, i, "no") && (i+2 == len(s) || !isASCIIIdentifier(s[i+2])) {
				return i + 2
			}
		case 's':
			if hasASCIIFoldAt(s, i, "shall") {
				j := i + 5
				if j == len(s) || !isASCIIIdentifier(s[j]) {
					if j < len(s) && isRE2Space(s[j]) {
						k := j + 1
						for k < len(s) && isRE2Space(s[k]) {
							k++
						}
						if hasASCIIFoldAt(s, k, "not") && (k+3 == len(s) || !isASCIIIdentifier(s[k+3])) {
							return k + 3
						}
					}
					return j
				}
			}
			if hasASCIIFoldAt(s, i, "should") {
				j := i + 6
				if j == len(s) || !isASCIIIdentifier(s[j]) {
					if j < len(s) && isRE2Space(s[j]) {
						k := j + 1
						for k < len(s) && isRE2Space(s[k]) {
							k++
						}
						if hasASCIIFoldAt(s, k, "not") && (k+3 == len(s) || !isASCIIIdentifier(s[k+3])) {
							return k + 3
						}
					}
					return j
				}
			}
		}
		return 0
	}

	switch b {
	case 0xE4: // 不, 严, 仅
		rest := s[i:]
		if strings.HasPrefix(rest, "不") {
			switch {
			case strings.HasPrefix(rest, "不得不"), strings.HasPrefix(rest, "不能不"),
				strings.HasPrefix(rest, "不允许"), strings.HasPrefix(rest, "不可以"):
				return i + 9
			case strings.HasPrefix(rest, "不得"), strings.HasPrefix(rest, "不能"),
				strings.HasPrefix(rest, "不可"), strings.HasPrefix(rest, "不必"):
				return i + 6
			default:
				return i + 3
			}
		}
		if strings.HasPrefix(rest, "严禁") || strings.HasPrefix(rest, "仅可") {
			return i + 6
		}
	case 0xE5: // 允, 务, 可, 尚, 应, 建, 必
		rest := s[i:]
		if strings.HasPrefix(rest, "必须") || strings.HasPrefix(rest, "务必") ||
			strings.HasPrefix(rest, "应当") || strings.HasPrefix(rest, "建议") ||
			strings.HasPrefix(rest, "允许") || strings.HasPrefix(rest, "可以") ||
			strings.HasPrefix(rest, "尚未") {
			return i + 6
		}
	case 0xE6: // 才, 无, 未
		rest := s[i:]
		if strings.HasPrefix(rest, "未") {
			if strings.HasPrefix(rest, "未经") || strings.HasPrefix(rest, "未曾") {
				return i + 6
			}
			return i + 3
		}
		if strings.HasPrefix(rest, "无需") || strings.HasPrefix(rest, "无须") || strings.HasPrefix(rest, "才可") {
			return i + 6
		}
	case 0xE7: // 禁, 绝
		rest := s[i:]
		if strings.HasPrefix(rest, "禁止") || strings.HasPrefix(rest, "绝不") {
			return i + 6
		}
	case 0xE9: // 须
		if strings.HasPrefix(s[i:], "须") {
			return i + 3
		}
	}
	return 0
}

// appendConstraintMarkerMatches appends [start, end] byte offsets for all
// constraint markers in s up to limit (or unlimited if limit < 0).
func appendConstraintMarkerMatches(dst [][2]int, s string, limit int) [][2]int {
	if s == "" || limit == 0 {
		return dst
	}
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if isASCIIIdentifier(b) {
				if end := scanConstraintMarkerAt(s, i); end > 0 {
					dst = append(dst, [2]int{i, end})
					if limit > 0 && len(dst) >= limit {
						return dst
					}
					i = end
					continue
				}
				// Word boundary \b cannot match inside an ASCII identifier run.
				for i < len(s) && s[i] < utf8.RuneSelf && isASCIIIdentifier(s[i]) {
					i++
				}
				continue
			}
			i++
			continue
		}
		if end := scanConstraintMarkerAt(s, i); end > 0 {
			dst = append(dst, [2]int{i, end})
			if limit > 0 && len(dst) >= limit {
				return dst
			}
			i = end
			continue
		}
		// Advance past non-matching UTF-8 rune without touching continuation bytes.
		if i+2 < len(s) && b >= 0xE0 && b <= 0xEF && s[i+1]&0xC0 == 0x80 && s[i+2]&0xC0 == 0x80 {
			i += 3
		} else if i+1 < len(s) && b >= 0xC2 && b <= 0xDF && s[i+1]&0xC0 == 0x80 {
			i += 2
		} else if i+3 < len(s) && b >= 0xF0 && b <= 0xF4 && s[i+1]&0xC0 == 0x80 && s[i+2]&0xC0 == 0x80 && s[i+3]&0xC0 == 0x80 {
			i += 4
		} else {
			i++
		}
	}
	return dst
}

// hasDisqualifyingConstraintMarker reports whether s contains any constraint
// marker whose kind negates/qualifies an adjacent numeric comparison.
func hasDisqualifyingConstraintMarker(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if isASCIIIdentifier(b) {
				if end := scanConstraintMarkerAt(s, i); end > 0 {
					switch constraintKind(s[i:end]) {
					case "prohibition", "factual_negation", "negative_recommendation", "exemption", "ambiguous":
						return true
					}
					i = end
					continue
				}
				for i < len(s) && s[i] < utf8.RuneSelf && isASCIIIdentifier(s[i]) {
					i++
				}
				continue
			}
			i++
			continue
		}
		if end := scanConstraintMarkerAt(s, i); end > 0 {
			switch constraintKind(s[i:end]) {
			case "prohibition", "factual_negation", "negative_recommendation", "exemption", "ambiguous":
				return true
			}
			i = end
			continue
		}
		if i+2 < len(s) && b >= 0xE0 && b <= 0xEF && s[i+1]&0xC0 == 0x80 && s[i+2]&0xC0 == 0x80 {
			i += 3
		} else if i+1 < len(s) && b >= 0xC2 && b <= 0xDF && s[i+1]&0xC0 == 0x80 {
			i += 2
		} else if i+3 < len(s) && b >= 0xF0 && b <= 0xF4 && s[i+1]&0xC0 == 0x80 && s[i+2]&0xC0 == 0x80 && s[i+3]&0xC0 == 0x80 {
			i += 4
		} else {
			i++
		}
	}
	return false
}

func isEmbeddedModifierMatch(s string, start, end int) bool {
	marker := s[start:end]
	if marker != "不" && marker != "未" && marker != "不可" {
		return false
	}
	if start <= 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:start])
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
	var matchBuf [64][2]int
	matches := appendConstraintMarkerMatches(matchBuf[:0], s, maxConstraintClauses)
	var clauses []constraintClause
	if len(matches) > 0 {
		clauses = make([]constraintClause, 0, len(matches))
	}
	var coordBuf [8]string
	for i, loc := range matches {
		if len(clauses) >= maxConstraintClauses {
			break
		}
		end := len(s)
		for k := i + 1; k < len(matches); k++ {
			if !isEmbeddedModifierMatch(s, matches[k][0], matches[k][1]) {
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
			for _, part := range appendCoordinatedModalItems(coordBuf[:0], rawBody) {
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
