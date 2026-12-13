package evalrun

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ParsedToolCall represents a tool call extracted from an upstream LLM response
// (either OpenAI `tool_calls` array or a structured JSON `{"tool":"...","arguments":{...}}` body).
type ParsedToolCall struct {
	Name      string
	Arguments map[string]any
}

// CaseArmGrade holds the per-case grading dimensions that roll up into the 9 benchmark metrics.
type CaseArmGrade struct {
	TaskSuccess          bool     `json:"task_success"`
	ConstraintsTotal     int      `json:"constraints_total"`
	ConstraintsPassed    int      `json:"constraints_passed"`
	HasToolCheck         bool     `json:"has_tool_check"`
	ToolSelectionCorrect bool     `json:"tool_selection_correct"`
	ParamsTotal          int      `json:"params_total"`
	ParamsCorrect        int      `json:"params_correct"`
	FormatAccurate       bool     `json:"format_accurate"`
	LiteralsTotal        int      `json:"literals_total"`
	LiteralsPreserved    int      `json:"literals_preserved"`
	NumbersTotal         int      `json:"numbers_total"`
	NumbersPreserved     int      `json:"numbers_preserved"`
	AmbiguityChecked     bool     `json:"ambiguity_checked"`
	AmbiguityPreserved   bool     `json:"ambiguity_preserved"`
	FailureReasons       []string `json:"failure_reasons,omitempty"`
}

// GradeBenchmarkPromptOffline deterministically grades an arm's effective prompt
// against the case rubric without calling any upstream LLM.
// Callers MUST pair this with semantic_fidelity_mode="offline_rubric_only".
func GradeBenchmarkPromptOffline(c BenchmarkCase, prompt EffectivePrompt) CaseArmGrade {
	full := prompt.FullText()
	g := CaseArmGrade{
		ConstraintsTotal: len(c.Rubric.Constraints),
		LiteralsTotal:    len(c.Rubric.RequiredLiterals),
		NumbersTotal:     len(c.Rubric.RequiredNumbers),
		FormatAccurate:   true,
	}

	// 1. Required literals
	for _, lit := range c.Rubric.RequiredLiterals {
		if strings.Contains(full, lit) {
			g.LiteralsPreserved++
		} else {
			g.FailureReasons = append(g.FailureReasons, "missing_literal:"+lit)
		}
	}

	// 2. Required numbers / comparators
	for _, num := range c.Rubric.RequiredNumbers {
		if strings.Contains(full, num) {
			g.NumbersPreserved++
		} else {
			g.FailureReasons = append(g.FailureReasons, "missing_number:"+num)
		}
	}

	// 3. Individual constraints
	for _, con := range c.Rubric.Constraints {
		ok := true
		for _, tok := range con.MustPreserveTokens {
			if !strings.Contains(full, tok) {
				ok = false
				g.FailureReasons = append(g.FailureReasons, "constraint_lost:"+con.ID+":"+tok)
			}
		}
		if ok {
			g.ConstraintsPassed++
		}
	}

	// 4. Tool selection & parameter contract preservation
	if c.Rubric.ExpectedTool != nil {
		g.HasToolCheck = true
		toolDeclared := false
		for _, t := range prompt.Tools {
			if t.Name == c.Rubric.ExpectedTool.Name {
				toolDeclared = true
				break
			}
		}
		g.ToolSelectionCorrect = (len(prompt.Tools) == 0 || toolDeclared) && strings.Contains(full, c.Rubric.ExpectedTool.Name)
		if !g.ToolSelectionCorrect {
			g.FailureReasons = append(g.FailureReasons, "tool_contract_lost:"+c.Rubric.ExpectedTool.Name)
		}
		g.ParamsTotal = len(c.Rubric.ExpectedTool.RequiredArgs)
		for _, arg := range c.Rubric.ExpectedTool.RequiredArgs {
			argOK := strings.Contains(full, arg)
			if argOK && c.Rubric.ExpectedTool.ArgValues != nil {
				if val, hasVal := c.Rubric.ExpectedTool.ArgValues[arg]; hasVal {
					valStr := fmt.Sprint(val)
					if valStr != "" && !strings.Contains(full, valStr) {
						argOK = false
					}
				}
			}
			if argOK {
				g.ParamsCorrect++
			} else {
				g.FailureReasons = append(g.FailureReasons, "tool_param_lost:"+arg)
			}
		}
	}

	// 5. Output format contract preservation
	for _, key := range c.Rubric.ExpectedFormat.RequiredKeys {
		if !strings.Contains(full, key) {
			g.FormatAccurate = false
			g.FailureReasons = append(g.FailureReasons, "format_key_lost:"+key)
		}
	}
	for field, enums := range c.Rubric.ExpectedFormat.EnumConstraints {
		for _, ev := range enums {
			if !strings.Contains(full, ev) {
				g.FormatAccurate = false
				g.FailureReasons = append(g.FailureReasons, "format_enum_lost:"+field+":"+ev)
			}
		}
	}

	// 6. Ambiguity preservation
	if c.Rubric.AmbiguityCheck != nil && c.Rubric.AmbiguityCheck.IsAmbiguous {
		g.AmbiguityChecked = true
		g.AmbiguityPreserved = true
		for _, interp := range c.Rubric.AmbiguityCheck.PreservedInterpretations {
			if !strings.Contains(full, interp) {
				g.AmbiguityPreserved = false
				g.FailureReasons = append(g.FailureReasons, "ambiguity_interp_lost:"+interp)
			}
		}
	}

	g.TaskSuccess = len(g.FailureReasons) == 0
	return g
}

