package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestAuditR6_P101_ExpectedInstanceIDCASAndAtomicHealthzSnapshot verifies:
// 1. POST /api/logs (action=update_policy) checks expected_instance_id AND expected_policy_revision
//    atomically under configMutationMutex. A mismatched expected_instance_id returns HTTP 409 Conflict
//    with error="instance_id_mismatch" and zero mutation even when expected_policy_revision matches!
// 2. Matching (expected_instance_id, expected_policy_revision) succeeds with HTTP 200 and returns
//    the exact atomic receipt (instance_id + incremented policy_revision).
// 3. Concurrent /healthz reads during paired policy mutations NEVER observe a torn
//    (proxy_mode, effective_policy, proxy_speed, policy_revision) snapshot.
func TestAuditR6_P101_ExpectedInstanceIDCASAndAtomicHealthzSnapshot(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	mux := newServerMux()

	type healthSnap struct {
		InstanceID      string         `json:"instance_id"`
		ProxyMode       string         `json:"proxy_mode"`
		PolicyMode      string         `json:"policy_mode"`
		PolicyRevision  uint64         `json:"policy_revision"`
		EffectivePolicy map[string]any `json:"effective_policy"`
		ProxySpeed      map[string]any `json:"proxy_speed"`
	}
	readHealth := func() healthSnap {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/healthz failed: %d", rec.Code)
		}
		var h healthSnap
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}
		return h
	}

	initial := readHealth()
	if initial.InstanceID == "" || initial.PolicyRevision == 0 {
		t.Fatalf("unexpected initial /healthz: %+v", initial)
	}

	// Set a known baseline: async_warmup=true, local_fast_path=false, proxy_mode="active".
	baseRec := httptest.NewRecorder()
	mux.ServeHTTP(baseRec, httptest.NewRequest(http.MethodPost, "/api/logs",
		strings.NewReader(fmt.Sprintf(
			`{"action":"update_policy","expected_instance_id":%q,"expected_policy_revision":%d,"async_warmup":true,"local_fast_path":false,"proxy_mode":"active"}`,
			initial.InstanceID, initial.PolicyRevision,
		))))
	if baseRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for matching (instance_id, policy_revision), got %d %s", baseRec.Code, baseRec.Body.String())
	}
	var baseReceipt struct {
		InstanceID     string `json:"instance_id"`
		PolicyRevision uint64 `json:"policy_revision"`
	}
	if err := json.Unmarshal(baseRec.Body.Bytes(), &baseReceipt); err != nil {
		t.Fatal(err)
	}
	if baseReceipt.InstanceID != initial.InstanceID || baseReceipt.PolicyRevision != initial.PolicyRevision+1 {
		t.Fatalf("R6-P1-01 receipt mismatch: got %+v want instance=%q rev=%d", baseReceipt, initial.InstanceID, initial.PolicyRevision+1)
	}

	// 1. Mismatched expected_instance_id with MATCHING expected_policy_revision -> HTTP 409 instance_id_mismatch, ZERO mutation!
	for _, badInst := range []string{"other-restarted-instance", ""} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs",
			strings.NewReader(fmt.Sprintf(
				`{"action":"update_policy","expected_instance_id":%q,"expected_policy_revision":%d,"async_warmup":false,"local_fast_path":true,"proxy_mode":"passthrough"}`,
				badInst, baseReceipt.PolicyRevision,
			))))
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 on bad expected_instance_id=%q, got %d %s", badInst, rec.Code, rec.Body.String())
		}
		var errDoc struct {
			Error              string `json:"error"`
			Detail             string `json:"detail"`
			ExpectedInstanceID string `json:"expected_instance_id"`
			InstanceID         string `json:"instance_id"`
			PolicyRevision     uint64 `json:"policy_revision"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &errDoc); err != nil {
			t.Fatalf("decode 409 body: %v", err)
		}
		if errDoc.Error != "instance_id_mismatch" || errDoc.ExpectedInstanceID != badInst ||
			errDoc.InstanceID != initial.InstanceID || errDoc.PolicyRevision != baseReceipt.PolicyRevision {
			t.Fatalf("R6-P1-01 409 payload mismatch for badInst=%q: got %+v", badInst, errDoc)
		}
		// Verify zero mutation and zero revision bump.
		after := readHealth()
		if after.PolicyRevision != baseReceipt.PolicyRevision ||
			after.ProxyMode != "active" ||
			after.EffectivePolicy["async_warmup"] != true ||
			after.EffectivePolicy["local_fast_path"] != false {
			t.Fatalf("R6-P1-01 violation: instance_id_mismatch mutated runtime policy! after=%+v", after)
		}
	}

	// 2. Matching expected_instance_id with stale expected_policy_revision -> HTTP 409 policy_revision_conflict, zero mutation.
	staleRec := httptest.NewRecorder()
	mux.ServeHTTP(staleRec, httptest.NewRequest(http.MethodPost, "/api/logs",
		strings.NewReader(fmt.Sprintf(
			`{"action":"update_policy","expected_instance_id":%q,"expected_policy_revision":%d,"async_warmup":false}`,
			initial.InstanceID, initial.PolicyRevision,
		))))
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale revision with matching instance_id, got %d %s", staleRec.Code, staleRec.Body.String())
	}
	var staleDoc struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(staleRec.Body.Bytes(), &staleDoc)
	if staleDoc.Error != "policy_revision_conflict" {
		t.Fatalf("expected error=policy_revision_conflict, got %q", staleDoc.Error)
	}

	// 3. Concurrent atomic /healthz consistency under -race:
	// Writer repeatedly toggles paired state:
	//   State A: proxy_mode="active", async_warmup=true, local_fast_path=false
	//   State B: proxy_mode="passthrough", async_warmup=false, local_fast_path=true
	// Readers poll /healthz concurrently and assert ZERO torn snapshots between proxy_mode,
	// policy_mode, effective_policy, proxy_speed, and paired booleans!
	stopCh := make(chan struct{})
	var errMsg atomic.Value
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			var body string
			if i%2 == 0 {
				body = `{"action":"update_policy","async_warmup":false,"local_fast_path":true,"proxy_mode":"passthrough"}`
			} else {
				body = `{"action":"update_policy","async_warmup":true,"local_fast_path":false,"proxy_mode":"active"}`
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(body)))
			if rec.Code != http.StatusOK {
				errMsg.Store(fmt.Sprintf("writer failed: %d %s", rec.Code, rec.Body.String()))
				break
			}
		}
		close(stopCh)
	}()

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
				if rec.Code != http.StatusOK {
					errMsg.Store(fmt.Sprintf("/healthz status=%d", rec.Code))
					return
				}
				var h healthSnap
				if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
					errMsg.Store(fmt.Sprintf("/healthz decode: %v", err))
					return
				}
				effMode, _ := h.EffectivePolicy["proxy_mode"].(string)
				spdMode, _ := h.ProxySpeed["proxy_mode"].(string)
				effAsync, _ := h.EffectivePolicy["async_warmup"].(bool)
				effLocal, _ := h.EffectivePolicy["local_fast_path"].(bool)
				spdAsync, _ := h.ProxySpeed["async_warmup"].(bool)
				spdLocal, _ := h.ProxySpeed["local_fast_path"].(bool)
				if h.ProxyMode != h.PolicyMode || h.ProxyMode != effMode || h.ProxyMode != spdMode {
					errMsg.Store(fmt.Sprintf("torn mode in /healthz: proxy_mode=%q policy_mode=%q eff=%q spd=%q", h.ProxyMode, h.PolicyMode, effMode, spdMode))
					return
				}
				if effAsync != spdAsync || effLocal != spdLocal || effAsync == effLocal {
					errMsg.Store(fmt.Sprintf("torn paired policy in /healthz rev=%d: eff=(%v,%v) spd=(%v,%v)", h.PolicyRevision, effAsync, effLocal, spdAsync, spdLocal))
					return
				}
				if (h.ProxyMode == "active" && !effAsync) || (h.ProxyMode == "passthrough" && effAsync) {
					errMsg.Store(fmt.Sprintf("torn mode vs async_warmup in /healthz rev=%d: mode=%q async=%v", h.PolicyRevision, h.ProxyMode, effAsync))
					return
				}
			}
		}()
	}

	wg.Wait()
	if v := errMsg.Load(); v != nil {
		t.Fatalf("R6-P1-01 atomic /healthz consistency failure: %v", v)
	}
}

// TestAuditR6_P201_And_P202_HonestAggregateROIAndSentDimensionMetering verifies:
// 1. Consumer-only pricing with unpriced compiler calls sets operating_cost_complete=false,
//    unknown_operating_cost_calls > 0, compiler_pricing_configured=false, pricing_basis="partial_unknown",
//    cost_break_even_reached=false, and roi_multiple=nil across /healthz, /api/savings, and /api/ledger.
// 2. Compressed requests with provider-reported sent tokens expose sent_provider_requests=1 and
//    sent_estimated_requests=0 on breakdowns.by_metering even when exact_requests=0 & estimated_requests=1.
func TestAuditR6_P201_And_P202_HonestAggregateROIAndSentDimensionMetering(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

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
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":35,"completion_tokens":8}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Concise policy: preserve retries=3, timeout=30s."}}],"usage":{"prompt_tokens":110,"completion_tokens":18}}`))
	}))
	defer compilerSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-r6-p201","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":64,"completion_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "consumer-only",
		Profiles: map[string]Profile{
			"consumer-only": {
				Name:                  "consumer-only",
				BaseURL:               compilerSrv.URL + "/v1/chat/completions",
				APIKey:                "comp-key",
				Model:                 "custom-unpriced-compiler",
				UpstreamOpenAI:        upstreamSrv.URL + "/v1",
				ValidationMode:        "compare",
				TokenEncoding:         "o200k_base",
				ConsumerInputUSDPer1M: 15.0,
			},
		},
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
	reqBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{"role": "system", "content": prompt},
			{"role": "user", "content": "run"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-user")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Check /healthz ROI maps (roi, session_roi, ledger_roi).
	healthRec := httptest.NewRecorder()
	mux.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var healthDoc struct {
		ROI        map[string]any `json:"roi"`
		SessionROI map[string]any `json:"session_roi"`
		LedgerROI  map[string]any `json:"ledger_roi"`
	}
	if err := json.Unmarshal(healthRec.Body.Bytes(), &healthDoc); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	for name, roi := range map[string]map[string]any{
		"roi":         healthDoc.ROI,
		"session_roi": healthDoc.SessionROI,
		"ledger_roi":  healthDoc.LedgerROI,
	} {
		if roi["operating_cost_complete"] != false {
			t.Fatalf("R6-P2-01 %s expected operating_cost_complete=false, got %v", name, roi["operating_cost_complete"])
		}
		if unk, _ := roi["unknown_operating_cost_calls"].(float64); unk < 2 {
			t.Fatalf("R6-P2-01 %s expected unknown_operating_cost_calls >= 2, got %v", name, roi["unknown_operating_cost_calls"])
		}
		if roi["consumer_pricing_configured"] != true || roi["compiler_pricing_configured"] != false {
			t.Fatalf("R6-P2-01 %s pricing flags wrong: consumer=%v compiler=%v", name, roi["consumer_pricing_configured"], roi["compiler_pricing_configured"])
		}
		if roi["pricing_basis"] != telemetry.PricingBasisPartialUnknown {
			t.Fatalf("R6-P2-01 %s pricing_basis=%v want %q", name, roi["pricing_basis"], telemetry.PricingBasisPartialUnknown)
		}
		if roi["cost_break_even_reached"] != false || roi["roi_multiple"] != nil {
			t.Fatalf("R6-P2-01 %s must not claim verified break-even/ROI multiple with unknown operating cost: break_even=%v multiple=%v",
				name, roi["cost_break_even_reached"], roi["roi_multiple"])
		}
	}

	// 2. Check /api/savings AND /api/ledger for both R6-P2-01 and R6-P2-02.
	for _, endpoint := range []string{"/api/savings?range=1h", "/api/ledger?range=1h"} {
		epRec := httptest.NewRecorder()
		mux.ServeHTTP(epRec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if epRec.Code != http.StatusOK {
			t.Fatalf("%s status=%d %s", endpoint, epRec.Code, epRec.Body.String())
		}
		var doc struct {
			NetSavings telemetry.NetSavingsMetrics `json:"net_savings"`
			Summary    telemetry.NetSavingsMetrics `json:"summary"`
			Breakdowns telemetry.LedgerBreakdowns  `json:"breakdowns"`
		}
		if err := json.Unmarshal(epRec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("decode %s: %v", endpoint, err)
		}
		ns := doc.NetSavings
		if strings.HasPrefix(endpoint, "/api/ledger") {
			ns = doc.Summary
		}
		if ns.OperatingCostComplete || ns.UnknownOperatingCostCalls < 2 || ns.PricingBasis != telemetry.PricingBasisPartialUnknown {
			t.Fatalf("R6-P2-01 %s net_savings mismatch: %+v", endpoint, ns)
		}
		if !ns.ConsumerPricingConfigured || ns.CompilerPricingConfigured {
			t.Fatalf("R6-P2-01 %s consumer/compiler flags mismatch: %+v", endpoint, ns)
		}
		bm := doc.Breakdowns.ByMetering
		if bm.ExactRequests != 0 || bm.EstimatedRequests != 1 || bm.SentProviderRequests != 1 || bm.SentEstimatedRequests != 0 {
			t.Fatalf("R6-P2-02 %s by_metering mismatch: got %+v want exact=0 est=1 sent_prov=1 sent_est=0", endpoint, bm)
		}
	}

	// 3. Force model-call eviction into rollup buckets via SetMaxModelCalls(1) and add a paid call,
	//    proving post-eviction /healthz ledger_roi + /api/savings + /api/ledger STILL report
	//    operating_cost_complete=false and pricing_basis="partial_unknown".
	costLedger.SetMaxModelCalls(1)
	_ = costLedger.AppendModelCall(telemetry.ModelCallCompleted{
		CallID:        "r6-post-evict-paid-call",
		Purpose:       telemetry.PurposeProxySyncCompile,
		ClientName:    "Codex",
		UpstreamModel: "gpt-4o",
		InputTokens:   1000,
		OutputTokens:  200,
		Pricing: telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  0.28,
			CompilerOutputUSDPer1M: 0.42,
			Configured:             true,
			CompilerConfigured:     true,
		},
		PricingBasis: telemetry.PricingBasisModelSnapshot,
		Timestamp:    time.Now(),
	})
	postHealthRec := httptest.NewRecorder()
	mux.ServeHTTP(postHealthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var postHealth struct {
		LedgerROI map[string]any `json:"ledger_roi"`
	}
	if err := json.Unmarshal(postHealthRec.Body.Bytes(), &postHealth); err != nil {
		t.Fatal(err)
	}
	if postHealth.LedgerROI["operating_cost_complete"] != false ||
		postHealth.LedgerROI["compiler_pricing_configured"] != false ||
		postHealth.LedgerROI["pricing_basis"] != telemetry.PricingBasisPartialUnknown ||
		postHealth.LedgerROI["cost_break_even_reached"] != false ||
		postHealth.LedgerROI["roi_multiple"] != nil {
		t.Fatalf("R6-P2-01 post-eviction /healthz ledger_roi lost incomplete operating cost state: %+v", postHealth.LedgerROI)
	}
	postLedgerRec := httptest.NewRecorder()
	mux.ServeHTTP(postLedgerRec, httptest.NewRequest(http.MethodGet, "/api/ledger?range=1h", nil))
	var postLedger struct {
		Summary  telemetry.NetSavingsMetrics `json:"summary"`
		Coverage telemetry.LedgerCoverage    `json:"coverage"`
	}
	if err := json.Unmarshal(postLedgerRec.Body.Bytes(), &postLedger); err != nil {
		t.Fatal(err)
	}
	if postLedger.Coverage.ModelCallDetailDropped == 0 {
		t.Fatalf("expected post-eviction model_call_detail_dropped > 0, got %+v", postLedger.Coverage)
	}
	if postLedger.Summary.OperatingCostComplete || postLedger.Summary.UnknownOperatingCostCalls < 2 || postLedger.Summary.PricingBasis != telemetry.PricingBasisPartialUnknown {
		t.Fatalf("R6-P2-01 post-eviction /api/ledger summary mismatch: %+v", postLedger.Summary)
	}
}

// TestAuditR6_P203_TruncatedCleanEOFSSEBlocksRealizedSavings verifies ACC-04 production SSE parity:
// 1. Clean transport EOF AFTER partial SSE chunks WITHOUT a protocol terminal marker
//    (OpenAI Chat missing [DONE]/finish_reason, OpenAI Responses missing response.completed/done,
//    Anthropic missing message_stop/message_delta.stop_reason, Gemini missing finishReason/usageMetadata)
//    MUST NOT book realized savings (adopted_total delta == 0, SavedTokens == 0, UpstreamOK == false).
// 2. Complete SSE streams carrying proper protocol terminal markers book realized savings normally.
// 3. Explicit protocol failure markers (OpenAI finish_reason="error", Responses response.incomplete,
//    Responses response.completed with status="failed") reject realized savings.
func TestAuditR6_P203_TruncatedCleanEOFSSEBlocksRealizedSavings(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var streamBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, streamBody.Load().(string))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "sse-r6",
		Profiles: map[string]Profile{
			"sse-r6": {
				Name:              "sse-r6",
				UpstreamOpenAI:    upstream.URL + "/v1",
				UpstreamAnthropic: upstream.URL,
				UpstreamGemini:    upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	boolPtr := func(b bool) *bool { return &b }
	_ = updateProxyPolicy(proxyPolicyPatch{
		LocalFastPath: boolPtr(true),
		AsyncWarmup:   boolPtr(false),
	})
	mux := newServerMux()

	redundantPrompt := strings.Repeat("Please   note   that   in   order   to   verify   this   configuration   correctly,   we   should   always   preserve   every   exact   flag   and   check   the   output   carefully.   ", 2)

	makeReq := func(proto string) *http.Request {
		switch proto {
		case "openai":
			b, _ := json.Marshal(map[string]any{
				"model": "gpt-4o", "stream": true,
				"messages": []map[string]string{{"role": "system", "content": redundantPrompt}, {"role": "user", "content": "hi"}},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(b))
			req.Header.Set("Authorization", "Bearer sk-test")
			req.Header.Set("Content-Type", "application/json")
			return req
		case "responses":
			b, _ := json.Marshal(map[string]any{
				"model": "gpt-5", "stream": true,
				"instructions": redundantPrompt,
				"input":        "hi",
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(b))
			req.Header.Set("Authorization", "Bearer sk-test")
			req.Header.Set("Content-Type", "application/json")
			return req
		case "anthropic":
			b, _ := json.Marshal(map[string]any{
				"model": "claude-sonnet-4-5", "max_tokens": 64, "stream": true,
				"system":   redundantPrompt,
				"messages": []map[string]string{{"role": "user", "content": "hi"}},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(b))
			req.Header.Set("x-api-key", "sk-ant-test")
			req.Header.Set("Content-Type", "application/json")
			return req
		case "gemini":
			b, _ := json.Marshal(map[string]any{
				"systemInstruction": map[string]any{"parts": []map[string]string{{"text": redundantPrompt}}},
				"contents":          []map[string]any{{"role": "user", "parts": []map[string]string{{"text": "hi"}}}},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", bytes.NewReader(b))
			req.Header.Set("x-goog-api-key", "AIza-test")
			req.Header.Set("Content-Type", "application/json")
			return req
		default:
			t.Fatalf("unknown proto %s", proto)
			return nil
		}
	}

	cases := []struct {
		name         string
		proto        string
		sse          string
		wantUpstream bool
	}{
		{
			name:         "openai_truncated_clean_eof_no_terminal",
			proto:        "openai",
			sse:          "data: {\"id\":\"chat-1\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n",
			wantUpstream: false,
		},
		{
			name:         "openai_finish_reason_error",
			proto:        "openai",
			sse:          "data: {\"id\":\"chat-err\",\"choices\":[{\"delta\":{},\"finish_reason\":\"error\"}]}\n\ndata: [DONE]\n\n",
			wantUpstream: false,
		},
		{
			name:         "openai_complete_done",
			proto:        "openai",
			sse:          "data: {\"id\":\"chat-ok\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":{\"prompt_tokens\":60}}\n\ndata: [DONE]\n\n",
			wantUpstream: true,
		},
		{
			name:         "openai_complete_finish_reason_stop",
			proto:        "openai",
			sse:          "data: {\"id\":\"chat-ok2\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":60}}\n\n",
			wantUpstream: true,
		},
		{
			name:         "responses_truncated_clean_eof_no_terminal",
			proto:        "responses",
			sse:          "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n",
			wantUpstream: false,
		},
		{
			name:         "responses_incomplete_event",
			proto:        "responses",
			sse:          "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n",
			wantUpstream: false,
		},
		{
			name:         "responses_completed_status_failed",
			proto:        "responses",
			sse:          "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"failed\",\"usage\":{\"input_tokens\":55}}}\n\n",
			wantUpstream: false,
		},
		{
			name:         "responses_complete_event",
			proto:        "responses",
			sse:          "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":55}}}\n\n",
			wantUpstream: true,
		},
		{
			name:         "anthropic_truncated_clean_eof_after_message_start",
			proto:        "anthropic",
			sse:          "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":70}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"partial\"}}\n\n",
			wantUpstream: false,
		},
		{
			name:         "anthropic_complete_message_stop",
			proto:        "anthropic",
			sse:          "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":70}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ok\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			wantUpstream: true,
		},
		{
			name:         "anthropic_complete_message_delta_stop_reason",
			proto:        "anthropic",
			sse:          "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":70}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
			wantUpstream: true,
		},
		{
			name:         "gemini_truncated_clean_eof_no_finish_or_usage",
			proto:        "gemini",
			sse:          "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}]}\n\n",
			wantUpstream: false,
		},
		{
			name:         "gemini_complete_finish_reason",
			proto:        "gemini",
			sse:          "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n",
			wantUpstream: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			streamBody.Store(tc.sse)
			before := proxyMetricsSnapshot()

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, makeReq(tc.proto))
			drainAsyncLogRedaction(time.Second)

			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP status=%d want 200", rec.Code)
			}
			reqID := rec.Header().Get("X-Babel-Request-Id")
			if reqID == "" {
				t.Fatalf("missing X-Babel-Request-Id")
			}
			after := proxyMetricsSnapshot()

			lookup := costLedger.QueryByRequestID(reqID)
			if !lookup.Found || lookup.Entry == nil {
				t.Fatalf("ledger entry not found for request_id=%s", reqID)
			}
			if tc.wantUpstream {
				if !lookup.Entry.UpstreamOK {
					t.Fatalf("expected UpstreamOK=true for complete SSE, got entry=%+v", lookup.Entry)
				}
				if lookup.Entry.SavedTokens <= 0 {
					t.Fatalf("expected SavedTokens > 0 for complete SSE, got %+v", lookup.Entry)
				}
				if after["adopted_total"]-before["adopted_total"] != 1 {
					t.Fatalf("adopted_total delta=%d want 1", after["adopted_total"]-before["adopted_total"])
				}
				if after["upstream_error_total"] != before["upstream_error_total"] {
					t.Fatalf("upstream_error_total changed on complete SSE: %d -> %d", before["upstream_error_total"], after["upstream_error_total"])
				}
			} else {
				if lookup.Entry.UpstreamOK {
					t.Fatalf("ACC-04 violation: truncated/error SSE booked UpstreamOK=true! entry=%+v", lookup.Entry)
				}
				if lookup.Entry.SavedTokens != 0 {
					t.Fatalf("ACC-04 violation: truncated/error SSE booked SavedTokens=%d want 0", lookup.Entry.SavedTokens)
				}
				if after["adopted_total"] != before["adopted_total"] || after["adopted_saved_tokens_total"] != before["adopted_saved_tokens_total"] {
					t.Fatalf("ACC-04 violation: truncated/error SSE incremented adopted metrics: before=%v after=%v", before, after)
				}
				if after["upstream_error_total"]-before["upstream_error_total"] != 1 {
					t.Fatalf("upstream_error_total delta=%d want 1", after["upstream_error_total"]-before["upstream_error_total"])
				}
			}
		})
	}
}

