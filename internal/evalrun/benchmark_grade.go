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

// CaseArmGrade holds the per-case grading dimensions that roll up into the benchmark metrics.
// Prompt-level retention (measured directly on candidate prompt vs original rubric literals/numbers)
// is kept strictly separate from live output constraint compliance, and constraints that cannot be
// verified from model output/tool calls are counted in ConstraintsUnobservable rather than inflated.
type CaseArmGrade struct {
	TaskSuccess                bool     `json:"task_success"`
	ConstraintsTotal           int      `json:"constraints_total"`
	ConstraintsObservable      int      `json:"constraints_observable"`
	ConstraintsUnobservable    int      `json:"constraints_unobservable"`
	ConstraintsPassed          int      `json:"constraints_passed"`
	OutputConstraintCompliance *float64 `json:"output_constraint_compliance"`
	HasToolCheck               bool     `json:"has_tool_check"`
	ToolSelectionCorrect       bool     `json:"tool_selection_correct"`
	ParamsTotal                int      `json:"params_total"`
	ParamsCorrect              int      `json:"params_correct"`
	FormatAccurate             bool     `json:"format_accurate"`
	PromptRetentionMeasured    bool     `json:"prompt_retention_measured"`
	PromptLiteralsTotal        int      `json:"prompt_literals_total"`
	PromptLiteralsPreserved    int      `json:"prompt_literals_preserved"`
	PromptNumbersTotal         int      `json:"prompt_numbers_total"`
	PromptNumbersPreserved     int      `json:"prompt_numbers_preserved"`
	LiteralsTotal              int      `json:"literals_total"`
	LiteralsPreserved          int      `json:"literals_preserved"`
	NumbersTotal               int      `json:"numbers_total"`
	NumbersPreserved           int      `json:"numbers_preserved"`
	AmbiguityChecked           bool     `json:"ambiguity_checked"`
	AmbiguityPreserved         bool     `json:"ambiguity_preserved"`
	FailureReasons             []string `json:"failure_reasons,omitempty"`
}

// MeasurePromptRetention directly inspects the candidate EffectivePrompt against the
// rubric's required literals and numbers (never inferred from task output).
func MeasurePromptRetention(c BenchmarkCase, prompt EffectivePrompt) (litPreserved, litTotal, numPreserved, numTotal int, missing []string) {
	full := prompt.FullText()
	litTotal = len(c.Rubric.RequiredLiterals)
	for _, lit := range c.Rubric.RequiredLiterals {
		if strings.Contains(full, lit) {
			litPreserved++
		} else {
			missing = append(missing, "missing_literal:"+lit)
		}
	}
	numTotal = len(c.Rubric.RequiredNumbers)
	for _, num := range c.Rubric.RequiredNumbers {
		if strings.Contains(full, num) {
			numPreserved++
		} else {
			missing = append(missing, "missing_number:"+num)
		}
	}
	return litPreserved, litTotal, numPreserved, numTotal, missing
}