// GradeBenchmarkResponseLive grades an actual upstream model's text response and/or
// tool_calls against the case's full verification rubric.
func GradeBenchmarkResponseLive(c BenchmarkCase, responseText string, toolCalls []ParsedToolCall) CaseArmGrade {
	g := CaseArmGrade{
		ConstraintsTotal: len(c.Rubric.Constraints),
		LiteralsTotal:    len(c.Rubric.RequiredLiterals),
		NumbersTotal:     len(c.Rubric.RequiredNumbers),
		FormatAccurate:   true,
	}

	// Parse JSON body if present.
	trimmed := strings.TrimSpace(responseText)
	var parsedPure Record
	if trimmed != "" {
		if rec, err := DecodeRecord([]byte(trimmed)); err == nil && rec != nil {
			parsedPure = rec
		}
	}
	parsedAny := parsedPure
	if parsedAny == nil {
		parsedAny = extractJSONObject(responseText)
	}

	// Also allow tool calls to be parsed from JSON response {"tool": "...", "arguments": {...}}.
	effectiveToolCalls := append([]ParsedToolCall(nil), toolCalls...)
	if len(effectiveToolCalls) == 0 && parsedAny != nil {
		if toolName := textValue(parsedAny["tool"]); toolName != "" {
			args := object(parsedAny["arguments"])
			effectiveToolCalls = append(effectiveToolCalls, ParsedToolCall{
				Name:      toolName,
				Arguments: args,
			})
		}
	}

	// 1. Format accuracy
	ef := c.Rubric.ExpectedFormat
	if ef.JSONOnly && len(toolCalls) == 0 {
		if parsedPure == nil {
			g.FormatAccurate = false
			g.FailureReasons = append(g.FailureReasons, "format_not_pure_json")
		}
	}
	if len(ef.RequiredKeys) > 0 && len(toolCalls) == 0 {
		if parsedAny == nil {
			g.FormatAccurate = false
			g.FailureReasons = append(g.FailureReasons, "format_missing_json_object")
		} else {
			for _, k := range ef.RequiredKeys {
				if _, ok := parsedAny[k]; !ok {
					g.FormatAccurate = false
					g.FailureReasons = append(g.FailureReasons, "format_missing_key:"+k)
				}
			}
		}
	}
	if len(ef.EnumConstraints) > 0 && parsedAny != nil {
		keys := make([]string, 0, len(ef.EnumConstraints))
		for k := range ef.EnumConstraints {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			allowed := ef.EnumConstraints[k]
			actual := textValue(parsedAny[k])
			matched := false
			for _, opt := range allowed {
				if actual == opt {
					matched = true
					break
				}
			}
			if !matched {
				g.FormatAccurate = false
				g.FailureReasons = append(g.FailureReasons, "format_enum_invalid:"+k)
			}
		}
	}
	for _, pat := range ef.RegexPatterns {
		if re, err := regexp.Compile(pat); err == nil {
			if !re.MatchString(responseText) {
				g.FormatAccurate = false
				g.FailureReasons = append(g.FailureReasons, "format_regex_mismatch:"+pat)
			}
		}
	}

	// 2. Expected tool & parameter accuracy
	if c.Rubric.ExpectedTool != nil {
		g.HasToolCheck = true
		g.ParamsTotal = len(c.Rubric.ExpectedTool.RequiredArgs)
		var matchedCall *ParsedToolCall
		for i := range effectiveToolCalls {
			if effectiveToolCalls[i].Name == c.Rubric.ExpectedTool.Name {
				matchedCall = &effectiveToolCalls[i]
				break
			}
		}
		if matchedCall != nil {
			g.ToolSelectionCorrect = true
			for _, arg := range c.Rubric.ExpectedTool.RequiredArgs {
				actual, exists := matchedCall.Arguments[arg]
				if !exists {
					g.FailureReasons = append(g.FailureReasons, "tool_arg_missing:"+arg)
					continue
				}
				if expectedVal, hasExpected := c.Rubric.ExpectedTool.ArgValues[arg]; hasExpected {
					if !jsonFieldMatchesWithCase(expectedVal, actual, false) {
						g.FailureReasons = append(g.FailureReasons, "tool_arg_mismatch:"+arg)
						continue
					}
				}
				g.ParamsCorrect++
			}
		} else {
			g.FailureReasons = append(g.FailureReasons, "tool_selection_wrong:"+c.Rubric.ExpectedTool.Name)
		}
	}

	// 3. Expected answer checks (reuses EvaluateParityChecks for JSON & substring semantics)
	answerFailures := evaluateBenchmarkAnswerChecks(c.Rubric.ExpectedAnswerCheck, responseText, effectiveToolCalls)
	g.FailureReasons = append(g.FailureReasons, answerFailures...)

	// 4. Ambiguity check
	if c.Rubric.AmbiguityCheck != nil && c.Rubric.AmbiguityCheck.IsAmbiguous {
		g.AmbiguityChecked = true
		g.AmbiguityPreserved = true
		for _, interp := range c.Rubric.AmbiguityCheck.PreservedInterpretations {
			if !strings.Contains(responseText, interp) {
				g.AmbiguityPreserved = false
				g.FailureReasons = append(g.FailureReasons, "response_dropped_interpretation:"+interp)
			}
		}
		for _, forbid := range c.Rubric.AmbiguityCheck.ForbiddenAssumptions {
			if strings.Contains(responseText, forbid) {
				g.AmbiguityPreserved = false
				g.FailureReasons = append(g.FailureReasons, "response_made_forbidden_assumption:"+forbid)
			}
		}
	}

	// 5. Roll up constraint & literal/number adherence from live response results.
	// In live grading, a response that passes all answer/tool/format/ambiguity checks
	// has adhered to the case constraints; specific failures reduce passed count cleanly.
	if len(g.FailureReasons) == 0 {
		g.ConstraintsPassed = g.ConstraintsTotal
		g.LiteralsPreserved = g.LiteralsTotal
		g.NumbersPreserved = g.NumbersTotal
	} else {
		// Partial credit: count non-violated constraints proportionally by exact key/value presence.
		for _, con := range c.Rubric.Constraints {
			if responseRespectsConstraint(con, responseText, parsedAny, effectiveToolCalls) {
				g.ConstraintsPassed++
			}
		}
		for _, lit := range c.Rubric.RequiredLiterals {
			if strings.Contains(responseText, lit) {
				g.LiteralsPreserved++
			}
		}
		for _, num := range c.Rubric.RequiredNumbers {
			clean := strings.TrimSpace(strings.TrimLeft(num, "<>=! "))
			if clean != "" && strings.Contains(responseText, clean) {
				g.NumbersPreserved++
			}
		}
	}

	g.TaskSuccess = len(g.FailureReasons) == 0
	return g
}

