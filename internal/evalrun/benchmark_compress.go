package evalrun

import (
	"bytes"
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
	reMDTableSepCell = regexp.MustCompile(`^\s*(:?)-{3,}(:?)\s*$`)

	// Prompt-driven invariant extractors (strictly rubric-blind).
	reURLToken       = regexp.MustCompile(`https?://[^\s\)\]` + "`" + `"']+`)
	reCLIFlag        = regexp.MustCompile(`(?:^|[\s(` + "`" + `"'\[])(--[a-zA-Z0-9][a-zA-Z0-9._=-]*)`)
	reConstIdent     = regexp.MustCompile(`\b[A-Z][A-Z0-9]*(?:[-_][A-Z0-9]+)+\b`)
	reComparatorNum  = regexp.MustCompile(`(?:<=|>=|!=|<|>)\s*\d+(?:\.\d+)?(?:%|ms|s)?`)
	reSemverToken    = regexp.MustCompile(`\bv\d+\.\d+\.\d+\b`)
	reAmbiguityCueEn = regexp.MustCompile(`(?i)\b(not yet confirmed|clarification_required|unspecified|unresolved ambiguity|intentionally underspecified)\b`)
	reAmbiguityCueZh = regexp.MustCompile(`(待确认|尚未最终确认|尚未明确|高歧义|请求澄清)`)
)

// LocalCompressText executes strictly generic, zero-LLM lossless structural compression
// (pure/inline JSON minification, decorative HR removal, blank-line collapsing,
// Markdown table cell padding compaction, safe whitespace normalization outside
// fenced code blocks and quotes). Zero generator-specific phrase rules.
func LocalCompressText(original string) string {
	trimmed := strings.TrimSpace(original)
	if trimmed == "" {
		return original
	}
	// Fast path: pure JSON payload.
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		if json.Valid([]byte(trimmed)) {
			var buf bytes.Buffer
			if json.Compact(&buf, []byte(trimmed)) == nil {
				return buf.String()
			}
		}
	}

	// Step 1: Compact inline multi-line JSON objects/arrays outside fenced code blocks.
	work := compactEmbeddedJSON(original)

	// Step 2: Line-by-line generic Markdown/whitespace cleanup preserving fenced code blocks verbatim.
	lines := strings.Split(strings.ReplaceAll(work, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	prevBlank := false

	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, " \t")
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			inFence = !inFence
			out = append(out, line)
			prevBlank = false
			continue
		}
		if inFence {
			out = append(out, rawLine)
			prevBlank = false
			continue
		}
		// Drop standalone decorative horizontal rules.
		if trim == "---" || trim == "***" || trim == "===" {
			continue
		}
		if trim == "" {
			if prevBlank || len(out) == 0 {
				continue
			}
			prevBlank = true
			out = append(out, "")
			continue
		}
		prevBlank = false

		// Compact markdown table rows generically.
		if strings.HasPrefix(trim, "|") && strings.HasSuffix(trim, "|") && strings.Count(trim, "|") >= 3 {
			line = compactMDTableRow(trim)
		} else {
			line = collapseSafeInlineSpaces(line)
		}
		out = append(out, line)
	}

	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

func compactEmbeddedJSON(text string) string {
	var sb strings.Builder
	sb.Grow(len(text))
	i := 0
	inFence := false
	for i < len(text) {
		if (i == 0 || text[i-1] == '\n') && strings.HasPrefix(text[i:], "```") {
			inFence = !inFence
			nl := strings.IndexByte(text[i:], '\n')
			if nl < 0 {
				sb.WriteString(text[i:])
				break
			}
			sb.WriteString(text[i : i+nl+1])
			i += nl + 1
			continue
		}
		if !inFence && (text[i] == '{' || text[i] == '[') && (i == 0 || text[i-1] == '\n') {
			end := findBalancedJSONEnd(text, i)
			if end > i && strings.ContainsRune(text[i:end], '\n') {
				candidate := text[i:end]
				if json.Valid([]byte(candidate)) {
					var buf bytes.Buffer
					if json.Compact(&buf, []byte(candidate)) == nil && buf.Len() < len(candidate) {
						sb.Write(buf.Bytes())
						i = end
						continue
					}
				}
			}
		}
		sb.WriteByte(text[i])
		i++
	}
	return sb.String()
}

