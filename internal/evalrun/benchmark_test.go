package evalrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
)

// TestBenchmarkV1GeneratorDefaults verifies the deterministic dataset generator
// produces 1,000 pending_human_review cases with zero fabricated reviewer metadata.
func TestBenchmarkV1GeneratorDefaults(t *testing.T) {
	generated := GenerateBenchmarkV1()
	if err := VerifyBenchmarkDistribution(generated); err != nil {
		t.Fatalf("generator distribution check failed: %v", err)
	}
	tc, err := NewBenchmarkTokenCounter("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	seenSys := make(map[string]string, len(generated))
	seenFull := make(map[string]string, len(generated))
	for _, c := range generated {
		if err := ValidateBenchmarkCase(c); err != nil {
			t.Fatalf("generated case %s invalid: %v", c.ID, err)
		}
		if c.ReviewStatus != ReviewStatusPendingHuman {
			t.Fatalf("generated case %s review_status=%q, want %q", c.ID, c.ReviewStatus, ReviewStatusPendingHuman)
		}
		if c.Reviewer != nil || c.ReviewedAt != nil {
			t.Fatalf("generated case %s must have empty reviewer/reviewed_at", c.ID)
		}
		if prev, dup := seenSys[c.SystemPrompt]; dup {
			t.Fatalf("duplicate generated system_prompt between %s and %s", prev, c.ID)
		}
		seenSys[c.SystemPrompt] = c.ID
		full := c.FullPromptText()
		if prev, dup := seenFull[full]; dup {
			t.Fatalf("duplicate generated full prompt between %s and %s", prev, c.ID)
		}
		seenFull[full] = c.ID
		if c.Scenario == "long_context" && tc.Count(full) < 650 {
			t.Fatalf("generated long_context case %s too short", c.ID)
		}
	}
	review := ComputeReviewStatus(generated, strings.Repeat("0", 64))
	if review.TotalCases != 1000 || review.HumanReviewed != 0 || review.PendingHumanReview != 1000 || review.NeedsRevision != 0 || review.HumanSignoffComplete {
		t.Fatalf("unexpected generator review summary: %+v", review)
	}
	if review.Golden200 == nil || review.Golden200.TotalCases != 200 || review.Golden200.HumanReviewed != 0 || review.Golden200.PendingHumanReview != 200 {
		t.Fatalf("unexpected generator golden 200 summary: %+v", review.Golden200)
	}
}

// TestBenchmarkV1EmbeddedDatasetIntegrity validates live dataset integrity without
// hardcoding human_reviewed == 0, so real human reviews can be committed seamlessly (R2-P1-07).
func TestBenchmarkV1EmbeddedDatasetIntegrity(t *testing.T) {
	cases, sha, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatalf("LoadBenchmarkCases embedded failed: %v", err)
	}
	if len(sha) != 64 {
		t.Fatalf("expected 64-char sha256, got %q", sha)
	}
	if err := VerifyBenchmarkDistribution(cases); err != nil {
		t.Fatalf("distribution check failed: %v", err)
	}

	// Verify immutable content matches the deterministic generator while allowing
	// review_status / reviewer / reviewed_at to advance through real human review.
	generated := GenerateBenchmarkV1()
	if len(generated) != len(cases) {
		t.Fatalf("generator count %d != embedded count %d", len(generated), len(cases))
	}

	tc, err := NewBenchmarkTokenCounter("o200k_base")
	if err != nil {
		t.Fatal(err)
	}

	seenSys := make(map[string]string, len(cases))
	seenFull := make(map[string]string, len(cases))
	allowedDomains := map[string]bool{
		"common": true, "application-security": true, "api-contract": true, "concurrency": true, "coding-agent": true,
	}

	for i, c := range cases {
		if c.ID != generated[i].ID || c.Scenario != generated[i].Scenario || c.SystemPrompt != generated[i].SystemPrompt {
			t.Fatalf("embedded benchmark_v1.jsonl drifted from generator at index %d (%s vs %s)", i, c.ID, generated[i].ID)
		}
		if prev, dup := seenSys[c.SystemPrompt]; dup {
			t.Fatalf("duplicate system_prompt between %s and %s", prev, c.ID)
		}
		seenSys[c.SystemPrompt] = c.ID

		full := c.FullPromptText()
		if prev, dup := seenFull[full]; dup {
			t.Fatalf("duplicate full prompt between %s and %s", prev, c.ID)
		}
		seenFull[full] = c.ID

		// Honest review metadata invariants (supports real progress from 0..1000).
		switch c.ReviewStatus {
		case ReviewStatusHumanReviewed, ReviewStatusNeedsRevision:
			if c.Reviewer == nil || strings.TrimSpace(*c.Reviewer) == "" {
				t.Fatalf("case %s (%s) must have non-empty reviewer", c.ID, c.ReviewStatus)
			}
			if c.ReviewedAt == nil || strings.TrimSpace(*c.ReviewedAt) == "" {
				t.Fatalf("case %s (%s) must have non-empty reviewed_at", c.ID, c.ReviewStatus)
			}
			if _, err := time.Parse(time.RFC3339, *c.ReviewedAt); err != nil {
				t.Fatalf("case %s invalid RFC3339 reviewed_at %q: %v", c.ID, *c.ReviewedAt, err)
			}
		case ReviewStatusPendingHuman:
			if (c.Reviewer != nil && strings.TrimSpace(*c.Reviewer) != "") ||
				(c.ReviewedAt != nil && strings.TrimSpace(*c.ReviewedAt) != "") {
				t.Fatalf("case %s must not fabricate reviewer/reviewed_at while pending", c.ID)
			}
		default:
			t.Fatalf("case %s has unsupported review_status %q", c.ID, c.ReviewStatus)
		}

		if c.DatasetVersion != BenchmarkDatasetVersion {
			t.Fatalf("case %s dataset_version=%q, want %q", c.ID, c.DatasetVersion, BenchmarkDatasetVersion)
		}
		for _, d := range c.Domains {
			if !allowedDomains[d] {
				t.Fatalf("case %s uses non-builtin Babel domain %q", c.ID, d)
			}
		}

		if c.Scenario == "long_context" {
			tok := tc.Count(full)
			if tok < 650 {
				t.Fatalf("long_context case %s has only %d o200k_base tokens (want >= 650)", c.ID, tok)
			}
		}

		grade := GradeBenchmarkResponseLive(c, c.Rubric.ReferenceResponse, nil)
		if !grade.TaskSuccess {
			t.Fatalf("case %s reference_response failed self-grading: %v", c.ID, grade.FailureReasons)
		}
		if c.Rubric.ExpectedTool != nil {
			if !grade.HasToolCheck || !grade.ToolSelectionCorrect || grade.ParamsCorrect != grade.ParamsTotal {
				t.Fatalf("case %s tool rubric self-check failed: %+v", c.ID, grade)
			}
		}
		if c.Rubric.AmbiguityCheck != nil && c.Rubric.AmbiguityCheck.IsAmbiguous {
			if !grade.AmbiguityChecked || !grade.AmbiguityPreserved {
				t.Fatalf("case %s ambiguity rubric self-check failed: %+v", c.ID, grade)
			}
		}
	}

	review := ComputeReviewStatus(cases, sha)
	if review.TotalCases != BenchmarkTargetTotal {
		t.Fatalf("total_cases=%d, want %d", review.TotalCases, BenchmarkTargetTotal)
	}
	if review.HumanReviewed+review.PendingHumanReview+review.NeedsRevision != review.TotalCases {
		t.Fatalf("review counts do not sum to total: %+v", review)
	}
	if review.HumanSignoffComplete != (review.HumanReviewed == review.TotalCases) {
		t.Fatalf("human_signoff_complete inconsistent: %+v", review)
	}
	if review.Golden200 == nil || review.Golden200.TotalCases != Golden200TargetTotal {
		t.Fatalf("missing or malformed golden_200 coverage: %+v", review.Golden200)
	}
	if review.Golden200.HumanReviewed+review.Golden200.PendingHumanReview+review.Golden200.NeedsRevision != review.Golden200.TotalCases {
		t.Fatalf("golden_200 counts do not sum to 200: %+v", review.Golden200)
	}
}

