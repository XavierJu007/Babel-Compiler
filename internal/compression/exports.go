package compression

import "regexp"

// Exported production thresholds shared by proxy, compiler, and offline benchmarks.
const (
	AutoMinLLMRunes           = autoMinLLMRunes
	AutoMinLLMTokens          = autoMinLLMTokens
	MaxInlineJSONSpanBytes    = maxInlineJSONSpanBytes
	MaxJSONScanDepth          = maxJSONScanDepth
	MaxSchemaTraversalDepth   = maxSchemaTraversalDepth
	MinToolResultDistillRunes = minToolResultDistillRunes
)

// Exported regexes and JSON Schema pruning lookup tables retained for proxy and parity tests.
var (
	LocalHRRuleRE               = localHRRuleRE
	LocalListPrefixRE           = localListPrefixRE
	SchemaChildMapKeys          = schemaChildMapKeys
	SchemaChildListKeys         = schemaChildListKeys
	PrunableFalseBoolSchemaKeys = prunableFalseBoolSchemaKeys
	PrunableEmptyMapSchemaKeys  = prunableEmptyMapSchemaKeys
	PrunableZeroIntSchemaKeys   = prunableZeroIntSchemaKeys
)

var _ *regexp.Regexp = LocalHRRuleRE

// LocalCompressDeterministic runs <1ms zero-LLM, verification-guarded lossless local
// compression (pure/inline JSON compaction, YAML frontmatter & code-block preservation,
// Markdown table/ATX/list/whitespace compaction, and safe boilerplate trimming).
// If countTokens is nil, CountTokensHeuristic is used.
func LocalCompressDeterministic(original string, countTokens TokenCounterFunc, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	return localCompressDeterministic(original, countTokens, requiredKeywords)
}

