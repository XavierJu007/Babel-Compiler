package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

type s8ModelCallSink struct {
	mu    sync.Mutex
	calls []telemetry.ModelCallCompleted
}

func (s *s8ModelCallSink) OnRequestCompleted(telemetry.RequestCompleted) {}
func (s *s8ModelCallSink) OnCompileCompleted(telemetry.CompileCompleted) {}
func (s *s8ModelCallSink) OnModelCallCompleted(evt telemetry.ModelCallCompleted) {
	s.mu.Lock()
	s.calls = append(s.calls, evt)
	s.mu.Unlock()
}

func (s *s8ModelCallSink) Snapshot() []telemetry.ModelCallCompleted {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]telemetry.ModelCallCompleted(nil), s.calls...)
}

func s8IsolateProxy(t *testing.T) {
	t.Helper()
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Cleanup(resetAllTelemetryState)
}

func s8InstallTelemetryCapture(t *testing.T) (*telemetry.MemoryLedgerStore, *s8ModelCallSink) {
	t.Helper()
	origBus := telemetryBus
	origLedger := costLedger
	memLedger := telemetry.NewMemoryLedgerStore(256)
	sink := &s8ModelCallSink{}
	bus := telemetry.NewEventBus()
	bus.Subscribe(memLedger)
	bus.Subscribe(sink)
	costLedger = memLedger
	telemetryBus = bus
	t.Cleanup(func() {
		telemetryBus = origBus
		costLedger = origLedger
	})
	return memLedger, sink
}

// ==================== S8-01: Auto-Repair Negative Cache, Budget & Observation ====================

