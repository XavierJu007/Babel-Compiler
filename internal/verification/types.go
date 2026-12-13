package verification

import (
	"context"
	"strings"
)

const (
	PolicyVersion      = "semantic-gate-v2"
	BlindPolicyVersion = "semantic-blind-v1"
)

// ValidationResult describes a verification check's structured verdict.
// A passed LLM comparison is evidence from that check, not a formal proof of equivalence.
type ValidationResult struct {
	Status        string            `json:"status"` // not_run | passed | failed | error
	Method        string            `json:"method"` // none | local_checks | local_fast | llm_compare | blind_read
	PolicyVersion string            `json:"policy_version"`
	Issues        []string          `json:"issues"`
	Stages        []ValidationStage `json:"stages,omitempty"`
}

// ValidationStage captures one stage inside a multi-stage verification run (e.g. blind validation).
type ValidationStage struct {
	Name          string        `json:"name"`
	Status        string        `json:"status"`
	Model         string        `json:"model,omitempty"`
	PolicyVersion string        `json:"policy_version"`
	Issues        []string      `json:"issues"`
	DurationMS    int64         `json:"duration_ms,omitempty"`
	Reading       *BlindReading `json:"reading,omitempty"`
}

// BlindReading is the structured semantic extraction produced by the independent blind reader.
type BlindReading struct {
	SchemaVersion int             `json:"schema_version"`
	Entities      []string        `json:"entities"`
	Relations     []BlindRelation `json:"relations"`
	Ambiguities   []string        `json:"ambiguities"`
}

// BlindRelation is one factual/normative relation extracted from the candidate text.
type BlindRelation struct {
	Subject    string          `json:"subject"`
	Relation   string          `json:"relation"`
	Object     string          `json:"object"`
	Conditions []string        `json:"conditions"`
	Scope      string          `json:"scope"`
	Modality   string          `json:"modality"`
	Negated    bool            `json:"negated"`
	Quantities []BlindQuantity `json:"quantities"`
	Evidence   string          `json:"evidence"`
}

// BlindQuantity preserves literal numeric values, units, and operators without float coercion.
type BlindQuantity struct {
	Value      string `json:"value"`
	Unit       string `json:"unit"`
	Comparison string `json:"comparison"`
	AppliesTo  string `json:"applies_to"`
}

// ValidationError wraps a failed or errored ValidationResult as an error.
type ValidationError struct {
	Validation ValidationResult
}

func (e *ValidationError) Error() string {
	prefix := "[语义门禁拦截] "
	if e.Validation.Status == "error" {
		prefix = "[审计服务异常] "
	}
	return prefix + strings.Join(e.Validation.Issues, "; ")
}

// NewResult constructs a ValidationResult with the standard policy version and non-nil Issues slice.
func NewResult(status, method string, issues ...string) ValidationResult {
	if issues == nil {
		issues = []string{}
	}
	return ValidationResult{
		Status:        status,
		Method:        method,
		PolicyVersion: PolicyVersion,
		Issues:        issues,
	}
}

// Summary formats a human-readable audit verdict string.
func Summary(result ValidationResult) string {
	switch result.Status {
	case "passed":
		if result.Method == "local_fast" {
			return "[PASS] 本地确定性压缩/短文本直通放行，无需模型往返"
		}
		if result.Method == "blind_read" {
			return "[PASS] 独立阅读与对照通过；不构成语义等价或跨模型保证"
		}
		return "[PASS] 本次字面检查未发现明确冲突，模型对照通过；不构成语义等价或跨模型保证"
	case "failed", "error":
		return (&ValidationError{Validation: result}).Error()
	default:
		return ""
	}
}

// Caller abstracts an LLM invocation used by compare and blind validators.
type Caller interface {
	Call(ctx context.Context, sysPrompt, userPrompt string, temp float64, maxTokens int) (string, error)
	ModelName() string
}

// GuardReport breaks down deterministic local guard checks by category for diagnostics & Inspector.
type GuardReport struct {
	LiteralIssues []string `json:"literal_issues,omitempty"`
	NumericIssues []string `json:"numeric_issues,omitempty"`
	ModalIssues   []string `json:"modal_issues,omitempty"`
	OtherIssues   []string `json:"other_issues,omitempty"`
}

// Passed reports whether all deterministic local guards passed with zero issues.
func (r GuardReport) Passed() bool {
	return len(r.LiteralIssues) == 0 && len(r.NumericIssues) == 0 && len(r.ModalIssues) == 0 && len(r.OtherIssues) == 0
}

// AllIssues flattens all guard issues in canonical order (literal -> numeric -> modal -> other).
func (r GuardReport) AllIssues() []string {
	total := len(r.LiteralIssues) + len(r.NumericIssues) + len(r.ModalIssues) + len(r.OtherIssues)
	if total == 0 {
		return nil
	}
	out := make([]string, 0, total)
	out = append(out, r.LiteralIssues...)
	out = append(out, r.NumericIssues...)
	out = append(out, r.ModalIssues...)
	out = append(out, r.OtherIssues...)
	return out
}

// ToValidationResult converts a GuardReport into a structured ValidationResult.
func (r GuardReport) ToValidationResult() ValidationResult {
	issues := r.AllIssues()
	if len(issues) == 0 {
		return NewResult("passed", "local_checks")
	}
	return NewResult("failed", "local_checks", issues...)
}
