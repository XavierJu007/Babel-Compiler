package evalrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestR4_P1_01_SafeRuntimePolicyMutationAndRestoration covers ALL 5 required
// regression scenarios from Round 4 re-audit Section 6 (R4-P1-01):
//  1. Original runtime policy unavailable -> refuses to mutate it.
//  2. Benchmark fails mid-run after Arm C policy change -> original policy is restored.
//  3. Restoration fails -> benchmark returns failure (never success).
//  4. Another actor updates policy (policy_revision advances) during run ->
//     benchmark does NOT overwrite newer state and reports conflict (both /healthz drift and HTTP 409 CAS).
//  5. Shared endpoint guard -> refuses global runtime policy mutation without explicit --allow-runtime-policy-mutation.
func TestR4_P1_01_SafeRuntimePolicyMutationAndRestoration(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R4_P1_KEY", "sk-r4-p1-policy-key")

	t.Run("1_original_policy_unavailable_refuses_mutation", func(t *testing.T) {
		var policyPosts atomic.Int64
		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				// Omit effective_policy so original runtime policy cannot be observed!
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile": "balanced_main",
					"profiles": Record{
						"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true},
					},
				})
			case "/healthz":
				// Omit proxy_speed so original runtime policy remains unobserved!
				_ = json.NewEncoder(w).Encode(Record{
					"status":  "ok",
					"metrics": Record{"requests_total": 1},
				})
			case "/api/logs":
				policyPosts.Add(1)
				_ = json.NewEncoder(w).Encode(Record{"status": "ok"})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-no-orig-policy",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_no_orig.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected run to complete with non_comparable Arm C, got exit=%d stderr=%q", code, stderr.String())
		}
		if policyPosts.Load() != 0 {
			t.Fatalf("MUST refuse to mutate global policy when original policy is unavailable, got %d POST /api/logs calls", policyPosts.Load())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		mC := summary.Arms["C"]
		if mC.Comparable || mC.ComparabilityStatus != "non_comparable" || !strings.Contains(mC.NonComparableReason, "original runtime policy could not be observed") {
			t.Fatalf("expected Arm C non_comparable citing unobserved original policy, got %+v", mC)
		}
		if summary.ProxyE2E == nil || !summary.ProxyE2E.PolicyMutationRefused {
			t.Fatalf("expected proxy_e2e.policy_mutation_refused=true, got %+v", summary.ProxyE2E)
		}
	})

	t.Run("2_benchmark_fails_mid_run_after_arm_c_change_restores_original", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(10)
		var expectedRevsSeen []uint64

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-sub2",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				if exp, ok := integer(patch["expected_policy_revision"]); ok {
					expectedRevsSeen = append(expectedRevsSeen, uint64(exp))
					if uint64(exp) != policyRev {
						cur := policyRev
						mu.Unlock()
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(Record{"error": "policy_revision_conflict", "instance_id": "mock-inst-sub2", "policy_revision": cur})
						return
					}
				}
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
					"instance_id":     "mock-inst-sub2",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				// Simulate mid-run upstream/proxy failure during Arm C after policy mutation!
				http.Error(w, `{"error":"mid_run_upstream_502"}`, http.StatusBadGateway)
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_midrun_fail.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("expected CLI exit code 2 on mid-run proxy HTTP 502 failure, got %d (stderr=%q)", code, stderr.String())
		}
		mu.Lock()
		finalAsync, finalLocal, finalRev := policyAsync, policyLocal, policyRev
		revs := append([]uint64(nil), expectedRevsSeen...)
		mu.Unlock()
		if !finalAsync || !finalLocal || finalRev != 12 {
			t.Fatalf("original policy must be restored after mid-run failure: got async=%t local=%t rev=%d (want true/true/12)", finalAsync, finalLocal, finalRev)
		}
		if len(revs) != 2 || revs[0] != 10 || revs[1] != 11 {
			t.Fatalf("expected CAS expected_policy_revision sequence [10, 11], got %v", revs)
		}
	})

	t.Run("3_restoration_fails_benchmark_returns_failure", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(5)
		updateCalls := 0

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-sub3",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				mu.Lock()
				updateCalls++
				callNum := updateCalls
				if callNum >= 2 {
					// Fail restoration!
					mu.Unlock()
					http.Error(w, `{"detail":"disk full during restore"}`, http.StatusInternalServerError)
					return
				}
				var patch map[string]any
				_ = json.NewDecoder(r.Body).Decode(&patch)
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
					"instance_id":     "mock-inst-sub3",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-restore-fail",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_restore_fail.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", outPath,
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("benchmark MUST fail when policy restoration fails, got exit 0 stdout=%q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "runtime policy restoration failed") {
			t.Fatalf("expected clear restoration failure message in stderr, got %q", stderr.String())
		}
	})

	t.Run("4a_concurrent_operator_update_409_cas_not_overwritten", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(20)
		updateCalls := 0
		operatorUpdated := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-sub4a",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				updateCalls++
				if updateCalls == 2 && !operatorUpdated {
					// Simulate another operator updating policy right before the restore POST arrives!
					operatorUpdated = true
					policyAsync = true
					policyLocal = false
					policyRev = 22
				}
				expRev, hasExp := integer(patch["expected_policy_revision"])
				if !hasExp {
					mu.Unlock()
					t.Errorf("expected_policy_revision must be sent on update_policy call #%d", updateCalls)
					http.Error(w, `{"detail":"missing expected_policy_revision"}`, http.StatusBadRequest)
					return
				}
				if uint64(expRev) != policyRev {
					cur := policyRev
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(Record{
						"detail":                   "policy revision mismatch",
						"error":                    "policy_revision_conflict",
						"instance_id":              "mock-inst-sub4a",
						"expected_policy_revision": expRev,
						"policy_revision":          cur,
					})
					return
				}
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
					"instance_id":     "mock-inst-sub4a",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-cas-409",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_cas_409.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", outPath,
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit on 409 CAS policy conflict, got 0")
		}
		if !strings.Contains(stderr.String(), "policy_revision_conflict") {
			t.Fatalf("expected policy_revision_conflict error in stderr, got %q", stderr.String())
		}
		mu.Lock()
		finalAsync, finalLocal, finalRev := policyAsync, policyLocal, policyRev
		mu.Unlock()
		if !finalAsync || finalLocal || finalRev != 22 {
			t.Fatalf("newer operator policy (async=true, local=false, rev=22) MUST NOT be overwritten, got async=%t local=%t rev=%d", finalAsync, finalLocal, finalRev)
		}
	})

	t.Run("4b_concurrent_operator_update_healthz_drift_aborts_without_restore_post", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(30)
		updateCalls := 0

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-sub4b",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				var patch map[string]any
				_ = json.NewDecoder(r.Body).Decode(&patch)
				mu.Lock()
				updateCalls++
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
					"instance_id":     "mock-inst-sub4b",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				// Another operator mutates policy while Arm C request is executing!
				mu.Lock()
				policyAsync = true
				policyLocal = false
				policyRev = 32
				mu.Unlock()
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-drift",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_drift.jsonl")
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", outPath,
		}, &stdout, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), "policy_revision_conflict") {
			t.Fatalf("expected non-zero exit with policy_revision_conflict, got exit=%d stderr=%q", code, stderr.String())
		}
		mu.Lock()
		calls, finalAsync, finalLocal, finalRev := updateCalls, policyAsync, policyLocal, policyRev
		mu.Unlock()
		if calls != 1 {
			t.Fatalf("must abort before sending restore POST /api/logs when /healthz shows newer policy_revision; got %d POST calls", calls)
		}
		if !finalAsync || finalLocal || finalRev != 32 {
			t.Fatalf("newer operator policy must be preserved untouched: async=%t local=%t rev=%d", finalAsync, finalLocal, finalRev)
		}
	})

	t.Run("5_shared_endpoint_guard_blocks_mutation_without_opt_in", func(t *testing.T) {
		var policyPosts atomic.Int64
		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				policyPosts.Add(1)
				_ = json.NewEncoder(w).Encode(Record{"status": "ok"})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-shared-guard",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		outPath := filepath.Join(t.TempDir(), "r4_p1_shared_guard.jsonl")
		// Intentionally OMIT --allow-runtime-policy-mutation!
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P1_KEY",
			"--arms", "A,C",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected non-gated run to complete reporting non_comparable, got exit=%d stderr=%q", code, stderr.String())
		}
		if policyPosts.Load() != 0 {
			t.Fatalf("shared endpoint guard must prevent POST /api/logs mutation without --allow-runtime-policy-mutation, got %d calls", policyPosts.Load())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		if summary.ProxyE2E == nil || summary.ProxyE2E.RuntimePolicyMutationAllowed || !summary.ProxyE2E.PolicyMutationRefused {
			t.Fatalf("expected policy_mutation_refused=true & runtime_policy_mutation_allowed=false, got %+v", summary.ProxyE2E)
		}
		mC := summary.Arms["C"]
		if mC.Comparable || mC.ComparabilityStatus != "non_comparable" || !strings.Contains(mC.NonComparableReason, "--allow-runtime-policy-mutation") {
			t.Fatalf("expected Arm C non_comparable citing --allow-runtime-policy-mutation, got %+v", mC)
		}
	})
}