func TestS8_01_AutoRepairNegativeCacheBudgetAndObservation(t *testing.T) {
	t.Run("failed repair memoizes in negativeCache and records accurate failed observation", func(t *testing.T) {
		s8IsolateProxy(t)

		proxyPolicyMu.Lock()
		oldValTTL := proxyValidationCacheTTL
		oldNegTTL := proxyNegativeCacheTTL
		oldAsync := proxyAsyncWarmup
		oldLocal := proxyLocalFastPath
		oldAutoRepair := proxyAutoRepairLiterals
		oldSkipNonProse := proxySkipNonProse
		proxyValidationCacheTTL = 5 * time.Minute
		proxyNegativeCacheTTL = 5 * time.Minute
		proxyAsyncWarmup = false
		proxyLocalFastPath = false
		proxyAutoRepairLiterals = true
		proxySkipNonProse = false
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyValidationCacheTTL = oldValTTL
			proxyNegativeCacheTTL = oldNegTTL
			proxyAsyncWarmup = oldAsync
			proxyLocalFastPath = oldLocal
			proxyAutoRepairLiterals = oldAutoRepair
			proxySkipNonProse = oldSkipNonProse
			proxyPolicyMu.Unlock()
		})

		const origPrompt = "Production deployment runbook: always enforce `max_retries=5` and `TLS1.3` across every backend gateway node before routing live customer traffic, and preserve strict idempotency keys."
		const brokenCand = "Deploy: enforce TLS1.3 on gateway; keep idempotency."

		var repairCalls atomic.Int32
		compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			repairCalls.Add(1)
			// Return a repaired draft that STILL drops `max_retries=5` so guard fails.
			writeModelContent(w, "Deploy: enforce TLS1.3 across gateway nodes.")
		}))
		defer compilerSrv.Close()

		upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40}}`))
		}))
		defer upstreamSrv.Close()

		prof := Profile{
			Name:           "main",
			APIKey:         "k-comp",
			BaseURL:        compilerSrv.URL,
			Model:          "deepseek-chat",
			UpstreamOpenAI: upstreamSrv.URL + "/v1",
			TokenEncoding:  "estimate",
			ValidationMode: "compare",
		}
		if err := writeConfigFile(Config{ActiveProfile: "main", Profiles: map[string]Profile{"main": prof}}); err != nil {
			t.Fatal(err)
		}

		// Pre-seed diskCache with the broken shorter candidate so foreground hits validation -> repair.
		d, err := composeDialect(defaultDialectName, nil, origPrompt)
		if err != nil {
			t.Fatal(err)
		}
		ck := makeCacheKey(d, prof, origPrompt)
		cacheMutex.Lock()
		setDiskCacheEntryLocked(ck, CacheEntry{Compiled: brokenCand, Model: prof.Model, Mode: d.Name, LastAccess: time.Now().Unix()})
		cacheMutex.Unlock()

		mux := newServerMux()
		reqBody, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "system", "content": origPrompt}, map[string]any{"role": "user", "content": "hi"}},
		})
		for i := 0; i < 5; i++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer up-key")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("turn %d failed: %d %s", i+1, rec.Code, rec.Body.String())
			}
		}

		if got := repairCalls.Load(); got != 1 {
			t.Fatalf("expected failed repair to memoize and run at most ONCE across 5 turns, got repairCalls=%d", got)
		}

		// Verify Inspector observations NEVER falsely log status="repaired" / "自动字面量修复已应用" on kept_original.
		logsMutex.RLock()
		logsCopy := append([]ProxyLog(nil), proxyLogs...)
		logsMutex.RUnlock()
		foundFailedRepairObs := false
		for _, entry := range logsCopy {
			for _, st := range entry.Stages {
				if st.Name != "validate" {
					continue
				}
				for _, att := range st.Attempts {
					if att.Method != "literal_repair" {
						continue
					}
					if att.Status == "repaired" || strings.Contains(att.Detail, "已应用") {
						t.Fatalf("Inspector falsely recorded applied literal_repair on rejected candidate: decision=%q attempt=%+v", entry.Decision, att)
					}
					if att.Status == "failed" {
						foundFailedRepairObs = true
					}
				}
			}
		}
		if !foundFailedRepairObs {
			t.Fatalf("expected at least one failed literal_repair attempt observation on turn 1, logs=%+v", logsCopy)
		}
	})

	t.Run("insufficient remaining budget skips repairLiteralInvariants and chunk validation", func(t *testing.T) {
		s8IsolateProxy(t)

		proxyPolicyMu.Lock()
		oldValTTL := proxyValidationCacheTTL
		oldNegTTL := proxyNegativeCacheTTL
		proxyValidationCacheTTL = 5 * time.Minute
		proxyNegativeCacheTTL = 5 * time.Minute
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyValidationCacheTTL = oldValTTL
			proxyNegativeCacheTTL = oldNegTTL
			proxyPolicyMu.Unlock()
		})

		var llmCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			llmCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m", TokenEncoding: "estimate", ValidationMode: "compare"}
		orig := "Ensure `max_retries=5` is preserved across every deployment pipeline step and never weakened."
		cand := "Preserve deployment pipeline."
		req := CompileReq{Text: orig, Verify: true, StrictGate: true, AutoRepairLiterals: true, proxyPath: true}
		vkey := makeValidationCacheKey(req, p.ValidationMode, p, p, cand)
		negativeCache.Put(validationRejectMemoKey(vkey), 5*time.Minute)

		// 1. Tight budget (< minValidationRemainingBudget = 150ms) skips repairLiteralInvariants.
		tightCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		tracker := &requestUsageTracker{}
		tightCtx = withRequestUsageTracker(tightCtx, tracker)
		_, _ = validateCompileResponse(tightCtx, req, p, p, p, CompileResp{Compiled: cand})
		if llmCalls.Load() != 0 {
			t.Fatalf("expected tight remaining budget to skip repairLiteralInvariants, got llmCalls=%d", llmCalls.Load())
		}

		// 2. Tight budget skips chunk validation in runChunkedCompileValidated.
		chunk1 := "First chunk with `max_retries=5` and complete operational constraints for production cluster."
		chunk2 := "Second chunk with `TLS1.3` and complete failover verification rules for production cluster."
		d := getDialect(defaultDialectName)
		_, k1 := chunkPromptHintAndKey(d, p, []string{chunk1, chunk2}, 0, true, true)
		_, k2 := chunkPromptHintAndKey(d, p, []string{chunk1, chunk2}, 1, true, true)
		cacheMutex.Lock()
		setDiskCacheEntryLocked(k1, CacheEntry{Compiled: "Chunk1 `max_retries=5`.", Model: p.Model, Mode: d.Name, LastAccess: time.Now().Unix()})
		setDiskCacheEntryLocked(k2, CacheEntry{Compiled: "Chunk2 `TLS1.3`.", Model: p.Model, Mode: d.Name, LastAccess: time.Now().Unix()})
		cacheMutex.Unlock()

		tightChunkCtx, cancelChunk := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancelChunk()
		outcomes, err := runChunkedCompileValidated(tightChunkCtx, CompileReq{
			Text:               chunk1 + "\n\n" + chunk2,
			Verify:             true,
			StrictGate:         true,
			AutoRepairLiterals: true,
			proxyPath:          true,
		}, p, p, p, d, []string{chunk1, chunk2}, chunkStreamHooks{})
		if err != nil {
			t.Fatalf("runChunkedCompileValidated returned unexpected error: %v", err)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("expected tight remaining budget to skip chunk validation/repair, got llmCalls=%d", llmCalls.Load())
		}
		for i, o := range outcomes {
			if o.Adopted || !strings.Contains(strings.Join(o.Validation.Issues, " "), "预算不足") {
				t.Fatalf("chunk %d expected budget short-circuit failure, got %+v", i, o)
			}
		}
	})
}

// ==================== S8-02: Per-Target CB + Instant Fallback Revalidate ====================

func TestS8_02_PerTargetCircuitBreakerAndInstantFallbackRevalidate(t *testing.T) {
	t.Run("polling healthz or alternating X-Babel-Profile never wipes another target breaker", func(t *testing.T) {
		s8IsolateProxy(t)

		proxyPolicyMu.Lock()
		oldAsync := proxyAsyncWarmup
		oldLocal := proxyLocalFastPath
		oldSkipNonProse := proxySkipNonProse
		proxyAsyncWarmup = false
		proxyLocalFastPath = false
		proxySkipNonProse = false
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyAsyncWarmup = oldAsync
			proxyLocalFastPath = oldLocal
			proxySkipNonProse = oldSkipNonProse
			proxyPolicyMu.Unlock()
		})

		var brokenHits, broken2Hits atomic.Int32
		brokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			brokenHits.Add(1)
			http.Error(w, "backend down", http.StatusInternalServerError)
		}))
		defer brokenSrv.Close()

		broken2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			broken2Hits.Add(1)
			http.Error(w, "backend2 down", http.StatusInternalServerError)
		}))
		defer broken2Srv.Close()

		healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeModelContent(w, "OK short.")
		}))
		defer healthySrv.Close()

		upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`))
		}))
		defer upstreamSrv.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {Name: "default", APIKey: "k-def", BaseURL: healthySrv.URL, Model: "m-def", UpstreamOpenAI: upstreamSrv.URL + "/v1", TokenEncoding: "estimate"},
				"broken":  {Name: "broken", APIKey: "k-brk", BaseURL: brokenSrv.URL, Model: "m-brk", UpstreamOpenAI: upstreamSrv.URL + "/v1", TokenEncoding: "estimate"},
				"broken2": {Name: "broken2", APIKey: "k-brk2", BaseURL: broken2Srv.URL, Model: "m-brk2", UpstreamOpenAI: upstreamSrv.URL + "/v1", TokenEncoding: "estimate"},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		compilerCB = newCircuitBreaker(3, time.Minute)
		fallbackCompilerCB = newCircuitBreaker(3, time.Minute)

		mux := newServerMux()
		prompt := strings.Repeat("Operational policy: validate every upstream response header and keep retries bounded across clusters. ", 3)
		reqBody, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "system", "content": prompt}, map[string]any{"role": "user", "content": "hi"}},
		})

		for i := 0; i < 5; i++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer up-key")
			req.Header.Set("X-Babel-Profile", "broken")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("broken req %d failed: %d", i+1, rec.Code)
			}

			// Interleave /healthz, /api/logs, and another profile override after every turn.
			hz := httptest.NewRecorder()
			mux.ServeHTTP(hz, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if hz.Code != http.StatusOK {
				t.Fatalf("/healthz failed: %d", hz.Code)
			}
			lg := httptest.NewRecorder()
			mux.ServeHTTP(lg, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
			if lg.Code != http.StatusOK {
				t.Fatalf("/api/logs failed: %d", lg.Code)
			}
			req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
			req2.Header.Set("Content-Type", "application/json")
			req2.Header.Set("Authorization", "Bearer up-key")
			req2.Header.Set("X-Babel-Profile", "broken2")
			rec2 := httptest.NewRecorder()
			mux.ServeHTTP(rec2, req2)
		}

		if got := brokenHits.Load(); got != 3 {
			t.Fatalf("expected broken profile CB to open after 3 failures despite /healthz & alternating profiles, got hits=%d", got)
		}
		if got := broken2Hits.Load(); got != 3 {
			t.Fatalf("expected broken2 profile CB to open independently after 3 failures, got hits=%d", got)
		}

		// Active primary profile ("default") remains CLOSED on /healthz.
		hzRec := httptest.NewRecorder()
		mux.ServeHTTP(hzRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var hzDoc map[string]any
		_ = json.Unmarshal(hzRec.Body.Bytes(), &hzDoc)
		cbMap, _ := hzDoc["circuit"].(map[string]any)
		if cbMap["state"] != "CLOSED" || int(cbMap["failures"].(float64)) != 0 {
			t.Fatalf("expected active default profile CLOSED on /healthz, got %+v", cbMap)
		}

		// Bounded eviction and Reset() clearing all targets.
		cb := newCircuitBreaker(2, time.Minute)
		for i := 0; i < circuitBreakerMaxTargets+20; i++ {
			cb.RecordFailureWithReasonTarget(fmt.Sprintf("target-%d", i), "err")
		}
		cb.mu.RLock()
		nTargets := len(cb.targets)
		cb.mu.RUnlock()
		if nTargets > circuitBreakerMaxTargets {
			t.Fatalf("expected targets bounded at <= %d, got %d", circuitBreakerMaxTargets, nTargets)
		}
		// Half-open single-probe gating on target A is NOT cleared by SyncTarget(B).
		cb2 := newCircuitBreaker(1, time.Millisecond)
		cb2.RecordFailureWithReasonTarget("A", "err")
		time.Sleep(5 * time.Millisecond)
		ok1, probeID := cb2.AcquireTarget("A")
		if !ok1 || probeID == 0 {
			t.Fatalf("expected single half-open probe acquired for A")
		}
		cb2.SyncTarget("B")
		if ok2, _ := cb2.AcquireTarget("A"); ok2 {
			t.Fatalf("SyncTarget(B) wiped halfOpenBusy on target A!")
		}
		cb2.Reset()
		if cb2.StatusForTarget("A")["state"] != "CLOSED" {
			t.Fatalf("expected Reset() to clear target A")
		}
	})

	t.Run("instant fallback async_revalidate preserves primary OPEN breaker and tags PurposeFallbackCompile", func(t *testing.T) {
		s8IsolateProxy(t)

		var primaryCalls, fbValCalls atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryCalls.Add(1)
			http.Error(w, "primary down", http.StatusInternalServerError)
		}))
		defer primarySrv.Close()

		fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				fbValCalls.Add(1)
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			writeModelContent(w, "Follow deployment rules strictly.")
		}))
		defer fbSrv.Close()

		upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":30}}`))
		}))
		defer upstreamSrv.Close()

		primary := Profile{
			Name:                   "primary",
			APIKey:                 "k-pri",
			BaseURL:                primarySrv.URL,
			Model:                  "pri-model",
			FallbackProfile:        "fallback",
			UpstreamOpenAI:         upstreamSrv.URL + "/v1",
			TokenEncoding:          "estimate",
			ValidationMode:         "compare",
			StrategyPreset:         StrategyPresetInstant,
			CompilerInputUSDPer1M:  0.5,
			CompilerOutputUSDPer1M: 1.0,
		}
		fallback := Profile{
			Name:                   "fallback",
			APIKey:                 "k-fb",
			BaseURL:                fbSrv.URL,
			Model:                  "fb-model",
			TokenEncoding:          "estimate",
			ValidationMode:         "compare",
			CompilerInputUSDPer1M:  1.0,
			CompilerOutputUSDPer1M: 2.0,
		}
		cfg := Config{ActiveProfile: "primary", Profiles: map[string]Profile{"primary": primary, "fallback": fallback}}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		boolPtr := func(v bool) *bool { return &v }
		_ = updateProxyPolicy(proxyPolicyPatch{AsyncWarmup: boolPtr(true), LocalFastPath: boolPtr(false)})
		proxyPolicyMu.Lock()
		oldValTTL := proxyValidationCacheTTL
		proxyValidationCacheTTL = 5 * time.Minute
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyValidationCacheTTL = oldValTTL
			proxyPolicyMu.Unlock()
		})

		// Open primary CB with 3 failures.
		compilerCB = newCircuitBreaker(3, time.Minute)
		fallbackCompilerCB = newCircuitBreaker(3, time.Minute)
		priCBKey := compilerCBTargetKey(primary)
		compilerCB.SyncTarget(priCBKey)
		compilerCB.RecordFailureWithReasonTarget(priCBKey, "pri outage")
		compilerCB.RecordFailureWithReasonTarget(priCBKey, "pri outage")
		compilerCB.RecordFailureWithReasonTarget(priCBKey, "pri outage")
		if compilerCB.StatusForTarget(priCBKey)["state"] != "OPEN" {
			t.Fatalf("expected primary CB OPEN")
		}

		// Seed cached fallback candidate with NO validation cache entry (simulating expired validation TTL).
		sysPrompt := strings.Repeat("Please follow every deployment rule carefully and preserve all operational constraints across clusters. ", 4)
		d, _ := composeDialect(defaultDialectName, nil, sysPrompt)
		fbKey := makeCacheKey(d, fallback, sysPrompt)
		cacheMutex.Lock()
		setDiskCacheEntryLocked(fbKey, CacheEntry{Compiled: "Follow deployment rules strictly.", Model: fallback.Model, Mode: d.Name, LastAccess: time.Now().Unix()})
		cacheMutex.Unlock()

		_, callSink := s8InstallTelemetryCapture(t)

		mux := newServerMux()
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
			return rec
		}

		// Turn 1: triggers async_revalidate on fallback candidate.
		_ = send()
		drainShadowWarmup(3 * time.Second)

		if primaryCalls.Load() != 0 {
			t.Fatalf("fallback async_revalidate must NOT call primary, got primaryCalls=%d", primaryCalls.Load())
		}
		if st := compilerCB.StatusForTarget(priCBKey); st["state"] != "OPEN" || st["failures"] != 3 {
			t.Fatalf("fallback async_revalidate wiped primary OPEN CB! got %+v", st)
		}
		if fbValCalls.Load() != 1 {
			t.Fatalf("expected fallback validator called once, got %d", fbValCalls.Load())
		}

		var capturedPurposes []telemetry.ModelCallPurpose
		var capturedProfiles []string
		for _, mc := range callSink.Snapshot() {
			capturedPurposes = append(capturedPurposes, mc.Purpose)
			capturedProfiles = append(capturedProfiles, mc.Profile)
		}
		foundFallbackVal := false
		for i, p := range capturedPurposes {
			if p == telemetry.PurposeValidator && capturedProfiles[i] == "fallback" {
				foundFallbackVal = true
			}
			if p == telemetry.PurposeProxyAsyncWarmup {
				t.Fatalf("fallback async_revalidate mistagged spend as PurposeProxyAsyncWarmup: %v", capturedPurposes)
			}
		}
		if !foundFallbackVal {
			t.Fatalf("expected fallback validator call on fallback async_revalidate, got purposes=%v profiles=%v", capturedPurposes, capturedProfiles)
		}

		// Turn 2: adopts revalidated fallback candidate immediately.
		rec2 := send()
		if rec2.Header().Get("X-Babel-Status") != "adopted" {
			t.Fatalf("expected turn 2 to adopt revalidated fallback candidate, got status=%q", rec2.Header().Get("X-Babel-Status"))
		}

		// Turn 3: cold prompt while primary is still OPEN triggers fallback compile tagged PurposeFallbackCompile (never PurposeProxyAsyncWarmup).
		coldPrompt := strings.Repeat("Always enforce immutable audit logging and strict quorum validation across every secondary region cluster. ", 4)
		coldBody, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "system", "content": coldPrompt}, map[string]any{"role": "user", "content": "hi"}},
		})
		reqCold := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(coldBody))
		reqCold.Header.Set("Content-Type", "application/json")
		reqCold.Header.Set("Authorization", "Bearer up-key")
		mux.ServeHTTP(httptest.NewRecorder(), reqCold)
		drainShadowWarmup(3 * time.Second)
		if primaryCalls.Load() != 0 {
			t.Fatalf("primary must stay skipped while OPEN, got primaryCalls=%d", primaryCalls.Load())
		}
		foundFallbackCompile := false
		for _, mc := range callSink.Snapshot() {
			if mc.Purpose == telemetry.PurposeFallbackCompile && mc.Profile == "fallback" {
				foundFallbackCompile = true
			}
			if mc.Purpose == telemetry.PurposeProxyAsyncWarmup {
				t.Fatalf("fallback compile mistagged as PurposeProxyAsyncWarmup: %+v", mc)
			}
		}
		if !foundFallbackCompile {
			t.Fatalf("expected PurposeFallbackCompile on fallback warmup, got calls=%+v", callSink.Snapshot())
		}
	})
}

