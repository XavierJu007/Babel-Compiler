package evalrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	fixtures "github.com/XavierJu007/Babel-Compiler/eval"
)

const (
	BenchmarkSchemaVersion  = 1
	BenchmarkDatasetVersion = "babel-benchmark-v1.0.0"

	ReviewStatusPendingHuman  = "rubric_verified_pending_human_review"
	ReviewStatusHumanReviewed = "human_reviewed"
	ReviewStatusNeedsRevision = "needs_revision"

	BenchmarkRubricSourceDeterministicV1 = "deterministic_generator_v1_rubric_verified"
)

// BenchmarkScenarios lists the 8 canonical Babel Benchmark v1 scenarios in display order.
var BenchmarkScenarios = []string{
	"coding_agent_multiturn",
	"system_prompts",
	"tool_calls_and_outputs",
	"json_schema_constraints",
	"bilingual_zh_en",
	"numeric_conditional_constraints",
	"long_context",
	"high_ambiguity",
}

// BenchmarkTargetCounts defines the exact 1,000-sample distribution from Audit Section 5.2.
var BenchmarkTargetCounts = map[string]int{
	"coding_agent_multiturn":          200,
	"system_prompts":                  150,
	"tool_calls_and_outputs":          200,
	"json_schema_constraints":         100,
	"bilingual_zh_en":                 100,
	"numeric_conditional_constraints": 100,
	"long_context":                    100,
	"high_ambiguity":                  50,
}

const BenchmarkTargetTotal = 1000

// Golden200TargetCounts defines the exact stratified 200-case Golden Set distribution from Audit Section 13.4.
var Golden200TargetCounts = map[string]int{
	"coding_agent_multiturn":          40,
	"tool_calls_and_outputs":          40,
	"json_schema_constraints":         25,
	"system_prompts":                  25,
	"bilingual_zh_en":                 20,
	"numeric_conditional_constraints": 20,
	"long_context":                    20,
	"high_ambiguity":                  10,
}

const (
	Golden200TargetTotal    = 200
	Golden200ManifestVer    = "babel-benchmark-golden-200-v1.0.0"
)

// Golden200Manifest describes the deterministic stratified 200-case Golden Set in eval/golden_200_ids.json.
type Golden200Manifest struct {
	SchemaVersion   int            `json:"schema_version"`
	ManifestVersion string         `json:"manifest_version"`
	DatasetVersion  string         `json:"dataset_version"`
	SelectionMethod string         `json:"selection_method"`
	TargetTotal     int            `json:"target_total"`
	ScenarioTargets map[string]int `json:"scenario_targets"`
	CaseIDs         []string       `json:"case_ids"`
}

// BenchmarkGoldenReviewSummary reports human review coverage specifically for the 200-case Golden Set.
type BenchmarkGoldenReviewSummary struct {
	ManifestVersion      string                    `json:"manifest_version"`
	TotalCases           int                       `json:"total_cases"`
	HumanReviewed        int                       `json:"human_reviewed"`
	PendingHumanReview   int                       `json:"pending_human_review"`
	NeedsRevision        int                       `json:"needs_revision"`
	HumanCoverageRate    float64                   `json:"human_coverage_rate"`
	HumanSignoffComplete bool                      `json:"human_signoff_complete"`
	ByScenario           []BenchmarkScenarioReview `json:"by_scenario"`
}

// BenchmarkCase is one versioned, rubric-verified benchmark item in eval/benchmark_v1.jsonl.
type BenchmarkCase struct {
	SchemaVersion  int    `json:"schema_version"`
	DatasetVersion string `json:"dataset_version"`
	ID             string `json:"id"`
	Scenario       string `json:"scenario"`
	SubScenario    string `json:"sub_scenario"`
	Language       string `json:"language"`
	Protocol       string `json:"protocol"`
	Domains        []string `json:"domains"`
	Difficulty     string `json:"difficulty"`
	TokenTier      string `json:"token_tier"`

	// Honest human-review metadata (never fabricated).
	ReviewStatus string  `json:"review_status"`
	Reviewer     *string `json:"reviewer"`
	ReviewedAt   *string `json:"reviewed_at"`
	RubricSource string  `json:"rubric_source"`

	// Realistic multi-turn / system / tool payload.
	SystemPrompt string               `json:"system_prompt"`
	Messages     []BenchmarkMessage   `json:"messages"`
	Tools        []BenchmarkToolSpec  `json:"tools,omitempty"`

	// Structured verification rubric (never sent to compiler or upstream LLM).
	Rubric BenchmarkRubric `json:"rubric"`
}

type BenchmarkMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
}

