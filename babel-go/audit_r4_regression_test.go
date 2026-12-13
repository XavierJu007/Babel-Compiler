package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/pipeline"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// TestAuditR4_P202_LoadCostLedgerSeedsEventBusDedup verifies that loading a persisted ledger
// seeds telemetryBus with bounded AcceptedCallIDs so rolled-up CallIDs are rejected after restart.
func TestAuditR4_P202_LoadCostLedgerSeedsEventBusDedup(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	now := time.Now().Truncate(time.Minute)
	pricing := telemetry.PricingSnapshot{CompilerInputUSDPer1M: 1.0, Configured: true}

	// Build a ledger with small raw modelCall cap so call-0 rolls up into minute bucket.
	seed := telemetry.NewMemoryLedgerStore(50)
	seed.SetMaxModelCalls(3)
	for i := 0; i < 8; i++ {
		if err := seed.AppendModelCall(telemetry.ModelCallCompleted{
			CallID:        fmt.Sprintf("r4-restart-call-%d", i),
			RequestID:     fmt.Sprintf("req-%d", i),
			ClientName:    "Claude Code",
			UpstreamModel: "claude-sonnet-4-5",
			Purpose:       telemetry.PurposeProxySyncCompile,
			InputTokens:   1_000_000,
			Pricing:       pricing,
			PricingBasis:  telemetry.PricingBasisModelSnapshot,
			Timestamp:     now.Add(-time.Duration(10-i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.Save(ledgerFilePath()); err != nil {
		t.Fatalf("save seed ledger: %v", err)
	}

	// Reset in-process telemetry singletons (simulating fresh process boot), then load persisted ledger.
	resetAllTelemetryState()
	costLedger.SetMaxModelCalls(3)
	if err := loadCostLedgerErr(); err != nil {
		t.Fatalf("loadCostLedgerErr failed: %v", err)
	}

	// Replay the rolled-up CallID through telemetryBus -> MUST be rejected at EventBus boundary!
	telemetryBus.EmitModelCallCompleted(telemetry.ModelCallCompleted{
		CallID:        "r4-restart-call-0",
		RequestID:     "req-0",
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4-5",
		Purpose:       telemetry.PurposeProxySyncCompile,
		InputTokens:   1_000_000,
		Pricing:       pricing,
		PricingBasis:  telemetry.PricingBasisModelSnapshot,
		Timestamp:     now.Add(-10 * time.Minute),
	})

	if st := sessionLedger.TotalsStructSnapshot(); st.CompilerCalls != 0 || st.CompilerCostUSD != 0 {
		t.Fatalf("R4-P2-02 violation: replayed rolled-up CallID passed EventBus into sessionLedger: %+v", st)
	}
	rep, err := costLedger.QueryReport("1h", now)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.NetSavings.CompilerCostUSD-8.0) > 1e-6 {
		t.Fatalf("R4-P2-02 violation: rolled-up CallID double-counted in costLedger: %.6f want 8.0", rep.NetSavings.CompilerCostUSD)
	}
}

// TestAuditR4_P205_StandaloneDryRunAsyncWarmupCannotLeakIntoExperimentB verifies that a standalone
// Dry-Run request (outside any active managed experiment) receives an immutable non-empty ID
// and its late async warmup spend cannot leak into a subsequently started Experiment B.
func TestAuditR4_P205_StandaloneDryRunAsyncWarmupCannotLeakIntoExperimentB(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":80,"output_tokens":4}}`))
	}))
	defer upstreamSrv.Close()

	warmupStarted := make(chan struct{}, 1)
	releaseWarmup := make(chan struct{})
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
		if strings.Contains(allTxt, "语义对照审阅器") {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":30,"completion_tokens":10}}`))
			return
		}
		select {
		case warmupStarted <- struct{}{}:
		default:
		}
		<-releaseWarmup
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Concise standalone prompt."}}],"usage":{"prompt_tokens":100000,"completion_tokens":20000}}`))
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
	strPtr := func(s string) *string { return &s }
	_ = updateProxyPolicy(proxyPolicyPatch{
		ProxyMode:     strPtr("active"),
		AsyncWarmup:   boolPtr(true),
		LocalFastPath: boolPtr(true),
	})
	mux := newServerMux()

	// Ensure no managed Dry-Run experiment is active.
	if id := dryRunLab.ActiveExperimentID(); id != "" {
		t.Fatalf("expected no active Dry-Run experiment initially, got %q", id)
	}

	// Fire a STANDALONE Dry-Run request via X-Babel-Dry-Run: 1 header.
	sysPrompt := strings.Repeat("Please follow these standalone architecture guidelines thoroughly. ", 8)
	reqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     sysPrompt,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	req.Header.Set("X-Babel-Dry-Run", "1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("standalone dry-run request failed: %d %s", rec.Code, rec.Body.String())
	}
	standaloneReqID := rec.Header().Get("X-Babel-Request-Id")

	// Wait for standalone async warmup to enter compilerSrv, then START managed Experiment B!
	select {
	case <-warmupStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for standalone dry-run async warmup to start")
	}

	startB := httptest.NewRecorder()
	mux.ServeHTTP(startB, httptest.NewRequest(http.MethodPost, "/api/dry-run/lab", strings.NewReader(`{"action":"start"}`)))
	if startB.Code != http.StatusOK {
		t.Fatalf("start Experiment B failed: %d", startB.Code)
	}

	// Release standalone warmup and wait for completion.
	close(releaseWarmup)
	drainShadowWarmup(5 * time.Second)

	// Experiment B MUST remain completely isolated ($0.00 cost, 0 observed requests).
	labB := dryRunLab.Snapshot(time.Now())
	if labB.EstimatedCompilerCostUSD != 0 || labB.ObservedRequests != 0 {
		t.Fatalf("R4-P2-05 violation: standalone dry-run async call leaked into Experiment B: %+v", labB)
	}

	// Standalone ledger entry & warmup model call must carry immutable non-empty standalone-* ID!
	lookup := costLedger.QueryByRequestID(standaloneReqID)
	if !lookup.Found || lookup.Entry == nil || !strings.HasPrefix(lookup.Entry.DryRunExperimentID, "standalone-") {
		t.Fatalf("expected standalone DryRunExperimentID on ledger entry, got %+v", lookup.Entry)
	}
	if len(lookup.ModelCalls) == 0 || lookup.ModelCalls[0].DryRunExperimentID != lookup.Entry.DryRunExperimentID {
		t.Fatalf("expected warmup model call to preserve standalone experiment ID %q, got %+v", lookup.Entry.DryRunExperimentID, lookup.ModelCalls)
	}
}

// TestAuditR4_P206_MonotonicSnapshotSeqAndInstanceIDAcrossHealthzAndLogs verifies
// /healthz and /api/logs emit a shared monotonic snapshot_seq and process-stable instance_id
// while preserving HTTP 304 Weak ETag caching on GET /api/logs.
func TestAuditR4_P206_MonotonicSnapshotSeqAndInstanceIDAcrossHealthzAndLogs(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	mux := newServerMux()

	fetch := func(path string, inm string) (int, string, uint64, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotModified {
			return rec.Code, "", 0, rec.Header().Get("ETag")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var doc struct {
			InstanceID  string `json:"instance_id"`
			SnapshotSeq uint64 `json:"snapshot_seq"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return rec.Code, doc.InstanceID, doc.SnapshotSeq, rec.Header().Get("ETag")
	}

	_, id1, seq1, _ := fetch("/healthz", "")
	_, id2, seq2, etagLogs := fetch("/api/logs", "")
	_, id3, seq3, _ := fetch("/healthz", "")
	_, id4, seq4, _ := fetch("/api/logs", "")

	if id1 == "" || id1 != id2 || id2 != id3 || id3 != id4 {
		t.Fatalf("expected process-stable non-empty instance_id across endpoints: %q %q %q %q", id1, id2, id3, id4)
	}
	if !(seq1 > 0 && seq1 < seq2 && seq2 < seq3 && seq3 < seq4) {
		t.Fatalf("expected strictly monotonic snapshot_seq across /healthz & /api/logs: %d, %d, %d, %d", seq1, seq2, seq3, seq4)
	}

	// Weak ETag 304 MUST still work on GET /api/logs despite monotonic snapshot_seq!
	code304, _, _, _ := fetch("/api/logs", etagLogs)
	if code304 != http.StatusNotModified {
		t.Fatalf("expected matching If-None-Match on /api/logs to return 304, got %d", code304)
	}
}

// TestAuditR4_P207_ToolResultMemoReusedValidationAndNegativeCacheReusedRejection verifies:
// 1. Tool-result memo hit records reused_validation (executed=false) instead of fresh local_guards execution.
// 2. Negative validation cache hit (both compiler.go and chunk_validate.go) records reused_rejection (executed=false).
func TestAuditR4_P207_ToolResultMemoReusedValidationAndNegativeCacheReusedRejection(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":50,"output_tokens":3}}`))
	}))
	defer upstreamSrv.Close()

	// Compiler returns a short candidate; auditor rejects it so negativeCache is populated.
	var auditCalls atomic.Int32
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
		if strings.Contains(allTxt, "语义对照审阅器") {
			auditCalls.Add(1)
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":false,\"missing\":[\"critical constraint omitted\"]}"}}],"usage":{"prompt_tokens":30,"completion_tokens":10}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Too short summary missing details."}}],"usage":{"prompt_tokens":60,"completion_tokens":10}}`))
	}))
	defer compilerSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:              "main",
				BaseURL:           compilerSrv.URL + "/v1/chat/completions",
				APIKey:            "comp-key",
				Model:             "deepseek-chat",
				UpstreamAnthropic: upstreamSrv.URL,
				TokenEncoding:     "cl100k_base",
				ValidationMode:    "compare",
				StrategyPreset:    "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	boolPtr := func(b bool) *bool { return &b }
	intPtr := func(v int) *int { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		CompressToolResults:  boolPtr(true),
		ToolResultKeepRecent: intPtr(0),
	})
	mux := newServerMux()

	// --- Part 1: Tool-result memo hit -> reused_validation (executed=false) ---
	var noisyLines strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&noisyLines, "\x1b[32mINFO\x1b[0m  worker-01  processing batch item %d   status=ok   elapsed=12ms\n", i)
	}
	toolReqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"messages": []map[string]any{
			{
				"role": "assistant",
				"content": []map[string]any{
					{"type": "tool_use", "id": "tu_1", "name": "run_tests", "input": map[string]any{}},
				},
			},
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "tool_result", "tool_use_id": "tu_1", "content": noisyLines.String()},
				},
			},
			{"role": "assistant", "content": "done"},
			{"role": "user", "content": "next?"},
		},
	})

	sendToolReq := func() telemetry.StageTiming {
		t.Helper()
		capture := &proxyProbeCapture{}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(toolReqBody))
		req = req.WithContext(withProxyProbeCapture(req.Context(), capture))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "anth-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("tool request failed: %d %s", rec.Code, rec.Body.String())
		}
		capture.mu.Lock()
		defer capture.mu.Unlock()
		for _, st := range capture.event.Stages {
			if st.Name == pipeline.StageValidate {
				return st
			}
		}
		t.Fatalf("missing validate stage in %+v", capture.event.Stages)
		return telemetry.StageTiming{}
	}

	stCold := sendToolReq()
	if !stCold.Executed || stCold.Status != pipeline.StageStatusPassed || stCold.Method != "local_guards" {
		t.Fatalf("expected cold tool-result compaction to execute fresh local_guards, got %+v", stCold)
	}

	stWarm := sendToolReq()
	if stWarm.Executed || stWarm.Status != pipeline.StageStatusReusedValidation || stWarm.FinalDisposition != "reused_validation" {
		t.Fatalf("R4-P2-07 violation: tool-result memo hit must report reused_validation with executed=false, got %+v", stWarm)
	}

	// --- Part 2: Negative validation cache hit -> reused_rejection (executed=false) ---
	// Switch to sync LLM compile (async_warmup=false, local_fast_path=false, auto_repair_literals=false)
	// and enable validation/negative caches.
	prevValTTL, prevNegTTL := proxyValidationCacheTTL, proxyNegativeCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	proxyNegativeCacheTTL = 5 * time.Minute
	defer func() {
		proxyValidationCacheTTL = prevValTTL
		proxyNegativeCacheTTL = prevNegTTL
	}()

	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:        boolPtr(false),
		LocalFastPath:      boolPtr(false),
		AutoRepairLiterals: boolPtr(false),
	})
	// Clear strategy preset to custom so compiler runs.
	cfg := loadConfig()
	prof := cfg.Profiles["main"]
	prof.StrategyPreset = "custom"
	cfg.Profiles["main"] = prof
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	negSys := strings.Repeat("Always enforce strict transactional isolation and never omit required constraints. ", 6)
	negBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     negSys,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})

	sendNegReq := func() telemetry.StageTiming {
		t.Helper()
		capture := &proxyProbeCapture{}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(negBody))
		req = req.WithContext(withProxyProbeCapture(req.Context(), capture))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "anth-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("neg request failed: %d %s", rec.Code, rec.Body.String())
		}
		capture.mu.Lock()
		defer capture.mu.Unlock()
		for _, st := range capture.event.Stages {
			if st.Name == pipeline.StageValidate {
				return st
			}
		}
		t.Fatalf("missing validate stage in %+v", capture.event.Stages)
		return telemetry.StageTiming{}
	}

	// Request 1: fresh validation fails and populates negativeCache.
	negSt1 := sendNegReq()
	if !negSt1.Executed || negSt1.Status != pipeline.StageStatusFailed || auditCalls.Load() != 1 {
		t.Fatalf("expected first rejected validation to execute freshly: stage=%+v auditCalls=%d", negSt1, auditCalls.Load())
	}

	// Request 2: hits negativeCache -> reused_rejection with executed=false and zero extra auditor calls!
	negSt2 := sendNegReq()
	if negSt2.Executed || negSt2.Status != pipeline.StageStatusReusedRejection || negSt2.Method != "reused_rejection" || negSt2.FinalDisposition != "reused_rejection" {
		t.Fatalf("R4-P2-07 violation: negative cache hit must report reused_rejection with executed=false, got %+v", negSt2)
	}
	if auditCalls.Load() != 1 {
		t.Fatalf("expected negative cache hit to skip fresh auditor call, auditCalls=%d", auditCalls.Load())
	}
	if len(negSt2.Attempts) == 0 || negSt2.Attempts[0].Status != "reused_rejection" {
		t.Fatalf("expected reused_rejection attempt trail, got %+v", negSt2.Attempts)
	}

	// --- Part 3: Direct chunk_validate negative-cache helper check ---
	chunkTr := &requestUsageTracker{}
	chunkCtx := withRequestUsageTracker(context.Background(), chunkTr)
	recordRequestValidationRejectionReused(chunkCtx, "compare_llm", []string{"cached chunk rejection"})
	chunkSnap := chunkTr.snapshotObservations()
	if chunkSnap.validationExecuted || !chunkSnap.validationRejectionReused || chunkSnap.validationRejectionMethod != "compare_llm" {
		t.Fatalf("unexpected chunk negative-cache snapshot: %+v", chunkSnap)
	}
}

