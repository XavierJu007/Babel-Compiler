package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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


func TestPERFA01_LedgerIncrementalTotalsUnderLiveAppends(t *testing.T) {
	store := telemetry.NewMemoryLedgerStore(50)
	base := time.Now().Add(-10 * time.Minute)
	pricing := telemetry.PricingSnapshot{
		CompilerInputUSDPer1M:  0.50,
		CompilerOutputUSDPer1M: 1.00,
		ConsumerInputUSDPer1M:  5.00,
		Configured:             true,
	}

	var wantReqs int64
	var wantAdoptedSaved int64
	var wantCompCost float64
	var wantValCost float64

	for i := 0; i < 80; i++ {
		ts := base.Add(time.Duration(i) * time.Second)
		reqID := fmt.Sprintf("perfa01-%d", i)
		outcome := "adopted"
		saved := 120 + i
		if i%4 == 0 {
			outcome = "passthrough"
			saved = 0
		} else {
			wantAdoptedSaved += int64(saved)
		}
		wantReqs++
		if err := store.AppendRequest(telemetry.RequestCompleted{
			RequestID:       reqID,
			Timestamp:       ts,
			Protocol:        "openai",
			Outcome:         outcome,
			Mode:            "live",
			Strategy:        "cached",
			UpstreamOK:      true,
			OriginalTokens:  400,
			SentTokens:      int64(400 - saved),
			SavedTokens:     int64(saved),
			PricingSnapshot: pricing,
			PricingBasis:    telemetry.PricingBasisModelSnapshot,
		}); err != nil {
			t.Fatalf("AppendRequest %d: %v", i, err)
		}
		cCost := 0.0002 + float64(i)*1e-6
		vCost := 0.0001
		wantCompCost += cCost
		wantValCost += vCost
		if err := store.AppendModelCall(telemetry.ModelCallCompleted{
			CallID:       fmt.Sprintf("call-c-%d", i),
			RequestID:    reqID,
			Timestamp:    ts,
			Purpose:      telemetry.PurposeProxySyncCompile,
			Model:        "deepseek-chat",
			CostUSD:      cCost,
			Pricing:      pricing,
			PricingBasis: telemetry.PricingBasisModelSnapshot,
		}); err != nil {
			t.Fatalf("AppendModelCall compiler %d: %v", i, err)
		}
		if err := store.AppendModelCall(telemetry.ModelCallCompleted{
			CallID:       fmt.Sprintf("call-v-%d", i),
			RequestID:    reqID,
			Timestamp:    ts,
			Purpose:      telemetry.PurposeValidator,
			Model:        "deepseek-chat",
			CostUSD:      vCost,
			Pricing:      pricing,
			PricingBasis: telemetry.PricingBasisModelSnapshot,
		}); err != nil {
			t.Fatalf("AppendModelCall validator %d: %v", i, err)
		}

		if i%17 == 0 {
			mid := store.TotalsStructSnapshot()
			if mid.ProxyRequests != wantReqs || mid.AdoptedSavedTokens != wantAdoptedSaved {
				t.Fatalf("mid %d mismatch: got=%+v want reqs=%d saved=%d", i, mid, wantReqs, wantAdoptedSaved)
			}
		}
	}

	got := store.TotalsStructSnapshot()
	if got.ProxyRequests != wantReqs || got.AdoptedSavedTokens != wantAdoptedSaved {
		t.Fatalf("final totals mismatch: got=%+v want reqs=%d saved=%d", got, wantReqs, wantAdoptedSaved)
	}
	if absDiff := got.CompilerCostUSD - wantCompCost; absDiff < -1e-9 || absDiff > 1e-9 {
		t.Fatalf("CompilerCostUSD got=%.9f want=%.9f", got.CompilerCostUSD, wantCompCost)
	}
	if absDiff := got.ValidatorCostUSD - wantValCost; absDiff < -1e-9 || absDiff > 1e-9 {
		t.Fatalf("ValidatorCostUSD got=%.9f want=%.9f", got.ValidatorCostUSD, wantValCost)
	}
	if got.CompilerCalls != 80 || got.ValidatorCalls != 80 {
		t.Fatalf("unexpected call counts: comp=%d val=%d", got.CompilerCalls, got.ValidatorCalls)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "perfa01.json")
	if wrote, err := store.SaveWithStatus(path); err != nil || !wrote {
		t.Fatalf("SaveWithStatus wrote=%v err=%v", wrote, err)
	}
	if wroteAgain, err := store.SaveWithStatus(path); err != nil || wroteAgain {
		t.Fatalf("expected second clean SaveWithStatus skip write, wrote=%v err=%v", wroteAgain, err)
	}
	reloaded := telemetry.NewMemoryLedgerStore(50)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	rt := reloaded.TotalsStructSnapshot()
	if rt.ProxyRequests != got.ProxyRequests || rt.AdoptedSavedTokens != got.AdoptedSavedTokens {
		t.Fatalf("reloaded mismatch: got=%+v want=%+v", rt, got)
	}
	store.Reset()
	if zero := store.TotalsStructSnapshot(); zero.ProxyRequests != 0 || zero.CompilerCalls != 0 || zero.CompilerCostUSD != 0 {
		t.Fatalf("expected zeroed accumulator after Reset, got=%+v", zero)
	}
}

