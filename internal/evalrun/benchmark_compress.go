package evalrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
	"github.com/tiktoken-go/tokenizer"
)

// BenchmarkTokenCounter provides thread-safe exact BPE (o200k_base / cl100k_base)
// or heuristic ("estimate") token counting with memoization.
type BenchmarkTokenCounter struct {
	encoding string
	codec    tokenizer.Codec

	mu    sync.RWMutex
	cache map[[32]byte]int
}

// NewBenchmarkTokenCounter initializes a token counter for o200k_base, cl100k_base, or estimate.
func NewBenchmarkTokenCounter(encoding string) (*BenchmarkTokenCounter, error) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" {
		enc = "o200k_base"
	}
	tc := &BenchmarkTokenCounter{
		encoding: enc,
		cache:    make(map[[32]byte]int, 4096),
	}
	switch enc {
	case "o200k_base":
		codec, err := tokenizer.Get(tokenizer.O200kBase)
		if err != nil {
			return nil, fmt.Errorf("init o200k_base tokenizer: %w", err)
		}
		tc.codec = codec
	case "cl100k_base":
		codec, err := tokenizer.Get(tokenizer.Cl100kBase)
		if err != nil {
			return nil, fmt.Errorf("init cl100k_base tokenizer: %w", err)
		}
		tc.codec = codec
	case "estimate":
		tc.codec = nil
	default:
		return nil, fmt.Errorf("unsupported token encoding %q (want o200k_base, cl100k_base, or estimate)", encoding)
	}
	return tc, nil
}

func (tc *BenchmarkTokenCounter) Encoding() string { return tc.encoding }

// TokenCounterFunc adapts BenchmarkTokenCounter to internal/compression.TokenCounterFunc.
func (tc *BenchmarkTokenCounter) TokenCounterFunc() compression.TokenCounterFunc {
	if tc == nil {
		return nil
	}
	return func(text string) (int, error) {
		return tc.Count(text), nil
	}
}

// CloneFreshCache returns a token counter sharing the same BPE codec but with an
// isolated memoization cache so per-arm latency measurements never leak cache warmth across arms.
func (tc *BenchmarkTokenCounter) CloneFreshCache() *BenchmarkTokenCounter {
	return &BenchmarkTokenCounter{
		encoding: tc.encoding,
		codec:    tc.codec,
		cache:    make(map[[32]byte]int, 1024),
	}
}

func (tc *BenchmarkTokenCounter) Count(text string) int {
	if text == "" {
		return 0
	}
	key := sha256.Sum256([]byte(text))
	tc.mu.RLock()
	if n, ok := tc.cache[key]; ok {
		tc.mu.RUnlock()
		return n
	}
	tc.mu.RUnlock()

	var n int
	if tc.codec != nil {
		if ids, _, err := tc.codec.Encode(text); err == nil {
			n = len(ids)
		} else {
			n = estimateHeuristicTokens(text)
		}
	} else {
		n = estimateHeuristicTokens(text)
	}

	tc.mu.Lock()
	if len(tc.cache) >= 32768 {
		tc.cache = make(map[[32]byte]int, 4096)
	}
	tc.cache[key] = n
	tc.mu.Unlock()
	return n
}

// promptBaselineTokens caches exact per-component BPE counts of an unmodified prompt
// so arms only BPE-tokenize components they actually modify (mathematically identical
// to CountPromptTokens(cand), with zero cross-arm candidate cache leakage).
type promptBaselineTokens struct {
	total     int
	sysTokens int
	msgTokens []int
	toolDesc  []int
}

func (tc *BenchmarkTokenCounter) MeasurePromptBaseline(ep EffectivePrompt) promptBaselineTokens {
	base := promptBaselineTokens{
		sysTokens: tc.Count(ep.SystemPrompt),
		msgTokens: make([]int, len(ep.Messages)),
		toolDesc:  make([]int, len(ep.Tools)),
	}
	total := base.sysTokens
	for i, m := range ep.Messages {
		n := tc.Count(m.Content)
		base.msgTokens[i] = n
		total += n
	}
	for i, t := range ep.Tools {
		dn := tc.Count(t.Description)
		base.toolDesc[i] = dn
		total += tc.Count(t.Name) + dn
		if len(t.RequiredParams) > 0 {
			total += tc.Count(strings.Join(t.RequiredParams, ","))
		}
	}
	base.total = total
	return base
}

