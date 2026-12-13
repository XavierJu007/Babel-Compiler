package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestAuditR3_AP102_PassthroughMixedBlockDenominatorAndTruthfulProviderProvenance verifies A-P1-02:
// 1. Explicit passthrough mode includes ALL collected long + short blocks in OriginalTokens and X-Babel-Request-Original-Tokens.
// 2. Provider provenance ("provider") is ONLY assigned when that exact stored token value equals UpstreamPromptTokens.
// 3. Compressed live requests keep Original="tokenizer" (local), Sent="provider" (matching UpstreamPromptTokens), Savings="estimated".
// 4. Dry-Run requests keep Original/Sent local ("tokenizer") and NEVER label local counts as "provider".
func TestAuditR3_AP102_PassthroughMixedBlockDenominatorAndTruthfulProviderProvenance(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var providerPromptTokens atomic.Int64
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pt := providerPromptTokens.Load()
		if pt > 0 {
			_, _ = fmt.Fprintf(w, `{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":%d,"output_tokens":4}}`, pt)
		} else {
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}]}`))
		}
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                  "main",
				UpstreamAnthropic:     upstreamSrv.URL,
				TokenEncoding:         "cl100k_base",
				StrategyPreset:        "local_only",
				ConsumerInputUSDPer1M: 3.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	mux := newServerMux()

	// Mixed prompt: long eligible system prompt (spaced JSON compressible locally) + short user message ("hi").
	longSystem := strings.Repeat("Please follow these detailed engineering guidelines carefully and concisely. ", 12) +
		"\n\n```json\n{\n  \"service\":   \"babel\",\n  \"region\":    \"us-east-1\",\n  \"retries\":   3,\n  \"enabled\":   true\n}\n```\n" +
		strings.Repeat("Remember to always return deterministic structured responses. ", 8)
	shortUser := "hi"
	expectedLongTok := countProxyTokens(longSystem, "cl100k_base")
	expectedShortTok := countProxyTokens(shortUser, "cl100k_base")
	if expectedLongTok <= expectedShortTok*5 {
		t.Fatalf("test setup sanity: expected longSystem (%d) >> shortUser (%d)", expectedLongTok, expectedShortTok)
	}
	mixedBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     longSystem,
		"messages":   []map[string]any{{"role": "user", "content": shortUser}},
	})

	// 1. Explicit passthrough WITHOUT provider usage -> denominator MUST include both long + short blocks!
	providerPromptTokens.Store(0)
	strPtr := func(s string) *string { return &s }
	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: strPtr("passthrough")})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "anth-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Babel-Status") != "passthrough" {
		t.Fatalf("passthrough req1 failed: code=%d status=%q", rec1.Code, rec1.Header().Get("X-Babel-Status"))
	}
	hdrOrig, _ := strconv.Atoi(rec1.Header().Get("X-Babel-Request-Original-Tokens"))
	if hdrOrig < expectedLongTok+expectedShortTok {
		t.Fatalf("A-P1-02 passthrough undercounted denominator: header=%d want>=%d (shortOnly=%d)", hdrOrig, expectedLongTok+expectedShortTok, expectedShortTok)
	}
	lookup1 := costLedger.QueryByRequestID(rec1.Header().Get("X-Babel-Request-Id"))
	if !lookup1.Found || lookup1.Entry == nil {
		t.Fatalf("missing ledger entry for req1")
	}
	if lookup1.Entry.OriginalTokens < int64(expectedLongTok+expectedShortTok) {
		t.Fatalf("A-P1-02 ledger OriginalTokens=%d undercounted (< %d)", lookup1.Entry.OriginalTokens, expectedLongTok+expectedShortTok)
	}
	if lookup1.Entry.MeteringQuality.Original != "tokenizer" || lookup1.Entry.MeteringQuality.Sent != "tokenizer" || lookup1.Entry.ExactMetering {
		t.Fatalf("without provider usage expected tokenizer/tokenizer/exact=false, got %+v exact=%v", lookup1.Entry.MeteringQuality, lookup1.Entry.ExactMetering)
	}

	// 2. Explicit passthrough WITH distinct provider prompt tokens (777 vs local ~250) ->
	//    stored OriginalTokens and SentTokens MUST ACTUALLY EQUAL 777 when labeled "provider"!
	providerPromptTokens.Store(777)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-api-key", "anth-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	lookup2 := costLedger.QueryByRequestID(rec2.Header().Get("X-Babel-Request-Id"))
	if !lookup2.Found || lookup2.Entry == nil {
		t.Fatalf("missing ledger entry for req2")
	}
	if lookup2.Entry.OriginalTokens != 777 || lookup2.Entry.SentTokens != 777 {
		t.Fatalf("A-P1-02 provider-labeled passthrough MUST store provider count 777: orig=%d sent=%d", lookup2.Entry.OriginalTokens, lookup2.Entry.SentTokens)
	}
	if lookup2.Entry.MeteringQuality.Original != "provider" || lookup2.Entry.MeteringQuality.Sent != "provider" || lookup2.Entry.MeteringQuality.Savings != "derived" || !lookup2.Entry.ExactMetering {
		t.Fatalf("unexpected MeteringQuality for unmodified provider-metered passthrough: %+v exact=%v", lookup2.Entry.MeteringQuality, lookup2.Entry.ExactMetering)
	}

	// 3. Active local-compressed live request WITH distinct provider prompt tokens (888):
	//    OriginalTokens stays local ("tokenizer"), SentTokens equals provider 888 ("provider"), Savings stays "estimated"!
	providerPromptTokens.Store(888)
	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: strPtr("active")})
	req3 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("x-api-key", "anth-key")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	lookup3 := costLedger.QueryByRequestID(rec3.Header().Get("X-Babel-Request-Id"))
	if !lookup3.Found || lookup3.Entry == nil || lookup3.Entry.SavedTokens <= 0 {
		t.Fatalf("expected compressed live entry for req3: %+v", lookup3)
	}
	if lookup3.Entry.OriginalTokens == 888 || lookup3.Entry.SentTokens != 888 {
		t.Fatalf("A-P1-02 compressed live must store local Original (%d != 888) and provider Sent (%d == 888)", lookup3.Entry.OriginalTokens, lookup3.Entry.SentTokens)
	}
	if lookup3.Entry.MeteringQuality.Original != "tokenizer" || lookup3.Entry.MeteringQuality.Sent != "provider" || lookup3.Entry.MeteringQuality.Savings != "estimated" || lookup3.Entry.ExactMetering {
		t.Fatalf("A-P1-02 compressed live wrong provenance: %+v exact=%v", lookup3.Entry.MeteringQuality, lookup3.Entry.ExactMetering)
	}

	// 4. Dry-Run request WITH distinct provider prompt tokens (999):
	//    stored OriginalTokens/SentTokens are local -> NEVER labeled "provider"!
	providerPromptTokens.Store(999)
	req4 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedBody))
	req4.Header.Set("Content-Type", "application/json")
	req4.Header.Set("x-api-key", "anth-key")
	req4.Header.Set("X-Babel-Dry-Run", "true")
	rec4 := httptest.NewRecorder()
	mux.ServeHTTP(rec4, req4)
	lookup4 := costLedger.QueryByRequestID(rec4.Header().Get("X-Babel-Request-Id"))
	if !lookup4.Found || lookup4.Entry == nil {
		t.Fatalf("missing ledger entry for dry-run req4")
	}
	if lookup4.Entry.OriginalTokens == 999 || lookup4.Entry.SentTokens == 999 {
		t.Fatalf("dry-run local counts should remain local (not 999): orig=%d sent=%d", lookup4.Entry.OriginalTokens, lookup4.Entry.SentTokens)
	}
	if lookup4.Entry.MeteringQuality.Original == "provider" || lookup4.Entry.MeteringQuality.Sent == "provider" || lookup4.Entry.ExactMetering {
		t.Fatalf("A-P1-02 VIOLATION: dry-run local token counts falsely labeled as provider: %+v", lookup4.Entry.MeteringQuality)
	}
}