// ==================== S8-03: Blind Validation Format Error Classification ====================

func TestS8_03_BlindValidationFormatErrorClassification(t *testing.T) {
	s8IsolateProxy(t)

	// Direct classification check for both blind.go prefixes.
	for _, issue := range []string{
		"独立阅读响应格式错误: unexpected end of JSON input",
		"独立阅读对照响应格式错误: invalid character 'N'",
	} {
		v := newValidation("error", "blind_read", issue)
		if !isAuditFormatValidationError(v) {
			t.Fatalf("expected isAuditFormatValidationError=true for %q", issue)
		}
		if kind := classifyCompilerError(&ValidationError{Validation: v}, nil); kind != compilerErrModelFormat {
			t.Fatalf("expected compilerErrModelFormat for %q, got %v", issue, kind)
		}
	}

	proxyPolicyMu.Lock()
	oldNegTTL := proxyNegativeCacheTTL
	oldAsync := proxyAsyncWarmup
	oldLocal := proxyLocalFastPath
	oldSkipNonProse := proxySkipNonProse
	proxyNegativeCacheTTL = 0 // disable cooldown so all 3 requests reach blind validator
	proxyAsyncWarmup = false
	proxyLocalFastPath = false
	proxySkipNonProse = false
	proxyPolicyMu.Unlock()
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyNegativeCacheTTL = oldNegTTL
		proxyAsyncWarmup = oldAsync
		proxyLocalFastPath = oldLocal
		proxySkipNonProse = oldSkipNonProse
		proxyPolicyMu.Unlock()
	})

	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeModelContent(w, "Deploy strictly with retries.")
	}))
	defer compSrv.Close()

	var badReaderCalls atomic.Int32
	badReaderSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badReaderCalls.Add(1)
		writeModelContent(w, "NOT VALID JSON")
	}))
	defer badReaderSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":30}}`))
	}))
	defer upstreamSrv.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				APIKey:         "k-main",
				BaseURL:        compSrv.URL,
				Model:          "m-comp",
				ValidationMode: "blind",
				ReaderProfile:  "bad-reader",
				UpstreamOpenAI: upstreamSrv.URL + "/v1",
				TokenEncoding:  "estimate",
			},
			"bad-reader": {
				Name:    "bad-reader",
				APIKey:  "k-read",
				BaseURL: badReaderSrv.URL,
				Model:   "m-read",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	compilerCB = newCircuitBreaker(3, time.Minute)
	warmupLimiter.Reset()
	warmupLimiter.Configure(1, 4, 16)
	initialWindow := warmupLimiter.Status()["limit"]

	mux := newServerMux()
	labels := []string{"alpha", "beta", "gamma"}
	for i, lbl := range labels {
		prompt := fmt.Sprintf("Operational %s guide: validate every single upstream deployment precondition before switching traffic across regional nodes.", lbl)
		body, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "system", "content": prompt}, map[string]any{"role": "user", "content": "ok"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d failed: %d", i+1, rec.Code)
		}
	}

	if badReaderCalls.Load() != 3 {
		t.Fatalf("expected all 3 turns to invoke blind reader, got %d", badReaderCalls.Load())
	}
	if st := compilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("blind malformed JSON must NOT trip compilerCB, got %+v", st)
	}
	if gotWindow := warmupLimiter.Status()["limit"]; gotWindow != initialWindow {
		t.Fatalf("blind malformed JSON must NOT contract AIMD window: before=%v after=%v", initialWindow, gotWindow)
	}
	logsMutex.RLock()
	logsCopy := append([]ProxyLog(nil), proxyLogs...)
	logsMutex.RUnlock()
	if len(logsCopy) < 3 {
		t.Fatalf("expected 3 proxy logs, got %d", len(logsCopy))
	}
	for i, entry := range logsCopy {
		if entry.ReasonCode != telemetry.ReasonAuditFormatError {
			t.Fatalf("log[%d] expected ReasonAuditFormatError, got %+v", i, entry)
		}
	}
}