// GradeBenchmarkPromptOffline deterministically grades an arm's effective prompt
// against the case rubric without calling any upstream LLM.
// Callers MUST pair this with semantic_fidelity_mode="offline_rubric_only".
func GradeBenchmarkPromptOffline(c BenchmarkCase, prompt EffectivePrompt) CaseArmGrade {
	full := prompt.FullText()
	litPreserved, litTotal, numPreserved, numTotal, retentionMissing := MeasurePromptRetention(c, prompt)
	g := CaseArmGrade{
		ConstraintsTotal:        len(c.Rubric.Constraints),
		ConstraintsObservable:   len(c.Rubric.Constraints),
		ConstraintsUnobservable: 0,
		PromptRetentionMeasured: true,
		PromptLiteralsTotal:     litTotal,
		PromptLiteralsPreserved: litPreserved,
		PromptNumbersTotal:      numTotal,
		PromptNumbersPreserved:  numPreserved,
		LiteralsTotal:           litTotal,
		LiteralsPreserved:       litPreserved,
		NumbersTotal:            numTotal,
		NumbersPreserved:        numPreserved,
		FormatAccurate:          true,
		FailureReasons:          append([]string(nil), retentionMissing...),
		// Offline mode has no model output, so OutputConstraintCompliance stays nil (N/A).
		OutputConstraintCompliance: nil,
	}

	// 3. Individual constraints (directly prompt-observable in offline prompt grading)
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
// tool_calls against the case's verification rubric without fabricating prompt-level
// literal or numeric preservation from task output success.
func GradeBenchmarkResponseLive(c BenchmarkCase, responseText string, toolCalls []ParsedToolCall) CaseArmGrade {
	return gradeBenchmarkResponseLiveCore(c, nil, responseText, toolCalls)
}

// GradeBenchmarkResponseLiveWithPrompt grades an actual upstream model's response AND
// directly measures PromptLiteralRetention & PromptNumericRetention against the exact
// effectivePrompt sent to the upstream model (never inferring retention from output pass).
func GradeBenchmarkResponseLiveWithPrompt(c BenchmarkCase, effectivePrompt EffectivePrompt, responseText string, toolCalls []ParsedToolCall) CaseArmGrade {
	return gradeBenchmarkResponseLiveCore(c, &effectivePrompt, responseText, toolCalls)
}

func gradeBenchmarkResponseLiveCore(c BenchmarkCase, effectivePrompt *EffectivePrompt, responseText string, toolCalls []ParsedToolCall) CaseArmGrade {
	g := CaseArmGrade{
		ConstraintsTotal:    len(c.Rubric.Constraints),
		PromptLiteralsTotal: len(c.Rubric.RequiredLiterals),
		PromptNumbersTotal:  len(c.Rubric.RequiredNumbers),
		LiteralsTotal:       len(c.Rubric.RequiredLiterals),
		NumbersTotal:        len(c.Rubric.RequiredNumbers),
		FormatAccurate:      true,
	}

	// Directly measure prompt-level literal & numeric retention whenever candidate prompt is available.
	// NEVER auto-award LiteralsPreserved=LiteralsTotal or NumbersPreserved=NumbersTotal from output checks.
	if effectivePrompt != nil {
		litP, litT, numP, numT, _ := MeasurePromptRetention(c, *effectivePrompt)
		g.PromptRetentionMeasured = true
		g.PromptLiteralsTotal = litT
		g.PromptLiteralsPreserved = litP
		g.PromptNumbersTotal = numT
		g.PromptNumbersPreserved = numP
		g.LiteralsTotal = litT
		g.LiteralsPreserved = litP
		g.NumbersTotal = numT
		g.NumbersPreserved = numP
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
	var matchedCall *ParsedToolCall
	if c.Rubric.ExpectedTool != nil {
		g.HasToolCheck = true
		g.ParamsTotal = len(c.Rubric.ExpectedTool.RequiredArgs)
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
	effectiveText := canonicalLiveResponseText(responseText, effectiveToolCalls)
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

	// 5. Evaluate each rubric constraint strictly on observable output/tool-call assertions.
	// Constraints with no observable output assertion are recorded as ConstraintsUnobservable (N/A)
	// rather than being auto-awarded when TaskSuccess is true.
	for _, con := range c.Rubric.Constraints {
		observable, passed := evaluateObservableOutputConstraint(
			c, con, effectiveText, parsedPure, parsedAny, matchedCall,
			g.FormatAccurate, g.ToolSelectionCorrect, g.AmbiguityPreserved,
		)
		if !observable {
			g.ConstraintsUnobservable++
			continue
		}
		g.ConstraintsObservable++
		if passed {
			g.ConstraintsPassed++
		}
	}
	if g.ConstraintsObservable > 0 {
		rate := roundRate(float64(g.ConstraintsPassed) / float64(g.ConstraintsObservable))
		g.OutputConstraintCompliance = &rate
	}

	g.TaskSuccess = len(g.FailureReasons) == 0
	return g
}

func canonicalLiveResponseText(responseText string, toolCalls []ParsedToolCall) string {
	if strings.TrimSpace(responseText) != "" || len(toolCalls) == 0 {
		return responseText
	}
	raw, err := json.Marshal(map[string]any{
		"tool":      toolCalls[0].Name,
		"arguments": toolCalls[0].Arguments,
	})
	if err != nil {
		return responseText
	}
	return string(raw)
}

func containsRespectingCase(haystack, needle string, exactCase bool) bool {
	if needle == "" {
		return false
	}
	if exactCase {
		return strings.Contains(haystack, needle)
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func equalRespectingCase(a, b string, exactCase bool) bool {
	if exactCase {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func cleanConstraintToken(tok string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(tok), "<>=! "))
}

// evaluateObservableOutputConstraint determines whether a rubric constraint has an
// independently observable assertion in the model's output or tool calls, and if so,
// whether the actual output complied with that assertion.
func evaluateObservableOutputConstraint(
	c BenchmarkCase,
	con BenchmarkConstraint,
	effectiveText string,
	parsedPure Record,
	parsedAny Record,
	matchedCall *ParsedToolCall,
	formatAccurate bool,
	toolCorrect bool,
	ambiguityPreserved bool,
) (observable bool, passed bool) {
	checks := c.Rubric.ExpectedAnswerCheck
	ef := c.Rubric.ExpectedFormat
	et := c.Rubric.ExpectedTool
	amb := c.Rubric.AmbiguityCheck

	// Category A: Direct structural/tool/ambiguity kinds whose rubric defines an explicit output contract.
	switch con.Kind {
	case "tool":
		if et != nil {
			if !toolCorrect || matchedCall == nil {
				return true, false
			}
			checkedSpecific := false
			for _, arg := range et.RequiredArgs {
				if constraintMentionsToken(con.MustPreserveTokens, arg) ||
					(et.ArgValues != nil && et.ArgValues[arg] != nil && constraintMentionsToken(con.MustPreserveTokens, fmt.Sprint(et.ArgValues[arg]))) {
					checkedSpecific = true
					actual, exists := matchedCall.Arguments[arg]
					if !exists {
						return true, false
					}
					if expectedVal, hasExpected := et.ArgValues[arg]; hasExpected {
						if !jsonFieldMatchesWithCase(expectedVal, actual, false) {
							return true, false
						}
					}
				}
			}
			if !checkedSpecific {
				for _, arg := range et.RequiredArgs {
					actual, exists := matchedCall.Arguments[arg]
					if !exists {
						return true, false
					}
					if expectedVal, hasExpected := et.ArgValues[arg]; hasExpected {
						if !jsonFieldMatchesWithCase(expectedVal, actual, false) {
							return true, false
						}
					}
				}
			}
			return true, true
		}
	case "schema":
		if ef.JSONOnly || len(ef.RequiredKeys) > 0 || len(ef.EnumConstraints) > 0 || len(ef.RegexPatterns) > 0 {
			return true, formatAccurate
		}
	case "ambiguity":
		if amb != nil && amb.IsAmbiguous {
			return true, ambiguityPreserved
		}
	}

	// Category B: Match constraint tokens against explicit observable output assertions in the rubric.
	assertionsMatched := 0
	assertionsPassed := 0

	// 1) ExpectedAnswerCheck.MustContainAll
	for _, req := range checks.MustContainAll {
		if constraintMentionsToken(con.MustPreserveTokens, req) {
			assertionsMatched++
			if containsRespectingCase(effectiveText, req, checks.ExactCase) {
				assertionsPassed++
			}
		}
	}

	// 2) ExpectedAnswerCheck.MustContainAny
	if len(checks.MustContainAny) > 0 {
		anyReferenced := false
		for _, opt := range checks.MustContainAny {
			if constraintMentionsToken(con.MustPreserveTokens, opt) {
				anyReferenced = true
				break
			}
		}
		if anyReferenced {
			assertionsMatched++
			hit := false
			for _, opt := range checks.MustContainAny {
				if containsRespectingCase(effectiveText, opt, checks.ExactCase) {
					hit = true
					break
				}
			}
			if hit {
				assertionsPassed++
			}
		}
	}

	// 3) ExpectedAnswerCheck.MustNotContain (forbidden output tokens are directly observable!)
	for _, forbid := range checks.MustNotContain {
		if constraintMentionsToken(con.MustPreserveTokens, forbid) {
			assertionsMatched++
			if !containsRespectingCase(effectiveText, forbid, checks.ExactCase) {
				assertionsPassed++
			}
		}
	}

	// 4) ExpectedAnswerCheck.JSONFields
	for k, expectedVal := range checks.JSONFields {
		valStr := fmt.Sprint(expectedVal)
		if constraintMentionsToken(con.MustPreserveTokens, k) || (valStr != "" && constraintMentionsToken(con.MustPreserveTokens, valStr)) {
			assertionsMatched++
			if parsedAny != nil {
				if actual, exists := parsedAny[k]; exists && jsonFieldMatchesWithCase(expectedVal, actual, checks.ExactCase) {
					assertionsPassed++
				}
			}
		}
	}

	// 5) ExpectedFormat.RequiredKeys / ExactFields / EnumConstraints
	for _, k := range ef.RequiredKeys {
		if constraintMentionsToken(con.MustPreserveTokens, k) {
			assertionsMatched++
			if parsedAny != nil {
				if _, exists := parsedAny[k]; exists {
					assertionsPassed++
				}
			}
		}
	}
	for k, expectedVal := range ef.ExactFields {
		valStr := fmt.Sprint(expectedVal)
		if constraintMentionsToken(con.MustPreserveTokens, k) || (valStr != "" && constraintMentionsToken(con.MustPreserveTokens, valStr)) {
			assertionsMatched++
			if parsedAny != nil {
				if actual, exists := parsedAny[k]; exists && jsonFieldMatchesWithCase(expectedVal, actual, false) {
					assertionsPassed++
				}
			}
		}
	}
	for k, allowed := range ef.EnumConstraints {
		matchedEnum := constraintMentionsToken(con.MustPreserveTokens, k)
		if !matchedEnum {
			for _, opt := range allowed {
				if constraintMentionsToken(con.MustPreserveTokens, opt) {
					matchedEnum = true
					break
				}
			}
		}
		if matchedEnum {
			assertionsMatched++
			if parsedAny != nil {
				actual := textValue(parsedAny[k])
				ok := false
				for _, opt := range allowed {
					if actual == opt {
						ok = true
						break
					}
				}
				if ok {
					assertionsPassed++
				}
			}
		}
	}

	// 6) ExpectedTool name / args / arg values
	if et != nil {
		if constraintMentionsToken(con.MustPreserveTokens, et.Name) {
			assertionsMatched++
			if toolCorrect {
				assertionsPassed++
			}
		}
		for _, arg := range et.RequiredArgs {
			valStr := ""
			if et.ArgValues != nil && et.ArgValues[arg] != nil {
				valStr = fmt.Sprint(et.ArgValues[arg])
			}
			if constraintMentionsToken(con.MustPreserveTokens, arg) || (valStr != "" && constraintMentionsToken(con.MustPreserveTokens, valStr)) {
				assertionsMatched++
				if matchedCall != nil {
					if actual, exists := matchedCall.Arguments[arg]; exists {
						if expectedVal, hasExpected := et.ArgValues[arg]; !hasExpected || jsonFieldMatchesWithCase(expectedVal, actual, false) {
							assertionsPassed++
						}
					}
				}
			}
		}
	}

	// 7) AmbiguityCheck interpretations / forbidden assumptions
	if amb != nil && amb.IsAmbiguous {
		for _, interp := range amb.PreservedInterpretations {
			if constraintMentionsToken(con.MustPreserveTokens, interp) {
				assertionsMatched++
				if strings.Contains(effectiveText, interp) {
					assertionsPassed++
				}
			}
		}
		for _, forbid := range amb.ForbiddenAssumptions {
			if constraintMentionsToken(con.MustPreserveTokens, forbid) {
				assertionsMatched++
				if !strings.Contains(effectiveText, forbid) {
					assertionsPassed++
				}
			}
		}
	}

	// 8) JSONOnly format constraints mentioning JSON explicitly
	if ef.JSONOnly && assertionsMatched == 0 {
		for _, tok := range con.MustPreserveTokens {
			if strings.EqualFold(strings.TrimSpace(tok), "JSON") || strings.EqualFold(strings.TrimSpace(tok), "json") {
				assertionsMatched++
				if parsedPure != nil {
					assertionsPassed++
				}
				break
			}
		}
	}

	if assertionsMatched == 0 {
		return false, false
	}
	return true, assertionsPassed == assertionsMatched
}

func constraintMentionsToken(preserveTokens []string, assertionVal string) bool {
	needle := strings.TrimSpace(assertionVal)
	if needle == "" {
		return false
	}
	for _, raw := range preserveTokens {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if equalRespectingCase(tok, needle, false) {
			return true
		}
		clean := cleanConstraintToken(tok)
		if clean != "" && equalRespectingCase(clean, needle, false) {
			return true
		}
	}
	return false
}

func evaluateBenchmarkAnswerChecks(checks BenchmarkAnswerChecks, responseText string, toolCalls []ParsedToolCall) []string {
	effectiveText := canonicalLiveResponseText(responseText, toolCalls)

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