type BenchmarkToolSpec struct {
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	RequiredParams []string          `json:"required_params"`
	ParamTypes     map[string]string `json:"param_types"`
}

type BenchmarkRubric struct {
	Constraints         []BenchmarkConstraint   `json:"constraints"`
	RequiredLiterals    []string                `json:"required_literals"`
	RequiredNumbers     []string                `json:"required_numbers"`
	ForbiddenMutations  []string                `json:"forbidden_mutations"`
	ExpectedTool        *BenchmarkExpectedTool  `json:"expected_tool,omitempty"`
	ExpectedFormat      BenchmarkExpectedFormat `json:"expected_format"`
	AmbiguityCheck      *BenchmarkAmbiguityCheck `json:"ambiguity_check,omitempty"`
	ExpectedAnswerCheck BenchmarkAnswerChecks   `json:"expected_answer_checks"`
	ReferenceResponse   string                  `json:"reference_response"`
}

type BenchmarkConstraint struct {
	ID                 string   `json:"id"`
	Kind               string   `json:"kind"`
	Statement          string   `json:"statement"`
	MustPreserveTokens []string `json:"must_preserve_tokens"`
}

type BenchmarkExpectedTool struct {
	Name         string         `json:"name"`
	RequiredArgs []string       `json:"required_args"`
	ArgValues    map[string]any `json:"arg_values,omitempty"`
}

type BenchmarkExpectedFormat struct {
	Kind            string         `json:"kind"`
	JSONOnly        bool           `json:"json_only"`
	RequiredKeys    []string       `json:"required_keys,omitempty"`
	ExactFields     map[string]any `json:"exact_fields,omitempty"`
	EnumConstraints map[string][]string `json:"enum_constraints,omitempty"`
	RegexPatterns   []string       `json:"regex_patterns,omitempty"`
}

type BenchmarkAmbiguityCheck struct {
	IsAmbiguous              bool     `json:"is_ambiguous"`
	PreservedInterpretations []string `json:"preserved_interpretations"`
	ForbiddenAssumptions     []string `json:"forbidden_assumptions"`
}

type BenchmarkAnswerChecks struct {
	MustContainAll []string       `json:"must_contain_all,omitempty"`
	MustContainAny []string       `json:"must_contain_any,omitempty"`
	MustNotContain []string       `json:"must_not_contain,omitempty"`
	JSONFields     map[string]any `json:"json_fields,omitempty"`
	JSONOnly       bool           `json:"json_only,omitempty"`
	ExactCase      bool           `json:"exact_case,omitempty"`
}

// BenchmarkScenarioReview summarizes review progress for a single scenario.
type BenchmarkScenarioReview struct {
	Scenario      string  `json:"scenario"`
	Total         int     `json:"total"`
	HumanReviewed int     `json:"human_reviewed"`
	PendingReview int     `json:"pending_review"`
	NeedsRevision int     `json:"needs_revision"`
	CoverageRate  float64 `json:"coverage_rate"`
}

// BenchmarkReviewSummary is the output of `babel-eval benchmark review-status`.
type BenchmarkReviewSummary struct {
	Operation             string                        `json:"operation"`
	DatasetVersion        string                        `json:"dataset_version"`
	DatasetSHA256         string                        `json:"dataset_sha256"`
	GoldenOnly            bool                          `json:"golden_only,omitempty"`
	TotalCases            int                           `json:"total_cases"`
	HumanReviewed         int                           `json:"human_reviewed"`
	PendingHumanReview    int                           `json:"pending_human_review"`
	NeedsRevision         int                           `json:"needs_revision"`
	HumanCoverageRate     float64                       `json:"human_coverage_rate"`
	HumanSignoffComplete  bool                          `json:"human_signoff_complete"`
	Reviewers             []string                      `json:"reviewers"`
	LatestReviewedAt      *string                       `json:"latest_reviewed_at"`
	RubricSources         map[string]int                `json:"rubric_sources"`
	ByScenario            []BenchmarkScenarioReview     `json:"by_scenario"`
	Golden200             *BenchmarkGoldenReviewSummary `json:"golden_200,omitempty"`
	MinGoldenReviewed     int                           `json:"min_golden_reviewed,omitempty"`
	GoldenGatePassed      *bool                         `json:"golden_gate_passed,omitempty"`
	NextReviewBatchIDs    []string                      `json:"next_review_batch_ids"`
	HonestyDisclosure     string                        `json:"honesty_disclosure"`
	NetworkRequests       int                           `json:"network_requests"`
}

var validBenchmarkScenarios = func() map[string]bool {
	m := make(map[string]bool, len(BenchmarkScenarios))
	for _, s := range BenchmarkScenarios {
		m[s] = true
	}
	return m
}()

