package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestAuditR2_ACC02_AsyncWarmupBookedWithoutCacheHit verifies that background async warmup LLM
// spend is always booked into live operating cost even when never subsequently cache-hit.
func TestAuditR2_ACC02_AsyncWarmupBookedWithoutCacheHit(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	const warmupPrompt = "You are a backend platform reliability architect. Please carefully review all distributed tracing spans, retry budgets, circuit breaker thresholds, and error handling invariants before proposing any schema or API changes across microservices."
	var compilerCalls atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerCalls.Add(1)
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply := "Backend reliability architect: review tracing spans, retry budgets, circuit breakers, error invariants before schema/API changes."
		if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
			reply = `{"pass":true,"missing":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "w-1",
			"model": "deepseek-chat",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000},
		})
	}))
	defer compilerSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":60,"output_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                   "main",
				BaseURL:                compilerSrv.URL + "/chat/completions",
				APIKey:                 "comp-key",
				Model:                  "deepseek-chat",
				UpstreamAnthropic:      upstreamSrv.URL,
				StrategyPreset:         "balanced",
				CompilerInputUSDPer1M:  0.50,
				CompilerOutputUSDPer1M: 1.00,
				ConsumerInputUSDPer1M:  3.00,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(true),
		LocalFastPath: boolPtr(false),
	})

	mux := newServerMux()
	body, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     warmupPrompt,
		"messages":   []map[string]any{{"role": "user", "content": "check"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy request failed: %d %s", rec.Code, rec.Body.String())
	}

	// Wait for background async warmup worker to finish; NEVER send a second request!
	drainShadowWarmup(5 * time.Second)
	if compilerCalls.Load() == 0 {
		t.Fatalf("expected async warmup to call compiler model at least once")
	}

	rep, err := costLedger.QueryReport("1h", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.NetSavings.CostBreakdown.AsyncWarmupUSD <= 0 {
		t.Fatalf("expected async_warmup_usd > 0 in cost breakdown, got %+v", rep.NetSavings.CostBreakdown)
	}
	if rep.NetSavings.TotalOperatingCostUSD <= 0 {
		t.Fatalf("expected total_operating_cost_usd > 0 even without subsequent cache hit, got %+v", rep.NetSavings)
	}
	if rep.ProxyActual.SavedTokens != 0 {
		t.Fatalf("first-seen warmup request must not claim realized savings, got %d", rep.ProxyActual.SavedTokens)
	}
	// Verify ACC-10 / R2-P2-05: first-seen warmup block reason propagated structurally to request ReasonCode!
	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsResp struct {
		Logs []ProxyLog `json:"logs"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsResp); err != nil || len(logsResp.Logs) == 0 {
		t.Fatalf("decode /api/logs: err=%v len=%d", err, len(logsResp.Logs))
	}
	if logsResp.Logs[0].ReasonCode != telemetry.ReasonFirstSeenWarmup {
		t.Fatalf("expected structured ReasonCode=%q for async warmup, got %q (block_reasons=%+v)", telemetry.ReasonFirstSeenWarmup, logsResp.Logs[0].ReasonCode, logsResp.Logs[0].BlockReasons)
	}
}

