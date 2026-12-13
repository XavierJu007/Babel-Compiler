package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/pipeline"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestAuditR5_P101_AtomicPolicyRevisionAndDryRunLabSerialization verifies:
// 1. POST /api/logs (action=update_policy) returns BOTH instance_id and the exact atomic
//    policy_revision produced by publishProxyPolicyAtomically (never a stale/re-sampled revision),
//    and HTTP 409 Conflict responses ALSO include instance_id and policy_revision.
// 2. POST /api/dry-run/lab serializes its policy transitions under configMutationMutex via
//    publishProxyPolicyAtomically so concurrent update_policy CAS and Dry-Run Lab transitions
//    produce strictly unique, contiguous policy_revisions with zero lost updates or data races.
func TestAuditR5_P101_AtomicPolicyRevisionAndDryRunLabSerialization(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	mux := newServerMux()

	readHealth := func() (string, uint64) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/healthz failed: %d", rec.Code)
		}
		var doc struct {
			InstanceID     string `json:"instance_id"`
			PolicyRevision uint64 `json:"policy_revision"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}
		return doc.InstanceID, doc.PolicyRevision
	}

	wantInstID, startRev := readHealth()
	if wantInstID == "" {
		t.Fatalf("expected non-empty instance_id on /healthz")
	}

	// Verify 200 and 409 responses on update_policy both include instance_id & exact policy_revision.
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, httptest.NewRequest(http.MethodPost, "/api/logs",
		strings.NewReader(fmt.Sprintf(`{"action":"update_policy","async_warmup":false,"expected_policy_revision":%d}`, startRev))))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching CAS, got %d %s", recOK.Code, recOK.Body.String())
	}
	var okDoc struct {
		InstanceID     string `json:"instance_id"`
		PolicyRevision uint64 `json:"policy_revision"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &okDoc); err != nil {
		t.Fatal(err)
	}
	if okDoc.InstanceID != wantInstID || okDoc.PolicyRevision != startRev+1 {
		t.Fatalf("R5-P1-01 200 receipt mismatch: got %+v want instance_id=%q rev=%d", okDoc, wantInstID, startRev+1)
	}

	recConflict := httptest.NewRecorder()
	mux.ServeHTTP(recConflict, httptest.NewRequest(http.MethodPost, "/api/logs",
		strings.NewReader(fmt.Sprintf(`{"action":"update_policy","async_warmup":true,"expected_policy_revision":%d}`, startRev))))
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale CAS, got %d %s", recConflict.Code, recConflict.Body.String())
	}
	var conflictDoc struct {
		Error                  string `json:"error"`
		InstanceID             string `json:"instance_id"`
		ExpectedPolicyRevision uint64 `json:"expected_policy_revision"`
		PolicyRevision         uint64 `json:"policy_revision"`
	}
	if err := json.Unmarshal(recConflict.Body.Bytes(), &conflictDoc); err != nil {
		t.Fatal(err)
	}
	if conflictDoc.Error != "policy_revision_conflict" || conflictDoc.InstanceID != wantInstID ||
		conflictDoc.ExpectedPolicyRevision != startRev || conflictDoc.PolicyRevision != startRev+1 {
		t.Fatalf("R5-P1-01 409 receipt mismatch: got %+v want instance_id=%q rev=%d", conflictDoc, wantInstID, startRev+1)
	}

	// Concurrent stress test: interleave unconditional update_policy, CAS update_policy,
	// and Dry-Run Lab transitions (start / stop / enable_compression) under -race.
	// Every successful mutation MUST receive its OWN unique revision matching [baseRev+1 .. finalRev].
	_, baseRev := readHealth()
	const workers = 6
	const itersPerWorker = 10

	var (
		mu             sync.Mutex
		seenRevisions  = make(map[uint64]string)
		duplicateErrs  []string
		conflictChecks atomic.Int64
		wg             sync.WaitGroup
	)
	recordRev := func(source string, inst string, rev uint64) {
		mu.Lock()
		defer mu.Unlock()
		if inst != wantInstID {
			duplicateErrs = append(duplicateErrs, fmt.Sprintf("%s returned wrong instance_id=%q (want %q)", source, inst, wantInstID))
		}
		if prev, exists := seenRevisions[rev]; exists {
			duplicateErrs = append(duplicateErrs, fmt.Sprintf("duplicate policy_revision=%d returned by both %s and %s (post-unlock re-sampling race!)", rev, prev, source))
			return
		}
		seenRevisions[rev] = source
	}

	labActions := []string{"start", "stop", "enable_compression"}
	for w := 0; w < workers; w++ {
		workerID := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < itersPerWorker; i++ {
				switch workerID % 3 {
				case 0:
					// Unconditional update_policy toggling async_warmup.
					asyncVal := (i % 2) == 0
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs",
						strings.NewReader(fmt.Sprintf(`{"action":"update_policy","async_warmup":%v}`, asyncVal))))
					if rec.Code != http.StatusOK {
						mu.Lock()
						duplicateErrs = append(duplicateErrs, fmt.Sprintf("update_policy unexpected status %d: %s", rec.Code, rec.Body.String()))
						mu.Unlock()
						return
					}
					var resp struct {
						InstanceID      string         `json:"instance_id"`
						PolicyRevision  uint64         `json:"policy_revision"`
						EffectivePolicy map[string]any `json:"effective_policy"`
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
						mu.Lock()
						duplicateErrs = append(duplicateErrs, err.Error())
						mu.Unlock()
						return
					}
					if gotAsync, ok := resp.EffectivePolicy["async_warmup"].(bool); !ok || gotAsync != asyncVal {
						mu.Lock()
						duplicateErrs = append(duplicateErrs, fmt.Sprintf("update_policy receipt effective_policy.async_warmup=%v want %v at rev=%d", resp.EffectivePolicy["async_warmup"], asyncVal, resp.PolicyRevision))
						mu.Unlock()
					}
					recordRev(fmt.Sprintf("update_policy[w%d,i%d]", workerID, i), resp.InstanceID, resp.PolicyRevision)
				case 1:
					// Dry-Run Lab transitions serialized under configMutationMutex.
					act := labActions[i%len(labActions)]
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab",
						strings.NewReader(fmt.Sprintf(`{"action":%q}`, act))))
					if rec.Code != http.StatusOK {
						mu.Lock()
						duplicateErrs = append(duplicateErrs, fmt.Sprintf("dry-run/lab %s unexpected status %d: %s", act, rec.Code, rec.Body.String()))
						mu.Unlock()
						return
					}
					var resp struct {
						InstanceID     string `json:"instance_id"`
						PolicyRevision uint64 `json:"policy_revision"`
						ProxyMode      string `json:"proxy_mode"`
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
						mu.Lock()
						duplicateErrs = append(duplicateErrs, err.Error())
						mu.Unlock()
						return
					}
					recordRev(fmt.Sprintf("dry_run_lab(%s)[w%d,i%d]", act, workerID, i), resp.InstanceID, resp.PolicyRevision)
				case 2:
					// CAS update_policy racing against concurrent writers: must either succeed with unique rev or 409 cleanly.
					curRev := snapshotProxyPolicy().Revision
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs",
						strings.NewReader(fmt.Sprintf(`{"action":"update_policy","local_fast_path":%v,"expected_policy_revision":%d}`, (i%2) == 0, curRev))))
					switch rec.Code {
					case http.StatusOK:
						var resp struct {
							InstanceID     string `json:"instance_id"`
							PolicyRevision uint64 `json:"policy_revision"`
						}
						_ = json.Unmarshal(rec.Body.Bytes(), &resp)
						if resp.PolicyRevision != curRev+1 {
							mu.Lock()
							duplicateErrs = append(duplicateErrs, fmt.Sprintf("CAS succeeded with rev=%d, expected exactly curRev+1=%d", resp.PolicyRevision, curRev+1))
							mu.Unlock()
						}
						recordRev(fmt.Sprintf("cas_update[w%d,i%d]", workerID, i), resp.InstanceID, resp.PolicyRevision)
					case http.StatusConflict:
						var cResp struct {
							Error          string `json:"error"`
							InstanceID     string `json:"instance_id"`
							PolicyRevision uint64 `json:"policy_revision"`
						}
						_ = json.Unmarshal(rec.Body.Bytes(), &cResp)
						if cResp.Error != "policy_revision_conflict" || cResp.InstanceID != wantInstID || cResp.PolicyRevision <= curRev {
							mu.Lock()
							duplicateErrs = append(duplicateErrs, fmt.Sprintf("invalid concurrent 409 payload: %+v (expected rev > %d)", cResp, curRev))
							mu.Unlock()
						}
						conflictChecks.Add(1)
					default:
						mu.Lock()
						duplicateErrs = append(duplicateErrs, fmt.Sprintf("CAS unexpected HTTP %d: %s", rec.Code, rec.Body.String()))
						mu.Unlock()
					}
				}
			}
		}()
	}
	wg.Wait()

	if len(duplicateErrs) > 0 {
		t.Fatalf("R5-P1-01 concurrency violations (%d): %s", len(duplicateErrs), strings.Join(duplicateErrs, "; "))
	}
	_, finalRev := readHealth()
	expectedCount := int(finalRev - baseRev)
	if len(seenRevisions) != expectedCount {
		t.Fatalf("R5-P1-01 revision gap: recorded %d unique revisions, finalRev-baseRev=%d (base=%d final=%d)",
			len(seenRevisions), expectedCount, baseRev, finalRev)
	}
	for rev := baseRev + 1; rev <= finalRev; rev++ {
		if _, ok := seenRevisions[rev]; !ok {
			t.Fatalf("R5-P1-01 missing revision %d in contiguous range [%d..%d]", rev, baseRev+1, finalRev)
		}
	}
}