// TestR4_P2_08_ExperimentalConditionCacheIsolationAndStrictArmDComparability verifies:
//   - --isolate-arm-cache invokes POST /api/config {"action":"clear_cache"} and discloses cold_isolated.
//   - Omitting --isolate-arm-cache does not wipe cache and discloses warm_shared_cache.
//   - Arm D comparability strictly enforces ProxyMode == "active", verified balanced async policy,
//     and successful pre/post warmup drain boundaries.
func TestR4_P2_08_ExperimentalConditionCacheIsolationAndStrictArmDComparability(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R4_P208_KEY", "sk-r4-p208-key")

	t.Run("isolate_arm_cache_clears_cache_between_arms_for_cold_isolated", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync, policyLocal := true, true
		policyRev := uint64(1)
		clearCacheCalls := 0

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				if r.Method == http.MethodPost {
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if textValue(body["action"]) == "clear_cache" {
						mu.Lock()
						clearCacheCalls++
						mu.Unlock()
						_ = json.NewEncoder(w).Encode(Record{"status": "ok", "cleared_entries": 3, "cache_count": 0})
						return
					}
				}
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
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
				_ = json.NewEncoder(w).Encode(Record{"status": "ok", "instance_id": "mock-inst-cold", "policy_revision": rev, "proxy_speed": Record{"async_warmup": a, "local_fast_path": l}})
			case "/healthz":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "mock-inst-cold",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 3},
					"session_roi": Record{
						"compiler_input_tokens": 0, "compiler_output_tokens": 0,
						"validator_input_tokens": 0, "validator_output_tokens": 0,
						"compiler_total_tokens": 0, "pricing_configured": true,
					},
					"proxy_speed": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
				if reqID := r.URL.Query().Get("request_id"); reqID != "" {
					strat := "local_fast"
					compIn := 0
					if strings.HasPrefix(reqID, "req-c-") {
						strat = "llm_compile"
						compIn = 200
					}
					_ = json.NewEncoder(w).Encode(Record{
						"request_id": reqID, "found": true,
						"entry": Record{"request_id": reqID, "outcome": "adopted", "strategy": strat, "original_tokens": 500, "sent_tokens": 400},
						"operating_cost": Record{
							"compiler_input_tokens": compIn, "compiler_output_tokens": 0,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
							"compiler_cost_known": true, "validator_cost_known": true,
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				mu.Lock()
				isC := !policyAsync && !policyLocal
				mu.Unlock()
				if r.Header.Get("X-Babel-Bypass") == "true" {
					w.Header().Set("X-Babel-Status", "bypass")
					w.Header().Set("X-Babel-Request-Id", "req-a-1")
				} else if isC {
					w.Header().Set("X-Babel-Status", "adopted")
					w.Header().Set("X-Babel-Request-Id", "req-c-1")
				} else {
					w.Header().Set("X-Babel-Status", "local_fast")
					w.Header().Set("X-Babel-Request-Id", "req-d-1")
				}
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-cold",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--isolate-arm-cache",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P208_KEY",
			"--arms", "A,C,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", filepath.Join(t.TempDir(), "cold.jsonl"),
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("cold_isolated run failed exit=%d stderr=%q", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		if summary.ProxyE2E == nil || summary.ProxyE2E.ExperimentalCondition != ExperimentalConditionColdIsolated || !summary.ProxyE2E.CacheIsolatedBetweenArms {
			t.Fatalf("expected cold_isolated & cache_isolated_between_arms=true, got %+v", summary.ProxyE2E)
		}
		mu.Lock()
		cc := clearCacheCalls
		mu.Unlock()
		if cc != 2 {
			t.Fatalf("expected 2 clear_cache calls (before Arm C and before Arm D), got %d", cc)
		}
		if !summary.Arms["C"].Comparable || !summary.Arms["D"].Comparable {
			t.Fatalf("expected Arms C & D comparable in cold_isolated run, got C=%+v D=%+v", summary.Arms["C"], summary.Arms["D"])
		}
	})

	t.Run("arm_d_rejects_non_active_proxy_mode_non_async_policy_and_failed_drain", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			proxyMode   string
			asyncWarmup bool
			outstanding int64
			wantReason  string
		}{
			{name: "dry_run_mode", proxyMode: "dry_run", asyncWarmup: true, outstanding: 0, wantReason: `proxy_mode="dry_run", require active`},
			{name: "sync_only_policy", proxyMode: "active", asyncWarmup: false, outstanding: 0, wantReason: "async_warmup=false"},
			{name: "warmup_drain_timeout", proxyMode: "active", asyncWarmup: true, outstanding: 1, wantReason: "warmup drain failed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "balanced_main",
							"policy_revision":  1,
							"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
							"effective_policy": Record{"async_warmup": tc.asyncWarmup, "local_fast_path": true, "proxy_mode": tc.proxyMode},
						})
					case "/healthz":
						_ = json.NewEncoder(w).Encode(Record{
							"status":          "ok",
							"policy_revision": 1,
							"proxy_mode":      tc.proxyMode,
							"metrics":         Record{"requests_total": 1},
							"proxy_speed": Record{
								"async_warmup":       tc.asyncWarmup,
								"local_fast_path":    true,
								"proxy_mode":         tc.proxyMode,
								"warmup_outstanding": tc.outstanding,
							},
						})
					case "/api/ledger":
						_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
					default:
						w.Header().Set("X-Babel-Status", "adopted")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-strict-d",
							"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
							"usage":   Record{"prompt_tokens": 400, "completion_tokens": 20},
						})
					}
				}))
				defer mockProxy.Close()

				var stdout, stderr bytes.Buffer
				timeoutSec := "5"
				if tc.outstanding > 0 {
					timeoutSec = "0.2"
				}
				code := RunCLI([]string{
					"benchmark", "--live",
					"--mode", "proxy-e2e",
					"--endpoint", mockProxy.URL,
					"--profile", "balanced_main",
					"--consumer-endpoint", "http://127.0.0.1:9999",
					"--consumer-model", "mock-m",
					"--consumer-key-env", "TEST_R4_P208_KEY",
					"--arms", "D",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
					"--timeout", timeoutSec,
					"--output", filepath.Join(t.TempDir(), tc.name+".jsonl"),
				}, &stdout, &stderr)
				if code != 0 {
					t.Fatalf("%s run failed exit=%d stderr=%q", tc.name, code, stderr.String())
				}
				var summary BenchmarkRunSummary
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
					t.Fatalf("decode summary: %v", err)
				}
				mD := summary.Arms["D"]
				if mD.Comparable || mD.ComparabilityStatus != "non_comparable" || !strings.Contains(mD.NonComparableReason, tc.wantReason) {
					t.Fatalf("%s: expected Arm D non_comparable containing %q, got %+v", tc.name, tc.wantReason, mD)
				}
			})
		}
	})
}