// TestAuditR6_P205_DryRunHolisticToolSavingsMatchesLive1To1 verifies that Dry-Run mode evaluates
// mixed tool-description + tool-schema candidates against a copy-on-write tools clone and measures
// the serialized candidate tools section using the EXACT SAME holistic measurement as Live mode:
// - Dry-Run saved_tokens == Live saved_tokens (1:1 exact equality)
// - Dry-Run candidate_tokens == Live candidate_tokens (1:1 exact equality)
// - Dry-Run forwarded upstream payload is byte-identical to original raw request body.
func TestAuditR6_P205_DryRunHolisticToolSavingsMatchesLive1To1(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const enc = "o200k_base"
	var lastForwardedBody atomic.Value
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		lastForwardedBody.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-r6-p205","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				TokenEncoding:     enc,
				StrategyPreset:    "local_only",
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

	// Construct tricky descriptions with escaped quotes, embedded newlines, repeated spaces, and adjacent
	// prunable JSON schema fields — the exact scenario where component-delta summing diverges from
	// holistic serialized JSON token measurement!
	trickyDesc := "Query   production   \"cluster\"   inventory\n\n\nwith   \"strict\"   validation   and   full   deployment   health   snapshots   for   \"us-west-2\"   namespaces."
	trickyParamDesc := "Filter   expression   accepting   \"env=prod\"\n\n\nor   \"tier=critical\"   across   all   availability   zones."

	buildOpenAIBody := func() []byte {
		b, _ := json.Marshal(map[string]any{
			"model": "gpt-4o",
			"messages": []map[string]any{
				{"role": "user", "content": "check cluster"},
			},
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "query_inventory",
						"description": trickyDesc,
						"parameters": map[string]any{
							"type":        "object",
							"readOnly":    false,
							"writeOnly":   false,
							"nullable":    false,
							"$defs":       map[string]any{},
							"definitions": map[string]any{},
							"properties": map[string]any{
								"filter": map[string]any{
									"type":        "string",
									"description": trickyParamDesc,
									"deprecated":  false,
								},
								"limit": map[string]any{
									"type":        "integer",
									"description": "Maximum   number   of   rows   returned   for   the   \"query\"   batch\n\n\ndefaulting   to   100   records.",
									"nullable":    false,
								},
							},
						},
					},
				},
			},
		})
		return b
	}

	buildAnthropicBody := func() []byte {
		b, _ := json.Marshal(map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 128,
			"messages":   []map[string]any{{"role": "user", "content": "check cluster"}},
			"tools": []any{
				map[string]any{
					"name":        "query_inventory",
					"description": trickyDesc,
					"input_schema": map[string]any{
						"type":        "object",
						"readOnly":    false,
						"writeOnly":   false,
						"$defs":       map[string]any{},
						"definitions": map[string]any{},
						"properties": map[string]any{
							"filter": map[string]any{
								"type":        "string",
								"description": trickyParamDesc,
								"deprecated":  false,
							},
						},
					},
				},
			},
		})
		return b
	}

	for _, tc := range []struct {
		name       string
		path       string
		authHeader string
		authValue  string
		body       []byte
	}{
		{"openai_chat", "/v1/chat/completions", "Authorization", "Bearer sk-test", buildOpenAIBody()},
		{"anthropic", "/v1/messages", "x-api-key", "sk-ant-test", buildAnthropicBody()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runMode := func(mode string, dry bool) (reqOrig, reqSent, headerSaved int, metering telemetry.MeteringDetail, forwarded string) {
				t.Helper()
				m := mode
				_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: &m})
				req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(tc.authHeader, tc.authValue)
				if dry {
					req.Header.Set("X-Babel-Dry-Run", "true")
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("mode=%s failed: %d %s", mode, rec.Code, rec.Body.String())
				}
				drainAsyncLogRedaction(time.Second)
				reqOrig, _ = strconv.Atoi(rec.Header().Get("X-Babel-Request-Original-Tokens"))
				reqSent, _ = strconv.Atoi(rec.Header().Get("X-Babel-Request-Sent-Tokens"))
				if dry {
					headerSaved, _ = strconv.Atoi(rec.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
				} else {
					headerSaved, _ = strconv.Atoi(rec.Header().Get("X-Babel-Saved-Tokens"))
				}
				reqID := rec.Header().Get("X-Babel-Request-Id")
				lookup := costLedger.QueryByRequestID(reqID)
				if !lookup.Found || lookup.Entry == nil {
					t.Fatalf("missing ledger entry for reqID=%s", reqID)
				}
				// Find inspector metering on the matching proxy log to verify CandidateTokens directly.
				logsMutex.RLock()
				var foundMetering *telemetry.MeteringDetail
				for _, lg := range proxyLogs {
					if lg.RequestID == reqID && lg.Metering != nil {
						cp := *lg.Metering
						foundMetering = &cp
						break
					}
				}
				logsMutex.RUnlock()
				if foundMetering == nil {
					t.Fatalf("missing MeteringDetail on proxy log for reqID=%s", reqID)
				}
				forwarded, _ = lastForwardedBody.Load().(string)
				return reqOrig, reqSent, headerSaved, *foundMetering, forwarded
			}

			liveOrig, liveSent, liveSaved, liveMeter, liveForwarded := runMode("active", false)
			dryOrig, drySent, drySaved, dryMeter, dryForwarded := runMode("dry_run", true)

			if liveSaved <= 0 {
				t.Fatalf("expected positive liveSaved, got %d", liveSaved)
			}
			if liveForwarded == string(tc.body) {
				t.Fatalf("expected live mode to compress forwarded request body")
			}
			if dryForwarded != string(tc.body) {
				t.Fatalf("R6-P2-05 violation: dry-run mutated forwarded body!\ngot:  %s\nwant: %s", dryForwarded, string(tc.body))
			}
			if dryOrig != liveOrig || drySent != liveOrig {
				t.Fatalf("R6-P2-05 denominator/sent mismatch: live=(%d,%d) dry=(%d,%d)", liveOrig, liveSent, dryOrig, drySent)
			}
			if drySaved != liveSaved {
				t.Fatalf("R6-P2-05 violation: dry-run saved_tokens (%d) != live saved_tokens (%d)", drySaved, liveSaved)
			}
			if dryMeter.SavedTokens != liveMeter.SavedTokens || dryMeter.CandidateTokens != liveMeter.CandidateTokens {
				t.Fatalf("R6-P2-05 violation: metering mismatch: live=%+v dry=%+v", liveMeter, dryMeter)
			}
		})
	}
}