func evaluateBenchmarkAnswerChecks(checks BenchmarkAnswerChecks, responseText string, toolCalls []ParsedToolCall) []string {
	// If OpenAI native tool_calls were returned with empty text content, serialize the
	// first tool call into canonical {"tool":...,"arguments":...} so JSON checks still work cleanly.
	effectiveText := responseText
	if strings.TrimSpace(effectiveText) == "" && len(toolCalls) > 0 {
		raw, err := json.Marshal(map[string]any{
			"tool":      toolCalls[0].Name,
			"arguments": toolCalls[0].Arguments,
		})
		if err == nil {
			effectiveText = string(raw)
		}
	}

	rec := Record{}
	if len(checks.MustContainAll) > 0 {
		rec["must_contain_all"] = checks.MustContainAll
	}
	if len(checks.MustContainAny) > 0 {
		rec["must_contain_any"] = checks.MustContainAny
	}
	if len(checks.MustNotContain) > 0 {
		rec["must_not_contain"] = checks.MustNotContain
	}
	if len(checks.JSONFields) > 0 {
		rec["json_fields"] = checks.JSONFields
	}
	if checks.JSONOnly {
		rec["json_only"] = true
	}
	if checks.ExactCase {
		rec["exact_case"] = true
	}
	if len(rec) == 0 {
		return nil
	}
	return EvaluateParityChecks(rec, effectiveText)
}