// TestAuditR3_AP103_SessionROIAuthoritativeEmptyLiveIsolation verifies ALL 5 A-P1-03 acceptance scenarios:
// (a) manual-only -> $0, (b) dry-run-only -> $0, (c) async-live-warmup-only -> actual warmup cost,
// (d) failed-live-upstream after paid compile -> actual compile cost, (e) mixed experiment + live -> live-only spend.
func TestAuditR3_AP103_SessionROIAuthoritativeEmptyLiveIsolation(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	prof := Profile{
		Name:                   "main",
		Model:                  "deepseek-chat",
		CompilerInputUSDPer1M:  1.0,
		CompilerOutputUSDPer1M: 2.0,
		ConsumerInputUSDPer1M:  5.0,
	}

	assertSessionCosts := func(label string, wantOpUSD float64, wantCalls uint64) {
		t.Helper()
		sROI := proxySessionROISummaryForProfile(prof)
		gotOp, _ := sROI["total_operating_cost_usd"].(float64)
		gotCalls, _ := sROI["compiler_calls"].(uint64)
		if math.Abs(gotOp-wantOpUSD) > 1e-6 || gotCalls != wantCalls {
			t.Fatalf("[%s] session_roi total_operating_cost_usd=%.6f (want %.6f), compiler_calls=%d (want %d); full=%+v",
				label, gotOp, wantOpUSD, gotCalls, wantCalls, sROI)
		}
		// Top-level roi must also stay uncontaminated when costLedger has no live activity.
		rROI := proxyROISummaryForProfile(prof)
		rOp, _ := rROI["total_operating_cost_usd"].(float64)
		if math.Abs(rOp-wantOpUSD) > 1e-6 {
			t.Fatalf("[%s] top-level roi leaked operating cost: got=%.6f want=%.6f", label, rOp, wantOpUSD)
		}
	}

	// (a) Manual workbench paid compile ONLY -> $0 live proxy overhead!
	resetAllTelemetryState()
	ctxManual := withModelCallOrigin(withPrimaryProfile(context.Background(), prof), modelCallOriginManualWorkbench, "", "")
	recordModelCallUsageContextWithProfile(ctxManual, prof, 1_000_000, 500_000) // $2.00 manual
	assertSessionCosts("manual-only", 0.0, 0)

	// (b) Dry-Run paid compile ONLY -> $0 live proxy overhead!
	resetAllTelemetryState()
	ctxDry := withModelCallOrigin(withPrimaryProfile(context.Background(), prof), modelCallOriginDryRun, "req-dr-1", "")
	recordModelCallUsageContextWithProfile(ctxDry, prof, 1_000_000, 500_000) // $2.00 dry-run
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:           "req-dr-1",
		Mode:                "dry_run",
		UpstreamOK:          true,
		OriginalTokens:      5000,
		SavedTokens:         2000,
		ModelCallsAccounted: true,
		CompilerCostUSD:     2.0,
		PricingSnapshot:     pricingSnapshotForProfile(prof),
	})
	assertSessionCosts("dry-run-only", 0.0, 0)

	// (c) Async live warmup ONLY (no live request hit yet) -> actual warmup cost ($0.50)!
	resetAllTelemetryState()
	ctxWarm := withModelCallPurpose(withModelCallOrigin(withPrimaryProfile(context.Background(), prof), modelCallOriginLiveProxy, "", "job-w1"), telemetry.PurposeProxyAsyncWarmup)
	recordModelCallUsageContextWithProfile(ctxWarm, prof, 500_000, 0) // $0.50 warmup
	assertSessionCosts("async-live-warmup-only", 0.50, 1)

	// (d) Failed live upstream after paid sync compilation -> actual compile cost ($0.75) & $0 realized gross!
	resetAllTelemetryState()
	ctxFail := withModelCallPurpose(withModelCallOrigin(withPrimaryProfile(context.Background(), prof), modelCallOriginLiveProxy, "req-fail-1", ""), telemetry.PurposeProxySyncCompile)
	recordModelCallUsageContextWithProfile(ctxFail, prof, 750_000, 0) // $0.75
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:           "req-fail-1",
		Mode:                "live",
		UpstreamOK:          false,
		UpstreamStatus:      502,
		OriginalTokens:      10_000,
		SavedTokens:         4_000, // zeroed by Normalize
		ModelCallsAccounted: true,
		CompilerCostUSD:     0.75,
		PricingSnapshot:     pricingSnapshotForProfile(prof),
	})
	assertSessionCosts("failed-live-upstream", 0.75, 1)
	sFail := proxySessionROISummaryForProfile(prof)
	if gross, _ := sFail["consumer_gross_saved_usd"].(float64); gross != 0 {
		t.Fatalf("failed live upstream must book $0 gross savings, got %.6f", gross)
	}

	// (e) Mixed manual ($2.00) + dry-run ($2.00) + live ($0.30) -> live-only expenditure ($0.30)!
	resetAllTelemetryState()
	recordModelCallUsageContextWithProfile(ctxManual, prof, 1_000_000, 500_000)
	recordModelCallUsageContextWithProfile(ctxDry, prof, 1_000_000, 500_000)
	ctxLive := withModelCallPurpose(withModelCallOrigin(withPrimaryProfile(context.Background(), prof), modelCallOriginLiveProxy, "req-live-1", ""), telemetry.PurposeProxySyncCompile)
	recordModelCallUsageContextWithProfile(ctxLive, prof, 300_000, 0) // $0.30 live
	assertSessionCosts("mixed-experiment-and-live", 0.30, 1)
}

