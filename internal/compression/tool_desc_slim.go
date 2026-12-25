package compression

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

const (
	minSlimToolDescRunes        = 140
	minSlimToolDescSavingsBytes = 24
	minSlimToolDescSavingsPct   = 10
)

var (
	// Section headings introducing parameter documentation blocks.
	slimParamSectionHeadings = map[string]bool{
		"args":               true,
		"arguments":          true,
		"parameters":         true,
		"params":             true,
		"input schema":       true,
		"input parameters":   true,
		"inputs":             true,
		"query parameters":   true,
		"request parameters": true,
		"parameter details":  true,
		"fields":             true,
		"options":            true,
		"参数":                 true,
		"输入参数":               true,
		"请求参数":               true,
		"参数说明":               true,
	}

	// Known non-parameter section headings that terminate a parameter block.
	slimOtherSectionHeadings = map[string]bool{
		"returns":     true,
		"return":      true,
		"output":      true,
		"outputs":     true,
		"response":    true,
		"raises":      true,
		"errors":      true,
		"exceptions":  true,
		"notes":       true,
		"note":        true,
		"example":     true,
		"examples":    true,
		"usage":       true,
		"warning":     true,
		"warnings":    true,
		"caution":     true,
		"important":   true,
		"constraints": true,
		"limits":      true,
		"limitations": true,
		"security":    true,
		"see also":    true,
		"返回值":         true,
		"返回":          true,
		"输出":          true,
		"错误":          true,
		"异常":          true,
		"注意":          true,
		"注意事项":        true,
		"示例":          true,
		"用法":          true,
		"限制":          true,
	}

	// Parameter line parsers:
	//   1) Sphinx `:param name: desc` or `:type name: str`
	slimSphinxParamRE = regexp.MustCompile(`^[\t ]*:(param|parameter|arg|argument|key|keyword|type)\s+([A-Za-z_][A-Za-z0-9_.-]*)\s*:\s*(.*)$`)
	//   2) Google / Markdown bullet / numbered list:
	//      - `name` (type, optional): desc
	//      * **name** (str) - desc
	//      name (int): desc
	slimParamEntryRE = regexp.MustCompile(`^([\t ]*)(?:(?:[-*+•]|\d+[.)])[\t ]+)?(?:\*\*|\__)?` + "`?" + `([A-Za-z_][A-Za-z0-9_.-]*)` + "`?" + `(?:\*\*|\__)?(?:[\t ]*(?:\(([^)]*)\)|\[([^\]]*)\]))?[\t ]*(?::(?:\s|$)|(?:--|—|–|-)[\t ]+)(.*)$`)
	//   3) NumPy style header line: `name : str, optional`
	slimNumPyEntryRE = regexp.MustCompile(`^([\t ]*)` + "`?" + `([A-Za-z_][A-Za-z0-9_.-]*)` + "`?" + `[\t ]+:[\t ]+(.+)$`)
	//   4) NumPy section underline (`----`, `====`)
	slimSectionUnderlineRE = regexp.MustCompile(`^[\t ]*(?:-{3,}|={3,}|~{3,})[\t ]*$`)
	//   5) Markdown table separator row (`| --- | --- |`)
	slimTableSepRE = regexp.MustCompile(`^\|?(?:[\t ]*:?-{2,}:?[\t ]*\|)+[\t ]*:?-{2,}:?[\t ]*\|?$`)

	// Generic returns boilerplate sentences that carry zero unique technical details.
	slimGenericReturnsLineRE = regexp.MustCompile(`(?i)^(?:returns?\s+(?:a\s+|the\s+)?(?:json\s+)?(?:object|string|dict(?:ionary)?|payload|response|result|output|data)(?:\s+(?:containing|with|representing)\s+(?:the\s+)?(?:requested\s+|matching\s+|formatted\s+)?(?:result|results|response|output|data|information|details|object|items))?\.?|返回(?:一个)?\s*JSON\s*(?:对象|字符串|响应|结果)[。.]?)$`)

	// Redundant leading decorative labels (e.g. `**Description:** `, `## Overview`)
	slimLeadingDescLabelRE = regexp.MustCompile(`(?i)^(?:#{1,6}[\t ]+)?(?:\*\*|__)?(?:description|overview|summary|about)(?:\*\*|__)?[\t ]*[:：][\t ]*`)

	slimSafetyZHMarkers = []string{"禁止", "不得", "严禁", "必须", "不可", "不要", "切勿", "警告", "废弃", "仅限", "仅支持"}
	slimSafetyENPhrases = []string{
		"must not", "must", "never", "do not", "don't", "don’t", "cannot", "can't", "can’t",
		"forbidden", "forbid", "prohibited", "prohibit", "disallowed", "disallow",
		"warning", "caution", "deprecated",
		"only allow", "only accept", "only valid", "only use", "only when", "only if", "only for",
	}

	// Verbose filler openers that add zero semantic value when not preceded by a negation/condition.
	slimFillerOpeners = []struct {
		prefix      string
		replacement string
		capitalize  bool
		caseFold    bool
	}{
		{prefix: "use this tool when you want to ", capitalize: true, caseFold: true},
		{prefix: "use this tool when you need to ", capitalize: true, caseFold: true},
		{prefix: "use this tool in order to ", capitalize: true, caseFold: true},
		{prefix: "use this tool to ", capitalize: true, caseFold: true},
		{prefix: "call this tool when you want to ", capitalize: true, caseFold: true},
		{prefix: "call this tool when you need to ", capitalize: true, caseFold: true},
		{prefix: "call this tool to ", capitalize: true, caseFold: true},
		{prefix: "invoke this tool to ", capitalize: true, caseFold: true},
		{prefix: "this tool allows you to ", capitalize: true, caseFold: true},
		{prefix: "this tool enables you to ", capitalize: true, caseFold: true},
		{prefix: "this tool lets you ", capitalize: true, caseFold: true},
		{prefix: "this tool is used to ", capitalize: true, caseFold: true},
		{prefix: "this tool can be used to ", capitalize: true, caseFold: true},
		{prefix: "this tool provides the ability to ", capitalize: true, caseFold: true},
		{prefix: "this tool helps you ", capitalize: true, caseFold: true},
		{prefix: "this tool will ", capitalize: true, caseFold: true},
		{prefix: "this function allows you to ", capitalize: true, caseFold: true},
		{prefix: "this function is used to ", capitalize: true, caseFold: true},
		{prefix: "this endpoint allows you to ", capitalize: true, caseFold: true},
		{prefix: "a tool that allows you to ", capitalize: true, caseFold: true},
		{prefix: "a tool to ", capitalize: true, caseFold: true},
		{prefix: "helper tool to ", capitalize: true, caseFold: true},
		{prefix: "utility tool to ", capitalize: true, caseFold: true},
		{prefix: "当你需要时可以使用此工具来", capitalize: false, caseFold: false},
		{prefix: "当你需要时可以使用该工具来", capitalize: false, caseFold: false},
		{prefix: "使用此工具来", capitalize: false, caseFold: false},
		{prefix: "使用该工具来", capitalize: false, caseFold: false},
		{prefix: "使用此工具以", capitalize: false, caseFold: false},
		{prefix: "使用该工具以", capitalize: false, caseFold: false},
		{prefix: "此工具允许你", capitalize: false, caseFold: false},
		{prefix: "该工具允许你", capitalize: false, caseFold: false},
		{prefix: "该工具可以帮你", capitalize: false, caseFold: false},
		{prefix: "此工具用于", capitalize: false, caseFold: false},
		{prefix: "该工具用于", capitalize: false, caseFold: false},
		{prefix: "本工具用于", capitalize: false, caseFold: false},
	}

	slimReturnsPrefixRules = []struct {
		prefix      string
		replacement string
	}{
		{prefix: "returns a json object containing the ", replacement: "Returns JSON: "},
		{prefix: "returns a json object containing ", replacement: "Returns JSON: "},
		{prefix: "returns a json object with the ", replacement: "Returns JSON: "},
		{prefix: "returns a json object with ", replacement: "Returns JSON: "},
		{prefix: "returns a json array containing the ", replacement: "Returns JSON array: "},
		{prefix: "returns a json array containing ", replacement: "Returns JSON array: "},
		{prefix: "returns a json representation of the ", replacement: "Returns JSON of "},
		{prefix: "returns a json representation of ", replacement: "Returns JSON of "},
	}

	slimStopWords = map[string]bool{
		"a": true, "an": true, "the": true, "of": true, "for": true, "to": true,
		"in": true, "on": true, "at": true, "by": true, "with": true, "from": true,
		"as": true, "is": true, "are": true, "be": true, "this": true, "that": true,
		"it": true, "its": true, "or": true, "and": true, "if": true, "whether": true,
		"string": true, "str": true, "int": true, "integer": true, "number": true,
		"float": true, "bool": true, "boolean": true, "array": true, "list": true,
		"object": true, "dict": true, "any": true, "optional": true, "param": true,
		"parameter": true, "argument": true, "arg": true, "field": true, "value": true,
		"specifies": true, "specify": true, "specified": true, "indicates": true,
		"used": true, "use": true, "set": true, "sets": true, "provide": true,
		"provided": true, "give": true, "given": true, "target": true,
	}

	slimGenericTypeWords = map[string]bool{
		"string": true, "str": true, "int": true, "integer": true, "number": true,
		"float": true, "double": true, "bool": true, "boolean": true, "array": true,
		"list": true, "object": true, "dict": true, "map": true, "any": true,
		"null": true, "none": true, "optional": true, "required": true,
	}
)