// TestAuditR5_P201_NoToolDescriptionDoubleCountingAcrossModes verifies that requests containing
// short tool descriptions, long compressible tool descriptions, nested parameter descriptions,
// protected cached tools, and mixed pruned + unmodified schemas count every tool token ONCE
// across live, dry-run, and passthrough modes — strictly invariant to wantToolsLogJSON.
func TestAuditR5_P201_NoToolDescriptionDoubleCountingAcrossModes(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const enc = "o200k_base"
	// Upstream returns NO usage so X-Babel-Request-Original-Tokens / Sent-Tokens reflect local accounting directly.
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-r5-p201","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstreamSrv.Close()

	longToolDesc := "Retrieve   detailed   production   cluster   inventory,   node   utilization   metrics,   and   deployment   health   snapshots   for   the   specified   region   and   namespace."
	shortToolDesc := "Lookup account by ID."
	nestedLongParamDesc := "Filter   expression   restricting   the   returned   inventory   rows   by   environment,   availability   zone,   or   service   tier   identifier."

	makeRichTools := func() []any {
		return []any{
			// 1. Protected cached tool with both short & long descriptions.
			map[string]any{
				"type":          "function",
				"cache_control": map[string]any{"type": "ephemeral"},
				"function": map[string]any{
					"name":        "protected_audit_log",
					"description": "Protected tool description that must remain untouched because of cache_control prefix protection.",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"trace_id": map[string]any{"type": "string", "description": "Unique trace identifier."},
						},
					},
				},
			},
			// 2. Unprotected clean tool with short description + nested description.
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "unchanged_lookup",
					"description": shortToolDesc,
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"account_id": map[string]any{"type": "string", "description": "Account identifier string."},
						},
						"required": []string{"account_id"},
					},
				},
			},
			// 3. Unprotected dirty tool with long compressible description + nested long param description + prunable schema keys.
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "dirty_cluster_inventory",
					"description": longToolDesc,
					"parameters": map[string]any{
						"type":        "object",
						"readOnly":    false,
						"writeOnly":   false,
						"nullable":    false,
						"$defs":       map[string]any{},
						"definitions": map[string]any{},
						"properties": map[string]any{
							"filter": map[string]any{"type": "string", "description": nestedLongParamDesc, "deprecated": false},
						},
					},
				},
			},
		}
	}

	expectedToolsOrig := measureRawToolsTokens(map[string]any{"tools": makeRichTools()}, enc)
	if expectedToolsOrig <= 0 {
		t.Fatalf("expected positive expectedToolsOrig")
	}

	shortUser := "status?"
	shortUserTok := countProxyTokens(shortUser, enc)
	extraSystem := strings.Repeat("Follow these structured service operational rules carefully. ", 5) +
		"\n```json\n{\n  \"service\":   \"billing\",\n  \"retries\":   3,\n  \"timeout\":   30,\n  \"region\":    \"us-west-2\"\n}\n```"
	extraSystemTok := countProxyTokens(extraSystem, enc)

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstreamSrv.URL + "/v1",
				TokenEncoding:  enc,
				StrategyPreset: "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	boolPtr := func(b bool) *bool { return &b }
	_ = updateProxyPolicy(proxyPolicyPatch{
		CompressToolDescriptions: boolPtr(true),
		LocalFastPath:            boolPtr(true),
		SkipCacheControl:         boolPtr(true),
	})
	mux := newServerMux()

	sendReq := func(t *testing.T, withExtraSystem bool, dryRun bool, proxyMode string) (reqOrig, reqSent, saved, drySaved int) {
		t.Helper()
		modeStr := proxyMode
		_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: &modeStr})
		msgs := []map[string]any{{"role": "user", "content": shortUser}}
		if withExtraSystem {
			msgs = []map[string]any{
				{"role": "system", "content": extraSystem},
				{"role": "user", "content": shortUser},
			}
		}
		body, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": msgs,
			"tools":    makeRichTools(),
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-test")
		if dryRun {
			req.Header.Set("X-Babel-Dry-Run", "true")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("proxy request failed (extra=%v dry=%v mode=%s): %d %s", withExtraSystem, dryRun, proxyMode, rec.Code, rec.Body.String())
		}
		reqOrig, _ = strconv.Atoi(rec.Header().Get("X-Babel-Request-Original-Tokens"))
		reqSent, _ = strconv.Atoi(rec.Header().Get("X-Babel-Request-Sent-Tokens"))
		saved, _ = strconv.Atoi(rec.Header().Get("X-Babel-Saved-Tokens"))
		drySaved, _ = strconv.Atoi(rec.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
		return reqOrig, reqSent, saved, drySaved
	}

	wantBaseOrig := shortUserTok + expectedToolsOrig
	wantWithSysOrig := shortUserTok + extraSystemTok + expectedToolsOrig

	// 1. Live mode WITHOUT extra logged block (wantToolsLogJSON=true)
	liveAOrig, liveASent, liveASaved, _ := sendReq(t, false, false, "active")
	if liveAOrig != wantBaseOrig {
		t.Fatalf("R5-P2-01 live(wantToolsLogJSON=true) double-counted tools: got orig=%d want=%d (user=%d tools=%d)",
			liveAOrig, wantBaseOrig, shortUserTok, expectedToolsOrig)
	}
	if liveASaved <= 0 || liveAOrig-liveASent != liveASaved {
		t.Fatalf("R5-P2-01 live(wantToolsLogJSON=true) arithmetic mismatch: orig=%d sent=%d saved=%d", liveAOrig, liveASent, liveASaved)
	}

	// 2. Live mode WITH extra logged block (wantToolsLogJSON=false)
	liveBOrig, liveBSent, liveBSaved, _ := sendReq(t, true, false, "active")
	if liveBOrig != wantWithSysOrig {
		t.Fatalf("R5-P2-01 live(wantToolsLogJSON=false) double-counted tools: got orig=%d want=%d", liveBOrig, wantWithSysOrig)
	}
	if liveBSaved <= 0 || liveBOrig-liveBSent != liveBSaved {
		t.Fatalf("R5-P2-01 live(wantToolsLogJSON=false) arithmetic mismatch: orig=%d sent=%d saved=%d", liveBOrig, liveBSent, liveBSaved)
	}

	// 3. Dry-Run mode (both without & with extra logged block) must match exact same non-double-counted denominator!
	dryAOrig, dryASent, _, dryASaved := sendReq(t, false, true, "dry_run")
	if dryAOrig != wantBaseOrig || dryASent != wantBaseOrig || dryASaved <= 0 {
		t.Fatalf("R5-P2-01 dry-run(wantToolsLogJSON=true) mismatch: got orig=%d sent=%d drySaved=%d wantOrig=%d",
			dryAOrig, dryASent, dryASaved, wantBaseOrig)
	}
	dryBOrig, dryBSent, _, dryBSaved := sendReq(t, true, true, "dry_run")
	if dryBOrig != wantWithSysOrig || dryBSent != wantWithSysOrig || dryBSaved <= 0 {
		t.Fatalf("R5-P2-01 dry-run(wantToolsLogJSON=false) mismatch: got orig=%d sent=%d drySaved=%d wantOrig=%d",
			dryBOrig, dryBSent, dryBSaved, wantWithSysOrig)
	}

	// 4. Passthrough mode must match exact same non-double-counted denominator!
	passOrig, passSent, passSaved, _ := sendReq(t, false, false, "passthrough")
	if passOrig != wantBaseOrig || passSent != wantBaseOrig || passSaved != 0 {
		t.Fatalf("R5-P2-01 passthrough double-counted tools: got orig=%d sent=%d saved=%d wantOrig=%d",
			passOrig, passSent, passSaved, wantBaseOrig)
	}

	// 5. All-unmodified tools (no schema pruning AND no description compression in local_only mode with compress_tool_descriptions=false):
	//    verifies the !toolsAfterMeasured branch also counts descriptions + schemas ONCE.
	activeMode := "active"
	_ = updateProxyPolicy(proxyPolicyPatch{
		ProxyMode:                &activeMode,
		CompressToolDescriptions: boolPtr(false),
	})
	cleanOnlyTools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "clean_tool",
				"description": "Concise clean description without redundant whitespace that stays unchanged in local-only mode.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id": map[string]any{"type": "string", "description": "Short ID description."},
					},
				},
			},
		},
	}
	cleanToolsOrig := measureRawToolsTokens(map[string]any{"tools": cleanOnlyTools}, enc)
	cleanBody, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": []map[string]any{{"role": "user", "content": shortUser}},
		"tools":    cleanOnlyTools,
	})
	cleanReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(cleanBody))
	cleanReq.Header.Set("Content-Type", "application/json")
	cleanReq.Header.Set("Authorization", "Bearer sk-test")
	cleanRec := httptest.NewRecorder()
	mux.ServeHTTP(cleanRec, cleanReq)
	if cleanRec.Code != http.StatusOK {
		t.Fatalf("clean-only tools request failed: %d %s", cleanRec.Code, cleanRec.Body.String())
	}
	cleanGotOrig, _ := strconv.Atoi(cleanRec.Header().Get("X-Babel-Request-Original-Tokens"))
	if cleanGotOrig != shortUserTok+cleanToolsOrig {
		t.Fatalf("R5-P2-01 unmodified tools double-counted descriptions: got orig=%d want=%d (user=%d tools=%d)",
			cleanGotOrig, shortUserTok+cleanToolsOrig, shortUserTok, cleanToolsOrig)
	}
}

