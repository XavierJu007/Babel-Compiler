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
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestR5_P1_01_PolicyCASReceiptLifecycleAndSafeguards covers all 4 Round 5 P1
// sub-cases (R5-P1-01):
//  1. Fresh pre-arm snapshot preserves an operator edit made before Arm C (and between C & D).
//  2. Missing/zero policy_revision OR missing instance_id refuses unconditional mutation & restore.
//  3. Backend restart (instance_id change) during a mutated arm blocks cross-instance restore.
//  4. Ambiguous transport/decode/missing-revision mutation failure fails cleanly with explicit
//     indeterminate-state error instead of silently pretending Applied=false.
func TestR5_P1_01_PolicyCASReceiptLifecycleAndSafeguards(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	caseOne := cases[0]
	t.Setenv("TEST_R5_P1_KEY", "sk-r5-p1-policy-key")

	t.Run("1a_operator_edit_before_arm_c_preserved", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(10)
		var expectedRevs []uint64
		operatorEdited := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      "inst-r5-op-edit",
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
					"instance_id":     "inst-r5-op-edit",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 2},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				expRev, hasExp := integer(patch["expected_policy_revision"])
				if !hasExp || expRev <= 0 {
					mu.Unlock()
					http.Error(w, `{"detail":"missing expected_policy_revision"}`, http.StatusBadRequest)
					return
				}
				expectedRevs = append(expectedRevs, uint64(expRev))
				if uint64(expRev) != policyRev {
					cur := policyRev
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(Record{"error": "policy_revision_conflict", "instance_id": "inst-r5-op-edit", "policy_revision": cur})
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
					"instance_id":     "inst-r5-op-edit",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				if r.Header.Get("X-Babel-Bypass") == "true" {
					// Simulate legitimate operator changing policy during Arm A (before Arm C starts)!
					mu.Lock()
					if !operatorEdited {
						operatorEdited = true
						policyAsync = false
						policyLocal = true
						policyRev = 11
					}
					mu.Unlock()
					w.Header().Set("X-Babel-Status", "bypass")
				} else {
					w.Header().Set("X-Babel-Status", "adopted")
				}
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-op-edit",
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
			"--consumer-key-env", "TEST_R5_P1_KEY",
			"--arms", "A,C",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", filepath.Join(t.TempDir(), "op_edit_before_c.jsonl"),
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected clean exit 0 preserving operator edit, got exit=%d stderr=%q", code, stderr.String())
		}
		mu.Lock()
		finalAsync, finalLocal, finalRev := policyAsync, policyLocal, policyRev
		revs := append([]uint64(nil), expectedRevs...)
		mu.Unlock()
		// Operator changed rev 10 (true,true) -> rev 11 (false,true) before Arm C.
		// Arm C must mutate 11->12 (false,false) and restore 12->13 back to (false,true), NOT stale (true,true)!
		if finalAsync != false || finalLocal != true || finalRev != 13 {
			t.Fatalf("operator edit (async=false, local=true) MUST be preserved after Arm C restore; got async=%t local=%t rev=%d", finalAsync, finalLocal, finalRev)
		}
		if len(revs) != 2 || revs[0] != 11 || revs[1] != 12 {
			t.Fatalf("expected CAS sequence [11, 12], got %v", revs)
		}
	})

	t.Run("1b_operator_edit_between_arm_c_and_arm_d_preserved", func(t *testing.T) {
		var mu sync.Mutex
		policyAsync := true
		policyLocal := true
		policyRev := uint64(20)
		var expectedRevs []uint64
		updateCalls := 0
		operatorEditedBetweenCD := false

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				mu.Lock()
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      "inst-r5-between-cd",
					"policy_revision":  rev,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				// Right after Arm C restores (updateCalls == 2), operator edits policy to (false, true) at rev 23
				// before Arm D reads its pre-arm snapshot!
				if updateCalls == 2 && !operatorEditedBetweenCD {
					operatorEditedBetweenCD = true
					policyAsync = false
					policyLocal = true
					policyRev = 23
				}
				a, l, rev := policyAsync, policyLocal, policyRev
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "inst-r5-between-cd",
					"policy_revision": rev,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 2},
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/logs":
				rawBody, _ := io.ReadAll(r.Body)
				patch, _ := DecodeRecord(rawBody)
				mu.Lock()
				expRev, _ := integer(patch["expected_policy_revision"])
				expectedRevs = append(expectedRevs, uint64(expRev))
				if uint64(expRev) != policyRev {
					cur := policyRev
					mu.Unlock()
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(Record{"error": "policy_revision_conflict", "instance_id": "inst-r5-between-cd", "policy_revision": cur})
					return
				}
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
					"instance_id":     "inst-r5-between-cd",
					"policy_revision": rev,
					"proxy_speed":     Record{"async_warmup": a, "local_fast_path": l},
				})
			case "/api/ledger":
				_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
			default:
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-between-cd",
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
			"--consumer-key-env", "TEST_R5_P1_KEY",
			"--arms", "C,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", filepath.Join(t.TempDir(), "op_edit_between_cd.jsonl"),
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected clean exit 0 preserving between-arm edit, got exit=%d stderr=%q", code, stderr.String())
		}
		mu.Lock()
		finalAsync, finalLocal, finalRev := policyAsync, policyLocal, policyRev
		revs := append([]uint64(nil), expectedRevs...)
		mu.Unlock()
		// Arm C: 20->21->22 (true,true). Operator: 22->23 (false,true). Arm D: 23->24 (true,true) -> 24->25 (false,true)!
		if finalAsync != false || finalLocal != true || finalRev != 25 {
			t.Fatalf("operator edit between C and D (async=false, local=true) MUST survive Arm D restore; got async=%t local=%t rev=%d", finalAsync, finalLocal, finalRev)
		}
		if len(revs) != 4 || revs[0] != 20 || revs[1] != 21 || revs[2] != 23 || revs[3] != 24 {
			t.Fatalf("expected CAS sequence [20 21 23 24], got %v", revs)
		}
	})

	t.Run("2_missing_revision_or_instance_id_refuses_unconditional_mutation_and_restore", func(t *testing.T) {
		// Direct helper guard: updateProxyRuntimePolicy refuses empty instance_id or nil/zero expectedRev without any HTTP call.
		var mgmt atomic.Int64
		client, closeIdle := newDirectHTTPClient(5 * time.Second)
		defer closeIdle()
		if res := updateProxyRuntimePolicy(client, "http://127.0.0.1:1", "", false, false, "inst-local", nil, &mgmt); res.Applied || res.Err == nil || mgmt.Load() != 0 {
			t.Fatalf("expected nil expectedRev to be rejected locally without HTTP call, got res=%+v mgmt=%d", res, mgmt.Load())
		}
		zero := uint64(0)
		if res := updateProxyRuntimePolicy(client, "http://127.0.0.1:1", "", false, false, "inst-local", &zero, &mgmt); res.Applied || res.Err == nil || mgmt.Load() != 0 {
			t.Fatalf("expected zero expectedRev to be rejected locally without HTTP call, got res=%+v mgmt=%d", res, mgmt.Load())
		}
		one := uint64(1)
		if res := updateProxyRuntimePolicy(client, "http://127.0.0.1:1", "", false, false, "", &one, &mgmt); res.Applied || res.Err == nil || mgmt.Load() != 0 {
			t.Fatalf("expected empty expectedInstanceID to be rejected locally without HTTP call, got res=%+v mgmt=%d", res, mgmt.Load())
		}

		for _, tc := range []struct {
			name       string
			instanceID string
			includeRev bool
			revValue   int
			wantReason string
		}{
			{name: "missing_policy_revision", instanceID: "inst-no-rev", includeRev: false, wantReason: "policy_revision"},
			{name: "zero_policy_revision", instanceID: "inst-zero-rev", includeRev: true, revValue: 0, wantReason: "policy_revision"},
			{name: "missing_instance_id", instanceID: "", includeRev: true, revValue: 5, wantReason: "instance_id"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var policyPosts atomic.Int64
				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/config":
						rec := Record{
							"active_profile":   "balanced_main",
							"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
							"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
						}
						if tc.instanceID != "" {
							rec["instance_id"] = tc.instanceID
						}
						if tc.includeRev {
							rec["policy_revision"] = tc.revValue
						}
						_ = json.NewEncoder(w).Encode(rec)
					case "/healthz":
						rec := Record{
							"status":      "ok",
							"proxy_mode":  "active",
							"metrics":     Record{"requests_total": 1},
							"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
						}
						if tc.instanceID != "" {
							rec["instance_id"] = tc.instanceID
						}
						if tc.includeRev {
							rec["policy_revision"] = tc.revValue
						}
						_ = json.NewEncoder(w).Encode(rec)
					case "/api/logs":
						policyPosts.Add(1)
						_ = json.NewEncoder(w).Encode(Record{"status": "ok"})
					case "/api/ledger":
						_ = json.NewEncoder(w).Encode(Record{"recent_entries": []Record{}})
					default:
						w.Header().Set("X-Babel-Status", "adopted")
						_ = json.NewEncoder(w).Encode(Record{
							"id":      "chatcmpl-no-cas",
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
					"--consumer-key-env", "TEST_R5_P1_KEY",
					"--arms", "C",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
					"--output", filepath.Join(t.TempDir(), tc.name+".jsonl"),
				}, &stdout, &stderr)
				if code != 0 {
					t.Fatalf("%s: expected non-gated run to refuse mutation without error exit, got exit=%d stderr=%q", tc.name, code, stderr.String())
				}
				if policyPosts.Load() != 0 {
					t.Fatalf("%s: MUST send 0 unconditional POST /api/logs calls, got %d", tc.name, policyPosts.Load())
				}
				var summary BenchmarkRunSummary
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
					t.Fatalf("decode summary: %v", err)
				}
				if summary.ProxyE2E == nil || !summary.ProxyE2E.PolicyMutationRefused {
					t.Fatalf("%s: expected policy_mutation_refused=true, got %+v", tc.name, summary.ProxyE2E)
				}
				mC := summary.Arms["C"]
				if mC.Comparable || !strings.Contains(mC.NonComparableReason, tc.wantReason) {
					t.Fatalf("%s: expected Arm C non_comparable citing %q, got %+v", tc.name, tc.wantReason, mC)
				}
			})
		}
	})

	t.Run("3_cross_instance_restart_blocks_restore", func(t *testing.T) {
		var mu sync.Mutex
		instanceID := "inst-original-1"
		policyAsync := true
		policyLocal := true
		policyRev := uint64(7)
		var postCalls int
		newInstanceTouched := false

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
				if instanceID != "inst-original-1" {
					newInstanceTouched = true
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
				// Simulate backend restart into a replacement instance while Arm C runs
				// (even with matching revision number 8 to prove instance_id check is what guards it!).
				mu.Lock()
				instanceID = "inst-restarted-2"
				policyAsync = true
				policyLocal = false
				policyRev = 8
				mu.Unlock()
				w.Header().Set("X-Babel-Status", "adopted")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-restart",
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
			"--consumer-key-env", "TEST_R5_P1_KEY",
			"--arms", "C",
			"--case-id", caseOne.ID,
			"--max-requests", "5",
			"--output", filepath.Join(t.TempDir(), "cross_instance.jsonl"),
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit when instance restarted before restore, got exit 0")
		}
		if !strings.Contains(stderr.String(), "instance_id changed") || !strings.Contains(stderr.String(), "refusing cross-instance restore") {
			t.Fatalf("expected clear cross-instance restore refusal in stderr, got %q", stderr.String())
		}
		mu.Lock()
		calls, touched, finalAsync, finalLocal := postCalls, newInstanceTouched, policyAsync, policyLocal
		mu.Unlock()
		if calls != 1 || touched {
			t.Fatalf("MUST NOT send restore POST to replacement instance: postCalls=%d newInstanceTouched=%t", calls, touched)
		}
		if !finalAsync || finalLocal {
			t.Fatalf("replacement instance policy (true,false) must remain untouched, got async=%t local=%t", finalAsync, finalLocal)
		}
	})

	t.Run("4_ambiguous_mutation_transport_decode_and_missing_rev_fail_indeterminate", func(t *testing.T) {
		for _, mode := range []string{"drop_conn_after_commit", "bad_json_after_commit", "missing_rev_after_commit"} {
			t.Run(mode, func(t *testing.T) {
				var mu sync.Mutex
				policyAsync := true
				policyLocal := true
				policyRev := uint64(40)
				postCalls := 0

				mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/config":
						w.Header().Set("Content-Type", "application/json")
						mu.Lock()
						a, l, rev := policyAsync, policyLocal, policyRev
						mu.Unlock()
						_ = json.NewEncoder(w).Encode(Record{
							"active_profile":   "balanced_main",
							"instance_id":      "inst-ambig",
							"policy_revision":  rev,
							"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
							"effective_policy": Record{"async_warmup": a, "local_fast_path": l, "proxy_mode": "active"},
						})
					case "/healthz":
						w.Header().Set("Content-Type", "application/json")
						mu.Lock()
						a, l, rev := policyAsync, policyLocal, policyRev
						mu.Unlock()
						_ = json.NewEncoder(w).Encode(Record{
							"status":          "ok",
							"instance_id":     "inst-ambig",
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
						// Server commits the mutation BEFORE response fails ambiguously!
						if v, ok := patch["async_warmup"].(bool); ok {
							policyAsync = v
						}
						if v, ok := patch["local_fast_path"].(bool); ok {
							policyLocal = v
						}
						policyRev++
						a, l := policyAsync, policyLocal
						mu.Unlock()

						switch mode {
						case "drop_conn_after_commit":
							if hj, ok := w.(http.Hijacker); ok {
								conn, _, hjErr := hj.Hijack()
								if hjErr == nil {
									_ = conn.Close()
									return
								}
							}
							http.Error(w, "err", http.StatusBadGateway)
						case "bad_json_after_commit":
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusOK)
							_, _ = io.WriteString(w, `{"status":"ok","policy_revision":41`)
						case "missing_rev_after_commit":
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusOK)
							_ = json.NewEncoder(w).Encode(Record{
								"status":      "ok",
								"instance_id": "inst-ambig",
								"proxy_speed": Record{"async_warmup": a, "local_fast_path": l},
							})
						}
					default:
						http.Error(w, `{"error":"should_not_execute_workload_after_indeterminate_mutation"}`, http.StatusInternalServerError)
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
					"--consumer-key-env", "TEST_R5_P1_KEY",
					"--arms", "C",
					"--case-id", caseOne.ID,
					"--max-requests", "5",
					"--output", filepath.Join(t.TempDir(), mode+".jsonl"),
				}, &stdout, &stderr)
				if code == 0 {
					t.Fatalf("%s: MUST fail benchmark cleanly on ambiguous mutation, got exit 0 stdout=%q", mode, stdout.String())
				}
				errText := stderr.String()
				if !strings.Contains(errText, "indeterminate") || !strings.Contains(errText, "policy_revision=41") {
					t.Fatalf("%s: expected explicit indeterminate error citing follow-up policy_revision=41, got %q", mode, errText)
				}
				mu.Lock()
				calls := postCalls
				mu.Unlock()
				if calls != 1 {
					t.Fatalf("%s: MUST NOT send blind unconditional restore after indeterminate mutation; got %d POST calls", mode, calls)
				}
			})
		}
	})
}