type schemaPropInfo struct {
	name        string
	desc        string
	required    bool
	hasDefault  bool
	hasPattern  bool
	hasExamples bool
	corpus      string
	corpusLower string
	words       map[string]bool
	cjkBigrams  map[string]bool
}

type parsedParamEntry struct {
	paramName   string
	typeAnnot   string
	body        string
	rawLines    []string
	isSphinxTyp bool
}

// SlimToolDescription performs <1ms, strictly deterministic, idempotent slimming of
// verbose MCP / FastMCP / OpenAPI / Pydantic tool descriptions.
//
// Safety invariants:
//   - Skips short descriptions (< 140 runes) or savings < 24 bytes / < 10%.
//   - Never alters code fences, inline backticked literals, parameter names not in schema,
//     types, enums, defaults, regexes, numeric ranges, URLs, file paths, HTTP status codes,
//     error codes, or negation/safety constraints ("MUST NOT", "never", "required", "禁止", "不得").
//   - Strips redundant Args/Parameters/Arguments/Input schema sections ONLY when every
//     mentioned parameter already exists in schema["properties"], preserving any entry with
//     unique constraints, defaults, examples, or undocumented details.
func SlimToolDescription(desc string, schema map[string]any) (string, bool) {
	if len(desc) < minSlimToolDescRunes || utf8.RuneCountInString(desc) < minSlimToolDescRunes {
		return desc, false
	}
	if strings.ContainsAny(desc, "├└│") {
		return desc, false
	}

	props := extractSchemaPropInfos(schema)
	normalized := strings.ReplaceAll(desc, "\r\n", "\n")

	// Pass 1: Strip redundant parameter sections verified against schema["properties"].
	afterParams, strippedParamEntries := stripRedundantParamSections(normalized, props)

	// Pass 2: Collapse verbose filler openers/closers, redundant Markdown decoration,
	// horizontal rules, excessive blank lines, and trailing whitespace (preserving code fences/backticks).
	slimmed := slimToolDescProseAndMarkdown(afterParams)
	if slimmed == "" {
		return desc, false
	}

	// Pass 3: Verify deterministic invariants on everything that was NOT an intentionally
	// stripped redundant parameter entry, AND verify no safety/literal/numeric invariant was lost.
	if len(verification.CheckDeterministicInvariants(afterParams, slimmed, nil)) > 0 {
		// Fall back to parameter-section stripping alone if prose/markdown cleanup tripped a guard.
		if afterParams != normalized {
			fallback := collapseOuterBlankLines(afterParams)
			if fallback != "" && len(verification.CheckDeterministicInvariants(afterParams, fallback, nil)) == 0 {
				slimmed = fallback
			} else {
				return desc, false
			}
		} else {
			return desc, false
		}
	}

	if !verifySlimmedAgainstOriginalAndSchema(desc, slimmed, strippedParamEntries, props) {
		return desc, false
	}

	savedBytes := len(desc) - len(slimmed)
	if savedBytes < minSlimToolDescSavingsBytes || savedBytes*100 < len(desc)*minSlimToolDescSavingsPct {
		return desc, false
	}
	return slimmed, true
}

func extractSchemaPropInfos(schema map[string]any) map[string]*schemaPropInfo {
	if len(schema) == 0 {
		return nil
	}
	rawProps, ok := schema["properties"].(map[string]any)
	if !ok || len(rawProps) == 0 {
		return nil
	}
	reqSet := make(map[string]bool)
	if reqList, ok := schema["required"].([]any); ok {
		for _, item := range reqList {
			if name, ok := item.(string); ok && name != "" {
				reqSet[name] = true
			}
		}
	} else if reqStrs, ok := schema["required"].([]string); ok {
		for _, name := range reqStrs {
			if name != "" {
				reqSet[name] = true
			}
		}
	}
	infos := make(map[string]*schemaPropInfo, len(rawProps))
	for name, rawProp := range rawProps {
		info := &schemaPropInfo{
			name:     name,
			required: reqSet[name],
		}
		var sb strings.Builder
		sb.WriteString(name)
		if propMap, ok := rawProp.(map[string]any); ok && propMap != nil {
			if d, ok := propMap["description"].(string); ok {
				info.desc = strings.TrimSpace(d)
			}
			_, info.hasDefault = propMap["default"]
			if pat, ok := propMap["pattern"].(string); ok && strings.TrimSpace(pat) != "" {
				info.hasPattern = true
			}
			if ex, ok := propMap["examples"].([]any); ok && len(ex) > 0 {
				info.hasExamples = true
			} else if _, ok := propMap["example"]; ok {
				info.hasExamples = true
			}
			appendSchemaCorpus(&sb, propMap, 0)
		}
		info.corpus = sb.String()
		info.corpusLower = strings.ToLower(info.corpus)
		info.words = extractSignificantWords(info.corpusLower)
		info.cjkBigrams = extractCJKBigrams(info.corpus)
		infos[name] = info
	}
	return infos
}