// TestR4_P2_09_10_OperatingCostBasisAndObservedZeroPrice verifies:
//   - R4-P2-09: Offline runs report operating_cost_observed=false, operating_cost_basis="offline_simulated".
//   - R4-P2-10: An observed $0.00 cost for 20,000 input / 2,000 output compiler tokens is preserved
//     as $0.00 (NEVER overwritten with paid default benchmark rates), while an HTTP 200 ledger
//     response with unknown pricing sets operating_cost_observed=false (basis="mixed_estimate").
func TestR4_P2_09_10_OperatingCostBasisAndObservedZeroPrice(t *testing.T) {
	pricing := DefaultBenchmarkPricing() // compiler_in=$0.15/1M, compiler_out=$0.60/1M -> 20k/2k would be $0.0042 if overwritten!

	t.Run("unit_observed_zero_price_preserved_for_20k_in_2k_out", func(t *testing.T) {
		obsZero := BenchmarkArmObservation{
			Arm:                        "D",
			ArmName:                    "full_auto",
			OriginalTokens:             10000,
			EffectiveTokens:            7000,
			SavedTokens:                3000,
			CompilerInputTokens:        20000,
			CompilerOutputTokens:       2000,
			ObservedCompilerCostUSD:    0.0,
			ObservedCompilerCostKnown:  true,
			ObservedValidatorCostUSD:   0.0,
			ObservedValidatorCostKnown: true,
			OperatingCostObserved:      true,
			OperatingCostBasis:         OperatingCostBasisRequestLedger,
			Adopted:                    true,
			Grade:                      CaseArmGrade{TaskSuccess: true, FormatAccurate: true},
		}
		compUSD, valUSD := obsOperatingCostUSD(obsZero, pricing)
		if compUSD != 0.0 || valUSD != 0.0 {
			t.Fatalf("observed $0.00 local compiler cost MUST be preserved as $0.00, got comp=$%.6f val=$%.6f", compUSD, valUSD)
		}

		// Verify accumulator & summary also preserve $0.00!
		obsA := BenchmarkArmObservation{
			Arm: "A", ArmName: "raw_prompt",
			OriginalTokens: 10000, EffectiveTokens: 10000,
			ObservedCompilerCostKnown: true, ObservedValidatorCostKnown: true, OperatingCostObserved: true,
			Grade: CaseArmGrade{TaskSuccess: true, FormatAccurate: true},
		}
		rows := []BenchmarkCaseObservation{{
			CaseID: "zero-price-01", Scenario: "system_prompts",
			Arms: map[string]BenchmarkArmObservation{"A": obsA, "D": obsZero},
		}}
		gAcc := map[string]*armAccumulator{"A": newArmAccumulator("A"), "D": newArmAccumulator("D")}
		sAcc := map[string]map[string]*armAccumulator{"system_prompts": {"A": newArmAccumulator("A"), "D": newArmAccumulator("D")}}
		gAcc["A"].add(obsA)
		gAcc["D"].add(obsZero)
		sAcc["system_prompts"]["A"].add(obsA)
		sAcc["system_prompts"]["D"].add(obsZero)

		sum := buildBenchmarkSummary(
			"benchmark_live_proxy_e2e", BenchmarkModeProxyE2E, SemanticModeLiveUpstreamModel, true,
			"test", BenchmarkReviewSummary{DatasetVersion: BenchmarkDatasetVersion}, "o200k_base",
			pricing, []string{"A", "D"}, 1, 2, 0, 0.5, rows, gAcc, sAcc, map[string]int{"system_prompts": 1},
		)
		mD := sum.Arms["D"]
		if mD.CompilerInputTokens != 20000 || mD.CompilerOutputTokens != 2000 {
			t.Fatalf("expected 20,000 in / 2,000 out compiler tokens, got %d / %d", mD.CompilerInputTokens, mD.CompilerOutputTokens)
		}
		if mD.CompilerCostUSD != 0.0 || mD.ValidatorCostUSD != 0.0 {
			t.Fatalf("Arm D must preserve observed $0.00 compiler cost (NEVER paid default $0.0042), got comp=$%.6f val=$%.6f", mD.CompilerCostUSD, mD.ValidatorCostUSD)
		}
		// Upstream cost delta = (7000 - 10000) * $3/1M = -$0.009000; compiler cost = $0.00 -> net delta = -$0.009000!
		if mD.NetCostDeltaUSD != -0.009 || mD.NetSavingsUSD != 0.009 {
			t.Fatalf("expected net delta -$0.009000 with $0.00 local compiler, got delta=$%.6f saved=$%.6f", mD.NetCostDeltaUSD, mD.NetSavingsUSD)
		}

		// Contrast: unknown price (ObservedCompilerCostKnown=false) still falls back to benchmark pricing ($0.0042).
		obsUnknown := obsZero
		obsUnknown.ObservedCompilerCostKnown = false
		obsUnknown.OperatingCostObserved = false
		estComp, _ := obsOperatingCostUSD(obsUnknown, pricing)
		if roundUSD(estComp) != 0.0042 {
			t.Fatalf("unknown compiler price should fall back to benchmark rate $0.0042, got $%.6f", estComp)
		}
	})

	t.Run("live_ledger_distinguishes_known_zero_from_unknown_pricing", func(t *testing.T) {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			t.Fatal(err)
		}
		caseOne := cases[0]
		t.Setenv("TEST_R4_P210_KEY", "sk-r4-p210-key")

		for _, tc := range []struct {
			name            string
			costKnown       bool
			wantObserved    bool
			wantBasis       string
			wantCompilerUSD float64
		}{
			{name: "known_local_zero", costKnown: true, wantObserved: true, wantBasis: OperatingCostBasisRequestLedger, wantCompilerUSD: 0.0},
			{name: "unknown_pricing_200_ledger", costKnown: false, wantObserved: false, wantBasis: OperatingCostBasisMixedEstimate, wantCompilerUSD: 0.0042},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "local_ollama",
							"policy_revision":  1,
							"profiles":         Record{"local_ollama": Record{"name": "local_ollama", "strategy_preset": "balanced", "has_api_key": true}},
							"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
						})
					case "/healthz":
						_ = json.NewEncoder(w).Encode(Record{
							"status":          "ok",
							"instance_id":     "mock-inst-r4-p210",
							"policy_revision": 1,
							"proxy_mode":      "active",
							"metrics":         Record{"requests_total": 2},
							"session_roi": Record{
								"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
								"validator_input_tokens": 0, "validator_output_tokens": 0,
								"compiler_total_tokens": 22000, "pricing_configured": tc.costKnown,
								"compiler_cost_usd_exact": 0.0, "validator_cost_usd": 0.0,
							},
							"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
						})
					case "/api/ledger":
						if reqID := r.URL.Query().Get("request_id"); reqID != "" {
							if reqID == "req-a-1" {
								_ = json.NewEncoder(w).Encode(Record{
									"request_id": reqID, "found": true,
									"entry": Record{"request_id": reqID, "outcome": "bypass", "strategy": "bypass", "original_tokens": 10000, "sent_tokens": 10000},
									"operating_cost": Record{
										"compiler_input_tokens": 0, "compiler_output_tokens": 0,
										"validator_input_tokens": 0, "validator_output_tokens": 0,
										"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
										"compiler_cost_known": true, "validator_cost_known": true,
									},
								})
								return
							}
							_ = json.NewEncoder(w).Encode(Record{
								"request_id": reqID, "found": true,
								"entry": Record{"request_id": reqID, "outcome": "adopted", "strategy": "llm_compile", "original_tokens": 10000, "sent_tokens": 7000},
								"operating_cost": Record{
									"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
									"validator_input_tokens": 0, "validator_output_tokens": 0,
									"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
									"compiler_cost_known": tc.costKnown, "validator_cost_known": true,
								},
							})
							return
						}
						_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
					default:
						if r.Header.Get("X-Babel-Bypass") == "true" {
							w.Header().Set("X-Babel-Status", "bypass")
							w.Header().Set("X-Babel-Request-Id", "req-a-1")
							_ = json.NewEncoder(w).Encode(Record{
								"id":      "chatcmpl-a",
								"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
								"usage":   Record{"prompt_tokens": 10000, "completion_tokens": 20},
							})
							return
						}
						w.Header().Set("X-Babel-Status", "adopted")
						w.Header().Set("X-Babel-Request-Id", "req-d-1")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-d",
							"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
							"usage":   Record{"prompt_tokens": 7000, "completion_tokens": 20},
						})
					}
				}))
				defer mockProxy.Close()

				var stdout, stderr bytes.Buffer
				code := RunCLI([]string{
					"benchmark", "--live",
					"--mode", "proxy-e2e",
					"--endpoint", mockProxy.URL,
					"--profile", "local_ollama",
					"--consumer-endpoint", "http://127.0.0.1:9999",
					"--consumer-model", "mock-m",
					"--consumer-key-env", "TEST_R4_P210_KEY",
					"--arms", "A,D",
					"--case-id", caseOne.ID,
					"--max-requests", "10",
					"--output", filepath.Join(t.TempDir(), tc.name+".jsonl"),
				}, &stdout, &stderr)
				if code != 0 {
					t.Fatalf("%s failed exit=%d stderr=%q", tc.name, code, stderr.String())
				}
				var summary BenchmarkRunSummary
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
					t.Fatalf("decode summary: %v", err)
				}
				mD := summary.Arms["D"]
				if mD.OperatingCostObserved != tc.wantObserved || mD.OperatingCostBasis != tc.wantBasis {
					t.Fatalf("%s: Arm D observed=%t basis=%q, want observed=%t basis=%q", tc.name, mD.OperatingCostObserved, mD.OperatingCostBasis, tc.wantObserved, tc.wantBasis)
				}
				if tc.costKnown && mD.CompilerCostUSD != 0.0 {
					t.Fatalf("known $0.00 local model must retain CompilerCostUSD=$0.00, got $%.6f", mD.CompilerCostUSD)
				}
				if !tc.costKnown && !mD.GrossUpstreamSavingsOnly {
					t.Fatalf("unknown pricing must force GrossUpstreamSavingsOnly=true on live Arm D, got %+v", mD)
				}
			})
		}
	})
}