// TestAuditR3_AP104_TruthfulExecutionAndValidationEvidence verifies ALL 3 cases of A-P1-04:
// Case A: Tool schema compaction records method="schema_structural_guards" (NOT "local_guards").
// Case B: Repair attempt #1 fail -> literal repair applied -> attempt #2 pass produces final validate status="passed",
//         final_disposition="adopted_after_repair", and structured attempts[] history (NOT sticky "failed"!).
// Case C: Failed billable LLM generation (usage > 0 + finish_reason="length") produces llm_compile status="failed".
func TestAuditR3_AP104_TruthfulExecutionAndValidationEvidence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	// --- Case A: Schema compaction only -> schema_structural_guards ---
	if err := writeConfigFile(Config{
		ActiveProfile: "schema",
		Profiles: map[string]Profile{
			"schema": {
				Name:              "schema",
				UpstreamAnthropic: upstreamSrv.URL,
				TokenEncoding:     "cl100k_base",
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	mux := newServerMux()

	schemaPayload, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"tools": []map[string]any{{
			"name":        "search_files",
			"description": "Search workspace files.",
			"input_schema": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"pattern": map[string]any{
						"type":        "string",
						"title":       "Search Pattern",
						"description": "Glob pattern.",
						"examples":    []string{"**/*.go", "**/*.ts", "internal/telemetry/*.go"},
					},
				},
				"required": []string{},
			},
		}},
		"messages": []map[string]any{{"role": "user", "content": "ok"}},
	})
	reqA := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(schemaPayload))
	reqA.Header.Set("Content-Type", "application/json")
	reqA.Header.Set("x-api-key", "anth-key")
	recA := httptest.NewRecorder()
	mux.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusOK || recA.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("Case A schema compaction failed: code=%d status=%q", recA.Code, recA.Header().Get("X-Babel-Status"))
	}
	logsRecA := httptest.NewRecorder()
	mux.ServeHTTP(logsRecA, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsA struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsRecA.Body.Bytes(), &logsA)
	if len(logsA.Logs) == 0 {
		t.Fatalf("Case A missing proxy log")
	}
	foundSchemaVal := false
	for _, st := range logsA.Logs[0].Stages {
		if st.Name == "validate" {
			foundSchemaVal = true
			if st.Method != "schema_structural_guards" {
				t.Fatalf("A-P1-04 Case A expected method=schema_structural_guards, got %+v", st)
			}
			if strings.Contains(st.Detail, "字面量/代码/数字不变量") {
				t.Fatalf("A-P1-04 Case A misleading text-invariant detail on schema pruning: %q", st.Detail)
			}
		}
	}
	if !foundSchemaVal {
		t.Fatalf("Case A missing validate stage: %+v", logsA.Logs[0].Stages)
	}

	// --- Case B: Attempt #1 fails deterministic literal check -> Literal repair -> Attempt #2 passes ---
	isolateProxyState(t)
	var mode atomic.Int32 // 1 = Case B (repair), 2 = Case C (billable failure)
	mode.Store(1)
	var genCalls atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		fullPrompt := ""
		for _, m := range body.Messages {
			fullPrompt += m.Content + "\n"
		}
		w.Header().Set("Content-Type", "application/json")

		if mode.Load() == 2 {
			// Case C: billable tokens > 0 BUT finish_reason="length" (incomplete generation error!).
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"partial truncated"}}],"usage":{"prompt_tokens":180,"completion_tokens":60}}`))
			return
		}

		// Audit comparator request
		if strings.Contains(fullPrompt, "语义对照审阅器") {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":50,"completion_tokens":10}}`))
			return
		}
		// Repair request vs initial compile request
		if strings.Contains(fullPrompt, "missing_issues") {
			// Repair call restores the protected literal while remaining shorter than original!
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Order auditor: validate https://api.example.com/v2/orders (status=200, latency<=250ms) before cluster rollout."}}],"usage":{"prompt_tokens":90,"completion_tokens":25}}`))
			return
		}
		genCalls.Add(1)
		// Initial compile deliberately drops https://api.example.com/v2/orders to trigger Attempt #1 failure!
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Order auditor: validate status=200, latency<=250ms before cluster rollout."}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "repair",
		Profiles: map[string]Profile{
			"repair": {
				Name:                   "repair",
				BaseURL:                compilerSrv.URL + "/v1/chat/completions",
				APIKey:                 "comp-key",
				Model:                  "deepseek-chat",
				UpstreamAnthropic:      upstreamSrv.URL,
				TokenEncoding:          "cl100k_base",
				ValidationMode:         "compare",
				StrategyPreset:         "balanced",
				CompilerInputUSDPer1M:  0.5,
				CompilerOutputUSDPer1M: 1.0,
				ConsumerInputUSDPer1M:  3.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	boolPtr := func(b bool) *bool { return &b }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:        boolPtr(false),
		LocalFastPath:      boolPtr(false),
		AutoRepairLiterals: boolPtr(true),
	})

	promptB := "You are an experienced distributed systems order auditor responsible for validating every downstream API response from https://api.example.com/v2/orders and confirming that HTTP status=200 and end-to-end latency<=250ms before marking deployment rollouts healthy across production clusters."
	bodyB, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     promptB,
		"messages":   []map[string]any{{"role": "user", "content": "go"}},
	})
	reqB := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(bodyB))
	reqB.Header.Set("Content-Type", "application/json")
	reqB.Header.Set("x-api-key", "anth-key")
	recB := httptest.NewRecorder()
	mux.ServeHTTP(recB, reqB)
	if recB.Code != http.StatusOK || recB.Header().Get("X-Babel-Status") != "adopted" {
		lr := httptest.NewRecorder()
		mux.ServeHTTP(lr, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
		t.Fatalf("Case B repair request failed: code=%d status=%q logs=%s", recB.Code, recB.Header().Get("X-Babel-Status"), lr.Body.String())
	}
	logsRecB := httptest.NewRecorder()
	mux.ServeHTTP(logsRecB, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsB struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsRecB.Body.Bytes(), &logsB)
	if len(logsB.Logs) == 0 {
		t.Fatalf("Case B missing proxy log")
	}
	foundRepairVal := false
	for _, st := range logsB.Logs[0].Stages {
		if st.Name == "validate" {
			foundRepairVal = true
			if st.Status != "passed" {
				t.Fatalf("A-P1-04 Case B VIOLATION: repaired validation kept sticky failed status: %+v", st)
			}
			if st.FinalDisposition != "adopted_after_repair" {
				t.Fatalf("A-P1-04 Case B expected final_disposition=adopted_after_repair, got %+v", st)
			}
			if len(st.Attempts) < 3 {
				t.Fatalf("A-P1-04 Case B expected >=3 attempts (fail -> repaired -> pass), got %+v", st.Attempts)
			}
			if st.Attempts[0].Status != "failed" || st.Attempts[1].Method != "literal_repair" || st.Attempts[1].Status != "repaired" || st.Attempts[len(st.Attempts)-1].Status != "passed" {
				t.Fatalf("A-P1-04 Case B unexpected attempt sequence: %+v", st.Attempts)
			}
		}
	}
	if !foundRepairVal {
		t.Fatalf("Case B missing validate stage: %+v", logsB.Logs[0].Stages)
	}

	// --- Case C: Billable failed LLM generation (tokens > 0 + finish_reason="length") -> llm_compile status="failed" ---
	mode.Store(2)
	promptC := "You are a kernel verification specialist analyzing memory ordering semantics across lock-free ring buffers and atomic compare-and-swap loops in high-throughput production Go server code."
	bodyC, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     promptC,
		"messages":   []map[string]any{{"role": "user", "content": "run"}},
	})
	reqC := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(bodyC))
	reqC.Header.Set("Content-Type", "application/json")
	reqC.Header.Set("x-api-key", "anth-key")
	recC := httptest.NewRecorder()
	mux.ServeHTTP(recC, reqC)
	if recC.Code != http.StatusOK {
		t.Fatalf("Case C proxy request failed: %d", recC.Code)
	}
	logsRecC := httptest.NewRecorder()
	mux.ServeHTTP(logsRecC, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsC struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsRecC.Body.Bytes(), &logsC)
	if len(logsC.Logs) == 0 {
		t.Fatalf("Case C missing proxy log")
	}
	foundFailedLLM := false
	for _, st := range logsC.Logs[0].Stages {
		if st.Name == "llm_compile" {
			foundFailedLLM = true
			if !st.Executed || st.Status != "failed" {
				t.Fatalf("A-P1-04 Case C VIOLATION: billable failed LLM call reported status=%q executed=%v: %+v", st.Status, st.Executed, st)
			}
		}
	}
	if !foundFailedLLM {
		t.Fatalf("Case C missing llm_compile stage: %+v", logsC.Logs[0].Stages)
	}
}