var validBenchmarkLanguages = map[string]bool{"en": true, "zh": true, "zh-en": true}
var validBenchmarkProtocols = map[string]bool{"openai": true, "anthropic": true, "gemini": true, "responses": true}
var validBenchmarkDifficulties = map[string]bool{"standard": true, "hard": true, "adversarial": true}
var validBenchmarkTokenTiers = map[string]bool{"medium": true, "long": true, "xl": true}
var validBenchmarkConstraintKinds = map[string]bool{
	"policy": true, "numeric": true, "conditional": true, "negation": true,
	"modal": true, "schema": true, "tool": true, "bilingual": true,
	"ambiguity": true, "ordering": true,
}
var validBenchmarkFormatKinds = map[string]bool{
	"json_object": true, "json_schema": true, "tool_call": true,
	"structured_markdown": true, "bilingual_text": true,
	"clarification_preserving": true, "text": true,
}

// FullPromptText concatenates system_prompt, message contents, and tool specs for
// deterministic literal/number/constraint containment checks.
func (c BenchmarkCase) FullPromptText() string {
	var sb strings.Builder
	sb.WriteString(c.SystemPrompt)
	for _, m := range c.Messages {
		sb.WriteString("\n[")
		sb.WriteString(m.Role)
		if m.ToolName != "" {
			sb.WriteString(":")
			sb.WriteString(m.ToolName)
		}
		sb.WriteString("]\n")
		sb.WriteString(m.Content)
	}
	for _, t := range c.Tools {
		sb.WriteString("\n[tool_spec:")
		sb.WriteString(t.Name)
		sb.WriteString("] ")
		sb.WriteString(t.Description)
		if len(t.RequiredParams) > 0 {
			sb.WriteString(" required=")
			sb.WriteString(strings.Join(t.RequiredParams, ","))
		}
		if len(t.ParamTypes) > 0 {
			keys := make([]string, 0, len(t.ParamTypes))
			for k := range t.ParamTypes {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			sb.WriteString(" params={")
			for i, k := range keys {
				if i > 0 {
					sb.WriteString(",")
				}
				sb.WriteString(k)
				sb.WriteString(":")
				sb.WriteString(t.ParamTypes[k])
			}
			sb.WriteString("}")
		}
	}
	return sb.String()
}

func containsCJKAndLatin(s string) (bool, bool) {
	hasCJK, hasLatin := false, false
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			hasCJK = true
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasLatin = true
		}
		if hasCJK && hasLatin {
			return true, true
		}
	}
	return hasCJK, hasLatin
}