func appendSchemaCorpus(sb *strings.Builder, v any, depth int) {
	if v == nil || depth > 5 {
		return
	}
	switch x := v.(type) {
	case string:
		if x != "" {
			sb.WriteByte(' ')
			sb.WriteString(x)
		}
	case bool:
		sb.WriteByte(' ')
		if x {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case int, int64, float64, float32, fmt.Stringer:
		sb.WriteByte(' ')
		sb.WriteString(fmt.Sprint(x))
	case []any:
		for _, item := range x {
			appendSchemaCorpus(sb, item, depth+1)
		}
	case map[string]any:
		for _, k := range []string{
			"description", "title", "type", "format", "pattern",
			"default", "const", "enum", "example", "examples",
			"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum",
			"minLength", "maxLength", "minItems", "maxItems", "items",
			"anyOf", "oneOf", "allOf", "properties",
		} {
			if val, exists := x[k]; exists {
				appendSchemaCorpus(sb, val, depth+1)
			}
		}
	}
}

func extractSignificantWords(lower string) map[string]bool {
	words := make(map[string]bool)
	start := -1
	for i := 0; i <= len(lower); i++ {
		isWord := i < len(lower) && ((lower[i] >= 'a' && lower[i] <= 'z') || (lower[i] >= '0' && lower[i] <= '9') || lower[i] == '_')
		if isWord {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			w := lower[start:i]
			start = -1
			if len(w) <= 1 || slimStopWords[w] {
				continue
			}
			words[w] = true
			if strings.HasSuffix(w, "s") && len(w) > 3 {
				words[w[:len(w)-1]] = true
			}
		}
	}
	return words
}

func extractCJKBigrams(s string) map[string]bool {
	var runes []rune
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			runes = append(runes, r)
		}
	}
	if len(runes) == 0 {
		return nil
	}
	out := make(map[string]bool, len(runes))
	for i := 0; i < len(runes); i++ {
		out[string(runes[i])] = true
		if i+1 < len(runes) {
			out[string(runes[i:i+2])] = true
		}
	}
	return out
}

func isFenceLine(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func normalizeHeadingCandidate(line string) (label string, hasExplicitMarker bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, "#") {
		i := 0
		for i < len(trimmed) && trimmed[i] == '#' {
			i++
		}
		if i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
			hasExplicitMarker = true
			trimmed = strings.TrimSpace(trimmed[i:])
			// Strip optional trailing ATX hashes.
			trimmed = strings.TrimRight(trimmed, "# \t")
		}
	}
	if (strings.HasPrefix(trimmed, "**") && strings.HasSuffix(trimmed, "**") && len(trimmed) > 4) ||
		(strings.HasPrefix(trimmed, "__") && strings.HasSuffix(trimmed, "__") && len(trimmed) > 4) {
		hasExplicitMarker = true
		trimmed = strings.TrimSpace(trimmed[2 : len(trimmed)-2])
	}
	if strings.HasSuffix(trimmed, ":") || strings.HasSuffix(trimmed, "：") {
		hasExplicitMarker = true
		trimmed = strings.TrimRight(trimmed, ":： \t")
		// Handle `**Args**:` where colon was outside bold markers.
		if (strings.HasPrefix(trimmed, "**") && strings.HasSuffix(trimmed, "**") && len(trimmed) > 4) ||
			(strings.HasPrefix(trimmed, "__") && strings.HasSuffix(trimmed, "__") && len(trimmed) > 4) {
			trimmed = strings.TrimSpace(trimmed[2 : len(trimmed)-2])
		}
	}
	return strings.ToLower(strings.TrimSpace(trimmed)), hasExplicitMarker
}

func isParamSectionHeadingLine(lines []string, idx int) (matched bool, consumeUnderline bool) {
	label, hasMarker := normalizeHeadingCandidate(lines[idx])
	if !slimParamSectionHeadings[label] {
		return false, false
	}
	if hasMarker {
		if idx+1 < len(lines) && slimSectionUnderlineRE.MatchString(lines[idx+1]) {
			return true, true
		}
		return true, false
	}
	if idx+1 < len(lines) && slimSectionUnderlineRE.MatchString(lines[idx+1]) {
		return true, true
	}
	return false, false
}

func isOtherSectionHeadingLine(lines []string, idx int) bool {
	trimmed := strings.TrimSpace(lines[idx])
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "#") {
		i := 0
		for i < len(trimmed) && trimmed[i] == '#' {
			i++
		}
		if i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
			return true
		}
	}
	label, hasMarker := normalizeHeadingCandidate(lines[idx])
	if slimOtherSectionHeadings[label] {
		if hasMarker || (idx+1 < len(lines) && slimSectionUnderlineRE.MatchString(lines[idx+1])) {
			return true
		}
	}
	return false
}

func slimLeadingIndentWidth(line string) int {
	w := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			w++
		} else if line[i] == '\t' {
			w += 4
		} else {
			break
		}
	}
	return w
}

func stripRedundantParamSections(text string, props map[string]*schemaPropInfo) (string, []parsedParamEntry) {
	if len(props) == 0 {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	var strippedAll []parsedParamEntry

	inFence := false
	var fenceChar byte
	fenceLen := 0

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if ch, n, ok := isFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
			} else if ch == fenceChar && n >= fenceLen && strings.Trim(trimmed, string(ch)) == "" {
				inFence = false
			}
			out = append(out, lines[i])
			i++
			continue
		}
		if inFence {
			out = append(out, lines[i])
			i++
			continue
		}

		// Case A: Explicit parameter section heading (`Args:`, `## Parameters`, `Parameters\n---`).
		if isHeading, hasUnderline := isParamSectionHeadingLine(lines, i); isHeading {
			bodyStart := i + 1
			if hasUnderline {
				bodyStart = i + 2
			}
			entries, nextIdx, isTable, tableHeaderLines, okSection := parseParamSectionBody(lines, bodyStart, props)
			if okSection && len(entries) > 0 && allEntriesInSchema(entries, props) {
				var keptEntries []parsedParamEntry
				var droppedHere []parsedParamEntry
				for _, entry := range entries {
					if isParamEntryRedundant(entry, props[entry.paramName]) {
						droppedHere = append(droppedHere, entry)
					} else {
						keptEntries = append(keptEntries, entry)
					}
				}
				if len(droppedHere) > 0 {
					strippedAll = append(strippedAll, droppedHere...)
					if len(keptEntries) > 0 {
						out = append(out, "Parameters:")
						if isTable && len(tableHeaderLines) > 0 {
							out = append(out, tableHeaderLines...)
						}
						for _, ke := range keptEntries {
							out = append(out, ke.rawLines...)
						}
					}
					i = nextIdx
					continue
				}
			}
		}

		// Case B: Embedded Sphinx `:param name: ...` / `:type name: ...` block without heading.
		if slimSphinxParamRE.MatchString(lines[i]) {
			entries, nextIdx := parseSphinxParamRun(lines, i)
			if len(entries) > 0 && allEntriesInSchema(entries, props) {
				var keptEntries []parsedParamEntry
				var droppedHere []parsedParamEntry
				for _, entry := range entries {
					if isParamEntryRedundant(entry, props[entry.paramName]) {
						droppedHere = append(droppedHere, entry)
					} else {
						keptEntries = append(keptEntries, entry)
					}
				}
				if len(droppedHere) > 0 {
					strippedAll = append(strippedAll, droppedHere...)
					for _, ke := range keptEntries {
						out = append(out, ke.rawLines...)
					}
					i = nextIdx
					continue
				}
			}
		}

		out = append(out, lines[i])
		i++
	}

	if len(strippedAll) == 0 {
		return text, nil
	}
	return strings.Join(out, "\n"), strippedAll
}

