package evalrun

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TestR6_P1_01_CrossInstanceCASAndMandatoryReceiptInstanceID verifies all Round 6 P1
// eval-harness protections (R6-P1-01):
//  1. Every update_policy mutation and restore request transmits expected_instance_id
//     alongside expected_policy_revision; backend restart between /healthz and CAS POST
//     (even with an identical policy_revision) is rejected via HTTP 409 instance_id_mismatch
//     without mutating the replacement instance.
//  2. HTTP 200 mutation and restore receipts that omit instance_id or return a mismatched
//     instance_id are treated as indeterminate failures (never silently accepted).
//  3. A /healthz response omitting either async_warmup or local_fast_path refuses mutation.
func TestR6_P1_01_CrossInstanceCASAndMandatoryReceiptInstanceID(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R6_P1_KEY", "sk-r6-p1-policy-key")

	t.Run("1a_restart_between_pre_arm_healthz_and_mutation_post_same_revision_rejected_409", func(t *testing.T) {
		var mu sync.Mutex
		instanceID := "inst-r6-before-mut"
		policyAsync := true
		policyLocal := true
		policyRev := uint64(7)
		var postCalls int
		var workloadCalls int
		var gotExpInst string
		var gotExpRev uint64
		restartedBeforeMut := false
		replacementMutated := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      id,
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     id,
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 1},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				postCalls++
				// Simulate TOCTOU backend restart right between pre-arm /healthz and mutation POST,
				// landing on a replacement instance with the IDENTICAL policy_revision (7)!
				if !restartedBeforeMut {
					restartedBeforeMut = true
					instanceID = "inst-r6-replacement"
					policyAsync = true
					policyLocal = false
					policyRev = 7
				}
				expInst := strings.TrimSpace(textValue(patch["expected_instance_id"]))
				expRev, _ := integer(patch["expected_policy_revision"])
				gotExpInst = expInst
				gotExpRev = uint64(expRev)
				if expInst != instanceID {
					curInst, curRev := instanceID, policyRev
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(Record{
						"error":                "instance_id_mismatch",
						"detail":               "backend instance changed before CAS mutation",
						"expected_instance_id": expInst,
						"instance_id":          curInst,
						"policy_revision":      curRev,
					})
					return
				}
				// Should never be reached when expected_instance_id is sent!
				replacementMutated = true
				policyRev++
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     id,
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				mu.Lock()
				workloadCalls++
				mu.Unlock()
				http.Error(w, `{"error":"should_not_execute_workload_after_409"}`, http.StatusInternalServerError)
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--allow-runtime-policy-mutation",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R6_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", filepath.Join(t.TempDir(), "r6_p1_mut_409.jsonl"),
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit on cross-instance 409 instance_id_mismatch, got exit 0")
		}
		if !strings.Contains(stderr.String(), "instance_id_mismatch") {
			t.Fatalf("expected instance_id_mismatch in stderr, got %q", stderr.String())
		}
		mu.Lock()
		calls, wCalls, expI, expR, mutated, finalA, finalL, finalRev := postCalls, workloadCalls, gotExpInst, gotExpRev, replacementMutated, policyAsync, policyLocal, policyRev
		mu.Unlock()
		if expI != "inst-r6-before-mut" || expR != 7 {
			t.Fatalf("CAS mutation POST must carry expected_instance_id=%q and expected_policy_revision=7, got %q / %d", "inst-r6-before-mut", expI, expR)
		}
		if calls != 1 || wCalls != 0 || mutated {
			t.Fatalf("replacement instance must never be mutated or executed against: postCalls=%d workloadCalls=%d mutated=%t", calls, wCalls, mutated)
		}
		if !finalA || finalL || finalRev != 7 {
			t.Fatalf("replacement instance state must remain untouched (true, false, rev 7), got (%t, %t, rev %d)", finalA, finalL, finalRev)
		}
	})

	t.Run("1b_restart_between_final_healthz_and_restore_post_same_revision_rejected_409", func(t *testing.T) {
		var mu sync.Mutex
		instanceID := "inst-r6-orig"
		policyAsync := true
		policyLocal := true
		policyRev := uint64(7)
		var postCalls int
		var seenExpInsts []string
		var seenExpRevs []uint64
		replacementMutated := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      id,
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     id,
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 2},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				postCalls++
				callNum := postCalls
				// On call #2 (restore POST), simulate backend restart AFTER the final pre-restore /healthz
				// completed, landing on a new instance with the EXACT SAME policy_revision (8)!
				if callNum == 2 {
					instanceID = "inst-r6-restarted-before-restore"
					policyAsync = true
					policyLocal = false
					policyRev = 8
				}
				expInst := strings.TrimSpace(textValue(patch["expected_instance_id"]))
				expRev, _ := integer(patch["expected_policy_revision"])
				seenExpInsts = append(seenExpInsts, expInst)
				seenExpRevs = append(seenExpRevs, uint64(expRev))
				if expInst != instanceID {
					curInst, curRev := instanceID, policyRev
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(Record{
						"error":                "instance_id_mismatch",
						"detail":               "backend instance changed before CAS restore",
						"expected_instance_id": expInst,
						"instance_id":          curInst,
						"policy_revision":      curRev,
					})
					return
				}
				if callNum == 2 {
					replacementMutated = true
				}
				if v, ok := patch["async_warmup"].(bool); ok {
					policyAsync = v
				}
				if v, ok := patch["local_fast_path"].(bool); ok {
					policyLocal = v
				}
				policyRev++
				id, a, l, rev := instanceID, policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     id,
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-r6-restore-409",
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
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R6_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", filepath.Join(t.TempDir(), "r6_p1_restore_409.jsonl"),
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit when restore hits 409 instance_id_mismatch, got exit 0")
		}
		if !strings.Contains(stderr.String(), "instance_id_mismatch") {
			t.Fatalf("expected instance_id_mismatch in stderr, got %q", stderr.String())
		}
		mu.Lock()
		insts := append([]string(nil), seenExpInsts...)
		revs := append([]uint64(nil), seenExpRevs...)
		mutated, finalA, finalL, finalRev := replacementMutated, policyAsync, policyLocal, policyRev
		mu.Unlock()
		if len(insts) != 2 || insts[0] != "inst-r6-orig" || insts[1] != "inst-r6-orig" {
			t.Fatalf("both mutation and restore CAS POSTs must carry expected_instance_id=%q, got %v", "inst-r6-orig", insts)
		}
		if len(revs) != 2 || revs[0] != 7 || revs[1] != 8 {
			t.Fatalf("expected CAS revision sequence [7 8], got %v", revs)
		}
		if mutated || !finalA || finalL || finalRev != 8 {
			t.Fatalf("replacement instance must remain untouched after 409 restore rejection: mutated=%t async=%t local=%t rev=%d", mutated, finalA, finalL, finalRev)
		}
	})

	t.Run("2_http200_receipt_omitting_or_mismatching_instance_id_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			omitOnCall  int
			wrongOnCall int
			wantErrSub  string
			wantPosts   int
		}{
			{
				name:       "mutation_receipt_omits_instance_id",
				omitOnCall: 1,
				wantErrSub: "missing nonempty instance_id",
				wantPosts:  1,
			},
			{
				name:        "mutation_receipt_mismatched_instance_id",
				wrongOnCall: 1,
				wantErrSub:  "instance_id mismatch",
				wantPosts:   1,
			},
			{
				name:       "restore_receipt_omits_instance_id",
				omitOnCall: 2,
				wantErrSub: "missing nonempty instance_id",
				wantPosts:  2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				policyAsync := true
				policyLocal := true
				policyRev := uint64(30)
				postCalls := 0

				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						mu.Lock()
						a, l, rev := policyAsync, policyLocal, policyRev
						mu.Unlock()
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "balanced_main",
							"instance_id":      "inst-r6-receipt",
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
							"instance_id":     "inst-r6-receipt",
							"policy_revision": rev,
							"proxy_mode":      "active",
							"metrics":         Record{"requests_total": 1},
							"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
						})
					case "/api/logs":
						var patch map[string]any
						_ = json.NewDecoder(r.Body).Decode(&patch)
						mu.Lock()
						postCalls++
						callNum := postCalls
						if v, ok := patch["async_warmup"].(bool); ok {
							policyAsync = v
						}
						if v, ok := patch["local_fast_path"].(bool); ok {
							policyLocal = v
						}
						policyRev++
						a, l, rev := policyAsync, policyLocal, policyRev
						mu.Unlock()
						respRec := Record{
							"status":          "ok",
							"policy_revision": rev,
							"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
						}
						switch {
						case callNum == tc.omitOnCall:
							// Intentionally omit instance_id from HTTP 200 receipt!
						case callNum == tc.wrongOnCall:
							respRec["instance_id"] = "inst-r6-other-server"
						default:
							respRec["instance_id"] = "inst-r6-receipt"
						}
						_ = json.NewEncoder(w).Encode(respRec)
					case "/api/ledger":
						_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
					default:
						w.Header().Set("X-Babel-Status", "adopted")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-receipt",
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
					"--endpoint", mockProxy.URL,
					"--profile", "balanced_main",
					"--consumer-endpoint", "http://127.0.0.1:9999",
					"--consumer-model", "mock-m",
					"--consumer-key-env", "TEST_R6_P1_KEY",
					"--arms", "C",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
					"--output", filepath.Join(t.TempDir(), tc.name+".jsonl"),
				}, &stdout, &stderr)
				if code == 0 {
					t.Fatalf("%s: expected non-zero exit when HTTP 200 receipt has invalid instance_id, got exit 0", tc.name)
				}
				errText := stderr.String()
				if !strings.Contains(errText, "indeterminate") || !strings.Contains(errText, tc.wantErrSub) {
					t.Fatalf("%s: expected indeterminate error citing %q, got %q", tc.name, tc.wantErrSub, errText)
				}
				mu.Lock()
				calls := postCalls
				mu.Unlock()
				if calls != tc.wantPosts {
					t.Fatalf("%s: expected %d POST /api/logs calls (no blind restore), got %d", tc.name, tc.wantPosts, calls)
				}
			})
		}
	})

	t.Run("3_healthz_omitting_one_required_policy_value_refuses_mutation", func(t *testing.T) {
		for _, omittedField := range []string{"local_fast_path", "async_warmup"} {
			t.Run("omit_"+omittedField, func(t *testing.T) {
				var policyPosts atomic.Int64
				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "balanced_main",
							"instance_id":      "inst-r6-partial-pol",
							"policy_revision":  5,
							"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
							"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
						})
					case "/healthz":
						ps := Record{"proxy_mode": "active", "warmup_outstanding": 0}
						if omittedField != "async_warmup" {
							ps["async_warmup"] = true
						}
						if omittedField != "local_fast_path" {
							ps["local_fast_path"] = true
						}
						_ = json.NewEncoder(w).Encode(Record{
							"status":          "ok",
							"instance_id":     "inst-r6-partial-pol",
							"policy_revision": 5,
							"proxy_mode":      "active",
							"metrics":         Record{"requests_total": 1},
							"proxy_speed":     ps,
						})
					case "/api/logs":
						policyPosts.Add(1)
						_ = json.NewEncoder(w).Encode(Record{"status": "ok"})
					case "/api/ledger":
						_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
					default:
						w.Header().Set("X-Babel-Status", "adopted")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-partial-pol",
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
					"--endpoint", mockProxy.URL,
					"--profile", "balanced_main",
					"--consumer-endpoint", "http://127.0.0.1:9999",
					"--consumer-model", "mock-m",
					"--consumer-key-env", "TEST_R6_P1_KEY",
					"--arms", "C",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
					"--output", filepath.Join(t.TempDir(), "omit_"+omittedField+".jsonl"),
				}, &stdout, &stderr)
				if code != 0 {
					t.Fatalf("omit_%s: expected clean refusal exit 0, got %d stderr=%q", omittedField, code, stderr.String())
				}
				if policyPosts.Load() != 0 {
					t.Fatalf("omit_%s: MUST NOT mutate runtime policy when /healthz omits %s, got %d POST calls", omittedField, omittedField, policyPosts.Load())
				}
				var summary BenchmarkRunSummary
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
					t.Fatalf("decode summary: %v", err)
				}
				if summary.ProxyE2E == nil || !summary.ProxyE2E.PolicyMutationRefused {
					t.Fatalf("omit_%s: expected policy_mutation_refused=true, got %+v", omittedField, summary.ProxyE2E)
				}
				if summary.Arms["C"].Comparable {
					t.Fatalf("omit_%s: expected Arm C non_comparable, got %+v", omittedField, summary.Arms["C"])
				}
			})
		}
	})
}