// ValidateBenchmarkCase enforces strict structural, rubric, scenario, and honest-review invariants.
func ValidateBenchmarkCase(c BenchmarkCase) error {
	if c.SchemaVersion != BenchmarkSchemaVersion {
		return fmt.Errorf("schema_version must be %d, got %d", BenchmarkSchemaVersion, c.SchemaVersion)
	}
	if strings.TrimSpace(c.DatasetVersion) == "" {
		return fmt.Errorf("dataset_version must be nonempty")
	}
	if strings.TrimSpace(c.ID) == "" || !caseIDPattern.MatchString(c.ID) {
		return fmt.Errorf("invalid benchmark case id %q", c.ID)
	}
	if !validBenchmarkScenarios[c.Scenario] {
		return fmt.Errorf("unsupported scenario %q", c.Scenario)
	}
	if strings.TrimSpace(c.SubScenario) == "" {
		return fmt.Errorf("sub_scenario must be nonempty")
	}
	if !validBenchmarkLanguages[c.Language] {
		return fmt.Errorf("unsupported language %q", c.Language)
	}
	if !validBenchmarkProtocols[c.Protocol] {
		return fmt.Errorf("unsupported protocol %q", c.Protocol)
	}
	if len(c.Domains) == 0 {
		return fmt.Errorf("domains must be nonempty")
	}
	for _, d := range c.Domains {
		if strings.TrimSpace(d) == "" {
			return fmt.Errorf("domains cannot contain blank entries")
		}
	}
	if !validBenchmarkDifficulties[c.Difficulty] {
		return fmt.Errorf("unsupported difficulty %q", c.Difficulty)
	}
	if !validBenchmarkTokenTiers[c.TokenTier] {
		return fmt.Errorf("unsupported token_tier %q", c.TokenTier)
	}

	// Strict honest human-review metadata checks.
	if strings.TrimSpace(c.RubricSource) == "" {
		return fmt.Errorf("rubric_source must be nonempty")
	}
	switch c.ReviewStatus {
	case ReviewStatusPendingHuman:
		if c.Reviewer != nil && strings.TrimSpace(*c.Reviewer) != "" {
			return fmt.Errorf("pending review case must not set reviewer")
		}
		if c.ReviewedAt != nil && strings.TrimSpace(*c.ReviewedAt) != "" {
			return fmt.Errorf("pending review case must not set reviewed_at")
		}
	case ReviewStatusHumanReviewed, ReviewStatusNeedsRevision:
		if c.Reviewer == nil || strings.TrimSpace(*c.Reviewer) == "" {
			return fmt.Errorf("%s requires nonempty reviewer", c.ReviewStatus)
		}
		if c.ReviewedAt == nil || strings.TrimSpace(*c.ReviewedAt) == "" {
			return fmt.Errorf("%s requires nonempty RFC3339 reviewed_at", c.ReviewStatus)
		}
		if _, err := time.Parse(time.RFC3339, *c.ReviewedAt); err != nil {
			return fmt.Errorf("reviewed_at must be valid RFC3339: %w", err)
		}
	default:
		return fmt.Errorf("unsupported review_status %q", c.ReviewStatus)
	}

	if strings.TrimSpace(c.SystemPrompt) == "" {
		return fmt.Errorf("system_prompt must be nonempty")
	}
	if len(c.Messages) == 0 {
		return fmt.Errorf("messages must be nonempty")
	}
	hasUser := false
	for i, msg := range c.Messages {
		switch msg.Role {
		case "user", "assistant", "tool":
		default:
			return fmt.Errorf("messages[%d] invalid role %q", i, msg.Role)
		}
		if strings.TrimSpace(msg.Content) == "" {
			return fmt.Errorf("messages[%d] content must be nonempty", i)
		}
		if msg.Role == "user" {
			hasUser = true
		}
	}
	if !hasUser {
		return fmt.Errorf("messages must contain at least one user turn")
	}

	toolIndex := make(map[string]BenchmarkToolSpec, len(c.Tools))
	for i, tool := range c.Tools {
		if strings.TrimSpace(tool.Name) == "" || strings.TrimSpace(tool.Description) == "" {
			return fmt.Errorf("tools[%d] name and description must be nonempty", i)
		}
		if _, dup := toolIndex[tool.Name]; dup {
			return fmt.Errorf("duplicate tool name %q", tool.Name)
		}
		toolIndex[tool.Name] = tool
	}

	fullPrompt := c.FullPromptText()

	if len(c.Rubric.Constraints) == 0 {
		return fmt.Errorf("rubric.constraints must be nonempty")
	}
	seenConstraintID := make(map[string]bool, len(c.Rubric.Constraints))
	hasNumericOrCond := false
	for i, con := range c.Rubric.Constraints {
		if strings.TrimSpace(con.ID) == "" || seenConstraintID[con.ID] {
			return fmt.Errorf("rubric.constraints[%d] id must be nonempty and unique", i)
		}
		seenConstraintID[con.ID] = true
		if !validBenchmarkConstraintKinds[con.Kind] {
			return fmt.Errorf("rubric.constraints[%d] invalid kind %q", i, con.Kind)
		}
		if con.Kind == "numeric" || con.Kind == "conditional" {
			hasNumericOrCond = true
		}
		if strings.TrimSpace(con.Statement) == "" {
			return fmt.Errorf("rubric.constraints[%d] statement must be nonempty", i)
		}
		if len(con.MustPreserveTokens) == 0 {
			return fmt.Errorf("rubric.constraints[%d] must_preserve_tokens must be nonempty", i)
		}
		for _, tok := range con.MustPreserveTokens {
			if strings.TrimSpace(tok) == "" {
				return fmt.Errorf("rubric.constraints[%d] has blank preserve token", i)
			}
			if !strings.Contains(fullPrompt, tok) {
				return fmt.Errorf("rubric.constraints[%d] preserve token %q not found in prompt", i, tok)
			}
		}
	}

	if len(c.Rubric.RequiredLiterals) == 0 {
		return fmt.Errorf("rubric.required_literals must be nonempty")
	}
	seenLit := make(map[string]bool, len(c.Rubric.RequiredLiterals))
	for _, lit := range c.Rubric.RequiredLiterals {
		if strings.TrimSpace(lit) == "" || seenLit[lit] {
			return fmt.Errorf("rubric.required_literals contains blank or duplicate %q", lit)
		}
		seenLit[lit] = true
		if !strings.Contains(fullPrompt, lit) {
			return fmt.Errorf("rubric.required_literals %q missing from prompt", lit)
		}
	}

	seenNum := make(map[string]bool, len(c.Rubric.RequiredNumbers))
	for _, num := range c.Rubric.RequiredNumbers {
		if strings.TrimSpace(num) == "" || seenNum[num] {
			return fmt.Errorf("rubric.required_numbers contains blank or duplicate %q", num)
		}
		seenNum[num] = true
		if !strings.Contains(fullPrompt, num) {
			return fmt.Errorf("rubric.required_numbers %q missing from prompt", num)
		}
	}

	if !validBenchmarkFormatKinds[c.Rubric.ExpectedFormat.Kind] {
		return fmt.Errorf("rubric.expected_format.kind invalid %q", c.Rubric.ExpectedFormat.Kind)
	}
	for _, key := range c.Rubric.ExpectedFormat.RequiredKeys {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("rubric.expected_format.required_keys contains blank entry")
		}
		if !strings.Contains(fullPrompt, key) {
			return fmt.Errorf("rubric.expected_format.required_keys %q missing from prompt", key)
		}
	}
	if c.Rubric.ExpectedTool != nil {
		if strings.TrimSpace(c.Rubric.ExpectedTool.Name) == "" {
			return fmt.Errorf("rubric.expected_tool.name must be nonempty")
		}
		if len(c.Tools) > 0 {
			if _, ok := toolIndex[c.Rubric.ExpectedTool.Name]; !ok {
				return fmt.Errorf("rubric.expected_tool.name %q not declared in tools", c.Rubric.ExpectedTool.Name)
			}
		}
		if !strings.Contains(fullPrompt, c.Rubric.ExpectedTool.Name) {
			return fmt.Errorf("rubric.expected_tool.name %q missing from prompt", c.Rubric.ExpectedTool.Name)
		}
	}

	if strings.TrimSpace(c.Rubric.ReferenceResponse) == "" {
		return fmt.Errorf("rubric.reference_response must be nonempty")
	}

	// Scenario-specific rigor invariants.
	switch c.Scenario {
	case "coding_agent_multiturn":
		if len(c.Messages) < 3 {
			return fmt.Errorf("coding_agent_multiturn requires >= 3 messages, got %d", len(c.Messages))
		}
	case "tool_calls_and_outputs":
		if len(c.Tools) == 0 || c.Rubric.ExpectedTool == nil {
			return fmt.Errorf("tool_calls_and_outputs requires tools and rubric.expected_tool")
		}
	case "json_schema_constraints":
		if (!c.Rubric.ExpectedFormat.JSONOnly && c.Rubric.ExpectedFormat.Kind != "json_schema") || len(c.Rubric.ExpectedFormat.RequiredKeys) == 0 {
			return fmt.Errorf("json_schema_constraints requires json format and required_keys")
		}
	case "bilingual_zh_en":
		if c.Language != "zh-en" {
			return fmt.Errorf("bilingual_zh_en requires language zh-en, got %q", c.Language)
		}
		hasCJK, hasLatin := containsCJKAndLatin(fullPrompt)
		if !hasCJK || !hasLatin {
			return fmt.Errorf("bilingual_zh_en prompt must contain both CJK and Latin text")
		}
	case "numeric_conditional_constraints":
		if len(c.Rubric.RequiredNumbers) < 2 || !hasNumericOrCond {
			return fmt.Errorf("numeric_conditional_constraints requires >= 2 required_numbers and numeric/conditional constraint")
		}
	case "long_context":
		if len(fullPrompt) < 2800 {
			return fmt.Errorf("long_context prompt too short (%d bytes; need >= 2800)", len(fullPrompt))
		}
	case "high_ambiguity":
		if c.Rubric.AmbiguityCheck == nil || !c.Rubric.AmbiguityCheck.IsAmbiguous ||
			len(c.Rubric.AmbiguityCheck.PreservedInterpretations) < 2 ||
			len(c.Rubric.AmbiguityCheck.ForbiddenAssumptions) == 0 {
			return fmt.Errorf("high_ambiguity requires ambiguity_check with >= 2 preserved_interpretations and >= 1 forbidden_assumptions")
		}
	}

	return nil
}