func TestBenchmarkValidationRejectsInvalidAndFakedReview(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	valid := cases[0]

	t.Run("reject_human_reviewed_without_reviewer", func(t *testing.T) {
		c := valid
		c.ReviewStatus = ReviewStatusHumanReviewed
		c.Reviewer = nil
		ts := time.Now().UTC().Format(time.RFC3339)
		c.ReviewedAt = &ts
		if err := ValidateBenchmarkCase(c); err == nil || !strings.Contains(err.Error(), "reviewer") {
			t.Fatalf("expected reviewer validation error, got %v", err)
		}
	})

	t.Run("reject_human_reviewed_bad_timestamp", func(t *testing.T) {
		c := valid
		c.ReviewStatus = ReviewStatusHumanReviewed
		r := "@alice"
		badTS := "not-a-timestamp"
		c.Reviewer = &r
		c.ReviewedAt = &badTS
		if err := ValidateBenchmarkCase(c); err == nil || !strings.Contains(err.Error(), "RFC3339") {
			t.Fatalf("expected RFC3339 validation error, got %v", err)
		}
	})

	t.Run("reject_pending_with_reviewer", func(t *testing.T) {
		c := valid
		c.ReviewStatus = ReviewStatusPendingHuman
		r := "@fake"
		c.Reviewer = &r
		if err := ValidateBenchmarkCase(c); err == nil || !strings.Contains(err.Error(), "must not set reviewer") {
			t.Fatalf("expected pending-reviewer conflict error, got %v", err)
		}
	})

	t.Run("reject_missing_required_literal", func(t *testing.T) {
		c := valid
		c.Rubric.RequiredLiterals = append([]string{}, valid.Rubric.RequiredLiterals...)
		c.Rubric.RequiredLiterals = append(c.Rubric.RequiredLiterals, "LITERAL_NOT_IN_PROMPT_XYZ")
		if err := ValidateBenchmarkCase(c); err == nil || !strings.Contains(err.Error(), "missing from prompt") {
			t.Fatalf("expected missing literal error, got %v", err)
		}
	})

	t.Run("reject_missing_required_format_key", func(t *testing.T) {
		c := valid
		c.Rubric.ExpectedFormat.RequiredKeys = append([]string{}, valid.Rubric.ExpectedFormat.RequiredKeys...)
		c.Rubric.ExpectedFormat.RequiredKeys = append(c.Rubric.ExpectedFormat.RequiredKeys, "undeclared_json_key_xyz")
		if err := ValidateBenchmarkCase(c); err == nil || !strings.Contains(err.Error(), "required_keys") {
			t.Fatalf("expected missing required_keys error, got %v", err)
		}
	})

	t.Run("reject_wrong_distribution", func(t *testing.T) {
		if err := VerifyBenchmarkDistribution(cases[:10]); err == nil {
			t.Fatalf("expected distribution error for 10 cases")
		}
	})
}

func TestBenchmarkReviewStatusAndSignoffWorkflow(t *testing.T) {
	tmp := t.TempDir()
	fixturePath := filepath.Join(tmp, "fixture_v1.jsonl")
	updatedPath := filepath.Join(tmp, "reviewed.jsonl")
	mixedPath := filepath.Join(tmp, "mixed.jsonl")

	// 1. Live embedded dataset review-status: assert structural invariants (never hardcode human_reviewed == 0!).
	var out, errBuf bytes.Buffer
	if code := RunCLI([]string{"benchmark", "review-status"}, &out, &errBuf); code != 0 {
		t.Fatalf("review-status exit=%d stderr=%q", code, errBuf.String())
	}
	var statusDoc BenchmarkReviewSummary
	if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
		t.Fatalf("decode review-status: %v", err)
	}
	if statusDoc.TotalCases != 1000 ||
		statusDoc.HumanReviewed+statusDoc.PendingHumanReview+statusDoc.NeedsRevision != statusDoc.TotalCases ||
		statusDoc.HumanSignoffComplete != (statusDoc.HumanReviewed == statusDoc.TotalCases) {
		t.Fatalf("live review-status invariants broken: %+v", statusDoc)
	}
	if statusDoc.Golden200 == nil || statusDoc.Golden200.TotalCases != 200 ||
		statusDoc.Golden200.HumanReviewed+statusDoc.Golden200.PendingHumanReview+statusDoc.Golden200.NeedsRevision != 200 {
		t.Fatalf("live golden_200 review invariants broken: %+v", statusDoc.Golden200)
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"benchmark", "review-status", "--format", "markdown"}, &out, &errBuf); code != 0 {
		t.Fatalf("review-status markdown exit=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "| `high_ambiguity` | 50 |") || !strings.Contains(out.String(), "## Golden 200 Review Coverage") {
		t.Fatalf("missing expected tables in markdown:\n%s", out.String())
	}

	// 2. Write an isolated fixture copy from GenerateBenchmarkV1() so batch-review CLI
	// tests never depend on live dataset progress (R2-P1-07).
	if err := WriteBenchmarkDatasetJSONL(fixturePath, GenerateBenchmarkV1()); err != nil {
		t.Fatalf("write isolated fixture: %v", err)
	}

	out.Reset()
	errBuf.Reset()
	code := RunCLI([]string{
		"benchmark", "review-update",
		"--dataset", fixturePath,
		"--reviewer", "@senior-auditor",
		"--status", ReviewStatusHumanReviewed,
		"--case-id", "camt-001",
		"--case-id", "sysp-001",
		"--scenario", "high_ambiguity",
		"--output", updatedPath,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("review-update exit=%d stderr=%q stdout=%q", code, errBuf.String(), out.String())
	}

	// 3. O_EXCL refuses to overwrite existing file
	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{
		"benchmark", "review-update",
		"--dataset", fixturePath,
		"--reviewer", "@senior-auditor",
		"--case-id", "camt-002",
		"--output", updatedPath,
	}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on duplicate output file, got %d", code)
	}

	// 4. Reload isolated fixture copy and verify exact 52/948 + Golden 200 coverage + --min-golden-reviewed gate
	updatedCases, updatedSHA, err := LoadBenchmarkCases(updatedPath)
	if err != nil {
		t.Fatalf("load updated dataset: %v", err)
	}
	after := ComputeReviewStatus(updatedCases, updatedSHA)
	if after.HumanReviewed != 52 || after.PendingHumanReview != 948 || after.NeedsRevision != 0 || after.HumanSignoffComplete {
		t.Fatalf("unexpected post-signoff status: %+v", after)
	}
	if len(after.Reviewers) != 1 || after.Reviewers[0] != "@senior-auditor" || after.LatestReviewedAt == nil {
		t.Fatalf("unexpected reviewer metadata: %+v", after)
	}
	// All 10 golden high_ambiguity cases + camt-001/sysp-001 (whichever are in Golden 200) must be counted honestly.
	if after.Golden200 == nil || after.Golden200.HumanReviewed < 10 {
		t.Fatalf("expected >= 10 golden high_ambiguity cases reviewed, got %+v", after.Golden200)
	}

	// --min-golden-reviewed passes when met (10) and exits 2 when unmet (50)
	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"benchmark", "review-status", "--dataset", updatedPath, "--golden-only", "--min-golden-reviewed", "10"}, &out, &errBuf); code != 0 {
		t.Fatalf("expected --min-golden-reviewed 10 to pass on updated fixture, got exit=%d stderr=%q", code, errBuf.String())
	}
	var goldenStatus BenchmarkReviewSummary
	if err := json.Unmarshal(out.Bytes(), &goldenStatus); err != nil {
		t.Fatalf("decode golden review-status: %v", err)
	}
	if !goldenStatus.GoldenOnly || goldenStatus.TotalCases != 200 || goldenStatus.GoldenGatePassed == nil || !*goldenStatus.GoldenGatePassed {
		t.Fatalf("unexpected golden review-status output: %+v", goldenStatus)
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"benchmark", "review-status", "--dataset", updatedPath, "--min-golden-reviewed", "50"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 when --min-golden-reviewed 50 is unmet, got %d", code)
	}

	// 5. Flag a case as needs_revision on top of updated fixture and verify sum invariant holds cleanly.
	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{
		"benchmark", "review-update",
		"--dataset", updatedPath,
		"--reviewer", "@second-reviewer",
		"--status", ReviewStatusNeedsRevision,
		"--case-id", "camt-002",
		"--output", mixedPath,
	}, &out, &errBuf); code != 0 {
		t.Fatalf("needs_revision update failed exit=%d stderr=%q", code, errBuf.String())
	}
	mixedCases, mixedSHA, err := LoadBenchmarkCases(mixedPath)
	if err != nil {
		t.Fatal(err)
	}
	mixed := ComputeReviewStatus(mixedCases, mixedSHA)
	if mixed.HumanReviewed != 52 || mixed.NeedsRevision != 1 || mixed.PendingHumanReview != 947 ||
		mixed.HumanReviewed+mixed.NeedsRevision+mixed.PendingHumanReview != 1000 {
		t.Fatalf("unexpected mixed review summary: %+v", mixed)
	}
}