// TestR4_P2_11_AtomicWarmupOutstandingAndArmLevelResidualNoSmearing verifies:
//   - Warmup drain prefers atomic proxy_speed.warmup_outstanding over separate in_flight/queue_depth
//     (catching the dequeue->start gap where in_flight==0 && queue_depth==0 while warmup_outstanding==1).
//   - Per-request ledger lookup runs AFTER post-arm warmup drain so originating-RequestID warmup spend
//     is attributed directly to the triggering case.
//   - Unassignable session-delta residual spend stays strictly at ARM LEVEL (ArmResidualCompilerCostUSD)
//     and is NEVER smeared evenly across unrelated cases via resCompUSD / float64(n).
func TestR4_P2_11_AtomicWarmupOutstandingAndArmLevelResidualNoSmearing(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	picked := cases[:4]
	t.Setenv("TEST_R4_P211_KEY", "sk-r4-p211-key")

	var mu sync.Mutex
	var armDReqCount int
	warmupOutstanding := int64(0)
	var postDrainPolls atomic.Int64
	compInTot := int64(0)
	compCostTot := 0.0
	ledgerByReq := make(map[string]Record)

	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/config":
			_ = json.NewEncoder(w).Encode(Record{
				"active_profile":   "balanced_main",
				"policy_revision":  1,
				"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
				"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
			})
		case "/healthz":
			mu.Lock()
			out := warmupOutstanding
			if out > 0 {
				if postDrainPolls.Add(1) >= 2 {
					// Background warmup completes on poll 2:
					// - Case 1's originating-RequestID async warmup books $0.10 (100k in tokens) directly on req-d-1!
					// - Unrelated background activity books an extra $0.04 (40k in tokens) only in session delta!
					warmupOutstanding = 0
					out = 0
					compInTot += 140000
					compCostTot += 0.14
					ledgerByReq["req-d-1"] = Record{
						"request_id": "req-d-1", "found": true,
						"entry": Record{"request_id": "req-d-1", "outcome": "adopted", "strategy": "local_fast", "original_tokens": 1000, "sent_tokens": 700},
						"operating_cost": Record{
							"compiler_input_tokens": 100000, "compiler_output_tokens": 0,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.10, "validator_cost_usd": 0.0,
							"compiler_cost_known": true, "validator_cost_known": true,
							"cost_breakdown": Record{"async_warmup_usd": 0.10},
						},
						"model_calls": []Record{
							{"purpose": string(telemetry.PurposeProxyAsyncWarmup), "input_tokens": 100000, "output_tokens": 0, "cost_usd": 0.10, "pricing": Record{"configured": true, "compiler_pricing_configured": true}},
						},
					}
				}
			}
			cIn, cUSD := compInTot, compCostTot
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(Record{
				"status":          "ok",
				"instance_id":     "mock-inst-r4-p211",
				"policy_revision": 1,
				"proxy_mode":      "active",
				"metrics":         Record{"requests_total": 8},
				"session_roi": Record{
					"compiler_input_tokens":    cIn,
					"compiler_output_tokens":   0,
					"validator_input_tokens":   0,
					"validator_output_tokens":  0,
					"compiler_total_tokens":    cIn,
					"pricing_configured":       true,
					"compiler_cost_usd_exact":  cUSD,
					"validator_cost_usd":       0.0,
					"total_operating_cost_usd": cUSD,
				},
				"proxy_speed": Record{
					"async_warmup":    true,
					"local_fast_path": true,
					"proxy_mode":      "active",
					// Intentionally set in_flight=0 & queue_depth=0 while warmup_outstanding=out
					// to prove atomic warmup_outstanding is used instead of the racy pair!
					"warmup_outstanding": out,
					"warmup_in_flight":   0,
					"warmup_queue_depth": 0,
				},
			})
		case "/api/ledger":
			if reqID := r.URL.Query().Get("request_id"); reqID != "" {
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
			bodyBytes, _ := io.ReadAll(r.Body)
			matched := picked[0]
			for _, pc := range picked {
				if strings.Contains(string(bodyBytes), pc.Rubric.RequiredLiterals[0]) {
					matched = pc
					break
				}
			}
			if r.Header.Get("X-Babel-Bypass") == "true" {
				reqID := "req-a-" + matched.ID
				w.Header().Set("X-Babel-Status", "bypass")
				w.Header().Set("X-Babel-Request-Id", reqID)
				mu.Lock()
				ledgerByReq[reqID] = Record{
					"request_id": reqID, "found": true,
					"entry": Record{"request_id": reqID, "outcome": "bypass", "strategy": "bypass", "original_tokens": 1000, "sent_tokens": 1000},
					"operating_cost": Record{
						"compiler_input_tokens": 0, "compiler_output_tokens": 0,
						"validator_input_tokens": 0, "validator_output_tokens": 0,
						"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
						"compiler_cost_known": true, "validator_cost_known": true,
					},
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-a",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": matched.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 1000, "completion_tokens": 20},
				})
				return
			}
			mu.Lock()
			armDReqCount++
			n := armDReqCount
			reqID := fmt.Sprintf("req-d-%d", n)
			if n == 1 {
				warmupOutstanding = 1
			}
			ledgerByReq[reqID] = Record{
				"request_id": reqID, "found": true,
				"entry": Record{"request_id": reqID, "outcome": "adopted", "strategy": "local_fast", "original_tokens": 1000, "sent_tokens": 700},
				"operating_cost": Record{
					"compiler_input_tokens": 0, "compiler_output_tokens": 0,
					"validator_input_tokens": 0, "validator_output_tokens": 0,
					"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
					"compiler_cost_known": true, "validator_cost_known": true,
				},
			}
			mu.Unlock()
			w.Header().Set("X-Babel-Status", "local_fast")
			w.Header().Set("X-Babel-Request-Id", reqID)
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "chatcmpl-d",
				"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": matched.Rubric.ReferenceResponse}}},
				"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
			})
		}
	}))
	defer mockProxy.Close()

	outPath := filepath.Join(t.TempDir(), "r4_p211_arm_residual.jsonl")
	args := []string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--proxy-protocol", "openai",
		"--endpoint", mockProxy.URL,
		"--profile", "balanced_main",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R4_P211_KEY",
		"--arms", "A,D",
		"--max-requests", "20",
		"--output", outPath,
	}
	for _, pc := range picked {
		args = append(args, "--case-id", pc.ID)
	}
	var stdout, stderr bytes.Buffer
	if code := RunCLI(args, &stdout, &stderr); code != 0 {
		t.Fatalf("R4-P2-11 run failed exit=%d stderr=%q", code, stderr.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary.ProxyE2E == nil || summary.ProxyE2E.ArmContracts["D"].WarmupDrainMethod != "warmup_outstanding_atomic" {
		t.Fatalf("expected atomic warmup_outstanding_atomic drain method, got %+v", summary.ProxyE2E.ArmContracts["D"])
	}
	if postDrainPolls.Load() < 2 {
		t.Fatalf("expected warmup_outstanding drain to poll until 0 despite in_flight==0/queue_depth==0, got %d polls", postDrainPolls.Load())
	}

	// Verify JSONL per-case observations: Case 1 has $0.10 (originating request_id), Cases 2..4 have $0.00 (ZERO smearing!).
	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	caseCompCosts := make(map[string]float64)
	caseCompIn := make(map[string]int)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var row BenchmarkCaseObservation
		if err := json.Unmarshal(sc.Bytes(), &row); err == nil && row.RecordType == "observation" {
			dObs := row.Arms["D"]
			caseCompCosts[row.CaseID] = dObs.ObservedCompilerCostUSD
			caseCompIn[row.CaseID] = dObs.CompilerInputTokens
		}
	}
	if caseCompCosts[picked[0].ID] != 0.10 || caseCompIn[picked[0].ID] != 100000 {
		t.Fatalf("Case 1 expected originating-RequestID warmup $0.10 / 100000 tok, got $%.6f / %d", caseCompCosts[picked[0].ID], caseCompIn[picked[0].ID])
	}
	for i := 1; i < len(picked); i++ {
		if caseCompCosts[picked[i].ID] != 0.0 || caseCompIn[picked[i].ID] != 0 {
			t.Fatalf("Case %d MUST NOT receive smeared residual spend, got $%.6f / %d tok", i+1, caseCompCosts[picked[i].ID], caseCompIn[picked[i].ID])
		}
	}

	// Verify Arm D arm-level totals include $0.10 attributed + $0.04 arm-level residual = $0.14!
	mD := summary.Arms["D"]
	if mD.ArmResidualCompilerCostUSD != 0.04 || mD.ArmResidualCompilerInputTokens != 40000 || mD.ArmResidualCostDisclosure == "" {
		t.Fatalf("expected arm-level residual $0.04 / 40000 tok with disclosure, got %+v", mD)
	}
	if mD.CompilerCostUSD != 0.14 || mD.CompilerInputTokens != 140000 {
		t.Fatalf("expected Arm D total compiler cost $0.14 / 140000 tok, got $%.6f / %d", mD.CompilerCostUSD, mD.CompilerInputTokens)
	}
	if summary.PairedAD == nil || summary.PairedAD.ArmResidualOperatingCostUSD != 0.04 {
		t.Fatalf("expected PairedAD arm_residual_operating_cost_usd=$0.04, got %+v", summary.PairedAD)
	}
}

