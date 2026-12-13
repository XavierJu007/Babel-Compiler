package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

// Core local deterministic compression, JSON Schema pruning, and tool-output
// distillation logic lives in internal/compression so production proxy paths
// and offline evaluation share the exact same kernel.
const (
	autoMinLLMRunes           = compression.AutoMinLLMRunes
	autoMinLLMTokens          = compression.AutoMinLLMTokens
	maxInlineJSONSpanBytes    = compression.MaxInlineJSONSpanBytes
	maxJSONScanDepth          = compression.MaxJSONScanDepth
	minToolResultDistillRunes = compression.MinToolResultDistillRunes
)

var (
	localHRRuleRE               = compression.LocalHRRuleRE
	localListPrefixRE           = compression.LocalListPrefixRE
	schemaChildMapKeys          = compression.SchemaChildMapKeys
	schemaChildListKeys         = compression.SchemaChildListKeys
	prunableFalseBoolSchemaKeys = compression.PrunableFalseBoolSchemaKeys
	prunableEmptyMapSchemaKeys  = compression.PrunableEmptyMapSchemaKeys
	prunableZeroIntSchemaKeys   = compression.PrunableZeroIntSchemaKeys
)

func tokenCounterForEncoding(encoding string) compression.TokenCounterFunc {
	return func(text string) (int, error) {
		c, err := measureTokens(text, encoding)
		if err != nil {
			return 0, err
		}
		return c.Tokens, nil
	}
}

func buildLocalProtectionMask(text string) []bool {
	return compression.BuildLocalProtectionMask(text)
}

func buildLocalProtectionAndCodeMasks(text string, wantCodeMask bool) (mask, codeMask []bool, fmEnd int) {
	return compression.BuildLocalProtectionAndCodeMasks(text, wantCodeMask)
}

func isUnmaskedRange(mask []bool, start, end int) bool {
	return compression.IsUnmaskedRange(mask, start, end)
}

func compactMarkdownTableLine(line string, lineMask []bool) string {
	return compression.CompactMarkdownTableLine(line, lineMask)
}

func frontmatterEndOffset(text string) int {
	return compression.FrontmatterEndOffset(text)
}

func stripUnmaskedBoilerplateWithMask(line string, lineMask []bool) (string, []bool) {
	return compression.StripUnmaskedBoilerplateWithMask(line, lineMask)
}

func stripUnmaskedBoilerplatePass(line string, lineMask []bool) (string, []bool, bool) {
	return compression.StripUnmaskedBoilerplatePass(line, lineMask)
}

func collapseUnmaskedInlineSpacesWithMask(line string, lineMask []bool) (string, []bool) {
	return compression.CollapseUnmaskedInlineSpacesWithMask(line, lineMask)
}

func compactInlineJSONSpans(text string) string {
	return compression.CompactInlineJSONSpans(text)
}

func compactInlineJSONSpansWithMask(text string) (string, []bool, bool) {
	return compression.CompactInlineJSONSpansWithMask(text)
}

func compactInlineJSONSpansFromPrecomputed(text string, skipMask []bool, spans [][2]int) (string, []bool, bool) {
	return compression.CompactInlineJSONSpansFromPrecomputed(text, skipMask, spans)
}

func hasRequiredKeywordsFold(text string, requiredKeywords []string) bool {
	return compression.HasRequiredKeywordsFold(text, requiredKeywords)
}

func localCompressDeterministic(original, encoding string, requiredKeywords []string) (compressed string, origTok, compTok int, changed bool) {
	return compression.LocalCompressDeterministic(original, tokenCounterForEncoding(encoding), requiredKeywords)
}