func parseSphinxParamRun(lines []string, start int) ([]parsedParamEntry, int) {
	var entries []parsedParamEntry
	i := start
	for i < len(lines) {
		m := slimSphinxParamRE.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		kind := strings.ToLower(m[1])
		name := m[2]
		body := strings.TrimSpace(m[3])
		raw := []string{lines[i]}
		baseIndent := slimLeadingIndentWidth(lines[i])
		i++
		for i < len(lines) {
			if strings.TrimSpace(lines[i]) == "" || slimSphinxParamRE.MatchString(lines[i]) || isOtherSectionHeadingLine(lines, i) {
				break
			}
			if _, _, ok := isFenceLine(strings.TrimSpace(lines[i])); ok {
				break
			}
			if slimLeadingIndentWidth(lines[i]) > baseIndent {
				raw = append(raw, lines[i])
				if body != "" {
					body += " " + strings.TrimSpace(lines[i])
				} else {
					body = strings.TrimSpace(lines[i])
				}
				i++
				continue
			}
			break
		}
		entries = append(entries, parsedParamEntry{
			paramName:   name,
			body:        body,
			rawLines:    raw,
			isSphinxTyp: kind == "type",
		})
	}
	return entries, i
}

func isInlineNonParamSectionLabel(line string, props map[string]*schemaPropInfo) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	// Strip optional bold wrapper before checking `Note: ...`, `Returns: ...`, `Warning: ...`.
	cand := trimmed
	if strings.HasPrefix(cand, "**") {
		if end := strings.Index(cand[2:], "**"); end > 0 {
			inner := strings.TrimSpace(cand[2 : 2+end])
			rest := strings.TrimSpace(cand[4+end:])
			if strings.HasSuffix(inner, ":") || strings.HasSuffix(inner, "：") || strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：") {
				cand = strings.TrimRight(inner, ":： \t") + ":"
			}
		}
	}
	colon := strings.IndexAny(cand, ":：")
	if colon <= 0 {
		return false
	}
	prefix := strings.ToLower(strings.TrimSpace(cand[:colon]))
	if !slimOtherSectionHeadings[prefix] && prefix != "tip" && prefix != "tips" {
		return false
	}
	if props != nil {
		if _, isSchemaProp := props[strings.TrimSpace(cand[:colon])]; isSchemaProp {
			return false
		}
	}
	return true
}

func parseParamSectionBody(lines []string, start int, props map[string]*schemaPropInfo) (entries []parsedParamEntry, nextIdx int, isTable bool, tableHeaderLines []string, ok bool) {
	i := start
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i >= len(lines) {
		return nil, start, false, nil, false
	}

	// Check Markdown parameter table format first.
	if i+1 < len(lines) && strings.Contains(lines[i], "|") && slimTableSepRE.MatchString(strings.TrimSpace(lines[i+1])) {
		hdrCells := splitMarkdownTableRow(lines[i])
		if len(hdrCells) >= 2 && isParamTableHeader(hdrCells[0]) {
			tableHeaderLines = []string{lines[i], lines[i+1]}
			descCol := len(hdrCells) - 1
			typeCol := -1
			reqCol := -1
			for c := 1; c < len(hdrCells); c++ {
				lc := strings.ToLower(strings.TrimSpace(hdrCells[c]))
				switch {
				case strings.Contains(lc, "desc") || strings.Contains(lc, "说明") || strings.Contains(lc, "描述"):
					descCol = c
				case strings.Contains(lc, "type") || strings.Contains(lc, "类型"):
					typeCol = c
				case strings.Contains(lc, "req") || strings.Contains(lc, "必填"):
					reqCol = c
				}
			}
			j := i + 2
			for j < len(lines) {
				t := strings.TrimSpace(lines[j])
				if t == "" || !strings.Contains(t, "|") {
					break
				}
				cells := splitMarkdownTableRow(lines[j])
				if len(cells) < 2 {
					return nil, start, false, nil, false
				}
				pName := cleanTableParamName(cells[0])
				if !isValidParamIdent(pName) {
					return nil, start, false, nil, false
				}
				var annotParts []string
				if typeCol >= 0 && typeCol < len(cells) && cells[typeCol] != "" {
					annotParts = append(annotParts, cells[typeCol])
				}
				if reqCol >= 0 && reqCol < len(cells) {
					rv := strings.ToLower(strings.TrimSpace(cells[reqCol]))
					if rv == "yes" || rv == "true" || rv == "required" || rv == "是" {
						annotParts = append(annotParts, "required")
					}
				}
				body := ""
				if descCol >= 0 && descCol < len(cells) {
					body = strings.TrimSpace(cells[descCol])
				}
				entries = append(entries, parsedParamEntry{
					paramName: pName,
					typeAnnot: strings.Join(annotParts, ", "),
					body:      body,
					rawLines:  []string{lines[j]},
				})
				j++
			}
			if len(entries) > 0 {
				return entries, j, true, tableHeaderLines, true
			}
		}
	}

	// Parse Google / Markdown list / NumPy / Sphinx entries.
	sectionEntryIndent := -1
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			// Look ahead past consecutive blank lines to see if the parameter list continues.
			peek := i + 1
			for peek < len(lines) && strings.TrimSpace(lines[peek]) == "" {
				peek++
			}
			if peek >= len(lines) || isOtherSectionHeadingLine(lines, peek) || isAnyParamHeading(lines, peek) || isInlineNonParamSectionLabel(lines[peek], props) {
				i = peek
				break
			}
			if _, _, okFence := isFenceLine(strings.TrimSpace(lines[peek])); okFence {
				i = peek
				break
			}
			if looksLikeParamEntryStart(lines[peek]) {
				i = peek
				continue
			}
			// Blank line followed by plain prose ends the parameter section safely.
			i = peek
			break
		}
		if _, _, okFence := isFenceLine(trimmed); okFence {
			break
		}
		if isOtherSectionHeadingLine(lines, i) || isAnyParamHeading(lines, i) || isInlineNonParamSectionLabel(line, props) {
			break
		}
		if isHRRuleLine(trimmed) {
			break
		}

		// Sphinx entry inside a headed section.
		if m := slimSphinxParamRE.FindStringSubmatch(line); m != nil {
			kind := strings.ToLower(m[1])
			entry := parsedParamEntry{
				paramName:   m[2],
				body:        strings.TrimSpace(m[3]),
				rawLines:    []string{line},
				isSphinxTyp: kind == "type",
			}
			baseIndent := slimLeadingIndentWidth(line)
			i++
			i = consumeEntryContinuations(lines, i, baseIndent, props, &entry)
			entries = append(entries, entry)
			continue
		}

		// Google / Markdown bullet / colon / dash entry.
		if m := slimParamEntryRE.FindStringSubmatch(line); m != nil {
			indent := slimLeadingIndentWidth(m[1])
			if sectionEntryIndent < 0 {
				sectionEntryIndent = indent
			}
			typeAnnot := strings.TrimSpace(m[3])
			if typeAnnot == "" {
				typeAnnot = strings.TrimSpace(m[4])
			}
			entry := parsedParamEntry{
				paramName: m[2],
				typeAnnot: typeAnnot,
				body:      strings.TrimSpace(m[5]),
				rawLines:  []string{line},
			}
			i++
			i = consumeEntryContinuations(lines, i, indent, props, &entry)
			entries = append(entries, entry)
			continue
		}

		// NumPy style `name : type` followed by indented description.
		if m := slimNumPyEntryRE.FindStringSubmatch(line); m != nil {
			indent := slimLeadingIndentWidth(m[1])
			if sectionEntryIndent < 0 {
				sectionEntryIndent = indent
			}
			entry := parsedParamEntry{
				paramName: m[2],
				typeAnnot: strings.TrimSpace(m[3]),
				rawLines:  []string{line},
			}
			i++
			i = consumeEntryContinuations(lines, i, indent, props, &entry)
			entries = append(entries, entry)
			continue
		}

		// Unparseable line inside the section: stop section cleanly if we already parsed
		// entries (preserving trailing prose), otherwise abort stripping this section.
		if len(entries) == 0 {
			return nil, start, false, nil, false
		}
		break
	}
	if len(entries) == 0 {
		return nil, start, false, nil, false
	}
	return entries, i, false, nil, true
}

