package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func setupPerfProxyServer(t *testing.T, prof Profile, upstreamHandler http.HandlerFunc) (*http.ServeMux, *httptest.Server) {
	t.Helper()
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	resetPerfMetrics()
	warmupEconomics.Reset()
	t.Cleanup(func() {
		drainShadowWarmup(3 * time.Second)
		resetAllTelemetryState()
		resetPerfMetrics()
		warmupEconomics.Reset()
	})

	upstreamSrv := httptest.NewServer(upstreamHandler)
	t.Cleanup(upstreamSrv.Close)

	prof.UpstreamOpenAI = upstreamSrv.URL + "/v1"
	prof.UpstreamAnthropic = upstreamSrv.URL
	prof.UpstreamGemini = upstreamSrv.URL
	if prof.Name == "" {
		prof.Name = "main"
	}
	if prof.TokenEncoding == "" {
		prof.TokenEncoding = "o200k_base"
	}
	if err := writeConfigFile(Config{
		ActiveProfile: prof.Name,
		Profiles:      map[string]Profile{prof.Name: prof},
	}); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}
	if prof.StrategyPreset != "" {
		if err := applyStrategyPresetToRuntime(prof.StrategyPreset); err != nil {
			t.Fatalf("applyStrategyPresetToRuntime: %v", err)
		}
	}
	return newServerMux(), upstreamSrv
}

func TestPERF01_RequestTokenCacheDedupAndBypassZeroWork(t *testing.T) {
	resetPerfMetrics()
	ctx := withRequestTokenCache(context.Background())
	sample := strings.Repeat("Deterministic prompt cache benchmark block verifying identical request-scoped token deduplication. ", 8)

	c1, err := measureTokensContext(ctx, sample, "o200k_base")
	if err != nil || c1.Tokens <= 0 {
		t.Fatalf("measureTokensContext #1 failed: %+v err=%v", c1, err)
	}
	for i := 0; i < 4; i++ {
		n := countProxyTokensContext(ctx, sample, "o200k_base")
		if n != c1.Tokens {
			t.Fatalf("countProxyTokensContext mismatch: got %d want %d", n, c1.Tokens)
		}
	}
	if got := perfMetrics.tokenMeasurementsTotal.Load(); got != 5 {
		t.Fatalf("tokenMeasurementsTotal=%d want 5", got)
	}
	if got := perfMetrics.tokenMeasurementsReusedTotal.Load(); got != 4 {
		t.Fatalf("tokenMeasurementsReusedTotal=%d want 4", got)
	}

	// Verify X-Babel-Bypass skips JSON parsing and performs zero token measurements.
	var receivedRaw string
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		receivedRaw = buf.String()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5}}`))
	})

	malformedRaw := `{not-valid-json-must-not-be-parsed`
	beforeTokCalls := perfMetrics.tokenMeasurementsTotal.Load()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(malformedRaw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer upstream-key")
	req.Header.Set("X-Babel-Bypass", "1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bypass status=%d want 200: %s", rec.Code, rec.Body.String())
	}
	if receivedRaw != malformedRaw {
		t.Fatalf("bypass altered raw body: got %q want %q", receivedRaw, malformedRaw)
	}
	if perfMetrics.tokenMeasurementsTotal.Load() != beforeTokCalls {
		t.Fatalf("bypass executed token measurements unexpectedly: before=%d after=%d", beforeTokCalls, perfMetrics.tokenMeasurementsTotal.Load())
	}
}

func TestPERF02_JSONPatchFastPathParityAndAdoption(t *testing.T) {
	var upstreamBodies []string
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly, TokenEncoding: "o200k_base"}, func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		upstreamBodies = append(upstreamBodies, buf.String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`))
	})

	verboseSys := strings.Repeat("Please note that you MUST preserve <rule> & tokens accurately.    \n\n\n", 6)
	rawReq := fmt.Sprintf(`{"model":"gpt-4o","temperature":0.25,"extra_num":1.50,"messages":[{"role":"system","content":%s},{"role":"user","content":"ping"}]}`, mustJSONQuote(t, verboseSys))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(rawReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer up-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if perfMetrics.jsonPatchFastPathHits.Load() < 1 {
		t.Fatalf("expected jsonPatchFastPathHits >= 1, got %d (fallbacks=%d)", perfMetrics.jsonPatchFastPathHits.Load(), perfMetrics.jsonPatchFallbacks.Load())
	}
	if len(upstreamBodies) != 1 || !strings.Contains(upstreamBodies[0], `"extra_num":1.50`) {
		t.Fatalf("expected raw formatting of untouched extra_num:1.50 preserved, got %v", upstreamBodies)
	}

	// Duplicate keys at traversed root must safely trigger fallback and still succeed.
	fallbacksBefore := perfMetrics.jsonPatchFallbacks.Load()
	dupReq := fmt.Sprintf(`{"model":"gpt-4o","model":"gpt-4o","messages":[{"role":"system","content":%s},{"role":"user","content":"ping"}]}`, mustJSONQuote(t, verboseSys))
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(dupReq))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer up-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("dup fallback status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if perfMetrics.jsonPatchFallbacks.Load() <= fallbacksBefore {
		t.Fatalf("expected duplicate-key request to trigger JSON patch fallback")
	}
}

func mustJSONQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPERF03_HealthzPerfTelemetry(t *testing.T) {
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {})
	perfMetrics.proxyAddedLatency.Record(7)
	perfMetrics.ttftLatency.Record(12)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz=%d", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	perf, ok := doc["perf"].(map[string]any)
	if !ok {
		t.Fatalf("missing perf object in /healthz: %+v", doc)
	}
	for _, key := range []string{
		"proxy_added_latency_ms",
		"cache_hit_latency_ms",
		"ttft_latency_ms",
		"sse_forward_delay_us",
		"validator_latency_ms",
		"token_measurements",
		"json_patch",
		"queues",
		"sse",
		"warmup",
	} {
		if _, exists := perf[key]; !exists {
			t.Fatalf("missing /healthz perf.%s", key)
		}
	}
}

func TestPERF04_LocalCompressNoOpAndFeatureParity(t *testing.T) {
	clean := "Follow exact tool invocation rules and keep all error identifiers untouched.\n\nRespond clearly without extra preamble."
	if compression.ScanTextFeatures(clean).CanTriggerDeterministicLocal() {
		t.Fatalf("expected clean multi-paragraph prose to NOT trigger deterministic local transform")
	}
	out, oTok, cTok, changed := compression.LocalCompressDeterministic(clean, nil, nil)
	if changed || out != clean || oTok != cTok {
		t.Fatalf("expected clean prose no-op: changed=%v oTok=%d cTok=%d", changed, oTok, cTok)
	}

	noisy := "Please be advised that you must preserve all rules.\n\n\nFollow constraints   strictly.  "
	if !compression.ScanTextFeatures(noisy).CanTriggerDeterministicLocal() {
		t.Fatalf("expected noisy prompt to flag deterministic features")
	}
	outNoisy, _, _, changedNoisy := compression.LocalCompressDeterministic(noisy, nil, nil)
	if !changedNoisy || outNoisy == noisy {
		t.Fatalf("expected noisy prompt to compress locally, got changed=%v out=%q", changedNoisy, outNoisy)
	}
}

func TestPERF05_InstantPresetZeroForegroundSyncLLM(t *testing.T) {
	var compilerHits atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerHits.Add(1)
		time.Sleep(250 * time.Millisecond)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "concise constraint prompt")
	}))
	defer compilerSrv.Close()

	var upstreamReceived []string
	mux, _ := setupPerfProxyServer(t, Profile{
		Name:           "instant-prof",
		StrategyPreset: StrategyPresetInstant,
		BaseURL:        compilerSrv.URL + "/chat/completions",
		APIKey:         "comp-key",
		Model:          "comp-model",
		TokenEncoding:  "o200k_base",
	}, func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		if msgs, ok := p["messages"].([]any); ok && len(msgs) > 0 {
			upstreamReceived = append(upstreamReceived, msgs[0].(map[string]any)["content"].(string))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":30}}`))
	})

	proxyValidationCacheTTL = 10 * time.Minute

	// Clean prose >= 150 chars with high token count, no local fast-path changes so cold path would normally hit LLM if sync.
	coldPrompt := strings.TrimSpace(strings.Repeat("Maintain strict service reliability and deterministic validation rules across all request handlers cleanly. ", 3))
	coldBody, _ := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]string{
			{"role": "system", "content": coldPrompt},
			{"role": "user", "content": "run"},
		},
	})

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(coldBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer up-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("instant cold request status=%d body=%s", rec.Code, rec.Body.String())
	}
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("instant preset blocked foreground for %v (>=150ms) despite 250ms compiler!", elapsed)
	}
	if len(upstreamReceived) != 1 || upstreamReceived[0] != coldPrompt {
		t.Fatalf("expected first cold instant call to pass original quickly without blocking, got %v", upstreamReceived)
	}

	// Wait for background warmup, then send second request -> adopts warmed cache without calling compiler again!
	drainShadowWarmup(3 * time.Second)
	hitsAfterWarmup := compilerHits.Load()
	if hitsAfterWarmup < 1 {
		t.Fatalf("expected instant preset to warm up in background, compilerHits=%d", hitsAfterWarmup)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(coldBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer up-key")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected second instant request to adopt cache, status=%d babel=%q", rec2.Code, rec2.Header().Get("X-Babel-Status"))
	}
	if len(upstreamReceived) != 2 || upstreamReceived[1] != "concise constraint prompt" {
		t.Fatalf("expected upstream to receive warmed compressed prompt, got %v", upstreamReceived)
	}
	if compilerHits.Load() != hitsAfterWarmup {
		t.Fatalf("expected zero compiler calls during instant cache hit, before=%d after=%d", hitsAfterWarmup, compilerHits.Load())
	}
}