// TestAuditR3_AP203_PersistenceHealthReadWriteNoOpAuditLoadAndDurableV1 verifies A-P2-03:
// - Separated read (load_error) vs write (write_error) persistence health per store.
// - Clean no-op save (wrote=false, err=nil) NEVER clears a failed load error.
// - Corrupt audit history load surfaces in persistence_health.stores["audit_history"].load_error.
// - Legacy savings-v1 migrated -> saved as savings-v2 -> restarted/reloaded STILL preserves contains_legacy_v1_data=true!
func TestAuditR3_AP203_PersistenceHealthReadWriteNoOpAuditLoadAndDurableV1(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	// 1. Corrupt ledger file -> load error must NOT be cleared by a clean no-op save!
	if err := os.WriteFile(ledgerFilePath(), []byte("{corrupt-json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadCostLedgerErr(); err == nil {
		t.Fatalf("expected error loading corrupt ledger")
	}
	ph1 := persistenceHealthSnapshot()
	if ph1.Status == "ok" || ph1.FailedReads == 0 || ph1.LoadError == "" {
		t.Fatalf("expected load_error & failed_reads after corrupt ledger load, got %+v", ph1)
	}
	// Clean no-op save (costLedger is not dirty) -> MUST NOT clear load_error!
	if err := saveCostLedgerErr(); err != nil {
		t.Fatalf("no-op saveCostLedgerErr returned unexpected error: %v", err)
	}
	ph2 := persistenceHealthSnapshot()
	if ph2.Status == "ok" || ph2.LoadError == "" || ph2.Stores["ledger"].LoadError == "" {
		t.Fatalf("A-P2-03 VIOLATION: clean no-op save cleared ledger load_error: %+v", ph2)
	}

	// 2. Corrupt audit history file -> loadAuditHistory must report load_error!
	if err := os.WriteFile(auditHistoryFilePath(), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	loadAuditHistory()
	ph3 := persistenceHealthSnapshot()
	if ph3.Stores["audit_history"].LoadError == "" || ph3.Stores["audit_history"].FailedReads == 0 {
		t.Fatalf("A-P2-03 VIOLATION: corrupt audit history load was silent: %+v", ph3)
	}

	// 3. Durable savings-v1 provenance across migrate -> save as savings-v2 -> restart -> reload!
	resetAllTelemetryState()
	nowMin := floorDiv(time.Now().Unix(), 60)
	v1Doc := map[string]any{
		"schema_version": savingsSchemaVersionV1,
		"buckets": map[string]any{
			jsonInt64Key(nowMin): map[string]any{
				"proxy_orig":   2000,
				"proxy_saved":  500,
				"proxy_events": 1,
			},
		},
	}
	rawV1, _ := json.Marshal(v1Doc)
	if err := os.WriteFile(savingsFilePath(), rawV1, 0600); err != nil {
		t.Fatal(err)
	}
	// Load v1 -> saves migrated file as savings-v2 with bucket legacy_v1=true.
	loadSavingsHistory()
	if err := saveSavingsHistoryErr(); err != nil {
		t.Fatalf("save migrated savings-v2 failed: %v", err)
	}
	// Verify disk file was rewritten as savings-v2.
	savedRaw, err := os.ReadFile(savingsFilePath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(savedRaw), `"schema_version":"savings-v2"`) || !strings.Contains(string(savedRaw), `"legacy_v1":true`) {
		t.Fatalf("expected persisted savings-v2 file to retain bucket legacy_v1=true, got: %s", string(savedRaw))
	}

	// Simulate full process restart: clear in-memory state, reload savings-v2 from disk!
	resetAllTelemetryState()
	loadSavingsHistory()
	series, err := savingsHistory.queryWithLedger("1h", time.Now(), costLedger)
	if err != nil {
		t.Fatal(err)
	}
	if !series.Coverage.ContainsLegacyV1Data {
		t.Fatalf("A-P2-03 VIOLATION: contains_legacy_v1_data was lost after migrate -> save-v2 -> restart: %+v", series.Coverage)
	}
}

// TestAuditR3_AP204_AtomicPolicyPublicationAndUnifiedPrecedence verifies A-P2-04:
// - Combined preset + override update publishes atomically with a SINGLE policy_revision bump.
// - Concurrent policy updates under -race leave persisted config consistent with runtime state.
// - Unified precedence (CLI > env > saved preset > defaults) holds across startup, switch, and runtime updates!
func TestAuditR3_AP204_AtomicPolicyPublicationAndUnifiedPrecedence(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	if err := writeConfigFile(Config{
		ActiveProfile: "bal",
		Profiles: map[string]Profile{
			"bal": {Name: "bal", StrategyPreset: "balanced"},
			"loc": {Name: "loc", StrategyPreset: "local_only"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Set env override for compile_budget=9s -> MUST win over balanced preset (5s) on BOTH startup AND runtime switch!
	t.Setenv("BABEL_PROXY_COMPILE_BUDGET", "9s")
	configureProxySpeedDefaults()
	_ = applyStrategyPresetOnStartup("balanced")
	if got := snapshotProxyPolicy().CompileBudget; got != 9*time.Second {
		t.Fatalf("startup precedence failed: compile_budget=%v want 9s", got)
	}

	mux := newServerMux()

	// Switch profile via /api/config to loc then back to bal -> env 9s MUST STILL win over balanced preset!
	sw1 := httptest.NewRecorder()
	mux.ServeHTTP(sw1, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"loc"}`)))
	sw2 := httptest.NewRecorder()
	mux.ServeHTTP(sw2, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"bal"}`)))
	if sw1.Code != http.StatusOK || sw2.Code != http.StatusOK {
		t.Fatalf("profile switch failed: %d / %d", sw1.Code, sw2.Code)
	}
	if got := snapshotProxyPolicy().CompileBudget; got != 9*time.Second {
		t.Fatalf("A-P2-04 VIOLATION: runtime switch overwrote env BABEL_PROXY_COMPILE_BUDGET=9s with %v", got)
	}

	// Single atomic revision bump when updating strategy_preset + explicit override in one POST /api/logs call!
	revBefore := snapshotProxyPolicy().Revision
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","strategy_preset":"local_only","tool_result_keep_recent":7}`)))
	if updRec.Code != http.StatusOK {
		t.Fatalf("update_policy failed: %d %s", updRec.Code, updRec.Body.String())
	}
	snapAfter := snapshotProxyPolicy()
	if snapAfter.Revision != revBefore+1 {
		t.Fatalf("A-P2-04 expected single atomic revision increment (%d -> %d), got %d", revBefore, revBefore+1, snapAfter.Revision)
	}
	if snapAfter.AsyncWarmup || snapAfter.ToolResultKeepRecent != 7 {
		t.Fatalf("unexpected combined policy snapshot: %+v", snapAfter)
	}

	// Concurrent runtime preset updates under -race must end with persisted preset == runtime state!
	var wg sync.WaitGroup
	presets := []string{"local_only", "balanced"}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pr := presets[idx%2]
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(fmt.Sprintf(`{"action":"update_policy","strategy_preset":%q}`, pr))))
		}(i)
	}
	wg.Wait()
	finalCfg := loadConfig()
	finalPreset := normalizeStrategyPreset(finalCfg.Profiles[finalCfg.ActiveProfile].StrategyPreset)
	finalSnap := snapshotProxyPolicy()
	wantAsync := finalPreset == StrategyPresetBalanced
	if finalSnap.AsyncWarmup != wantAsync {
		t.Fatalf("A-P2-04 race mismatch: persisted preset=%q but runtime AsyncWarmup=%v", finalPreset, finalSnap.AsyncWarmup)
	}
}