func buildTestMCPTools(n int) []any {
	tools := make([]any, 0, n)
	for i := 0; i < n; i++ {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        fmt.Sprintf("mcp_tool_%02d", i),
				"description": fmt.Sprintf("Execute MCP operation %02d on workspace resource.", i),
				"parameters": map[string]any{
					"$schema":     "https://json-schema.org/draft/2020-12/schema",
					"type":        "object",
					"description": "",
					"examples":    []any{},
					"properties": map[string]any{
						"path": map[string]any{
							"type":        "string",
							"title":       "path",
							"description": "",
						},
					},
				},
			},
		})
	}
	return tools
}

func TestPERFA02_ToolSchemaArtifactCacheReuseAndPatchSplice(t *testing.T) {
	var capturedBodies []string
	var mu sync.Mutex
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		mu.Lock()
		capturedBodies = append(capturedBodies, buf.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100}}`))
	})

	tools := buildTestMCPTools(80)
	reqPayload := map[string]any{
		"model":    "gpt-4o-mini",
		"tools":    tools,
		"messages": []any{map[string]any{"role": "user", "content": "list workspace files"}},
	}
	raw, _ := json.Marshal(reqPayload)

	send := func(dry bool, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		if dry {
			req.Header.Set("X-Babel-Dry-Run", "1")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("proxy status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec
	}

	// Turn 1: cache miss + raw-span tools splice
	rec1 := send(false, raw)
	if misses := perfMetrics.toolSchemaArtifactMisses.Load(); misses != 1 {
		t.Fatalf("turn 1 toolSchemaArtifactMisses=%d want 1", misses)
	}
	if hits := perfMetrics.jsonPatchFastPathHits.Load(); hits != 1 {
		t.Fatalf("turn 1 jsonPatchFastPathHits=%d want 1 (fallbacks=%d)", hits, perfMetrics.jsonPatchFallbacks.Load())
	}

	// Turn 2: exact same 80 tools -> artifact cache hit + raw-span splice with 0 fallbacks
	rec2 := send(false, raw)
	if hits := perfMetrics.toolSchemaArtifactHits.Load(); hits != 1 {
		t.Fatalf("turn 2 toolSchemaArtifactHits=%d want 1", hits)
	}
	if fb := perfMetrics.jsonPatchFallbacks.Load(); fb != 0 {
		t.Fatalf("turn 2 jsonPatchFallbacks=%d want 0", fb)
	}

	// Turn 3 (Dry-Run): reuses artifact cache, leaves upstream body untouched, 1:1 token symmetry
	rec3 := send(true, raw)
	if hits := perfMetrics.toolSchemaArtifactHits.Load(); hits != 2 {
		t.Fatalf("turn 3 dry-run toolSchemaArtifactHits=%d want 2", hits)
	}
	if rec3.Header().Get("X-Babel-Request-Original-Tokens") != rec2.Header().Get("X-Babel-Request-Original-Tokens") ||
		rec3.Header().Get("X-Babel-Dry-Run-Saved-Tokens") != rec2.Header().Get("X-Babel-Saved-Tokens") {
		t.Fatalf("live vs dry-run symmetry broken: live=(%s,%s) dry=(%s,%s)",
			rec2.Header().Get("X-Babel-Request-Original-Tokens"), rec2.Header().Get("X-Babel-Saved-Tokens"),
			rec3.Header().Get("X-Babel-Request-Original-Tokens"), rec3.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
	}
	_ = rec1

	// Turn 4 (Anthropic cache_control on messages protects tools) followed by Turn 5 (unprotected):
	// Turn 4 MUST NOT poison Turn 5!
	protectedRaw, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o-mini",
		"tools":    tools,
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "keep cached", "cache_control": map[string]any{"type": "ephemeral"}}}}},
	})
	_ = send(false, protectedRaw)
	_ = send(false, raw)

	mu.Lock()
	defer mu.Unlock()
	if len(capturedBodies) != 5 {
		t.Fatalf("expected 5 upstream captures, got %d", len(capturedBodies))
	}
	if !strings.Contains(capturedBodies[2], `"examples":[]`) {
		t.Fatalf("dry-run turn 3 mutated tools payload")
	}
	if !strings.Contains(capturedBodies[3], `"examples":[]`) {
		t.Fatalf("cache_control-protected turn 4 pruned tools")
	}
	if strings.Contains(capturedBodies[4], `"examples":[]`) || strings.Contains(capturedBodies[4], `"description":""`) {
		t.Fatalf("turn 5 after protected turn failed to prune unprotected tools (cache poisoning)")
	}
}

func TestPERFA03_StreamingMakeCacheKeyParityAndVerifiedArtifactHit(t *testing.T) {
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetPerfMetrics()

	dialect := Dialect{Name: defaultDialectName, PromptHash: "v1", Prompt: composedCompilerPrompt, Guidance: "keep <html> & \"quotes\" <tag>"}
	samples := []string{
		"plain ASCII text",
		"ctrl \b \f \n \r \t \x00 \x1f and symbols < > & \" \\ /",
		"unicode \u2028 line \u2029 sep and 中文 🚀",
		"invalid utf8 \xff\xfe\x80 boundary bytes",
		strings.Repeat("large repeated prompt segment with <html> & json \"k\":1\n", 128),
	}
	profiles := []Profile{
		{BaseURL: "https://api.example.com/chat/completions", Model: "m1", APIKey: "k1", DisableThinking: false, ReasoningEffort: ""},
		{BaseURL: "https://api.example.com/v1", Model: "m2", APIKey: "", DisableThinking: true, ReasoningEffort: "high"},
	}

	refMakeCacheKey := func(d Dialect, p Profile, text string) string {
		p = effectiveCompilerProfile(p)
		promptDigest := composedCompilerPromptSHA256
		if d.Prompt != composedCompilerPrompt {
			promptDigest = sha256Hex(d.Prompt)
		}
		guidanceDigest := emptyStringSHA256
		if d.Guidance != "" {
			guidanceDigest = sha256Hex(d.Guidance)
		}
		credentialDigest := emptyStringSHA256
		if resolvedKey := resolveAPIKeyBestEffort(p.APIKey); resolvedKey != "" {
			credentialDigest = sha256Hex(resolvedKey)
		}
		identity := struct {
			Version          string
			Endpoint         string
			Model            string
			Dialect          string
			PromptVersion    string
			PromptSHA256     string
			GuidanceSHA256   string
			CredentialSHA256 string
			Text             string
			DisableThinking  bool   `json:",omitempty"`
			ReasoningEffort  string `json:",omitempty"`
		}{
			Version: candidateCacheVersion, Endpoint: compilerRequestURL(p.BaseURL), Model: p.Model,
			Dialect: d.Name, PromptVersion: d.PromptHash, PromptSHA256: promptDigest,
			GuidanceSHA256: guidanceDigest, CredentialSHA256: credentialDigest, Text: text,
			DisableThinking: p.DisableThinking, ReasoningEffort: normalizeReasoningEffort(p.ReasoningEffort),
		}
		raw, _ := json.Marshal(identity)
		h := sha256.Sum256(raw)
		return hex.EncodeToString(h[:])
	}
	refMakeChunkCacheKey := func(d Dialect, p Profile, chunkText, chunkRole string, englishOnly bool, chunkHint string) string {
		p = effectiveCompilerProfile(p)
		promptDigest := composedCompilerPromptSHA256
		if d.Prompt != composedCompilerPrompt {
			promptDigest = sha256Hex(d.Prompt)
		}
		guidanceDigest := emptyStringSHA256
		if d.Guidance != "" {
			guidanceDigest = sha256Hex(d.Guidance)
		}
		credentialDigest := emptyStringSHA256
		if resolvedKey := resolveAPIKeyBestEffort(p.APIKey); resolvedKey != "" {
			credentialDigest = sha256Hex(resolvedKey)
		}
		hintDigest := emptyStringSHA256
		if chunkHint != "" {
			hintDigest = sha256Hex(chunkHint)
		}
		identity := struct {
			Version          string
			Endpoint         string
			Model            string
			Dialect          string
			PromptVersion    string
			PromptSHA256     string
			GuidanceSHA256   string
			CredentialSHA256 string
			ChunkRole        string
			EnglishOnly      bool
			ChunkHintSHA256  string
			Text             string
			DisableThinking  bool   `json:",omitempty"`
			ReasoningEffort  string `json:",omitempty"`
		}{
			Version: chunkCacheVersion, Endpoint: compilerRequestURL(p.BaseURL), Model: p.Model,
			Dialect: d.Name, PromptVersion: d.PromptHash, PromptSHA256: promptDigest,
			GuidanceSHA256: guidanceDigest, CredentialSHA256: credentialDigest,
			ChunkRole: chunkRole, EnglishOnly: englishOnly, ChunkHintSHA256: hintDigest, Text: chunkText,
			DisableThinking: p.DisableThinking, ReasoningEffort: normalizeReasoningEffort(p.ReasoningEffort),
		}
		raw, _ := json.Marshal(identity)
		h := sha256.Sum256(raw)
		return "chunk-v1:" + hex.EncodeToString(h[:])
	}

	for _, p := range profiles {
		for _, s := range samples {
			if got, want := makeCacheKey(dialect, p, s), refMakeCacheKey(dialect, p, s); got != want {
				t.Fatalf("makeCacheKey mismatch for %q: got=%s want=%s", s, got, want)
			}
			for _, eng := range []bool{false, true} {
				if got, want := makeChunkCacheKey(dialect, p, s, "system", eng, "hint"), refMakeChunkCacheKey(dialect, p, s, "system", eng, "hint"); got != want {
					t.Fatalf("makeChunkCacheKey mismatch: got=%s want=%s", got, want)
				}
			}
		}
	}

	// Verified Adoption Cache hit/reset/overwrite invalidation check
	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	t.Cleanup(func() { proxyValidationCacheTTL = oldValTTL })
	prof := Profile{
		Name:           "main",
		BaseURL:        "https://comp.example.com/v1/chat/completions",
		APIKey:         "ck",
		Model:          "deepseek-chat",
		ValidationMode: "compare",
		TokenEncoding:  "o200k_base",
	}
	cfg := Config{ActiveProfile: "main", Profiles: map[string]Profile{"main": prof}}
	orig := strings.Repeat("Please make sure to carefully follow every single architectural formatting guideline cleanly. ", 6)
	cand1 := "Follow all architectural formatting guidelines."
	cand2 := "Follow architecture formatting guidelines strictly."
	ck := makeCacheKey(dialect, prof, orig)

	cacheMutex.Lock()
	diskCache[ck] = CacheEntry{Compiled: cand1, Model: prof.Model, LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	valKey1 := makeValidationCacheKey(CompileReq{Text: orig}, prof.ValidationMode, prof, prof, cand1)
	validationCache.Put(valKey1, newValidation("passed", "compare", ""), 5*time.Minute)

	got1, _, tok1, _, hit1 := proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), "openai", "system", orig, prof, dialect, nil, nil, ck, &cfg, false, nil)
	if !hit1 || got1 != cand1 || perfMetrics.verifiedArtifactMisses.Load() != 1 || perfMetrics.verifiedArtifactHits.Load() != 0 {
		t.Fatalf("first adoption unexpected: hit=%v misses=%d hits=%d", hit1, perfMetrics.verifiedArtifactMisses.Load(), perfMetrics.verifiedArtifactHits.Load())
	}
	got2, _, tok2, _, hit2 := proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), "openai", "system", orig, prof, dialect, nil, nil, ck, &cfg, false, nil)
	if !hit2 || got2 != cand1 || tok2 != tok1 || perfMetrics.verifiedArtifactHits.Load() != 1 {
		t.Fatalf("second adoption should hit verifiedArtifactCache: hit=%v tok=%d/%d hits=%d", hit2, tok2, tok1, perfMetrics.verifiedArtifactHits.Load())
	}

	// validationCache.Reset() must invalidate verifiedAdoptionCache too
	validationCache.Reset()
	if _, _, _, _, hit3 := proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), "openai", "system", orig, prof, dialect, nil, nil, ck, &cfg, false, nil); hit3 {
		t.Fatalf("expected verifiedAdoptionCache invalidated after validationCache.Reset()")
	}

	// Re-populate cand1 verified artifact, then overwrite diskCache[ck] with unvalidated cand2 -> must NOT reuse cand1!
	validationCache.Put(valKey1, newValidation("passed", "compare", ""), 5*time.Minute)
	_, _, _, _, _ = proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), "openai", "system", orig, prof, dialect, nil, nil, ck, &cfg, false, nil)
	cacheMutex.Lock()
	diskCache[ck] = CacheEntry{Compiled: cand2, Model: prof.Model, LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	if _, _, _, _, hit4 := proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), "openai", "system", orig, prof, dialect, nil, nil, ck, &cfg, false, nil); hit4 {
		t.Fatalf("expected overwrite of diskCache[ck] with unvalidated cand2 to miss verifiedAdoptionCache")
	}
}

func TestPERFA04_WarmupEconomicsUSDAndAdmission(t *testing.T) {
	resetPerfMetrics()
	warmupEconomics.Reset()
	resetWarmupAdmissionCache()
	t.Cleanup(func() {
		warmupEconomics.Reset()
		resetWarmupAdmissionCache()
	})

	warmupEconomics.RecordAttempt()
	warmupEconomics.RecordResultWithCost("warm-hit", true, 500, 0.002, 0.001)
	warmupEconomics.RecordAdoptionWithRate("warm-hit", 300, 10.0)
	warmupEconomics.RecordAttempt()
	warmupEconomics.RecordResultWithCost("warm-evicted", true, 400, 0.005, 0.002)

	for i := 0; i < warmupEconomicsTrackedKeysCapacity+10; i++ {
		warmupEconomics.RecordResultWithCost(fmt.Sprintf("fill-%d", i), true, 10, 0, 0)
	}

	snap := warmupEconomics.Snapshot()
	if comp, _ := snap["compile_cost_usd"].(float64); comp < 0.0069 {
		t.Fatalf("expected compile_cost_usd >= 0.007, got %v", comp)
	}
	if val, _ := snap["validate_cost_usd"].(float64); val < 0.0029 {
		t.Fatalf("expected validate_cost_usd >= 0.003, got %v", val)
	}
	if evicted, _ := snap["evicted_before_first_use"].(uint64); evicted < 1 {
		t.Fatalf("expected evicted_before_first_use >= 1, got %v", evicted)
	}
	if wasteUSD, _ := snap["evicted_waste_usd"].(float64); wasteUSD < 0.0069 {
		t.Fatalf("expected evicted_waste_usd >= 0.007, got %v", wasteUSD)
	}
	if savedUSD, _ := snap["actual_saved_usd"].(float64); savedUSD < 0.0029 {
		t.Fatalf("expected actual_saved_usd >= 0.003, got %v", savedUSD)
	}

	// Benefit-aware admission: deny negative-ROI compiler->consumer pairing, admit positive pairing
	pol := snapshotProxyPolicy()
	negProfile := Profile{
		Model:                  "expensive-compiler",
		CompilerInputUSDPer1M:  10.0,
		CompilerOutputUSDPer1M: 20.0,
		ConsumerInputUSDPer1M:  0.50,
	}
	if ok, _ := shouldWarmupBlockWithEconomicsForModel("system", "neg-key", 150, negProfile, pol, "openai", "gpt-4o-mini"); ok {
		t.Fatalf("expected negative-ROI warmup pairing to be denied")
	}
	posProfile := Profile{
		Model:                  "deepseek-chat",
		CompilerInputUSDPer1M:  0.50,
		CompilerOutputUSDPer1M: 1.00,
		ConsumerInputUSDPer1M:  5.00,
	}
	if ok, rs := shouldWarmupBlockWithEconomicsForModel("system", "pos-key", 150, posProfile, pol, "anthropic", "claude-sonnet-4-5"); !ok {
		t.Fatalf("expected positive-ROI warmup pairing to be admitted, got reason=%q", rs)
	}
}

func TestPERFA07_QueryByRequestIDO1IndexParity(t *testing.T) {
	store := telemetry.NewMemoryLedgerStore(100)
	now := time.Now()
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("idx-%d", i)
		_ = store.AppendRequest(telemetry.RequestCompleted{
			RequestID: id, Timestamp: now.Add(time.Duration(i) * time.Millisecond),
			Protocol: "openai", Outcome: "adopted", Mode: "live", Strategy: "cached",
			UpstreamOK: true, OriginalTokens: 300, SentTokens: 200, SavedTokens: 100,
		})
		_ = store.AppendModelCall(telemetry.ModelCallCompleted{
			CallID: fmt.Sprintf("mc-%d-a", i), RequestID: id, Timestamp: now,
			Purpose: telemetry.PurposeProxySyncCompile, CostUSD: 0.001,
		})
		_ = store.AppendModelCall(telemetry.ModelCallCompleted{
			CallID: fmt.Sprintf("mc-%d-b", i), RequestID: id, Timestamp: now,
			Purpose: telemetry.PurposeValidator, CostUSD: 0.0005,
		})
	}
	for _, target := range []string{"idx-0", "idx-29", "idx-59"} {
		res := store.QueryByRequestID(target)
		if res.Entry == nil || res.Entry.RequestID != target || len(res.ModelCalls) != 2 {
			t.Fatalf("QueryByRequestID(%s) mismatch: entry=%+v calls=%d", target, res.Entry, len(res.ModelCalls))
		}
	}
	store.Reset()
	if res := store.QueryByRequestID("idx-29"); res.Entry != nil || len(res.ModelCalls) != 0 {
		t.Fatalf("expected empty result after Reset, got %+v", res)
	}
}

func TestPERFA08_ContextArtifactCacheMultiTurnReuse(t *testing.T) {
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetPerfMetrics()
	resetToolResultMemoCache()
	t.Cleanup(resetToolResultMemoCache)

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(false),
		LocalFastPath: boolPtr(true),
	})
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)

	prof := Profile{
		Name:           "main",
		StrategyPreset: StrategyPresetLocalOnly,
		TokenEncoding:  "o200k_base",
	}
	cfg := Config{ActiveProfile: "main", Profiles: map[string]Profile{"main": prof}}
	dialect := Dialect{Name: defaultDialectName, PromptHash: "v1", Prompt: composedCompilerPrompt}
	text := strings.Repeat("Please follow these formatting guidelines.    \n\n\nAlways preserve ALPHA_KEYWORD cleanly.\n\n", 8)

	r1, _, d1 := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "system", text, prof, dialect, nil, nil, &cfg, false, true, 150)
	if !d1 || perfMetrics.contextArtifactMisses.Load() != 1 {
		t.Fatalf("turn 1 unexpected: done=%v misses=%d", d1, perfMetrics.contextArtifactMisses.Load())
	}
	r2, _, d2 := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "system", text, prof, dialect, nil, nil, &cfg, false, true, 150)
	if !d2 || perfMetrics.contextArtifactHits.Load() != 1 || r2.compiled != r1.compiled || r2.compTok != r1.compTok {
		t.Fatalf("turn 2 expected context artifact hit with exact parity: done=%v hits=%d tok=%d/%d",
			d2, perfMetrics.contextArtifactHits.Load(), r2.compTok, r1.compTok)
	}
	r3, _, d3 := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "system", text, prof, dialect, []string{"ALPHA_KEYWORD"}, nil, &cfg, false, true, 150)
	if !d3 || !strings.Contains(r3.compiled, "ALPHA_KEYWORD") {
		t.Fatalf("turn 3 with required keyword failed invariant: done=%v", d3)
	}
}

func TestPERFA10_DynamicBudgetPrecheckZeroWastedWait(t *testing.T) {
	isolateDomainIntegration(t)
	isolateCompilerState(t)
	isolateProxyState(t)
	resetPerfMetrics()
	resetToolResultMemoCache()

	var compilerCalls atomic.Int32
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compilerCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Short"}}]}`))
	}))
	defer compilerSrv.Close()

	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(false),
		LocalFastPath: boolPtr(false),
	})

	prof := Profile{
		Name:           "main",
		BaseURL:        compilerSrv.URL + "/chat/completions",
		APIKey:         "ck",
		Model:          "deepseek-chat",
		ValidationMode: "compare",
		TokenEncoding:  "o200k_base",
		StrategyPreset: StrategyPresetBalanced,
	}
	cfg := Config{ActiveProfile: "main", Profiles: map[string]Profile{"main": prof}}
	dialect := Dialect{Name: defaultDialectName, PromptHash: "v1", Prompt: composedCompilerPrompt}
	text := strings.Repeat("Please ensure that every step in the deployment verification workflow is carefully documented and validated. ", 6)

	// Seed observed p50 stage latencies (800ms compile + 400ms validate -> 960ms dynamic budget).
	for i := 0; i < 5; i++ {
		perfMetrics.compilerLatency.Record(800)
		perfMetrics.validatorLatency.Record(400)
	}

	_, state, done := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "system", text, prof, dialect, nil, nil, &cfg, false, false, 150)
	if done || state == nil {
		t.Fatalf("expected prose block to yield sync state when AsyncWarmup=false, done=%v", done)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	res := finishSyncTranslateMessageBlock(ctx, state)
	elapsed := time.Since(started)

	if compilerCalls.Load() != 0 {
		t.Fatalf("expected 0 wasted compiler HTTP calls under budget precheck, got %d", compilerCalls.Load())
	}
	if perfMetrics.dynamicBudgetShortCircuitsTotal.Load() < 1 {
		t.Fatalf("expected dynamicBudgetShortCircuitsTotal >= 1")
	}
	if res.reasonCode != telemetry.ReasonBudgetTimeout || res.strategy != "budget_precheck" {
		t.Fatalf("unexpected precheck result: code=%q strategy=%q", res.reasonCode, res.strategy)
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("expected instant budget precheck return, elapsed=%v", elapsed)
	}
}