func consumeEntryContinuations(lines []string, i, baseIndent int, props map[string]*schemaPropInfo, entry *parsedParamEntry) int {
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			break
		}
		if _, _, okFence := isFenceLine(trimmed); okFence {
			break
		}
		if isOtherSectionHeadingLine(lines, i) || isAnyParamHeading(lines, i) || isInlineNonParamSectionLabel(lines[i], props) || isHRRuleLine(trimmed) {
			break
		}
		ind := slimLeadingIndentWidth(lines[i])
		if ind <= baseIndent {
			break
		}
		// Do not swallow a nested/sibling bullet param entry at deeper indent if it starts a new param.
		if (strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ")) && slimParamEntryRE.MatchString(lines[i]) {
			break
		}
		entry.rawLines = append(entry.rawLines, lines[i])
		if entry.body != "" {
			entry.body += " " + trimmed
		} else {
			entry.body = trimmed
		}
		i++
	}
	return i
}

func isAnyParamHeading(lines []string, idx int) bool {
	ok, _ := isParamSectionHeadingLine(lines, idx)
	return ok
}

func looksLikeParamEntryStart(line string) bool {
	return slimSphinxParamRE.MatchString(line) || slimParamEntryRE.MatchString(line) || slimNumPyEntryRE.MatchString(line)
}

func splitMarkdownTableRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isParamTableHeader(cell string) bool {
	lc := strings.ToLower(strings.Trim(strings.TrimSpace(cell), "*_` "))
	switch lc {
	case "param", "parameter", "parameters", "name", "argument", "arguments", "arg", "field", "property", "参数", "参数名", "字段":
		return true
	default:
		return false
	}
}

func cleanTableParamName(cell string) string {
	s := strings.TrimSpace(cell)
	s = strings.Trim(s, "*_` ")
	return s
}

func isValidParamIdent(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func allEntriesInSchema(entries []parsedParamEntry, props map[string]*schemaPropInfo) bool {
	if len(entries) == 0 || len(props) == 0 {
		return false
	}
	for _, e := range entries {
		if _, ok := props[e.paramName]; !ok {
			return false
		}
	}
	return true
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func matchASCIIPhraseAt(s string, pos int, lowerPhrase string) (int, bool) {
	if pos > 0 && isASCIIWordByte(s[pos-1]) {
		return 0, false
	}
	i := pos
	j := 0
	for j < len(lowerPhrase) {
		if i >= len(s) {
			return 0, false
		}
		pb := lowerPhrase[j]
		if pb == ' ' {
			wsStart := i
			for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
				i++
			}
			if i == wsStart {
				return 0, false
			}
			j++
			continue
		}
		sb := s[i]
		if sb >= 'A' && sb <= 'Z' {
			sb += 'a' - 'A'
		}
		if sb != pb {
			return 0, false
		}
		i++
		j++
	}
	if i < len(s) && isASCIIWordByte(s[i]) {
		return 0, false
	}
	return i, true
}

func countSafetyConstraints(s string) int {
	count := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b >= utf8.RuneSelf {
			matchedZH := false
			for _, m := range slimSafetyZHMarkers {
				if strings.HasPrefix(s[i:], m) {
					count++
					i += len(m)
					matchedZH = true
					break
				}
			}
			if !matchedZH {
				_, w := utf8.DecodeRuneInString(s[i:])
				i += w
			}
			continue
		}
		lb := b
		if lb >= 'A' && lb <= 'Z' {
			lb += 'a' - 'A'
		}
		if (lb == 'm' || lb == 'n' || lb == 'd' || lb == 'c' || lb == 'f' || lb == 'p' || lb == 'w' || lb == 'o') && (i == 0 || !isASCIIWordByte(s[i-1])) {
			matched := false
			for _, phrase := range slimSafetyENPhrases {
				if phrase[0] != lb {
					continue
				}
				if end, ok := matchASCIIPhraseAt(s, i, phrase); ok {
					count++
					i = end
					matched = true
					break
				}
			}
			if matched {
				continue
			}
		}
		i++
	}
	return count
}

func hasSafetyConstraint(s string) bool {
	return countSafetyConstraints(s) > 0
}

func hasAnyWordHint(s string, asciiPhrases []string, zhMarkers []string) bool {
	for _, m := range zhMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf {
			continue
		}
		if i > 0 && isASCIIWordByte(s[i-1]) {
			continue
		}
		lb := b
		if lb >= 'A' && lb <= 'Z' {
			lb += 'a' - 'A'
		}
		for _, p := range asciiPhrases {
			if p[0] == lb {
				if _, ok := matchASCIIPhraseAt(s, i, p); ok {
					return true
				}
			}
		}
	}
	return false
}

func hasRequiredWord(s string) bool {
	return hasAnyWordHint(s, []string{"required"}, []string{"必填", "必需"})
}

func hasDefaultHint(s string) bool {
	return hasAnyWordHint(s, []string{"default", "defaults", "default value"}, []string{"默认"})
}

func hasRegexHint(s string) bool {
	return hasAnyWordHint(s, []string{"regex", "regexp", "pattern"}, []string{"正则"})
}

func hasExampleHint(s string) bool {
	if strings.Contains(s, "示例") || strings.Contains(s, "例如") {
		return true
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= utf8.RuneSelf || (i > 0 && isASCIIWordByte(s[i-1])) {
			continue
		}
		lb := b
		if lb >= 'A' && lb <= 'Z' {
			lb += 'a' - 'A'
		}
		if lb == 'e' {
			if i+4 <= len(s) && asciiEqualFold(s[i:i+4], "e.g.") {
				return true
			}
			if _, ok := matchASCIIPhraseAt(s, i, "example"); ok {
				return true
			}
			if _, ok := matchASCIIPhraseAt(s, i, "examples"); ok {
				return true
			}
		} else if lb == 'f' {
			if _, ok := matchASCIIPhraseAt(s, i, "for example"); ok {
				return true
			}
		} else if lb == 's' {
			if _, ok := matchASCIIPhraseAt(s, i, "such as"); ok {
				return true
			}
		}
	}
	return false
}

func appendErrorCodes(dst []string, s string) []string {
	for i := 0; i < len(s); i++ {
		if i > 0 && isASCIIWordByte(s[i-1]) {
			continue
		}
		b := s[i]
		switch b {
		case 'H':
			if strings.HasPrefix(s[i:], "HTTP") {
				j := i + 4
				for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if j+3 <= len(s) && s[j] >= '1' && s[j] <= '5' && s[j+1] >= '0' && s[j+1] <= '9' && s[j+2] >= '0' && s[j+2] <= '9' && (j+3 == len(s) || !isASCIIWordByte(s[j+3])) {
					dst = append(dst, s[i:j+3])
					i = j + 2
				}
			}
		case 'E':
			if i+4 <= len(s) && s[i+1] >= 'A' && s[i+1] <= 'Z' {
				j := i + 2
				for j < len(s) && ((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9') || s[j] == '_') {
					j++
				}
				if j-i >= 4 && (j == len(s) || !isASCIIWordByte(s[j])) {
					dst = append(dst, s[i:j])
					i = j - 1
				}
			}
		case '0':
			if i+3 <= len(s) && s[i+1] == 'x' {
				j := i + 2
				for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || (s[j] >= 'a' && s[j] <= 'f') || (s[j] >= 'A' && s[j] <= 'F')) {
					j++
				}
				if j > i+2 && (j == len(s) || !isASCIIWordByte(s[j])) {
					dst = append(dst, s[i:j])
					i = j - 1
				}
			}
		}
	}
	return dst
}