// TestR6_P2_04_NonMutatingSessionDeltaInstanceContinuityGuard verifies:
//   - When the backend restarts mid-arm during a non-mutating benchmark arm (before != after instance_id),
//     session-delta accounting is rejected (operating_cost_observed=false, operating_cost_basis="unavailable",
//     clear operating_cost_note, arm marked non_comparable, and negative/clamped post-restart deltas excluded).
//   - Missing instance_id or regressing cumulative session counters likewise reject session-delta accounting.
//   - R6 backend pricing_basis="partial_unknown" / operating_cost_complete=false is never accepted as observed.
func TestR6_P2_04_NonMutatingSessionDeltaInstanceContinuityGuard(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R6_P204_KEY", "sk-r6-p204-key")

	t.Run("mid_arm_restart_rejects_non_mutating_session_delta", func(t *testing.T) {
		var mu sync.Mutex
		instanceID := "inst-r6-session-A"
		compIn := int64(100000)
		compUSD := 0.10
		restartedDuringArmD := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				id := instanceID
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      id,
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true, "compiler_input_usd_per_1m": 1.0, "compiler_output_usd_per_1m": 1.0, "consumer_input_usd_per_1m": 3.0}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				id, cIn, cUSD := instanceID, compIn, compUSD
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     id,
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 4},
					"session_roi": Record{
						"compiler_input_tokens":       cIn,
						"compiler_output_tokens":      0,
						"validator_input_tokens":      0,
						"validator_output_tokens":     0,
						"compiler_total_tokens":       cIn,
						"pricing_configured":          true,
						"compiler_pricing_configured": true,
						"consumer_pricing_configured": true,
						"operating_cost_complete":     true,
						"compiler_cost_usd_exact":     cUSD,
						"validator_cost_usd":          0.0,
						"total_operating_cost_usd":    cUSD,
					},
					"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
				// Simulate session-delta-only path (no per-request ledger correlation).
				if r.URL.Query().Get("request_id") != "" {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				if r.Header.Get("X-Babel-Bypass") == "true" {
					w.Header().Set("X-Babel-Status", "bypass")
					_ = json.NewEncoder(w).Encode(Record{
						"id":      "chatcmpl-a",
						"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
						"usage":   Record{"prompt_tokens": 1000, "completion_tokens": 20},
					})
					return
				}
				// Non-mutating Arm D: simulate backend restart mid-arm!
				// Instance A had 100,000 compiler tokens ($0.10); replacement Instance B starts fresh with 10,000 ($0.01).
				mu.Lock()
				if !restartedDuringArmD {
					restartedDuringArmD = true
					instanceID = "inst-r6-session-B"
					compIn = 10000
					compUSD = 0.01
				}
				mu.Unlock()
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-d",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R6_P204_KEY",
			"--arms", "A,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", filepath.Join(t.TempDir(), "r6_p204_restart.jsonl"),
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected non-gated run to complete with unobserved/non_comparable Arm D, got exit=%d stderr=%q", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		mD := summary.Arms["D"]
		if mD.OperatingCostObserved || mD.OperatingCostBasis != OperatingCostBasisUnavailable || !mD.GrossUpstreamSavingsOnly {
			t.Fatalf("mid-arm restart MUST reject session-delta accounting on Arm D, got observed=%t basis=%q gross_only=%t",
				mD.OperatingCostObserved, mD.OperatingCostBasis, mD.GrossUpstreamSavingsOnly)
		}
		if mD.NetSavingsUSD != 0 || mD.NetCostDeltaUSD != 0 || mD.ArmResidualCompilerCostUSD != 0 {
			t.Fatalf("corrupted post-restart delta MUST NOT produce net savings or residual cost: %+v", mD)
		}
		if mD.Comparable || !strings.Contains(mD.NonComparableReason, "instance_id changed mid-arm") {
			t.Fatalf("Arm D must be marked non_comparable after mid-arm restart, got comparable=%t reason=%q", mD.Comparable, mD.NonComparableReason)
		}
		if summary.ProxyE2E == nil {
			t.Fatal("missing proxy_e2e summary")
		}
		cD := summary.ProxyE2E.ArmContracts["D"]
		if cD.OperatingCostSource != "session_delta_instance_restarted" ||
			!strings.Contains(cD.OperatingCostNote, "inst-r6-session-A") ||
			!strings.Contains(cD.OperatingCostNote, "inst-r6-session-B") {
			t.Fatalf("expected clear session_delta_instance_restarted source & note citing both instance IDs, got source=%q note=%q",
				cD.OperatingCostSource, cD.OperatingCostNote)
		}
		if summary.ProxyE2E.HealthzDelta != nil {
			t.Fatalf("cross-restart overall healthz_delta must be omitted rather than negative/corrupted, got %+v", summary.ProxyE2E.HealthzDelta)
		}
		if summary.PairedAD == nil || summary.PairedAD.OperatingCostObserved || summary.PairedAD.OperatingCostBasis != OperatingCostBasisUnavailable || summary.PairedAD.NetSavingsUSD != 0 {
			t.Fatalf("PairedAD must report unavailable operating cost after mid-arm restart, got %+v", summary.PairedAD)
		}
	})

	t.Run("missing_instance_id_and_regressing_counters_reject_session_delta", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			preID      string
			postID     string
			preTok     int64
			postTok    int64
			wantSource string
		}{
			{
				name:       "empty_instance_id",
				preID:      "",
				postID:     "",
				preTok:     1000,
				postTok:    5000,
				wantSource: "session_delta_missing_instance_id",
			},
			{
				name:       "same_instance_regressing_counter",
				preID:      "inst-r6-same",
				postID:     "inst-r6-same",
				preTok:     100000,
				postTok:    10000,
				wantSource: "session_delta_counter_regressed",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				afterWork := false
				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "balanced_main",
							"policy_revision":  1,
							"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true, "compiler_input_usd_per_1m": 1.0, "compiler_output_usd_per_1m": 1.0}},
							"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
						})
					case "/healthz":
						mu.Lock()
						id, tok := tc.preID, tc.preTok
						if afterWork {
							id, tok = tc.postID, tc.postTok
						}
						mu.Unlock()
						rec := Record{
							"status":          "ok",
							"policy_revision": 1,
							"proxy_mode":      "active",
							"metrics":         Record{"requests_total": 2},
							"session_roi": Record{
								"compiler_input_tokens":       tok,
								"compiler_output_tokens":      0,
								"validator_input_tokens":      0,
								"validator_output_tokens":     0,
								"compiler_total_tokens":       tok,
								"pricing_configured":          true,
								"compiler_pricing_configured": true,
								"compiler_cost_usd_exact":     float64(tok) / 1e6,
								"validator_cost_usd":          0.0,
							},
							"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
						}
						if id != "" {
							rec["instance_id"] = id
						}
						_ = json.NewEncoder(w).Encode(rec)
					case "/api/ledger":
						http.NotFound(w, r)
					default:
						mu.Lock()
						afterWork = true
						mu.Unlock()
						w.Header().Set("X-Babel-Status", "adopted")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-guard",
							"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
							"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
						})
					}
				}))
				defer mockProxy.Close()

				var stdout, stderr bytes.Buffer
				code := RunCLI([]string{
					"benchmark", "--live",
					"--mode", "proxy-e2e",
					"--endpoint", mockProxy.URL,
					"--profile", "balanced_main",
					"--consumer-endpoint", "http://127.0.0.1:9999",
					"--consumer-model", "mock-m",
					"--consumer-key-env", "TEST_R6_P204_KEY",
					"--arms", "D",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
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
				if mD.OperatingCostObserved || mD.OperatingCostBasis != OperatingCostBasisUnavailable || mD.Comparable {
					t.Fatalf("%s: expected unobserved/unavailable/non_comparable Arm D, got observed=%t basis=%q comparable=%t",
						tc.name, mD.OperatingCostObserved, mD.OperatingCostBasis, mD.Comparable)
				}
				cD := summary.ProxyE2E.ArmContracts["D"]
				if cD.OperatingCostSource != tc.wantSource || cD.OperatingCostNote == "" {
					t.Fatalf("%s: expected source=%q with clear note, got source=%q note=%q",
						tc.name, tc.wantSource, cD.OperatingCostSource, cD.OperatingCostNote)
				}
			})
		}
	})

	t.Run("r6_backend_partial_unknown_pricing_never_accepted_as_complete", func(t *testing.T) {
		if isKnownPricingBasis("partial_unknown") {
			t.Fatal("partial_unknown must NOT be treated as a known complete pricing basis")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(Record{
				"status":      "ok",
				"instance_id": "inst-r6-partial-pricing",
				"session_roi": Record{
					"compiler_input_tokens":       50000,
					"compiler_output_tokens":      0,
					"compiler_total_tokens":       50000,
					"pricing_configured":          true,
					"consumer_pricing_configured": true,
					"compiler_pricing_configured": false,
					"operating_cost_complete":     false,
					"unknown_operating_cost_calls": 1,
					"pricing_basis":               "partial_unknown",
					"compiler_cost_usd_exact":     0.0,
					"validator_cost_usd":          0.0,
				},
			})
		}))
		defer srv.Close()

		snap, ok := fetchProxyE2EHealth(srv.Client(), srv.URL)
		if !ok {
			t.Fatal("expected /healthz fetch to succeed")
		}
		if !snap.HasCompilerCostKnown || snap.CompilerCostKnown || !snap.HasValidatorCostKnown || snap.ValidatorCostKnown {
			t.Fatalf("operating_cost_complete=false must force CompilerCostKnown=false & ValidatorCostKnown=false, got %+v", snap)
		}
		if isHealthDeltaCostKnown(50000, 0.0, snap.HasCompilerCostKnown, snap.CompilerCostKnown, snap, proxyServerProfileInfo{}, false, false) {
			t.Fatal("isHealthDeltaCostKnown must return false when operating_cost_complete=false / partial_unknown")
		}
	})
}

