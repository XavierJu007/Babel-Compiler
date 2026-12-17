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
	// R4-P2-09: Offline deterministic runs MUST report operating_cost_observed=false and operating_cost_basis=offline_simulated.
	if summary.OperatingCostObserved || summary.OperatingCostBasis != OperatingCostBasisOfflineSimulated {
		t.Fatalf("offline proxy-e2e must set operating_cost_observed=false basis=offline_simulated, got observed=%t basis=%q", summary.OperatingCostObserved, summary.OperatingCostBasis)
	}
	if summary.ProxyE2E == nil || summary.ProxyE2E.CachePrefixGuardChecked != 200 || summary.ProxyE2E.ToolHistoryCases == 0 ||
		summary.ProxyE2E.OperatingCostObserved || summary.ProxyE2E.OperatingCostBasis != OperatingCostBasisOfflineSimulated {
		t.Fatalf("unexpected ProxyE2E metadata: %+v", summary.ProxyE2E)
	}
	if summary.PairedAD == nil || summary.PairedAD.OperatingCostObserved || summary.PairedAD.OperatingCostBasis != OperatingCostBasisOfflineSimulated {
		t.Fatalf("offline PairedAD must set operating_cost_observed=false basis=offline_simulated, got %+v", summary.PairedAD)
	}
	if summary.RegressionGates == nil || !summary.RegressionGates.AllPass {
		t.Fatalf("offline deterministic gates must still pass: %+v", summary.RegressionGates)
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

	// Mock compiler + compare-validator LLM backing Arm C (sync llm_compile_verify)
	// and Arm D (balanced/full_auto), while Arm B uses a dedicated strategy_preset=local_only
	// profile with zero compiler credentials.
	tcMock, err := NewBenchmarkTokenCounter("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	var compilerLLMCalls, validatorLLMCalls atomic.Int64
	mockCompilerModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs := array(req["messages"])
		userInput := ""
		if len(msgs) >= 2 {
			userInput = textValue(object(msgs[1])["content"])
		}
		reply := ""
		promptTok := 220
		compTok := 90
		if payload, decErr := DecodeRecord([]byte(userInput)); decErr == nil && len(payload) == 2 && payload["original"] != nil && payload["candidate"] != nil {
			validatorLLMCalls.Add(1)
			reply = `{"pass":true,"missing":[]}`
			promptTok = 180
			compTok = 24
		} else {
			compilerLLMCalls.Add(1)
			srcText := userInput
			if payload, decErr := DecodeRecord([]byte(userInput)); decErr == nil && payload["original"] != nil {
				if origStr := textValue(payload["original"]); origStr != "" {
					srcText = origStr
				}
			}
			// Build a compact tree-structured candidate preserving all code/literal/numeric invariants
			// while replacing original markdown section headings with short non-matching tree labels
			// (retaining any parenthesized or backticked identifiers on heading lines) so Babel's
			// outline & literal guards pass across all picked cases.
			dense := simulatedOfflineDenseCompileText(srcText, tcMock.Count(srcText), tcMock)
			rawLines := strings.Split(dense, "\n")
			var contentLines []string
			inFence := false
			secNum := 0
			for _, l := range rawLines {
				trim := strings.TrimSpace(l)
				if strings.HasPrefix(trim, "```") {
					inFence = !inFence
					contentLines = append(contentLines, l)
					continue
				}
				if inFence {
					contentLines = append(contentLines, l)
					continue
				}
				if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") && !strings.Contains(trim, "{") && !strings.Contains(trim, "\"") {
					inner := strings.TrimSuffix(strings.TrimPrefix(trim, "["), "]")
					if idx := strings.Index(inner, "("); idx >= 0 {
						secNum++
						contentLines = append(contentLines, fmt.Sprintf("s%d %s", secNum, strings.TrimSpace(inner[idx:])))
					}
					continue
				}
				contentLines = append(contentLines, l)
			}
			if len(contentLines) >= 2 {
				var tree []string
				tree = append(tree, "Spec:")
				inFence = false
				for i, l := range contentLines {
					trim := strings.TrimSpace(l)
					if strings.HasPrefix(trim, "```") {
						inFence = !inFence
						tree = append(tree, l)
						continue
					}
					if inFence || strings.HasPrefix(trim, "├") || strings.HasPrefix(trim, "└") {
						tree = append(tree, l)
						continue
					}
					if i == len(contentLines)-1 {
						tree = append(tree, "└ "+trim)
					} else {
						tree = append(tree, "├ "+trim)
					}
				}
				reply = strings.Join(tree, "\n")
			} else {
				reply = dense
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"id": "cmpl-proxy-e2e",
			"choices": []Record{
				{"index": 0, "message": Record{"role": "assistant", "content": reply}},
			},
			"usage": Record{"prompt_tokens": promptTok, "completion_tokens": compTok},
		})
	}))
	defer mockCompilerModel.Close()

	// Start real Babel binary with two distinct profiles:
	// - proxy_local: strategy_preset=local_only (Arm B, zero LLM compiler calls)
	// - proxy_balanced: strategy_preset=balanced + mock compiler/validator (Arm C sync compile+verify, Arm D balanced full-auto)
	profiles := Record{
		"proxy_local": Record{
			"name":               "proxy_local",
			"strategy_preset":    "local_only",
			"token_encoding":     "o200k_base",
			"upstream_openai":    mockUpstream.URL,
			"upstream_anthropic": mockUpstream.URL,
		},
		"proxy_balanced": Record{
			"name":                       "proxy_balanced",
			"strategy_preset":            "balanced",
			"api_key":                    "local-compiler-test-key",
			"base_url":                   mockCompilerModel.URL + "/v1/chat/completions",
			"model":                      "mock-compiler",
			"validation_mode":            "compare",
			"token_encoding":             "o200k_base",
			"upstream_openai":            mockUpstream.URL,
			"upstream_anthropic":         mockUpstream.URL,
			"compiler_input_usd_per_1m":  0.15,
			"compiler_output_usd_per_1m": 0.60,
			"consumer_input_usd_per_1m":  3.00,
		},
	}
	babelEndpoint := startBabelServerProcess(t, t.TempDir(), profiles, "proxy_balanced")

	outJSONL := filepath.Join(t.TempDir(), "proxy_e2e_stream.jsonl")
	args := []string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--stream",
		"--allow-runtime-policy-mutation",
		"--endpoint", babelEndpoint,
		"--local-profile", "proxy_local",
		"--profile", "proxy_balanced",
		"--consumer-endpoint", mockUpstream.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", "TEST_PROXY_E2E_KEY",
		"--arms", "A,B,C,D",
		"--max-requests", "30",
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
	if summary.ProxyE2E == nil || !summary.ProxyE2E.StreamRequested || summary.ProxyE2E.StreamResponses != 12 {
		t.Fatalf("expected 12 SSE stream responses (3 cases x 4 arms), got %+v", summary.ProxyE2E)
	}
	if summary.ProxyE2E.ExperimentalCondition != ExperimentalConditionWarmSharedCache || summary.ProxyE2E.CacheIsolatedBetweenArms {
		t.Fatalf("expected warm_shared_cache disclosure without --isolate-arm-cache, got %+v", summary.ProxyE2E)
	}
	if summary.WorkloadHTTPRequests != 12 || summary.ManagementHTTPRequests <= 0 || summary.TotalHTTPRequests != summary.WorkloadHTTPRequests+summary.ManagementHTTPRequests {
		t.Fatalf("expected separated workload (12) + management (>0) HTTP accounting, got workload=%d mgmt=%d total=%d",
			summary.WorkloadHTTPRequests, summary.ManagementHTTPRequests, summary.TotalHTTPRequests)
	}
	if !summary.ProxyE2E.OperatingCostObserved || summary.ProxyE2E.GrossUpstreamSavingsOnly || summary.OperatingCostBasis == "" {
		t.Fatalf("expected observable Babel operating cost on real proxy-e2e, got %+v (basis=%q)", summary.ProxyE2E, summary.OperatingCostBasis)
	}
	if summary.PairedAD == nil || summary.PairedAD.PairedCases != 3 || !summary.PairedAD.Complete || summary.PairedAD.RegressionCount != 0 {
		t.Fatalf("unexpected PairedAD on real proxy-e2e: %+v", summary.PairedAD)
	}

	// Confirm all 3 real Babel proxy protocol endpoints were routed across all 4 arms!
	mu.Lock()
	for _, wantPath := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
		if pathsHit[wantPath] < 4 {
			t.Fatalf("expected >= 4 requests routed to %s, got %v", wantPath, pathsHit)
		}
	}
	mu.Unlock()

	for _, arm := range []string{"A", "B", "C", "D"} {
		m := summary.Arms[arm]
		if m.Errors != 0 || m.InfrastructureErrorCases != 0 || m.Incomplete || m.CompletedOKCases != 3 || m.CompletedCases != 3 || m.PairedCases != 3 || m.TaskSuccessRate != 1.0 {
			t.Fatalf("real proxy-e2e arm %s unexpected metrics: %+v", arm, m)
		}
		if !m.ContractSatisfied || !m.Comparable || m.ComparabilityStatus != "comparable" {
			t.Fatalf("real proxy-e2e arm %s contract not satisfied: status=%q reason=%q dist=%v", arm, m.ComparabilityStatus, m.NonComparableReason, m.ObservedStrategyDistribution)
		}
		if !m.OperatingCostObserved || m.GrossUpstreamSavingsOnly {
			t.Fatalf("real proxy-e2e arm %s expected operating_cost_observed=true: %+v", arm, m)
		}
		if len(m.ObservedStrategyDistribution) == 0 {
			t.Fatalf("real proxy-e2e arm %s missing observed_strategy_distribution", arm)
		}
		if arm != "A" && m.TokenSavingsRate <= 0 {
			t.Fatalf("expected positive real proxy token savings on arm %s, got %.4f (metrics=%+v contract=%+v compCalls=%d valCalls=%d)",
				arm, m.TokenSavingsRate, m, summary.ProxyE2E.ArmContracts[arm], compilerLLMCalls.Load(), validatorLLMCalls.Load())
		}
	}

	// Verify distinct B (local_only, 0 LLM calls) vs C (sync llm_compile_verify, >0 compiler & validator calls)
	// vs D (balanced/full_auto) contracts (A-P2-08 & A-P2-09).
	mB := summary.Arms["B"]
	if mB.CompilerInputTokens != 0 || mB.CompilerOutputTokens != 0 || mB.ValidatorInputTokens != 0 || mB.ValidatorOutputTokens != 0 || mB.CompilerCostUSD != 0 || mB.ValidatorCostUSD != 0 {
		t.Fatalf("Arm B local_only must incur zero LLM compiler/validator cost, got %+v", mB)
	}
	if mB.ObservedStrategyDistribution["llm_compile"] != 0 || mB.ObservedStrategyDistribution["cache_hit"] != 0 {
		t.Fatalf("Arm B local_only must never observe llm_compile or cache_hit, got %v", mB.ObservedStrategyDistribution)
	}
	if summary.ProxyE2E.ArmContracts["B"].ProfileRequested != "proxy_local" || summary.ProxyE2E.ArmContracts["B"].ProfileStrategyPreset != "local_only" {
		t.Fatalf("unexpected Arm B contract metadata: %+v", summary.ProxyE2E.ArmContracts["B"])
	}

	mC := summary.Arms["C"]
	if mC.CompilerInputTokens <= 0 || mC.CompilerOutputTokens <= 0 || mC.CompilerCostUSD <= 0 ||
		mC.ValidatorInputTokens <= 0 || mC.ValidatorOutputTokens <= 0 || mC.ValidatorCostUSD <= 0 {
		t.Fatalf("Arm C llm_compile_verify must attribute real Babel compiler + validator expenditure, got %+v", mC)
	}
	if mC.ObservedStrategyDistribution["llm_compile"] == 0 {
		t.Fatalf("Arm C llm_compile_verify expected observed llm_compile strategy, got %v", mC.ObservedStrategyDistribution)
	}
	if compilerLLMCalls.Load() == 0 || validatorLLMCalls.Load() == 0 {
		t.Fatalf("expected real compiler (%d) and validator (%d) LLM calls during Arm C", compilerLLMCalls.Load(), validatorLLMCalls.Load())
	}
	if summary.ProxyE2E.ArmContracts["C"].ProfileRequested != "proxy_balanced" {
		t.Fatalf("unexpected Arm C contract metadata: %+v", summary.ProxyE2E.ArmContracts["C"])
	}

	mD := summary.Arms["D"]
	if mD.ObservedStrategyDistribution["cache_hit"] == 0 && mD.ObservedStrategyDistribution["llm_compile"] == 0 {
		t.Fatalf("Arm D balanced/full_auto expected cache_hit or llm_compile participation distinct from local_only, got D=%v (cacheHits=%d adopted=%d savings=%.4f) C=%v B=%v",
			mD.ObservedStrategyDistribution, mD.CacheHits, mD.AdoptedCases, mD.TokenSavingsRate, mC.ObservedStrategyDistribution, mB.ObservedStrategyDistribution)
	}
	if summary.ProxyE2E.ArmContracts["D"].ProfileRequested != "proxy_balanced" || summary.ProxyE2E.ArmContracts["D"].ProfileStrategyPreset != "balanced" {
		t.Fatalf("unexpected Arm D contract metadata: %+v", summary.ProxyE2E.ArmContracts["D"])
	}

	// Verify real Babel /healthz recorded requests, adopted savings, and restored balanced runtime policy!
	if summary.ProxyE2E.HealthzDelta == nil {
		t.Fatalf("missing proxy /healthz delta")
	}
	if reqDelta, ok := reportNumber(summary.ProxyE2E.HealthzDelta["requests_total"]); !ok || reqDelta < 12 {
		t.Fatalf("expected /healthz requests_total delta >= 12, got %v", summary.ProxyE2E.HealthzDelta["requests_total"])
	}
	if savedDelta, ok := reportNumber(summary.ProxyE2E.HealthzDelta["adopted_saved_tokens_total"]); !ok || savedDelta <= 0 {
		t.Fatalf("expected /healthz adopted_saved_tokens_total delta > 0, got %v", summary.ProxyE2E.HealthzDelta["adopted_saved_tokens_total"])
	}

	client, closeIdle := newDirectHTTPClient(10 * time.Second)
	defer closeIdle()
	afterPolicySnap, okPolicy := fetchProxyE2EHealth(client, babelEndpoint)
	if !okPolicy || !afterPolicySnap.AsyncWarmup || !afterPolicySnap.LocalFastPath {
		t.Fatalf("expected Babel balanced runtime policy (async_warmup=true, local_fast_path=true) to be cleanly restored after Arm C, got %+v", afterPolicySnap)
	}

	// Verify real-binary cold_isolated run with --isolate-arm-cache clears Babel caches between Arm C and Arm D (R4-P2-08).
	coldOutJSONL := filepath.Join(t.TempDir(), "proxy_e2e_cold.jsonl")
	coldArgs := []string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--stream",
		"--allow-runtime-policy-mutation",
		"--isolate-arm-cache",
		"--endpoint", babelEndpoint,
		"--local-profile", "proxy_local",
		"--profile", "proxy_balanced",
		"--consumer-endpoint", mockUpstream.URL,
		"--consumer-model", "mock-consumer",
		"--consumer-key-env", "TEST_PROXY_E2E_KEY",
		"--arms", "A,B,C,D",
		"--max-requests", "30",
		"--output", coldOutJSONL,
	}
	for _, c := range picked {
		coldArgs = append(coldArgs, "--case-id", c.ID)
	}
	var coldStdout, coldStderr bytes.Buffer
	if code := RunCLI(coldArgs, &coldStdout, &coldStderr); code != 0 {
		t.Fatalf("real-binary cold_isolated proxy-e2e failed exit=%d stderr=%q stdout=%q", code, coldStderr.String(), coldStdout.String())
	}
	var coldSummary BenchmarkRunSummary
	if err := json.Unmarshal(coldStdout.Bytes(), &coldSummary); err != nil {
		t.Fatalf("decode cold proxy-e2e summary: %v", err)
	}
	if coldSummary.ProxyE2E == nil || coldSummary.ProxyE2E.ExperimentalCondition != ExperimentalConditionColdIsolated || !coldSummary.ProxyE2E.CacheIsolatedBetweenArms {
		t.Fatalf("expected cold_isolated experimental condition with --isolate-arm-cache, got %+v", coldSummary.ProxyE2E)
	}
	for _, arm := range []string{"B", "C", "D"} {
		if !coldSummary.ProxyE2E.ArmContracts[arm].CacheClearedBeforeArm || !coldSummary.Arms[arm].Comparable {
			t.Fatalf("expected cold_isolated arm %s cache cleared and comparable, got contract=%+v metrics=%+v", arm, coldSummary.ProxyE2E.ArmContracts[arm], coldSummary.Arms[arm])
		}
	}
	afterColdPolicy, okColdPolicy := fetchProxyE2EHealth(client, babelEndpoint)
	if !okColdPolicy || !afterColdPolicy.AsyncWarmup || !afterColdPolicy.LocalFastPath {
		t.Fatalf("expected balanced runtime policy cleanly restored after cold_isolated run, got %+v", afterColdPolicy)
	}

	// Verify real cache-prefix guard directly against the same running Babel binary!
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