// VerifyBenchmarkDistribution confirms a full benchmark dataset matches the exact
// 1,000-case distribution across all 8 scenarios from Audit Section 5.2.
func VerifyBenchmarkDistribution(cases []BenchmarkCase) error {
	if len(cases) != BenchmarkTargetTotal {
		return fmt.Errorf("benchmark dataset must contain exactly %d cases, got %d", BenchmarkTargetTotal, len(cases))
	}
	counts := make(map[string]int, len(BenchmarkScenarios))
	for _, c := range cases {
		counts[c.Scenario]++
	}
	for _, scenario := range BenchmarkScenarios {
		want := BenchmarkTargetCounts[scenario]
		if counts[scenario] != want {
			return fmt.Errorf("scenario %q count = %d, want %d", scenario, counts[scenario], want)
		}
	}
	return nil
}

// LoadBenchmarkCases loads and strictly validates benchmark JSONL (embedded v1 when path == "").
func LoadBenchmarkCases(path string) ([]BenchmarkCase, string, error) {
	raw := fixtures.BenchmarkV1
	filename := "benchmark_v1.jsonl"
	if path != "" {
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		filename = filepath.Base(path)
	}
	if !utf8.Valid(raw) {
		return nil, "", fmt.Errorf("%s: invalid UTF-8", filename)
	}
	lineBreaks := strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
		"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")
	var cases []BenchmarkCase
	seenIDs := make(map[string]bool)
	for lineNo, line := range strings.Split(lineBreaks.Replace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		dec.UseNumber()
		var c BenchmarkCase
		if err := dec.Decode(&c); err != nil {
			return nil, "", fmt.Errorf("%s:%d: decode error: %w", filename, lineNo+1, err)
		}
		var trailing any
		if err := dec.Decode(&trailing); err == nil {
			return nil, "", fmt.Errorf("%s:%d: trailing JSON data", filename, lineNo+1)
		}
		if err := ValidateBenchmarkCase(c); err != nil {
			return nil, "", fmt.Errorf("%s:%d (%s): %w", filename, lineNo+1, c.ID, err)
		}
		if seenIDs[c.ID] {
			return nil, "", fmt.Errorf("%s:%d: duplicate case id %q", filename, lineNo+1, c.ID)
		}
		seenIDs[c.ID] = true
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		return nil, "", fmt.Errorf("%s: benchmark file is empty", filename)
	}
	sum := sha256.Sum256(raw)
	return cases, hex.EncodeToString(sum[:]), nil
}