// TestR5_P2_02_PartialLedgerResidualNoDoubleChargeAndScenarioHonesty verifies:
//   - When SOME completed cases in an arm correlate via per-request ledger and others do not,
//     residual is max(0, sessionDelta - correlatedSum) — NEVER adding full sessionDelta on top!
//   - Scenario-level metrics do NOT inherit arm-level OperatingCostObserved=true when unattributed
//     arm-level residual spend exists.
//   - Inconsistent partial deltas (sessionDelta < correlatedSum) are flagged unobserved instead
//     of claiming complete cost observation.
func TestR5_P2_02_PartialLedgerResidualNoDoubleChargeAndScenarioHonesty(t *testing.T) {
	cases, _, err := LoadBenchmarkCases("")
	if err != nil {
		t.Fatal(err)
	}
	// Pick 2 cases from two different scenarios to also verify scenario-level residual honesty!
	c1 := cases[0]
	var c2 BenchmarkCase
	for _, c := range cases[1:] {
		if c.Scenario != c1.Scenario {
			c2 = c
			break
		}
	}
	if c2.ID == "" {
		t.Fatal("failed to pick two distinct-scenario cases")
	}
	picked := []BenchmarkCase{c1, c2}
	t.Setenv("TEST_R5_P202_KEY", "sk-r5-p202-key")

	runScenario := func(t *testing.T, sessionDeltaTok int64, sessionDeltaUSD float64) (BenchmarkRunSummary, string) {
		t.Helper()
		var mu sync.Mutex
		var armDCalls int
		compInTot := int64(0)
		compCostTot := 0.0
		ledgerByReq := make(map[string]Record)

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      "inst-r5-partial",
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true, "compiler_input_usd_per_1m": 1.0, "compiler_output_usd_per_1m": 1.0, "consumer_input_usd_per_1m": 3.0}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				mu.Lock()
				cIn, cUSD := compInTot, compCostTot
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "inst-r5-partial",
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
						"pricing_basis":               telemetry.PricingBasisModelSnapshot,
						"compiler_cost_usd_exact":     cUSD,
						"validator_cost_usd":          0.0,
						"total_operating_cost_usd":    cUSD,
					},
					"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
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
				if strings.Contains(string(bodyBytes), picked[1].Rubric.RequiredLiterals[0]) {
					matched = picked[1]
				}
				if r.Header.Get("X-Babel-Bypass") == "true" {
					reqID := "req-a-" + matched.ID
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
					w.Header().Set("X-Babel-Status", "bypass")
					w.Header().Set("X-Babel-Request-Id", reqID)
					_ = json.NewEncoder(w).Encode(Record{
						"id":      "chatcmpl-a",
						"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": matched.Rubric.ReferenceResponse}}},
						"usage":   Record{"prompt_tokens": 1000, "completion_tokens": 20},
					})
					return
				}
				mu.Lock()
				armDCalls++
				n := armDCalls
				reqID := fmt.Sprintf("req-d-%d", n)
				if n == 1 {
					// Case 1 IS present in per-request ledger ($0.10 / 100k tokens).
					ledgerByReq[reqID] = Record{
						"request_id": reqID, "found": true,
						"entry": Record{"request_id": reqID, "outcome": "adopted", "strategy": "llm_compile", "original_tokens": 1000, "sent_tokens": 700},
						"operating_cost": Record{
							"compiler_input_tokens": 100000, "compiler_output_tokens": 0,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.10, "validator_cost_usd": 0.0,
							"compiler_cost_known": true, "validator_cost_known": true,
						},
					}
				}
				// Case 2 intentionally ABSENT from ledgerByReq (404)!
				if n == 2 {
					compInTot += sessionDeltaTok
					compCostTot += sessionDeltaUSD
				}
				mu.Unlock()
				w.Header().Set("X-Babel-Status", "adopted")
				w.Header().Set("X-Babel-Request-Id", reqID)
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-d",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": matched.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		outPath := filepath.Join(t.TempDir(), "partial_ledger.jsonl")
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--proxy-protocol", "openai",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R5_P202_KEY",
			"--arms", "A,D",
			"--case-id", c1.ID,
			"--case-id", c2.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("partial ledger run failed exit=%d stderr=%q", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		return summary, outPath
	}

	t.Run("partial_correlation_subtracts_correlated_spend_no_double_charge", func(t *testing.T) {
		// Case 1 correlated = $0.10 (100k tok), Case 2 uncorrelated = $0.04 (40k tok), sessionDelta = $0.14 (140k tok).
		summary, _ := runScenario(t, 140000, 0.14)
		mD := summary.Arms["D"]
		if !mD.OperatingCostObserved || mD.OperatingCostBasis != OperatingCostBasisSessionDelta {
			t.Fatalf("expected Arm D observed via session_delta, got observed=%t basis=%q", mD.OperatingCostObserved, mD.OperatingCostBasis)
		}
		// Residual MUST be $0.14 - $0.10 = $0.04 (40k tok), NOT full $0.14 (140k tok)!
		if mD.ArmResidualCompilerCostUSD != 0.04 || mD.ArmResidualCompilerInputTokens != 40000 {
			t.Fatalf("partial correlation residual MUST be $0.04 / 40000 tok (sessionDelta - correlatedSum), got $%.6f / %d", mD.ArmResidualCompilerCostUSD, mD.ArmResidualCompilerInputTokens)
		}
		// Total Arm D cost MUST be $0.10 + $0.04 = $0.14 (140k tok), NEVER double-charged $0.24 (240k tok)!
		if mD.CompilerCostUSD != 0.14 || mD.CompilerInputTokens != 140000 {
			t.Fatalf("Arm D MUST NOT double-charge: want $0.14 / 140000 tok, got $%.6f / %d", mD.CompilerCostUSD, mD.CompilerInputTokens)
		}
		if summary.PairedAD == nil || summary.PairedAD.ArmResidualOperatingCostUSD != 0.04 {
			t.Fatalf("expected PairedAD arm_residual_operating_cost_usd=$0.04, got %+v", summary.PairedAD)
		}
		// Scenario-level metrics MUST NOT claim OperatingCostObserved=true when arm residual is unattributable!
		if len(summary.ByScenario) != 2 {
			t.Fatalf("expected 2 scenario breakdowns, got %d", len(summary.ByScenario))
		}
		for _, sc := range summary.ByScenario {
			sm := sc.Arms["D"]
			if sm.OperatingCostObserved || !sm.GrossUpstreamSavingsOnly {
				t.Fatalf("scenario %s MUST NOT claim OperatingCostObserved=true with unattributable arm residual, got %+v", sc.Scenario, sm)
			}
		}
	})

	t.Run("inconsistent_partial_delta_marks_unobserved", func(t *testing.T) {
		// Case 1 correlated = $0.10 (100k tok), Case 2 uncorrelated, sessionDelta only $0.06 (60k tok < $0.10)!
		summary, _ := runScenario(t, 60000, 0.06)
		mD := summary.Arms["D"]
		if mD.OperatingCostObserved || !mD.GrossUpstreamSavingsOnly {
			t.Fatalf("inconsistent partial delta (delta < correlatedSum) MUST mark OperatingCostObserved=false, got %+v", mD)
		}
		if mD.ArmResidualCompilerCostUSD != 0 || mD.ArmResidualCompilerInputTokens != 0 {
			t.Fatalf("inconsistent partial delta residual must clamp to 0, got $%.6f / %d", mD.ArmResidualCompilerCostUSD, mD.ArmResidualCompilerInputTokens)
		}
		if summary.ProxyE2E == nil || summary.ProxyE2E.ArmContracts["D"].OperatingCostSource != "partial_ledger_inconsistent_delta" {
			t.Fatalf("expected partial_ledger_inconsistent_delta source, got %+v", summary.ProxyE2E.ArmContracts["D"])
		}
	})
}