// isParamEntryRedundant returns true ONLY when the entry adds zero unique information
// beyond what is already present in schema["properties"][name] (and schema["required"]).
func isParamEntryRedundant(entry parsedParamEntry, info *schemaPropInfo) bool {
	if info == nil {
		return false
	}
	rawJoined := strings.Join(entry.rawLines, "\n")

	// Never drop any entry containing a safety or negation constraint.
	if hasSafetyConstraint(rawJoined) {
		return false
	}

	// Sphinx `:type param: str` carries only type info; drop only if type words are generic/covered.
	if entry.isSphinxTyp {
		return isTypeAnnotationCovered(entry.body, info)
	}

	// If type annotation mentions `required` (or `必填`) while schema does NOT mark it required, preserve!
	if hasRequiredWord(entry.typeAnnot) && !info.required {
		return false
	}
	// If type annotation carries non-generic tokens (like defaults, regex, ranges, enums) not in schema, preserve!
	if entry.typeAnnot != "" && !isTypeAnnotationCovered(entry.typeAnnot, info) {
		return false
	}

	body := strings.TrimSpace(entry.body)
	if body == "" {
		// Pure name/type stub with no extra prose: redundant because parameter exists in schema.
		return true
	}

	// If the schema has no description at all for this parameter, keep the docstring explanation.
	if info.desc == "" {
		return false
	}

	// Preserve if body prose asserts `required` unless schema already marks it required AND it's just a simple `(required)` tag.
	if hasRequiredWord(body) {
		if !info.required {
			return false
		}
		// Even when required in schema, conditional prose like "Required when ..." must be kept.
		cleanedReq := strings.Trim(strings.ToLower(body), "().[] \t")
		if cleanedReq != "required" && !strings.Contains(info.corpusLower, "required") {
			return false
		}
	}

	// Preserve any unique backticked code literal not in schema.
	for _, code := range verification.CodeLiterals(body) {
		lit := strings.TrimSpace(code.Body)
		if lit == "" || lit == entry.paramName || slimGenericTypeWords[strings.ToLower(lit)] {
			continue
		}
		if !strings.Contains(info.corpus, lit) {
			return false
		}
	}

	// Preserve any unique quoted literal (enums, defaults, examples) not in schema.
	for _, q := range verification.QuotedTexts(body) {
		val := strings.TrimSpace(q.Value)
		if len(val) < 1 || val == entry.paramName {
			continue
		}
		if !strings.Contains(info.corpus, val) {
			return false
		}
	}

	// Preserve any unique numeric literal / range / status code not in schema.
	for _, num := range verification.ExtractStandaloneNumbers(body) {
		if !strings.Contains(info.corpus, num) {
			return false
		}
	}
	for _, code := range appendErrorCodes(nil, body) {
		if !strings.Contains(info.corpus, code) {
			return false
		}
	}

	// Preserve any unique URL, file path, env var, CLI flag, or technical identifier not in schema.
	for tok := range verification.TechnicalTokens(body) {
		if tok == entry.paramName || slimGenericTypeWords[strings.ToLower(tok)] {
			continue
		}
		if !strings.Contains(info.corpus, tok) {
			return false
		}
	}

	// Preserve unique regex, default, or example guidance not encoded in schema.
	if hasRegexHint(body) && !info.hasPattern && !hasRegexHint(info.desc) {
		return false
	}
	if hasDefaultHint(body) && !info.hasDefault && !hasDefaultHint(info.desc) {
		return false
	}
	if hasExampleHint(body) && !info.hasExamples && !hasExampleHint(info.desc) {
		return false
	}

	// Finally, require semantic overlap with schema's existing property corpus so unique prose
	// constraints or behavioral nuances not documented in schema are preserved.
	return isBodyCoveredBySchemaCorpus(body, info)
}

func isTypeAnnotationCovered(annot string, info *schemaPropInfo) bool {
	trimmed := strings.TrimSpace(annot)
	if trimmed == "" {
		return true
	}
	if hasSafetyConstraint(trimmed) {
		return false
	}
	if hasDefaultHint(trimmed) && !info.hasDefault && !hasDefaultHint(info.desc) {
		return false
	}
	if hasRegexHint(trimmed) && !info.hasPattern && !hasRegexHint(info.desc) {
		return false
	}
	for _, num := range verification.ExtractStandaloneNumbers(trimmed) {
		if !strings.Contains(info.corpus, num) {
			return false
		}
	}
	for _, q := range verification.QuotedTexts(trimmed) {
		val := strings.TrimSpace(q.Value)
		if val != "" && !strings.Contains(info.corpus, val) {
			return false
		}
	}
	for _, code := range verification.CodeLiterals(trimmed) {
		lit := strings.TrimSpace(code.Body)
		if lit == "" || lit == info.name || slimGenericTypeWords[strings.ToLower(lit)] {
			continue
		}
		if !strings.Contains(info.corpus, lit) {
			return false
		}
	}
	// Check non-generic words in type annotation (e.g. `default=...`, enum names).
	for w := range extractSignificantWords(strings.ToLower(trimmed)) {
		if slimGenericTypeWords[w] || w == "required" || w == strings.ToLower(info.name) {
			continue
		}
		if !info.words[w] && !strings.Contains(info.corpusLower, w) {
			return false
		}
	}
	return true
}

func isBodyCoveredBySchemaCorpus(body string, info *schemaPropInfo) bool {
	bodyLower := strings.ToLower(strings.TrimSpace(body))
	if bodyLower == "" {
		return true
	}
	if strings.Contains(info.corpusLower, strings.TrimRight(bodyLower, ".。")) {
		return true
	}
	words := extractSignificantWords(bodyLower)
	cjk := extractCJKBigrams(body)
	totalUnits := len(words) + len(cjk)
	if totalUnits == 0 {
		return true
	}
	matched := 0
	for w := range words {
		if info.words[w] || strings.Contains(info.corpusLower, w) {
			matched++
		}
	}
	for bg := range cjk {
		if info.cjkBigrams[bg] {
			matched++
		}
	}
	// Require >= 55% coverage of significant terms so descriptions that introduce novel
	// domain instructions are preserved verbatim.
	return matched*100 >= totalUnits*55
}