// ==================== S8-04: Graceful Degradation for Missing / Unconfigured fallback_profile ====================

func TestS8_04_GracefulDegradationMissingOrUnconfiguredFallbackProfile(t *testing.T) {
	s8IsolateProxy(t)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10}}`))
	}))
	defer upstreamSrv.Close()

	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer compSrv.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:            "main",
				APIKey:          "k-main",
				BaseURL:         compSrv.URL,
				Model:           "m-main",
				FallbackProfile: "deleted-backup",
				UpstreamOpenAI:  upstreamSrv.URL + "/v1",
				TokenEncoding:   "estimate",
				StrategyPreset:  StrategyPresetLocalOnly,
			},
			"nokey-backup": {
				Name:    "nokey-backup",
				APIKey:  "", // unconfigured!
				BaseURL: compSrv.URL,
				Model:   "m-fb",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. /v1/chat/completions in local_only succeeds with HTTP 200 (never 400).
	proxyBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(proxyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer up-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy /v1/chat/completions with dangling saved fallback_profile returned %d: %s", rec.Code, rec.Body.String())
	}

	// 2. forwardDirect (X-Babel-Bypass) succeeds with HTTP 200.
	bypassReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(proxyBody))
	bypassReq.Header.Set("Content-Type", "application/json")
	bypassReq.Header.Set("Authorization", "Bearer up-key")
	bypassReq.Header.Set("X-Babel-Bypass", "1")
	bypassRec := httptest.NewRecorder()
	mux.ServeHTTP(bypassRec, bypassReq)
	if bypassRec.Code != http.StatusOK {
		t.Fatalf("forwardDirect with dangling saved fallback_profile returned %d: %s", bypassRec.Code, bypassRec.Body.String())
	}

	// 3. /api/compile (strategy=local) succeeds with HTTP 200.
	compReq := httptest.NewRequest(http.MethodPost, "/api/compile", strings.NewReader(`{"text":"Please note that in order to proceed, keep retry=3.","strategy":"local"}`))
	compReq.Header.Set("Content-Type", "application/json")
	compRec := httptest.NewRecorder()
	mux.ServeHTTP(compRec, compReq)
	if compRec.Code != http.StatusOK {
		t.Fatalf("/api/compile with dangling saved fallback_profile returned %d: %s", compRec.Code, compRec.Body.String())
	}

	// 4. /api/compile/stream (strategy=local) emits result event (not error).
	streamReq := httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(`{"text":"Please note that in order to proceed, keep retry=3.","strategy":"local"}`))
	streamReq.Header.Set("Content-Type", "application/json")
	streamRec := httptest.NewRecorder()
	mux.ServeHTTP(streamRec, streamReq)
	if !strings.Contains(streamRec.Body.String(), "event: result") {
		t.Fatalf("/api/compile/stream with dangling saved fallback_profile failed: %s", streamRec.Body.String())
	}

	// 5. /api/validate succeeds with HTTP 200.
	valReq := httptest.NewRequest(http.MethodPost, "/api/validate", strings.NewReader(`{"text":"Keep retry=3.","candidate":"Keep retry=3."}`))
	valReq.Header.Set("Content-Type", "application/json")
	valRec := httptest.NewRecorder()
	mux.ServeHTTP(valRec, valReq)
	if valRec.Code != http.StatusOK {
		t.Fatalf("/api/validate with dangling saved fallback_profile returned %d: %s", valRec.Code, valRec.Body.String())
	}

	// 6. Explicit per-request fallback_profile override pointing to missing profile MUST still return HTTP 400.
	explicitReq := httptest.NewRequest(http.MethodPost, "/api/compile", strings.NewReader(`{"text":"hello","strategy":"local","fallback_profile":"deleted-backup"}`))
	explicitReq.Header.Set("Content-Type", "application/json")
	explicitRec := httptest.NewRecorder()
	mux.ServeHTTP(explicitRec, explicitReq)
	if explicitRec.Code != http.StatusBadRequest || !strings.Contains(explicitRec.Body.String(), "备用编译方案不存在") {
		t.Fatalf("expected HTTP 400 for explicit missing fallback_profile override, got %d %s", explicitRec.Code, explicitRec.Body.String())
	}

	// 7. Existing fallback_profile lacking API key must NOT set fallbackAdmit or trip fallbackCompilerCB.
	cfg.Profiles["main"] = Profile{
		Name:            "main",
		APIKey:          "k-main",
		BaseURL:         compSrv.URL,
		Model:           "m-main",
		FallbackProfile: "nokey-backup",
		UpstreamOpenAI:  upstreamSrv.URL + "/v1",
		TokenEncoding:   "estimate",
		StrategyPreset:  StrategyPresetBalanced,
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailureWithReasonTarget(compilerCBTargetKey(cfg.Profiles["main"]), "pri open")
	fallbackCompilerCB = newCircuitBreaker(3, time.Minute)

	longPrompt := strings.Repeat("Operational deployment rule requiring strict verification across gateway replicas. ", 3)
	res, _, done := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "system", longPrompt, cfg.Profiles["main"], getDialect(defaultDialectName), nil, nil, &cfg, false, false, 0)
	if !done || res.strategy == "compiler_error" {
		t.Fatalf("expected unconfigured fallback not to be admitted when primary is OPEN, got done=%v res=%+v", done, res)
	}
	if st := fallbackCompilerCB.StatusForTarget(compilerCBTargetKey(cfg.Profiles["nokey-backup"])); st["failures"] != 0 {
		t.Fatalf("unconfigured fallback must never attract calls or record CB failures, got %+v", st)
	}
}

// ==================== S8-05: Streaming Compile SSE Error & Premature EOF Caching ====================

func TestS8_05_StreamingCompileSSEErrorAndPrematureEOFNotCached(t *testing.T) {
	isolateCompilerState(t)

	var mode atomic.Value
	mode.Store("sse_error")
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch mode.Load().(string) {
		case "sse_error":
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial output \"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"rate limit exceeded\",\"code\":429}}\n\n"))
		case "premature_eof":
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"truncated half sent\"}}]}\n\n"))
		case "null_error_done":
			_, _ = w.Write([]byte("data: {\"error\":null,\"choices\":[{\"delta\":{\"content\":\"状态=待审 ⇒ 主管批准\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case "stop_without_done":
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"状态=待审 ⇒ 主管批准\"},\"finish_reason\":\"stop\"}]}\n\n"))
		}
	}))
	defer compilerSrv.Close()

	prof := Profile{Name: "compiler", APIKey: "k-comp", BaseURL: compilerSrv.URL, Model: "gen"}
	if err := writeConfigFile(Config{ActiveProfile: "compiler", Profiles: map[string]Profile{"compiler": prof}}); err != nil {
		t.Fatal(err)
	}

	// 1. Mid-stream SSE {"error": {"message":"rate limit exceeded","code":429}} returns *upstreamAPIError (429) and is NEVER cached.
	_, _, err := callLLMStreamContext(context.Background(), prof, "sys", "usr", 0.1, 0, nil)
	if err == nil {
		t.Fatalf("expected error on mid-stream SSE error frame")
	}
	var apiErr *upstreamAPIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 429 {
		t.Fatalf("expected *upstreamAPIError with StatusCode=429, got %T %v", err, err)
	}

	mux := newServerMux()
	promptErr := "订单处于待审核状态时，必须由主管批准后才能继续执行流转操作。"
	recErr := httptest.NewRecorder()
	mux.ServeHTTP(recErr, httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(`{"text":"`+promptErr+`"}`)))
	if strings.Contains(recErr.Body.String(), "event: result") || !strings.Contains(recErr.Body.String(), "event: error") {
		t.Fatalf("expected error event on SSE error frame, got: %s", recErr.Body.String())
	}

	// 2. Clean premature EOF without [DONE] or finish_reason="stop" fails and NEVER poisons diskCache!
	mode.Store("premature_eof")
	promptEOF := "每次部署生产配置之前，必须先核验全部环境变量和证书指纹并保留日志。"
	recEOF := httptest.NewRecorder()
	mux.ServeHTTP(recEOF, httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(`{"text":"`+promptEOF+`"}`)))
	if strings.Contains(recEOF.Body.String(), "event: result") || !strings.Contains(recEOF.Body.String(), "event: error") {
		t.Fatalf("expected error event on premature EOF, got: %s", recEOF.Body.String())
	}
	cacheMutex.RLock()
	cachedCount := len(diskCache)
	cacheMutex.RUnlock()
	if cachedCount != 0 {
		t.Fatalf("truncated SSE stream must NEVER be persisted into diskCache, got entries=%d", cachedCount)
	}

	// 3. "error": null with [DONE] succeeds; finish_reason="stop" without [DONE] also succeeds.
	mode.Store("null_error_done")
	got1, _, err1 := callLLMStreamContext(context.Background(), prof, "sys", "usr", 0.1, 0, nil)
	if err1 != nil || got1 != "状态=待审 ⇒ 主管批准" {
		t.Fatalf("expected error:null + [DONE] to succeed, got content=%q err=%v", got1, err1)
	}
	mode.Store("stop_without_done")
	got2, finish2, err2 := callLLMStreamContext(context.Background(), prof, "sys", "usr", 0.1, 0, nil)
	if err2 != nil || finish2 != "stop" || got2 != "状态=待审 ⇒ 主管批准" {
		t.Fatalf("expected finish_reason=stop without [DONE] to succeed, got content=%q finish=%q err=%v", got2, finish2, err2)
	}
}

// ==================== S8-06: Chunking Never Splits YAML Frontmatter or Raw Multiline JSON ====================

func TestS8_06_ChunkingNeverSplitsYAMLFrontmatterOrRawMultilineJSON(t *testing.T) {
	// 1. Long YAML frontmatter (>600 runes) containing '# comment' and blank lines + headings afterwards.
	frontmatter := "---\n" +
		"title: Production Runbook Specification\n" +
		"# Section one metadata comment that resembles a markdown heading\n" +
		strings.Repeat("owner_note: keep every operational invariant intact across cluster rollouts\n", 8) +
		"\n" +
		"# Section two metadata comment after blank line inside frontmatter\n" +
		strings.Repeat("audit_tag: compliance_level_tier_1_strict_verification_required\n", 8) +
		"---\n"
	body := "\n# Section One\n" +
		strings.Repeat("Operators must verify TLS1.3 handshakes and confirm zero pending migrations before draining traffic. ", 15) +
		"\n\n# Section Two\n" +
		strings.Repeat("Rollback procedures require preserving immutable audit logs and confirming quorum health within 30s. ", 15)
	docYAML := frontmatter + body

	for name, chunks := range map[string][]string{
		"heading": splitHeadingSectionChunks(docYAML, 300, 100),
		"section": splitSectionChunks(docYAML, 300, 100),
		"compile": splitCompileChunksWithMin(docYAML, 400, 100),
		"plan":    selectChunksForReq(CompileReq{Text: docYAML, Strategy: "deep", ParallelChunks: true}),
	} {
		if len(chunks) < 2 {
			t.Fatalf("%s: expected multi-chunk split for long doc, got %d chunks", name, len(chunks))
		}
		if !strings.HasPrefix(chunks[0], frontmatter) {
			t.Fatalf("%s: YAML frontmatter was split across chunks! chunk[0] len=%d frontmatter len=%d", name, len(chunks[0]), len(frontmatter))
		}
		if strings.Join(chunks, "") != docYAML {
			t.Fatalf("%s: reassembled chunks diverged from original YAML doc", name)
		}
	}

	// 2. Long raw multiline JSON object (>2500 chars) outside code fences.
	var jb strings.Builder
	jb.WriteString("{\n")
	for i := 0; i < 45; i++ {
		if i > 0 {
			jb.WriteString(",\n")
		}
		if i == 20 {
			// Include a blank line inside pretty JSON to try to bait blank-line splitters.
			jb.WriteString("\n")
		}
		fmt.Fprintf(&jb, "  \"service_%02d\": {\n    \"endpoint\": \"https://svc%02d.internal/v1\",\n    \"retries\": %d,\n    \"note\": \"# not a markdown heading\"\n  }", i, i, i+1)
	}
	jb.WriteString("\n}")
	rawJSON := jb.String()
	if !json.Valid([]byte(rawJSON)) || len(rawJSON) < 2500 {
		t.Fatalf("fixture JSON invalid or too short: len=%d valid=%v", len(rawJSON), json.Valid([]byte(rawJSON)))
	}
	docJSON := "# Intro\n" + strings.Repeat("Validate the following service topology specification before applying any rollout step. ", 15) +
		"\n\n" + rawJSON + "\n\n# Outro\n" +
		strings.Repeat("After applying the configuration, confirm zero 5xx responses and steady p99 latency under 120ms. ", 15)

	for name, chunks := range map[string][]string{
		"section": splitSectionChunks(docJSON, 400, 150),
		"compile": splitCompileChunksWithMin(docJSON, 600, 150),
		"plan":    selectChunksForReq(CompileReq{Text: docJSON, Strategy: "deep", ParallelChunks: true}),
	} {
		if len(chunks) < 2 {
			t.Fatalf("%s: expected multi-chunk split for JSON doc, got %d chunks", name, len(chunks))
		}
		foundIntact := false
		for _, ch := range chunks {
			if strings.Contains(ch, rawJSON) {
				foundIntact = true
				break
			}
		}
		if !foundIntact {
			t.Fatalf("%s: raw multiline JSON object was split across chunks!", name)
		}
		if strings.Join(chunks, "") != docJSON {
			t.Fatalf("%s: reassembled chunks diverged from original JSON doc", name)
		}
	}
}

// ==================== S8-07: Failover & Workbench Billing / Accounting ====================

func TestS8_07_FailoverAndWorkbenchBillingAccounting(t *testing.T) {
	t.Run("resolveModelCallPricing honors called explicit rates before primary.ModelRates", func(t *testing.T) {
		primaryRates := ModelRateMap{
			"deepseek-chat": {InputUSDPer1M: 0.14, OutputUSDPer1M: 0.28},
		}
		primary := Profile{
			Name:       "primary",
			Model:      "deepseek-chat",
			ModelRates: &primaryRates,
		}
		backup := Profile{
			Name:                   "backup",
			Model:                  "deepseek-chat",
			CompilerInputUSDPer1M:  10.0,
			CompilerOutputUSDPer1M: 20.0,
		}
		snap, basis := resolveModelCallPricing(backup, &primary)
		if snap.CompilerInputUSDPer1M != 10.0 || snap.CompilerOutputUSDPer1M != 20.0 || basis != telemetry.PricingBasisModelSnapshot {
			t.Fatalf("expected backup explicit rates ($10/$20), got %+v basis=%q", snap, basis)
		}

		// When backup has NO explicit rates of its own, it still inherits primary.ModelRates.
		backupNoRates := Profile{Name: "backup-empty", Model: "deepseek-chat"}
		snap2, _ := resolveModelCallPricing(backupNoRates, &primary)
		if snap2.CompilerInputUSDPer1M != 0.14 || snap2.CompilerOutputUSDPer1M != 0.28 {
			t.Fatalf("expected backup without rates to inherit primary.ModelRates ($0.14/$0.28), got %+v", snap2)
		}
	})

	t.Run("recordCompileSavings skips failed or error validations", func(t *testing.T) {
		s8IsolateProxy(t)

		memStore, _ := s8InstallTelemetryCapture(t)

		var failedResp CompileResp
		failedResp.Stats.OriginalTokens = 200
		failedResp.Stats.CompiledTokens = 20
		failedResp.Validation = newValidation("failed", "llm_compare", "missing rule")
		recordCompileSavings(failedResp)

		errResp := failedResp
		errResp.Validation = newValidation("error", "llm_compare", "auditor error")
		recordCompileSavings(errResp)

		snap, err := memStore.QueryReport("1h", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if snap.CompilerWorkbench.Events != 0 || snap.CompilerWorkbench.ReducedTokens != 0 {
			t.Fatalf("failed/error validation must NOT book workbench ReducedTokens, got %+v", snap.CompilerWorkbench)
		}

		passedResp := failedResp
		passedResp.Validation = newValidation("passed", "llm_compare")
		recordCompileSavings(passedResp)
		snap2, err := memStore.QueryReport("1h", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if snap2.CompilerWorkbench.Events != 1 || snap2.CompilerWorkbench.ReducedTokens != 180 {
			t.Fatalf("passed validation should book 180 ReducedTokens, got %+v", snap2.CompilerWorkbench)
		}
	})

	t.Run("resolveReaderProfile sets Name and workbench handlers attach withPrimaryProfile", func(t *testing.T) {
		s8IsolateProxy(t)

		cfgCheck := Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main":     {Name: "main", ValidationMode: "blind", ReaderProfile: "reader-unnamed"},
				"reader-unnamed": {APIKey: "k-r", BaseURL: "https://example.invalid/v1", Model: "m-r"},
			},
		}
		rp, err := resolveReaderProfile(cfgCheck, cfgCheck.Profiles["main"])
		if err != nil || rp.Name != "reader-unnamed" {
			t.Fatalf("expected resolveReaderProfile to set Name=\"reader-unnamed\", got name=%q err=%v", rp.Name, err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"pass\":true,\"missing\":[]}"}}],"usage":{"prompt_tokens":1000,"completion_tokens":100}}`))
				return
			}
			if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"短候选\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":100}}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"短候选"}}],"usage":{"prompt_tokens":1000,"completion_tokens":100}}`))
		}))
		defer srv.Close()

		cfg := Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main": {
					Name:                   "main",
					APIKey:                 "k-main",
					BaseURL:                srv.URL,
					Model:                  "custom-primary-model",
					AuditProfile:           "aud",
					TokenEncoding:          "estimate",
					CompilerInputUSDPer1M:  2.0,
					CompilerOutputUSDPer1M: 4.0,
				},
				"aud": {
					APIKey:  "k-aud",
					BaseURL: srv.URL,
					Model:   "custom-auditor-model",
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		_, callSink := s8InstallTelemetryCapture(t)

		mux := newServerMux()

		// /api/compile
		rec1 := httptest.NewRecorder()
		mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/compile", strings.NewReader(`{"text":"请务必严格遵循全部上线审批规范并保留完整记录。","verify":true,"no_cache":true}`)))
		if rec1.Code != http.StatusOK {
			t.Fatalf("/api/compile failed: %d %s", rec1.Code, rec1.Body.String())
		}

		// /api/compile/stream
		rec2 := httptest.NewRecorder()
		mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/compile/stream", strings.NewReader(`{"text":"请务必严格遵循全部上线审批规范并保留完整记录。","verify":true,"no_cache":true}`)))
		if !strings.Contains(rec2.Body.String(), "event: result") {
			t.Fatalf("/api/compile/stream failed: %s", rec2.Body.String())
		}

		// /api/validate
		rec3 := httptest.NewRecorder()
		mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/validate", strings.NewReader(`{"text":"请务必严格遵循全部上线审批规范。","candidate":"严格遵循上线审批规范"}`)))
		if rec3.Code != http.StatusOK {
			t.Fatalf("/api/validate failed: %d %s", rec3.Code, rec3.Body.String())
		}

		calls := callSink.Snapshot()
		audPriced := 0
		for _, mc := range calls {
			if mc.Profile == "aud" {
				if mc.CostUSD <= 0 || mc.PricingBasis == telemetry.PricingBasisUnknown {
					t.Fatalf("workbench linked auditor call missing primary profile pricing fallback: %+v", mc)
				}
				audPriced++
			}
		}
		if audPriced < 3 {
			t.Fatalf("expected >=3 priced linked auditor calls across /api/compile, /api/compile/stream, /api/validate, got %d (total calls=%d)", audPriced, len(calls))
		}
	})
}

// ==================== S8-08: warmupFailCache Scoping & No Fallback->Primary Poisoning ====================

func TestS8_08_WarmupFailCacheValidationScopingAndNoFallbackPoisoning(t *testing.T) {
	t.Run("switching X-Babel-Audit-Profile bypasses stale bad-auditor cooldown", func(t *testing.T) {
		s8IsolateProxy(t)

		proxyPolicyMu.Lock()
		oldNegTTL := proxyNegativeCacheTTL
		oldValTTL := proxyValidationCacheTTL
		oldAsync := proxyAsyncWarmup
		oldLocal := proxyLocalFastPath
		oldSkipNonProse := proxySkipNonProse
		proxyNegativeCacheTTL = 5 * time.Minute
		proxyValidationCacheTTL = 5 * time.Minute
		proxyAsyncWarmup = false
		proxyLocalFastPath = false
		proxySkipNonProse = false
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyNegativeCacheTTL = oldNegTTL
			proxyValidationCacheTTL = oldValTTL
			proxyAsyncWarmup = oldAsync
			proxyLocalFastPath = oldLocal
			proxySkipNonProse = oldSkipNonProse
			proxyPolicyMu.Unlock()
		})

		var goodAudCalls atomic.Int32
		compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeModelContent(w, "Verify sig before deploy.")
		}))
		defer compSrv.Close()
		badAudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeModelContent(w, "GARBAGE NOT JSON")
		}))
		defer badAudSrv.Close()
		goodAudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			goodAudCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
		}))
		defer goodAudSrv.Close()
		upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`))
		}))
		defer upstreamSrv.Close()

		cfg := Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main":     {Name: "main", APIKey: "k-m", BaseURL: compSrv.URL, Model: "m-comp", AuditProfile: "bad-aud", UpstreamOpenAI: upstreamSrv.URL + "/v1", TokenEncoding: "estimate"},
				"bad-aud":  {Name: "bad-aud", APIKey: "k-b", BaseURL: badAudSrv.URL, Model: "m-bad"},
				"good-aud": {Name: "good-aud", APIKey: "k-g", BaseURL: goodAudSrv.URL, Model: "m-good"},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		prompt := strings.Repeat("Please verify every cryptographic signature and audit trace before deploying production artifacts. ", 3)
		reqBody, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "system", "content": prompt}, map[string]any{"role": "user", "content": "ok"}},
		})

		// Turn 1: hits bad-aud -> records scoped audit_format_cooldown.
		req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		req1.Header.Set("Content-Type", "application/json")
		req1.Header.Set("Authorization", "Bearer up-key")
		rec1 := httptest.NewRecorder()
		mux.ServeHTTP(rec1, req1)

		// Turn 2: switches X-Babel-Audit-Profile to good-aud -> MUST NOT be blocked by bad-aud's cooldown!
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("Authorization", "Bearer up-key")
		req2.Header.Set("X-Babel-Audit-Profile", "good-aud")
		rec2 := httptest.NewRecorder()
		mux.ServeHTTP(rec2, req2)

		if goodAudCalls.Load() != 1 || rec2.Header().Get("X-Babel-Status") != "adopted" {
			t.Fatalf("expected switching to good-aud to bypass bad-aud cooldown and adopt, got goodAudCalls=%d status=%q",
				goodAudCalls.Load(), rec2.Header().Get("X-Babel-Status"))
		}
	})

	t.Run("fallback validation failure never poisons primary warmup key", func(t *testing.T) {
		s8IsolateProxy(t)

		fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":false,"missing":["missing condition"]}`)
				return
			}
			writeModelContent(w, "Weak fallback draft.")
		}))
		defer fbSrv.Close()

		primary := Profile{Name: "primary", APIKey: "k-p", BaseURL: "https://primary.invalid/v1", Model: "m-p", FallbackProfile: "fallback", TokenEncoding: "estimate"}
		fallback := Profile{Name: "fallback", APIKey: "k-f", BaseURL: fbSrv.URL, Model: "m-f", TokenEncoding: "estimate"}
		cfg := Config{ActiveProfile: "primary", Profiles: map[string]Profile{"primary": primary, "fallback": fallback}}

		compilerCB = newCircuitBreaker(1, time.Minute)
		compilerCB.RecordFailureWithReasonTarget(compilerCBTargetKey(primary), "primary open")
		fallbackCompilerCB = newCircuitBreaker(3, time.Minute)

		text := strings.Repeat("All distributed transactions must enforce serializable isolation and preserve idempotency keys. ", 3)
		d, _ := composeDialect(defaultDialectName, nil, text)
		priKey := makeCacheKey(d, primary, text)
		fbKey := makeCacheKey(d, fallback, text)

		shadowWarmupPending.Add(1)
		runShadowWarmupContext(context.Background(), shadowWarmupJob{
			protocol: "openai",
			role:     "system",
			text:     text,
			profile:  primary,
			cfg:      &cfg,
			dialect:  d,
			cacheKey: priKey,
		})

		if reason, poisoned := getWarmupFailureReasonForValidation(priKey, &cfg, primary, nil); poisoned {
			t.Fatalf("fallback validation rejection poisoned primary warmup key! reason=%q", reason)
		}
		if _, ok := getWarmupFailureReasonForValidation(fbKey, &cfg, fallback, nil); !ok {
			t.Fatalf("expected fallback validation rejection recorded on fallback scoped key")
		}
	})
}