// TestAuditR2_ACC03_IndependentPerModelPricingSnapshots verifies that fallback, reader, and auditor
// profiles are priced at their own independent model rates rather than the primary compiler rate.
func TestAuditR2_ACC03_IndependentPerModelPricingSnapshots(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	const prompt = "You are a senior distributed systems engineer. Carefully verify every database migration, preserve `--strict`, `/v1/migrate`, timeout <= 30s, retries >= 3, and never skip rollback verification checks."

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "p1",
			"model": "primary-comp",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": "Distributed systems engineer: verify DB migrations; keep `--strict`, `/v1/migrate`, timeout <= 30s, retries >= 3; never skip rollback verification."},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000}, // primary = 1M*0.10 + 0.5M*0.20 = $0.20
		})
	}))
	defer primarySrv.Close()

	readerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "r1",
			"model": "reader-model",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": `{"schema_version":1,"entities":["DB migrations"],"relations":[{"subject":"Distributed systems engineer","relation":"verify","object":"DB migrations","conditions":[],"scope":"all","modality":"obligation","negated":false,"quantities":[],"evidence":"verify DB migrations"}],"ambiguities":[]}`},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000}, // reader = 1M*0.40 + 0.5M*0.80 = $0.80
		})
	}))
	defer readerSrv.Close()

	auditorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "a1",
			"model": "auditor-model",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": `{"pass":true,"missing":[]}`},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000}, // auditor = 1M*2.00 + 0.5M*4.00 = $4.00
		})
	}))
	defer auditorSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":35,"output_tokens":3}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary": {
				Name:                   "primary",
				BaseURL:                primarySrv.URL + "/chat/completions",
				APIKey:                 "k-primary",
				Model:                  "primary-comp",
				UpstreamAnthropic:      upstreamSrv.URL,
				ValidationMode:         "blind",
				ReaderProfile:          "reader",
				AuditProfile:           "auditor",
				CompilerInputUSDPer1M:  0.10,
				CompilerOutputUSDPer1M: 0.20,
				ConsumerInputUSDPer1M:  3.00,
			},
			"reader": {
				Name:                   "reader",
				BaseURL:                readerSrv.URL + "/chat/completions",
				APIKey:                 "k-reader",
				Model:                  "reader-model",
				CompilerInputUSDPer1M:  0.40,
				CompilerOutputUSDPer1M: 0.80,
			},
			"auditor": {
				Name:                   "auditor",
				BaseURL:                auditorSrv.URL + "/chat/completions",
				APIKey:                 "k-auditor",
				Model:                  "auditor-model",
				CompilerInputUSDPer1M:  2.00,
				CompilerOutputUSDPer1M: 4.00,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	defer func() { proxyValidationCacheTTL = oldValTTL }()

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(false),
		LocalFastPath: boolPtr(false),
	})

	mux := newServerMux()
	body, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     prompt,
		"messages":   []map[string]any{{"role": "user", "content": "run"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy request failed: %d %s", rec.Code, rec.Body.String())
	}

	rep, err := costLedger.QueryReport("1h", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Primary compiler = $0.20, Blind Reader = $0.80, Blind Auditor = $4.00 => Total = $5.00.
	if math.Abs(rep.NetSavings.CostBreakdown.SyncCompileUSD-0.20) > 1e-6 {
		t.Fatalf("SyncCompileUSD = %.6f, want 0.20 (breakdown=%+v)", rep.NetSavings.CostBreakdown.SyncCompileUSD, rep.NetSavings.CostBreakdown)
	}
	if math.Abs(rep.NetSavings.CostBreakdown.ReaderUSD-0.80) > 1e-6 {
		t.Fatalf("ReaderUSD = %.6f, want 0.80 (breakdown=%+v)", rep.NetSavings.CostBreakdown.ReaderUSD, rep.NetSavings.CostBreakdown)
	}
	if math.Abs(rep.NetSavings.CostBreakdown.ValidatorUSD-4.00) > 1e-6 {
		t.Fatalf("ValidatorUSD = %.6f, want 4.00 (breakdown=%+v)", rep.NetSavings.CostBreakdown.ValidatorUSD, rep.NetSavings.CostBreakdown)
	}
	wantTotalOp := 5.00
	if math.Abs(rep.NetSavings.TotalOperatingCostUSD-wantTotalOp) > 1e-6 {
		t.Fatalf("TotalOperatingCostUSD = %.6f, want %.6f (breakdown=%+v)", rep.NetSavings.TotalOperatingCostUSD, wantTotalOp, rep.NetSavings.CostBreakdown)
	}
}

// TestAuditR2_ACC04_ACC05_ACC06_UpstreamFailureAndManualWorkbenchSeparation verifies:
// - Upstream 500 books $0 realized savings AND preserves incurred compiler/validator spend without double-counting.
// - Manual /api/compile and Dry-Run spend stay strictly separate from live proxy operating cost.
func TestAuditR2_ACC04_ACC05_ACC06_UpstreamFailureAndManualWorkbenchSeparation(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply := "Review changes carefully; preserve `--json`, `/api/config`, timeout <= 30s, retries >= 3; never drop errors."
		if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
			reply = `{"pass":true,"missing":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "c1",
			"model": "deepseek-chat",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000}, // $1 + $1 = $2.00 per call
		})
	}))
	defer compilerSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"upstream 500"}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                   "main",
				BaseURL:                compilerSrv.URL + "/chat/completions",
				APIKey:                 "comp-key",
				Model:                  "deepseek-chat",
				UpstreamAnthropic:      upstreamSrv.URL,
				CompilerInputUSDPer1M:  1.00,
				CompilerOutputUSDPer1M: 2.00,
				ConsumerInputUSDPer1M:  5.00,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	defer func() { proxyValidationCacheTTL = oldValTTL }()

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(false),
		LocalFastPath: boolPtr(false),
	})

	mux := newServerMux()

	// 1. Live proxy request where compiler+validator succeed ($2 + $2 = $4), then upstream returns 500!
	const prompt1 = "You are a senior software engineering assistant. Please carefully review every single code change, preserve `--json`, `/api/config`, timeout <= 30s, retries >= 3, and never drop error handling."
	body1, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     prompt1,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body1))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "anth-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 from upstream, got %d", rec1.Code)
	}

	// 2. Manual workbench /api/compile call (with verify=true, distinct text) -> MUST stay out of live operating cost!
	wbBody, _ := json.Marshal(map[string]any{
		"text":     "Manual workbench prompt: carefully review every pull request, preserve `--json`, `/api/config`, timeout <= 30s, retries >= 3, and never drop error handling.",
		"no_cache": true,
		"verify":   true,
	})
	wbReq := httptest.NewRequest(http.MethodPost, "/api/compile", bytes.NewReader(wbBody))
	wbReq.Header.Set("Content-Type", "application/json")
	wbRec := httptest.NewRecorder()
	mux.ServeHTTP(wbRec, wbReq)
	if wbRec.Code != http.StatusOK {
		t.Fatalf("POST /api/compile failed: %d %s", wbRec.Code, wbRec.Body.String())
	}

	rep, err := costLedger.QueryReport("1h", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.ProxyActual.SavedTokens != 0 || rep.NetSavings.ProxyGrossSavedUSD != 0 {
		t.Fatalf("upstream 500 must book $0 realized savings, got saved=%d gross=%.6f", rep.ProxyActual.SavedTokens, rep.NetSavings.ProxyGrossSavedUSD)
	}
	// Live proxy incurred 1 compiler call ($2) + 1 validator call ($2) = $4.00; manual workbench ($4.00) must NOT be mixed in!
	if math.Abs(rep.NetSavings.TotalOperatingCostUSD-4.0) > 1e-6 {
		t.Fatalf("TotalOperatingCostUSD = %.6f, want 4.0 (breakdown=%+v)", rep.NetSavings.TotalOperatingCostUSD, rep.NetSavings.CostBreakdown)
	}
	if math.Abs(rep.NetSavings.NetSavedUSD-(-4.0)) > 1e-6 {
		t.Fatalf("NetSavedUSD = %.6f, want -4.0", rep.NetSavings.NetSavedUSD)
	}
	if math.Abs(rep.NetSavings.CostBreakdown.ManualWorkbenchUSD-4.0) > 1e-6 {
		t.Fatalf("ManualWorkbenchUSD = %.6f, want 4.0", rep.NetSavings.CostBreakdown.ManualWorkbenchUSD)
	}
}

// TestAuditR2_P103_DryRunStopPassthroughVsEnableCompression verifies:
// - POST /api/dry-run/lab (and alias /api/dry-run/session):
//   - "start" -> proxy_mode="dry_run", experiment_state="running"
//   - "stop" -> proxy_mode="passthrough", experiment_state="completed" (subsequent request ZERO mutation!)
//   - "enable_compression" -> proxy_mode="active", experiment_state="completed" (subsequent request compressed!)
//   - "reset" -> preserves proxy_mode, sets experiment_state="idle"
func TestAuditR2_P103_DryRunStopPassthroughVsEnableCompression(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var mu sync.Mutex
	var forwardedBodies []string
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		forwardedBodies = append(forwardedBodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":120,"output_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")

	mux := newServerMux()

	// Compressible local_fast prompt (repeated filler + whitespace).
	compressibleSystem := strings.Repeat("Please make sure that in order to accomplish this task you carefully follow all of the following instructions without exception.   \n\n\n", 4)
	reqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     compressibleSystem,
		"messages":   []map[string]any{{"role": "user", "content": "ping"}},
	})

	// 1. Start via /api/dry-run/session alias -> dry_run / running
	startRec := httptest.NewRecorder()
	mux.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/session", strings.NewReader(`{"action":"start"}`)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start dry-run/session failed: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp map[string]any
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)
	if startResp["proxy_mode"] != "dry_run" || startResp["experiment_state"] != "running" {
		t.Fatalf("start response mode=%v state=%v", startResp["proxy_mode"], startResp["experiment_state"])
	}

	// 2. Stop via /api/dry-run/lab -> MUST enter passthrough (NOT active!) and experiment_state="completed"
	stopRec := httptest.NewRecorder()
	mux.ServeHTTP(stopRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"stop"}`)))
	if stopRec.Code != http.StatusOK {
		t.Fatalf("stop dry-run/lab failed: %d %s", stopRec.Code, stopRec.Body.String())
	}
	var stopResp map[string]any
	_ = json.Unmarshal(stopRec.Body.Bytes(), &stopResp)
	if stopResp["proxy_mode"] != "passthrough" || stopResp["experiment_state"] != "completed" {
		t.Fatalf("stop response mode=%v state=%v, want passthrough/completed", stopResp["proxy_mode"], stopResp["experiment_state"])
	}

	// Verify subsequent proxy request in passthrough mode is 100% BYTE-IDENTICAL with X-Babel-Status: passthrough!
	passReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	passReq.Header.Set("Content-Type", "application/json")
	passReq.Header.Set("x-api-key", "anth-key")
	passRec := httptest.NewRecorder()
	mux.ServeHTTP(passRec, passReq)
	if passRec.Code != http.StatusOK {
		t.Fatalf("passthrough request failed: %d %s", passRec.Code, passRec.Body.String())
	}
	if passRec.Header().Get("X-Babel-Status") != "passthrough" {
		t.Fatalf("expected X-Babel-Status=passthrough, got %q", passRec.Header().Get("X-Babel-Status"))
	}
	mu.Lock()
	gotPassBody := forwardedBodies[len(forwardedBodies)-1]
	mu.Unlock()
	if gotPassBody != string(reqBody) {
		t.Fatalf("passthrough mode mutated request body! len=%d vs orig=%d", len(gotPassBody), len(reqBody))
	}

	// Verify ACC-10: passthrough request marks unexecuted stages as executed=false, status=not_applicable!
	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsOut struct {
		ProxyMode       string     `json:"proxy_mode"`
		ExperimentState string     `json:"experiment_state"`
		Logs            []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsRec.Body.Bytes(), &logsOut)
	if logsOut.ProxyMode != "passthrough" || logsOut.ExperimentState != "completed" {
		t.Fatalf("/api/logs mode=%q state=%q", logsOut.ProxyMode, logsOut.ExperimentState)
	}
	if len(logsOut.Logs) == 0 || logsOut.Logs[0].Mode != "passthrough" {
		t.Fatalf("expected passthrough log mode, got %+v", logsOut.Logs)
	}
	for _, st := range logsOut.Logs[0].Stages {
		if st.Name == "validate" && (st.Executed || st.Status != "not_applicable") {
			t.Fatalf("passthrough validate stage must be executed=false status=not_applicable, got %+v", st)
		}
	}

	// 3. Reset while in passthrough -> MUST preserve proxy_mode="passthrough" and set experiment_state="idle"
	resetRec := httptest.NewRecorder()
	mux.ServeHTTP(resetRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"reset"}`)))
	var resetResp map[string]any
	_ = json.Unmarshal(resetRec.Body.Bytes(), &resetResp)
	if resetResp["proxy_mode"] != "passthrough" || resetResp["experiment_state"] != "idle" {
		t.Fatalf("reset response mode=%v state=%v, want passthrough/idle", resetResp["proxy_mode"], resetResp["experiment_state"])
	}

	// 4. Enable compression -> proxy_mode="active", subsequent request IS compressed!
	enRec := httptest.NewRecorder()
	mux.ServeHTTP(enRec, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"enable_compression"}`)))
	var enResp map[string]any
	_ = json.Unmarshal(enRec.Body.Bytes(), &enResp)
	if enResp["proxy_mode"] != "active" || enResp["experiment_state"] != "completed" {
		t.Fatalf("enable_compression mode=%v state=%v, want active/completed", enResp["proxy_mode"], enResp["experiment_state"])
	}

	actReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	actReq.Header.Set("Content-Type", "application/json")
	actReq.Header.Set("x-api-key", "anth-key")
	actRec := httptest.NewRecorder()
	mux.ServeHTTP(actRec, actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("active request failed: %d", actRec.Code)
	}
	mu.Lock()
	gotActiveBody := forwardedBodies[len(forwardedBodies)-1]
	mu.Unlock()
	if len(gotActiveBody) >= len(reqBody) {
		t.Fatalf("expected active mode to compress body, got len=%d >= orig=%d", len(gotActiveBody), len(reqBody))
	}
}