func TestPERF06_ForegroundSemaphoreIsolationUnderWarmupLoad(t *testing.T) {
	resetPerfMetrics()
	sem := newCompileSemaphore(4)
	if got := sem.Status()["reserved_foreground"]; got != 1 {
		t.Fatalf("expected reserved_foreground=1 for limit=4, got %d", got)
	}

	bgCtx := withBackgroundWarmupPriority(context.Background())
	var bgReleases []func()
	for i := 0; i < 3; i++ {
		rel, acq, can := sem.Acquire(bgCtx, 0)
		if !acq || can {
			t.Fatalf("background slot %d should succeed, got acq=%v can=%v", i, acq, can)
		}
		bgReleases = append(bgReleases, rel)
	}
	defer func() {
		for _, r := range bgReleases {
			r()
		}
	}()

	// 4th background acquire must be rejected so foreground retains reserved slot!
	if _, acq, _ := sem.Acquire(bgCtx, 0); acq {
		t.Fatalf("expected 4th background slot acquire to yield reserved_foreground")
	}

	// Foreground MUST acquire reserved 4th slot immediately!
	fgRel, fgAcq, fgCan := sem.Acquire(context.Background(), 0)
	if !fgAcq || fgCan {
		t.Fatalf("expected foreground to acquire reserved slot immediately, got acq=%v can=%v", fgAcq, fgCan)
	}
	fgRel()

	// While foreground waiter is pending on full semaphore, background yields!
	all4, _, _ := sem.Acquire(context.Background(), 0)
	waitStarted := make(chan struct{})
	fgDone := make(chan bool, 1)
	go func() {
		close(waitStarted)
		r, ok, _ := sem.Acquire(context.Background(), 500*time.Millisecond)
		if ok && r != nil {
			r()
		}
		fgDone <- ok
	}()
	<-waitStarted
	time.Sleep(15 * time.Millisecond)
	all4()
	if !<-fgDone {
		t.Fatalf("foreground waiter did not complete")
	}
	if perfMetrics.foregroundWaitingTotal.Load() < 1 {
		t.Fatalf("expected foregroundWaitingTotal >= 1")
	}
}

func TestPERF07_LedgerCachingAndRevisionETag304(t *testing.T) {
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {})
	now := time.Now()
	_ = costLedger.AppendRequest(telemetry.RequestCompleted{
		RequestID:      "perf07-req-1",
		Timestamp:      now,
		Protocol:       "openai",
		Outcome:        "adopted",
		Mode:           "live",
		Strategy:       "cached",
		UpstreamOK:     true,
		OriginalTokens: 1000,
		SentTokens:     400,
		SavedTokens:    600,
	})

	// Warm caches via first GET
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial /api/ledger=%d", rec1.Code)
	}
	etag := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("expected weak ETag, got %q", etag)
	}
	totalsRecompBefore := costLedger.TotalsRecomputeCount()
	reportRecompBefore := costLedger.ReportRecomputeCount()

	// Repeated 304 polls must NOT recompute ledger totals or reports.
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("poll %d status=%d want 304", i, rec.Code)
		}
	}
	// Even uncached 200 GET without If-None-Match must hit internal cachedTotals/cachedReports.
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("200 poll %d status=%d", i, rec.Code)
		}
	}
	if costLedger.TotalsRecomputeCount() != totalsRecompBefore || costLedger.ReportRecomputeCount() != reportRecompBefore {
		t.Fatalf("expected 0 ledger recomputations on cached polls, totals +%d report +%d",
			costLedger.TotalsRecomputeCount()-totalsRecompBefore, costLedger.ReportRecomputeCount()-reportRecompBefore)
	}
}