// TestAuditR5_P204_ConsumerOnlyVsPaidVsFreeLocalCompilerPricing verifies all 3 pricing regimes:
// 1. Paid compiler rate -> compiler_cost_known=true, cost > 0, pricing_basis="model_snapshot".
// 2. Explicitly free $0.00 local compiler rate -> compiler_cost_known=true, cost == 0, pricing_basis="model_snapshot".
// 3. Consumer-only profile with unconfigured compiler -> compiler_cost_known=false, pricing_basis="unknown",
//    NEVER compiler_cost_known=true with $0.00 (and /healthz roi.compiler_pricing_configured=false).
func TestAuditR5_P204_ConsumerOnlyVsPaidVsFreeLocalCompilerPricing(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// --- Unit checks on resolveModelCallPricing ---
	snapPaid, basisPaid := resolveModelCallPricing(Profile{
		Name:                   "paid",
		Model:                  "deepseek-chat",
		CompilerInputUSDPer1M:  0.28,
		CompilerOutputUSDPer1M: 0.42,
		ConsumerInputUSDPer1M:  15.0,
	}, nil)
	if !snapPaid.CompilerConfigured || !snapPaid.ConsumerConfigured || !snapPaid.HasCompilerPricing() || basisPaid != telemetry.PricingBasisModelSnapshot {
		t.Fatalf("paid compiler pricing resolution failed: snap=%+v basis=%q", snapPaid, basisPaid)
	}

	snapFreeOllama, basisFreeOllama := resolveModelCallPricing(Profile{
		Name:                  "local-ollama",
		Model:                 "ollama/qwen2.5:7b",
		ConsumerInputUSDPer1M: 15.0,
	}, nil)
	if !snapFreeOllama.CompilerConfigured || !snapFreeOllama.HasCompilerPricing() || snapFreeOllama.CompilerInputUSDPer1M != 0 || basisFreeOllama != telemetry.PricingBasisModelSnapshot {
		t.Fatalf("free local Ollama compiler resolution failed: snap=%+v basis=%q", snapFreeOllama, basisFreeOllama)
	}

	zeroRates := ModelRateMap{"my-local-model": {InputUSDPer1M: 0, OutputUSDPer1M: 0}}
	snapFreeExplicit, basisFreeExplicit := resolveModelCallPricing(Profile{
		Name:                  "local-explicit",
		Model:                 "my-local-model",
		ConsumerInputUSDPer1M: 15.0,
		ModelRates:            &zeroRates,
	}, nil)
	if !snapFreeExplicit.CompilerConfigured || !snapFreeExplicit.HasCompilerPricing() || basisFreeExplicit != telemetry.PricingBasisModelSnapshot {
		t.Fatalf("explicit $0.00 ModelRates compiler resolution failed: snap=%+v basis=%q", snapFreeExplicit, basisFreeExplicit)
	}

	snapConsumerOnly, basisConsumerOnly := resolveModelCallPricing(Profile{
		Name:                  "consumer-only",
		Model:                 "custom-paid-compiler",
		ConsumerInputUSDPer1M: 15.0,
	}, nil)
	if snapConsumerOnly.CompilerConfigured || snapConsumerOnly.HasCompilerPricing() || !snapConsumerOnly.ConsumerConfigured || basisConsumerOnly != telemetry.PricingBasisUnknown {
		t.Fatalf("R5-P2-04 violation: consumer-only profile must NOT mark compiler configured/known: snap=%+v basis=%q", snapConsumerOnly, basisConsumerOnly)
	}

	// --- End-to-end HTTP proxy + /api/ledger?request_id=... + /healthz verification across all 3 cases ---
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		full := ""
		for _, m := range body.Messages {
			full += m.Content + "\n"
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(full, "语义对照审阅器") {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":40,"completion_tokens":10}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Concise policy: keep retries=3, timeout=30s."}}],"usage":{"prompt_tokens":120,"completion_tokens":20}}`))
	}))
	defer compilerSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-p204","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":80,"completion_tokens":5}}`))
	}))
	defer upstreamSrv.Close()

	cases := []struct {
		name              string
		profile           Profile
		wantCompKnown     bool
		wantCompCostGT0   bool
		wantCallBasis     string
		wantHealthCompCfg bool
		wantHealthConsCfg bool
	}{
		{
			name: "paid_compiler",
			profile: Profile{
				Name:                   "paid",
				BaseURL:                compilerSrv.URL + "/v1/chat/completions",
				APIKey:                 "comp-k",
				Model:                  "deepseek-chat",
				UpstreamOpenAI:         upstreamSrv.URL + "/v1",
				ValidationMode:         "compare",
				CompilerInputUSDPer1M:  0.28,
				CompilerOutputUSDPer1M: 0.42,
				ConsumerInputUSDPer1M:  15.0,
			},
			wantCompKnown:     true,
			wantCompCostGT0:   true,
			wantCallBasis:     telemetry.PricingBasisModelSnapshot,
			wantHealthCompCfg: true,
			wantHealthConsCfg: true,
		},
		{
			name: "free_local_ollama_compiler",
			profile: Profile{
				Name:                  "free-local",
				BaseURL:               compilerSrv.URL + "/v1/chat/completions",
				APIKey:                "ollama",
				Model:                 "ollama/qwen2.5:7b",
				UpstreamOpenAI:        upstreamSrv.URL + "/v1",
				ValidationMode:        "compare",
				ConsumerInputUSDPer1M: 15.0,
			},
			wantCompKnown:     true,
			wantCompCostGT0:   false,
			wantCallBasis:     telemetry.PricingBasisModelSnapshot,
			wantHealthCompCfg: true,
			wantHealthConsCfg: true,
		},
		{
			name: "consumer_only_unconfigured_compiler",
			profile: Profile{
				Name:                  "consumer-only",
				BaseURL:               compilerSrv.URL + "/v1/chat/completions",
				APIKey:                "comp-k",
				Model:                 "custom-paid-compiler",
				UpstreamOpenAI:        upstreamSrv.URL + "/v1",
				ValidationMode:        "compare",
				ConsumerInputUSDPer1M: 15.0,
			},
			wantCompKnown:     false,
			wantCompCostGT0:   false,
			wantCallBasis:     telemetry.PricingBasisUnknown,
			wantHealthCompCfg: false,
			wantHealthConsCfg: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProxyState(t)
			resetProxySpeedVars(t)
			if err := writeConfigFile(Config{
				ActiveProfile: tc.profile.Name,
				Profiles:      map[string]Profile{tc.profile.Name: tc.profile},
			}); err != nil {
				t.Fatal(err)
			}
			boolPtr := func(b bool) *bool { return &b }
			_ = updateProxyPolicy(proxyPolicyPatch{
				AsyncWarmup:   boolPtr(false),
				LocalFastPath: boolPtr(false),
			})
			mux := newServerMux()

			prompt := "You are an experienced systems reliability engineer enforcing strict operational rules: always preserve retries=3 and timeout=30s across every staging and production cluster rollout without exception."
			body, _ := json.Marshal(map[string]any{
				"model": "gpt-4o",
				"messages": []map[string]any{
					{"role": "system", "content": prompt},
					{"role": "user", "content": "run"},
				},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-user")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("proxy failed: %d %s", rec.Code, rec.Body.String())
			}
			reqID := rec.Header().Get("X-Babel-Request-Id")
			if reqID == "" {
				t.Fatalf("missing X-Babel-Request-Id")
			}

			ledgerRec := httptest.NewRecorder()
			mux.ServeHTTP(ledgerRec, httptest.NewRequest(http.MethodGet, "/api/ledger?request_id="+reqID, nil))
			if ledgerRec.Code != http.StatusOK {
				t.Fatalf("/api/ledger failed: %d %s", ledgerRec.Code, ledgerRec.Body.String())
			}
			var lookup telemetry.RequestLedgerLookup
			if err := json.Unmarshal(ledgerRec.Body.Bytes(), &lookup); err != nil {
				t.Fatalf("decode ledger lookup: %v", err)
			}
			if !lookup.Found || len(lookup.ModelCalls) == 0 {
				t.Fatalf("expected correlated model call for %s, got %+v", reqID, lookup)
			}
			if lookup.OperatingCost.CompilerInputTokens <= 0 || lookup.OperatingCost.ValidatorInputTokens <= 0 {
				t.Fatalf("%s: expected both compiler and validator calls recorded, got %+v", tc.name, lookup.OperatingCost)
			}
			if lookup.OperatingCost.CompilerCostKnown != tc.wantCompKnown || lookup.OperatingCost.ValidatorCostKnown != tc.wantCompKnown {
				t.Fatalf("%s: compiler_cost_known=%v validator_cost_known=%v want %v (op=%+v call=%+v)",
					tc.name, lookup.OperatingCost.CompilerCostKnown, lookup.OperatingCost.ValidatorCostKnown, tc.wantCompKnown, lookup.OperatingCost, lookup.ModelCalls[0])
			}
			if tc.wantCompCostGT0 && lookup.OperatingCost.CompilerCostUSD <= 0 {
				t.Fatalf("%s: expected compiler_cost_usd > 0, got %+v", tc.name, lookup.OperatingCost)
			}
			if !tc.wantCompCostGT0 && lookup.OperatingCost.CompilerCostUSD != 0 {
				t.Fatalf("%s: expected compiler_cost_usd == 0, got %+v", tc.name, lookup.OperatingCost)
			}
			if lookup.ModelCalls[0].PricingBasis != tc.wantCallBasis {
				t.Fatalf("%s: model_calls[0].pricing_basis=%q want %q", tc.name, lookup.ModelCalls[0].PricingBasis, tc.wantCallBasis)
			}
			if lookup.ModelCalls[0].Pricing.CompilerConfigured != tc.wantCompKnown {
				t.Fatalf("%s: model_calls[0].pricing.compiler_pricing_configured=%v want %v",
					tc.name, lookup.ModelCalls[0].Pricing.CompilerConfigured, tc.wantCompKnown)
			}

			healthRec := httptest.NewRecorder()
			mux.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			var healthDoc struct {
				ROI struct {
					CompilerPricingConfigured bool `json:"compiler_pricing_configured"`
					ConsumerPricingConfigured bool `json:"consumer_pricing_configured"`
				} `json:"roi"`
			}
			if err := json.Unmarshal(healthRec.Body.Bytes(), &healthDoc); err != nil {
				t.Fatalf("decode /healthz: %v", err)
			}
			if healthDoc.ROI.CompilerPricingConfigured != tc.wantHealthCompCfg || healthDoc.ROI.ConsumerPricingConfigured != tc.wantHealthConsCfg {
				t.Fatalf("%s: /healthz roi pricing flags mismatch: got comp=%v cons=%v, want comp=%v cons=%v",
					tc.name, healthDoc.ROI.CompilerPricingConfigured, healthDoc.ROI.ConsumerPricingConfigured, tc.wantHealthCompCfg, tc.wantHealthConsCfg)
			}
		})
	}
}