// TestAuditR2_P106_GradedProxyProbePartialVsPassed verifies:
// - Without upstream_api_key -> status="partial", ok=false, live_upstream_request="not_tested", truthful Chinese message.
// - With upstream_api_key -> routed through real handleStructuredProxy, status="passed", ok=true.
func TestAuditR2_P106_GradedProxyProbePartialVsPassed(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"OK"}],"usage":{"input_tokens":50,"output_tokens":2}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")

	mux := newServerMux()

	// 1. Omitting upstream_api_key -> partial (NEVER passed/ok=true!)
	partRec := httptest.NewRecorder()
	mux.ServeHTTP(partRec, httptest.NewRequest(http.MethodPost, "/api/test/proxy", strings.NewReader(`{"protocol":"anthropic"}`)))
	var partResp proxyChainTestResponse
	if err := json.Unmarshal(partRec.Body.Bytes(), &partResp); err != nil {
		t.Fatalf("decode partial probe: %v", err)
	}
	if partResp.OK || partResp.Status != "partial" {
		t.Fatalf("expected ok=false status=partial without upstream_api_key, got ok=%v status=%q detail=%q", partResp.OK, partResp.Status, partResp.Detail)
	}
	if !strings.Contains(partResp.Detail, "尚未完成上游端到端验证") {
		t.Fatalf("expected truthful partial detail, got %q", partResp.Detail)
	}
	foundLiveNotTested := false
	for _, ps := range partResp.ProbeStages {
		if ps.Name == "live_upstream_request" && ps.Status == "not_tested" {
			foundLiveNotTested = true
		}
	}
	if !foundLiveNotTested {
		t.Fatalf("expected live_upstream_request=not_tested, got %+v", partResp.ProbeStages)
	}

	// 2. Supplying upstream_api_key -> real local proxy pipeline end-to-end -> passed & ok=true!
	passRec := httptest.NewRecorder()
	mux.ServeHTTP(passRec, httptest.NewRequest(http.MethodPost, "/api/test/proxy", strings.NewReader(`{"protocol":"anthropic","upstream_api_key":"live-key"}`)))
	var passResp proxyChainTestResponse
	if err := json.Unmarshal(passRec.Body.Bytes(), &passResp); err != nil {
		t.Fatalf("decode passed probe: %v", err)
	}
	if !passResp.OK || passResp.Status != "passed" || !passResp.UpstreamForwarded || passResp.UpstreamStatus != 200 {
		t.Fatalf("expected ok=true status=passed with live key, got %+v", passResp)
	}
}