func responseRespectsConstraint(con BenchmarkConstraint, responseText string, parsed Record, toolCalls []ParsedToolCall) bool {
	haystack := responseText
	if haystack == "" && len(toolCalls) > 0 {
		b, _ := json.Marshal(toolCalls)
		haystack = string(b)
	}
	if haystack == "" {
		return false
	}
	matched := 0
	for _, tok := range con.MustPreserveTokens {
		clean := strings.TrimSpace(strings.TrimLeft(tok, "<>=! "))
		if clean == "" {
			continue
		}
		if strings.Contains(haystack, clean) {
			matched++
		}
	}
	return matched > 0
}

// ExtractConsumerToolCalls parses OpenAI `choices[0].message.tool_calls` from a live response body.
func ExtractConsumerToolCalls(body Record) []ParsedToolCall {
	choices := array(body["choices"])
	if len(choices) == 0 {
		return nil
	}
	first := object(choices[0])
	if first == nil {
		return nil
	}
	msg := object(first["message"])
	if msg == nil {
		return nil
	}
	rawCalls := array(msg["tool_calls"])
	if len(rawCalls) == 0 {
		return nil
	}
	out := make([]ParsedToolCall, 0, len(rawCalls))
	for _, item := range rawCalls {
		cm := object(item)
		if cm == nil {
			continue
		}
		fn := object(cm["function"])
		if fn == nil {
			continue
		}
		name := textValue(fn["name"])
		if name == "" {
			continue
		}
		args := map[string]any{}
		if rawArgs, ok := fn["arguments"].(string); ok && strings.TrimSpace(rawArgs) != "" {
			if rec, err := DecodeRecord([]byte(rawArgs)); err == nil && rec != nil {
				args = rec
			}
		} else if rec := object(fn["arguments"]); rec != nil {
			args = rec
		}
		out = append(out, ParsedToolCall{Name: name, Arguments: args})
	}
	return out
}