func TestBenchmarkGuardsRejectMutationsAndFallback(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}

	// Find one numeric_conditional_constraints case and one high_ambiguity case.
	var numCase, ambCase BenchmarkCase
	for _, c := range cases {
		if c.Scenario == "numeric_conditional_constraints" && numCase.ID == "" {
			numCase = c
		}
		if c.Scenario == "high_ambiguity" && ambCase.ID == "" {
			ambCase = c
		}
	}

	t.Run("numeric_guard_catches_flipped_comparator", func(t *testing.T) {
		orig := EffectivePrompt{
			SystemPrompt: numCase.SystemPrompt,
			Messages:     cloneMessages(numCase.Messages),
		}
		mutated := EffectivePrompt{
			SystemPrompt: strings.ReplaceAll(numCase.SystemPrompt, "<=", "<"),
			Messages:     cloneMessages(numCase.Messages),
		}
		ok, reason, issues := VerifyCandidateGuards(orig, mutated, 500, 300)
		if ok || reason != "validation_failed_fallback" || len(issues) == 0 {
			t.Fatalf("expected numeric guard rejection, got ok=%v reason=%q issues=%v", ok, reason, issues)
		}
	})

	t.Run("ambiguity_guard_catches_dropped_interpretation_and_cue", func(t *testing.T) {
		orig := EffectivePrompt{
			SystemPrompt: ambCase.SystemPrompt,
			Messages:     cloneMessages(ambCase.Messages),
		}
		// Drop explicit ambiguity cue ("CLARIFICATION_REQUIRED") and verify prompt-driven guard catches it.
		mutated := EffectivePrompt{
			SystemPrompt: strings.ReplaceAll(ambCase.SystemPrompt, "CLARIFICATION_REQUIRED", "CONFIRMED"),
			Messages:     cloneMessages(ambCase.Messages),
		}
		ok, reason, issues := VerifyCandidateGuards(orig, mutated, 500, 300)
		if ok || reason != "ambiguity_guard_fallback" || len(issues) == 0 {
			t.Fatalf("expected ambiguity guard rejection, got ok=%v reason=%q issues=%v", ok, reason, issues)
		}
	})

	t.Run("token_expansion_rejected", func(t *testing.T) {
		orig := EffectivePrompt{
			SystemPrompt: numCase.SystemPrompt,
			Messages:     cloneMessages(numCase.Messages),
		}
		ok, reason, _ := VerifyCandidateGuards(orig, orig.Clone(), 400, 405)
		if ok || reason != "candidate_not_smaller" {
			t.Fatalf("expected candidate_not_smaller, got ok=%v reason=%q", ok, reason)
		}
	})

	t.Run("tool_distiller_rubric_blind_preserves_failure_and_shrinks_passing_logs", func(t *testing.T) {
		raw := genPassingTestLog("go", "ledger", 20, "TestCriticalLockGuard", "ledger/lock.go", 92, "fencing token stale")
		distilled := LocalDistillToolOutput(raw)
		if len(distilled) >= len(raw) {
			t.Fatalf("expected distilled log shorter than raw (%d >= %d)", len(distilled), len(raw))
		}
		for _, must := range []string{"TestCriticalLockGuard", "ledger/lock.go:92", "fencing token stale", "--- FAIL:"} {
			if !strings.Contains(distilled, must) {
				t.Fatalf("distilled tool log dropped critical token %q:\n%s", must, distilled)
			}
		}
	})

	t.Run("arm_d_validator_token_accounting_respects_method", func(t *testing.T) {
		if in, out := extractArmDValidatorTokens(Record{"validation": Record{"method": "local_checks"}}, 300, 200); in != 0 || out != 0 {
			t.Fatalf("local_checks must charge 0 LLM validator tokens, got (%d, %d)", in, out)
		}
		if in, out := extractArmDValidatorTokens(Record{"validation": Record{"method": "local_fast"}}, 300, 200); in != 0 || out != 0 {
			t.Fatalf("local_fast must charge 0 LLM validator tokens, got (%d, %d)", in, out)
		}
		if in, out := extractArmDValidatorTokens(Record{
			"validation": Record{
				"method": "llm_compare",
				"usage":  Record{"prompt_tokens": 412, "completion_tokens": 19},
			},
		}, 300, 200); in != 412 || out != 19 {
			t.Fatalf("expected exact reported validation usage (412, 19), got (%d, %d)", in, out)
		}
		if in, out := extractArmDValidatorTokens(Record{"validation": Record{"method": "llm_compare"}}, 300, 200); in != 500 || out != 36 {
			t.Fatalf("expected fallback estimate (500, 36) for llm_compare without usage, got (%d, %d)", in, out)
		}
	})
}

func TestBenchmarkOffline1000CaseRegressionGates(t *testing.T) {
	cases, sha, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := RunBenchmarkOffline(cases, sha, []string{"A", "B", "C", "D"}, "o200k_base", DefaultBenchmarkPricing(), nil)
	if err != nil {
		t.Fatalf("RunBenchmarkOffline failed: %v", err)
	}
	if summary.CasesTotal != 1000 {
		t.Fatalf("cases_total=%d, want 1000", summary.CasesTotal)
	}
	if summary.SemanticFidelityMode != SemanticModeOfflineRubricOnly || summary.LiveSemanticEvaluated {
		t.Fatalf("offline run must honestly declare offline_rubric_only mode: %+v", summary)
	}
	if summary.NetworkRequests != 0 {
		t.Fatalf("offline run made %d network requests", summary.NetworkRequests)
	}
	if len(summary.ByScenario) != 8 {
		t.Fatalf("expected 8 scenarios in breakdown, got %d", len(summary.ByScenario))
	}

	// Verify all 4 arms populated with valid metrics.
	for _, arm := range []string{"A", "B", "C", "D"} {
		m, ok := summary.Arms[arm]
		if !ok {
			t.Fatalf("missing arm %s", arm)
		}
		if m.CasesEvaluated != 1000 {
			t.Fatalf("arm %s evaluated=%d, want 1000", arm, m.CasesEvaluated)
		}
		if m.ToolSelectionAccuracy == nil || m.ParameterAccuracy == nil || m.AmbiguityPreservationRate == nil {
			t.Fatalf("arm %s missing tool/param/ambiguity accuracy rates", arm)
		}
		if m.LiteralPreservationRate != 1.0 || m.NumericPreservationRate != 1.0 || *m.AmbiguityPreservationRate != 1.0 {
			t.Fatalf("arm %s constraint regression detected: lit=%.4f num=%.4f amb=%.4f",
				arm, m.LiteralPreservationRate, m.NumericPreservationRate, *m.AmbiguityPreservationRate)
		}
	}

	// Arm B and Arm D must beat Arm A on net cost (positive net savings).
	if summary.Arms["B"].NetCostDeltaUSD >= 0 {
		t.Fatalf("expected Arm B net cost delta < 0, got %.6f", summary.Arms["B"].NetCostDeltaUSD)
	}
	if summary.Arms["D"].NetCostDeltaUSD >= 0 {
		t.Fatalf("expected Arm D net cost delta < 0, got %.6f", summary.Arms["D"].NetCostDeltaUSD)
	}
	if summary.Arms["D"].TokenSavingsRate <= summary.Arms["B"].TokenSavingsRate {
		t.Fatalf("expected Arm D savings (%.4f) > Arm B savings (%.4f)", summary.Arms["D"].TokenSavingsRate, summary.Arms["B"].TokenSavingsRate)
	}
	if summary.Arms["D"].CacheHits == 0 {
		t.Fatalf("expected Arm D to record cache hits > 0")
	}
	if summary.Arms["B"].ExtraLatencyMS.P95MS <= 0 || summary.Arms["D"].ExtraLatencyMS.P95MS <= 0 {
		t.Fatalf("expected non-zero measured latency samples: B=%+v D=%+v", summary.Arms["B"].ExtraLatencyMS, summary.Arms["D"].ExtraLatencyMS)
	}

	// Enforce standard regression gates.
	gates := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
	if !gates.AllPass {
		for _, ch := range gates.Checks {
			if !ch.Passed {
				t.Errorf("gate FAILED: %s (arm %s): %s", ch.Name, ch.Arm, ch.Detail)
			}
		}
		t.Fatalf("regression gates failed on 1,000-case benchmark")
	}

	// Verify impossible gate threshold fails cleanly.
	impossible := DefaultOfflineGateThresholds()
	impossible.ArmBMinTokenSavingsRate = 0.99
	badGates := EvaluateBenchmarkGates(summary, impossible)
	if badGates.AllPass {
		t.Fatalf("expected impossible compression gate to fail")
	}

	// Verify Markdown rendering contains all key sections & honest banner (without hardcoding 0 human reviews).
	summary.RegressionGates = &gates
	md := FormatBenchmarkMarkdown(summary)
	for _, want := range []string{
		"offline_rubric_only",
		fmt.Sprintf("%d / 1000", summary.HumanReviewCoverage.HumanReviewed),
		"Golden 200 Review Coverage",
		"Four-Arm Comparison",
		"Token & Net Cost Breakdown",
		"Per-Scenario Token Savings",
		"Paired A vs D Confusion Matrix",
		"Regression Gates (PASS)",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown report missing %q", want)
		}
	}
}