// ==================== S8-09: warmupEconomics Revalidation, Dry-Run & Instant Gate ====================

func TestS8_09_WarmupEconomicsRevalidationDryRunAndInstantGate(t *testing.T) {
	t.Run("revalidating adopted key preserves useful_rate=1.0 and waste_rate=0.0", func(t *testing.T) {
		warmupEconomics.Reset()
		t.Cleanup(func() { warmupEconomics.Reset() })

		warmupEconomics.RecordAttempt()
		warmupEconomics.RecordResultWithCost("k-reval", true, 300, 0.002, 0.001)
		warmupEconomics.RecordAdoptionWithRate("k-reval", 200, 5.0)

		// Revalidate 3 times after validation TTL expiry.
		for i := 0; i < 3; i++ {
			warmupEconomics.RecordAttempt()
			warmupEconomics.RecordResultWithCost("k-reval", true, 100, 0, 0.001)
			warmupEconomics.RecordAdoptionWithRate("k-reval", 200, 5.0)
		}

		snap := warmupEconomics.Snapshot()
		if snap["succeeded"].(uint64) != 1 || snap["adopted"].(uint64) != 1 {
			t.Fatalf("expected succeeded=1 adopted=1 across revalidations, got %+v", snap)
		}
		if snap["useful_rate"].(float64) != 1.0 || snap["waste_rate"].(float64) != 0.0 {
			t.Fatalf("expected useful_rate=1.0 waste_rate=0.0, got %+v", snap)
		}
		if snap["unadopted_cost_usd"].(float64) != 0 {
			t.Fatalf("expected unadopted_cost_usd=0, got %+v", snap)
		}
		if snap["validate_cost_usd"].(float64) < 0.0039 {
			t.Fatalf("expected accumulated revalidation cost >= 0.004, got %+v", snap)
		}
	})

	t.Run("dryRun shadow warmup never pollutes live warmupEconomics", func(t *testing.T) {
		s8IsolateProxy(t)
		warmupEconomics.Reset()
		t.Cleanup(func() { warmupEconomics.Reset() })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			writeModelContent(w, "Short dry-run draft.")
		}))
		defer srv.Close()

		prof := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m", TokenEncoding: "estimate", CompilerInputUSDPer1M: 1, CompilerOutputUSDPer1M: 2}
		cfg := Config{ActiveProfile: "p", Profiles: map[string]Profile{"p": prof}}
		text := strings.Repeat("Long operational prompt used during dry-run observation mode across gateways. ", 3)
		d, _ := composeDialect(defaultDialectName, nil, text)

		shadowWarmupPending.Add(1)
		runShadowWarmupContext(context.Background(), shadowWarmupJob{
			protocol: "openai",
			role:     "system",
			text:     text,
			profile:  prof,
			cfg:      &cfg,
			dialect:  d,
			cacheKey: makeCacheKey(d, prof, text),
			dryRun:   true,
		})

		snap := warmupEconomics.Snapshot()
		if snap["attempted"].(uint64) != 0 || snap["succeeded"].(uint64) != 0 || snap["total_cost_usd"].(float64) != 0 {
			t.Fatalf("dry-run warmup polluted live warmupEconomics: %+v", snap)
		}
	})

	t.Run("instant async_revalidate bypasses WarmupUserMinHits and full compile-cost gate", func(t *testing.T) {
		s8IsolateProxy(t)

		var valCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				valCalls.Add(1)
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			t.Errorf("unexpected compile generation call during revalidation-only")
			writeModelContent(w, "unexpected")
		}))
		defer srv.Close()

		// Intentionally expensive compiler vs cheap consumer (would fail full compile-cost admission gate!)
		// AND role="user" with WarmupUserMinHits=3 (would fail first-seen frequency gate!).
		prof := Profile{
			Name:                   "p",
			APIKey:                 "k",
			BaseURL:                srv.URL,
			Model:                  "m",
			TokenEncoding:          "estimate",
			StrategyPreset:         StrategyPresetInstant,
			CompilerInputUSDPer1M:  50.0,
			CompilerOutputUSDPer1M: 100.0,
			ConsumerInputUSDPer1M:  0.10,
		}
		cfg := Config{ActiveProfile: "p", Profiles: map[string]Profile{"p": prof}}
		proxyPolicyMu.Lock()
		oldAsync := proxyAsyncWarmup
		oldLocal := proxyLocalFastPath
		oldMinHits := proxyWarmupUserMinHits
		oldValTTL := proxyValidationCacheTTL
		proxyAsyncWarmup = true
		proxyLocalFastPath = false
		proxyWarmupUserMinHits = 3
		proxyValidationCacheTTL = 5 * time.Minute
		proxyPolicyMu.Unlock()
		t.Cleanup(func() {
			proxyPolicyMu.Lock()
			proxyAsyncWarmup = oldAsync
			proxyLocalFastPath = oldLocal
			proxyWarmupUserMinHits = oldMinHits
			proxyValidationCacheTTL = oldValTTL
			proxyPolicyMu.Unlock()
		})

		userPrompt := strings.Repeat("Summarize all incident response procedures and escalation paths for database failover events. ", 4)
		d, _ := composeDialect(defaultDialectName, nil, userPrompt)
		ck := makeCacheKey(d, prof, userPrompt)
		cacheMutex.Lock()
		setDiskCacheEntryLocked(ck, CacheEntry{Compiled: "Summarize DB failover incident response & escalation.", Model: prof.Model, Mode: d.Name, LastAccess: time.Now().Unix()})
		cacheMutex.Unlock()

		res, _, done := prepareAndFastTranslateMessageBlock(context.Background(), "openai", "user", userPrompt, prof, getDialect(defaultDialectName), nil, nil, &cfg, false, false, 0)
		drainShadowWarmup(3 * time.Second)
		if !done || res.strategy != "async_revalidate" {
			t.Fatalf("expected async_revalidate on already-cached user entry, got done=%v strategy=%q reason=%q", done, res.strategy, res.reason)
		}
		if valCalls.Load() != 1 {
			t.Fatalf("expected 1 background revalidation call bypassing first-seen/compile-cost gate, got %d", valCalls.Load())
		}
	})
}