// LocalCompressDeterministicWithPrecomputed runs LocalCompressDeterministic reusing
// precomputed token count, protection mask, YAML frontmatter offset, and JSON spans.
func LocalCompressDeterministicWithPrecomputed(original string, countTokens TokenCounterFunc, requiredKeywords []string, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (compressed string, origTok, compTok int, changed bool) {
	return localCompressDeterministicWithPrecomputed(original, countTokens, requiredKeywords, preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans)
}

// LocalCompressText runs LocalCompressDeterministic with no required-keyword filter and
// returns the compressed text when tokens strictly decrease, or original unchanged.
func LocalCompressText(original string, countTokens TokenCounterFunc) string {
	comp, _, _, changed := localCompressDeterministic(original, countTokens, nil)
	if changed {
		return comp
	}
	return original
}

// LocalCompressToolResult losslessly compacts tool/function outputs without LLM calls:
// strips ANSI CSI/OSC escapes, collapses CR progress frames, compacts embedded JSON,
// shortens decorative banners, folds repeated diagnostic lines, compacts wide aligned
// columns, and applies LocalCompressDeterministic under verification invariants.
func LocalCompressToolResult(original string, countTokens TokenCounterFunc, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	return localCompressToolResult(original, countTokens, requiredKeywords)
}

// DistillToolResultDeterministic performs <1ms structural distillation of oversized
// historical tool outputs (>=2000 runes) enforcing production savings gates
// (>=40% in "epoch" mode, >=25% in "aggressive" mode).
func DistillToolResultDeterministic(original, mode string, countTokens TokenCounterFunc) (distilled string, origTok, compTok int, changed bool) {
	return distillToolResultDeterministic(original, mode, countTokens)
}

// DistillToolResultWithOptions performs structural tool-output distillation with
// caller-configured mode, minimum rune floor, and savings ratio cap.
func DistillToolResultWithOptions(original string, countTokens TokenCounterFunc, opts DistillOptions) (distilled string, origTok, compTok int, changed bool) {
	return distillToolResultWithOptions(original, countTokens, opts)
}

// DistillToolOutput executes Babel's shared two-stage deterministic tool-output kernel:
// structural distillation (JSON, unified git diff, directory listings, grep, source code,
// test runners, NDJSON, stack traces, columnar/Markdown tables, compiler diagnostics,
// BuildKit/Docker/Terraform/Pulumi, base64 data URIs) followed by lossless
// LocalCompressToolResult fallback when distillation does not apply or does not save tokens.
func DistillToolOutput(original string, countTokens TokenCounterFunc, requiredKeywords []string) (out string, origTok, compTok int, changed, distilled bool) {
	return distillToolOutput(original, countTokens, requiredKeywords)
}

// LocalCompactToolDescription losslessly compacts tool schema description text while
// preserving code blocks, inline backticks, and deterministic literal/numeric invariants.
func LocalCompactToolDescription(desc string) (string, bool) {
	return localCompactToolDescription(desc)
}

// HasPrunableJSONSchema reports whether schema contains zero-semantics boilerplate keys.
func HasPrunableJSONSchema(schema map[string]any) bool {
	return hasPrunableJSONSchema(schema)
}

// HasPrunableJSONSchemaWithOptions reports whether schema contains prunable keys or compactable descriptions.
func HasPrunableJSONSchemaWithOptions(schema map[string]any, compactDescs bool) bool {
	return hasPrunableJSONSchemaWithOptions(schema, compactDescs)
}

// CompactJSONSchemaLossless prunes zero-semantics schema boilerplate in place.
func CompactJSONSchemaLossless(schema map[string]any) bool {
	return compactJSONSchemaLossless(schema)
}

// CompactJSONSchemaLosslessWithOptions prunes zero-semantics schema boilerplate and optionally compacts descriptions.
func CompactJSONSchemaLosslessWithOptions(schema map[string]any, compactDescs bool) bool {
	return compactJSONSchemaLosslessWithOptions(schema, compactDescs)
}

// NormalizeCompileStrategy normalizes strategy aliases ("local_fast" -> "local").
func NormalizeCompileStrategy(raw string) string { return normalizeCompileStrategy(raw) }

// ValidateCompileStrategy validates a compile strategy string.
func ValidateCompileStrategy(raw string) error { return validateCompileStrategy(raw) }

// Protection-mask, JSON-scanning, and line-level formatting primitives shared with babel-go.
func BuildLocalProtectionMask(text string) []bool { return buildLocalProtectionMask(text) }
func BuildLocalProtectionAndCodeMasks(text string, wantCodeMask bool) (mask, codeMask []bool, fmEnd int) {
	return buildLocalProtectionAndCodeMasks(text, wantCodeMask)
}
func FrontmatterEndOffset(text string) int             { return frontmatterEndOffset(text) }
func HasMarkdownIndentedCodePrefix(line string) bool   { return hasMarkdownIndentedCodePrefix(line) }
func IsUnmaskedRange(mask []bool, start, end int) bool { return isUnmaskedRange(mask, start, end) }

func CompactInlineJSONSpans(text string) string { return compactInlineJSONSpans(text) }
func CompactInlineJSONSpansWithMask(text string) (string, []bool, bool) {
	return compactInlineJSONSpansWithMask(text)
}
func CompactInlineJSONSpansFromPrecomputed(text string, skipMask []bool, spans [][2]int) (string, []bool, bool) {
	return compactInlineJSONSpansFromPrecomputed(text, skipMask, spans)
}
func CompactEmbeddedJSONBlocks(text string) string { return compactEmbeddedJSONBlocks(text) }
func CompactMarkdownTableLine(line string, lineMask []bool) string {
	return compactMarkdownTableLine(line, lineMask)
}
func CompactWideAlignedColumns(text string) string { return compactWideAlignedColumns(text) }
func CompactWideSpacesInLine(line string, lineCodeMask []bool) (string, bool) {
	return compactWideSpacesInLine(line, lineCodeMask)
}
func CollapseUnmaskedInlineSpacesWithMask(line string, lineMask []bool) (string, []bool) {
	return collapseUnmaskedInlineSpacesWithMask(line, lineMask)
}
func CollapseRepeatedToolLines(text string) string { return collapseRepeatedToolLines(text) }
func StripUnmaskedBoilerplatePass(line string, lineMask []bool) (string, []bool, bool) {
	return stripUnmaskedBoilerplatePass(line, lineMask)
}
func StripUnmaskedBoilerplateWithMask(line string, lineMask []bool) (string, []bool) {
	return stripUnmaskedBoilerplateWithMask(line, lineMask)
}
func ResolveTerminalCRProgress(text string) string { return resolveTerminalCRProgress(text) }

func JSONDocScanBudget(textLen int) int                      { return jsonDocScanBudget(textLen) }
func ScanBalancedJSONEnd(text string, start int) (int, bool) { return scanBalancedJSONEnd(text, start) }
func ScanBalancedJSONEndBudget(text string, start, maxSteps int) (int, int, bool) {
	return scanBalancedJSONEndBudget(text, start, maxSteps)
}
func ScanBalancedJSONEndBudgetDepth(text string, start, maxSteps int) (int, int, bool, bool) {
	return scanBalancedJSONEndBudgetDepth(text, start, maxSteps)
}
func ScanBalancedJSONEndBudgetStatusEx(text string, start, maxSteps int) (int, int, bool, bool, bool) {
	return scanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
}
func HasRequiredKeywordsFold(text string, requiredKeywords []string) bool {
	return hasRequiredKeywordsFold(text, requiredKeywords)
}
func IsAllASCIIDigits(s string) bool { return isAllASCIIDigits(s) }
func IsJSONZeroInt(v any) bool       { return isJSONZeroInt(v) }

// Specialized tool-output distiller primitives.
func LooksLikeGitDiff(cleaned string) bool      { return looksLikeGitDiff(cleaned) }
func DistillGitDiffLines(lines []string) string { return distillGitDiffLines(lines) }
func LooksLikeDirListing(cleaned string) bool   { return looksLikeDirListing(cleaned) }
func DistillDirListingLines(lines []string, origRunes int) string {
	return distillDirListingLines(lines, origRunes)
}
func TreeIndentCols(prefix string) int { return treeIndentCols(prefix) }
func IsTreeLineAtDepthOrMore(line string, minCols int) bool {
	return isTreeLineAtDepthOrMore(line, minCols)
}
func LooksLikeGrepOutput(cleaned string) bool     { return looksLikeGrepOutput(cleaned) }
func LooksLikeCodeToolOutput(cleaned string) bool { return looksLikeCodeToolOutput(cleaned) }
func DistillToolResultCode(lines []string, origRunes int) string {
	return distillToolResultCode(lines, origRunes)
}
func LooksLikeBuildKitOrInfraPlan(cleaned string) bool { return looksLikeBuildKitOrInfraPlan(cleaned) }
func HasFoldableBase64DataURI(cleaned string) bool     { return hasFoldableBase64DataURI(cleaned) }
func FoldOversizedBase64DataURIs(text string) (folded string, count int, omittedChars int) {
	return foldOversizedBase64DataURIs(text)
}
func DistillNDJSONRun(lines []string) ([]string, int) { return distillNDJSONRun(lines) }
func FoldStackTracesInLines(lines []string) ([]string, int) {
	return foldStackTracesInLines(lines)
}
func FoldCompilerDiagsAndRepeats(lines []string) ([]string, int) {
	return foldCompilerDiagsAndRepeats(lines)
}
func IsPytestPassLine(line string) bool { return isPytestPassLine(line) }