// --- Round 3 Remediation Regression Tests (A-P2-08, A-P2-09, A-P2-10, ACC-19, ACC-20) ---

// TestBenchmarkProxyE2EArmContractIsolationAndNonComparable verifies A-P2-08:
//   - CLI rejects Arm B without dedicated --local-profile (never silently reuses --profile).
//   - CLI rejects --local-profile == --profile when comparing B against C/D.
//   - When server profiles violate arm contracts (e.g., B profile is balanced instead of local_only,
//     or D profile is local_only instead of balanced), arms are marked non_comparable with explicit reasons
//     and formal gates fail arm_contract_comparable.
func TestBenchmarkProxyE2EArmContractIsolationAndNonComparable(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R3_ISO_KEY", "sk-r3-iso-key")

	// 1. CLI must refuse Arm B without --local-profile in live proxy-e2e mode.
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--endpoint", "http://127.0.0.1:8080",
		"--profile", "balanced_main",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R3_ISO_KEY",
		"--arms", "A,B,D",
		"--case-id", caseOne.ID,
		"--max-requests", "10",
		"--output", filepath.Join(t.TempDir(), "reject_no_local.jsonl"),
	}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "--local-profile") {
		t.Fatalf("expected CLI exit 1 requiring --local-profile for Arm B, got exit=%d stderr=%q", code, stderr.String())
	}

	// 2. CLI must refuse identical --local-profile and --profile when comparing B against D.
	stdout.Reset()
	stderr.Reset()
	code = RunCLI([]string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--endpoint", "http://127.0.0.1:8080",
		"--local-profile", "shared_prof",
		"--profile", "shared_prof",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R3_ISO_KEY",
		"--arms", "A,B,D",
		"--case-id", caseOne.ID,
		"--max-requests", "10",
		"--output", filepath.Join(t.TempDir(), "reject_same_prof.jsonl"),
	}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "distinct --local-profile") {
		t.Fatalf("expected CLI exit 1 rejecting shared profile, got exit=%d stderr=%q", code, stderr.String())
	}

	// 3. Misconfigured server profiles (B's local profile actually balanced; D's profile actually local_only)
	//    must mark BOTH Arm B and Arm D as non_comparable with explicit reasons.
	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/config":
			_ = json.NewEncoder(w).Encode(Record{
				"active_profile": "wrong_d",
				"profiles": Record{
					"wrong_b": Record{"name": "wrong_b", "strategy_preset": "balanced", "has_api_key": true},
					"wrong_d": Record{"name": "wrong_d", "strategy_preset": "local_only", "has_api_key": false},
				},
				"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
			})
		case "/healthz":
			_ = json.NewEncoder(w).Encode(Record{
				"status":  "ok",
				"metrics": Record{"requests_total": 3, "adopted_total": 2, "adopted_saved_tokens_total": 100},
				"session_roi": Record{
					"compiler_input_tokens": 0, "compiler_output_tokens": 0,
					"validator_input_tokens": 0, "validator_output_tokens": 0,
					"compiler_total_tokens": 0, "net_saved_tokens": 100,
				},
				"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "warmup_in_flight": 0, "warmup_queue_depth": 0},
			})
		case "/api/ledger":
			_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
		default:
			if r.Header.Get("X-Babel-Bypass") == "true" {
				w.Header().Set("X-Babel-Status", "bypass")
			} else {
				w.Header().Set("X-Babel-Status", "adopted")
				w.Header().Set("X-Babel-Request-Original-Tokens", "500")
				w.Header().Set("X-Babel-Request-Sent-Tokens", "400")
				w.Header().Set("X-Babel-Saved-Tokens", "100")
			}
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "chatcmpl-misconf",
				"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
				"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
			})
		}
	}))
	defer mockProxy.Close()

	stdout.Reset()
	stderr.Reset()
	outPath := filepath.Join(t.TempDir(), "non_comparable.jsonl")
	code = RunCLI([]string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--endpoint", mockProxy.URL,
		"--local-profile", "wrong_b",
		"--profile", "wrong_d",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R3_ISO_KEY",
		"--arms", "A,B,D",
		"--case-id", caseOne.ID,
		"--max-requests", "10",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected non-gated misconfigured run to complete and report non_comparable, got exit=%d stderr=%q", code, stderr.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary.Arms["B"].Comparable || summary.Arms["B"].ContractSatisfied || summary.Arms["B"].ComparabilityStatus != "non_comparable" ||
		!strings.Contains(summary.Arms["B"].NonComparableReason, "local_only") {
		t.Fatalf("expected Arm B non_comparable due to balanced preset, got %+v", summary.Arms["B"])
	}
	if summary.Arms["D"].Comparable || summary.Arms["D"].ContractSatisfied || summary.Arms["D"].ComparabilityStatus != "non_comparable" ||
		!strings.Contains(summary.Arms["D"].NonComparableReason, "local_only") {
		t.Fatalf("expected Arm D non_comparable due to local_only preset, got %+v", summary.Arms["D"])
	}
	gates := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
	if gates.AllPass {
		t.Fatalf("enforced gates must reject non_comparable arms: %+v", gates)
	}
}