func (tc *BenchmarkTokenCounter) CountCandidateTokensFromBaseline(orig, cand EffectivePrompt, base promptBaselineTokens) int {
	total := base.total
	if cand.SystemPrompt != orig.SystemPrompt {
		total += tc.Count(cand.SystemPrompt) - base.sysTokens
	}
	for i := range cand.Messages {
		if i < len(orig.Messages) && cand.Messages[i].Content != orig.Messages[i].Content {
			total += tc.Count(cand.Messages[i].Content) - base.msgTokens[i]
		}
	}
	for i := range cand.Tools {
		if i < len(orig.Tools) && cand.Tools[i].Description != orig.Tools[i].Description {
			total += tc.Count(cand.Tools[i].Description) - base.toolDesc[i]
		}
	}
	return total
}

// CountPromptTokens counts exact BPE tokens across system_prompt, every message,
// and every tool spec individually (matching Babel's per-block metering).
func (tc *BenchmarkTokenCounter) CountPromptTokens(ep EffectivePrompt) int {
	return tc.MeasurePromptBaseline(ep).total
}

func estimateHeuristicTokens(s string) int {
	cjk := 0
	nonCJKBytes := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			cjk++
		} else {
			nonCJKBytes += utf8.RuneLen(r)
		}
	}
	est := cjk + (nonCJKBytes+3)/4
	if est == 0 && len(s) > 0 {
		return 1
	}
	return est
}

// EffectivePrompt holds the post-strategy prompt sent to upstream (or graded offline).
// Compression and guard stages operate strictly on EffectivePrompt and NEVER see
// BenchmarkCase metadata or Rubric grading keys.
type EffectivePrompt struct {
	SystemPrompt string
	Messages     []BenchmarkMessage
	Tools        []BenchmarkToolSpec
}

func (ep EffectivePrompt) FullText() string {
	c := BenchmarkCase{
		SystemPrompt: ep.SystemPrompt,
		Messages:     ep.Messages,
		Tools:        ep.Tools,
	}
	return c.FullPromptText()
}

func (ep EffectivePrompt) Clone() EffectivePrompt {
	return EffectivePrompt{
		SystemPrompt: ep.SystemPrompt,
		Messages:     cloneMessages(ep.Messages),
		Tools:        cloneTools(ep.Tools),
	}
}

// ArmTransformResult captures the compression/verification outcome for one case under one arm.
type ArmTransformResult struct {
	Arm                   string
	Prompt                EffectivePrompt
	OriginalTokens        int
	EffectiveTokens       int
	CompilerInputTokens   int
	CompilerOutputTokens  int
	ValidatorInputTokens  int
	ValidatorOutputTokens int
	ExtraLatencyMS        float64
	Adopted               bool
	Fallback              bool
	FallbackReason        string
	StrategyDetail        string
	CacheHit              bool
	ValidationIssues      []string
}

var (
	reAmbiguityCueEn      = regexp.MustCompile(`(?i)\b(not yet confirmed|clarification_required|unspecified|unresolved ambiguity|intentionally underspecified)\b`)
	reAmbiguityCueZh      = regexp.MustCompile(`(待确认|尚未最终确认|尚未明确|高歧义|请求澄清)`)
	reGenericPoliteLeadEn = regexp.MustCompile(`(?i)\b(Please carefully note that |Please note that |Please carefully |In order to )`)
	reGenericFillerEn     = regexp.MustCompile(`(?i)\b(without exception\.?|without making unstated assumptions)`)
	reGenericPoliteLeadZh = regexp.MustCompile(`(请注意，|请注意：)`)
)

// countWithKnownOriginal wraps tc.TokenCounterFunc so internal/compression never
// redundantly re-runs BPE encoding on an already-metered original text block, while
// still BPE-counting any modified candidate and populating tc's memoization cache.
func countWithKnownOriginal(tc *BenchmarkTokenCounter, origText string, origTok int) compression.TokenCounterFunc {
	if tc == nil {
		return nil
	}
	return func(text string) (int, error) {
		if origTok > 0 && text == origText {
			return origTok, nil
		}
		return tc.Count(text), nil
	}
}