func TestP101_WarmupAdoptionDeferredUntilUpstreamSuccess(t *testing.T) {
	var upstreamMode atomic.Value
	upstreamMode.Store("500")

	mux, _ := setupPerfProxyServer(t, Profile{
		BaseURL:                "https://comp.example.com/v1/chat/completions",
		APIKey:                 "ck",
		Model:                  "deepseek-chat",
		ValidationMode:         "compare",
		StrategyPreset:         StrategyPresetBalanced,
		CompilerInputUSDPer1M:  0.50,
		CompilerOutputUSDPer1M: 1.00,
		ConsumerInputUSDPer1M:  5.00,
	}, func(w http.ResponseWriter, r *http.Request) {
		mode := upstreamMode.Load().(string)
		switch mode {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
		case "sse_err":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\nevent: error\ndata: {\"error\":{\"message\":\"mid-stream fail\"}}\n\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":50}}`))
		}
	})
	_ = updateProxyPolicy(proxyPolicyPatch{AsyncWarmup: func(v bool) *bool { return &v }(false)})
	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	t.Cleanup(func() { proxyValidationCacheTTL = oldValTTL })

	cfg := loadConfig()
	prof := cfg.Profiles[cfg.ActiveProfile]
	sysPrompt := strings.Repeat("Please follow every deployment rule carefully and preserve identifiers without alteration. ", 6)
	cand := "Follow deployment rules and keep identifiers."
	blockDialect, err := composeDialect(defaultDialectName, snapshotProxyPolicy().DefaultDomains, sysPrompt)
	if err != nil {
		t.Fatal(err)
	}
	ck := makeCacheKey(blockDialect, prof, sysPrompt)
	cacheMutex.Lock()
	diskCache[ck] = CacheEntry{Compiled: cand, Model: prof.Model, LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	valKey := makeValidationCacheKey(CompileReq{Text: sysPrompt}, prof.ValidationMode, prof, prof, cand)
	validationCache.Put(valKey, newValidation("passed", "compare", ""), 5*time.Minute)

	warmupEconomics.RecordAttempt()
	warmupEconomics.RecordResultWithCost(ck, true, 300, 0.001, 0.0005)

	sendReq := func(dry, stream bool) {
		body, _ := json.Marshal(map[string]any{
			"model":    "claude-sonnet-4-5",
			"stream":   stream,
			"messages": []any{map[string]any{"role": "system", "content": sysPrompt}, map[string]any{"role": "user", "content": "hi"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		if dry {
			req.Header.Set("X-Babel-Dry-Run", "1")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
	}

	// 1. Dry-Run hit must NOT count as realized warmup adoption
	upstreamMode.Store("200")
	sendReq(true, false)
	snap := warmupEconomics.Snapshot()
	if snap["adopted"].(uint64) != 0 || snap["actual_saved_usd"].(float64) != 0 {
		t.Fatalf("dry-run recorded warmup adoption prematurely: %+v", snap)
	}

	// 2. Upstream HTTP 500 must NOT count as realized warmup adoption
	upstreamMode.Store("500")
	sendReq(false, false)
	snap = warmupEconomics.Snapshot()
	if snap["adopted"].(uint64) != 0 || snap["actual_saved_usd"].(float64) != 0 {
		t.Fatalf("HTTP 500 recorded warmup adoption: %+v", snap)
	}

	// 3. Mid-stream SSE error must NOT count as realized warmup adoption
	upstreamMode.Store("sse_err")
	sendReq(false, true)
	snap = warmupEconomics.Snapshot()
	if snap["adopted"].(uint64) != 0 || snap["actual_saved_usd"].(float64) != 0 {
		t.Fatalf("SSE error recorded warmup adoption: %+v", snap)
	}

	// 4. Live HTTP 200 success MUST record realized warmup adoption and saved USD
	upstreamMode.Store("200")
	sendReq(false, false)
	snap = warmupEconomics.Snapshot()
	if snap["adopted"].(uint64) != 1 || snap["actual_saved_usd"].(float64) <= 0 {
		t.Fatalf("live 200 should commit warmup adoption and saved USD: %+v", snap)
	}
}

func TestP102_InstantModeBackgroundRevalidationAfterValidationExpiry(t *testing.T) {
	var genCalls, valCalls atomic.Int32
	var upstreamCaptured atomic.Value
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			valCalls.Add(1)
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}]}`))
			return
		}
		genCalls.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Follow deployment rules strictly."}}]}`))
	}))
	defer compilerSrv.Close()

	mux, _ := setupPerfProxyServer(t, Profile{
		BaseURL:        compilerSrv.URL + "/chat/completions",
		APIKey:         "ck",
		Model:          "deepseek-chat",
		ValidationMode: "compare",
		StrategyPreset: StrategyPresetInstant,
	}, func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if b, err := json.Marshal(payload); err == nil {
			upstreamCaptured.Store(string(b))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":50}}`))
	})
	boolPtr := func(v bool) *bool { return &v }
	_ = updateProxyPolicy(proxyPolicyPatch{
		AsyncWarmup:   boolPtr(true),
		LocalFastPath: boolPtr(false),
	})
	oldValTTL := proxyValidationCacheTTL
	proxyValidationCacheTTL = 5 * time.Minute
	t.Cleanup(func() { proxyValidationCacheTTL = oldValTTL })

	sysPrompt := strings.Repeat("Please follow every deployment rule carefully and preserve all operational constraints. ", 6)
	reqBody, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "system", "content": sysPrompt}, map[string]any{"role": "user", "content": "hi"}},
	})
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec
	}

	// 1. Cold Instant request: foreground passthrough, background warmup runs (1 gen + 1 val)
	_ = send()
	drainShadowWarmup(3 * time.Second)
	if genCalls.Load() != 1 || valCalls.Load() != 1 {
		t.Fatalf("after cold warmup expected gen=1 val=1, got gen=%d val=%d", genCalls.Load(), valCalls.Load())
	}

	// 2. Warm Instant request: adopts immediately (no extra gen/val calls)
	recWarm := send()
	if recWarm.Header().Get("X-Babel-Status") != "adopted" || genCalls.Load() != 1 || valCalls.Load() != 1 {
		t.Fatalf("warm instant adoption failed: status=%q gen=%d val=%d", recWarm.Header().Get("X-Babel-Status"), genCalls.Load(), valCalls.Load())
	}

	// 3. Simulate validation cache expiry/reset while diskCache candidate still exists
	validationCache.Reset()
	_ = send()
	drainShadowWarmup(3 * time.Second)
	if genCalls.Load() != 1 || valCalls.Load() != 2 {
		t.Fatalf("expected background revalidation-only (gen=1, val=2), got gen=%d val=%d", genCalls.Load(), valCalls.Load())
	}

	// 4. Subsequent Instant request recovers cache adoption!
	recRecovered := send()
	if recRecovered.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected instant adoption after background revalidation, got status=%q body=%v",
			recRecovered.Header().Get("X-Babel-Status"), upstreamCaptured.Load())
	}
}