func slimToolDescProseAndMarkdown(text string) string {
	// First run inline JSON compaction and build exact protection mask (fences + inline code).
	maskPoolPtr, maskPoolBuf := acquireBoolMask(len(text))
	defer func() {
		releaseBoolMask(maskPoolPtr, maskPoolBuf, len(text))
	}()
	work, mask, _ := compactInlineJSONSpansWithMaskInto(text, maskPoolBuf)
	if mask == nil {
		mask, _, _ = buildLocalProtectionAndCodeMasksInto(work, false, maskPoolBuf, nil)
	}
	if len(mask) != len(work) {
		return text
	}

	rawLines := strings.Split(work, "\n")
	lineOffsets := make([]int, len(rawLines))
	off := 0
	for i, l := range rawLines {
		lineOffsets[i] = off
		off += len(l) + 1
	}

	outLines := make([]string, 0, len(rawLines))
	inFence := false
	var fenceChar byte
	fenceLen := 0
	firstContentLineDone := false

	for i := 0; i < len(rawLines); i++ {
		line := rawLines[i]
		startOff := lineOffsets[i]
		lineMask := mask[startOff : startOff+len(line)]
		nlMasked := startOff+len(line) < len(mask) && mask[startOff+len(line)]
		trimmed := strings.TrimSpace(line)

		if ch, n, ok := isFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
			} else if ch == fenceChar && n >= fenceLen && strings.Trim(trimmed, string(ch)) == "" {
				inFence = false
			}
			outLines = append(outLines, line)
			firstContentLineDone = true
			continue
		}
		if inFence {
			outLines = append(outLines, line)
			continue
		}

		// Collapse excessive blank lines (at most 0 between compact tool-desc lines unless
		// needed before indented code).
		if trimmed == "" && isUnmaskedRange(lineMask, 0, len(lineMask)) && !nlMasked {
			if len(outLines) > 0 && outLines[len(outLines)-1] != "" && i+1 < len(rawLines) {
				nextOff := lineOffsets[i+1]
				if nextOff < len(mask) && mask[nextOff] && hasMarkdownIndentedCodePrefix(rawLines[i+1]) {
					outLines = append(outLines, "")
				}
			}
			continue
		}

		// Drop standalone unmasked Markdown horizontal rules (`---`, `***`, `===`, etc.).
		if isHRRuleLine(trimmed) && isUnmaskedRange(lineMask, 0, len(lineMask)) {
			continue
		}

		// Trim unmasked trailing whitespace.
		tEnd := len(line)
		for tEnd > 0 && (line[tEnd-1] == ' ' || line[tEnd-1] == '\t' || line[tEnd-1] == '\r') && !lineMask[tEnd-1] {
			tEnd--
		}
		line = line[:tEnd]
		lineMask = lineMask[:tEnd]

		// Trim unmasked leading whitespace on non-list, non-indented-code lines.
		lead := 0
		for lead < len(line) && (line[lead] == ' ' || line[lead] == '\t') && !lineMask[lead] {
			lead++
		}
		if lead > 0 && listPrefixLen(line[lead:]) == 0 {
			line = line[lead:]
			lineMask = lineMask[lead:]
		}

		// Strip decorative bold wrappers around standalone headings / section labels.
		if isUnmaskedRange(lineMask, 0, len(lineMask)) {
			line, lineMask = slimMarkdownHeadingDecoration(line, lineMask)
		}

		// Compact ATX heading trailing hashes, inline spaces, and standard boilerplate phrases.
		formatted := compactUnmaskedATXHeading(line, lineMask)
		if len(formatted) != len(line) {
			lineMask = lineMask[:len(formatted)]
		}
		collapsed, collapsedMask := collapseUnmaskedInlineSpacesWithMask(formatted, lineMask)
		cleaned, cleanedMask := stripUnmaskedBoilerplateWithMask(collapsed, collapsedMask)

		// On the first content line, drop standalone generic intro headings (`### Overview`,
		// `## Description`) and strip redundant `Description:` labels and verbose filler openers.
		if !firstContentLineDone && strings.TrimSpace(cleaned) != "" {
			if isUnmaskedRange(cleanedMask, 0, len(cleanedMask)) && isStandaloneIntroHeading(cleaned) {
				continue
			}
			cleaned, cleanedMask = stripLeadingDescriptionLabel(cleaned, cleanedMask)
			cleaned, cleanedMask = stripVerboseFillerOpener(cleaned, cleanedMask)
			if strings.TrimSpace(cleaned) != "" {
				firstContentLineDone = true
			}
		} else if strings.TrimSpace(cleaned) != "" {
			// Also strip standalone redundant filler opener sentences on subsequent paragraphs.
			cleaned, cleanedMask = stripVerboseFillerOpener(cleaned, cleanedMask)
		}

		// Handle redundant generic Returns lines / verbose JSON return prefixes.
		if isUnmaskedRange(cleanedMask, 0, len(cleanedMask)) {
			if isRedundantGenericReturnsLine(cleaned) {
				// If previous emitted line was a standalone `Returns:` heading, drop that heading too.
				if len(outLines) > 0 && isStandaloneReturnsHeading(outLines[len(outLines)-1]) {
					outLines = outLines[:len(outLines)-1]
				}
				continue
			}
			cleaned = compactVerboseReturnsPrefix(cleaned)
		}

		// Trim trailing whitespace again after rewrites.
		cleaned = strings.TrimRight(cleaned, " \t\r")
		if cleaned == "" {
			continue
		}
		outLines = append(outLines, cleaned)
	}

	// Clean any dangling standalone `Returns:` heading at EOF.
	for len(outLines) > 0 && (outLines[len(outLines)-1] == "" || isStandaloneReturnsHeading(outLines[len(outLines)-1])) {
		outLines = outLines[:len(outLines)-1]
	}

	return strings.Join(outLines, "\n")
}

func slimMarkdownHeadingDecoration(line string, lineMask []bool) (string, []bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || len(trimmed) != len(line) {
		return line, lineMask
	}
	// Strip `#` prefix + bold wrapper on short headings like `### **Notes**` -> `Notes:`
	// or `## **Usage:**` -> `Usage:`, while never altering long prose or headings with literals.
	if strings.HasPrefix(trimmed, "#") {
		i := 0
		for i < len(trimmed) && trimmed[i] == '#' {
			i++
		}
		if i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
			rest := strings.TrimSpace(strings.TrimRight(trimmed[i:], "# \t"))
			if (strings.HasPrefix(rest, "**") && strings.HasSuffix(rest, "**") && len(rest) > 4) ||
				(strings.HasPrefix(rest, "__") && strings.HasSuffix(rest, "__") && len(rest) > 4) {
				inner := strings.TrimSpace(rest[2 : len(rest)-2])
				if inner != "" && !strings.Contains(inner, "**") && !strings.Contains(inner, "__") {
					res := trimmed[:i] + " " + inner
					return res, make([]bool, len(res))
				}
			}
		}
	}
	// Standalone bold section label `**Returns:**` or `**Note:**` -> `Returns:` / `Note:`.
	if (strings.HasPrefix(trimmed, "**") && strings.HasSuffix(trimmed, "**") && len(trimmed) > 4) ||
		(strings.HasPrefix(trimmed, "__") && strings.HasSuffix(trimmed, "__") && len(trimmed) > 4) {
		inner := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
		if inner != "" && !strings.Contains(inner, "**") && !strings.Contains(inner, "__") &&
			(strings.HasSuffix(inner, ":") || strings.HasSuffix(inner, "：") || slimOtherSectionHeadings[strings.ToLower(inner)] || slimParamSectionHeadings[strings.ToLower(inner)]) {
			return inner, make([]bool, len(inner))
		}
	}
	// `**Returns**:` -> `Returns:`
	if (strings.HasPrefix(trimmed, "**") && strings.HasSuffix(trimmed, "**:") && len(trimmed) > 5) ||
		(strings.HasPrefix(trimmed, "__") && strings.HasSuffix(trimmed, "__:") && len(trimmed) > 5) {
		inner := strings.TrimSpace(trimmed[2:len(trimmed)-3]) + ":"
		if !strings.Contains(inner, "**") && !strings.Contains(inner, "__") {
			return inner, make([]bool, len(inner))
		}
	}
	return line, lineMask
}

func isStandaloneIntroHeading(line string) bool {
	label, hasMarker := normalizeHeadingCandidate(line)
	if !hasMarker {
		return false
	}
	switch label {
	case "overview", "description", "summary", "about", "概述", "描述", "简介":
		return true
	default:
		return false
	}
}