// TestAuditR4_P211_AtomicWarmupOutstandingAndOriginatingRequestIDAttribution verifies:
// 1. /healthz exposes atomic proxy_speed.warmup_outstanding >= 1 while warmup is queued/running and 0 once drained.
// 2. Originating RequestID, ClientName, and UpstreamModel propagate into shadowWarmupJob -> ModelCallCompleted
//    so GET /api/ledger?request_id=<id> includes background async warmup spend.
func TestAuditR4_P211_AtomicWarmupOutstandingAndOriginatingRequestIDAttribution(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":70,"output_tokens":3}}`))
	}))
	defer upstreamSrv.Close()

	warmupEntered := make(chan struct{}, 1)
	releaseWarmup := make(chan struct{})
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
		if strings.Contains(allTxt, "语义对照审阅器") {
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":50000,"completion_tokens":10000}}`))
			return
		}
		select {
		case warmupEntered <- struct{}{}:
		default:
		}
		<-releaseWarmup
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Compact warmup result."}}],"usage":{"prompt_tokens":100000,"completion_tokens":20000}}`))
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

	sysPrompt := strings.Repeat("Please follow these detailed platform reliability rules carefully. ", 8)
	reqBody, _ := json.Marshal(map[string]any{
		"model":      "claude-sonnet-4-5",
		"max_tokens": 32,
		"system":     sysPrompt,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	req.Header.Set("User-Agent", "claude-cli/1.0")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy request failed: %d %s", rec.Code, rec.Body.String())
	}
	reqID := rec.Header().Get("X-Babel-Request-Id")
	if reqID == "" {
		t.Fatalf("missing X-Babel-Request-Id header")
	}

	// Wait until warmup is active, then verify /healthz reports warmup_outstanding >= 1.
	select {
	case <-warmupEntered:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for async warmup")
	}

	readWarmupOutstanding := func() int64 {
		t.Helper()
		hRec := httptest.NewRecorder()
		mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if hRec.Code != http.StatusOK {
			t.Fatalf("/healthz failed: %d", hRec.Code)
		}
		var doc struct {
			ProxySpeed struct {
				WarmupOutstanding *int64 `json:"warmup_outstanding"`
			} `json:"proxy_speed"`
		}
		if err := json.Unmarshal(hRec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.ProxySpeed.WarmupOutstanding == nil {
			t.Fatalf("missing proxy_speed.warmup_outstanding on /healthz")
		}
		return *doc.ProxySpeed.WarmupOutstanding
	}

	if out := readWarmupOutstanding(); out < 1 {
		t.Fatalf("expected warmup_outstanding >= 1 while warmup running, got %d", out)
	}

	close(releaseWarmup)
	drainShadowWarmup(5 * time.Second)

	if out := readWarmupOutstanding(); out != 0 {
		t.Fatalf("expected warmup_outstanding == 0 after drain, got %d", out)
	}

	// Query GET /api/ledger?request_id=<id> and confirm background warmup spend is attributed to reqID!
	lRec := httptest.NewRecorder()
	mux.ServeHTTP(lRec, httptest.NewRequest(http.MethodGet, "/api/ledger?request_id="+reqID, nil))
	if lRec.Code != http.StatusOK {
		t.Fatalf("GET /api/ledger?request_id=%s failed: %d %s", reqID, lRec.Code, lRec.Body.String())
	}
	var lookup telemetry.RequestLedgerLookup
	if err := json.Unmarshal(lRec.Body.Bytes(), &lookup); err != nil {
		t.Fatalf("decode RequestLedgerLookup: %v", err)
	}
	if !lookup.Found || len(lookup.ModelCalls) == 0 {
		t.Fatalf("expected originating request_id=%s to include async warmup model_calls, got %+v", reqID, lookup)
	}
	sawWarmup := false
	for _, mc := range lookup.ModelCalls {
		if mc.Purpose == telemetry.PurposeProxyAsyncWarmup {
			sawWarmup = true
			if mc.UpstreamModel != "claude-sonnet-4-5" || mc.ClientName == "" {
				t.Fatalf("expected warmup call to carry ClientName & UpstreamModel, got %+v", mc)
			}
		}
	}
	if !sawWarmup {
		t.Fatalf("expected PurposeProxyAsyncWarmup in lookup.ModelCalls, got %+v", lookup.ModelCalls)
	}
	if lookup.OperatingCost.CostBreakdown.AsyncWarmupUSD <= 0 || !lookup.OperatingCost.CompilerCostKnown {
		t.Fatalf("expected positive AsyncWarmupUSD & CompilerCostKnown=true, got %+v", lookup.OperatingCost)
	}
}

// TestAuditR4_P214_ToolSchemaDenominatorInvariantAcrossWantToolsLogJSON verifies that mixed
// modified + unchanged tool schemas report the EXACT SAME tool denominator regardless of whether
// another prompt block produced a log (wantToolsLogJSON=false vs wantToolsLogJSON=true).
func TestAuditR4_P214_ToolSchemaDenominatorInvariantAcrossWantToolsLogJSON(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	// Upstream returns NO usage so X-Babel-Request-Original-Tokens reflects the local denominator directly.
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstreamSrv.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: "local_only",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime("local_only")
	mux := newServerMux()

	makeMixedTools := func() []any {
		return []any{
			// Unchanged clean tool (must STILL be represented identically whether wantToolsLogJSON is true or false!)
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "unchanged_lookup",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"account_id": map[string]any{"type": "string"},
							"region":     map[string]any{"type": "string"},
							"limit":      map[string]any{"type": "integer"},
						},
						"required": []string{"account_id"},
					},
				},
			},
			// Modified dirty tool (prunable redundant schema metadata)
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "dirty_search",
					"parameters": map[string]any{
						"type":        "object",
						"readOnly":    false,
						"writeOnly":   false,
						"nullable":    false,
						"$defs":       map[string]any{},
						"definitions": map[string]any{},
						"properties": map[string]any{
							"query": map[string]any{"type": "string"},
						},
					},
				},
			},
		}
	}

	shortUser := "hi"
	shortUserTok := countProxyTokens(shortUser, "o200k_base")

	// Extra prompt block that compresses locally (creating a log entry so len(logIDs) > 0 -> wantToolsLogJSON=false!).
	extraSystem := strings.Repeat("Follow these structured service operational rules carefully. ", 5) +
		"\n```json\n{\n  \"service\":   \"billing\",\n  \"retries\":   3,\n  \"timeout\":   30,\n  \"region\":    \"us-west-2\"\n}\n```"
	extraSystemTok := countProxyTokens(extraSystem, "o200k_base")

	// Request A: NO extra logged block -> wantToolsLogJSON=true.
	bodyA, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": []map[string]any{{"role": "user", "content": shortUser}},
		"tools":    makeMixedTools(),
	})
	reqA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyA))
	reqA.Header.Set("Content-Type", "application/json")
	reqA.Header.Set("Authorization", "Bearer sk-test")
	recA := httptest.NewRecorder()
	mux.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusOK {
		t.Fatalf("reqA failed: %d %s", recA.Code, recA.Body.String())
	}
	origA, _ := strconv.Atoi(recA.Header().Get("X-Babel-Request-Original-Tokens"))

	// Request B: WITH extra logged prompt block -> wantToolsLogJSON=false.
	bodyB, _ := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{"role": "system", "content": extraSystem},
			{"role": "user", "content": shortUser},
		},
		"tools": makeMixedTools(),
	})
	reqB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bodyB))
	reqB.Header.Set("Content-Type", "application/json")
	reqB.Header.Set("Authorization", "Bearer sk-test")
	recB := httptest.NewRecorder()
	mux.ServeHTTP(recB, reqB)
	if recB.Code != http.StatusOK {
		t.Fatalf("reqB failed: %d %s", recB.Code, recB.Body.String())
	}
	origB, _ := strconv.Atoi(recB.Header().Get("X-Babel-Request-Original-Tokens"))

	toolsDenomA := origA - shortUserTok
	toolsDenomB := origB - shortUserTok - extraSystemTok
	if toolsDenomA <= 0 || toolsDenomA != toolsDenomB {
		t.Fatalf("R4-P2-14 violation: tool-schema denominator changed with wantToolsLogJSON! withoutExtraLog=%d withExtraLog=%d (origA=%d origB=%d extraSys=%d)",
			toolsDenomA, toolsDenomB, origA, origB, extraSystemTok)
	}
}