// LocalCompressText delegates directly to Babel's shared production local compression
// kernel (internal/compression.LocalCompressText), eliminating any parallel compressor.
func LocalCompressText(original string) string {
	return compression.LocalCompressText(original, nil)
}

// LocalCompressTextWithCounter runs the shared production internal/compression kernel
// metered with the caller's exact BenchmarkTokenCounter.
func LocalCompressTextWithCounter(original string, tc *BenchmarkTokenCounter) string {
	return compression.LocalCompressText(original, tc.TokenCounterFunc())
}

// LocalDistillToolOutput delegates directly to Babel's shared production two-stage
// tool-output distiller (internal/compression.DistillToolOutput).
func LocalDistillToolOutput(raw string) string {
	out, _, _, _, _ := compression.DistillToolOutput(raw, nil, nil)
	return out
}

// LocalDistillToolOutputWithCounter delegates directly to internal/compression.DistillToolOutput
// metered with the caller's exact BenchmarkTokenCounter.
func LocalDistillToolOutputWithCounter(raw string, tc *BenchmarkTokenCounter) string {
	out, _, _, _, _ := compression.DistillToolOutput(raw, tc.TokenCounterFunc(), nil)
	return out
}

// promptInvariants extracts supplementary prompt-level invariants (tool contracts,
// embedded JSON schema keys, ambiguity hedges, and critical tool failure/diff lines)
// that complement internal/verification's shared Literal, Numeric, and Modal guards.
// Strictly rubric-blind!
type promptInvariants struct {
	origSys           string
	origNonTool       string
	toolNames         []string
	toolParams        []string
	schemaKeys        []string
	ambiguityCuesSys  []string
	toolCriticalLines []string
}

func nonToolNonSystemText(ep EffectivePrompt) string {
	var sb strings.Builder
	for _, m := range ep.Messages {
		if m.Role == "tool" {
			continue
		}
		sb.WriteString("\n")
		sb.WriteString(m.Content)
	}
	for _, t := range ep.Tools {
		sb.WriteString("\n")
		sb.WriteString(t.Name)
		sb.WriteString(" ")
		sb.WriteString(t.Description)
		sb.WriteString(" ")
		sb.WriteString(strings.Join(t.RequiredParams, " "))
	}
	return sb.String()
}

func extractCriticalToolLines(ep EffectivePrompt) []string {
	var out []string
	for _, m := range ep.Messages {
		if m.Role != "tool" {
			continue
		}
		isUnifiedDiff := strings.HasPrefix(strings.TrimSpace(m.Content), "diff --git ") || strings.Contains(m.Content, "\n@@ ")
		for _, raw := range strings.Split(strings.ReplaceAll(m.Content, "\r\n", "\n"), "\n") {
			trim := strings.TrimSpace(raw)
			if trim == "" {
				continue
			}
			upper := strings.ToUpper(trim)
			isDiffChange := isUnifiedDiff &&
				((strings.HasPrefix(raw, "+") && !strings.HasPrefix(raw, "+++")) ||
					(strings.HasPrefix(raw, "-") && !strings.HasPrefix(raw, "---")))
			isFailure := strings.Contains(upper, "FAIL") || strings.Contains(upper, "ERROR") ||
				strings.Contains(trim, "AssertionError") || strings.Contains(trim, "CrashLoopBackOff")
			if isDiffChange || isFailure {
				if !strings.HasPrefix(trim, "{") && !strings.HasPrefix(trim, `"`) {
					out = append(out, trim)
				}
			}
		}
	}
	return dedupStrings(out)
}

func extractPromptInvariants(orig EffectivePrompt) promptInvariants {
	origSys := orig.SystemPrompt
	inv := promptInvariants{
		origSys:           origSys,
		origNonTool:       nonToolNonSystemText(orig),
		ambiguityCuesSys:  dedupStrings(append(reAmbiguityCueEn.FindAllString(origSys, -1), reAmbiguityCueZh.FindAllString(origSys, -1)...)),
		toolCriticalLines: extractCriticalToolLines(orig),
	}
	for _, t := range orig.Tools {
		if t.Name != "" {
			inv.toolNames = append(inv.toolNames, t.Name)
		}
		inv.toolParams = append(inv.toolParams, t.RequiredParams...)
	}
	inv.toolParams = dedupStrings(inv.toolParams)
	inv.schemaKeys = extractEmbeddedJSONRequiredKeys(origSys)
	return inv
}