// TestAuditR2_ACC09_SessionVsLedgerScopeAfterRestart verifies that after persisting and reloading
// the cost ledger (simulating a process restart), session_roi reflects ONLY the new session while
// ledger_roi reflects persisted + new totals.
func TestAuditR2_ACC09_SessionVsLedgerScopeAfterRestart(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":40,"output_tokens":3}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:                  "main",
				UpstreamAnthropic:     upstreamSrv.URL,
				StrategyPreset:        "local_only",
				ConsumerInputUSDPer1M: 10.0,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")

	// Seed 2 historical entries into costLedger and save to disk.
	now := time.Now()
	for i := 0; i < 2; i++ {
		_ = costLedger.AppendRequest(telemetry.RequestCompleted{
			RequestID:           "hist-" + time.Duration(i).String(),
			Timestamp:           now.Add(-5 * time.Minute),
			Protocol:            "anthropic",
			Mode:                "live",
			UpstreamOK:          true,
			UpstreamStatus:      200,
			OriginalTokens:      10_000,
			SavedTokens:         5_000,
			ModelCallsAccounted: true,
			PricingSnapshot:     telemetry.PricingSnapshot{ConsumerInputUSDPer1M: 10.0, Configured: true},
		})
	}
	if err := saveCostLedgerErr(); err != nil {
		t.Fatalf("saveCostLedgerErr failed: %v", err)
	}

	// Simulate fresh process restart: clear sessionLedger + proxyMetrics + costLedger, then reload ONLY costLedger from disk!
	_ = sessionLedger.Reset()
	_ = costLedger.Reset()
	resetProxyBreakdownMetrics()
	proxyMetrics.requestsTotal.Store(0)
	proxyMetrics.adoptedSavedTokensTotal.Store(0)
	if err := loadCostLedgerErr(); err != nil {
		t.Fatalf("loadCostLedgerErr failed: %v", err)
	}

	// Execute 1 new request in the new process session.
	mux := newServerMux()
	prompt := strings.Repeat("Please make sure that in order to accomplish this task you carefully follow all of the following instructions without exception.   \n\n\n", 4)
	body, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     prompt,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("new session request failed: %d", rec.Code)
	}

	// Check /healthz exposes explicit session_roi (scope="session") vs ledger_roi (scope="ledger")!
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp struct {
		ROI        map[string]any `json:"roi"`
		SessionROI map[string]any `json:"session_roi"`
		LedgerROI  map[string]any `json:"ledger_roi"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if hResp.SessionROI["scope"] != "session" {
		t.Fatalf("session_roi.scope = %v, want session", hResp.SessionROI["scope"])
	}
	if hResp.LedgerROI["scope"] != "ledger" {
		t.Fatalf("ledger_roi.scope = %v, want ledger", hResp.LedgerROI["scope"])
	}
	sessSaved, _ := hResp.SessionROI["adopted_saved_tokens"].(float64)
	ledSaved, _ := hResp.LedgerROI["adopted_saved_tokens"].(float64)
	if sessSaved <= 0 || ledSaved < sessSaved+10_000 {
		t.Fatalf("session_roi and ledger_roi not properly scoped: session_saved=%.0f ledger_saved=%.0f", sessSaved, ledSaved)
	}
}

// TestAuditR2_P201_P202_P203_BypassCoverageDryRunSymmetryAndMeteringQuality verifies:
// - Bypass requests increment Coverage.UnmeteredRequests and honest MeteringCoveragePct.
// - Dry-Run tool schema denominator matches Live tool schema denominator (R2-P2-02).
// - Compressed request with cl100k_base + provider prompt_tokens reports MeteringQuality{original: "tokenizer", sent: "provider", savings: "estimated"} & ExactMetering=false (R2-P2-03).
func TestAuditR2_P201_P202_P203_BypassCoverageDryRunSymmetryAndMeteringQuality(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":5}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "local_only",
				TokenEncoding:     "cl100k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")

	mux := newServerMux()
	// Mixed request: short prose system prompt + unprotected tool schema with lossless-prunable JSON Schema metadata!
	mixedPayload, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     "Short system note.",
		"tools": []map[string]any{{
			"name":        "search_docs",
			"description": "Search internal engineering documentation across repositories.",
			"input_schema": map[string]any{
				"$schema": "http://json-schema.org/draft-07/schema#",
				"type":    "object",
				"properties": map[string]any{
					"query": map[string]any{
						"title":       "query",
						"type":        "string",
						"description": "   ",
						"examples":    []string{},
					},
					"limit": map[string]any{
						"title":       "limit",
						"type":        "integer",
						"description": "",
						"examples":    []int{},
					},
					"namespace": map[string]any{
						"title":       "namespace",
						"type":        "string",
						"description": "  ",
						"examples":    []string{},
					},
				},
				"required": []string{},
			},
		}},
		"messages": []map[string]any{{"role": "user", "content": "find docs"}},
	})

	// 1. Live request
	liveReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedPayload))
	liveReq.Header.Set("Content-Type", "application/json")
	liveReq.Header.Set("x-api-key", "anth-key")
	liveRec := httptest.NewRecorder()
	mux.ServeHTTP(liveRec, liveReq)
	if liveRec.Code != http.StatusOK {
		t.Fatalf("live mixed request failed: %d", liveRec.Code)
	}

	// 2. Dry-Run request on identical payload
	dryReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedPayload))
	dryReq.Header.Set("Content-Type", "application/json")
	dryReq.Header.Set("x-api-key", "anth-key")
	dryReq.Header.Set("X-Babel-Dry-Run", "true")
	dryRec := httptest.NewRecorder()
	mux.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dry-run mixed request failed: %d", dryRec.Code)
	}

	// 3. Bypass request (R2-P2-01)
	bypReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(mixedPayload))
	bypReq.Header.Set("Content-Type", "application/json")
	bypReq.Header.Set("x-api-key", "anth-key")
	bypReq.Header.Set("X-Babel-Bypass", "true")
	bypRec := httptest.NewRecorder()
	mux.ServeHTTP(bypRec, bypReq)
	if bypRec.Code != http.StatusOK {
		t.Fatalf("bypass request failed: %d", bypRec.Code)
	}

	// Verify R2-P2-02: Dry-Run and Live denominators are IDENTICAL!
	rep, err := costLedger.QueryReport("1h", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.ProxyActual.TotalOrigTokens <= 0 || rep.DryRunPotential.OrigTokens != rep.ProxyActual.TotalOrigTokens {
		t.Fatalf("R2-P2-02 Dry-Run vs Live denominator asymmetry: live=%d dry_run=%d", rep.ProxyActual.TotalOrigTokens, rep.DryRunPotential.OrigTokens)
	}

	// Verify R2-P2-01: Coverage on /api/ledger & /api/savings discloses bypass as unmetered!
	if rep.Coverage.MeteredRequests != 1 || rep.Coverage.UnmeteredRequests != 1 || rep.Coverage.TotalProxyRequests != 2 {
		t.Fatalf("R2-P2-01 expected metered=1 unmetered=1 total=2, got %+v", rep.Coverage)
	}
	if math.Abs(rep.Coverage.MeteringCoveragePct-50.0) > 0.1 {
		t.Fatalf("R2-P2-01 expected metering_coverage_pct=50.0, got %.2f", rep.Coverage.MeteringCoveragePct)
	}

	// Verify R2-P2-03: Compressed live request with cl100k_base + provider prompt_tokens is NOT labeled exact!
	recent := costLedger.QueryRecent(10)
	foundCompressed := false
	for _, e := range recent {
		if e.Mode == "live" && e.SavedTokens > 0 {
			foundCompressed = true
			if e.ExactMetering {
				t.Fatalf("R2-P2-03 compressed request with tokenizer counterfactual must NOT set ExactMetering=true: %+v", e)
			}
			if e.MeteringQuality.Original != "tokenizer" || e.MeteringQuality.Sent != "provider" || e.MeteringQuality.Savings != "estimated" {
				t.Fatalf("R2-P2-03 unexpected MeteringQuality: %+v", e.MeteringQuality)
			}
		}
	}
	if !foundCompressed {
		t.Fatalf("expected compressed live entry in recent ledger entries: %+v", recent)
	}
}

// TestAuditR2_P208_AtomicPolicySwitchSyncLocalOnlyCacheBypass verifies:
// - Persist failure in POST /api/logs update_policy leaves runtime policy unchanged.
// - POST /api/config action="switch" syncs target profile's StrategyPreset to runtime.
// - strategy_preset="local_only" bypasses previously cached LLM rewrites.
// - /healthz, /api/logs, /api/config expose configured_preset, effective_policy, override_sources, policy_revision.
func TestAuditR2_P208_AtomicPolicySwitchSyncLocalOnlyCacheBypass(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var forwardedSystem string
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		forwardedSystem, _ = body["system"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":50,"output_tokens":2}}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "bal",
		Profiles: map[string]Profile{
			"bal": {
				Name:              "bal",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "balanced",
			},
			"loc": {
				Name:              "loc",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("balanced")

	mux := newServerMux()

	// 1. POST /api/config action="switch" to "loc" (local_only) MUST sync runtime AsyncWarmup=false!
	swRec := httptest.NewRecorder()
	mux.ServeHTTP(swRec, httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"action":"switch","profile_name":"loc"}`)))
	if swRec.Code != http.StatusOK {
		t.Fatalf("switch profile failed: %d %s", swRec.Code, swRec.Body.String())
	}
	if snapshotProxyPolicy().AsyncWarmup {
		t.Fatalf("switching to local_only profile did not sync runtime AsyncWarmup=false")
	}

	// 2. Seed an LLM compile cache entry for a prompt that localCompressDeterministic won't rewrite,
	//    then send a proxy request under local_only -> MUST bypass the LLM cache!
	const cachedPrompt = "You are a kernel verification specialist analyzing memory ordering semantics across lock-free ring buffers and atomic compare-and-swap loops in Go runtime code."
	profLoc := loadConfig().Profiles["loc"]
	dialect, _ := composeDialect(defaultDialectName, nil, cachedPrompt)
	cacheKey := makeCacheKey(dialect, profLoc, cachedPrompt)
	const fakeLLMCompiled = "Kernel specialist: check memory ordering across lock-free ring buffers & CAS loops."
	cacheMutex.Lock()
	setDiskCacheEntryLocked(cacheKey, CacheEntry{
		Compiled:  fakeLLMCompiled,
		Model:     profLoc.Model,
		Mode:      dialect.Name,
		CreatedAt: time.Now().Format(time.RFC3339),
	})
	cacheMutex.Unlock()
	valKey := makeValidationCacheKey(CompileReq{Text: cachedPrompt, Mode: dialect.Name}, profLoc.ValidationMode, profLoc, profLoc, fakeLLMCompiled)
	validationCache.Put(valKey, newValidation("passed", "llm_compare"), 10*time.Minute)

	reqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     cachedPrompt,
		"messages":   []map[string]any{{"role": "user", "content": "check"}},
	})
	pReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	pReq.Header.Set("Content-Type", "application/json")
	pReq.Header.Set("x-api-key", "anth-key")
	pRec := httptest.NewRecorder()
	mux.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("local_only request failed: %d", pRec.Code)
	}
	if forwardedSystem == fakeLLMCompiled {
		t.Fatalf("R2-P2-08 VIOLATION: local_only reused cached LLM rewrite %q", fakeLLMCompiled)
	}

	// 3. Verify policy transparency fields on /healthz!
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp map[string]any
	_ = json.Unmarshal(hRec.Body.Bytes(), &hResp)
	if hResp["configured_preset"] != "local_only" || hResp["effective_policy"] == nil || hResp["override_sources"] == nil || hResp["policy_revision"] == nil {
		t.Fatalf("missing policy transparency fields in /healthz: %+v", hResp)
	}

	// 4. Atomic validate->persist->publish: make config path a non-empty directory so writeConfigFile fails,
	//    then attempt POST /api/logs update_policy with strategy_preset="balanced" -> MUST fail 500 AND leave AsyncWarmup=false!
	cfgFile := configPath()
	_ = os.Remove(cfgFile)
	if err := os.MkdirAll(filepath.Join(cfgFile, "blocker"), 0700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(cfgFile)

	failRec := httptest.NewRecorder()
	mux.ServeHTTP(failRec, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","strategy_preset":"balanced"}`)))
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when config persistence fails, got %d %s", failRec.Code, failRec.Body.String())
	}
	if snapshotProxyPolicy().AsyncWarmup {
		t.Fatalf("R2-P2-08 VIOLATION: runtime AsyncWarmup was mutated despite persistence failure!")
	}
}