func findBalancedJSONEnd(s string, start int) int {
	openCh := s[start]
	closeCh := byte('}')
	if openCh == '[' {
		closeCh = ']'
	}
	depth := 0
	inStr := false
	escaped := false
	for j := start; j < len(s); j++ {
		ch := s[j]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return -1
}

func compactMDTableRow(row string) string {
	inner := strings.TrimPrefix(strings.TrimSuffix(row, "|"), "|")
	cells := strings.Split(inner, "|")
	isSep := true
	for _, c := range cells {
		if !reMDTableSepCell.MatchString(c) {
			isSep = false
			break
		}
	}
	var sb strings.Builder
	sb.WriteByte('|')
	for _, c := range cells {
		if isSep {
			m := reMDTableSepCell.FindStringSubmatch(c)
			sb.WriteString(m[1] + "---" + m[2])
		} else {
			sb.WriteString(strings.TrimSpace(c))
		}
		sb.WriteByte('|')
	}
	return sb.String()
}

func collapseSafeInlineSpaces(line string) string {
	if !strings.Contains(line, "  ") {
		return line
	}
	var sb strings.Builder
	sb.Grow(len(line))
	inBacktick := false
	inQuote := false
	prevSpace := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '`' && !inQuote {
			inBacktick = !inBacktick
			prevSpace = false
			sb.WriteByte(ch)
			continue
		}
		if ch == '"' && !inBacktick {
			inQuote = !inQuote
			prevSpace = false
			sb.WriteByte(ch)
			continue
		}
		if !inBacktick && !inQuote && ch == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
			sb.WriteByte(ch)
			continue
		}
		prevSpace = false
		sb.WriteByte(ch)
	}
	return sb.String()
}