// TestR4_P2_12_PartialSSEErrorsAndFailedLedgerOutcomes verifies:
//   - Partial valid delta text followed by an in-band SSE error frame is classified as an error
//     across ALL 3 streaming protocols (OpenAI Chat, OpenAI Responses, Anthropic) + malformed JSON.
//   - Correlated ledger entries with outcome "upstream_error" or "canceled" are rejected as
//     infrastructure errors and excluded from completed pairs.
func TestR4_P2_12_PartialSSEErrorsAndFailedLedgerOutcomes(t *testing.T) {
	t.Run("unit_partial_delta_followed_by_error_across_all_3_protocols", func(t *testing.T) {
		tests := []struct {
			name    string
			proto   string
			sse     string
			wantErr string
		}{
			{
				name:  "openai_chat_partial_then_error",
				proto: "openai",
				sse: strings.Join([]string{
					`data: {"id":"cmpl-1","choices":[{"index":0,"delta":{"role":"assistant","content":"Partial valid answer "}}]}`,
					``,
					`data: {"error":{"message":"upstream mid-stream reset","type":"server_error"}}`,
					``,
					``,
				}, "\n"),
				wantErr: "sse_openai_error",
			},
			{
				name:  "openai_responses_partial_then_response_failed",
				proto: "responses",
				sse: strings.Join([]string{
					`event: response.output_text.delta`,
					`data: {"type":"response.output_text.delta","delta":"Partial response text"}`,
					``,
					`event: response.failed`,
					`data: {"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":"server_error"}}}`,
					``,
					``,
				}, "\n"),
				wantErr: "sse_response_failed",
			},
			{
				name:  "openai_responses_partial_then_response_incomplete",
				proto: "responses",
				sse: strings.Join([]string{
					`event: response.output_text.delta`,
					`data: {"type":"response.output_text.delta","delta":"Truncated text"}`,
					``,
					`event: response.incomplete`,
					`data: {"type":"response.incomplete","response":{"id":"resp-2","status":"incomplete"}}`,
					``,
					``,
				}, "\n"),
				wantErr: "sse_response_incomplete",
			},
			{
				name:  "anthropic_partial_then_error_event",
				proto: "anthropic",
				sse: strings.Join([]string{
					`event: message_start`,
					`data: {"type":"message_start","message":{"id":"msg-1","usage":{"input_tokens":100,"output_tokens":1}}}`,
					``,
					`event: content_block_delta`,
					`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Partial Anthropic output"}}`,
					``,
					`event: error`,
					`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
					``,
					``,
				}, "\n"),
				wantErr: "sse_anthropic_error",
			},
			{
				name:  "openai_partial_then_corrupt_json_frame",
				proto: "openai",
				sse: strings.Join([]string{
					`data: {"id":"cmpl-2","choices":[{"index":0,"delta":{"content":"Partial before corruption"}}]}`,
					``,
					`data: {"choices":[broken_json`,
					``,
					``,
				}, "\n"),
				wantErr: "sse_invalid_json",
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				parsed := parseProxyE2ESSE(tc.proto, []byte(tc.sse))
				if parsed.parseErr != tc.wantErr {
					t.Fatalf("%s: expected parseErr=%q despite partial text %q, got %q", tc.name, tc.wantErr, parsed.text, parsed.parseErr)
				}
			})
		}
	})

	t.Run("live_proxy_e2e_excludes_partial_sse_errors_and_failed_ledger_outcomes", func(t *testing.T) {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			t.Fatal(err)
		}
		// Pick 4 cases: 1 openai, 1 anthropic, 1 responses, plus 1 extra for ledger upstream_error!
		var picked []BenchmarkCase
		wantProtos := map[string]bool{"openai": true, "anthropic": true, "responses": true}
		for _, c := range cases {
			if wantProtos[c.Protocol] {
				picked = append(picked, c)
				delete(wantProtos, c.Protocol)
			}
		}
		for _, c := range cases {
			if c.Protocol == "openai" && c.ID != picked[0].ID {
				picked = append(picked, c)
				break
			}
		}
		if len(picked) != 4 {
			t.Fatalf("expected 4 picked cases, got %d", len(picked))
		}
		t.Setenv("TEST_R4_P212_KEY", "sk-r4-p212-key")

		var mu sync.Mutex
		ledgerByReq := make(map[string]Record)
		armDCase4ReqID := ""

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/config":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 8},
					"proxy_speed":     Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
				w.Header().Set("Content-Type", "application/json")
				if reqID := r.URL.Query().Get("request_id"); reqID != "" {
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
				bodyBytes, _ := io.ReadAll(r.Body)
				matchedIdx := 0
				for i, pc := range picked {
					if strings.Contains(string(bodyBytes), pc.Rubric.RequiredLiterals[0]) {
						matchedIdx = i
						break
					}
				}
				matched := picked[matchedIdx]
				bypass := r.Header.Get("X-Babel-Bypass") == "true"
				proto := "openai"
				if strings.HasSuffix(r.URL.Path, "/messages") {
					proto = "anthropic"
				} else if strings.HasSuffix(r.URL.Path, "/responses") {
					proto = "responses"
				}

				if bypass {
					reqID := fmt.Sprintf("req-a-%d", matchedIdx)
					mu.Lock()
					ledgerByReq[reqID] = Record{
						"request_id": reqID, "found": true,
						"entry": Record{"request_id": reqID, "outcome": "bypass", "strategy": "bypass"},
						"operating_cost": Record{"compiler_cost_known": true, "validator_cost_known": true},
					}
					mu.Unlock()
					w.Header().Set("X-Babel-Status", "bypass")
					w.Header().Set("X-Babel-Request-Id", reqID)
					w.Header().Set("Content-Type", "text/event-stream")
					switch proto {
					case "anthropic":
						fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", mustMarshalJSON(Record{"type": "message_start", "message": Record{"usage": Record{"input_tokens": 500}}}))
						fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "content_block_delta", "index": 0, "delta": Record{"type": "text_delta", "text": matched.Rubric.ReferenceResponse}}))
						fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
					case "responses":
						fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "response.output_text.delta", "delta": matched.Rubric.ReferenceResponse}))
						fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", mustMarshalJSON(Record{"type": "response.completed", "response": Record{"status": "completed", "usage": Record{"input_tokens": 500, "output_tokens": 20}}}))
					default:
						fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{{"delta": Record{"content": matched.Rubric.ReferenceResponse}}}}))
						fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{}, "usage": Record{"prompt_tokens": 500, "completion_tokens": 20}}))
						fmt.Fprintf(w, "data: [DONE]\n\n")
					}
					return
				}

				// Arm D:
				// - Cases 0, 1, 2: return partial valid text delta followed by in-band SSE error frame!
				// - Case 3: return clean HTTP 200 SSE stream, BUT correlated ledger outcome is "upstream_error"!
				reqID := fmt.Sprintf("req-d-%d", matchedIdx)
				w.Header().Set("X-Babel-Status", "adopted")
				w.Header().Set("X-Babel-Request-Id", reqID)
				w.Header().Set("Content-Type", "text/event-stream")
				if matchedIdx == 3 {
					mu.Lock()
					armDCase4ReqID = reqID
					ledgerByReq[reqID] = Record{
						"request_id": reqID, "found": true,
						"entry":          Record{"request_id": reqID, "outcome": "upstream_error", "strategy": "local_fast"},
						"operating_cost": Record{"compiler_cost_known": true, "validator_cost_known": true},
					}
					mu.Unlock()
					fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{{"delta": Record{"content": matched.Rubric.ReferenceResponse}}}}))
					fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{}, "usage": Record{"prompt_tokens": 400, "completion_tokens": 20}}))
					fmt.Fprintf(w, "data: [DONE]\n\n")
					return
				}
				switch proto {
				case "anthropic":
					fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "content_block_delta", "index": 0, "delta": Record{"type": "text_delta", "text": matched.Rubric.ReferenceResponse}}))
					fmt.Fprintf(w, "event: error\ndata: %s\n\n", mustMarshalJSON(Record{"type": "error", "error": Record{"type": "api_error", "message": "stream aborted"}}))
				case "responses":
					fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "response.output_text.delta", "delta": matched.Rubric.ReferenceResponse}))
					fmt.Fprintf(w, "event: response.failed\ndata: %s\n\n", mustMarshalJSON(Record{"type": "response.failed", "response": Record{"status": "failed"}}))
				default:
					fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{{"delta": Record{"content": matched.Rubric.ReferenceResponse}}}}))
					fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"error": Record{"message": "mid-stream error", "type": "server_error"}}))
				}
			}
		}))
		defer mockProxy.Close()

		outPath := filepath.Join(t.TempDir(), "r4_p212_sse_err.jsonl")
		args := []string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--stream",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R4_P212_KEY",
			"--arms", "A,D",
			"--max-requests", "20",
			"--output", outPath,
		}
		for _, pc := range picked {
			args = append(args, "--case-id", pc.ID)
		}
		var stdout, stderr bytes.Buffer
		code := RunCLI(args, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("expected live CLI exit code 2 when SSE errors & ledger upstream_error occur, got %d (stderr=%q)", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		if armDCase4ReqID == "" {
			t.Fatalf("case 4 did not hit Arm D")
		}
		mD := summary.Arms["D"]
		if mD.CompletedOKCases != 0 || mD.InfrastructureErrorCases != 4 {
			t.Fatalf("ALL 4 Arm D cases (3 partial SSE errors + 1 ledger upstream_error) must be rejected as infrastructure errors, got completed=%d infra_err=%d", mD.CompletedOKCases, mD.InfrastructureErrorCases)
		}
		if summary.PairedAD == nil || summary.PairedAD.PairedCases != 0 || summary.PairedAD.InfrastructureErrorCases != 4 {
			t.Fatalf("PairedAD must exclude all 4 failed Arm D cases, got %+v", summary.PairedAD)
		}
	})
}

// TestR4_P2_15_WorkloadVsManagementHTTPAccounting verifies:
//   - Benchmark summary and proxy_e2e report separate workload_http_requests,
//     management_http_requests, and total_http_requests matching real server traffic.
//   - --max-requests enforces the workload HTTP request budget and CLI help clarifies its scope.
func TestR4_P2_15_WorkloadVsManagementHTTPAccounting(t *testing.T) {
	// 1. Verify CLI help text clarifies --max-requests as workload HTTP request budget.
	var helpOut, helpErr bytes.Buffer
	if code := RunCLI([]string{"benchmark", "-h"}, &helpOut, &helpErr); code != 0 {
		t.Fatalf("benchmark -h exited %d", code)
	}
	if !strings.Contains(helpErr.String(), "workload HTTP request budget") {
		t.Fatalf("benchmark -h must clarify --max-requests as workload HTTP request budget, got:\n%s", helpErr.String())
	}

	// 2. Live proxy-e2e run counting actual workload vs management HTTP hits on the server.
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	picked := cases[:2]
	t.Setenv("TEST_R4_P215_KEY", "sk-r4-p215-key")

	var serverWorkloadHits, serverMgmtHits atomic.Int64
	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/config":
			serverMgmtHits.Add(1)
			_ = json.NewEncoder(w).Encode(Record{
				"active_profile":   "balanced_main",
				"policy_revision":  1,
				"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
				"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
			})
		case "/healthz":
			serverMgmtHits.Add(1)
			_ = json.NewEncoder(w).Encode(Record{
				"status":          "ok",
				"policy_revision": 1,
				"proxy_mode":      "active",
				"metrics":         Record{"requests_total": 4},
				"proxy_speed":     Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
			})
		case "/api/ledger":
			serverMgmtHits.Add(1)
			if reqID := r.URL.Query().Get("request_id"); reqID != "" {
				_ = json.NewEncoder(w).Encode(Record{
					"request_id": reqID, "found": true,
					"entry":          Record{"request_id": reqID, "outcome": "adopted", "strategy": "local_fast"},
					"operating_cost": Record{"compiler_cost_known": true, "validator_cost_known": true},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
		default:
			serverWorkloadHits.Add(1)
			reqID := fmt.Sprintf("req-acct-%d", serverWorkloadHits.Load())
			if r.Header.Get("X-Babel-Bypass") == "true" {
				w.Header().Set("X-Babel-Status", "bypass")
			} else {
				w.Header().Set("X-Babel-Status", "adopted")
			}
			w.Header().Set("X-Babel-Request-Id", reqID)
			_ = json.NewEncoder(w).Encode(Record{
				"id":      "chatcmpl-acct",
				"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": picked[0].Rubric.ReferenceResponse}}},
				"usage":   Record{"prompt_tokens": 500, "completion_tokens": 20},
			})
		}
	}))
	defer mockProxy.Close()

	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"benchmark", "--live",
		"--mode", "proxy-e2e",
		"--proxy-protocol", "openai",
		"--endpoint", mockProxy.URL,
		"--profile", "balanced_main",
		"--consumer-endpoint", "http://127.0.0.1:9999",
		"--consumer-model", "mock-m",
		"--consumer-key-env", "TEST_R4_P215_KEY",
		"--arms", "A,D",
		"--case-id", picked[0].ID,
		"--case-id", picked[1].ID,
		"--max-requests", "3", // caps workload at 3 (leaving 1 skipped), while management polls are counted separately!
		"--output", filepath.Join(t.TempDir(), "r4_p215.jsonl"),
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("R4-P2-15 run failed exit=%d stderr=%q", code, stderr.String())
	}
	var summary BenchmarkRunSummary
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary.WorkloadHTTPRequests != 3 || serverWorkloadHits.Load() != 3 || summary.SkippedByBudget != 1 {
		t.Fatalf("workload budget mismatch: summary.workload=%d server=%d skipped=%d (want 3/3/1)",
			summary.WorkloadHTTPRequests, serverWorkloadHits.Load(), summary.SkippedByBudget)
	}
	if summary.ManagementHTTPRequests != serverMgmtHits.Load() || summary.ManagementHTTPRequests <= 0 {
		t.Fatalf("management HTTP accounting mismatch: summary.mgmt=%d server=%d", summary.ManagementHTTPRequests, serverMgmtHits.Load())
	}
	if summary.TotalHTTPRequests != summary.WorkloadHTTPRequests+summary.ManagementHTTPRequests {
		t.Fatalf("total_http_requests=%d != workload(%d)+mgmt(%d)", summary.TotalHTTPRequests, summary.WorkloadHTTPRequests, summary.ManagementHTTPRequests)
	}
	if summary.ProxyE2E == nil || summary.ProxyE2E.WorkloadHTTPRequests != 3 || summary.ProxyE2E.ManagementHTTPRequests != serverMgmtHits.Load() || summary.ProxyE2E.TotalHTTPRequests != summary.TotalHTTPRequests {
		t.Fatalf("proxy_e2e HTTP accounting mismatch: %+v", summary.ProxyE2E)
	}
}
