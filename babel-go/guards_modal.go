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
var constraintMarkerRegex = regexp.MustCompile(`(?i)\b(?:must\s+not|shall\s+not|should\s+not|may\s+not|not\s+required\s+to|must|shall|should|may|cannot|never|not|no)\b|不得不|不能不|不允许|不可以|禁止|不得|严禁|绝不|不能|不可|无需|不必|必须|务必|应当|须|建议|允许|可以|仅可|才可|尚未|未经|未曾|未|不`)

type constraintClause struct {
	Kind, Body, Marker, Scope string
	ScopeKnown                bool
}

func constraintKind(marker string) string {
	m := strings.ToLower(strings.Join(strings.Fields(marker), " "))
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
	case "not required to", "无需", "不必":
		return "exemption"
	default:
		return "factual_negation"
	}
}

func normalizeClause(s string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(s) {
		if !unicode.IsSpace(r) && !strings.ContainsRune("`\"'：:()（）[]【】", r) {
			out.WriteRune(r)
		}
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

var coordinatedModalSplitRE = regexp.MustCompile(`(?i)[、|/]|以及|[和及]|\s+(?:and|or)\s+`)

func coordinatedModalItems(rawBody string) []string {
	parts := coordinatedModalSplitRE.Split(rawBody, -1)
	if len(parts) < 2 {
		return nil
	}
	return parts
}

func constraintClauses(s string) []constraintClause {
	matches := constraintMarkerRegex.FindAllStringIndex(s, -1)
	var clauses []constraintClause
	for i, loc := range matches {
		end := len(s)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		rawBody := s[loc[1]:end]
		if stop := strings.IndexAny(rawBody, "，,。;；\n\r！？"); stop >= 0 {
			rawBody = rawBody[:stop]
		}
		rawBody = strings.TrimSpace(rawBody)
		for _, suffix := range []string{"并且", "而且", "并", "且", "and", "or", "&", "∧"} {
			rawBody = strings.TrimSpace(strings.TrimSuffix(rawBody, suffix))
		}
		marker := s[loc[0]:loc[1]]
		kind := constraintKind(marker)
		body := normalizeClause(rawBody)
		if body != "" {
			// A matching action under a different local condition is not a proven
			// conflict. Mixed-language rewrites may express the original action
			// elsewhere; semantic comparison must decide these scoped cases.
			scope, known := localModalScope(s, loc[0])
			clauses = append(clauses, constraintClause{Kind: kind,
				Body: body, Marker: marker, Scope: scope, ScopeKnown: known})
			for _, part := range coordinatedModalItems(rawBody) {
				norm := normalizeClause(part)
				if norm != "" && norm != body && utf8.RuneCountInString(norm) >= 4 {
					clauses = append(clauses, constraintClause{Kind: kind,
						Body: norm, Marker: marker, Scope: scope, ScopeKnown: known})
				}
			}
		}
	}
	return clauses
}