// TestBenchmarkProxyE2ELedgerCorrelationFullRequestBasisAndUnobservedCost verifies A-P2-09 & ACC-19:
// 1. Per-request X-Babel-Request-Id + GET /api/ledger?request_id=<id> correlation + warmup drain
//   - async warmup residual reconciliation + full-request X-Babel-Request-Original-Tokens basis
//     (never mixing adopted-block-subset X-Babel-Original-Tokens!).
//  2. When Babel operating costs are unobserved, flags operating_cost_observed=false,
//     gross_upstream_savings_only=true, reports gross upstream savings only (no false positive net savings),
//     and disables the live net-cost regression gate.
func TestBenchmarkProxyE2ELedgerCorrelationFullRequestBasisAndUnobservedCost(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R3_COST_KEY", "sk-r3-cost-key")

	t.Run("per_request_ledger_full_request_basis_and_warmup_drain", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(1)
		var compInTot, compOutTot, valInTot, valOutTot int64
		var compCostTot, valCostTot float64
		var warmupPolls atomic.Int64
		warmupPending := false
		ledgerByReq := make(map[string]Record)

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":  "balanced_main",
					"policy_revision": rev,
					"profiles": Record{
						"local_prof":    Record{"name": "local_prof", "strategy_preset": "local_only", "has_api_key": false},
						"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true},
					},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/api/logs":
				var patch map[string]any
				_ = json.NewDecoder(r.Body).Decode(&patch)
				mu.Lock()
				if v, ok := patch["async_warmup"].(bool); ok {
					policyAsync = v
				}
				if v, ok := patch["local_fast_path"].(bool); ok {
					policyLocal = v
				}
				policyRev++
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-r3",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/healthz":
				mu.Lock()
				inFlight := int64(0)
				if warmupPending {
					if warmupPolls.Add(1) == 1 {
						inFlight = 1
					} else {
						// Async warmup finishes on drain poll and books 200 in / 80 out compiler tokens!
						warmupPending = false
						compInTot += 200
						compOutTot += 80
						compCostTot += 0.000078
					}
				}
				// /healthz ROI reports combined compiler+validator tokens in compiler_input_tokens / compiler_output_tokens.
				a, l, rev := policyAsync, policyLocal, policyRev
				cIn, cOut := compInTot+valInTot, compOutTot+valOutTot
				vIn, vOut := valInTot, valOutTot
				cUSD, vUSD := compCostTot, valCostTot
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-r3",
					"policy_revision": rev,
					"metrics": Record{
						"requests_total":             10,
						"adopted_total":              3,
						"adopted_saved_tokens_total": 750,
					},
					"session_roi": Record{
						"compiler_input_tokens":    cIn,
						"compiler_output_tokens":   cOut,
						"validator_input_tokens":   vIn,
						"validator_output_tokens":  vOut,
						"compiler_total_tokens":    cIn + cOut,
						"net_saved_tokens":         750 - (cIn + cOut),
						"pricing_configured":       true,
						"compiler_cost_usd_exact":  cUSD,
						"validator_cost_usd":       vUSD,
						"total_operating_cost_usd": cUSD + vUSD,
					},
					"proxy_speed": Record{
						"async_warmup":       a,
						"local_fast_path":    l,
						"warmup_in_flight":   inFlight,
						"warmup_queue_depth": 0,
					},
				})
			case "/api/ledger":
				reqID := r.URL.Query().Get("request_id")
				if reqID != "" {
					mu.Lock()
					rec, ok := ledgerByReq[reqID]
					mu.Unlock()
					if !ok {
						http.Error(w, `{"found":false}`, http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(rec)
					return
				}
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				prof := r.Header.Get("X-Babel-Profile")
				bypass := r.Header.Get("X-Babel-Bypass") == "true"
				mu.Lock()
				isArmC := !bypass && prof == "balanced_main" && !policyAsync && !policyLocal
				isArmD := !bypass && prof == "balanced_main" && policyLocal
				mu.Unlock()

				// Intentionally omit `usage` in upstream response body so proxy-e2e must use
				// full-request X-Babel-Request-Original-Tokens (1000) rather than adopted-block
				// subset X-Babel-Original-Tokens (120)!
				switch {
				case bypass:
					w.Header().Set("X-Babel-Status", "bypass")
					w.Header().Set("X-Babel-Request-Id", "req-arm-a-1")
					w.Header().Set("X-Babel-Request-Original-Tokens", "1000")
					w.Header().Set("X-Babel-Request-Sent-Tokens", "1000")
					mu.Lock()
					ledgerByReq["req-arm-a-1"] = Record{
						"request_id": "req-arm-a-1", "found": true,
						"entry": Record{"request_id": "req-arm-a-1", "strategy": "bypass", "original_tokens": 1000, "sent_tokens": 1000},
						"operating_cost": Record{
							"compiler_input_tokens": 0, "compiler_output_tokens": 0,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0, "total_operating_cost_usd": 0.0,
						},
					}
					mu.Unlock()
				case isArmC:
					w.Header().Set("X-Babel-Status", "adopted")
					w.Header().Set("X-Babel-Request-Id", "req-arm-c-1")
					w.Header().Set("X-Babel-Original-Tokens", "120") // smaller adopted-block subset: MUST BE IGNORED
					w.Header().Set("X-Babel-Request-Original-Tokens", "1000")
					w.Header().Set("X-Babel-Request-Sent-Tokens", "750")
					w.Header().Set("X-Babel-Saved-Tokens", "250")
					mu.Lock()
					compInTot += 400
					compOutTot += 150
					valInTot += 550
					valOutTot += 40
					compCostTot += 0.000150
					valCostTot += 0.000107
					ledgerByReq["req-arm-c-1"] = Record{
						"request_id": "req-arm-c-1", "found": true,
						"entry": Record{"request_id": "req-arm-c-1", "strategy": "llm_compile", "compression_source": "llm", "original_tokens": 1000, "sent_tokens": 750, "saved_tokens": 250},
						"operating_cost": Record{
							"compiler_input_tokens": 400, "compiler_output_tokens": 150,
							"validator_input_tokens": 550, "validator_output_tokens": 40,
							"compiler_cost_usd": 0.000150, "validator_cost_usd": 0.000107, "total_operating_cost_usd": 0.000257,
						},
					}
					mu.Unlock()
				case isArmD:
					w.Header().Set("X-Babel-Status", "adopted")
					w.Header().Set("X-Babel-Request-Id", "req-arm-d-1")
					w.Header().Set("X-Babel-Original-Tokens", "180") // subset: MUST BE IGNORED
					w.Header().Set("X-Babel-Request-Original-Tokens", "1000")
					w.Header().Set("X-Babel-Request-Sent-Tokens", "700")
					w.Header().Set("X-Babel-Saved-Tokens", "300")
					mu.Lock()
					warmupPending = true // triggers async warmup booked during drain boundary!
					ledgerByReq["req-arm-d-1"] = Record{
						"request_id": "req-arm-d-1", "found": true,
						"entry": Record{"request_id": "req-arm-d-1", "strategy": "local_fast", "compression_source": "local", "original_tokens": 1000, "sent_tokens": 700, "saved_tokens": 300},
						"operating_cost": Record{
							"compiler_input_tokens": 0, "compiler_output_tokens": 0,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0, "total_operating_cost_usd": 0.0,
						},
					}
					mu.Unlock()
				default:
					t.Errorf("unexpected proxy request profile=%q", prof)
				}
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-no-usage",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r3_ledger_corr.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R3_COST_KEY",
			"--arms", "A,C,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("ledger correlation run failed exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}

		// Verify Arm C used full-request 1000/750 (NOT subset 120) and correlated exact compiler+validator expenditure!
		mC := summary.Arms["C"]
		if mC.OriginalTokens != 1000 || mC.EffectiveTokens != 750 || mC.SavedTokens != 250 {
			t.Fatalf("Arm C must use full-request X-Babel-Request-Original-Tokens=1000/750 (not subset 120), got %+v", mC)
		}
		if mC.CompilerInputTokens != 400 || mC.CompilerOutputTokens != 150 || mC.ValidatorInputTokens != 550 || mC.ValidatorOutputTokens != 40 {
			t.Fatalf("Arm C per-request operating tokens mismatch: %+v", mC)
		}
		if mC.CompilerCostUSD != 0.000150 || mC.ValidatorCostUSD != 0.000107 || !mC.OperatingCostObserved {
			t.Fatalf("Arm C per-request operating USD mismatch: %+v", mC)
		}
		if !mC.ContractSatisfied || !mC.Comparable {
			t.Fatalf("Arm C should satisfy llm_compile_verify contract: %+v", mC)
		}

		// Verify Arm D drained warmup_in_flight (1 -> 0) and reconciled residual async warmup spend (200 in / 80 out / $0.000078)!
		mD := summary.Arms["D"]
		if warmupPolls.Load() < 2 {
			t.Fatalf("expected warmup drain loop to poll until warmup_in_flight==0, polls=%d", warmupPolls.Load())
		}
		if mD.OriginalTokens != 1000 || mD.EffectiveTokens != 700 || mD.SavedTokens != 300 {
			t.Fatalf("Arm D must use full-request 1000/700, got %+v", mD)
		}
		if mD.AsyncWarmupCompilerInputTokens != 200 || mD.AsyncWarmupCompilerOutputTokens != 80 || mD.AsyncWarmupOperatingCostUSD != 0.000078 {
			t.Fatalf("Arm D must capture drained async warmup expenditure, got %+v", mD)
		}
		if mD.CompilerInputTokens != 200 || mD.CompilerOutputTokens != 80 || mD.CompilerCostUSD != 0.000078 {
			t.Fatalf("Arm D total compiler tokens/cost must include async warmup spend, got %+v", mD)
		}
		// Gross upstream savings = 300 * $3/1M = $0.000900; Net savings = $0.000900 - $0.000078 = $0.000822!
		if mD.GrossUpstreamSavingsUSD != 0.0009 || mD.NetSavingsUSD != 0.000822 {
			t.Fatalf("Arm D gross=$%.6f net=$%.6f; want gross=$0.000900 net=$0.000822", mD.GrossUpstreamSavingsUSD, mD.NetSavingsUSD)
		}
		// R4-P2-11: Unattributed residual must be accounted at arm level ONLY (never smeared onto per-case observation!).
		if mD.ArmResidualCompilerCostUSD != 0.000078 || mD.ArmResidualCostDisclosure == "" {
			t.Fatalf("Arm D expected explicit arm-level residual disclosure, got %+v", mD)
		}
		if summary.PairedAD == nil || summary.PairedAD.NetSavingsUSD != 0.000822 || summary.PairedAD.ArmResidualOperatingCostUSD != 0.000078 {
			t.Fatalf("PairedAD must include arm-level residual cost transparently, got %+v", summary.PairedAD)
		}
	})

	t.Run("unobserved_operating_cost_reports_gross_only_and_disables_live_net_cost_gate", func(t *testing.T) {
		// Proxy with NO /healthz ROI and NO /api/ledger: operating costs cannot be observed!
		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/healthz", "/api/ledger", "/api/config":
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			promptTok := 1000
			if r.Header.Get("X-Babel-Bypass") == "true" {
				w.Header().Set("X-Babel-Status", "bypass")
			} else {
				w.Header().Set("X-Babel-Status", "adopted")
				promptTok = 700
			}
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "chatcmpl-opaque",
				"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
				"usage":   Record{"prompt_tokens": promptTok, "completion_tokens": 20},
			})
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "unobserved_cost.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--endpoint", mockProxy.URL,
			"--profile", "opaque_prof",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R3_COST_KEY",
			"--arms", "A,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("unobserved-cost run failed exit=%d stderr=%q", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		if summary.ProxyE2E == nil || summary.ProxyE2E.OperatingCostObserved || !summary.ProxyE2E.GrossUpstreamSavingsOnly {
			t.Fatalf("expected proxy_e2e operating_cost_observed=false & gross_upstream_savings_only=true, got %+v", summary.ProxyE2E)
		}
		mD := summary.Arms["D"]
		if mD.OperatingCostObserved || !mD.GrossUpstreamSavingsOnly {
			t.Fatalf("expected Arm D operating_cost_observed=false & gross_upstream_savings_only=true, got %+v", mD)
		}
		if mD.GrossUpstreamSavingsUSD != 0.0009 {
			t.Fatalf("expected gross upstream savings $0.000900, got $%.6f", mD.GrossUpstreamSavingsUSD)
		}
		if mD.NetSavingsUSD != 0 || mD.NetCostDeltaUSD != 0 {
			t.Fatalf("must NOT report false positive net savings when operating cost is unobserved: net_saved=$%.6f delta=$%.6f", mD.NetSavingsUSD, mD.NetCostDeltaUSD)
		}
		if summary.PairedAD == nil || summary.PairedAD.OperatingCostObserved || !summary.PairedAD.GrossUpstreamSavingsOnly || summary.PairedAD.NetSavingsUSD != 0 || summary.PairedAD.GrossUpstreamSavingsUSD != 0.0009 {
			t.Fatalf("PairedAD must report gross-only when operating cost is unobserved: %+v", summary.PairedAD)
		}

		// Live net-cost gate MUST be disabled/skipped rather than passing a false positive!
		gates := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
		for _, ch := range gates.Checks {
			if ch.Name == "net_cost_positive_full_auto" {
				t.Fatalf("live net_cost_positive_full_auto gate must be disabled when operating_cost_observed=false, got %+v", ch)
			}
		}
		if len(gates.DisabledChecks) == 0 || !strings.Contains(gates.DisabledChecks[0], "net_cost_positive_full_auto") {
			t.Fatalf("expected disabled live net-cost gate notice, got %+v", gates.DisabledChecks)
		}
		summary.RegressionGates = &gates
		md := FormatBenchmarkMarkdown(summary)
		if !strings.Contains(md, "N/A (gross only)") || !strings.Contains(md, "Disabled Gates") {
			t.Fatalf("markdown report must disclose gross-only mode and disabled gates:\n%s", md)
		}
	})
}