// TestR5_P2_03_RealWireProxyAsyncWarmupSerialization verifies that the evaluation parser
// consumes real serialized telemetry.RequestLedgerLookup + telemetry.ModelCallEntry records
// with telemetry.PurposeProxyAsyncWarmup ("proxy_async_warmup"), while keeping legacy
// "async_warmup" compatibility.
func TestR5_P2_03_RealWireProxyAsyncWarmupSerialization(t *testing.T) {
	realLookup := telemetry.RequestLedgerLookup{
		RequestID: "req-real-warmup-1",
		Found:     true,
		Entry: &telemetry.LedgerEntry{
			RequestID:      "req-real-warmup-1",
			Outcome:        "adopted",
			Strategy:       "local_fast",
			OriginalTokens: 2000,
			SentTokens:     1400,
			SavedTokens:    600,
		},
		OperatingCost: telemetry.RequestOperatingCostSummary{
			CompilerInputTokens:   45000,
			CompilerOutputTokens:  1500,
			CompilerCostUSD:       0.05,
			TotalOperatingCostUSD: 0.05,
			CompilerCostKnown:     true,
			ValidatorCostKnown:    true,
			CostBreakdown: telemetry.OperatingCostBreakdown{
				AsyncWarmupUSD: 0.05,
			},
		},
		ModelCalls: []telemetry.ModelCallEntry{
			{
				CallID:       "call-warmup-real-1",
				RequestID:    "req-real-warmup-1",
				Purpose:      telemetry.PurposeProxyAsyncWarmup, // real production wire value: "proxy_async_warmup"
				InputTokens:  45000,
				OutputTokens: 1500,
				CostUSD:      0.05,
				Pricing: telemetry.PricingSnapshot{
					CompilerInputUSDPer1M:  0.15,
					CompilerOutputUSDPer1M: 0.60,
					Configured:             true,
				},
				PricingBasis: telemetry.PricingBasisModelSnapshot,
			},
		},
	}
	wireBytes, err := json.Marshal(realLookup)
	if err != nil {
		t.Fatalf("marshal real telemetry.RequestLedgerLookup: %v", err)
	}
	if !strings.Contains(string(wireBytes), `"proxy_async_warmup"`) {
		t.Fatalf("expected real wire JSON to contain proxy_async_warmup, got %s", string(wireBytes))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("request_id") {
		case "req-real-warmup-1":
			_, _ = w.Write(wireBytes)
		case "req-legacy-warmup-1":
			_ = json.NewEncoder(w).Encode(Record{
				"request_id": "req-legacy-warmup-1",
				"found":      true,
				"operating_cost": Record{
					"compiler_input_tokens": 12000, "compiler_output_tokens": 400,
					"compiler_cost_usd": 0.01, "compiler_cost_known": true, "validator_cost_known": true,
				},
				"model_calls": []Record{
					{"purpose": "async_warmup", "input_tokens": 12000, "output_tokens": 400, "cost_usd": 0.01, "pricing": Record{"configured": true}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, closeIdle := newDirectHTTPClient(5 * time.Second)
	defer closeIdle()

	gotReal, okReal := fetchProxyRequestLedger(client, srv.URL, "", "req-real-warmup-1", nil)
	if !okReal {
		t.Fatal("fetchProxyRequestLedger failed for real telemetry wire lookup")
	}
	if gotReal.AsyncWarmupCompilerInTokens != 45000 || gotReal.AsyncWarmupCompilerOutTokens != 1500 || gotReal.AsyncWarmupOperatingCostUSD != 0.05 {
		t.Fatalf("real proxy_async_warmup wire tokens/cost missed: got in=%d out=%d usd=$%.6f",
			gotReal.AsyncWarmupCompilerInTokens, gotReal.AsyncWarmupCompilerOutTokens, gotReal.AsyncWarmupOperatingCostUSD)
	}

	gotLegacy, okLegacy := fetchProxyRequestLedger(client, srv.URL, "", "req-legacy-warmup-1", nil)
	if !okLegacy {
		t.Fatal("fetchProxyRequestLedger failed for legacy async_warmup lookup")
	}
	if gotLegacy.AsyncWarmupCompilerInTokens != 12000 || gotLegacy.AsyncWarmupCompilerOutTokens != 400 || gotLegacy.AsyncWarmupOperatingCostUSD != 0.01 {
		t.Fatalf("legacy async_warmup compatibility failed: got in=%d out=%d usd=$%.6f",
			gotLegacy.AsyncWarmupCompilerInTokens, gotLegacy.AsyncWarmupCompilerOutTokens, gotLegacy.AsyncWarmupOperatingCostUSD)
	}
}

// TestR5_P2_04_ConsumerOnlyPricingNeverMarksUnpricedCompilerKnownZero verifies:
//   - A consumer-only profile (consumer rate > 0, unconfigured compiler rate) NEVER produces
//     ObservedCompilerCostKnown=true with $0.00 across per-request ledger (both R5 explicit flags
//     and legacy snapshot fallback) AND /healthz session-delta fallback.
//   - An explicitly configured $0.00 local compiler still produces ObservedCompilerCostKnown=true
//     and preserves $0.00.
func TestR5_P2_04_ConsumerOnlyPricingNeverMarksUnpricedCompilerKnownZero(t *testing.T) {
	t.Run("unit_request_ledger_consumer_only_vs_explicit_free_local", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("request_id") {
			case "req-consumer-only-r5":
				// R5 backend contract: consumer priced ($3/1M), compiler unpriced -> compiler_cost_known=false, pricing_basis="unknown".
				_ = json.NewEncoder(w).Encode(Record{
					"request_id": "req-consumer-only-r5", "found": true,
					"entry": Record{
						"request_id": "req-consumer-only-r5", "outcome": "adopted", "strategy": "llm_compile",
						"pricing_available": true, "pricing_basis": "profile_estimate",
						"pricing_snapshot": Record{
							"consumer_input_usd_per_1m":   3.0,
							"compiler_input_usd_per_1m":   0.0,
							"compiler_output_usd_per_1m":  0.0,
							"configured":                  true,
							"consumer_pricing_configured": true,
							"compiler_pricing_configured": false,
						},
					},
					"operating_cost": Record{
						"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
						"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
						"compiler_cost_known": false, "validator_cost_known": true,
					},
					"model_calls": []Record{{
						"purpose":       string(telemetry.PurposeProxySyncCompile),
						"input_tokens":  20000,
						"output_tokens": 2000,
						"cost_usd":      0.0,
						"pricing_basis": telemetry.PricingBasisUnknown,
						"pricing": Record{
							"consumer_input_usd_per_1m":   3.0,
							"configured":                  true,
							"consumer_pricing_configured": true,
							"compiler_pricing_configured": false,
						},
					}},
				})
			case "req-consumer-only-legacy-no-flags":
				// Legacy/fallback ledger without explicit compiler_cost_known flag, consumer-only pricing snapshot.
				_ = json.NewEncoder(w).Encode(Record{
					"request_id": "req-consumer-only-legacy-no-flags", "found": true,
					"entry": Record{
						"request_id": "req-consumer-only-legacy-no-flags", "outcome": "adopted", "strategy": "llm_compile",
						"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
						"compiler_cost_usd": 0.0, "pricing_available": true, "pricing_basis": "profile_estimate",
						"pricing_snapshot": Record{
							"consumer_input_usd_per_1m": 3.0,
							"configured":                true,
						},
					},
					"model_calls": []Record{{
						"purpose":       string(telemetry.PurposeProxySyncCompile),
						"input_tokens":  20000,
						"output_tokens": 2000,
						"cost_usd":      0.0,
						"pricing_basis": telemetry.PricingBasisProfileEstimate,
						"pricing": Record{
							"consumer_input_usd_per_1m": 3.0,
							"configured":                true,
						},
					}},
				})
			case "req-explicit-free-ollama":
				// Explicitly priced $0.00 local compiler (model_snapshot + compiler_pricing_configured=true).
				_ = json.NewEncoder(w).Encode(Record{
					"request_id": "req-explicit-free-ollama", "found": true,
					"entry": Record{"request_id": "req-explicit-free-ollama", "outcome": "adopted", "strategy": "llm_compile"},
					"operating_cost": Record{
						"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
						"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
						"compiler_cost_known": true, "validator_cost_known": true,
					},
					"model_calls": []Record{{
						"purpose":       string(telemetry.PurposeProxySyncCompile),
						"input_tokens":  20000,
						"output_tokens": 2000,
						"cost_usd":      0.0,
						"pricing_basis": telemetry.PricingBasisModelSnapshot,
						"pricing": Record{
							"consumer_input_usd_per_1m":   3.0,
							"configured":                  true,
							"consumer_pricing_configured": true,
							"compiler_pricing_configured": true,
						},
					}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		client, closeIdle := newDirectHTTPClient(5 * time.Second)
		defer closeIdle()

		r5, ok := fetchProxyRequestLedger(client, srv.URL, "", "req-consumer-only-r5", nil)
		if !ok || r5.CompilerCostKnown {
			t.Fatalf("consumer-only R5 ledger MUST yield CompilerCostKnown=false, got ok=%t known=%t", ok, r5.CompilerCostKnown)
		}

		leg, ok := fetchProxyRequestLedger(client, srv.URL, "", "req-consumer-only-legacy-no-flags", nil)
		if !ok || leg.CompilerCostKnown {
			t.Fatalf("consumer-only legacy ledger MUST yield CompilerCostKnown=false, got ok=%t known=%t", ok, leg.CompilerCostKnown)
		}

		free, ok := fetchProxyRequestLedger(client, srv.URL, "", "req-explicit-free-ollama", nil)
		if !ok || !free.CompilerCostKnown || free.CompilerCostUSD != 0.0 {
			t.Fatalf("explicit $0.00 local Ollama compiler MUST yield CompilerCostKnown=true & $0.00, got ok=%t known=%t usd=$%.6f", ok, free.CompilerCostKnown, free.CompilerCostUSD)
		}
	})

	t.Run("live_proxy_e2e_consumer_only_profile_yields_unobserved_compiler_cost", func(t *testing.T) {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			t.Fatal(err)
		}
		caseOne := cases[0]
		t.Setenv("TEST_R5_P204_KEY", "sk-r5-p204-key")

		var compInTot atomic.Int64
		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":  "consumer_only_prof",
					"instance_id":     "inst-r5-p204",
					"policy_revision": 1,
					"profiles": Record{
						"consumer_only_prof": Record{
							"name":                       "consumer_only_prof",
							"strategy_preset":            "balanced",
							"has_api_key":                true,
							"consumer_input_usd_per_1m":  3.0,
							"compiler_input_usd_per_1m":  0.0,
							"compiler_output_usd_per_1m": 0.0,
						},
					},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				cIn := compInTot.Load()
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "inst-r5-p204",
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 2},
					"session_roi": Record{
						"compiler_input_tokens":       cIn,
						"compiler_output_tokens":      0,
						"validator_input_tokens":      0,
						"validator_output_tokens":     0,
						"compiler_total_tokens":       cIn,
						"pricing_configured":          true, // consumer-only configured!
						"consumer_pricing_configured": true,
						"compiler_pricing_configured": false,
						"pricing_basis":               telemetry.PricingBasisUnknown,
						"compiler_cost_usd_exact":     0.0,
						"validator_cost_usd":          0.0,
					},
					"profile": Record{
						"name":                       "consumer_only_prof",
						"strategy_preset":            "balanced",
						"consumer_input_usd_per_1m":  3.0,
						"compiler_input_usd_per_1m":  0.0,
						"compiler_output_usd_per_1m": 0.0,
					},
					"proxy_speed": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
				if reqID := r.URL.Query().Get("request_id"); reqID == "req-d-consonly" {
					_ = json.NewEncoder(w).Encode(Record{
						"request_id": reqID, "found": true,
						"entry": Record{"request_id": reqID, "outcome": "adopted", "strategy": "llm_compile", "original_tokens": 1000, "sent_tokens": 700},
						"operating_cost": Record{
							"compiler_input_tokens": 20000, "compiler_output_tokens": 2000,
							"validator_input_tokens": 0, "validator_output_tokens": 0,
							"compiler_cost_usd": 0.0, "validator_cost_usd": 0.0,
							"compiler_cost_known": false, "validator_cost_known": true,
						},
					})
					return
				}
				http.NotFound(w, r)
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
				compInTot.Add(25000) // includes 5,000 residual tokens via healthz delta too!
				w.Header().Set("X-Babel-Status", "adopted")
				w.Header().Set("X-Babel-Request-Id", "req-d-consonly")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-d",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		outPath := filepath.Join(t.TempDir(), "consumer_only.jsonl")
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--endpoint", mockProxy.URL,
			"--profile", "consumer_only_prof",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R5_P204_KEY",
			"--arms", "A,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("consumer-only run failed exit=%d stderr=%q", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		mD := summary.Arms["D"]
		if mD.OperatingCostObserved || !mD.GrossUpstreamSavingsOnly || mD.OperatingCostBasis != OperatingCostBasisMixedEstimate {
			t.Fatalf("consumer-only profile with unpriced compiler MUST NOT mark Arm D operating_cost_observed=true, got %+v", mD)
		}

		// Verify per-case observation in JSONL has ObservedCompilerCostKnown == false!
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		checkedObs := false
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var obs BenchmarkCaseObservation
			if json.Unmarshal(sc.Bytes(), &obs) == nil && obs.RecordType == "observation" {
				dObs := obs.Arms["D"]
				if dObs.ObservedCompilerCostKnown || dObs.OperatingCostObserved {
					t.Fatalf("consumer-only profile MUST yield ObservedCompilerCostKnown==false on case obs, got %+v", dObs)
				}
				checkedObs = true
			}
		}
		if !checkedObs {
			t.Fatal("did not find observation record in JSONL")
		}
	})
}

// TestR5_P2_08_SSEMultilineDataBufferingAndIncompleteStreamEOF verifies:
//   - WHATWG SSE multiline `data:` JSON events (LF, CRLF, blank-line event boundaries,
//     SSE comments) are buffered and decoded cleanly across OpenAI, Anthropic, and Responses.
//   - Clean mid-stream EOF without a protocol terminal marker ([DONE], non-empty finish_reason,
//     response.completed, or message_stop) is rejected as `incomplete_stream_eof` across all
//     protocols, both in unit parsing and end-to-end live proxy-e2e runs.
func TestR5_P2_08_SSEMultilineDataBufferingAndIncompleteStreamEOF(t *testing.T) {
	t.Run("multiline_data_events_decoded_cleanly_across_protocols", func(t *testing.T) {
		tests := []struct {
			name       string
			proto      string
			sse        string
			wantText   string
			wantPrompt int
			wantCached int
		}{
			{
				name:  "openai_multiline_lf_with_comments_and_done",
				proto: "openai",
				sse: ": keepalive comment\n" +
					"data: {\n" +
					"data:   \"id\": \"cmpl-ml-1\",\n" +
					"data:   \"choices\": [\n" +
					"data:     {\"index\": 0, \"delta\": {\"content\": \"Hello world\"}}\n" +
					"data:   ]\n" +
					"data: }\n\n" +
					"data: {\n" +
					"data:   \"choices\": [],\n" +
					"data:   \"usage\": {\n" +
					"data:     \"prompt_tokens\": 321,\n" +
					"data:     \"completion_tokens\": 12,\n" +
					"data:     \"prompt_tokens_details\": {\"cached_tokens\": 45}\n" +
					"data:   }\n" +
					"data: }\n\n" +
					"data: [DONE]\n\n",
				wantText:   "Hello world",
				wantPrompt: 321,
				wantCached: 45,
			},
			{
				name:  "openai_multiline_crlf_finish_reason_without_done",
				proto: "openai",
				sse: "data: {\r\n" +
					"data:   \"choices\": [{\"index\": 0, \"delta\": {\"content\": \"Done via finish_reason\"}, \"finish_reason\": \"stop\"}],\r\n" +
					"data:   \"usage\": {\"prompt_tokens\": 222, \"completion_tokens\": 10}\r\n" +
					"data: }\r\n\r\n",
				wantText:   "Done via finish_reason",
				wantPrompt: 222,
			},
			{
				name:  "anthropic_multiline_crlf_message_stop",
				proto: "anthropic",
				sse: "event: message_start\r\n" +
					"data: {\r\n" +
					"data:   \"type\": \"message_start\",\r\n" +
					"data:   \"message\": {\r\n" +
					"data:     \"usage\": {\"input_tokens\": 100, \"cache_creation_input_tokens\": 25, \"cache_read_input_tokens\": 75}\r\n" +
					"data:   }\r\n" +
					"data: }\r\n\r\n" +
					"event: content_block_delta\r\n" +
					"data: {\r\n" +
					"data:   \"type\": \"content_block_delta\",\r\n" +
					"data:   \"index\": 0,\r\n" +
					"data:   \"delta\": {\"type\": \"text_delta\", \"text\": \"Anthropic multiline\"}\r\n" +
					"data: }\r\n\r\n" +
					"event: message_stop\r\n" +
					"data: {\"type\":\"message_stop\"}\r\n\r\n",
				wantText:   "Anthropic multiline",
				wantPrompt: 200,
				wantCached: 75,
			},
			{
				name:  "responses_multiline_crlf_completed",
				proto: "responses",
				sse: "event: response.output_text.delta\r\n" +
					"data: {\r\n" +
					"data:   \"type\": \"response.output_text.delta\",\r\n" +
					"data:   \"delta\": \"Responses multiline\"\r\n" +
					"data: }\r\n\r\n" +
					"event: response.completed\r\n" +
					"data: {\r\n" +
					"data:   \"type\": \"response.completed\",\r\n" +
					"data:   \"response\": {\r\n" +
					"data:     \"status\": \"completed\",\r\n" +
					"data:     \"usage\": {\"input_tokens\": 888, \"output_tokens\": 19, \"input_tokens_details\": {\"cached_tokens\": 222}}\r\n" +
					"data:   }\r\n" +
					"data: }\r\n\r\n",
				wantText:   "Responses multiline",
				wantPrompt: 888,
				wantCached: 222,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := parseProxyE2ESSE(tc.proto, []byte(tc.sse))
				if got.parseErr != "" {
					t.Fatalf("%s: unexpected parseErr=%q", tc.name, got.parseErr)
				}
				if got.text != tc.wantText || got.promptTokens != tc.wantPrompt || got.cachedTokens != tc.wantCached {
					t.Fatalf("%s: got text=%q prompt=%d cached=%d; want text=%q prompt=%d cached=%d",
						tc.name, got.text, got.promptTokens, got.cachedTokens, tc.wantText, tc.wantPrompt, tc.wantCached)
				}
			})
		}
	})

	t.Run("multiline_inband_error_still_rejected", func(t *testing.T) {
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n" +
			"data: {\n" +
			"data:   \"error\": {\n" +
			"data:     \"message\": \"rate limit exceeded\",\n" +
			"data:     \"type\": \"rate_limit_error\"\n" +
			"data:   }\n" +
			"data: }\n\n" +
			"data: [DONE]\n\n"
		got := parseProxyE2ESSE("openai", []byte(sse))
		if got.parseErr != "sse_openai_error" {
			t.Fatalf("expected sse_openai_error for multiline in-band error, got %q", got.parseErr)
		}
	})

	t.Run("clean_eof_without_terminal_marker_rejected_across_protocols", func(t *testing.T) {
		tests := []struct {
			name  string
			proto string
			sse   string
		}{
			{
				name:  "openai_truncated_eof_no_done_no_finish_reason",
				proto: "openai",
				sse:   "data: {\"id\":\"cmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Truncated OpenAI\"}}]}\n\n",
			},
			{
				name:  "anthropic_truncated_eof_no_message_stop",
				proto: "anthropic",
				sse: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100}}}\n\n" +
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Truncated Anthropic\"}}\n\n",
			},
			{
				name:  "responses_truncated_eof_no_response_completed",
				proto: "responses",
				sse:   "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Truncated Responses\"}\n\n",
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := parseProxyE2ESSE(tc.proto, []byte(tc.sse))
				if got.parseErr != "incomplete_stream_eof" {
					t.Fatalf("%s: expected parseErr=incomplete_stream_eof, got %q (text=%q)", tc.name, got.parseErr, got.text)
				}
			})
		}
	})

	t.Run("live_proxy_e2e_rejects_clean_truncated_eof_as_infra_error", func(t *testing.T) {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			t.Fatal(err)
		}
		var picked []BenchmarkCase
		wantProtos := map[string]bool{"openai": true, "anthropic": true, "responses": true}
		for _, c := range cases {
			if wantProtos[c.Protocol] {
				picked = append(picked, c)
				delete(wantProtos, c.Protocol)
			}
		}
		t.Setenv("TEST_R5_P208_KEY", "sk-r5-p208-key")

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/config":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      "inst-r5-sse",
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "inst-r5-sse",
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 6},
					"proxy_speed":     Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
				w.Header().Set("Content-Type", "application/json")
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
				proto := "openai"
				if strings.HasSuffix(r.URL.Path, "/messages") {
					proto = "anthropic"
				} else if strings.HasSuffix(r.URL.Path, "/responses") {
					proto = "responses"
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if r.Header.Get("X-Babel-Bypass") == "true" {
					w.Header().Set("X-Babel-Status", "bypass")
					// Arm A returns complete streams with terminal markers.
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
						fmt.Fprintf(w, "data: [DONE]\n\n")
					}
					return
				}
				// Arm D returns valid partial text delta followed by CLEAN EOF without terminal marker!
				w.Header().Set("X-Babel-Status", "adopted")
				switch proto {
				case "anthropic":
					fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", mustMarshalJSON(Record{"type": "message_start", "message": Record{"usage": Record{"input_tokens": 400}}}))
					fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "content_block_delta", "index": 0, "delta": Record{"type": "text_delta", "text": matched.Rubric.ReferenceResponse}}))
				case "responses":
					fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", mustMarshalJSON(Record{"type": "response.output_text.delta", "delta": matched.Rubric.ReferenceResponse}))
				default:
					fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(Record{"choices": []Record{{"delta": Record{"content": matched.Rubric.ReferenceResponse}}}}))
				}
			}
		}))
		defer mockProxy.Close()

		outPath := filepath.Join(t.TempDir(), "truncated_eof.jsonl")
		args := []string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--stream",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R5_P208_KEY",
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
			t.Fatalf("expected live CLI exit code 2 on truncated clean EOF streams, got %d (stderr=%q)", code, stderr.String())
		}
		var summary BenchmarkRunSummary
		if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
			t.Fatalf("decode summary: %v", err)
		}
		mD := summary.Arms["D"]
		if mD.CompletedOKCases != 0 || mD.InfrastructureErrorCases != 3 {
			t.Fatalf("all 3 truncated clean-EOF Arm D cases must be rejected as infra errors, got completed=%d infra=%d", mD.CompletedOKCases, mD.InfrastructureErrorCases)
		}
		if summary.PairedAD == nil || summary.PairedAD.PairedCases != 0 || summary.PairedAD.InfrastructureErrorCases != 3 {
			t.Fatalf("PairedAD must exclude all 3 truncated EOF cases, got %+v", summary.PairedAD)
		}
	})
}