func extractEmbeddedJSONRequiredKeys(s string) []string {
	var keys []string
	for _, span := range verification.JSONContainerSpans(s) {
		start, end := span[0], span[1]
		if start < 0 || end <= start || end > len(s) || s[start] != '{' {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(s[start:end]), &obj); err != nil {
			continue
		}
		if req, ok := obj["required"].([]any); ok {
			for _, r := range req {
				if rs, okStr := r.(string); okStr && rs != "" {
					keys = append(keys, rs)
				}
			}
		}
		for k := range obj {
			if k != "" && !strings.HasPrefix(k, "$") && k != "type" && k != "properties" && k != "required" {
				keys = append(keys, k)
			}
		}
	}
	return dedupStrings(keys)
}

// VerifyCandidateGuards runs Babel's shared production internal/verification guards
// (Literal, Numeric/Comparator, Modal/Negation) plus tool/schema, ambiguity-hedge,
// critical tool-line, and strict token-reduction checks using ONLY origPrompt and candPrompt.
func VerifyCandidateGuards(origPrompt, candPrompt EffectivePrompt, origTokens, candTokens int) (bool, string, []string) {
	return verifyCandidateWithInvariants(extractPromptInvariants(origPrompt), candPrompt, origTokens, candTokens, false)
}

func verifyCandidateWithInvariants(inv promptInvariants, candPrompt EffectivePrompt, origTokens, candTokens int, preVerifiedByLocalKernel bool) (bool, string, []string) {
	candSys := candPrompt.SystemPrompt
	candNonTool := nonToolNonSystemText(candPrompt)
	candFull := candPrompt.FullText()
	var issues []string

	// 1 & 2. Shared production deterministic verification guards (Literal, Numeric/Comparator,
	//        Modal/Negation, symbol invariants). Skip redundant re-scan when the candidate was
	//        just produced and verified by compression.LocalCompressDeterministic itself.
	if !preVerifiedByLocalKernel {
		if candSys != inv.origSys {
			issues = append(issues, verification.CheckDeterministicInvariants(inv.origSys, candSys, nil)...)
		}
		if candNonTool != inv.origNonTool {
			issues = append(issues, verification.CheckDeterministicInvariants(inv.origNonTool, candNonTool, nil)...)
		}
	}

	// 3. Critical failure/diff lines in tool outputs must survive distillation.
	for _, line := range inv.toolCriticalLines {
		if !strings.Contains(candFull, line) {
			issues = append(issues, "dropped_tool_critical_line:"+line)
		}
	}

	// 4. Tool & embedded JSON schema contract preservation.
	for _, tn := range inv.toolNames {
		if !strings.Contains(candFull, tn) {
			issues = append(issues, "missing_tool:"+tn)
		}
	}
	for _, tp := range inv.toolParams {
		if !strings.Contains(candFull, tp) {
			issues = append(issues, "missing_tool_param:"+tp)
		}
	}
	for _, sk := range inv.schemaKeys {
		if !strings.Contains(candSys, sk) {
			issues = append(issues, "missing_schema_key:"+sk)
		}
	}

	// 5. Prompt-driven Ambiguity Hedge Guard.
	ambiguityBroken := false
	for _, cue := range inv.ambiguityCuesSys {
		if !strings.Contains(candSys, cue) {
			ambiguityBroken = true
			issues = append(issues, "dropped_ambiguity_cue:"+cue)
		}
	}

	if len(issues) > 0 {
		reason := "validation_failed_fallback"
		if ambiguityBroken {
			reason = "ambiguity_guard_fallback"
		}
		return false, reason, issues
	}

	// 6. Strict Token Reduction Gate.
	if candTokens >= origTokens {
		return false, "candidate_not_smaller", []string{fmt.Sprintf("tokens_not_reduced:%d>=%d", candTokens, origTokens)}
	}
	return true, "", nil
}

// OfflineArmCache implements an exact content-addressed block/paragraph cache
// (keyed strictly by SHA-256 of exact text blocks, never by benchmark labels).
type OfflineArmCache struct {
	mu      sync.RWMutex
	entries map[string]string
}

func NewOfflineArmCache() *OfflineArmCache {
	return &OfflineArmCache{entries: make(map[string]string, 1024)}
}