// TestBenchmarkPairedExcludesInfrastructureErrors verifies A-P2-10 & ACC-20:
//   - Distinguishes attempted_cases, completed_ok_cases, model_task_failed_cases,
//     infrastructure_error_cases, and skipped_by_budget_cases.
//   - Excludes infrastructure/transport errors (obs.Error != "") from paired semantic
//     confusion matrix and paired cost deltas while returning CLI exit code 2.
func TestBenchmarkPairedExcludesInfrastructureErrors(t *testing.T) {
	pricing := DefaultBenchmarkPricing() // $3 / 1M -> 1000 tok = $0.003, 800 tok = $0.0024
	arms := []string{"A", "D"}

	// 5 cases:
	// - case-1: A pass (1000 tok), D pass (800 tok)           -> completed_ok, paired BothPass
	// - case-2: A pass (1000 tok), D model fail (800 tok)     -> completed_ok, model_task_failed, paired APassDFail
	// - case-3: A pass (1000 tok), D transport error (0 tok!) -> infrastructure_error, EXCLUDED from PairedAD & paired cost!
	// - case-4: A pass (1000 tok), D pass (800 tok)           -> completed_ok, paired BothPass
	// - case-5: A pass (1000 tok), D skipped by budget        -> skipped_by_budget, EXCLUDED from PairedAD & paired cost!
	var observations []BenchmarkCaseObservation
	globalAcc := map[string]*armAccumulator{"A": newArmAccumulator("A"), "D": newArmAccumulator("D")}
	scenarioAcc := map[string]map[string]*armAccumulator{
		"coding_agent_multiturn": {"A": newArmAccumulator("A"), "D": newArmAccumulator("D")},
	}
	scenarioCounts := map[string]int{"coding_agent_multiturn": 5}

	for i := 1; i <= 5; i++ {
		obsA := BenchmarkArmObservation{
			Arm: "A", ArmName: "raw_prompt",
			OriginalTokens: 1000, EffectiveTokens: 1000, SavedTokens: 0,
			Grade: CaseArmGrade{TaskSuccess: true, FormatAccurate: true},
		}
		var obsD BenchmarkArmObservation
		switch i {
		case 1, 4:
			obsD = BenchmarkArmObservation{
				Arm: "D", ArmName: "full_auto",
				OriginalTokens: 1000, EffectiveTokens: 800, SavedTokens: 200, Adopted: true,
				Grade: CaseArmGrade{TaskSuccess: true, FormatAccurate: true},
			}
		case 2:
			obsD = BenchmarkArmObservation{
				Arm: "D", ArmName: "full_auto",
				OriginalTokens: 1000, EffectiveTokens: 800, SavedTokens: 200, Adopted: true,
				Grade: CaseArmGrade{TaskSuccess: false, FormatAccurate: false},
			}
		case 3:
			// Transport error with 0 effective tokens: if erroneously included in paired cost,
			// delta would be inflated from -$0.0018 to -$0.0048 and APassDFail from 1 to 2!
			obsD = BenchmarkArmObservation{
				Arm: "D", ArmName: "full_auto",
				OriginalTokens: 1000, EffectiveTokens: 0,
				Error: "proxy_transport_error",
				Grade: CaseArmGrade{TaskSuccess: false, FailureReasons: []string{"proxy_transport_error"}},
			}
		case 5:
			obsD = BenchmarkArmObservation{
				Arm: "D", ArmName: "full_auto",
				SkippedByBudget: true,
			}
		}
		row := BenchmarkCaseObservation{
			CaseID:   fmt.Sprintf("case-err-%02d", i),
			Scenario: "coding_agent_multiturn",
			Arms:     map[string]BenchmarkArmObservation{"A": obsA, "D": obsD},
		}
		observations = append(observations, row)
		globalAcc["A"].add(obsA)
		globalAcc["D"].add(obsD)
		scenarioAcc["coding_agent_multiturn"]["A"].add(obsA)
		scenarioAcc["coding_agent_multiturn"]["D"].add(obsD)
	}

	summary := buildBenchmarkSummary(
		"benchmark_live_proxy_e2e", BenchmarkModeProxyE2E, SemanticModeLiveUpstreamModel, true,
		"test", BenchmarkReviewSummary{DatasetVersion: BenchmarkDatasetVersion}, "o200k_base",
		pricing, arms, 5, 9, 1, 1.0, observations, globalAcc, scenarioAcc, scenarioCounts,
	)

	mD := summary.Arms["D"]
	if mD.AttemptedCases != 4 || mD.CompletedOKCases != 3 || mD.CompletedCases != 3 ||
		mD.ModelTaskFailedCases != 1 || mD.InfrastructureErrorCases != 1 || mD.Errors != 1 ||
		mD.SkippedByBudgetCases != 1 || mD.SkippedByBudget != 1 || !mD.Incomplete {
		t.Fatalf("Arm D 5-category outcome breakdown mismatch: %+v", mD)
	}
	// TaskSuccessRate denominator MUST be CompletedOKCases (3), NOT AttemptedCases (4): 2/3 = 0.666667!
	if mD.TaskSuccessRate != roundRate(2.0/3.0) {
		t.Fatalf("Arm D TaskSuccessRate=%.6f, want %.6f (2/3 completed_ok cases)", mD.TaskSuccessRate, roundRate(2.0/3.0))
	}
	// Paired cost delta strictly over the 3 completed pairs: 3 * ($0.0024 - $0.0030) = -$0.0018 (NEVER -$0.0048!).
	if mD.PairedCases != 3 || mD.NetCostDeltaUSD != -0.0018 || mD.NetSavingsUSD != 0.0018 {
		t.Fatalf("Arm D paired cost must exclude transport error case-3: paired=%d delta=$%.6f saved=$%.6f", mD.PairedCases, mD.NetCostDeltaUSD, mD.NetSavingsUSD)
	}
	if summary.PairedAD == nil || summary.PairedAD.PairedCases != 3 || summary.PairedAD.BothPass != 2 ||
		summary.PairedAD.APassDFail != 1 || summary.PairedAD.AFailDPass != 0 || summary.PairedAD.BothFail != 0 ||
		summary.PairedAD.InfrastructureErrorCases != 1 || summary.PairedAD.Complete {
		t.Fatalf("PairedAD must exclude transport error from A/D confusion matrix: %+v", summary.PairedAD)
	}
	if summary.PairedAD.NetCostDeltaUSD != -0.0018 {
		t.Fatalf("PairedAD NetCostDeltaUSD=$%.6f, want -$0.001800", summary.PairedAD.NetCostDeltaUSD)
	}

	gates := EvaluateBenchmarkGates(summary, DefaultOfflineGateThresholds())
	if gates.AllPass {
		t.Fatalf("enforced gates must fail when infrastructure_error_cases > 0: %+v", gates)
	}

	// Verify live CLI still returns nonzero exit code (2) when a transport/HTTP error occurs in proxy-e2e!
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := cases[0], cases[1]
	t.Setenv("TEST_R3_ERR_KEY", "sk-r3-err-key")
	var armDCalls atomic.Int64
	errProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/config":
			_ = json.NewEncoder(w).Encode(Record{
				"active_profile":   "main_prof",
				"profiles":         Record{"main_prof": Record{"name": "main_prof", "strategy_preset": "balanced", "has_api_key": true}},
				"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
			})
		case "/healthz":
			_ = json.NewEncoder(w).Encode(Record{
				"status":  "ok",
				"metrics": Record{"requests_total": 4},
				"session_roi": Record{
					"compiler_input_tokens": 0, "compiler_output_tokens": 0,
					"validator_input_tokens": 0, "validator_output_tokens": 0,
					"compiler_total_tokens": 0, "net_saved_tokens": 0,
				},
				"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "warmup_in_flight": 0, "warmup_queue_depth": 0},
			})
		case "/api/ledger":
			_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
		default:
			if r.Header.Get("X-Babel-Bypass") == "true" {
				w.Header().Set("X-Babel-Status", "bypass")
			} else {
				if armDCalls.Add(1) == 2 {
					http.Error(w, `{"error":"upstream_502"}`, http.StatusBadGateway)
					return
				}
				w.Header().Set("X-Babel-Status", "adopted")
			}
			bodyBytes, _ := io.ReadAll(r.Body)
			ref := c1.Rubric.ReferenceResponse
			if strings.Contains(string(bodyBytes), c2.Rubric.RequiredLiterals[0]) {
				ref = c2.Rubric.ReferenceResponse
			}
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "chatcmpl-errtest",
				"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": ref}}},
				"usage":   Record{"prompt_tokens": 500, "completion_tokens": 20},
			})
		}
	}))
	defer errProxy.Close()

	var stdout, stderr bytes.Buffer
	outPath := filepath.Join(t.TempDir(), "live_infra_err.jsonl")
	code := RunCLI([]string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--endpoint", errProxy.URL,
		"--profile", "main_prof",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R3_ERR_KEY",
		"--arms", "A,D",
		"--case-id", c1.ID,
		"--case-id", c2.ID,
		"--max-requests", "10",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("expected live CLI exit code 2 on infrastructure error, got %d (stderr=%q)", code, stderr.String())
	}
	var liveSummary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &liveSummary); err != nil {
		t.Fatalf("decode live error summary: %v", err)
	}
	if liveSummary.Arms["D"].AttemptedCases != 2 || liveSummary.Arms["D"].CompletedOKCases != 1 || liveSummary.Arms["D"].InfrastructureErrorCases != 1 {
		t.Fatalf("unexpected live Arm D error breakdown: %+v", liveSummary.Arms["D"])
	}
	if liveSummary.PairedAD == nil || liveSummary.PairedAD.PairedCases != 1 || liveSummary.PairedAD.InfrastructureErrorCases != 1 || liveSummary.PairedAD.APassDFail != 0 {
		t.Fatalf("live PairedAD must exclude failed HTTP 502 case from A/D confusion matrix: %+v", liveSummary.PairedAD)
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

func TestBenchmarkCLIRejectsOverflowAndSubNanosecondTimeout(t *testing.T) {
	for _, bad := range []string{"0", "-1", "NaN", "+Inf", "1e-12", "1e30"} {
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{"benchmark", "--verify-only", "--timeout", bad}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("expected exit 1 for --timeout %s, got code=%d stdout=%s stderr=%s", bad, code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "--timeout") {
			t.Fatalf("expected --timeout error message for %s, got stderr=%q", bad, stderr.String())
		}
	}
}