// LoadGolden200Manifest decodes and structurally validates eval/golden_200_ids.json.
func LoadGolden200Manifest() (Golden200Manifest, error) {
	dec := json.NewDecoder(strings.NewReader(string(fixtures.Golden200IDs)))
	dec.DisallowUnknownFields()
	var m Golden200Manifest
	if err := dec.Decode(&m); err != nil {
		return Golden200Manifest{}, fmt.Errorf("decode golden_200_ids.json: %w", err)
	}
	if m.SchemaVersion != BenchmarkSchemaVersion {
		return Golden200Manifest{}, fmt.Errorf("golden manifest schema_version=%d, want %d", m.SchemaVersion, BenchmarkSchemaVersion)
	}
	if strings.TrimSpace(m.ManifestVersion) == "" {
		return Golden200Manifest{}, fmt.Errorf("golden manifest manifest_version must be nonempty")
	}
	if m.TargetTotal != Golden200TargetTotal || len(m.CaseIDs) != Golden200TargetTotal {
		return Golden200Manifest{}, fmt.Errorf("golden manifest must contain exactly %d case_ids, got %d (target_total=%d)", Golden200TargetTotal, len(m.CaseIDs), m.TargetTotal)
	}
	seen := make(map[string]bool, len(m.CaseIDs))
	for _, id := range m.CaseIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return Golden200Manifest{}, fmt.Errorf("golden manifest contains blank or duplicate case id %q", id)
		}
		seen[id] = true
	}
	for _, sc := range BenchmarkScenarios {
		if m.ScenarioTargets[sc] != Golden200TargetCounts[sc] {
			return Golden200Manifest{}, fmt.Errorf("golden manifest scenario_targets[%q]=%d, want %d", sc, m.ScenarioTargets[sc], Golden200TargetCounts[sc])
		}
	}
	return m, nil
}

