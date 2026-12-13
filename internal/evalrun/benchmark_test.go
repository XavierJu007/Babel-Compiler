package evalrun

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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

	// Verify reproducibility against deterministic generator.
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

	for i, c := range cases {
		if c.ID != generated[i].ID || c.SystemPrompt != generated[i].SystemPrompt {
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

		// Strict honesty check: zero fabricated human signoffs.
		if c.ReviewStatus != ReviewStatusPendingHuman {
			t.Fatalf("case %s expected review_status=%q, got %q", c.ID, ReviewStatusPendingHuman, c.ReviewStatus)
		}
		if c.Reviewer != nil || c.ReviewedAt != nil {
			t.Fatalf("case %s must not fabricate reviewer/reviewed_at while pending", c.ID)
		}
		if c.DatasetVersion != BenchmarkDatasetVersion {
			t.Fatalf("case %s dataset_version=%q, want %q", c.ID, c.DatasetVersion, BenchmarkDatasetVersion)
		}
		// Every domain must be a real Babel builtin domain pack so --live works on all 1,000 cases.
		allowedDomains := map[string]bool{
			"common": true, "application-security": true, "api-contract": true, "concurrency": true, "coding-agent": true,
		}
		for _, d := range c.Domains {
			if !allowedDomains[d] {
				t.Fatalf("case %s uses non-builtin Babel domain %q", c.ID, d)
			}
		}

		// Long context must genuinely have >= 650 o200k_base tokens.
		if c.Scenario == "long_context" {
			tok := tc.Count(full)
			if tok < 650 {
				t.Fatalf("long_context case %s has only %d o200k_base tokens (want >= 650)", c.ID, tok)
			}
		}

		// Every case's reference_response must satisfy its own live rubric grader!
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
	if review.TotalCases != 1000 || review.HumanReviewed != 0 || review.PendingHumanReview != 1000 || review.HumanSignoffComplete {
		t.Fatalf("unexpected review summary: %+v", review)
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
	updatedPath := filepath.Join(tmp, "reviewed.jsonl")

	// 1. CLI review-status on embedded dataset (json & markdown)
	var out, errBuf bytes.Buffer
	if code := RunCLI([]string{"benchmark", "review-status"}, &out, &errBuf); code != 0 {
		t.Fatalf("review-status exit=%d stderr=%q", code, errBuf.String())
	}
	var statusDoc BenchmarkReviewSummary
	if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
		t.Fatalf("decode review-status: %v", err)
	}
	if statusDoc.HumanReviewed != 0 || statusDoc.PendingHumanReview != 1000 || statusDoc.HumanSignoffComplete {
		t.Fatalf("unexpected initial status: %+v", statusDoc)
	}

	out.Reset()
	errBuf.Reset()
	if code := RunCLI([]string{"benchmark", "review-status", "--format", "markdown"}, &out, &errBuf); code != 0 {
		t.Fatalf("review-status markdown exit=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "| `high_ambiguity` | 50 | 0 | 50 |") {
		t.Fatalf("missing high_ambiguity row in markdown:\n%s", out.String())
	}

	// 2. CLI review-update writes a fresh JSONL signing off 2 IDs + all 50 high_ambiguity cases
	out.Reset()
	errBuf.Reset()
	code := RunCLI([]string{
		"benchmark", "review-update",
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
		"--reviewer", "@senior-auditor",
		"--case-id", "camt-002",
		"--output", updatedPath,
	}, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 on duplicate output file, got %d", code)
	}

	// 4. Reload updated dataset and verify review-status reflects exactly 52 human_reviewed cases
	updatedCases, updatedSHA, err := LoadBenchmarkCases(updatedPath)
	if err != nil {
		t.Fatalf("load updated dataset: %v", err)
	}
	after := ComputeReviewStatus(updatedCases, updatedSHA)
	if after.HumanReviewed != 52 || after.PendingHumanReview != 948 || after.HumanSignoffComplete {
		t.Fatalf("unexpected post-signoff status: %+v", after)
	}
	if len(after.Reviewers) != 1 || after.Reviewers[0] != "@senior-auditor" || after.LatestReviewedAt == nil {
		t.Fatalf("unexpected reviewer metadata: %+v", after)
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

	// Verify Markdown rendering contains all key sections & honest banner.
	summary.RegressionGates = &gates
	md := FormatBenchmarkMarkdown(summary)
	for _, want := range []string{
		"offline_rubric_only",
		"0 / 1000",
		"Four-Arm Comparison",
		"Token & Net Cost Breakdown",
		"Per-Scenario Token Savings",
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
