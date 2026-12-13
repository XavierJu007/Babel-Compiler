package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// All deterministic modal constraint guards live in internal/verification.
const (
	maxConstraintClauses    = verification.MaxConstraintClauses
	maxShortModalSliceBytes = verification.MaxShortModalSliceBytes
	maxShortModalClauses    = verification.MaxShortModalClauses
)

type constraintClause = verification.ConstraintClause

func constraintKind(marker string) string          { return verification.ConstraintKind(marker) }
func normalizeClause(s string) string              { return verification.NormalizeClause(s) }
func localClausePrefix(s string) string            { return verification.LocalClausePrefix(s) }
func boundedLocalModalScope(s string, pos int) (string, bool) {
	return verification.BoundedLocalModalScope(s, pos)
}
func mightHaveCoordinatedModal(rawBody string) bool { return verification.MightHaveCoordinatedModal(rawBody) }
func coordinatedModalItems(rawBody string) []string { return verification.CoordinatedModalItems(rawBody) }
func extractModalClauseBody(rawBody string) string  { return verification.ExtractModalClauseBody(rawBody) }
func isEmbeddedModifierMatch(s string, start, end int) bool {
	return verification.IsEmbeddedModifierMatch(s, start, end)
}
func appendConstraintMarkerMatches(dst [][2]int, s string, limit int) [][2]int {
	return verification.AppendConstraintMarkerMatches(dst, s, limit)
}
func appendShortModalClausesCore(s string, clauses []constraintClause, includeDisable bool) []constraintClause {
	return verification.AppendShortModalClausesCore(s, clauses, includeDisable)
}
func constraintClauses(s string) []constraintClause          { return verification.ConstraintClauses(s) }
func constraintClausesInvariant(s string) []constraintClause { return verification.ConstraintClausesInvariant(s) }