// TestR5_P2_09_JSONLSummaryExactParityWithEnrichedCLISummary verifies that across
// offline proxy-e2e, offline compiler, and live proxy-e2e (with --golden-only and
// --enforce-gates), the JSONL output file contains exactly one canonical summary line
// whose fields match the CLI stdout summary 100%.
func TestR5_P2_09_JSONLSummaryExactParityWithEnrichedCLISummary(t *testing.T) {
	assertParity := func(t *testing.T, stdoutBytes []byte, jsonlPath string) BenchmarkRunSummary {
		t.Helper()
		var cliSummary BenchmarkRunSummary
		if err := json.Unmarshal(stdoutBytes, &cliSummary); err != nil {
			t.Fatalf("decode CLI stdout summary: %v\n%s", err, string(stdoutBytes))
		}

		f, err := os.Open(jsonlPath)
		if err != nil {
			t.Fatalf("open JSONL %s: %v", jsonlPath, err)
		}
		defer f.Close()

		var summaryLines [][]byte
		var lastLine []byte
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for sc.Scan() {
			line := append([]byte(nil), bytes.TrimSpace(sc.Bytes())...)
			if len(line) == 0 {
				continue
			}
			lastLine = line
			var meta struct {
				RecordType string `json:"record_type"`
			}
			if err := json.Unmarshal(line, &meta); err != nil {
				t.Fatalf("invalid JSONL line: %v", err)
			}
			if meta.RecordType == "summary" {
				summaryLines = append(summaryLines, line)
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("scan JSONL: %v", err)
		}
		if len(summaryLines) != 1 {
			t.Fatalf("expected exactly 1 summary line in JSONL, got %d", len(summaryLines))
		}
		if !bytes.Equal(summaryLines[0], lastLine) {
			t.Fatalf("summary record must be the final line of JSONL")
		}
		if !bytes.Equal(bytes.TrimSpace(stdoutBytes), summaryLines[0]) {
			t.Fatalf("JSONL summary bytes diverge from CLI stdout summary!\nCLI:   %s\nJSONL: %s", string(bytes.TrimSpace(stdoutBytes)), string(summaryLines[0]))
		}

		var jsonlSummary BenchmarkRunSummary
		if err := json.Unmarshal(summaryLines[0], &jsonlSummary); err != nil {
			t.Fatalf("decode JSONL summary: %v", err)
		}
		if !reflect.DeepEqual(cliSummary, jsonlSummary) {
			t.Fatalf("JSONL summary struct mismatch vs CLI summary:\nCLI:   %+v\nJSONL: %+v", cliSummary, jsonlSummary)
		}
		return jsonlSummary
	}

	t.Run("offline_proxy_e2e_golden_with_enforce_gates", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "offline_proxy_e2e.jsonl")
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark",
			"--mode", "proxy-e2e",
			"--golden-only",
			"--enforce-gates",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("offline proxy-e2e golden --enforce-gates failed exit=%d stderr=%q", code, stderr.String())
		}
		sum := assertParity(t, stdout.Bytes(), outPath)
		if sum.Operation != "benchmark_proxy_e2e_offline" || sum.BenchmarkMode != BenchmarkModeProxyE2E {
			t.Fatalf("expected enriched proxy-e2e operation/mode in JSONL summary, got op=%q mode=%q", sum.Operation, sum.BenchmarkMode)
		}
		if !sum.GoldenOnly || !sum.HumanReviewCoverage.GoldenOnly {
			t.Fatalf("expected golden_only=true in JSONL summary, got %+v", sum.HumanReviewCoverage)
		}
		if sum.ProxyE2E == nil || sum.ProxyE2E.ExperimentalCondition != ExperimentalConditionColdIsolated {
			t.Fatalf("expected enriched proxy_e2e metadata in JSONL summary, got %+v", sum.ProxyE2E)
		}
		if sum.RegressionGates == nil || !sum.RegressionGates.AllPass {
			t.Fatalf("expected evaluated regression_gates in JSONL summary, got %+v", sum.RegressionGates)
		}
	})

	t.Run("offline_compiler_golden_with_enforce_gates", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "offline_compiler.jsonl")
		var stdout, stderr bytes.Buffer
		code := RunCLI([]string{
			"benchmark",
			"--golden-only",
			"--enforce-gates",
			"--output", outPath,
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("offline compiler golden --enforce-gates failed exit=%d stderr=%q", code, stderr.String())
		}
		sum := assertParity(t, stdout.Bytes(), outPath)
		if !sum.GoldenOnly || sum.RegressionGates == nil || !sum.RegressionGates.AllPass {
			t.Fatalf("expected golden_only & passing regression_gates in JSONL summary, got golden=%t gates=%+v", sum.GoldenOnly, sum.RegressionGates)
		}
	})

	t.Run("live_proxy_e2e_golden_with_enforce_gates", func(t *testing.T) {
		cases, _, err := LoadBenchmarkCases("")
		if err != nil {
			t.Fatal(err)
		}
		goldenCases, _, err := FilterGolden200Cases(cases)
		if err != nil {
			t.Fatal(err)
		}
		caseOne := goldenCases[0]
		t.Setenv("TEST_R5_P209_KEY", "sk-r5-p209-key")

		mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/config":
				_ = json.NewEncoder(w).Encode(Record{
					"active_profile":   "balanced_main",
					"instance_id":      "inst-r5-p209",
					"policy_revision":  1,
					"profiles":         Record{"balanced_main": Record{"name": "balanced_main", "strategy_preset": "balanced", "has_api_key": true}},
					"effective_policy": Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active"},
				})
			case "/healthz":
				_ = json.NewEncoder(w).Encode(Record{
					"status":          "ok",
					"instance_id":     "inst-r5-p209",
					"policy_revision": 1,
					"proxy_mode":      "active",
					"metrics":         Record{"requests_total": 2},
					"proxy_speed":     Record{"async_warmup": true, "local_fast_path": true, "proxy_mode": "active", "warmup_outstanding": 0},
				})
			case "/api/ledger":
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
				if r.Header.Get("X-Babel-Bypass") == "true" {
					w.Header().Set("X-Babel-Status", "bypass")
					w.Header().Set("X-Babel-Request-Id", "req-p209-a")
					_ = json.NewEncoder(w).Encode(Record{
						"id":      "chatcmpl-p209-a",
						"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
						"usage":   Record{"prompt_tokens": 1000, "completion_tokens": 20},
					})
					return
				}
				w.Header().Set("X-Babel-Status", "adopted")
				w.Header().Set("X-Babel-Request-Id", "req-p209-d")
				_ = json.NewEncoder(w).Encode(Record{
					"id":      "chatcmpl-p209-d",
					"choices": []Record{{"index": 0, "message": Record{"role": "assistant", "content": caseOne.Rubric.ReferenceResponse}}},
					"usage":   Record{"prompt_tokens": 700, "completion_tokens": 20},
				})
			}
		}))
		defer mockProxy.Close()

		outPath := filepath.Join(t.TempDir(), "live_proxy_e2e_gates.jsonl")
		var stdout, stderr bytes.Buffer
		_ = RunCLI([]string{
			"benchmark", "--live",
			"--mode", "proxy-e2e",
			"--golden-only",
			"--enforce-gates",
			"--endpoint", mockProxy.URL,
			"--profile", "balanced_main",
			"--consumer-endpoint", "http://127.0.0.1:9999",
			"--consumer-model", "mock-m",
			"--consumer-key-env", "TEST_R5_P209_KEY",
			"--arms", "A,D",
			"--case-id", caseOne.ID,
			"--max-requests", "10",
			"--output", outPath,
		}, &stdout, &stderr)
		sum := assertParity(t, stdout.Bytes(), outPath)
		if sum.Operation != "benchmark_live_proxy_e2e" || !sum.GoldenOnly || sum.RegressionGates == nil || sum.ProxyE2E == nil {
			t.Fatalf("expected full enriched live proxy-e2e summary with gates in JSONL, got op=%q golden=%t gates=%v proxy_e2e=%v",
				sum.Operation, sum.GoldenOnly, sum.RegressionGates != nil, sum.ProxyE2E != nil)
		}
	})
}