func TestPERF08_WarmupEconomicsAdmissionAndUsefulRate(t *testing.T) {
	resetProxySpeedVars(t)
	resetPerfMetrics()
	warmupEconomics.Reset()
	resetWarmupAdmissionCache()
	minHits := 2
	_ = updateProxyPolicy(proxyPolicyPatch{WarmupUserMinHits: &minHits})

	pol := snapshotProxyPolicy()
	prof := Profile{Name: "main", Model: "deepseek-chat", BaseURL: "https://api.deepseek.com", APIKey: "k"}

	admittedShort, _ := shouldWarmupBlockWithEconomics("system", "k-short", 15, prof, pol)
	if admittedShort {
		t.Fatalf("expected short low-ROI block (15 tok) to be rejected by warmup admission")
	}
	admittedOnceUser, _ := shouldWarmupBlockWithEconomics("user", "k-once-user", 400, prof, pol)
	if admittedOnceUser {
		t.Fatalf("expected 1st-seen user block to wait for repeat threshold")
	}
	admittedSys, _ := shouldWarmupBlockWithEconomics("system", "k-sys", 400, prof, pol)
	if !admittedSys {
		t.Fatalf("expected profitable system block (400 tok) to be admitted")
	}

	warmupEconomics.RecordAttempt()
	warmupEconomics.RecordResult("k-sys", true, 550)
	warmupEconomics.RecordAdoption("k-sys", 220)
	warmupEconomics.RecordAttempt()
	warmupEconomics.RecordResult("k-unused", true, 400)

	snap := warmupEconomics.Snapshot()
	if snap["succeeded"].(uint64) != 2 || snap["adopted"].(uint64) != 1 || snap["admission_denied"].(uint64) < 1 {
		t.Fatalf("unexpected warmup snapshot: %+v", snap)
	}
	if useful := snap["useful_rate"].(float64); useful != 0.5 {
		t.Fatalf("expected useful_rate=0.5, got %v", useful)
	}
	if waste := snap["waste_rate"].(float64); waste != 0.5 {
		t.Fatalf("expected waste_rate=0.5, got %v", waste)
	}
}

func TestPERF09_RemainingBudgetShortCircuit(t *testing.T) {
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetPerfMetrics()

	var genCalls, valCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			valCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		writeModelContent(w, "shorter")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", BaseURL: srv.URL, APIKey: "k", Model: "m", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Remaining deadline < minValidationRemainingBudget (150ms) must short-circuit validator!
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	resp, err := doCompileContext(ctx, CompileReq{
		Profile:    "main",
		Text:       "This is an original prompt with enough words so that shorthand text qualifies cleanly for compression verification checks.",
		StrictGate: true,
		proxyPath:  true,
	})
	if err == nil || resp.Validation.Status != "failed" {
		t.Fatalf("expected remaining budget guard to fail validation cleanly, got resp=%+v err=%v", resp, err)
	}
	if valCalls.Load() != 0 {
		t.Fatalf("expected 0 validator network calls when remaining budget < 150ms, got %d", valCalls.Load())
	}
}