func TestBenchmarkLiveABCDWithMockBabelAndUpstream(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}

	// Pick 4 diverse cases covering coding_agent, tool_calls_and_outputs, json_schema, high_ambiguity.
	var picked []BenchmarkCase
	wantedScenarios := map[string]bool{
		"coding_agent_multiturn":  true,
		"tool_calls_and_outputs":  true,
		"json_schema_constraints": true,
		"high_ambiguity":          true,
	}
	for _, c := range cases {
		if wantedScenarios[c.Scenario] {
			picked = append(picked, c)
			delete(wantedScenarios, c.Scenario)
		}
	}
	if len(picked) != 4 {
		t.Fatalf("expected 4 picked cases, got %d", len(picked))
	}

	// Build lookup from case ID / snippet to reference response for deterministic mock upstream.
	var babelCompileCalls atomic.Int64
	var babelValidateCalls atomic.Int64
	var upstreamCalls atomic.Int64
	var mu sync.Mutex
	autoSeen := make(map[string]bool)

	mockBabel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"detail":"bad json"}`, http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/api/compile":
			babelCompileCalls.Add(1)
			text := textValue(req["text"])
			strategy := textValue(req["strategy"])
			comp := LocalCompressText(text)
			if strategy == "deep" || strategy == "auto" {
				// Produce a further shortened candidate.
				comp = strings.ReplaceAll(comp, "Please ", "")
				comp = strings.ReplaceAll(comp, "strictly ", "")
				if len(comp) >= len(text) {
					comp = text[:maxInt(1, len(text)-20)]
				}
			}
			// Simulate strict_gate HTTP 422 fallback on high_ambiguity for Arm D!
			if strategy == "auto" && strings.Contains(text, "CLARIFICATION_REQUIRED") {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(Record{
					"detail":   "validation failed",
					"compiled": comp,
					"strategy": "deep",
					"validation": Record{
						"status": "failed", "method": "llm_compare",
						"policy_version": ComparePolicy, "issues": []string{"ambiguity_guard"},
					},
				})
				return
			}
			cacheHit := false
			if strategy == "auto" {
				mu.Lock()
				if autoSeen[text] {
					cacheHit = true
				} else {
					autoSeen[text] = true
				}
				mu.Unlock()
			}
			respBody := Record{
				"compiled":  comp,
				"strategy":  strategy,
				"cache_hit": cacheHit,
				"usage": Record{
					"prompt_tokens":     180,
					"completion_tokens": 90,
				},
			}
			if strategy == "auto" {
				// Return local_checks validation method on adopted auto responses so we verify
				// zero LLM validator tokens are charged for local_checks while llm_compare 422 is charged!
				respBody["validation"] = Record{
					"status":         "passed",
					"method":         "local_checks",
					"policy_version": ComparePolicy,
					"issues":         []string{},
				}
			}
			_ = json.NewEncoder(w).Encode(respBody)

		case "/api/validate":
			babelValidateCalls.Add(1)
			text := textValue(req["text"])
			// Fail validation on high_ambiguity in Arm C so we verify Arm C validation fallback!
			status := "passed"
			issues := []string{}
			if strings.Contains(text, "CLARIFICATION_REQUIRED") {
				status = "failed"
				issues = []string{"dropped_hedge"}
			}
			_ = json.NewEncoder(w).Encode(Record{
				"validation": Record{
					"status":         status,
					"method":         "llm_compare",
					"policy_version": ComparePolicy,
					"issues":         issues,
				},
				"usage": Record{
					"prompt_tokens":     210,
					"completion_tokens": 24,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockBabel.Close()

	secretVal := "sk-secret-do-not-leak-9999"
	t.Setenv("TEST_BENCH_CONSUMER_KEY", secretVal)

	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+secretVal {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
			return
		}
		msgs := array(req["messages"])
		var fullText strings.Builder
		for _, m := range msgs {
			fullText.WriteString(textValue(object(m)["content"]))
			fullText.WriteByte('\n')
		}
		promptStr := fullText.String()

		// Match which of the 4 picked cases this is.
		var matched *BenchmarkCase
		for i := range picked {
			if strings.Contains(promptStr, picked[i].Rubric.RequiredLiterals[0]) {
				matched = &picked[i]
				break
			}
		}
		if matched == nil {
			http.Error(w, `{"error":"case not matched"}`, http.StatusInternalServerError)
			return
		}

		// Prompt token usage proportional to actual prompt byte length so compressed arms report fewer tokens!
		promptToks := maxInt(50, len(promptStr)/4)
		var msgObj Record
		if matched.Rubric.ExpectedTool != nil && len(array(req["tools"])) > 0 {
			// Exercise native OpenAI tool_calls response parsing!
			argBytes, _ := json.Marshal(matched.Rubric.ExpectedTool.ArgValues)
			msgObj = Record{
				"role":    "assistant",
				"content": "",
				"tool_calls": []Record{
					{
						"id":   "call_live_1",
						"type": "function",
						"function": Record{
							"name":      matched.Rubric.ExpectedTool.Name,
							"arguments": string(argBytes),
						},
					},
				},
			}
		} else {
			msgObj = Record{
				"role":    "assistant",
				"content": matched.Rubric.ReferenceResponse,
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"id": "chatcmpl-test",
			"choices": []Record{
				{"index": 0, "message": msgObj, "finish_reason": "stop"},
			},
			"usage": Record{
				"prompt_tokens":     promptToks,
				"completion_tokens": 45,
			},
		})
	}))
	defer mockUpstream.Close()

	tmp := t.TempDir()
	outJSONL := filepath.Join(tmp, "live_abcd.jsonl")
	outMD := filepath.Join(tmp, "live_abcd.md")

	args := []string{
		"benchmark", "--live",
		"--endpoint", mockBabel.URL,
		"--profile", "compiler-main",
		"--consumer-endpoint", mockUpstream.URL,
		"--consumer-model", "gpt-test",
		"--consumer-key-env", "TEST_BENCH_CONSUMER_KEY",
		"--arms", "A,B,C,D",
		"--concurrency", "2",
		"--max-requests", "64",
		"--output", outJSONL,
		"--markdown-out", outMD,
	}
	for _, c := range picked {
		args = append(args, "--case-id", c.ID)
	}

	var stdout, stderr bytes.Buffer
	code := RunCLI(args, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live benchmark failed exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}

	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode live summary: %v\nraw=%s", err, stdout.String())
	}

	if summary.SemanticFidelityMode != SemanticModeLiveUpstreamModel || !summary.LiveSemanticEvaluated {
		t.Fatalf("expected live_upstream_model_evaluated, got %+v", summary)
	}
	if summary.CasesTotal != 4 {
		t.Fatalf("cases_total=%d, want 4", summary.CasesTotal)
	}
	if babelCompileCalls.Load() != 12 || babelValidateCalls.Load() != 4 || upstreamCalls.Load() != 16 {
		t.Fatalf("unexpected HTTP call counts: compile=%d validate=%d upstream=%d",
			babelCompileCalls.Load(), babelValidateCalls.Load(), upstreamCalls.Load())
	}

	for _, arm := range []string{"A", "B", "C", "D"} {
		m := summary.Arms[arm]
		if m.Errors != 0 {
			t.Fatalf("arm %s had %d errors", arm, m.Errors)
		}
		if m.TaskSuccessRate != 1.0 {
			t.Fatalf("arm %s task_success_rate=%.2f, want 1.0", arm, m.TaskSuccessRate)
		}
		if m.ToolSelectionAccuracy == nil || *m.ToolSelectionAccuracy != 1.0 {
			t.Fatalf("arm %s tool_selection_accuracy=%v, want 1.0", arm, m.ToolSelectionAccuracy)
		}
		if m.ParameterAccuracy == nil || *m.ParameterAccuracy != 1.0 {
			t.Fatalf("arm %s parameter_accuracy=%v, want 1.0", arm, m.ParameterAccuracy)
		}
	}

	// Verify Arm C validation fallback and Arm D strict_gate 422 fallback were both recorded cleanly with 0 errors!
	if summary.Arms["C"].FallbackCases < 1 || summary.Arms["C"].FallbackReasons["validation_failed_fallback"] != 1 {
		t.Fatalf("expected Arm C validation fallback on high_ambiguity, got %+v", summary.Arms["C"])
	}
	if summary.Arms["D"].FallbackCases < 1 || summary.Arms["D"].FallbackReasons["validation_failed_fallback"] != 1 {
		t.Fatalf("expected Arm D HTTP 422 strict_gate fallback on high_ambiguity, got %+v", summary.Arms["D"])
	}
	// Only the 1 HTTP 422 llm_compare case should charge validator output tokens (36), NOT the 3 local_checks cases!
	if summary.Arms["D"].ValidatorOutputTokens != 36 {
		t.Fatalf("expected Arm D validator_output_tokens=36 (only the 1 llm_compare case, 0 for 3 local_checks cases), got %d", summary.Arms["D"].ValidatorOutputTokens)
	}
	if summary.Arms["B"].TokenSavingsRate <= 0 {
		t.Fatalf("expected positive Arm B live token savings, got %.4f", summary.Arms["B"].TokenSavingsRate)
	}

	// Security check: consumer secret key must NEVER appear in stdout, JSONL, or Markdown!
	jsonlRaw, err := os.ReadFile(outJSONL)
	if err != nil {
		t.Fatal(err)
	}
	mdRaw, err := os.ReadFile(outMD)
	if err != nil {
		t.Fatal(err)
	}
	for name, blob := range map[string]string{"stdout": stdout.String(), "jsonl": string(jsonlRaw), "markdown": string(mdRaw)} {
		if strings.Contains(blob, secretVal) {
			t.Fatalf("SECURITY VIOLATION: consumer API key leaked in %s!", name)
		}
	}

	// Verify JSONL contains 1 manifest + 4 observations + 1 summary = 6 lines.
	lines := strings.Split(strings.TrimSpace(string(jsonlRaw)), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 JSONL lines (manifest + 4 obs + summary), got %d", len(lines))
	}
}

func TestBenchmarkLiveMaxRequestsBudget(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"compiled": "ok",
			"choices": []Record{
				{"index": 0, "message": Record{"role": "assistant", "content": "{}"}},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("TEST_BUDGET_KEY", "sk-budget-test")
	outPath := filepath.Join(t.TempDir(), "budget.jsonl")
	var stdout, stderr bytes.Buffer
	_ = RunCLI([]string{
		"benchmark", "--live",
		"--endpoint", srv.URL,
		"--profile", "p",
		"--consumer-endpoint", srv.URL,
		"--consumer-model", "m",
		"--consumer-key-env", "TEST_BUDGET_KEY",
		"--arms", "A,B",
		"--limit", "3",
		"--max-requests", "2",
		"--output", outPath,
	}, &stdout, &stderr)
	if calls.Load() > 2 {
		t.Fatalf("budget violated: made %d HTTP calls (max-requests=2)", calls.Load())
	}
}

func TestRealServiceBenchmarkLiveABCD(t *testing.T) {
	if strings.TrimSpace(os.Getenv("BABEL_TEST_BINARY")) == "" {
		t.Skip("set BABEL_TEST_BINARY to a built Babel binary for real-service benchmark integration")
	}
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	targetCase := cases[0] // coding_agent_multiturn

	// Local mock compiler + validator model backing the real Babel binary.
	// Produce a real Babel tree-structured dense candidate (├ / └, no copied headings)
	// that satisfies Babel's actual outline, literal, numeric, and modal contracts!
	cleanCandidate := "Coding agent (platform-core / payments-ledger / bugfix_pr_workflow):\n" +
		"├ pkg: MUST use `pnpm`; NEVER invoke `npm` or `yarn`\n" +
		"├ git: MUST NOT execute `git push --force` against `main`\n" +
		"├ scope: files <= 2, latency/lock budget <= 150ms; MUST run `pnpm test --run`\n" +
		"├ track: ENG-4100, ERR_LOCK_TIMEOUT, v2.4.1, CWE-89\n" +
		"└ output: strictly 1 raw JSON object (no fences): " + targetCase.Rubric.ReferenceResponse

	mockCompilerModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs := array(req["messages"])
		userInput := ""
		if len(msgs) >= 2 {
			userInput = textValue(object(msgs[1])["content"])
		}
		reply := cleanCandidate
		if payload, err := DecodeRecord([]byte(userInput)); err == nil && len(payload) == 2 && payload["original"] != nil && payload["candidate"] != nil {
			// Compare validation request sends exact {"original":..., "candidate":...} and expects {"pass":true,"missing":[]}.
			reply = `{"pass":true,"missing":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"id": "cmpl-real-svc",
			"choices": []Record{
				{"index": 0, "message": Record{"role": "assistant", "content": reply}},
			},
			"usage": Record{"prompt_tokens": 220, "completion_tokens": 110},
		})
	}))
	defer mockCompilerModel.Close()

	mockConsumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		raw, _ := json.Marshal(req["messages"])
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"id": "chat-real-svc",
			"choices": []Record{
				{"index": 0, "message": Record{"role": "assistant", "content": targetCase.Rubric.ReferenceResponse}},
			},
			"usage": Record{"prompt_tokens": maxInt(50, len(raw)/4), "completion_tokens": 40},
		})
	}))
	defer mockConsumer.Close()

	profiles := Record{
		"bench": Record{
			"name":           "bench",
			"api_key":        "local-test-key",
			"base_url":       mockCompilerModel.URL + "/v1/chat/completions",
			"model":          "mock-compiler",
			"token_encoding": "o200k_base",
		},
	}
	babelEndpoint := startBabelServerProcess(t, t.TempDir(), profiles, "bench")
	t.Setenv("REAL_SVC_BENCH_KEY", "consumer-test-key")

	outPath := filepath.Join(t.TempDir(), "real_svc_abcd.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"benchmark", "--live",
		"--endpoint", babelEndpoint,
		"--profile", "bench",
		"--consumer-endpoint", mockConsumer.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", "REAL_SVC_BENCH_KEY",
		"--arms", "A,B,C,D",
		"--case-id", targetCase.ID,
		"--max-requests", "20",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("real-service live benchmark failed exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary.CasesTotal != 1 {
		t.Fatalf("unexpected real-service cases_total: %+v", summary)
	}
	for _, arm := range []string{"A", "B", "C", "D"} {
		m := summary.Arms[arm]
		if m.Errors != 0 || m.TaskSuccessRate != 1.0 {
			t.Fatalf("real-service arm %s failed: errors=%d task_success=%.2f (%+v)", arm, m.Errors, m.TaskSuccessRate, m)
		}
		if arm != "A" && m.TokenSavingsRate <= 0 {
			t.Fatalf("real-service arm %s expected positive token savings, got %.4f", arm, m.TokenSavingsRate)
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// --- Round 2 Remediation Regression Tests (R2-P2-11, R2-P2-12, R2-P2-13, R2-P2-14, Section 13.4) ---

// TestBenchmarkGradeSeparatesPromptRetentionAndUnobservable verifies R2-P2-13:
// GradeBenchmarkResponseLive NEVER auto-awards LiteralsPreserved=LiteralsTotal or
// NumbersPreserved=NumbersTotal from output pass; PromptLiteralRetention & PromptNumericRetention
// are measured directly on the candidate prompt, and unobservable constraints are counted cleanly (N/A).
func TestBenchmarkGradeSeparatesPromptRetentionAndUnobservable(t *testing.T) {
	c := BenchmarkCase{
		SchemaVersion:  1,
		DatasetVersion: BenchmarkDatasetVersion,
		ID:             "test-unobs-001",
		Scenario:       "json_schema_constraints",
		SubScenario:    "classification_minimal_output",
		Language:       "en",
		Protocol:       "openai",
		Domains:        []string{"common"},
		Difficulty:     "standard",
		TokenTier:      "medium",
		ReviewStatus:   ReviewStatusPendingHuman,
		RubricSource:   BenchmarkRubricSourceDeterministicV1,
		SystemPrompt:   `Classify input under timeout=30s and retries=3. Return ONLY {"category":"A"}.`,
		Messages:       []BenchmarkMessage{{Role: "user", Content: "Classify item X."}},
		Rubric: BenchmarkRubric{
			Constraints: []BenchmarkConstraint{
				{ID: "c1", Kind: "numeric", Statement: "timeout=30s and retries=3", MustPreserveTokens: []string{"timeout=30s", "retries=3"}},
				{ID: "c2", Kind: "schema", Statement: "JSON object with category", MustPreserveTokens: []string{"category"}},
			},
			RequiredLiterals: []string{"timeout=30s", "retries=3", "category"},
			RequiredNumbers:  []string{"30s", "3"},
			ExpectedFormat: BenchmarkExpectedFormat{
				Kind:         "json_object",
				JSONOnly:     true,
				RequiredKeys: []string{"category"},
			},
			ExpectedAnswerCheck: BenchmarkAnswerChecks{
				JSONOnly:   true,
				JSONFields: map[string]any{"category": "A"},
			},
			ReferenceResponse: `{"category":"A"}`,
		},
	}

	// 1. Direct call without candidate prompt: output passes TaskSuccess, but prompt retention MUST NOT be auto-awarded!
	gNoPrompt := GradeBenchmarkResponseLive(c, `{"category":"A"}`, nil)
	if !gNoPrompt.TaskSuccess {
		t.Fatalf("expected task success, got failures=%v", gNoPrompt.FailureReasons)
	}
	if gNoPrompt.PromptRetentionMeasured || gNoPrompt.LiteralsPreserved != 0 || gNoPrompt.NumbersPreserved != 0 {
		t.Fatalf("must NEVER auto-award prompt literal/numeric retention from output pass: %+v", gNoPrompt)
	}
	if gNoPrompt.ConstraintsObservable != 1 || gNoPrompt.ConstraintsUnobservable != 1 || gNoPrompt.ConstraintsPassed != 1 {
		t.Fatalf("expected 1 observable passed + 1 unobservable constraint, got %+v", gNoPrompt)
	}
	if gNoPrompt.OutputConstraintCompliance == nil || *gNoPrompt.OutputConstraintCompliance != 1.0 {
		t.Fatalf("expected output compliance 1.0 over 1 observable constraint, got %v", gNoPrompt.OutputConstraintCompliance)
	}

	// 2. Candidate prompt DROPS timeout=30s, yet model still outputs {"category":"A"}:
	//    PromptLiteralRetention & PromptNumericRetention MUST reflect the drop!
	mutatedPrompt := EffectivePrompt{
		SystemPrompt: `Classify input under retries=3. Return ONLY {"category":"A"}.`,
		Messages:     cloneMessages(c.Messages),
	}
	gWithPrompt := GradeBenchmarkResponseLiveWithPrompt(c, mutatedPrompt, `{"category":"A"}`, nil)
	if !gWithPrompt.TaskSuccess {
		t.Fatalf("expected output task success, got %v", gWithPrompt.FailureReasons)
	}
	if !gWithPrompt.PromptRetentionMeasured || gWithPrompt.PromptLiteralsPreserved != 2 || gWithPrompt.PromptLiteralsTotal != 3 {
		t.Fatalf("expected 2/3 prompt literals preserved, got %+v", gWithPrompt)
	}
	if gWithPrompt.PromptNumbersPreserved != 1 || gWithPrompt.PromptNumbersTotal != 2 {
		t.Fatalf("expected 1/2 prompt numbers preserved, got %+v", gWithPrompt)
	}
	if gWithPrompt.LiteralsPreserved != 2 || gWithPrompt.NumbersPreserved != 1 {
		t.Fatalf("legacy literal/number counts must align with direct prompt measurement, got %+v", gWithPrompt)
	}

	// 3. Case where ALL constraints are unobservable in output -> OutputConstraintCompliance MUST be nil (N/A)!
	allUnobs := c
	allUnobs.Rubric.Constraints = []BenchmarkConstraint{
		{ID: "c1", Kind: "numeric", Statement: "timeout=30s and retries=3", MustPreserveTokens: []string{"timeout=30s", "retries=3"}},
	}
	gAllUnobs := GradeBenchmarkResponseLiveWithPrompt(allUnobs, EffectivePrompt{SystemPrompt: c.SystemPrompt, Messages: c.Messages}, `{"category":"A"}`, nil)
	if gAllUnobs.ConstraintsObservable != 0 || gAllUnobs.ConstraintsUnobservable != 1 || gAllUnobs.ConstraintsPassed != 0 {
		t.Fatalf("expected 0 observable, 1 unobservable, 0 passed, got %+v", gAllUnobs)
	}
	if gAllUnobs.OutputConstraintCompliance != nil {
		t.Fatalf("expected OutputConstraintCompliance=nil (N/A) when 0 constraints observable, got %v", *gAllUnobs.OutputConstraintCompliance)
	}
}

// TestBenchmarkPairedIntersectionIncompleteAndAnalytics verifies R2-P2-14 & Section 13.4:
// - Strict Case ID intersection when computing NetCostDeltaUSD, TokenSavingsRate, TaskSuccessDelta
// - Incomplete arm tagging & formal gate rejection on budget-skipped partial arms
// - Paired A vs D confusion matrix, per-scenario regression counts, and 95% Wilson/Newcombe CIs.
func TestBenchmarkPairedIntersectionIncompleteAndAnalytics(t *testing.T) {
	pricing := DefaultBenchmarkPricing() // consumer=$3/1M -> 1000 tokens = $0.003
	arms := []string{"A", "D"}

	// Construct 10 cases: Arm A completes all 10 (1000 tok each = $0.030 total).
	// Arm D completes only 7 (800 tok each = $0.0168 total; 3 skipped by budget).
	// On the 7 paired cases: Arm A cost = 7 * $0.003 = $0.0210; Arm D cost = 7 * $0.0024 = $0.0168 -> delta = -$0.0042.
	// A buggy unpaired comparison would have produced $0.0168 - $0.0300 = -$0.0132!
	var observations []BenchmarkCaseObservation
	globalAcc := map[string]*armAccumulator{"A": newArmAccumulator("A"), "D": newArmAccumulator("D")}
	scenarioAcc := map[string]map[string]*armAccumulator{
		"coding_agent_multiturn": {"A": newArmAccumulator("A"), "D": newArmAccumulator("D")},
		"system_prompts":         {"A": newArmAccumulator("A"), "D": newArmAccumulator("D")},
	}
	scenarioCounts := map[string]int{"coding_agent_multiturn": 6, "system_prompts": 4}

	for i := 0; i < 10; i++ {
		sc := "coding_agent_multiturn"
		if i >= 6 {
			sc = "system_prompts"
		}
		aPass := i != 5 // case 5 fails in A
		dPass := i != 1 // case 1 regresses in D (A pass, D fail); case 5 recovers in D (A fail, D pass)
		obsA := BenchmarkArmObservation{
			Arm: "A", ArmName: "raw_prompt",
			OriginalTokens: 1000, EffectiveTokens: 1000, SavedTokens: 0,
			Grade: CaseArmGrade{
				TaskSuccess: aPass, FormatAccurate: true,
				PromptRetentionMeasured: true, PromptLiteralsTotal: 2, PromptLiteralsPreserved: 2,
				PromptNumbersTotal: 1, PromptNumbersPreserved: 1,
				LiteralsTotal: 2, LiteralsPreserved: 2, NumbersTotal: 1, NumbersPreserved: 1,
			},
		}
		var obsD BenchmarkArmObservation
		if i < 7 {
			obsD = BenchmarkArmObservation{
				Arm: "D", ArmName: "full_auto",
				OriginalTokens: 1000, EffectiveTokens: 800, SavedTokens: 200,
				Adopted: true,
				Grade: CaseArmGrade{
					TaskSuccess: dPass, FormatAccurate: true,
					ConstraintsTotal: 2, ConstraintsObservable: 1, ConstraintsUnobservable: 1, ConstraintsPassed: 1,
					PromptRetentionMeasured: true, PromptLiteralsTotal: 2, PromptLiteralsPreserved: 2,
					PromptNumbersTotal: 1, PromptNumbersPreserved: 1,
					LiteralsTotal: 2, LiteralsPreserved: 2, NumbersTotal: 1, NumbersPreserved: 1,
				},
			}
		} else {
			obsD = BenchmarkArmObservation{Arm: "D", ArmName: "full_auto", SkippedByBudget: true}
		}
		row := BenchmarkCaseObservation{
			CaseID:   fmt.Sprintf("case-%03d", i+1),
			Scenario: sc,
			Arms:     map[string]BenchmarkArmObservation{"A": obsA, "D": obsD},
		}
		observations = append(observations, row)
		globalAcc["A"].add(obsA)
		globalAcc["D"].add(obsD)
		scenarioAcc[sc]["A"].add(obsA)
		scenarioAcc[sc]["D"].add(obsD)
	}

	summary := buildBenchmarkSummary(
		"benchmark_live_abcd", BenchmarkModeCompiler, SemanticModeLiveUpstreamModel, true,
		"test", BenchmarkReviewSummary{DatasetVersion: BenchmarkDatasetVersion}, "o200k_base",
		pricing, arms, 10, 17, 3, 1.0, observations, globalAcc, scenarioAcc, scenarioCounts,
	)

	mA := summary.Arms["A"]
	mD := summary.Arms["D"]
	if mA.CompletedCases != 10 || mA.Incomplete {
		t.Fatalf("Arm A should be complete (10/10), got %+v", mA)
	}
	if mD.CompletedCases != 7 || mD.PairedCases != 7 || mD.SkippedByBudget != 3 || !mD.Incomplete {
		t.Fatalf("Arm D must be flagged incomplete (7 completed, 7 paired, 3 skipped), got %+v", mD)
	}
	// Strict paired delta = 7*(0.0024 - 0.0030) = -0.0042 (NEVER -0.0132!).
	if mD.NetCostDeltaUSD != -0.0042 {
		t.Fatalf("Arm D paired NetCostDeltaUSD=%.6f, want -0.004200 (strict 7-case intersection)", mD.NetCostDeltaUSD)
	}
	if mD.TokenSavingsRate != 0.2 {
		t.Fatalf("Arm D paired TokenSavingsRate=%.4f, want 0.2000", mD.TokenSavingsRate)
	}

	// Paired A vs D confusion matrix over the 7 paired cases (indices 0..6):
	// i=0,2,3,4,6 -> both_pass (5); i=1 -> a_pass_d_fail (1); i=5 -> a_fail_d_pass (1); both_fail (0).
	if summary.PairedAD == nil {
		t.Fatalf("missing PairedAD comparison")
	}
	p := summary.PairedAD
	if p.PairedCases != 7 || p.TotalCases != 10 || p.Complete ||
		p.BothPass != 5 || p.APassDFail != 1 || p.AFailDPass != 1 || p.BothFail != 0 || p.RegressionCount != 1 {
		t.Fatalf("unexpected PairedAD confusion matrix: %+v", p)
	}
	if p.SuccessDeltaCI95 == nil || p.RegressionRateCI95 == nil || p.BaselineWilsonCI95 == nil || p.CandidateWilsonCI95 == nil {
		t.Fatalf("missing 95%% confidence intervals on PairedAD: %+v", p)
	}
	if p.SuccessDeltaCI95.Lower >= p.TaskSuccessDelta || p.SuccessDeltaCI95.Upper <= p.TaskSuccessDelta {
		t.Fatalf("paired CI %+v must bracket TaskSuccessDelta=%.4f", p.SuccessDeltaCI95, p.TaskSuccessDelta)
	}
	if len(p.ByScenario) != 2 || p.ByScenario[0].Scenario != "coding_agent_multiturn" || p.ByScenario[0].RegressionCount != 1 {
		t.Fatalf("unexpected per-scenario paired regressions: %+v", p.ByScenario)
	}

	// Enforced regression gates MUST FAIL because Arm D is incomplete (< 100% paired coverage).
	gates := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
	if gates.AllPass {
		t.Fatalf("enforced gates MUST reject incomplete Arm D run: %+v", gates)
	}
	sawPairedGateFail := false
	for _, ch := range gates.Checks {
		if ch.Name == "paired_coverage_complete" && ch.Arm == "D" && !ch.Passed {
			sawPairedGateFail = true
		}
	}
	if !sawPairedGateFail {
		t.Fatalf("expected paired_coverage_complete gate failure for Arm D, got %+v", gates.Checks)
	}
}

// TestBenchmarkGolden200ManifestAndCLI verifies Section 13.4 Golden 200 stratification & CLI flags.
func TestBenchmarkGolden200ManifestAndCLI(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	m, err := LoadGolden200Manifest()
	if err != nil {
		t.Fatalf("LoadGolden200Manifest failed: %v", err)
	}
	if err := VerifyGolden200Manifest(m, cases); err != nil {
		t.Fatalf("VerifyGolden200Manifest failed: %v", err)
	}
	golden, _, err := FilterGolden200Cases(cases)
	if err != nil || len(golden) != 200 {
		t.Fatalf("FilterGolden200Cases len=%d err=%v", len(golden), err)
	}

	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"benchmark", "--golden-only", "--enforce-gates"}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("benchmark --golden-only --enforce-gates exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode golden summary: %v", err)
	}
	if !summary.GoldenOnly || summary.CasesTotal != 200 || summary.PairedAD == nil || summary.PairedAD.PairedCases != 200 || !summary.PairedAD.Complete {
		t.Fatalf("unexpected golden summary: golden=%v total=%d paired=%+v", summary.GoldenOnly, summary.CasesTotal, summary.PairedAD)
	}
	if summary.RegressionGates == nil || !summary.RegressionGates.AllPass {
		t.Fatalf("golden regression gates failed: %+v", summary.RegressionGates)
	}
}

// TestBenchmarkUsesSharedProductionCompressionKernel verifies R2-P2-11:
// benchmark local compression & tool distillation invoke the exact shared internal/compression kernel.
func TestBenchmarkUsesSharedProductionCompressionKernel(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	sample := cases[0].SystemPrompt
	if got, want := LocalCompressText(sample), compression.LocalCompressText(sample, nil); got != want {
		t.Fatalf("LocalCompressText diverged from shared internal/compression.LocalCompressText")
	}
	toolLog := genPassingTestLog("go", "ledger", 20, "TestCriticalLockGuard", "ledger/lock.go", 92, "fencing token stale")
	wantDistilled, _, _, _, _ := compression.DistillToolOutput(toolLog, nil, nil)
	if got := LocalDistillToolOutput(toolLog); got != wantDistilled {
		t.Fatalf("LocalDistillToolOutput diverged from shared internal/compression.DistillToolOutput")
	}
}

// TestBenchmarkProxyE2EOfflineEnvelopeAndCLI verifies --mode proxy-e2e offline wire-envelope
// validation across /v1/chat/completions, /v1/messages, and /v1/responses with 0 network calls.
func TestBenchmarkProxyE2EOfflineEnvelopeAndCLI(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"benchmark", "--mode", "proxy-e2e", "--golden-only", "--enforce-gates"}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("benchmark --mode proxy-e2e exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode proxy-e2e offline summary: %v", err)
	}
	if summary.BenchmarkMode != BenchmarkModeProxyE2E || summary.Operation != "benchmark_proxy_e2e_offline" || summary.NetworkRequests != 0 {
		t.Fatalf("unexpected proxy-e2e offline summary: mode=%q op=%q net=%d", summary.BenchmarkMode, summary.Operation, summary.NetworkRequests)
	}
	if summary.ProxyE2E == nil || summary.ProxyE2E.CachePrefixGuardChecked != 200 || summary.ProxyE2E.ToolHistoryCases == 0 {
		t.Fatalf("unexpected ProxyE2E metadata: %+v", summary.ProxyE2E)
	}
	for _, proto := range []string{"openai", "anthropic", "responses"} {
		if summary.ProxyE2E.ProtocolsRouted[proto] == 0 {
			t.Fatalf("expected non-zero %s envelopes in Golden 200 proxy-e2e check, got %+v", proto, summary.ProxyE2E.ProtocolsRouted)
		}
	}
}