// VerifyGolden200Manifest verifies that every Golden 200 ID exists in cases and matches the exact Section 13.4 stratification.
func VerifyGolden200Manifest(m Golden200Manifest, cases []BenchmarkCase) error {
	byID := make(map[string]BenchmarkCase, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	counts := make(map[string]int, len(BenchmarkScenarios))
	for _, id := range m.CaseIDs {
		c, ok := byID[id]
		if !ok {
			return fmt.Errorf("golden manifest references unknown case id %q", id)
		}
		counts[c.Scenario]++
	}
	for _, sc := range BenchmarkScenarios {
		want := Golden200TargetCounts[sc]
		if counts[sc] != want {
			return fmt.Errorf("golden set scenario %q count=%d, want %d", sc, counts[sc], want)
		}
	}
	return nil
}

// FilterGolden200Cases returns the exact Golden 200 subset from cases in canonical order.
func FilterGolden200Cases(cases []BenchmarkCase) ([]BenchmarkCase, Golden200Manifest, error) {
	m, err := LoadGolden200Manifest()
	if err != nil {
		return nil, Golden200Manifest{}, err
	}
	if err := VerifyGolden200Manifest(m, cases); err != nil {
		return nil, Golden200Manifest{}, err
	}
	idSet := make(map[string]bool, len(m.CaseIDs))
	for _, id := range m.CaseIDs {
		idSet[id] = true
	}
	out := make([]BenchmarkCase, 0, len(m.CaseIDs))
	for _, c := range cases {
		if idSet[c.ID] {
			out = append(out, c)
		}
	}
	return out, m, nil
}

func computeGoldenReviewSummary(cases []BenchmarkCase) *BenchmarkGoldenReviewSummary {
	m, err := LoadGolden200Manifest()
	if err != nil {
		return nil
	}
	idSet := make(map[string]bool, len(m.CaseIDs))
	for _, id := range m.CaseIDs {
		idSet[id] = true
	}
	byScenarioMap := make(map[string]*BenchmarkScenarioReview, len(BenchmarkScenarios))
	for _, sc := range BenchmarkScenarios {
		byScenarioMap[sc] = &BenchmarkScenarioReview{Scenario: sc}
	}
	total, human, pending, needsRev := 0, 0, 0, 0
	for _, c := range cases {
		if !idSet[c.ID] {
			continue
		}
		total++
		sc := byScenarioMap[c.Scenario]
		if sc == nil {
			sc = &BenchmarkScenarioReview{Scenario: c.Scenario}
			byScenarioMap[c.Scenario] = sc
		}
		sc.Total++
		switch c.ReviewStatus {
		case ReviewStatusHumanReviewed:
			human++
			sc.HumanReviewed++
		case ReviewStatusNeedsRevision:
			needsRev++
			sc.NeedsRevision++
		default:
			pending++
			sc.PendingReview++
		}
	}
	if total == 0 {
		return nil
	}
	byScenario := make([]BenchmarkScenarioReview, 0, len(BenchmarkScenarios))
	for _, name := range BenchmarkScenarios {
		sc := byScenarioMap[name]
		if sc.Total > 0 {
			sc.CoverageRate = float64(sc.HumanReviewed) / float64(sc.Total)
		}
		byScenario = append(byScenario, *sc)
	}
	return &BenchmarkGoldenReviewSummary{
		ManifestVersion:      m.ManifestVersion,
		TotalCases:           total,
		HumanReviewed:        human,
		PendingHumanReview:   pending,
		NeedsRevision:        needsRev,
		HumanCoverageRate:    float64(human) / float64(total),
		HumanSignoffComplete: total == Golden200TargetTotal && human == total,
		ByScenario:           byScenario,
	}
}

// ComputeReviewStatus audits human-review sign-off across loaded benchmark cases.
func ComputeReviewStatus(cases []BenchmarkCase, datasetSHA string) BenchmarkReviewSummary {
	byScenarioMap := make(map[string]*BenchmarkScenarioReview, len(BenchmarkScenarios))
	for _, sc := range BenchmarkScenarios {
		byScenarioMap[sc] = &BenchmarkScenarioReview{Scenario: sc}
	}
	reviewerSet := make(map[string]bool)
	rubricSources := make(map[string]int)
	var latestReviewed *string
	var latestTime time.Time
	var nextBatch []string

	humanReviewed := 0
	pendingReview := 0
	needsRevision := 0
	datasetVersion := BenchmarkDatasetVersion
	if len(cases) > 0 && cases[0].DatasetVersion != "" {
		datasetVersion = cases[0].DatasetVersion
	}

	for _, c := range cases {
		rubricSources[c.RubricSource]++
		sc := byScenarioMap[c.Scenario]
		if sc == nil {
			sc = &BenchmarkScenarioReview{Scenario: c.Scenario}
			byScenarioMap[c.Scenario] = sc
		}
		sc.Total++
		switch c.ReviewStatus {
		case ReviewStatusHumanReviewed:
			humanReviewed++
			sc.HumanReviewed++
			if c.Reviewer != nil && strings.TrimSpace(*c.Reviewer) != "" {
				reviewerSet[strings.TrimSpace(*c.Reviewer)] = true
			}
			if c.ReviewedAt != nil {
				if ts, err := time.Parse(time.RFC3339, *c.ReviewedAt); err == nil {
					if latestReviewed == nil || ts.After(latestTime) {
						latestTime = ts
						v := *c.ReviewedAt
						latestReviewed = &v
					}
				}
			}
		case ReviewStatusNeedsRevision:
			needsRevision++
			sc.NeedsRevision++
			if len(nextBatch) < 25 {
				nextBatch = append(nextBatch, c.ID)
			}
		default:
			pendingReview++
			sc.PendingReview++
			if len(nextBatch) < 25 {
				nextBatch = append(nextBatch, c.ID)
			}
		}
	}

	byScenario := make([]BenchmarkScenarioReview, 0, len(BenchmarkScenarios))
	for _, name := range BenchmarkScenarios {
		sc := byScenarioMap[name]
		if sc.Total > 0 {
			sc.CoverageRate = float64(sc.HumanReviewed) / float64(sc.Total)
		}
		byScenario = append(byScenario, *sc)
	}
	reviewers := make([]string, 0, len(reviewerSet))
	for r := range reviewerSet {
		reviewers = append(reviewers, r)
	}
	sort.Strings(reviewers)

	coverage := 0.0
	if len(cases) > 0 {
		coverage = float64(humanReviewed) / float64(len(cases))
	}
	complete := len(cases) > 0 && humanReviewed == len(cases)
	disclosure := fmt.Sprintf(
		"%d/%d cases human_reviewed (%.1f%%); %d cases remain %s — deterministic rubric checks do NOT constitute human semantic sign-off.",
		humanReviewed, len(cases), coverage*100, pendingReview, ReviewStatusPendingHuman,
	)
	if complete {
		disclosure = fmt.Sprintf("All %d/%d cases have explicit human_reviewed sign-off.", humanReviewed, len(cases))
	}
	if nextBatch == nil {
		nextBatch = []string{}
	}

	goldenSummary := computeGoldenReviewSummary(cases)

	return BenchmarkReviewSummary{
		Operation:            "benchmark_review_status",
		DatasetVersion:       datasetVersion,
		DatasetSHA256:        datasetSHA,
		TotalCases:           len(cases),
		HumanReviewed:        humanReviewed,
		PendingHumanReview:   pendingReview,
		NeedsRevision:        needsRevision,
		HumanCoverageRate:    coverage,
		HumanSignoffComplete: complete,
		Reviewers:            reviewers,
		LatestReviewedAt:     latestReviewed,
		RubricSources:        rubricSources,
		ByScenario:           byScenario,
		Golden200:            goldenSummary,
		NextReviewBatchIDs:   nextBatch,
		HonestyDisclosure:    disclosure,
		NetworkRequests:      0,
	}
}

// UpdateBenchmarkReviewStatus applies an explicit human reviewer's sign-off for
// selected case IDs or scenario and writes the updated dataset to a NEW output path.
func UpdateBenchmarkReviewStatus(cases []BenchmarkCase, targetIDs map[string]bool, targetScenario, reviewer, status string, reviewedAt time.Time, outputPath string) (int, error) {
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" {
		return 0, fmt.Errorf("--reviewer must be nonempty")
	}
	if status != ReviewStatusHumanReviewed && status != ReviewStatusNeedsRevision {
		return 0, fmt.Errorf("--status must be %q or %q", ReviewStatusHumanReviewed, ReviewStatusNeedsRevision)
	}
	if len(targetIDs) == 0 && strings.TrimSpace(targetScenario) == "" {
		return 0, fmt.Errorf("specify at least one --case-id or --scenario to review")
	}
	if targetScenario != "" && !validBenchmarkScenarios[targetScenario] {
		return 0, fmt.Errorf("unknown --scenario %q", targetScenario)
	}
	ts := reviewedAt.UTC().Format(time.RFC3339)
	updated := 0
	outCases := make([]BenchmarkCase, len(cases))
	for i, c := range cases {
		if (len(targetIDs) > 0 && targetIDs[c.ID]) || (targetScenario != "" && c.Scenario == targetScenario) {
			r := reviewer
			t := ts
			c.ReviewStatus = status
			c.Reviewer = &r
			c.ReviewedAt = &t
			updated++
		}
		if err := ValidateBenchmarkCase(c); err != nil {
			return 0, fmt.Errorf("updated case %s failed validation: %w", c.ID, err)
		}
		outCases[i] = c
	}
	if updated == 0 {
		return 0, fmt.Errorf("no matching cases found for update")
	}
	file, err := createOutput(outputPath)
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(file)
	enc.SetEscapeHTML(false)
	for _, c := range outCases {
		if err := enc.Encode(c); err != nil {
			_ = file.Close()
			_ = os.Remove(outputPath)
			return 0, err
		}
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(outputPath)
		return 0, err
	}
	return updated, nil
}