// TestAuditR5_P207_CachedPostRepairValidationAndDuplicateBackRefEvidence verifies:
// 1. Cached post-repair validation records status="reused_validation" (NEVER fresh "passed")
//    with final_disposition="adopted_after_repair" — and executed=false when zero fresh
//    validation calls ran (initial negative-cache hit + cached post-repair pass).
// 2. Duplicate tool-result back-reference deduplication emits method="duplicate_backref"
//    with truthful description ("重复内容引用去重（内容哈希一致，未运行语义审计）").
func TestAuditR5_P207_CachedPostRepairValidationAndDuplicateBackRefEvidence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			_, _ = w.Write([]byte(`{"id":"msg_r5_p207","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":4}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl-r5-p207","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":80,"completion_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	var auditCalls atomic.Int64
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		fullPrompt := ""
		for _, m := range body.Messages {
			fullPrompt += m.Content + "\n"
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(fullPrompt, "语义对照审阅器") {
			auditCalls.Add(1)
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":40,"completion_tokens":10}}`))
			return
		}
		if strings.Contains(fullPrompt, "missing_issues") {
			// Literal repair restores https://api.example.com/v2/orders while staying shorter than original.
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Order auditor: validate https://api.example.com/v2/orders (status=200, latency<=250ms) before rollout."}}],"usage":{"prompt_tokens":80,"completion_tokens":20}}`))
			return
		}
		// Initial compile drops https://api.example.com/v2/orders to trigger deterministic failure -> literal repair!
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Order auditor: validate status=200, latency<=250ms before rollout."}}],"usage":{"prompt_tokens":90,"completion_tokens":18}}`))
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "r5-p207",
		Profiles: map[string]Profile{
			"r5-p207": {
				Name:              "r5-p207",
				BaseURL:           compilerSrv.URL + "/v1/chat/completions",
				APIKey:            "comp-key",
				Model:             "deepseek-chat",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				TokenEncoding:     "cl100k_base",
				ValidationMode:    "compare",
				StrategyPreset:    "balanced",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxyPolicyMu.Lock()
	proxyValidationCacheTTL = 5 * time.Minute
	proxyNegativeCacheTTL = 5 * time.Minute
	proxyPolicyMu.Unlock()
	boolPtr := func(b bool) *bool { return &b }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:        boolPtr(false),
		LocalFastPath:      boolPtr(false),
		AutoRepairLiterals: boolPtr(true),
	})
	mux := newServerMux()

	prompt := "You are an experienced distributed systems order auditor responsible for validating every downstream API response from https://api.example.com/v2/orders and confirming that HTTP status=200 and end-to-end latency<=250ms before marking deployment rollouts healthy across production clusters."
	sendAnthropic := func() (string, telemetry.StageTiming) {
		t.Helper()
		clearProxyLogs()
		body, _ := json.Marshal(map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 32,
			"system":     prompt,
			"messages":   []map[string]any{{"role": "user", "content": "go"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "anth-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "adopted" {
			t.Fatalf("anthropic request failed: code=%d status=%q body=%s", rec.Code, rec.Header().Get("X-Babel-Status"), rec.Body.String())
		}
		lr := httptest.NewRecorder()
		mux.ServeHTTP(lr, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
		var logsDoc struct {
			Logs []ProxyLog `json:"logs"`
		}
		_ = json.Unmarshal(lr.Body.Bytes(), &logsDoc)
		if len(logsDoc.Logs) == 0 {
			t.Fatalf("missing proxy log")
		}
		for _, st := range logsDoc.Logs[0].Stages {
			if st.Name == "validate" {
				return rec.Header().Get("X-Babel-Request-Id"), st
			}
		}
		t.Fatalf("missing validate stage in %+v", logsDoc.Logs[0].Stages)
		return "", telemetry.StageTiming{}
	}

	// Request 1: Cold seed -> initial validation fails fresh (puts broken in negativeCache),
	// literal repair runs, post-repair validation runs fresh and passes (puts repaired in validationCache).
	_, stCold := sendAnthropic()
	if !stCold.Executed || stCold.Status != pipeline.StageStatusPassed || stCold.FinalDisposition != "adopted_after_repair" {
		t.Fatalf("seed repair request expected executed=true status=passed final_disposition=adopted_after_repair, got %+v", stCold)
	}
	auditsAfterSeed := auditCalls.Load()
	if auditsAfterSeed != 1 {
		t.Fatalf("expected exactly 1 fresh post-repair auditor call on cold seed, got %d", auditsAfterSeed)
	}

	// --- Part 1a: Initial fresh FAIL -> literal repair -> CACHED post-repair validation ---
	// Evict diskCache & negativeCache while retaining validationCache (repaired candidate already validated).
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	cacheMutex.Unlock()
	negativeCache = newNegativeCacheStore(negativeCacheCapacity)

	_, stCachedRepairAfterFreshFail := sendAnthropic()
	if auditCalls.Load() != auditsAfterSeed {
		t.Fatalf("expected post-repair validation cache hit to skip fresh auditor call, got audits=%d (was %d)", auditCalls.Load(), auditsAfterSeed)
	}
	if stCachedRepairAfterFreshFail.Status != pipeline.StageStatusReusedValidation {
		t.Fatalf("R5-P2-07 violation: cached post-repair validation must report status=reused_validation (NOT passed), got %+v", stCachedRepairAfterFreshFail)
	}
	if stCachedRepairAfterFreshFail.FinalDisposition != "adopted_after_repair" {
		t.Fatalf("R5-P2-07 expected final_disposition=adopted_after_repair, got %+v", stCachedRepairAfterFreshFail)
	}
	if n := len(stCachedRepairAfterFreshFail.Attempts); n < 3 ||
		stCachedRepairAfterFreshFail.Attempts[0].Status != "failed" ||
		stCachedRepairAfterFreshFail.Attempts[1].Method != "literal_repair" ||
		stCachedRepairAfterFreshFail.Attempts[n-1].Status != "reused_validation" {
		t.Fatalf("R5-P2-07 expected attempts [failed -> literal_repair -> reused_validation], got %+v", stCachedRepairAfterFreshFail.Attempts)
	}

	// --- Part 1b: Initial negativeCache HIT -> literal repair -> CACHED post-repair validation (ZERO fresh validation!) ---
	// Evict ONLY diskCache while retaining BOTH negativeCache (broken) and validationCache (repaired).
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	cacheMutex.Unlock()

	_, stFullyCachedRepair := sendAnthropic()
	if auditCalls.Load() != auditsAfterSeed {
		t.Fatalf("expected zero fresh auditor calls when both negative and post-repair caches hit, got %d", auditCalls.Load())
	}
	if stFullyCachedRepair.Executed {
		t.Fatalf("R5-P2-07 violation: fully cached repair validation must report executed=false, got %+v", stFullyCachedRepair)
	}
	if stFullyCachedRepair.Status != pipeline.StageStatusReusedValidation || stFullyCachedRepair.Method != "reused_validation" || stFullyCachedRepair.FinalDisposition != "adopted_after_repair" {
		t.Fatalf("R5-P2-07 violation: unexpected fully cached repair stage: %+v", stFullyCachedRepair)
	}
	if n := len(stFullyCachedRepair.Attempts); n < 3 ||
		stFullyCachedRepair.Attempts[0].Status != "reused_rejection" ||
		stFullyCachedRepair.Attempts[1].Method != "literal_repair" ||
		stFullyCachedRepair.Attempts[n-1].Status != "reused_validation" {
		t.Fatalf("R5-P2-07 expected attempts [reused_rejection -> literal_repair -> reused_validation], got %+v", stFullyCachedRepair.Attempts)
	}

	// --- Part 2: Duplicate-ref back-reference deduplication emits method="duplicate_backref" ---
	clearProxyLogs()
	distillOff := "off"
	keepRecent := 2
	_ = updateProxyPolicy(proxyPolicyPatch{
		LocalFastPath:        boolPtr(true),
		CompressToolResults:  boolPtr(true),
		ToolResultDistill:    &distillOff,
		ToolResultKeepRecent: &keepRecent,
	})
	// Use unique non-repetitive prose lines so local line-folding does not fire; only duplicate back-ref applies.
	var dupBuilder strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&dupBuilder, "Shard-%02d billing status report: primary node healthy, active connections=%d, checksum=abc%04d.\n", i+1, 100+i*7, 1000+i*13)
	}
	dupToolOutput := dupBuilder.String()
	dupBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{"role": "user", "content": "turn 1"},
			{"role": "assistant", "content": "", "tool_calls": []map[string]any{{"id": "call_old", "type": "function", "function": map[string]any{"name": "read_status", "arguments": "{}"}}}},
			{"role": "tool", "tool_call_id": "call_old", "content": dupToolOutput},
			{"role": "user", "content": "turn 2"},
			{"role": "assistant", "content": "", "tool_calls": []map[string]any{{"id": "call_new", "type": "function", "function": map[string]any{"name": "read_status", "arguments": "{}"}}}},
			{"role": "tool", "tool_call_id": "call_new", "content": dupToolOutput},
			{"role": "user", "content": "summarize"},
		},
	})
	dupReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(dupBody))
	dupReq.Header.Set("Content-Type", "application/json")
	dupReq.Header.Set("Authorization", "Bearer sk-user")
	dupRec := httptest.NewRecorder()
	mux.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK || dupRec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("duplicate back-ref request failed: code=%d status=%q body=%s", dupRec.Code, dupRec.Header().Get("X-Babel-Status"), dupRec.Body.String())
	}

	dupLogsRec := httptest.NewRecorder()
	mux.ServeHTTP(dupLogsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=openai", nil))
	var dupLogs struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(dupLogsRec.Body.Bytes(), &dupLogs)
	if len(dupLogs.Logs) == 0 {
		t.Fatalf("missing proxy log for duplicate back-ref request")
	}
	logEntry := dupLogs.Logs[0]
	if logEntry.ValidationMethod != "duplicate_backref" {
		t.Fatalf("R5-P2-07 violation: expected ProxyLog.ValidationMethod=duplicate_backref, got %q", logEntry.ValidationMethod)
	}
	wantDetail := "重复内容引用去重（内容哈希一致，未运行语义审计）"
	foundDupStage := false
	for _, st := range logEntry.Stages {
		if st.Name == "validate" {
			foundDupStage = true
			if st.Method != "duplicate_backref" || st.Detail != wantDetail {
				t.Fatalf("R5-P2-07 violation: duplicate back-ref validate stage got method=%q detail=%q, want method=duplicate_backref detail=%q",
					st.Method, st.Detail, wantDetail)
			}
			if len(st.Attempts) == 0 || st.Attempts[0].Method != "duplicate_backref" {
				t.Fatalf("R5-P2-07 violation: expected attempt method=duplicate_backref, got %+v", st.Attempts)
			}
		}
	}
	if !foundDupStage {
		t.Fatalf("missing validate stage in duplicate back-ref log: %+v", logEntry.Stages)
	}
	foundWhy := false
	for _, bullet := range logEntry.WhyAdopted {
		if strings.Contains(bullet, wantDetail) {
			foundWhy = true
			break
		}
	}
	if !foundWhy {
		t.Fatalf("R5-P2-07 expected WhyAdopted to contain truthful duplicate_backref description %q, got %+v", wantDetail, logEntry.WhyAdopted)
	}
}