// ==================== S8-10: Request Validation Headers Propagated on Failover ====================

func TestS8_10_RequestValidationHeadersPropagatedOnFailover(t *testing.T) {
	s8IsolateProxy(t)

	proxyPolicyMu.Lock()
	oldAsync := proxyAsyncWarmup
	oldLocal := proxyLocalFastPath
	oldSkipNonProse := proxySkipNonProse
	proxyAsyncWarmup = false
	proxyLocalFastPath = false
	proxySkipNonProse = false
	proxyPolicyMu.Unlock()
	t.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyAsyncWarmup = oldAsync
		proxyLocalFastPath = oldLocal
		proxySkipNonProse = oldSkipNonProse
		proxyPolicyMu.Unlock()
	})

	var fbGenCalls, fbCompareCalls, customReaderCalls, customAudCalls atomic.Int32
	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			fbCompareCalls.Add(1)
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		fbGenCalls.Add(1)
		writeModelContent(w, "Verify sig before deploy.")
	}))
	defer fbSrv.Close()

	readerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customReaderCalls.Add(1)
		writeModelContent(w, `{"schema_version":1,"entities":["sig"],"relations":[{"subject":"deployer","relation":"verify","object":"sig","conditions":[],"scope":"","modality":"fact","negated":false,"quantities":[],"evidence":"Verify sig before deploy."}],"ambiguities":[]}`)
	}))
	defer readerSrv.Close()

	audSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customAudCalls.Add(1)
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer audSrv.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`))
	}))
	defer upstreamSrv.Close()

	primary := Profile{
		Name:            "primary",
		APIKey:          "k-pri",
		BaseURL:         "https://primary.invalid/v1",
		Model:           "m-pri",
		ValidationMode:  "compare",
		FallbackProfile: "backup",
		UpstreamOpenAI:  upstreamSrv.URL + "/v1",
		TokenEncoding:   "estimate",
	}
	backup := Profile{
		Name:           "backup",
		APIKey:         "k-fb",
		BaseURL:        fbSrv.URL,
		Model:          "m-fb",
		ValidationMode: "compare",
		TokenEncoding:  "estimate",
	}
	cfg := Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary":       primary,
			"backup":        backup,
			"custom-reader": {Name: "custom-reader", APIKey: "k-r", BaseURL: readerSrv.URL, Model: "m-r"},
			"custom-aud":    {Name: "custom-aud", APIKey: "k-a", BaseURL: audSrv.URL, Model: "m-a"},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	// Open primary CB so request fails over to backup.
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailureWithReasonTarget(compilerCBTargetKey(primary), "primary down")
	fallbackCompilerCB = newCircuitBreaker(3, time.Minute)

	mux := newServerMux()
	prompt := strings.Repeat("Always verify cryptographic signatures before deploying release builds to production environments. ", 3)
	body, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "system", "content": prompt}, map[string]any{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer up-key")
	req.Header.Set("X-Babel-Validation-Mode", "blind")
	req.Header.Set("X-Babel-Reader-Profile", "custom-reader")
	req.Header.Set("X-Babel-Audit-Profile", "custom-aud")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("failover request failed: %d %s", rec.Code, rec.Body.String())
	}
	if fbGenCalls.Load() != 1 || fbCompareCalls.Load() != 0 || customReaderCalls.Load() != 1 || customAudCalls.Load() != 1 {
		t.Fatalf("expected failover to honor blind + custom-reader + custom-aud, got fbGen=%d fbCompare=%d reader=%d aud=%d",
			fbGenCalls.Load(), fbCompareCalls.Load(), customReaderCalls.Load(), customAudCalls.Load())
	}
}

// ==================== S8-11: shadowWarmupPQ.Enqueue Non-Destructive Pre-Check ====================

func TestS8_11_ShadowWarmupPQEnqueueNonDestructivePreCheck(t *testing.T) {
	q := newShadowWarmupPriorityQueue(4, 1000)

	// Seed 1 prio-0 (600B) + 2 prio-2 (150B each) = 3 items, 900B.
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "sys-1", role: "system", reservedBytes: 600}); !ok || len(ev) != 0 {
		t.Fatalf("seed sys-1 failed: ok=%v ev=%d", ok, len(ev))
	}
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "usr-1", role: "user", reservedBytes: 150}); !ok || len(ev) != 0 {
		t.Fatalf("seed usr-1 failed: ok=%v ev=%d", ok, len(ev))
	}
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "usr-2", role: "user", reservedBytes: 150}); !ok || len(ev) != 0 {
		t.Fatalf("seed usr-2 failed: ok=%v ev=%d", ok, len(ev))
	}

	// 1. Unfittable job exceeding maxBytes - prio0Bytes (500B: 600+500 > 1000) MUST NOT evict usr-1 or usr-2.
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "sys-too-big", role: "system", reservedBytes: 500}); ok || len(ev) != 0 {
		t.Fatalf("expected non-destructive reject (false, nil), got ok=%v evicted=%d", ok, len(ev))
	}
	total, high, _, low, qBytes := q.Depth()
	if total != 3 || high != 1 || low != 2 || qBytes != 900 {
		t.Fatalf("unfittable enqueue corrupted queue state: total=%d high=%d low=%d bytes=%d", total, high, low, qBytes)
	}

	// 2. Unfittable job exceeding maxBytes outright (1200B > 1000) MUST NOT evict anything.
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "sys-giant", role: "system", reservedBytes: 1200}); ok || len(ev) != 0 {
		t.Fatalf("expected non-destructive reject for >maxBytes, got ok=%v evicted=%d", ok, len(ev))
	}
	total, high, _, low, qBytes = q.Depth()
	if total != 3 || high != 1 || low != 2 || qBytes != 900 {
		t.Fatalf("giant enqueue corrupted queue state: total=%d high=%d low=%d bytes=%d", total, high, low, qBytes)
	}

	// 3. Fittable high-priority job (300B: fits once both 150B user jobs are shed -> 600+300=900 <= 1000) succeeds.
	if ok, ev := q.Enqueue(shadowWarmupJob{cacheKey: "sys-fit", role: "system", reservedBytes: 300}); !ok || len(ev) != 2 {
		t.Fatalf("expected fittable prio-0 job to shed 2 low jobs and succeed, got ok=%v evicted=%d", ok, len(ev))
	}
	total, high, _, low, qBytes = q.Depth()
	if total != 2 || high != 2 || low != 0 || qBytes != 900 {
		t.Fatalf("unexpected post-shed queue state: total=%d high=%d low=%d bytes=%d", total, high, low, qBytes)
	}
}

// ==================== S8-12: Passthrough Scanner Edge-Case Parity ====================

func TestS8_12_PassthroughScannerEdgeCaseParity(t *testing.T) {
	// Direct blankness unit assertions for \f, \u3000, \u00a0 (escaped & raw UTF-8).
	for _, tok := range []string{
		`""`,
		`"   \t\r\n\f  "`,
		`"\f"`,
		`"\u3000"`,
		`"\u00a0"`,
		"\"\u3000\u00a0 \"",
	} {
		if !jsonStringTokenIsBlank([]byte(tok)) {
			t.Fatalf("expected jsonStringTokenIsBlank(%q) == true", tok)
		}
	}
	for _, tok := range []string{
		`"a"`,
		`"\f a"`,
		"\"\u3000中文\"",
	} {
		if jsonStringTokenIsBlank([]byte(tok)) {
			t.Fatalf("expected jsonStringTokenIsBlank(%q) == false", tok)
		}
	}

	cases := []struct {
		name  string
		proto string
		kind  protocol.Kind
		path  string
		raw   string
	}{
		{
			name:  "openai form-feed blank",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: `{"model":"gpt-4o","messages":[{"role":"user","content":"\f"}]}`,
		},
		{
			name:  "openai raw ideographic space blank",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: "{\"model\":\"gpt-4o\",\"messages\":[{\"role\":\"user\",\"content\":\"\u3000\u00a0\"}]}",
		},
		{
			name:  "openai duplicate role assistant then user",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: `{"model":"gpt-4o","messages":[{"role":"assistant","content":"hi","role":"user"}]}`,
		},
		{
			name:  "openai duplicate role user then assistant must not leak",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: `{"model":"gpt-4o","messages":[{"role":"user","content":"secret","role":"assistant"}]}`,
		},
		{
			name:  "openai duplicate content last key wins",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: `{"model":"gpt-4o","messages":[{"role":"user","content":"first","content":"second"}]}`,
		},
		{
			name:  "openai role overwritten by non-string",
			proto: "openai", kind: protocol.KindOpenAI, path: "/v1/chat/completions",
			raw: `{"model":"gpt-4o","messages":[{"role":"user","role":123,"content":"hi"}]}`,
		},
		{
			name:  "responses duplicate role and type",
			proto: "openai", kind: protocol.KindResponses, path: "/v1/responses",
			raw: `{"model":"o3","input":[{"type":"message","role":"user","content":"secret","role":"assistant"},{"type":"message","type":123,"role":"user","content":"kept"}]}`,
		},
		{
			name:  "gemini thought true then false resets thought flag",
			proto: "gemini", kind: protocol.KindGemini, path: "/v1beta/models/gemini-2.5-pro:generateContent",
			raw: `{"contents":[{"role":"user","parts":[{"thought":true,"thought":false,"text":"hi"}]}]}`,
		},
		{
			name:  "gemini role overwritten by non-string treated as user",
			proto: "gemini", kind: protocol.KindGemini, path: "/v1beta/models/gemini-2.5-pro:generateContent",
			raw: `{"contents":[{"role":"model","role":123,"parts":[{"text":"visible"}]}]}`,
		},
		{
			name:  "anthropic messages before system preserves system-first order",
			proto: "anthropic", kind: protocol.KindAnthropic, path: "/v1/messages",
			raw: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"system":"sys-rules"}`,
		},
		{
			name:  "anthropic duplicate role user then assistant must not leak",
			proto: "anthropic", kind: protocol.KindAnthropic, path: "/v1/messages",
			raw: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"secret","role":"assistant"}]}`,
		},
		{
			name:  "anthropic tool_result overwritten by text block",
			proto: "anthropic", kind: protocol.KindAnthropic, path: "/v1/messages",
			raw: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":[{"type":"tool_result","content":"ignored-tool","type":"text","text":"final-text"}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			decoded, err := decodeProxyPayload(raw)
			if err != nil {
				t.Fatalf("decodeProxyPayload failed: %v", err)
			}
			wantRole, wantSnap := extractProxyPromptSnapshot(tc.proto, decoded)
			got, ok := inspectPassthroughPayload(context.Background(), raw, tc.proto, tc.kind, tc.path, "o200k_base")
			if !ok {
				t.Fatalf("inspectPassthroughPayload returned ok=false")
			}
			if got.snapRole != wantRole || got.snapText != wantSnap {
				t.Fatalf("parity mismatch:\n got:  role=%q text=%q\n want: role=%q text=%q",
					got.snapRole, got.snapText, wantRole, wantSnap)
			}
		})
	}
}