func (c *OfflineArmCache) Get(key string) (string, bool) {
	c.mu.RLock()
	v, ok := c.entries[key]
	c.mu.RUnlock()
	return v, ok
}

func (c *OfflineArmCache) Put(key, val string) {
	c.mu.Lock()
	c.entries[key] = val
	c.mu.Unlock()
}

// hasPromptAmbiguitySignals inspects ONLY the prompt text for explicit uncertainty
// or underspecification directives so Arm D stays conservative without reading labels.
func hasPromptAmbiguitySignals(systemPrompt string) bool {
	return reAmbiguityCueEn.MatchString(systemPrompt) || reAmbiguityCueZh.MatchString(systemPrompt)
}

// simulatedOfflineDenseCompileText is an OFFLINE-ONLY deterministic LLM-rewriting
// simulation for Arms C/D when --live is off. It builds on the shared production
// internal/compression.LocalCompressText kernel and layers generic Markdown/table/filler
// condensation (zero rubric access; NEVER used in production proxy paths).
func simulatedOfflineDenseCompileText(text string, origTok int, tc *BenchmarkTokenCounter) string {
	base := compression.LocalCompressText(text, countWithKnownOriginal(tc, text, origTok))
	lines := strings.Split(base, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "### ") {
			trim = "[" + strings.TrimPrefix(trim, "### ") + "]"
		} else if strings.HasPrefix(trim, "## ") {
			trim = "[" + strings.TrimPrefix(trim, "## ") + "]"
		} else if strings.HasPrefix(trim, "# ") {
			trim = "[" + strings.TrimPrefix(trim, "# ") + "]"
		}
		if strings.HasPrefix(trim, "|---") && strings.HasSuffix(trim, "|") && strings.Trim(trim, "|-:") == "" {
			continue
		}
		if strings.HasPrefix(trim, "|") && strings.HasSuffix(trim, "|") && strings.Count(trim, "|") >= 3 {
			parts := strings.Split(strings.TrimPrefix(strings.TrimSuffix(trim, "|"), "|"), "|")
			cleaned := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p != "" {
					cleaned = append(cleaned, p)
				}
			}
			trim = strings.Join(cleaned, ": ")
		} else if !strings.HasPrefix(trim, "{") && !strings.HasPrefix(trim, "[") {
			trim = reGenericPoliteLeadEn.ReplaceAllString(trim, "")
			trim = reGenericFillerEn.ReplaceAllString(trim, "")
			trim = reGenericPoliteLeadZh.ReplaceAllString(trim, "")
			trim = strings.TrimSpace(trim)
		}
		if trim != "" {
			out = append(out, trim)
		}
	}
	return strings.Join(out, "\n")
}

// compilePromptBlocksWithExactCache splits system_prompt into logical sections (by `\n\n`)
// and caches exact unchanged section texts by SHA-256 so repeated shared sections across
// requests or turns hit the cache honestly with zero LLM cost, while unique sections pay
// simulated compiler + validator token costs (offline Arm D simulation only).
func compilePromptBlocksWithExactCache(text string, tc *BenchmarkTokenCounter, cache *OfflineArmCache) (compiled string, compIn, compOut, valIn, valOut int, anyCacheHit bool) {
	blocks := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	outBlocks := make([]string, 0, len(blocks))
	for _, rawBlk := range blocks {
		blk := strings.TrimSpace(rawBlk)
		if blk == "" || blk == "---" || blk == "***" || blk == "===" {
			continue
		}
		if len(blk) < 150 || ((strings.HasPrefix(blk, "{") && strings.HasSuffix(blk, "}")) || (strings.HasPrefix(blk, "[") && strings.HasSuffix(blk, "]"))) {
			outBlocks = append(outBlocks, LocalCompressTextWithCounter(blk, tc))
			continue
		}
		sum := sha256.Sum256([]byte(blk))
		key := hex.EncodeToString(sum[:])
		if cache != nil {
			if cachedBlk, hit := cache.Get(key); hit {
				outBlocks = append(outBlocks, cachedBlk)
				anyCacheHit = true
				continue
			}
		}
		origBlkTok := tc.Count(blk)
		localBlk := compression.LocalCompressText(blk, countWithKnownOriginal(tc, blk, origBlkTok))
		candBlk := simulatedOfflineDenseCompileText(blk, origBlkTok, tc)
		if len(candBlk) < len(localBlk) {
			candBlkTok := tc.Count(candBlk)
			localBlkTok := tc.Count(localBlk)
			if candBlkTok < localBlkTok {
				compIn += origBlkTok + 64
				compOut += candBlkTok
				valIn += origBlkTok + candBlkTok + 48
				valOut += 24
				if cache != nil {
					cache.Put(key, candBlk)
				}
				outBlocks = append(outBlocks, candBlk)
				continue
			}
		}
		outBlocks = append(outBlocks, localBlk)
	}
	return strings.Join(outBlocks, "\n"), compIn, compOut, valIn, valOut, anyCacheHit
}