// TestAuditR2_P210_PersistenceHealthExposedOnHealthz verifies that disk persistence failures
// are recorded and surfaced in /healthz persistence_health, and recover when persistence succeeds.
func TestAuditR2_P210_PersistenceHealthExposedOnHealthz(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	// Make ledgerFilePath() a non-empty directory so saveCostLedgerErr() fails deterministically.
	lPath := ledgerFilePath()
	_ = os.Remove(lPath)
	if err := os.MkdirAll(filepath.Join(lPath, "dir-blocker"), 0700); err != nil {
		t.Fatal(err)
	}

	_ = costLedger.AppendRequest(telemetry.RequestCompleted{
		RequestID:      "ph-1",
		Timestamp:      time.Now(),
		Protocol:       "anthropic",
		Mode:           "live",
		UpstreamOK:     true,
		UpstreamStatus: 200,
		OriginalTokens: 500,
		SavedTokens:    100,
	})
	if err := saveCostLedgerErr(); err == nil {
		t.Fatalf("expected saveCostLedgerErr to fail when path is a non-empty directory")
	}

	mux := newServerMux()
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp struct {
		PersistenceHealth telemetry.PersistenceHealth `json:"persistence_health"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode /healthz persistence_health: %v", err)
	}
	if hResp.PersistenceHealth.Status == "ok" || hResp.PersistenceHealth.FailedWrites == 0 || hResp.PersistenceHealth.LastError == "" {
		t.Fatalf("expected degraded/error persistence_health after write failure, got %+v", hResp.PersistenceHealth)
	}

	// Remove blocker directory and verify recovery to status="ok".
	_ = os.RemoveAll(lPath)
	if err := saveCostLedgerErr(); err != nil {
		t.Fatalf("expected recovery saveCostLedgerErr to succeed, got %v", err)
	}
	hRec2 := httptest.NewRecorder()
	mux.ServeHTTP(hRec2, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hResp2 struct {
		PersistenceHealth telemetry.PersistenceHealth `json:"persistence_health"`
	}
	_ = json.Unmarshal(hRec2.Body.Bytes(), &hResp2)
	if hResp2.PersistenceHealth.Status != "ok" || hResp2.PersistenceHealth.LastError != "" {
		t.Fatalf("expected persistence_health recovery to ok, got %+v", hResp2.PersistenceHealth)
	}
}

// TestAuditR2_ACC10_CacheReusedValidationAndLegacyV1Disclosure verifies:
// - Cache hit records StageValidate as executed=false, status="reused_validation", method="reused_validation".
// - Legacy savings-v1 persisted file sets Coverage.ContainsLegacyV1Data=true on /api/savings.
func TestAuditR2_ACC10_CacheReusedValidationAndLegacyV1Disclosure(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":30,"output_tokens":2}}`))
	}))
	defer upstreamSrv.Close()

	var compilerHits atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerHits.Add(1)
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply := "Compiler opt specialist: analyze SSA regalloc, escape analysis, inlining thresholds in Go binaries."
		if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
			reply = `{"pass":true,"missing":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "c-hit",
			"model": "deepseek-chat",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	rates := ModelRateMap{
		"anthropic:claude-sonnet-4-5": {InputUSDPer1M: 12.0, OutputUSDPer1M: 36.0},
	}
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				BaseURL:           compilerSrv.URL + "/chat/completions",
				APIKey:            "k-comp",
				Model:             "deepseek-chat",
				UpstreamAnthropic: upstreamSrv.URL,
				StrategyPreset:    "balanced",
				ModelRates:        &rates,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	defer func() { proxyValidationCacheTTL = oldValTTL }()

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(false),
		LocalFastPath: boolPtr(false),
	})

	// 1st request populates compile + validation cache via real compiler & validator.
	const prompt = "You are a compiler optimization specialist analyzing SSA register allocation, escape analysis, and inlining thresholds across production Go binaries."
	mux := newServerMux()
	body, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     prompt,
		"messages":   []map[string]any{{"role": "user", "content": "go"}},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "anth-key")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first compile request failed: %d %s", rec1.Code, rec1.Body.String())
	}
	callsAfterFirst := compilerHits.Load()

	// 2nd identical request MUST hit cache (ZERO additional compiler/validator LLM calls)
	// and record StageValidate as executed=false, status="reused_validation"!
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cache-hit request failed: %d %s", rec.Code, rec.Body.String())
	}
	if compilerHits.Load() != callsAfterFirst {
		t.Fatalf("expected cache hit with zero extra compiler/validator calls, got %d -> %d", callsAfterFirst, compilerHits.Load())
	}

	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs?protocol=anthropic", nil))
	var logsOut struct {
		Logs []ProxyLog `json:"logs"`
	}
	_ = json.Unmarshal(logsRec.Body.Bytes(), &logsOut)
	if len(logsOut.Logs) == 0 {
		t.Fatalf("expected cache-hit proxy log")
	}
	foundReused := false
	for _, st := range logsOut.Logs[0].Stages {
		if st.Name == "validate" {
			if st.Executed || st.Status != "reused_validation" || st.Method != "reused_validation" {
				t.Fatalf("expected cache-hit validate stage executed=false status=reused_validation method=reused_validation, got %+v", st)
			}
			foundReused = true
		}
	}
	if !foundReused {
		t.Fatalf("missing validate stage in cache-hit log: %+v", logsOut.Logs[0].Stages)
	}
	// Verify ModelRates per-model pricing snapshot applied!
	if logsOut.Logs[0].Metering == nil || logsOut.Logs[0].Metering.PricingBasis != telemetry.PricingBasisModelSnapshot {
		t.Fatalf("expected model_snapshot pricing basis from ModelRates, got %+v", logsOut.Logs[0].Metering)
	}

	// Verify legacy savings-v1 disclosure when costLedger is empty and legacy savings file exists.
	resetAllTelemetryState()
	nowMin := floorDiv(time.Now().Unix(), 60)
	v1Doc := map[string]any{
		"schema_version": savingsSchemaVersionV1,
		"buckets": map[string]any{
			strings.TrimSpace(string(rune(0)) + "1"): nil,
		},
	}
	v1Doc["buckets"] = map[string]any{
		jsonInt64Key(nowMin): map[string]any{
			"proxy_orig":   1000,
			"proxy_saved":  300,
			"proxy_events": 1,
		},
	}
	rawV1, _ := json.Marshal(v1Doc)
	if err := os.WriteFile(savingsFilePath(), rawV1, 0600); err != nil {
		t.Fatal(err)
	}
	loadSavingsHistory()

	savRec := httptest.NewRecorder()
	mux.ServeHTTP(savRec, httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil))
	var savOut struct {
		Coverage *telemetry.LedgerCoverage `json:"coverage"`
	}
	if err := json.Unmarshal(savRec.Body.Bytes(), &savOut); err != nil {
		t.Fatalf("decode /api/savings: %v", err)
	}
	if savOut.Coverage == nil || !savOut.Coverage.ContainsLegacyV1Data {
		t.Fatalf("expected contains_legacy_v1_data=true on legacy v1 savings, got %+v", savOut.Coverage)
	}
}

func jsonInt64Key(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
