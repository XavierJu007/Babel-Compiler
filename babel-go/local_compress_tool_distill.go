package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

// All specialized tool-output distillers (git diff, ls/tree/find, test runners,
// columnar/Markdown tables, grep, Rust/ESLint diagnostics, BuildKit/Terraform/Pulumi,
// and base64 data URIs) live in internal/compression.
func looksLikeGitDiff(cleaned string) bool {
	return compression.LooksLikeGitDiff(cleaned)
}

func distillGitDiffLines(lines []string) string {
	return compression.DistillGitDiffLines(lines)
}

func treeIndentCols(prefix string) int {
	return compression.TreeIndentCols(prefix)
}

func isTreeLineAtDepthOrMore(line string, minCols int) bool {
	return compression.IsTreeLineAtDepthOrMore(line, minCols)
}

func distillDirListingLines(lines []string, origRunes int) string {
	return compression.DistillDirListingLines(lines, origRunes)
}

func isPytestPassLine(line string) bool {
	return compression.IsPytestPassLine(line)
}

func looksLikeGrepOutput(cleaned string) bool {
	return compression.LooksLikeGrepOutput(cleaned)
}

func looksLikeBuildKitOrInfraPlan(cleaned string) bool {
	return compression.LooksLikeBuildKitOrInfraPlan(cleaned)
}

func hasFoldableBase64DataURI(cleaned string) bool {
	return compression.HasFoldableBase64DataURI(cleaned)
}

func foldOversizedBase64DataURIs(text string) (folded string, count int, omittedChars int) {
	return compression.FoldOversizedBase64DataURIs(text)
}