func localCompressDeterministicWithPrecomputed(original, encoding string, requiredKeywords []string, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (compressed string, origTok, compTok int, changed bool) {
	return compression.LocalCompressDeterministicWithPrecomputed(
		original, tokenCounterForEncoding(encoding), requiredKeywords,
		preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
	)
}

func hasMarkdownIndentedCodePrefix(line string) bool {
	return compression.HasMarkdownIndentedCodePrefix(line)
}

func resolveTerminalCRProgress(text string) string {
	return compression.ResolveTerminalCRProgress(text)
}

func jsonDocScanBudget(textLen int) int {
	return compression.JSONDocScanBudget(textLen)
}

func compactEmbeddedJSONBlocks(text string) string {
	return compression.CompactEmbeddedJSONBlocks(text)
}

func scanBalancedJSONEnd(text string, start int) (int, bool) {
	return compression.ScanBalancedJSONEnd(text, start)
}

func scanBalancedJSONEndBudget(text string, start, maxSteps int) (int, int, bool) {
	return compression.ScanBalancedJSONEndBudget(text, start, maxSteps)
}

func scanBalancedJSONEndBudgetDepth(text string, start, maxSteps int) (int, int, bool, bool) {
	return compression.ScanBalancedJSONEndBudgetDepth(text, start, maxSteps)
}

func scanBalancedJSONEndBudgetStatusEx(text string, start, maxSteps int) (int, int, bool, bool, bool) {
	return compression.ScanBalancedJSONEndBudgetStatusEx(text, start, maxSteps)
}

func compactWideSpacesInLine(line string, lineCodeMask []bool) (string, bool) {
	return compression.CompactWideSpacesInLine(line, lineCodeMask)
}

func compactWideAlignedColumns(text string) string {
	return compression.CompactWideAlignedColumns(text)
}

func collapseRepeatedToolLines(text string) string {
	return compression.CollapseRepeatedToolLines(text)
}

func localCompressToolResult(original, encoding string, requiredKeywords []string) (string, int, int, bool) {
	return compression.LocalCompressToolResult(original, tokenCounterForEncoding(encoding), requiredKeywords)
}

func isJSONZeroInt(v any) bool {
	return compression.IsJSONZeroInt(v)
}

func hasPrunableJSONSchema(schema map[string]any) bool {
	return compression.HasPrunableJSONSchema(schema)
}

func hasPrunableJSONSchemaWithOptions(schema map[string]any, compactDescs bool) bool {
	return compression.HasPrunableJSONSchemaWithOptions(schema, compactDescs)
}

func compactJSONSchemaLossless(schema map[string]any) bool {
	return compression.CompactJSONSchemaLossless(schema)
}

func compactJSONSchemaLosslessWithOptions(schema map[string]any, compactDescs bool) bool {
	return compression.CompactJSONSchemaLosslessWithOptions(schema, compactDescs)
}

func localCompactToolDescription(desc string) (string, bool) {
	return compression.LocalCompactToolDescription(desc)
}

func looksLikeCodeToolOutput(cleaned string) bool {
	return compression.LooksLikeCodeToolOutput(cleaned)
}

func distillToolResultCode(lines []string, origRunes int) string {
	return compression.DistillToolResultCode(lines, origRunes)
}

func distillNDJSONRun(lines []string) ([]string, int) {
	return compression.DistillNDJSONRun(lines)
}

func foldStackTracesInLines(lines []string) ([]string, int) {
	return compression.FoldStackTracesInLines(lines)
}

func isAllASCIIDigits(s string) bool {
	return compression.IsAllASCIIDigits(s)
}

func foldCompilerDiagsAndRepeats(lines []string) ([]string, int) {
	return compression.FoldCompilerDiagsAndRepeats(lines)
}

func distillToolResultDeterministic(original, encoding, mode string) (string, int, int, bool) {
	return compression.DistillToolResultDeterministic(original, mode, tokenCounterForEncoding(encoding))
}

func normalizeCompileStrategy(raw string) string {
	return compression.NormalizeCompileStrategy(raw)
}

func validateCompileStrategy(raw string) error {
	return compression.ValidateCompileStrategy(raw)
}

// buildLocalFastCompileResp 构造短文本直通或本地无损压缩的完整 CompileResp。
func buildLocalFastCompileResp(original, compiled, dialectName, encoding, strategy, reason string, cacheHit bool) (CompileResp, error) {
	out := CompileResp{
		Compiled:   compiled,
		Dialect:    dialectName,
		CacheHit:   cacheHit,
		Strategy:   strategy,
		Reason:     reason,
		Validation: newValidation("passed", "local_fast"),
	}
	if err := fillCompileStats(&out, original, encoding); err != nil {
		return out, err
	}
	out.Audit = fmt.Sprintf("[PASS] %s；无需模型往返", reason)
	return out, nil
}

// tryFastCompileStrategy 根据 CompileReq.Strategy 决定是否走 <1ms 本地压缩 / 短文本直通：
//   - Strategy == "" 或 "deep"：返回 handled=false，保持现有 LLM 编译与单测/eval 行为完全一致。
//   - Strategy == "local"：永远只做 Tier-0 本地压缩，零 LLM 调用。
//   - Strategy == "auto"：非自然语言载荷、短于 180 runes 或短于 80 tokens 时走 Tier-0 / 直通，跳过 LLM 避免等待与膨胀。
func tryFastCompileStrategy(req CompileReq, p Profile, dialect Dialect) (CompileResp, bool, error) {
	strategy := normalizeCompileStrategy(req.Strategy)
	if strategy != "local" && strategy != "auto" {
		return CompileResp{}, false, nil
	}

	trimmed := strings.TrimSpace(req.Text)
	origCount, err := measureTokens(req.Text, p.TokenEncoding)
	if err != nil {
		return CompileResp{}, true, &TokenMeasurementError{Encoding: p.TokenEncoding, Err: err}
	}

	if strategy == "local" {
		comp, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, comp, dialect.Name, p.TokenEncoding,
				"local_fast", "极速本地无损压缩（<1ms，零 LLM 调用）", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", "原文已足够紧凑，原样直通（<1ms）", false,
		)
		return resp, true, buildErr
	}

	// strategy == "auto"
	runeLen := utf8.RuneCountInString(trimmed)
	if isNonProsePayload(req.Text) || runeLen < autoMinLLMRunes || origCount.Tokens < autoMinLLMTokens {
		comp, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, comp, dialect.Name, p.TokenEncoding,
				"local_fast", "短文本/结构化内容采用本地无损压缩（<1ms），跳过 LLM 避免耗时与膨胀", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", fmt.Sprintf("短文本低于 LLM 压缩收益阈值（<%d 字或 <%d token），原样直通（<1ms）", autoMinLLMRunes, autoMinLLMTokens), false,
		)
		return resp, true, buildErr
	}
	if comp := measureLiteralComposition(req.Text, p.TokenEncoding); isLiteralDominatedForAuto(comp) {
		c, _, _, changed := localCompressDeterministic(req.Text, p.TokenEncoding, req.RequiredKeywords)
		if changed {
			resp, buildErr := buildLocalFastCompileResp(
				req.Text, c, dialect.Name, p.TokenEncoding,
				"local_fast", "字面量/JSON 占比较高，采用本地无损压缩（<1ms），跳过低收益 LLM 往返", false,
			)
			return resp, true, buildErr
		}
		resp, buildErr := buildLocalFastCompileResp(
			req.Text, req.Text, dialect.Name, p.TokenEncoding,
			"passthrough", fmt.Sprintf("受保护字面量/JSON 占比偏高 (%.1f%%，含 JSON %.1f%%，可改写散文仅 %d tok)，自动直通避免低收益 LLM 往返（可用 deep 强制编译）", comp.ProtectedRatio*100, comp.JSONRatio*100, comp.ProseTokens), false,
		)
		return resp, true, buildErr
	}
	return CompileResp{}, false, nil
}