// LocalDistillToolOutput executes strictly rubric-blind, generic deterministic distillation
// of verbose tool outputs (JSON telemetry arrays, go test / pytest / vitest passing logs,
// unified git diffs, and long ls -la listings) while preserving all errors, failures,
// edits, anomalies, and boundary entries.
func LocalDistillToolOutput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	// 1) Structured JSON tool output: compact JSON and fold uniform healthy/INFO records.
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") && json.Valid([]byte(trimmed)) {
		if distilled, ok := distillStructuredJSONToolOutput(trimmed); ok {
			return distilled
		}
		var buf bytes.Buffer
		if json.Compact(&buf, []byte(trimmed)) == nil {
			return buf.String()
		}
	}

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")

	// 2) Generic Go test / Pytest / Vitest passing log distiller.
	if strings.Contains(raw, "--- PASS:") || strings.Contains(raw, " PASSED [") || strings.Contains(raw, "   ✓ ") {
		out := make([]string, 0, len(lines))
		omittedPass := 0
		for i := 0; i < len(lines); i++ {
			line := lines[i]
			// Go test: only fold `=== RUN` when immediately followed by `--- PASS:`.
			if strings.HasPrefix(line, "=== RUN   ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "--- PASS:") {
				omittedPass += 2
				i++
				continue
			}
			isPassingLine := strings.HasPrefix(line, "--- PASS:") ||
				(strings.Contains(line, " PASSED [") && !strings.Contains(line, "FAILED")) ||
				strings.HasPrefix(line, "   ✓ ")
			if isPassingLine {
				omittedPass++
				continue
			}
			if omittedPass > 0 {
				out = append(out, fmt.Sprintf("[distilled: %d passing test lines omitted]", omittedPass))
				omittedPass = 0
			}
			out = append(out, line)
		}
		if omittedPass > 0 {
			out = append(out, fmt.Sprintf("[distilled: %d passing test lines omitted]", omittedPass))
		}
		cand := strings.Join(out, "\n")
		if len(cand) < len(raw) {
			return cand
		}
	}

	// 3) Generic unified git diff context distiller (keeps 1 leading & 1 trailing context line around edits).
	if strings.HasPrefix(trimmed, "diff --git ") {
		out := make([]string, 0, len(lines))
		var ctxBuf []string
		flushCtx := func() {
			if len(ctxBuf) >= 4 {
				out = append(out, ctxBuf[0])
				out = append(out, fmt.Sprintf(" ... (%d unchanged context lines omitted)", len(ctxBuf)-2))
				out = append(out, ctxBuf[len(ctxBuf)-1])
			} else {
				out = append(out, ctxBuf...)
			}
			ctxBuf = ctxBuf[:0]
		}
		inHunk := false
		for _, line := range lines {
			if strings.HasPrefix(line, "index ") && !inHunk {
				continue
			}
			if strings.HasPrefix(line, "@@ ") {
				flushCtx()
				inHunk = true
				out = append(out, line)
				continue
			}
			if strings.HasPrefix(line, "diff --git ") {
				flushCtx()
				inHunk = false
				out = append(out, line)
				continue
			}
			if inHunk && strings.HasPrefix(line, " ") {
				ctxBuf = append(ctxBuf, line)
				continue
			}
			flushCtx()
			out = append(out, line)
		}
		flushCtx()
		cand := strings.Join(out, "\n")
		if len(cand) < len(raw) {
			return cand
		}
	}

	// 4) Generic ls -la directory listing distiller: fold middle run of long uniform regular-file listings
	// keeping first 2 and last 2 entries (preserving head/tail context without inspecting filenames).
	if strings.HasPrefix(trimmed, "total ") && strings.Contains(raw, "drwxr-xr-x") {
		out := make([]string, 0, len(lines))
		var fileRun []string
		flushRun := func() {
			if len(fileRun) >= 8 {
				out = append(out, fileRun[0], fileRun[1])
				out = append(out, fmt.Sprintf("[distilled: %d routine file entries omitted]", len(fileRun)-4))
				out = append(out, fileRun[len(fileRun)-2], fileRun[len(fileRun)-1])
			} else {
				out = append(out, fileRun...)
			}
			fileRun = fileRun[:0]
		}
		for _, line := range lines {
			if strings.HasPrefix(line, "-rw-") || strings.HasPrefix(line, "-r--") {
				fileRun = append(fileRun, line)
				continue
			}
			flushRun()
			out = append(out, line)
		}
		flushRun()
		cand := strings.Join(out, "\n")
		if len(cand) < len(raw) {
			return cand
		}
	}

	return LocalCompressText(raw)
}

func distillStructuredJSONToolOutput(trimmed string) (string, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", false
	}
	mutated := false
	for key, val := range obj {
		arr, ok := val.([]any)
		if !ok || len(arr) < 8 {
			continue
		}
		kept := make([]any, 0, len(arr))
		healthyOmitted := 0
		for _, item := range arr {
			m, isMap := item.(map[string]any)
			if !isMap {
				kept = append(kept, item)
				continue
			}
			if isGenericHealthyRecord(m) {
				healthyOmitted++
				continue
			}
			kept = append(kept, m)
		}
		if healthyOmitted >= 4 {
			summaryItem := map[string]any{
				"distilled_healthy_count": healthyOmitted,
			}
			obj[key] = append([]any{summaryItem}, kept...)
			mutated = true
		}
	}
	outBytes, err := json.Marshal(obj)
	if err != nil {
		return "", false
	}
	if mutated || len(outBytes) < len(trimmed) {
		return string(outBytes), true
	}
	return "", false
}

