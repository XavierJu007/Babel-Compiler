package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupRuntimeBenchServer(b *testing.B, preset string) (*http.ServeMux, func()) {
	mux, _, cleanup := setupRuntimeBenchServerWithUpstream(b, preset, nil, nil)
	return mux, cleanup
}

func setupRuntimeBenchServerWithUpstream(b *testing.B, preset string, captureOn *atomic.Bool, captured *atomic.Value) (*http.ServeMux, string, func()) {
	b.Helper()
	tmpDir := b.TempDir()
	proxyPolicyMu.Lock()
	oldTTL := proxyValidationCacheTTL
	oldAsync := proxyAsyncWarmup
	oldLocal := proxyLocalFastPath
	oldMode := proxyMode
	oldDomains := append([]string(nil), proxyDefaultDomains...)
	proxyPolicyMu.Unlock()

	b.Cleanup(func() {
		proxyPolicyMu.Lock()
		proxyValidationCacheTTL = oldTTL
		proxyAsyncWarmup = oldAsync
		proxyLocalFastPath = oldLocal
		proxyMode = oldMode
		proxyDefaultDomains = oldDomains
		proxyPolicyMu.Unlock()
		cacheMutex.Lock()
		clear(diskCache)
		cacheMutex.Unlock()
		validationCache.Reset()
		resetToolResultMemoCache()
		resetAllTelemetryState()
		resetPerfMetrics()
		warmupEconomics.Reset()
	})

	runtimeHomeOverrideForBench(b, tmpDir)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if captureOn != nil && captureOn.Load() && captured != nil {
			bodyBytes, _ := io.ReadAll(r.Body)
			captured.Store(string(bodyBytes))
		} else {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100}}`))
	}))

	prof := Profile{
		Name:              "bench",
		StrategyPreset:    preset,
		TokenEncoding:     "o200k_base",
		UpstreamOpenAI:    upstreamSrv.URL + "/v1",
		UpstreamAnthropic: upstreamSrv.URL,
		UpstreamGemini:    upstreamSrv.URL,
	}
	if err := writeConfigFile(Config{
		ActiveProfile: "bench",
		Profiles:      map[string]Profile{"bench": prof},
	}); err != nil {
		b.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(preset)
	proxyPolicyMu.Lock()
	proxyMode = "active"
	proxyValidationCacheTTL = 10 * time.Minute
	proxyPolicyMu.Unlock()
	mux := newServerMux()
	cleanup := func() {
		drainShadowWarmup(2 * time.Second)
		upstreamSrv.Close()
	}
	return mux, upstreamSrv.URL, cleanup
}

func runtimeHomeOverrideForBench(b *testing.B, dir string) string {
	b.Helper()
	b.Setenv("HOME", dir)
	b.Setenv("BABEL_CONFIG_DIR", dir)
	b.Setenv("BABEL_STATE_DIR", dir)
	resetAllTelemetryState()
	resetPerfMetrics()
	return dir
}

func buildRuntimeOpenAIPayload(targetBytes int, noisy bool) []byte {
	unit := "Keep strict operational correctness, preserve identifiers, and format output concisely.\n\n"
	if noisy {
		unit = "Please be advised that you must preserve identifiers strictly.    \n\n\n"
	}
	sys := strings.Repeat(unit, max(1, targetBytes/(len(unit)*2)))
	var msgs []map[string]any
	msgs = append(msgs, map[string]any{"role": "system", "content": sys})
	remaining := targetBytes - len(sys)
	turn := 0
	for remaining > 1024 {
		chunk := strings.Repeat("log line entry with preserved path services/main.go:42\n", 16)
		msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("c%d", turn), "content": chunk})
		remaining -= len(chunk)
		turn++
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "proceed"})
	raw, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": msgs,
	})
	return raw
}

func BenchmarkRuntime_PayloadSizes(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer func() {
		b.StopTimer()
		cleanup()
	}()

	for _, tc := range []struct {
		name  string
		bytes int
	}{
		{"2KB", 2 * 1024},
		{"32KB", 32 * 1024},
		{"256KB", 256 * 1024},
	} {
		raw := buildRuntimeOpenAIPayload(tc.bytes, true)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer k")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d", rec.Code)
				}
			}
		})
	}
}

func BenchmarkRuntime_StrategiesAndConcurrency(b *testing.B) {
	raw := buildRuntimeOpenAIPayload(16*1024, false)
	for _, tc := range []struct {
		name   string
		preset string
		bypass bool
	}{
		{"bypass", StrategyPresetLocalOnly, true},
		{"local_only", StrategyPresetLocalOnly, false},
		{"instant_cold", StrategyPresetInstant, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			mux, cleanup := setupRuntimeBenchServer(b, tc.preset)
			defer func() {
				b.StopTimer()
				cleanup()
			}()
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer k")
					if tc.bypass {
						req.Header.Set("X-Babel-Bypass", "1")
					}
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						b.Fatalf("status=%d", rec.Code)
					}
				}
			})
		})
	}
}

func BenchmarkRuntime_SSE1000Deltas(b *testing.B) {
	var payload bytes.Buffer
	delta := "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk\"}}]}\n\n"
	for i := 0; i < 1000; i++ {
		payload.WriteString(delta)
	}
	payload.WriteString("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100}}\n\ndata: [DONE]\n\n")
	raw := payload.Bytes()

	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for i := 0; i < b.N; i++ {
		s := newOpenAISSEUsageSampler()
		s.Write(raw)
		if !s.IsComplete() || s.Tokens() != 100 || s.DecodeCount() != 1 {
			b.Fatalf("unexpected sampler result: complete=%v tok=%d decodes=%d", s.IsComplete(), s.Tokens(), s.DecodeCount())
		}
	}
}

func BenchmarkRuntime_DashboardPollWith304(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer cleanup()

	rec0 := httptest.NewRecorder()
	mux.ServeHTTP(rec0, httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil))
	etag := rec0.Header().Get("ETag")

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			b.Fatalf("status=%d want 304", rec.Code)
		}
	}
}


func BenchmarkProxyPassthrough_100KB(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer func() {
		b.StopTimer()
		cleanup()
	}()
	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: func(s string) *string { return &s }("passthrough")})
	raw := buildRuntimeOpenAIPayload(100*1024, false)
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d", rec.Code)
		}
	}
	b.StopTimer()
}

func BenchmarkProxyPassthrough_2MB(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer func() {
		b.StopTimer()
		cleanup()
	}()
	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: func(s string) *string { return &s }("passthrough")})
	raw := buildRuntimeOpenAIPayload(2*1024*1024, false)
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d", rec.Code)
		}
	}
	b.StopTimer()
}

func BenchmarkProxyLargePayloads_Matrix(b *testing.B) {
	for _, sizeKB := range []int{256, 512, 1024, 2048} {
		raw := buildRuntimeOpenAIPayload(sizeKB*1024, false)
		for _, modeName := range []string{"direct", "bypass", "passthrough", "local_only"} {
			b.Run(fmt.Sprintf("%dKB/%s", sizeKB, modeName), func(b *testing.B) {
				mux, upURL, cleanup := setupRuntimeBenchServerWithUpstream(b, StrategyPresetLocalOnly, nil, nil)
				defer func() {
					b.StopTimer()
					cleanup()
				}()
				if modeName == "passthrough" {
					_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: func(s string) *string { return &s }("passthrough")})
				}
				b.ReportAllocs()
				b.SetBytes(int64(len(raw)))
				b.ResetTimer()
				if modeName == "direct" {
					client := newProxyForwardHTTPClient()
					for i := 0; i < b.N; i++ {
						req, _ := http.NewRequest(http.MethodPost, upURL+"/v1/chat/completions", bytes.NewReader(raw))
						req.Header.Set("Content-Type", "application/json")
						resp, err := client.Do(req)
						if err != nil {
							b.Fatalf("direct err=%v", err)
						}
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						if resp.StatusCode != http.StatusOK {
							b.Fatalf("status=%d", resp.StatusCode)
						}
					}
					b.StopTimer()
					return
				}
				for i := 0; i < b.N; i++ {
					req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer bench-key")
					if modeName == "bypass" {
						req.Header.Set("X-Babel-Bypass", "1")
					}
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						b.Fatalf("status=%d", rec.Code)
					}
				}
				b.StopTimer()
			})
		}
	}
}

func BenchmarkRepeatedMCPTools_80(b *testing.B) {
	var captureOn atomic.Bool
	var captured atomic.Value
	captureOn.Store(true)
	mux, _, cleanup := setupRuntimeBenchServerWithUpstream(b, StrategyPresetLocalOnly, &captureOn, &captured)
	defer func() {
		b.StopTimer()
		cleanup()
	}()
	raw, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o-mini",
		"tools":    buildTestMCPTools(80),
		"messages": []any{map[string]any{"role": "user", "content": "check status"}},
	})
	// Prime artifact cache and assert 2nd turn hits toolSchemaArtifactCache and strips boilerplate.
	for step := 0; step < 2; step++ {
		warmReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		warmReq.Header.Set("Content-Type", "application/json")
		warmReq.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, warmReq)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "adopted" {
			b.Fatalf("warmup %d status=%d babelStatus=%q", step, rec.Code, rec.Header().Get("X-Babel-Status"))
		}
	}
	if perfMetrics.toolSchemaArtifactHits.Load() < 1 {
		b.Fatalf("expected toolSchemaArtifactHits >= 1 during warmup")
	}
	if body, _ := captured.Load().(string); body == "" || strings.Contains(body, `"examples":[]`) {
		b.Fatalf("expected pruned tools without empty examples in upstream body")
	}
	captureOn.Store(false)

	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d", rec.Code)
		}
	}
	b.StopTimer()
}

func BenchmarkProxyWarmCacheHit(b *testing.B) {
	var captureOn atomic.Bool
	var captured atomic.Value
	captureOn.Store(true)
	mux, upURL, cleanup := setupRuntimeBenchServerWithUpstream(b, StrategyPresetBalanced, &captureOn, &captured)
	defer func() {
		b.StopTimer()
		cleanup()
	}()
	_ = updateProxyPolicy(proxyPolicyPatch{AsyncWarmup: func(v bool) *bool { return &v }(false)})

	cfg := loadConfig()
	prof := cfg.Profiles[cfg.ActiveProfile]
	prof.BaseURL = "https://comp.example.com/v1/chat/completions"
	prof.APIKey = "ck"
	prof.Model = "deepseek-chat"
	prof.ValidationMode = "compare"
	prof.UpstreamOpenAI = upURL + "/v1"
	if err := writeConfigFile(Config{
		ActiveProfile: prof.Name,
		Profiles:      map[string]Profile{prof.Name: prof},
	}); err != nil {
		b.Fatalf("writeConfigFile: %v", err)
	}

	sysPrompt := strings.Repeat("Please make sure to carefully follow every single architectural formatting guideline cleanly. ", 8)
	cand := "Follow all architectural formatting guidelines."
	blockDialect, err := composeDialect(defaultDialectName, snapshotProxyPolicy().DefaultDomains, sysPrompt)
	if err != nil {
		b.Fatalf("composeDialect: %v", err)
	}
	ck := makeCacheKey(blockDialect, prof, sysPrompt)
	cacheMutex.Lock()
	diskCache[ck] = CacheEntry{Compiled: cand, Model: prof.Model, LastAccess: time.Now().Unix()}
	cacheMutex.Unlock()
	valKey := makeValidationCacheKey(CompileReq{Text: sysPrompt}, prof.ValidationMode, prof, prof, cand)
	validationCache.Put(valKey, newValidation("passed", "compare", ""), 10*time.Minute)

	raw, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": []any{map[string]any{"role": "system", "content": sysPrompt}, map[string]any{"role": "user", "content": "ok"}},
	})
	for step := 0; step < 2; step++ {
		warmReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		warmReq.Header.Set("Content-Type", "application/json")
		warmReq.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, warmReq)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "adopted" {
			b.Fatalf("warmup %d status=%d babelStatus=%q", step, rec.Code, rec.Header().Get("X-Babel-Status"))
		}
	}
	if perfMetrics.verifiedArtifactHits.Load() < 1 {
		b.Fatalf("expected verifiedArtifactHits >= 1 during warmup, got misses=%d hits=%d",
			perfMetrics.verifiedArtifactMisses.Load(), perfMetrics.verifiedArtifactHits.Load())
	}
	if body, _ := captured.Load().(string); !strings.Contains(body, cand) || strings.Contains(body, sysPrompt) {
		b.Fatalf("expected warm cache hit to forward compiled candidate, got %s", body)
	}
	captureOn.Store(false)

	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d", rec.Code)
		}
	}
	b.StopTimer()
}

func BenchmarkDashboardWhileProxying(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer func() {
		b.StopTimer()
		cleanup()
	}()
	raw := buildRuntimeOpenAIPayload(32*1024, true)
	stopPoll := make(chan struct{})
	pollDone := make(chan struct{})
	var pollerOnce atomic.Bool
	go func() {
		defer close(pollDone)
		var etag string
		for {
			select {
			case <-stopPoll:
				return
			default:
				dReq := httptest.NewRequest(http.MethodGet, "/api/ledger?range=24h", nil)
				if etag != "" {
					dReq.Header.Set("If-None-Match", etag)
				}
				dRec := httptest.NewRecorder()
				mux.ServeHTTP(dRec, dReq)
				if e := dRec.Header().Get("ETag"); e != "" {
					etag = e
				}
				pollerOnce.Store(true)
			}
		}
	}()
	stopPoller := func() {
		select {
		case <-stopPoll:
		default:
			close(stopPoll)
		}
		<-pollDone
	}
	b.Cleanup(stopPoller)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer bench-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("proxy status=%d", rec.Code)
		}
	}
	b.StopTimer()
	stopPoller()
}

func BenchmarkAgentConversation_100Turns(b *testing.B) {
	mux, cleanup := setupRuntimeBenchServer(b, StrategyPresetLocalOnly)
	defer func() {
		b.StopTimer()
		cleanup()
	}()

	tools := buildTestMCPTools(80)
	sysPrompt := strings.Repeat("Please follow these detailed workspace rules and preserve identifiers cleanly.   \n\n\n", 12)
	turns := make([][]byte, 100)
	msgs := []any{map[string]any{"role": "system", "content": sysPrompt}}
	for tIdx := 0; tIdx < 100; tIdx++ {
		msgs = append(msgs,
			map[string]any{"role": "user", "content": fmt.Sprintf("Run check step %d", tIdx)},
			map[string]any{"role": "assistant", "content": "Executing"},
			map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("tc-%d", tIdx), "content": "{\n  \"status\":   \"ok\",\n  \"step\":   " + fmt.Sprintf("%d", tIdx) + ",\n  \"detail\":   \"" + strings.Repeat("x", 200) + "\"\n}"},
		)
		raw, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o-mini",
			"tools":    tools,
			"messages": msgs,
		})
		turns[tIdx] = raw
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for tIdx := 0; tIdx < 100; tIdx++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(turns[tIdx]))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer bench-key")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("turn %d status=%d", tIdx, rec.Code)
			}
		}
	}
	b.StopTimer()
}