func stripLeadingDescriptionLabel(line string, lineMask []bool) (string, []bool) {
	loc := slimLeadingDescLabelRE.FindStringIndex(line)
	if loc == nil || loc[0] != 0 || loc[1] >= len(line) {
		return line, lineMask
	}
	if !isUnmaskedRange(lineMask, 0, loc[1]) {
		return line, lineMask
	}
	rest := line[loc[1]:]
	if strings.TrimSpace(rest) == "" {
		return line, lineMask
	}
	return rest, lineMask[loc[1]:]
}

func stripVerboseFillerOpener(line string, lineMask []bool) (string, []bool) {
	if len(line) != len(lineMask) || len(line) == 0 {
		return line, lineMask
	}
	for pass := 0; pass < 2; pass++ {
		changed := false
		for _, rule := range slimFillerOpeners {
			if len(line) <= len(rule.prefix) {
				continue
			}
			var matched bool
			if rule.caseFold {
				matched = asciiEqualFold(line[:len(rule.prefix)], rule.prefix)
			} else {
				matched = strings.HasPrefix(line, rule.prefix)
			}
			if !matched || !isUnmaskedRange(lineMask, 0, len(rule.prefix)) {
				continue
			}
			rest := line[len(rule.prefix):]
			restMask := lineMask[len(rule.prefix):]
			if strings.TrimSpace(rest) == "" {
				continue
			}
			// Never strip if it would leave an empty or punctuation-only fragment.
			firstRune, _ := utf8.DecodeRuneInString(rest)
			if !unicode.IsLetter(firstRune) && !unicode.IsDigit(firstRune) && firstRune != '`' {
				continue
			}
			if rule.capitalize && len(rest) > 0 && rest[0] >= 'a' && rest[0] <= 'z' && !restMask[0] {
				rest = string(rest[0]-('a'-'A')) + rest[1:]
			}
			line = rest
			lineMask = restMask
			changed = true
			break
		}
		if !changed {
			break
		}
	}
	return line, lineMask
}

func isStandaloneReturnsHeading(line string) bool {
	label, hasMarker := normalizeHeadingCandidate(line)
	if !hasMarker {
		return false
	}
	return label == "returns" || label == "return" || label == "返回值" || label == "返回"
}

func isRedundantGenericReturnsLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || hasSafetyConstraint(trimmed) {
		return false
	}
	// Never drop if the line carries any backticked literal, number, or technical token.
	if strings.Contains(trimmed, "`") || len(verification.ExtractStandaloneNumbers(trimmed)) > 0 || len(verification.TechnicalTokens(trimmed)) > 0 {
		return false
	}
	// Handle Google docstring indented `dict: A JSON object containing the result.`
	cand := trimmed
	for _, typePrefix := range []string{"dict:", "object:", "json:", "str:", "string:", "any:"} {
		if len(cand) > len(typePrefix) && asciiEqualFold(cand[:len(typePrefix)], typePrefix) {
			cand = strings.TrimSpace(cand[len(typePrefix):])
			if strings.HasPrefix(strings.ToLower(cand), "a json ") || strings.HasPrefix(strings.ToLower(cand), "json ") {
				cand = "Returns " + cand
			}
			break
		}
	}
	if !(len(cand) >= 6 && asciiEqualFold(cand[:6], "return")) && !strings.HasPrefix(cand, "返回") {
		return false
	}
	return slimGenericReturnsLineRE.MatchString(cand)
}

func compactVerboseReturnsPrefix(line string) string {
	for _, rule := range slimReturnsPrefixRules {
		if len(line) > len(rule.prefix) && asciiEqualFold(line[:len(rule.prefix)], rule.prefix) {
			rest := line[len(rule.prefix):]
			if strings.TrimSpace(rest) != "" {
				return rule.replacement + rest
			}
		}
	}
	// Also handle a trailing generic or verbose `Returns a JSON object ...` sentence after `. `.
	if idx := strings.LastIndex(line, ". "); idx > 0 && idx+2 < len(line) {
		tail := strings.TrimSpace(line[idx+2:])
		if isRedundantGenericReturnsLine(tail) {
			return strings.TrimRight(line[:idx+1], " \t")
		}
		for _, rule := range slimReturnsPrefixRules {
			if len(tail) > len(rule.prefix) && asciiEqualFold(tail[:len(rule.prefix)], rule.prefix) {
				rest := tail[len(rule.prefix):]
				if strings.TrimSpace(rest) != "" {
					return line[:idx+2] + rule.replacement + rest
				}
			}
		}
	}
	return line
}

func collapseOuterBlankLines(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	prevBlank := true
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			if !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		out = append(out, strings.TrimRight(l, " \t\r"))
		prevBlank = false
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// verifySlimmedAgainstOriginalAndSchema performs an end-to-end invariant check ensuring
// that every backticked literal, quoted literal, technical token, standalone number,
// error code, and safety/negation constraint from orig either remains in slimmed OR was
// exclusively inside a verified-redundant stripped parameter entry backed by schema.
func verifySlimmedAgainstOriginalAndSchema(orig, slimmed string, stripped []parsedParamEntry, props map[string]*schemaPropInfo) bool {
	if strings.TrimSpace(slimmed) == "" {
		return false
	}

	// Build a lookup of all tokens authorized by stripped parameter entries backed by schema.
	var schemaBackedCorpus strings.Builder
	strippedParamNames := make(map[string]bool, len(stripped))
	for _, e := range stripped {
		strippedParamNames[e.paramName] = true
		if info := props[e.paramName]; info != nil {
			schemaBackedCorpus.WriteByte(' ')
			schemaBackedCorpus.WriteString(info.corpus)
		}
	}
	backed := schemaBackedCorpus.String()

	// 1. Every safety/negation constraint occurrence in orig must remain present in slimmed.
	origSafety := countSafetyConstraints(orig)
	if origSafety > 0 {
		if countSafetyConstraints(slimmed) < origSafety {
			return false
		}
	}

	// 2. Every backticked code literal and quoted literal in orig must remain in slimmed or be schema-backed.
	for _, code := range verification.CodeLiterals(orig) {
		lit := strings.TrimSpace(code.Body)
		if lit == "" {
			continue
		}
		if strings.Contains(slimmed, code.Body) {
			continue
		}
		if strippedParamNames[lit] || (backed != "" && (strings.Contains(backed, lit) || slimGenericTypeWords[strings.ToLower(lit)])) {
			continue
		}
		return false
	}
	for _, q := range verification.QuotedTexts(orig) {
		val := strings.TrimSpace(q.Value)
		if len(val) < 2 {
			continue
		}
		if strings.Contains(slimmed, q.Value) {
			continue
		}
		if strippedParamNames[val] || (backed != "" && strings.Contains(backed, val)) {
			continue
		}
		return false
	}

	// 3. Every standalone number & error code in orig must remain in slimmed or be schema-backed.
	for _, num := range verification.ExtractStandaloneNumbers(orig) {
		if strings.Contains(slimmed, num) {
			continue
		}
		if backed != "" && strings.Contains(backed, num) {
			continue
		}
		return false
	}
	for _, code := range appendErrorCodes(nil, orig) {
		if strings.Contains(slimmed, code) {
			continue
		}
		if backed != "" && strings.Contains(backed, code) {
			continue
		}
		return false
	}

	// 4. Every URL, file path, env var, CLI flag, or technical token must remain in slimmed or be schema-backed.
	for tok := range verification.TechnicalTokens(orig) {
		if verification.ContainsTechnicalToken(slimmed, tok) {
			continue
		}
		if strippedParamNames[tok] || (backed != "" && strings.Contains(backed, tok)) {
			continue
		}
		return false
	}

	return true
}
