package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// All deterministic numeric guards live in internal/verification.
const maxNumericWindowBytes = verification.MaxNumericWindowBytes

type numberOccurrence = verification.NumberOccurrence

func isRE2Space(b byte) bool                     { return verification.IsRE2Space(b) }
func isASCIIIdentifier(b byte) bool              { return verification.IsASCIIIdentifier(b) }
func toLowerASCIIFast(s string) string           { return verification.ToLowerASCIIFast(s) }
func hasASCIIDigit(s string) bool                { return verification.HasASCIIDigit(s) }
func hasPotentialNumberedOutline(t string) bool  { return verification.HasPotentialNumberedOutline(t) }
func numberOccurrences(s string) []numberOccurrence { return verification.NumberOccurrences(s) }
func numberOccurrencesWithMask(s string, maskPtr *[]bool) []numberOccurrence {
	return verification.NumberOccurrencesWithMask(s, maskPtr)
}
func appendStandaloneNumberSpans(dst [][2]int, s string) [][2]int {
	return verification.AppendStandaloneNumberSpans(dst, s)
}
func extractStandaloneNumbers(s string) []string { return verification.ExtractStandaloneNumbers(s) }
func adjacentNumberSubject(prefix, op string) string {
	return verification.AdjacentNumberSubject(prefix, op)
}
func adjacentNumberSubjectWithLoc(prefix, op string, opStart int) string {
	return verification.AdjacentNumberSubjectWithLoc(prefix, op, opStart)
}
func adjacentNumberOperator(before, after string) string {
	return verification.AdjacentNumberOperator(before, after)
}
func normalizeNumberOperator(op string) string   { return verification.NormalizeNumberOperator(op) }
func reverseNumberOperator(op string) string     { return verification.ReverseNumberOperator(op) }
func numberNegationUncertain(prefix string) bool { return verification.NumberNegationUncertain(prefix) }
func normalizeNumberUnit(unit string) string     { return verification.NormalizeNumberUnit(unit) }
