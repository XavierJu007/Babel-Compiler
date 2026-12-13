package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// All outline layout and structure guards live in internal/verification.
var outlineFenceRE = verification.OutlineFenceRE

func babelStructureIssues(original, candidate string) []string {
	return verification.BabelStructureIssues(original, candidate)
}

func inheritedOutlineTitles(original, candidate string) []string {
	return verification.InheritedOutlineTitles(original, candidate)
}

func structuralNumberSpans(text string) [][2]int {
	return verification.StructuralNumberSpans(text)
}

func outlineLiteralMask(text string) []bool {
	return verification.OutlineLiteralMask(text)
}

func outlineLiteralMaskWithCode(text string, wantCodeMask bool) ([]bool, []bool) {
	return verification.OutlineLiteralMaskWithCode(text, wantCodeMask)
}