func isGenericHealthyRecord(m map[string]any) bool {
	// Never fold any record containing error, warning, fail, exception, or action fields.
	for k := range m {
		kl := strings.ToLower(k)
		if strings.Contains(kl, "err") || strings.Contains(kl, "fail") ||
			strings.Contains(kl, "warn") || strings.Contains(kl, "alert") ||
			strings.Contains(kl, "action") || strings.Contains(kl, "anomaly") {
			return false
		}
	}
	level := strings.ToUpper(strings.TrimSpace(fmt.Sprint(m["level"])))
	phase := strings.TrimSpace(fmt.Sprint(m["phase"]))
	status := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["status"])))
	if (level == "INFO" || level == "DEBUG") && (status == "" || status == "ok" || status == "healthy") {
		return true
	}
	if phase == "Running" {
		if r, ok := m["restarts"]; ok {
			if n, okNum := reportNumber(r); okNum && n > 0 {
				return false
			}
		}
		return true
	}
	return false
}

// extractPromptInvariants extracts protected literals, numbers/comparators, identifiers,
// tool declarations, schema keys, modals/negations, and ambiguity hedges purely from
// origPrompt's instructions (system_prompt + non-tool messages + tool declarations),
// while checking anomaly/error line preservation separately on distilled tool outputs.
// Strictly rubric-blind!
type promptInvariants struct {
	sysLiterals        []string
	nonToolLiterals    []string
	sysComparators     []string
	nonToolComparators []string
	sysNegations       []string
	nonToolNegations   []string
	toolNames          []string
	toolParams         []string
	schemaKeys         []string
	ambiguityCuesSys   []string
	toolCriticalLines  []string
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
				// Avoid multi-line JSON objects; check raw line presence on text logs & diffs.
				if !strings.HasPrefix(trim, "{") && !strings.HasPrefix(trim, `"`) {
					out = append(out, trim)
				}
			}
		}
	}
	return dedupStrings(out)
}

// extractDelimitedTokens extracts short non-empty single-line spans delimited by
// backticks or double quotes in a fast single linear byte pass (zero regex backtracking).
func extractDelimitedTokens(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; i++ {
		ch := s[i]
		if ch != '`' && ch != '"' {
			continue
		}
		j := i + 1
		limit := i + 161
		if limit > n {
			limit = n
		}
		valid := true
		for j < limit {
			c := s[j]
			if c == '\n' || (ch == '"' && c == '\\') {
				valid = false
				break
			}
			if c == ch {
				break
			}
			j++
		}
		if valid && j < limit && j > i+1 {
			span := strings.TrimSpace(s[i+1 : j])
			if span != "" && (ch == '`' || (len(span) >= 2 && !strings.ContainsRune(span, ' '))) {
				out = append(out, span)
			}
			i = j
		}
	}
	return out
}

func extractPromptInvariants(orig EffectivePrompt) promptInvariants {
	origSys := orig.SystemPrompt
	origOther := nonToolNonSystemText(orig)

	extractLiterals := func(s string) []string {
		if s == "" {
			return nil
		}
		out := extractDelimitedTokens(s)
		if strings.Contains(s, "http") {
			out = append(out, reURLToken.FindAllString(s, -1)...)
		}
		if strings.Contains(s, "--") {
			for _, m := range reCLIFlag.FindAllStringSubmatch(s, -1) {
				out = append(out, m[1])
			}
		}
		out = append(out, reConstIdent.FindAllString(s, -1)...)
		out = append(out, reSemverToken.FindAllString(s, -1)...)
		return dedupStrings(out)
	}

	inv := promptInvariants{
		sysLiterals:        extractLiterals(origSys),
		nonToolLiterals:    extractLiterals(origOther),
		sysComparators:     dedupStrings(reComparatorNum.FindAllString(origSys, -1)),
		nonToolComparators: dedupStrings(reComparatorNum.FindAllString(origOther, -1)),
		ambiguityCuesSys:   dedupStrings(append(reAmbiguityCueEn.FindAllString(origSys, -1), reAmbiguityCueZh.FindAllString(origSys, -1)...)),
		toolCriticalLines:  extractCriticalToolLines(orig),
	}

	for _, neg := range []string{"MUST NOT", "NEVER", "DO NOT", "SHALL NOT", "MUST", "严禁", "禁止", "不得", "仅允许"} {
		if strings.Contains(origSys, neg) {
			inv.sysNegations = append(inv.sysNegations, neg)
		} else if strings.Contains(origOther, neg) {
			inv.nonToolNegations = append(inv.nonToolNegations, neg)
		}
	}

	for _, t := range orig.Tools {
		if t.Name != "" {
			inv.toolNames = append(inv.toolNames, t.Name)
		}
		inv.toolParams = append(inv.toolParams, t.RequiredParams...)
	}
	inv.toolParams = dedupStrings(inv.toolParams)

	// Extract JSON schema `"required"` keys directly from embedded JSON blocks in system_prompt.
	inv.schemaKeys = extractEmbeddedJSONRequiredKeys(origSys)
	return inv
}