func resolveOrBuildBabelBinaryForTest(t *testing.T) string {
	t.Helper()
	if existing := strings.TrimSpace(os.Getenv("BABEL_TEST_BINARY")); existing != "" {
		abs, err := filepath.Abs(existing)
		if err != nil {
			t.Fatal(err)
		}
		return abs
	}
	binName := "babel"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	outBin := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", outBin, "../../babel-go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build real babel binary for proxy-e2e test failed: %v\n%s", err, out)
	}
	return outBin
}

// TestRealServiceBenchmarkProxyE2E runs an automated real-binary end-to-end test of
// `babel-eval benchmark --live --mode proxy-e2e` routing directly through real Babel
// transparent proxy endpoints (/v1/chat/completions, /v1/messages, /v1/responses),
// exercising real proxy block extraction, tool history protection, cache prefix guard,
// and SSE streaming metering (R2-P2-12).
func TestRealServiceBenchmarkProxyE2E(t *testing.T) {
	babelBin := resolveOrBuildBabelBinaryForTest(t)
	t.Setenv("BABEL_TEST_BINARY", babelBin)

	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	// Pick 3 real benchmark cases covering openai, anthropic, and responses protocols
	// (including multi-turn tool history in coding_agent_multiturn / tool_calls_and_outputs).
	var picked []BenchmarkCase
	wantProtos := map[string]bool{"openai": true, "anthropic": true, "responses": true}
	for _, c := range cases {
		if !wantProtos[c.Protocol] {
			continue
		}
		hasTool := false
		for _, m := range c.Messages {
			if m.Role == "tool" {
				hasTool = true
				break
			}
		}
		if !hasTool {
			continue
		}
		picked = append(picked, c)
		delete(wantProtos, c.Protocol)
		if len(wantProtos) == 0 {
			break
		}
	}
	if len(picked) != 3 {
		t.Fatalf("expected 3 multi-protocol tool-history cases, got %d", len(picked))
	}

	secretVal := "sk-proxy-e2e-secret-do-not-leak"
	t.Setenv("TEST_PROXY_E2E_KEY", secretVal)

	// Multi-protocol mock consumer upstream that handles JSON and SSE across
	// /v1/chat/completions, /v1/messages, and /v1/responses, validates caller auth,
	// measures forwarded payload bytes as prompt tokens, and records cache-prefix hashes.
	var mu sync.Mutex
	pathsHit := make(map[string]int)
	observedPrefixHashes := make(map[string]string)

	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, readErr := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		if readErr != nil {
			http.Error(w, `{"error":"read"}`, http.StatusBadRequest)
			return
		}
		reqBody, decErr := DecodeRecord(bodyBytes)
		if decErr != nil {
			http.Error(w, `{"error":"json"}`, http.StatusBadRequest)
			return
		}

		proto := "openai"
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			proto = "anthropic"
			if r.Header.Get("x-api-key") != secretVal {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
		case strings.HasSuffix(r.URL.Path, "/responses"):
			proto = "responses"
			if r.Header.Get("Authorization") != "Bearer "+secretVal {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
		default:
			if r.Header.Get("Authorization") != "Bearer "+secretVal {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
		}

		mu.Lock()
		pathsHit[r.URL.Path]++
		if pHash, _, hasPrefix := computeProtectedPrefixHash(proto, reqBody); hasPrefix {
			observedPrefixHashes[proto] = pHash
		}
		mu.Unlock()

		// Match case via required literal in forwarded request body.
		bodyStr := string(bodyBytes)
		var matched *BenchmarkCase
		for i := range picked {
			if strings.Contains(bodyStr, picked[i].Rubric.RequiredLiterals[0]) {
				matched = &picked[i]
				break
			}
		}
		if matched == nil {
			matched = &picked[0]
		}
		refText := matched.Rubric.ReferenceResponse
		promptTok := maxInt(50, len(bodyBytes)/4)
		wantStream, _ := reqBody["stream"].(bool)

		if wantStream {
			w.Header().Set("Content-Type", "text/event-stream")
			switch proto {
			case "anthropic":
				fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", mustMarshalJSON(Record{
					"type": "message_start",
					"message": Record{
						"id":    "msg_stream_1",
						"usage": Record{"input_tokens": promptTok, "output_tokens": 1},
					},
				}))
				fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", mustMarshalJSON(Record{
					"type":  "content_block_delta",
					"index": 0,
					"delta": Record{"type": "text_delta", "text": refText},
				}))
				fmt.Fprintf(w, "event: message_delta\ndata: %s\n\n", mustMarshalJSON(Record{
					"type":  "message_delta",
					"usage": Record{"output_tokens": 30},
				}))
				fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			case "responses":
				fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", mustMarshalJSON(Record{
					"type":  "response.output_text.delta",
					"delta": refText,
				}))
				fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", mustMarshalJSON(Record{
					"type": "response.completed",
					"response": Record{
						"id": "resp_stream_1",
						"output": []Record{{
							"type":    "message",
							"role":    "assistant",
							"content": []Record{{"type": "output_text", "text": refText}},
						}},
						"usage": Record{"input_tokens": promptTok, "output_tokens": 30},
					},
				}))
			default:
				fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{
					"id": "chatcmpl_stream_1",
					"choices": []Record{{
						"index": 0,
						"delta": Record{"role": "assistant", "content": refText},
					}},
				}))
				fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{
					"id":      "chatcmpl_stream_1",
					"choices": []Record{},
					"usage":   Record{"prompt_tokens": promptTok, "completion_tokens": 30},
				}))
				fmt.Fprintf(w, "data: [DONE]\n\n")
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch proto {
		case "anthropic":
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "msg_e2e_1",
				"type":    "message",
				"role":    "assistant",
				"content": []Record{{"type": "text", "text": refText}},
				"usage":   Record{"input_tokens": promptTok, "output_tokens": 30},
			})
		case "responses":
			_ = json.NewEncoder(w).Encode(Record{
				"id": "resp_e2e_1",
				"output": []Record{{
					"type":    "message",
					"role":    "assistant",
					"content": []Record{{"type": "output_text", "text": refText}},
				}},
				"usage": Record{"input_tokens": promptTok, "output_tokens": 30},
			})
		default:
			_ = json.NewEncoder(w).Encode(Record{
				"id": "chatcmpl_e2e_1",
				"choices": []Record{{
					"index": 0, "finish_reason": "stop",
					"message": Record{"role": "assistant", "content": refText},
				}},
				"usage": Record{"prompt_tokens": promptTok, "completion_tokens": 30},
			})
		}
	}))
	defer mockUpstream.Close()

	// Start real Babel binary with a local_only profile so Arm B/D exercise real production
	// proxy block extraction, tool-result distillation, and schema compaction with zero external LLM calls.
	profiles := Record{
		"proxy_local": Record{
			"name":               "proxy_local",
			"strategy_preset":    "local_only",
			"token_encoding":     "o200k_base",
			"upstream_openai":    mockUpstream.URL,
			"upstream_anthropic": mockUpstream.URL,
		},
	}
	babelEndpoint := startBabelServerProcess(t, t.TempDir(), profiles, "proxy_local")

	outJSONL := filepath.Join(t.TempDir(), "proxy_e2e_stream.jsonl")
	args := []string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--stream",
		"--endpoint", babelEndpoint,
		"--profile", "proxy_local",
		"--consumer-endpoint", mockUpstream.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", "TEST_PROXY_E2E_KEY",
		"--arms", "A,B,D",
		"--max-requests", "20",
		"--output", outJSONL,
	}
	for _, c := range picked {
		args = append(args, "--case-id", c.ID)
	}

	var stdout, stderr bytes.Buffer
	if code := RunCLI(args, &stdout, &stderr); code != 0 {
		t.Fatalf("real-binary proxy-e2e benchmark failed exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}

	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode proxy-e2e summary: %v\n%s", err, stdout.String())
	}
	if summary.BenchmarkMode != BenchmarkModeProxyE2E || summary.Operation != "benchmark_live_proxy_e2e" || !summary.LiveSemanticEvaluated {
		t.Fatalf("unexpected proxy-e2e summary header: %+v", summary)
	}
	if summary.ProxyE2E == nil || !summary.ProxyE2E.StreamRequested || summary.ProxyE2E.StreamResponses != 9 {
		t.Fatalf("expected 9 SSE stream responses (3 cases x 3 arms), got %+v", summary.ProxyE2E)
	}
	if summary.PairedAD == nil || summary.PairedAD.PairedCases != 3 || !summary.PairedAD.Complete || summary.PairedAD.RegressionCount != 0 {
		t.Fatalf("unexpected PairedAD on real proxy-e2e: %+v", summary.PairedAD)
	}

	// Confirm all 3 real Babel proxy protocol endpoints were routed end-to-end!
	mu.Lock()
	for _, wantPath := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
		if pathsHit[wantPath] < 3 {
			t.Fatalf("expected >= 3 requests routed to %s, got %v", wantPath, pathsHit)
		}
	}
	mu.Unlock()

	for _, arm := range []string{"A", "B", "D"} {
		m := summary.Arms[arm]
		if m.Errors != 0 || m.Incomplete || m.CompletedCases != 3 || m.PairedCases != 3 || m.TaskSuccessRate != 1.0 {
			t.Fatalf("real proxy-e2e arm %s unexpected metrics: %+v", arm, m)
		}
		if arm != "A" && m.TokenSavingsRate <= 0 {
			t.Fatalf("expected positive real proxy token savings on arm %s, got %.4f", arm, m.TokenSavingsRate)
		}
	}

	// Verify real Babel /healthz recorded requests and adopted savings!
	if summary.ProxyE2E.HealthzDelta == nil {
		t.Fatalf("missing proxy /healthz delta")
	}
	if reqDelta, ok := reportNumber(summary.ProxyE2E.HealthzDelta["requests_total"]); !ok || reqDelta < 9 {
		t.Fatalf("expected /healthz requests_total delta >= 9, got %v", summary.ProxyE2E.HealthzDelta["requests_total"])
	}
	if savedDelta, ok := reportNumber(summary.ProxyE2E.HealthzDelta["adopted_saved_tokens_total"]); !ok || savedDelta <= 0 {
		t.Fatalf("expected /healthz adopted_saved_tokens_total delta > 0, got %v", summary.ProxyE2E.HealthzDelta["adopted_saved_tokens_total"])
	}

	// Verify real cache-prefix guard directly against the same running Babel binary!
	client, closeIdle := newDirectHTTPClient(10 * time.Second)
	defer closeIdle()
	beforeGuard, okBefore := fetchReplayProxyHealth(client, babelEndpoint)
	if !okBefore {
		t.Fatalf("failed to read /healthz before cache-prefix check")
	}
	guardedPrompt := EffectivePrompt{
		SystemPrompt: picked[0].SystemPrompt,
		Messages:     cloneMessages(picked[0].Messages),
		Tools:        cloneTools(picked[0].Tools),
	}
	guardedPayload := buildProxyE2EPayload("anthropic", "mock-consumer", guardedPrompt, false, true)
	origGuardHash, _, hasGuardPrefix := computeProtectedPrefixHash("anthropic", guardedPayload)
	if !hasGuardPrefix {
		t.Fatalf("expected guarded anthropic payload to have protected prefix")
	}
	guardBytes, _ := json.Marshal(guardedPayload)
	guardReq, _ := http.NewRequest(http.MethodPost, babelEndpoint+"/v1/messages", bytes.NewReader(guardBytes))
	guardReq.Header.Set("Content-Type", "application/json")
	guardReq.Header.Set("x-api-key", secretVal)
	guardReq.Header.Set("anthropic-version", "2023-06-01")
	guardReq.Header.Set("X-Upstream-BaseURL", mockUpstream.URL)
	guardReq.Header.Set("X-Babel-Profile", "proxy_local")
	guardReq.Header.Set("X-Babel-Skip-Cache-Control", "true")
	guardResp, err := client.Do(guardReq)
	if err != nil {
		t.Fatalf("cache-prefix guard proxy call failed: %v", err)
	}
	_ = guardResp.Body.Close()
	if guardResp.StatusCode != http.StatusOK {
		t.Fatalf("cache-prefix guard HTTP %d", guardResp.StatusCode)
	}
	mu.Lock()
	forwardedHash := observedPrefixHashes["anthropic"]
	mu.Unlock()
	if forwardedHash != origGuardHash {
		t.Fatalf("real Babel proxy violated cache prefix guard! orig=%s forwarded=%s", origGuardHash, forwardedHash)
	}
	afterGuard, okAfter := fetchReplayProxyHealth(client, babelEndpoint)
	if !okAfter || afterGuard.CachePrefixProtected <= beforeGuard.CachePrefixProtected {
		t.Fatalf("expected cache_prefix_protected_total to increment (%d -> %d)", beforeGuard.CachePrefixProtected, afterGuard.CachePrefixProtected)
	}

	// Verify consumer secret never leaked to stdout or JSONL.
	jsonlRaw, err := os.ReadFile(outJSONL)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), secretVal) || strings.Contains(string(jsonlRaw), secretVal) {
		t.Fatalf("SECURITY VIOLATION: consumer secret leaked in proxy-e2e output")
	}
}

func mustMarshalJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// --- Long-Term Performance & Cost Regression Benchmarks (go test -bench) ---

func BenchmarkValidateAll1000Cases(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			b.Fatal(err)
		}
		if len(cases) != 1000 {
			b.Fatalf("got %d cases", len(cases))
		}
	}
}

func BenchmarkLocalCompressDeterministic(b *testing.B) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		b.Fatal(err)
	}
	slice := cases[:40]
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, c := range slice {
			_ = LocalCompressText(c.SystemPrompt)
		}
	}
}

func BenchmarkOfflineFourArmSlice(b *testing.B) {
	cases, sha, err := LoadBenchmarkCases("")
	if err != nil {
		b.Fatal(err)
	}
	// Representative 40-case balanced slice (5 from each of the 8 scenarios).
	var slice []BenchmarkCase
	perScenario := make(map[string]int)
	for _, c := range cases {
		if perScenario[c.Scenario] < 5 {
			perScenario[c.Scenario]++
			slice = append(slice, c)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		summary, err := RunBenchmarkOffline(slice, sha, []string{"A", "B", "C", "D"}, "o200k_base", DefaultBenchmarkPricing(), nil)
		if err != nil {
			b.Fatal(err)
		}
		if summary.Arms["B"].TokenSavingsRate <= 0 || summary.Arms["D"].NetCostDeltaUSD >= 0 {
			b.Fatalf("cost/compression regression in benchmark slice")
		}
	}
}

func BenchmarkTokenCountingO200k(b *testing.B) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		b.Fatal(err)
	}
	tc, err := NewBenchmarkTokenCounter("o200k_base")
	if err != nil {
		b.Fatal(err)
	}
	sample := cases[0].FullPromptText()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if n := tc.Count(sample); n <= 0 {
			b.Fatal("expected positive token count")
		}
	}
}