// RunOfflineArm transforms one EffectivePrompt under arm A, B, C, or D deterministically
// with zero external network calls and ZERO access to benchmark rubrics or labels.
// Arms B/D local compression, tool distillation, and verification guards execute the exact
// shared production internal/compression and internal/verification packages.
func RunOfflineArm(arm string, origPrompt EffectivePrompt, tc *BenchmarkTokenCounter, cache *OfflineArmCache) ArmTransformResult {
	base := tc.MeasurePromptBaseline(origPrompt)
	inv := extractPromptInvariants(origPrompt)
	return runOfflineArmWithBaseline(arm, origPrompt, base, inv, tc, cache)
}

func runOfflineArmWithBaseline(arm string, origPrompt EffectivePrompt, base promptBaselineTokens, origInv promptInvariants, tc *BenchmarkTokenCounter, cache *OfflineArmCache) (res ArmTransformResult) {
	origClean := origPrompt.Clone()
	origTokens := base.total

	res = ArmTransformResult{
		Arm:             arm,
		Prompt:          origClean,
		OriginalTokens:  origTokens,
		EffectiveTokens: origTokens,
	}

	if arm == "A" {
		res.StrategyDetail = "raw_prompt_passthrough"
		return res
	}

	started := time.Now()
	defer func() {
		res.ExtraLatencyMS = float64(time.Since(started).Nanoseconds()) / 1e6
	}()

	// Shared production local compression + tool distillation + tool description compaction.
	buildProductionLocalPrompt := func() EffectivePrompt {
		lp := origClean.Clone()
		lp.SystemPrompt = compression.LocalCompressText(lp.SystemPrompt, countWithKnownOriginal(tc, lp.SystemPrompt, base.sysTokens))
		for i := range lp.Messages {
			msgTok := 0
			if i < len(base.msgTokens) {
				msgTok = base.msgTokens[i]
			}
			if lp.Messages[i].Role == "tool" {
				out, _, _, _, _ := compression.DistillToolOutput(lp.Messages[i].Content, countWithKnownOriginal(tc, lp.Messages[i].Content, msgTok), nil)
				lp.Messages[i].Content = out
			} else if len(lp.Messages[i].Content) > 300 {
				lp.Messages[i].Content = compression.LocalCompressText(lp.Messages[i].Content, countWithKnownOriginal(tc, lp.Messages[i].Content, msgTok))
			}
		}
		for i := range lp.Tools {
			if compacted, changed := compression.LocalCompactToolDescription(lp.Tools[i].Description); changed {
				lp.Tools[i].Description = compacted
			} else if len(lp.Tools[i].Description) > 150 {
				toolTok := 0
				if i < len(base.toolDesc) {
					toolTok = base.toolDesc[i]
				}
				lp.Tools[i].Description = compression.LocalCompressText(lp.Tools[i].Description, countWithKnownOriginal(tc, lp.Tools[i].Description, toolTok))
			}
		}
		return lp
	}

	switch arm {
	case "B":
		cand := buildProductionLocalPrompt()
		candTok := tc.CountCandidateTokensFromBaseline(origClean, cand, base)
		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok, true)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			res.StrategyDetail = "adopted_production_local_kernel"
		} else {
			res.Fallback = true
			res.FallbackReason = reason
			res.ValidationIssues = issues
			res.StrategyDetail = "fallback_raw_after_production_guard"
		}
		return res

	case "C":
		// Offline Arm C simulation: deterministic LLM-rewrite simulation + shared production guards.
		sysOrigTok := base.sysTokens
		candSys := simulatedOfflineDenseCompileText(origClean.SystemPrompt, sysOrigTok, tc)
		candSysTok := tc.Count(candSys)
		cand := origClean.Clone()
		cand.SystemPrompt = candSys
		candTok := base.total + (candSysTok - sysOrigTok)

		res.CompilerInputTokens = sysOrigTok + 120
		res.CompilerOutputTokens = candSysTok
		res.ValidatorInputTokens = sysOrigTok + candSysTok + 90
		res.ValidatorOutputTokens = 36

		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok, false)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			res.StrategyDetail = "adopted_offline_simulated_llm_verify"
		} else {
			res.Fallback = true
			res.FallbackReason = reason
			res.ValidationIssues = issues
			res.StrategyDetail = "fallback_raw_after_offline_llm_verify"
		}
		return res

	case "D":
		// Offline Arm D: shared production local kernel + tool distillation first,
		// then offline deterministic block-cached rewrite simulation + shared production guards.
		localCand := buildProductionLocalPrompt()
		localTok := tc.CountCandidateTokensFromBaseline(origClean, localCand, base)
		localOK, _, _ := verifyCandidateWithInvariants(origInv, localCand, origTokens, localTok, true)

		if hasPromptAmbiguitySignals(origClean.SystemPrompt) {
			if localOK {
				res.Prompt = localCand
				res.EffectiveTokens = localTok
				res.Adopted = true
				res.StrategyDetail = "adopted_production_local_ambiguity_conservative"
			} else {
				res.Fallback = true
				res.FallbackReason = "ambiguity_conservative_passthrough"
				res.StrategyDetail = "passthrough_ambiguity_safe"
			}
			return res
		}

		if localOK && float64(origTokens-localTok)/float64(origTokens) >= 0.18 {
			res.Prompt = localCand
			res.EffectiveTokens = localTok
			res.Adopted = true
			res.StrategyDetail = "adopted_production_local_high_gain_skip_llm"
			return res
		}

		candSys, cIn, cOut, vIn, vOut, cacheHit := compilePromptBlocksWithExactCache(origClean.SystemPrompt, tc, cache)
		cand := localCand.Clone()
		cand.SystemPrompt = candSys
		candTok := tc.CountCandidateTokensFromBaseline(origClean, cand, base)

		if localOK && !cacheHit && (localTok-candTok) < 12 {
			res.Prompt = localCand
			res.EffectiveTokens = localTok
			res.Adopted = true
			res.StrategyDetail = "adopted_production_local_low_marginal_llm_gain"
			return res
		}

		res.CompilerInputTokens = cIn
		res.CompilerOutputTokens = cOut
		res.ValidatorInputTokens = vIn
		res.ValidatorOutputTokens = vOut
		res.CacheHit = cacheHit

		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok, false)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			if cacheHit && cIn == 0 {
				res.StrategyDetail = "adopted_exact_block_cache_plus_production_local"
			} else if cIn == 0 {
				res.StrategyDetail = "adopted_production_local_kernel"
			} else {
				res.StrategyDetail = "adopted_offline_full_auto_plus_production_local"
			}
			return res
		}

		if localOK {
			res.Prompt = localCand
			res.EffectiveTokens = localTok
			res.Adopted = true
			res.Fallback = true
			res.FallbackReason = "llm_verify_degraded_to_local"
			res.ValidationIssues = issues
			res.StrategyDetail = "degraded_to_verified_production_local"
			return res
		}

		res.Fallback = true
		res.FallbackReason = reason
		res.ValidationIssues = issues
		res.StrategyDetail = "fallback_raw_after_full_auto"
		return res
	}

	return res
}

func cloneMessages(in []BenchmarkMessage) []BenchmarkMessage {
	if len(in) == 0 {
		return nil
	}
	out := make([]BenchmarkMessage, len(in))
	copy(out, in)
	return out
}

func cloneTools(in []BenchmarkToolSpec) []BenchmarkToolSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]BenchmarkToolSpec, len(in))
	for i, t := range in {
		out[i] = t
		if len(t.RequiredParams) > 0 {
			out[i].RequiredParams = append([]string(nil), t.RequiredParams...)
		}
		if len(t.ParamTypes) > 0 {
			out[i].ParamTypes = make(map[string]string, len(t.ParamTypes))
			for k, v := range t.ParamTypes {
				out[i].ParamTypes[k] = v
			}
		}
	}
	return out
}