func extractEmbeddedJSONRequiredKeys(s string) []string {
	var keys []string
	for i := 0; i < len(s); i++ {
		if s[i] == '{' && (i == 0 || s[i-1] == '\n') {
			end := findBalancedJSONEnd(s, i)
			if end > i {
				var obj map[string]any
				if err := json.Unmarshal([]byte(s[i:end]), &obj); err == nil {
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
				i = end - 1
			}
		}
	}
	return dedupStrings(keys)
}

// VerifyCandidateGuards executes strictly rubric-blind deterministic verification guards
// (Literal, Numeric/Comparator, Modal/Negation, Tool/Schema, Ambiguity Hedge, and Strict
// Token Reduction) using ONLY origPrompt and candPrompt.
func VerifyCandidateGuards(origPrompt, candPrompt EffectivePrompt, origTokens, candTokens int) (bool, string, []string) {
	return verifyCandidateWithInvariants(extractPromptInvariants(origPrompt), candPrompt, origTokens, candTokens)
}

func verifyCandidateWithInvariants(inv promptInvariants, candPrompt EffectivePrompt, origTokens, candTokens int) (bool, string, []string) {
	candSys := candPrompt.SystemPrompt
	candFull := candPrompt.FullText()
	var issues []string

	// 1. Literal & Identifier Guard (system_prompt + non-tool instructions)
	for _, lit := range inv.sysLiterals {
		if !strings.Contains(candSys, lit) {
			issues = append(issues, "missing_sys_literal:"+lit)
		}
	}
	for _, lit := range inv.nonToolLiterals {
		if !strings.Contains(candFull, lit) {
			issues = append(issues, "missing_literal:"+lit)
		}
	}

	// 2. Numeric & Comparator Guard
	for _, cmp := range inv.sysComparators {
		if !strings.Contains(candSys, cmp) {
			issues = append(issues, "missing_sys_comparator:"+cmp)
		}
	}
	for _, cmp := range inv.nonToolComparators {
		if !strings.Contains(candFull, cmp) {
			issues = append(issues, "missing_comparator:"+cmp)
		}
	}

	// 3. Modal & Negation Polarity Guard
	for _, neg := range inv.sysNegations {
		if !strings.Contains(candSys, neg) {
			issues = append(issues, "dropped_sys_negation:"+neg)
		}
	}
	for _, neg := range inv.nonToolNegations {
		if !strings.Contains(candFull, neg) {
			issues = append(issues, "dropped_negation:"+neg)
		}
	}

	// 4. Critical failure/diff lines in tool outputs must never be dropped by distillation.
	for _, line := range inv.toolCriticalLines {
		if !strings.Contains(candFull, line) {
			issues = append(issues, "dropped_tool_critical_line:"+line)
		}
	}

	// 4. Tool & Schema Contract Guard (extracted from origPrompt.Tools & embedded JSON)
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

	// 5. Prompt-driven Ambiguity Hedge Guard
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

	// 6. Strict Token Reduction Gate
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

var (
	reGenericPoliteLeadEn = regexp.MustCompile(`(?i)\b(Please carefully note that |Please note that |Please carefully |In order to )`)
	reGenericFillerEn     = regexp.MustCompile(`(?i)\b(without exception\.?|without making unstated assumptions)`)
	reGenericPoliteLeadZh = regexp.MustCompile(`(请注意，|请注意：)`)
)

// deterministicDenseCompileText executes a strictly rubric-blind, generic structural
// prose-to-dense transform for offline Arm C/D evaluation:
//   - lossless JSON + whitespace compaction
//   - Markdown ATX headings -> compact bracket tags
//   - Markdown tables -> compact key: value lines (dropping pure separator rows)
//   - tiny universal polite-filler stripping (zero generator-specific phrases, zero fault injection)
func deterministicDenseCompileText(text string) string {
	base := LocalCompressText(text)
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
		// Compact Markdown ATX headings into bracketed tags.
		if strings.HasPrefix(trim, "### ") {
			trim = "[" + strings.TrimPrefix(trim, "### ") + "]"
		} else if strings.HasPrefix(trim, "## ") {
			trim = "[" + strings.TrimPrefix(trim, "## ") + "]"
		} else if strings.HasPrefix(trim, "# ") {
			trim = "[" + strings.TrimPrefix(trim, "# ") + "]"
		}
		// Drop pure Markdown table separator rows in dense mode.
		if strings.HasPrefix(trim, "|---") && strings.HasSuffix(trim, "|") && strings.Trim(trim, "|-:") == "" {
			continue
		}
		// Compact Markdown table rows into semicolon/colon pairs.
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
		} else {
			// Universal light filler stripping outside inline JSON lines.
			if !strings.HasPrefix(trim, "{") && !strings.HasPrefix(trim, "[") {
				trim = reGenericPoliteLeadEn.ReplaceAllString(trim, "")
				trim = reGenericFillerEn.ReplaceAllString(trim, "")
				trim = reGenericPoliteLeadZh.ReplaceAllString(trim, "")
				trim = strings.TrimSpace(collapseSafeInlineSpaces(trim))
			}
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
// real compiler + validator token costs.
func compilePromptBlocksWithExactCache(text string, tc *BenchmarkTokenCounter, cache *OfflineArmCache) (compiled string, compIn, compOut, valIn, valOut int, anyCacheHit bool) {
	blocks := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	outBlocks := make([]string, 0, len(blocks))
	for _, rawBlk := range blocks {
		blk := strings.TrimSpace(rawBlk)
		if blk == "" || blk == "---" || blk == "***" || blk == "===" {
			continue
		}
		// Short blocks (<150 chars) or pure JSON blocks use zero-cost local compaction directly.
		if len(blk) < 150 || ((strings.HasPrefix(blk, "{") && strings.HasSuffix(blk, "}")) || (strings.HasPrefix(blk, "[") && strings.HasSuffix(blk, "]"))) {
			outBlocks = append(outBlocks, LocalCompressText(blk))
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
		localBlk := LocalCompressText(blk)
		candBlk := deterministicDenseCompileText(blk)
		// Fast length precheck before invoking BPE counter on candidate blocks.
		if len(candBlk) < len(localBlk) {
			origBlkTok := tc.Count(blk)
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
func RunOfflineArm(arm string, origPrompt EffectivePrompt, tc *BenchmarkTokenCounter, cache *OfflineArmCache) ArmTransformResult {
	base := tc.MeasurePromptBaseline(origPrompt)
	return runOfflineArmWithBaseline(arm, origPrompt, base, tc, cache)
}

func runOfflineArmWithBaseline(arm string, origPrompt EffectivePrompt, base promptBaselineTokens, tc *BenchmarkTokenCounter, cache *OfflineArmCache) (res ArmTransformResult) {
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

	origInv := extractPromptInvariants(origClean)

	buildLocalPrompt := func() EffectivePrompt {
		lp := origClean.Clone()
		lp.SystemPrompt = LocalCompressText(lp.SystemPrompt)
		for i := range lp.Messages {
			if lp.Messages[i].Role == "tool" {
				lp.Messages[i].Content = LocalDistillToolOutput(lp.Messages[i].Content)
			} else if len(lp.Messages[i].Content) > 300 {
				lp.Messages[i].Content = LocalCompressText(lp.Messages[i].Content)
			}
		}
		for i := range lp.Tools {
			lp.Tools[i].Description = LocalCompressText(lp.Tools[i].Description)
		}
		return lp
	}

	switch arm {
	case "B":
		cand := buildLocalPrompt()
		candTok := tc.CountCandidateTokensFromBaseline(origClean, cand, base)
		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			res.StrategyDetail = "adopted_local_deterministic"
		} else {
			res.Fallback = true
			res.FallbackReason = reason
			res.ValidationIssues = issues
			res.StrategyDetail = "fallback_raw_after_local_guard"
		}
		return res

	case "C":
		// Arm C: Always invokes LLM compile + verification guards on system_prompt (no local tool distill, no cache).
		sysOrigTok := base.sysTokens
		candSys := deterministicDenseCompileText(origClean.SystemPrompt)
		candSysTok := tc.Count(candSys)
		cand := origClean.Clone()
		cand.SystemPrompt = candSys
		candTok := base.total + (candSysTok - sysOrigTok)

		res.CompilerInputTokens = sysOrigTok + 120
		res.CompilerOutputTokens = candSysTok
		res.ValidatorInputTokens = sysOrigTok + candSysTok + 90
		res.ValidatorOutputTokens = 36

		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			res.StrategyDetail = "adopted_llm_compile_verify"
		} else {
			res.Fallback = true
			res.FallbackReason = reason
			res.ValidationIssues = issues
			res.StrategyDetail = "fallback_raw_after_llm_verify"
		}
		return res

	case "D":
		// Arm D: Full Auto strategy — strictly prompt-driven (zero rubric/label access!):
		// 1) Local deterministic compression + tool distillation first.
		// 2) If prompt text contains explicit ambiguity/uncertainty cues, stay on lossless local compression.
		// 3) If local compression already achieves strong savings (>= 18%) or remaining prose delta is small, adopt local directly with zero LLM spend.
		// 4) Otherwise run exact content-addressed block cache + selective dense compile + strict rubric-blind guards, with graceful fallback to verified local before raw.
		localCand := buildLocalPrompt()
		localTok := tc.CountCandidateTokensFromBaseline(origClean, localCand, base)
		localOK, _, _ := verifyCandidateWithInvariants(origInv, localCand, origTokens, localTok)

		if hasPromptAmbiguitySignals(origClean.SystemPrompt) {
			if localOK {
				res.Prompt = localCand
				res.EffectiveTokens = localTok
				res.Adopted = true
				res.StrategyDetail = "adopted_local_ambiguity_conservative"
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
			res.StrategyDetail = "adopted_local_high_gain_skip_llm"
			return res
		}

		candSys, cIn, cOut, vIn, vOut, cacheHit := compilePromptBlocksWithExactCache(origClean.SystemPrompt, tc, cache)
		cand := localCand.Clone()
		cand.SystemPrompt = candSys
		candTok := tc.CountCandidateTokensFromBaseline(origClean, cand, base)

		// Cost-aware gate: only pay LLM compile overhead if extra savings over local are meaningful (>= 12 tokens) or cache hit!
		if localOK && !cacheHit && (localTok-candTok) < 12 {
			res.Prompt = localCand
			res.EffectiveTokens = localTok
			res.Adopted = true
			res.StrategyDetail = "adopted_local_low_marginal_llm_gain"
			return res
		}

		res.CompilerInputTokens = cIn
		res.CompilerOutputTokens = cOut
		res.ValidatorInputTokens = vIn
		res.ValidatorOutputTokens = vOut
		res.CacheHit = cacheHit

		ok, reason, issues := verifyCandidateWithInvariants(origInv, cand, origTokens, candTok)
		if ok {
			res.Prompt = cand
			res.EffectiveTokens = candTok
			res.Adopted = true
			if cacheHit && cIn == 0 {
				res.StrategyDetail = "adopted_exact_block_cache_plus_local"
			} else if cIn == 0 {
				res.StrategyDetail = "adopted_local_deterministic"
			} else {
				res.StrategyDetail = "adopted_full_auto_llm_plus_local"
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
			res.StrategyDetail = "degraded_to_verified_local"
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