func TestP203_P204_P206_P207_ArtifactCapsTokenReuseSSEEOFAndLedgerRollupParity(t *testing.T) {
	resetPerfMetrics()
	resetToolResultMemoCache()
	t.Cleanup(func() {
		resetPerfMetrics()
		resetToolResultMemoCache()
	})

	// P2-03: >64KB text bypasses contextArtifactCache without polluting artifact misses/capacity
	oversizeText := strings.Repeat("Large unstructured log block with operational tokens. ", 1400) // > 64KB
	if len(oversizeText) <= maxContextArtifactTextBytes {
		t.Fatalf("expected oversizeText > %d bytes", maxContextArtifactTextBytes)
	}
	art, cnt, ok := getOrInitContextArtifact(context.Background(), oversizeText, "o200k_base")
	if !ok || cnt.Tokens <= 0 || art != nil || perfMetrics.contextArtifactMisses.Load() != 0 {
		t.Fatalf("oversize text should measure without caching in contextArtifactCache: ok=%v tok=%d art=%v misses=%d",
			ok, cnt.Tokens, art, perfMetrics.contextArtifactMisses.Load())
	}

	// P2-06: Truncated non-terminal SSE EOF IsComplete()==false, valid EOF flushes Usage(), Gemini single decode
	sTrunc := newOpenAISSEUsageSampler()
	sTrunc.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[{\"delta\":"))
	if sTrunc.IsComplete() {
		t.Fatalf("expected truncated non-terminal SSE EOF IsComplete() == false")
	}
	sEOF := newOpenAISSEUsageSampler()
	sEOF.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":321}}\r\n\r\ndata: [DONE]"))
	if !sEOF.IsComplete() {
		t.Fatalf("expected clean-EOF [DONE] IsComplete() == true")
	}
	if u := sEOF.Usage(); u.PromptTokens != 321 {
		t.Fatalf("expected trailing EOF usage still extracted (321), got %+v", u)
	}

	sGem := newGeminiSSEUsageSampler()
	sGem.Write([]byte("data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":654,\"cachedContentTokenCount\":100}}\n\n"))
	if !sGem.IsComplete() || sGem.Tokens() != 654 || sGem.Usage().CachedTokens != 100 || sGem.DecodeCount() != 1 {
		t.Fatalf("gemini single decode mismatch: complete=%v tok=%d cached=%d decodes=%d",
			sGem.IsComplete(), sGem.Tokens(), sGem.Usage().CachedTokens, sGem.DecodeCount())
	}

	// P2-07: Mixed Live + Dry-Run + Legacy entries rollup & Save/Load totals parity
	store := telemetry.NewMemoryLedgerStore(10)
	now := time.Now()
	livePricing := telemetry.PricingSnapshot{ConsumerInputUSDPer1M: 3.0, CompilerInputUSDPer1M: 0.5, Configured: true}
	for i := 0; i < 20; i++ {
		mode := "live"
		basis := telemetry.PricingBasisModelSnapshot
		if i%3 == 0 {
			mode = "dry_run"
			basis = telemetry.PricingBasisProfileEstimate
		}
		_ = store.AppendRequest(telemetry.RequestCompleted{
			RequestID:           fmt.Sprintf("mix-%d", i),
			Timestamp:           now.Add(time.Duration(i) * time.Second),
			Protocol:            "openai",
			Outcome:             "adopted",
			Mode:                mode,
			Strategy:            "cached",
			UpstreamOK:          true,
			OriginalTokens:      400,
			SentTokens:          250,
			SavedTokens:         150,
			CompilerCostUSD:     0.0002,
			ValidatorCostUSD:    0.0001,
			ModelCallsAccounted: false,
			PricingSnapshot:     livePricing,
			PricingBasis:        basis,
		})
	}
	path := filepath.Join(t.TempDir(), "mixed-rollup.json")
	if wrote, err := store.SaveWithStatus(path); err != nil || !wrote {
		t.Fatalf("SaveWithStatus: wrote=%v err=%v", wrote, err)
	}
	reloaded := telemetry.NewMemoryLedgerStore(10)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	t1 := store.TotalsStructSnapshot()
	t2 := reloaded.TotalsStructSnapshot()
	if t1.ProxyRequests != t2.ProxyRequests || t1.DryRunRequests != t2.DryRunRequests ||
		t1.AdoptedSavedTokens != t2.AdoptedSavedTokens ||
		t1.CostBreakdown.DryRunUSD != t2.CostBreakdown.DryRunUSD ||
		t1.PricingBasis != t2.PricingBasis {
		t.Fatalf("mixed rollup parity mismatch: t1=%+v t2=%+v", t1, t2)
	}
}