func TestPERF10_SSESingleDecodeZeroDeltaUnmarshalAndTTFT(t *testing.T) {
	resetPerfMetrics()

	// 1) Unit test all 4 samplers across 1,000 text delta events + 1 terminal event
	testCases := []struct {
		name      string
		sampler   *sseUsageSampler
		delta     string
		terminal  string
		wantTok   int
		maxDecode uint64
	}{
		{
			name:      "openai_chat",
			sampler:   newOpenAISSEUsageSampler(),
			delta:     "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok\"}}]}\n\n",
			terminal:  "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":123}}\n\ndata: [DONE]\n\n",
			wantTok:   123,
			maxDecode: 1,
		},
		{
			name:      "openai_responses",
			sampler:   newOpenAIResponsesSSEUsageSampler(),
			delta:     "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"tok\"}\n\n",
			terminal:  "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":234}}}\n\n",
			wantTok:   234,
			maxDecode: 1,
		},
		{
			name:      "anthropic",
			sampler:   newAnthropicSSEUsageSampler(),
			delta:     "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text_delta\":\"tok\"}}\n\n",
			terminal:  "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":345}}}\n\nevent: message_stop\ndata: {}\n\n",
			wantTok:   345,
			maxDecode: 1,
		},
		{
			name:      "gemini",
			sampler:   newGeminiSSEUsageSampler(),
			delta:     "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"tok\"}]}}]}\n\n",
			terminal:  "data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":456}}\n\n",
			wantTok:   456,
			maxDecode: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var payload bytes.Buffer
			for i := 0; i < 1000; i++ {
				payload.WriteString(tc.delta)
			}
			payload.WriteString(tc.terminal)
			tc.sampler.Write(payload.Bytes())
			if !tc.sampler.IsComplete() || tc.sampler.HasError() {
				t.Fatalf("sampler incomplete=%v hasErr=%v", tc.sampler.IsComplete(), tc.sampler.HasError())
			}
			if got := tc.sampler.Tokens(); got != tc.wantTok {
				t.Fatalf("tokens=%d want %d", got, tc.wantTok)
			}
			if got := tc.sampler.DecodeCount(); got > tc.maxDecode {
				t.Fatalf("decodeCount=%d > max %d (delta events were decoded!)", got, tc.maxDecode)
			}
		})
	}

	// 2) Full proxy SSE streaming verifies TTFT and forward delay metrics
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 50; i++ {
			_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":55}}\n\ndata: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer up-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sse proxy=%d body=%s", rec.Code, rec.Body.String())
	}
	ttftSamples, _, _, _ := perfMetrics.ttftLatency.Percentiles()
	if ttftSamples < 1 {
		t.Fatalf("expected ttftLatency samples >= 1, got %d", ttftSamples)
	}
	fwdSamples, _, _, _ := perfMetrics.sseForwardDelayUS.Percentiles()
	if fwdSamples < 1 {
		t.Fatalf("expected sseForwardDelayUS samples >= 1, got %d", fwdSamples)
	}
}

func TestPERF11_HTTPTransportKeepAliveReuse(t *testing.T) {
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10}}`))
	})

	var mu sync.Mutex
	var reusedCount int
	var totalConns int
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			totalConns++
			if info.Reused {
				reusedCount++
			}
			mu.Unlock()
		},
	}

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	for i := 0; i < 5; i++ {
		ctx := httptrace.WithClientTrace(context.Background(), trace)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if totalConns != 5 || reusedCount < 3 {
		t.Fatalf("expected HTTP keep-alive connection reuse across sequential requests, totalConns=%d reused=%d", totalConns, reusedCount)
	}
}

func TestPERF12_StreamingLedgerPersistenceAndBufferPoolBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")
	store := telemetry.NewMemoryLedgerStore(0)
	now := time.Now()
	for i := 0; i < 500; i++ {
		_ = store.AppendRequest(telemetry.RequestCompleted{
			RequestID:      fmt.Sprintf("p12-%d", i),
			Timestamp:      now,
			Protocol:       "openai",
			Outcome:        "adopted",
			Mode:           "live",
			Strategy:       "cached",
			UpstreamOK:     true,
			OriginalTokens: 500,
			SentTokens:     300,
			SavedTokens:    200,
		})
	}
	wrote, err := store.SaveWithStatus(path)
	if err != nil || !wrote {
		t.Fatalf("SaveWithStatus failed: wrote=%v err=%v", wrote, err)
	}
	reloaded := telemetry.NewMemoryLedgerStore(0)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	origTot := store.TotalsStructSnapshot()
	newTot := reloaded.TotalsStructSnapshot()
	if origTot.AdoptedSavedTokens != newTot.AdoptedSavedTokens || origTot.ProxyRequests != newTot.ProxyRequests {
		t.Fatalf("reloaded ledger mismatch: orig=%+v new=%+v", origTot, newTot)
	}

	// Oversized buffer must be rejected cleanly by putProxyStreamBuf.
	oversized := make([]byte, 64*1024)
	putProxyStreamBuf(&oversized)
	for i := 0; i < 4; i++ {
		p := proxyStreamBufPool.Get().(*[]byte)
		if cap(*p) != proxyStreamBufSize {
			t.Fatalf("proxyStreamBufPool leaked oversized buffer cap=%d want=%d", cap(*p), proxyStreamBufSize)
		}
		putProxyStreamBuf(p)
	}
}