// TestAuditR4_P101_UpdatePolicyExpectedRevisionCASGuard verifies POST /api/logs (action=update_policy)
// enforces optional expected_policy_revision CAS guard returning HTTP 409 Conflict on mismatch
// without mutating runtime policy.
func TestAuditR4_P101_UpdatePolicyExpectedRevisionCASGuard(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	mux := newServerMux()

	readHealth := func() (uint64, bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/healthz status=%d", rec.Code)
		}
		var doc struct {
			PolicyRevision uint64 `json:"policy_revision"`
			ProxySpeed     struct {
				AsyncWarmup bool `json:"async_warmup"`
			} `json:"proxy_speed"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.PolicyRevision, doc.ProxySpeed.AsyncWarmup
	}

	rev0, _ := readHealth()

	// 1. Matching expected_policy_revision -> 200 OK and policy_revision increments.
	rec1 := httptest.NewRecorder()
	body1 := fmt.Sprintf(`{"action":"update_policy","async_warmup":false,"expected_policy_revision":%d}`, rev0)
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(body1)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("CAS matching update_policy failed: %d %s", rec1.Code, rec1.Body.String())
	}
	rev1, async1 := readHealth()
	if rev1 <= rev0 || async1 {
		t.Fatalf("expected revision increment and async_warmup=false: rev0=%d rev1=%d async1=%v", rev0, rev1, async1)
	}

	// 2. Stale expected_policy_revision (rev0) -> 409 Conflict and ZERO mutation!
	recConflict := httptest.NewRecorder()
	bodyStale := fmt.Sprintf(`{"action":"update_policy","async_warmup":true,"expected_policy_revision":%d}`, rev0)
	mux.ServeHTTP(recConflict, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(bodyStale)))
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("R4-P1-01 CAS violation: stale expected_policy_revision returned %d (want 409): %s", recConflict.Code, recConflict.Body.String())
	}
	var conflictDoc struct {
		Error                  string `json:"error"`
		ExpectedPolicyRevision uint64 `json:"expected_policy_revision"`
		PolicyRevision         uint64 `json:"policy_revision"`
	}
	if err := json.Unmarshal(recConflict.Body.Bytes(), &conflictDoc); err != nil {
		t.Fatalf("decode 409 body: %v", err)
	}
	if conflictDoc.Error != "policy_revision_conflict" || conflictDoc.ExpectedPolicyRevision != rev0 || conflictDoc.PolicyRevision != rev1 {
		t.Fatalf("unexpected 409 conflict payload: %+v", conflictDoc)
	}
	revAfterConflict, asyncAfterConflict := readHealth()
	if revAfterConflict != rev1 || asyncAfterConflict {
		t.Fatalf("stale CAS request mutated runtime policy! rev=%d async=%v", revAfterConflict, asyncAfterConflict)
	}

	// 3. Omitting expected_policy_revision remains backwards-compatible -> 200 OK.
	recCompat := httptest.NewRecorder()
	mux.ServeHTTP(recCompat, httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","async_warmup":true}`)))
	if recCompat.Code != http.StatusOK {
		t.Fatalf("unconditional update_policy regressed: %d %s", recCompat.Code, recCompat.Body.String())
	}
	rev2, async2 := readHealth()
	if rev2 <= rev1 || !async2 {
		t.Fatalf("expected unconditional update to succeed: rev2=%d async2=%v", rev2, async2)
	}
}
