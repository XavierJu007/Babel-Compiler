package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// All deterministic literal, technical-token, and legend guards live in internal/verification.
var (
	technicalTokenRegex   = verification.TechnicalTokenRegex
	technicalHeaderRegex  = verification.TechnicalHeaderRegex
	technicalCLIFlagRegex = verification.TechnicalCLIFlagRegex
	techURLBodyChar       = verification.TechURLBodyChar
	techPathSegChar       = verification.TechPathSegChar
	techSchemeContChar    = verification.TechSchemeContChar
)

type codeLiteral struct {
	start, end int
	body       string
}

func isASCIIAlpha(b byte) bool                  { return verification.IsASCIIAlpha(b) }
func isASCIIDigit(b byte) bool                  { return verification.IsASCIIDigit(b) }
func isASCIIAlnum(b byte) bool                  { return verification.IsASCIIAlnum(b) }
func scanTechRelPath(s string, i int) (int, int) { return verification.ScanTechRelPath(s, i) }

func codeLiterals(s string) []codeLiteral {
	raw := verification.CodeLiterals(s)
	if len(raw) == 0 {
		return nil
	}
	out := make([]codeLiteral, len(raw))
	for i, c := range raw {
		out[i] = codeLiteral{start: c.Start, end: c.End, body: c.Body}
	}
	return out
}

func technicalTokens(s string) map[string]bool           { return verification.TechnicalTokens(s) }
func containsLiteral(s, literal string) bool             { return verification.ContainsLiteral(s, literal) }
func containsTechnicalToken(s, token string) bool        { return verification.ContainsTechnicalToken(s, token) }
func checkLiteralInvariants(orig, comp string) []string  { return verification.CheckLiteralInvariants(orig, comp) }
func hasNewlyAddedLegendHeader(orig, comp string) string { return verification.HasNewlyAddedLegendHeader(orig, comp) }
func hasASCIIFoldAt(s string, pos int, lowerNeedle string) bool {
	return verification.HasASCIIFoldAt(s, pos, lowerNeedle)
}

func checkDeterministicInvariants(orig, comp string, requiredKeywords []string) []string {
	return verification.CheckDeterministicInvariants(orig, comp, requiredKeywords)
}