// TestR6_P2_06_StrictWHATWGSSEBlankLineDispatch verifies per WHATWG SSE spec that:
//   - Events are dispatched ONLY on blank-line boundaries (\n\n, \r\n\r\n, \r\r).
//   - Unterminated trailing `data:` (or `event:`) blocks at EOF without a blank-line
//     terminator are NOT silently dispatched and are rejected as `incomplete_stream_eof`
//     (even if the unterminated block carries a terminal marker or follows an earlier
//     dispatched terminal event).
func TestR6_P2_06_StrictWHATWGSSEBlankLineDispatch(t *testing.T) {
	t.Run("unterminated_final_data_block_at_eof_rejected_as_incomplete_stream_eof", func(t *testing.T) {
		tests := []struct {
			name  string
			proto string
			sse   string
		}{
			{
				name:  "openai_done_without_any_newline",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
					"data: [DONE]",
			},
			{
				name:  "openai_done_with_single_lf_no_blank_line",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
					"data: [DONE]\n",
			},
			{
				name:  "openai_finish_reason_crlf_missing_blank_line",
				proto: "openai",
				sse: "data: {\r\n" +
					"data:   \"choices\": [{\"index\": 0, \"delta\": {\"content\": \"hi\"}, \"finish_reason\": \"stop\"}]\r\n" +
					"data: }\r\n",
			},
			{
				name:  "openai_dispatched_finish_reason_followed_by_unterminated_trailing_data",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
					"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100",
			},
			{
				name:  "anthropic_message_stop_missing_blank_line",
				proto: "anthropic",
				sse: "event: message_start\r\n" +
					"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100}}}\r\n\r\n" +
					"event: content_block_delta\r\n" +
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\r\n\r\n" +
					"event: message_stop\r\n" +
					"data: {\"type\":\"message_stop\"}",
			},
			{
				name:  "responses_completed_missing_blank_line",
				proto: "responses",
				sse: "event: response.output_text.delta\r\n" +
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\r\n\r\n" +
					"event: response.completed\r\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":5}}}\r\n",
			},
			{
				name:  "trailing_unterminated_event_header_after_finish_reason",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
					"event: error\n",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := parseProxyE2ESSE(tc.proto, []byte(tc.sse))
				if got.parseErr != "incomplete_stream_eof" {
					t.Fatalf("%s: expected parseErr=incomplete_stream_eof for unterminated trailing SSE frame, got %q (text=%q)",
						tc.name, got.parseErr, got.text)
				}
			})
		}
	})

	t.Run("properly_blank_line_terminated_events_and_trailing_comment_accepted", func(t *testing.T) {
		tests := []struct {
			name     string
			proto    string
			sse      string
			wantText string
		}{
			{
				name:  "openai_cr_blank_line_terminator",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cr ok\"},\"finish_reason\":\"stop\"}]}\r\r",
				wantText: "cr ok",
			},
			{
				name:  "openai_dispatched_done_with_trailing_keepalive_comment",
				proto: "openai",
				sse: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"comment ok\"}}]}\n\n" +
					"data: [DONE]\n\n" +
					": keepalive\n",
				wantText: "comment ok",
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := parseProxyE2ESSE(tc.proto, []byte(tc.sse))
				if got.parseErr != "" {
					t.Fatalf("%s: unexpected parseErr=%q", tc.name, got.parseErr)
				}
				if got.text != tc.wantText {
					t.Fatalf("%s: got text=%q, want %q", tc.name, got.text, tc.wantText)
				}
			})
		}
	})
}