// TestAuditR3_AP205_AP206_AP209_AP211_AP212_EndToEnd verifies:
// - A-P2-05: Dry-Run Inspector exposes potential_gross_saved_usd / potential_net_saved_usd (and nil when unpriced).
// - A-P2-06: Dry-Run request admission captures experiment ID and isolates late async warmup spend across experiments.
// - A-P2-09: Proxy responses emit X-Babel-Request-Id / X-Babel-Request-Original-Tokens / X-Babel-Request-Sent-Tokens,
//            GET /api/ledger?request_id=<id> returns exact per-request cost, and /healthz exposes warmup queue depth.
// - A-P2-11: Rate limit (429) -> rate_limited, compiler 500 -> compiler_error, malformed audit -> audit_format_error.
// - A-P2-12: session_roi exposes distinct received/completed/successful/metered/adopted/failed/dry_run lifecycle counts.
func TestAuditR3_AP205_AP206_AP209_AP211_AP212_EndToEnd(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusOK)
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(upstreamStatus.Load())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code == http.StatusOK {
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":75,"output_tokens":3}}`))
		} else {
			_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"upstream down"}}`))
		}
	}))
	defer upstreamSrv.Close()

	// Warmup blocker channel to simulate late async warmup completing AFTER Experiment B starts (A-P2-06).
	warmupStarted := make(chan struct{}, 1)
	releaseWarmup := make(chan struct{})
	var compilerMode atomic.Int32 // 0=ok+wait-for-release, 1=429, 2=500, 3=bad-audit-json
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		allTxt := ""
		for _, m := range body.Messages {
			allTxt += m.Content + "\n"
		}
		w.Header().Set("Content-Type", "application/json")
		switch compilerMode.Load() {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
			return
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"internal compiler outage"}}`))
			return
		case 3:
			if strings.Contains(allTxt, "语义对照审阅器") {
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"NOT_VALID_JSON_AT_ALL"}}],"usage":{"prompt_tokens":30,"completion_tokens":10}}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Short compiled text."}}],"usage":{"prompt_tokens":60,"completion_tokens":10}}`))
			return
		default:
			if strings.Contains(allTxt, "语义对照审阅器") {
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":30,"completion_tokens":10}}`))
				return
			}
			select {
			case warmupStarted <- struct{}{}:
			default:
			}
			<-releaseWarmup
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Concise compiled prompt."}}],"usage":{"prompt_tokens":100000,"completion_tokens":20000}}`))
		}
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                   "main",
				BaseURL:                compilerSrv.URL + "/v1/chat/completions",
				APIKey:                 "comp-key",
				Model:                  "deepseek-chat",
				UpstreamAnthropic:      upstreamSrv.URL,
				TokenEncoding:          "cl100k_base",
				ValidationMode:         "compare",
				StrategyPreset:         "balanced",
				CompilerInputUSDPer1M:  1.0,
				CompilerOutputUSDPer1M: 2.0,
				ConsumerInputUSDPer1M:  5.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	boolPtr := func(b bool) *bool { return &b }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(true),
		LocalFastPath: boolPtr(true),
	})
	mux := newServerMux()

	// --- A-P2-05 + A-P2-06: Dry-Run Experiment A starts, fires request with local savings + async warmup ---
	startA := httptest.NewRecorder()
	mux.ServeHTTP(startA, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if startA.Code != http.StatusOK {
		t.Fatalf("start Experiment A failed: %d", startA.Code)
	}

	drSystem := strings.Repeat("Please follow these detailed architecture rules carefully. ", 6) +
		"\n```json\n{\n  \"alpha\":   1,\n  \"beta\":    2,\n  \"gamma\":   3\n}\n```"
	drBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     drSystem,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	reqDR := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(drBody))
	reqDR.Header.Set("Content-Type", "application/json")
	reqDR.Header.Set("x-api-key", "anth-key")
	recDR := httptest.NewRecorder()
	mux.ServeHTTP(recDR, reqDR)
	if recDR.Code != http.StatusOK {
		t.Fatalf("dry-run request failed: %d", recDR.Code)
	}
	// Check A-P2-05 Inspector Metering fields on Dry-Run log!
	logsDRRec := httptest.NewRecorder()
	mux.ServeHTTP(logsDRRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsDR struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsDRRec.Body.Bytes(), &logsDR)
	if len(logsDR.Logs) == 0 || logsDR.Logs[0].Metering == nil {
		t.Fatalf("missing dry-run Inspector metering")
	}
	dm := logsDR.Logs[0].Metering
	if !dm.PricingAvailable || dm.PotentialGrossSavedUSD == nil || *dm.PotentialGrossSavedUSD <= 0 || dm.PotentialNetSavedUSD == nil {
		t.Fatalf("A-P2-05 expected potential USD on priced dry-run Inspector metering, got %+v", dm)
	}
	if dm.GrossSavedUSD != 0 || dm.NetSavedUSD != 0 {
		t.Fatalf("A-P2-05 realized USD must remain 0 on dry-run, got %+v", dm)
	}

	// Wait until Experiment A's async warmup hits compilerSrv, then stop A and start Experiment B BEFORE releasing A's warmup!
	select {
	case <-warmupStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Experiment A async warmup to start")
	}
	stopA := httptest.NewRecorder()
	mux.ServeHTTP(stopA, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"stop"}`)))
	startB := httptest.NewRecorder()
	mux.ServeHTTP(startB, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	close(releaseWarmup)
	drainShadowWarmup(3 * time.Second)

	labBRec := httptest.NewRecorder()
	mux.ServeHTTP(labBRec, httptest.NewRequest(http.MethodGet, "/api/dry-run/lab", nil))
	var labB telemetry.DryRunLabState
	_ = json.Unmarshal(labBRec.Body.Bytes(), &labB)
	if labB.EstimatedCompilerCostUSD != 0 {
		t.Fatalf("A-P2-06 VIOLATION: late async warmup from Experiment A charged Experiment B: %.6f", labB.EstimatedCompilerCostUSD)
	}

	// --- A-P2-11: Accurate reason codes (rate_limited, compiler_error, audit_format_error) ---
	enRec := httptest.NewRecorder()
	mux.ServeHTTP(enRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"enable_compression"}`)))
	_ = updateProxyPolicy(proxyPolicyPatch{AsyncWarmup: boolPtr(false), LocalFastPath: boolPtr(false)})

	checkReason := func(cm int32, prompt string, wantCode telemetry.ReasonCode) string {
		t.Helper()
		compilerMode.Store(cm)
		compilerCB.Reset()
		b, _ := json.Marshal(map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 32,
			"system":     prompt,
			"messages":   []map[string]any{{"role": "user", "content": "ok"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "anth-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("reason check (%s) status=%d", wantCode, rec.Code)
		}
		reqID := rec.Header().Get("X-Babel-Request-Id")
		lk := costLedger.QueryByRequestID(reqID)
		if !lk.Found || lk.Entry == nil {
			t.Fatalf("missing ledger entry for %s (%s)", wantCode, reqID)
		}
		if lk.Entry.ReasonCode != wantCode {
			t.Fatalf("A-P2-11 expected reason_code=%q, got %q (detail=%q)", wantCode, lk.Entry.ReasonCode, lk.Entry.ReasonLabel)
		}
		return reqID
	}

	reqIDRate := checkReason(1, strings.Repeat("Rate limit classification verification prompt sentence. ", 5), telemetry.ReasonRateLimited)
	_ = checkReason(2, strings.Repeat("Compiler service error classification verification prompt sentence. ", 5), telemetry.ReasonCompilerError)
	reqIDAudit := checkReason(3, strings.Repeat("Audit format error classification verification prompt sentence. ", 5), telemetry.ReasonAuditFormatError)

	// --- A-P2-09: GET /api/ledger?request_id=<id> returns exact per-request cost + 404 on unknown ID ---
	lkRec := httptest.NewRecorder()
	mux.ServeHTTP(lkRec, httptest.NewRequest(http.MethodGet, "/api/ledger?request_id="+reqIDAudit, nil))
	if lkRec.Code != http.StatusOK {
		t.Fatalf("GET /api/ledger?request_id=%s failed: %d %s", reqIDAudit, lkRec.Code, lkRec.Body.String())
	}
	var lkResp telemetry.RequestLedgerLookup
	if err := json.Unmarshal(lkRec.Body.Bytes(), &lkResp); err != nil {
		t.Fatal(err)
	}
	if !lkResp.Found || lkResp.Entry == nil || lkResp.OperatingCost.CompilerInputTokens == 0 || lkResp.OperatingCost.ValidatorInputTokens == 0 {
		t.Fatalf("A-P2-09 expected correlated compiler+validator cost in /api/ledger?request_id, got %+v", lkResp)
	}
	nfRec := httptest.NewRecorder()
	mux.ServeHTTP(nfRec, httptest.NewRequest(http.MethodGet, "/api/ledger?request_id=nonexistent-id", nil))
	if nfRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown request_id, got %d", nfRec.Code)
	}
	_ = reqIDRate

	// --- A-P2-12 + A-P2-09 /healthz checks: lifecycle counts + warmup_in_flight/queue_depth ---
	// Also fire 1 bypass + 1 failed upstream request so every lifecycle counter is non-zero!
	bypReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(drBody))
	bypReq.Header.Set("Content-Type", "application/json")
	bypReq.Header.Set("x-api-key", "anth-key")
	bypReq.Header.Set("X-Babel-Bypass", "true")
	mux.ServeHTTP(httptest.NewRecorder(), bypReq)

	upstreamStatus.Store(http.StatusBadGateway)
	failReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(drBody))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("x-api-key", "anth-key")
	mux.ServeHTTP(httptest.NewRecorder(), failReq)

	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp struct {
		Metrics    map[string]float64 `json:"metrics"`
		SessionROI map[string]any     `json:"session_roi"`
		ProxySpeed map[string]any     `json:"proxy_speed"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatal(err)
	}
	recv := uint64(hResp.SessionROI["received_requests"].(float64))
	comp := uint64(hResp.SessionROI["completed_requests"].(float64))
	succ := uint64(hResp.SessionROI["successful_requests"].(float64))
	met := uint64(hResp.SessionROI["metered_requests"].(float64))
	failed := uint64(hResp.SessionROI["failed_requests"].(float64))
	dryCnt := uint64(hResp.SessionROI["dry_run_requests"].(float64))
	if recv != uint64(hResp.Metrics["requests_total"]) {
		t.Fatalf("A-P2-12 received_requests=%d != metrics.requests_total=%d", recv, uint64(hResp.Metrics["requests_total"]))
	}
	if comp < succ || succ < met || failed < 1 || dryCnt < 1 {
		t.Fatalf("A-P2-12 unexpected lifecycle funnel: recv=%d comp=%d succ=%d met=%d failed=%d dry=%d", recv, comp, succ, met, failed, dryCnt)
	}
	if _, ok := hResp.ProxySpeed["warmup_in_flight"]; !ok {
		t.Fatalf("A-P2-09 missing proxy_speed.warmup_in_flight in /healthz")
	}
	if _, ok := hResp.ProxySpeed["warmup_queue_depth"]; !ok {
		t.Fatalf("A-P2-09 missing proxy_speed.warmup_queue_depth in /healthz")
	}
}
