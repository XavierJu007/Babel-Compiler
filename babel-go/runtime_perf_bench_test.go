package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupRuntimeBenchServer(b *testing.B, preset string) (*http.ServeMux, func()) {
	b.Helper()
	// Quiet logging / isolate config to temp dir
	tmpDir := b.TempDir()
	oldHome := runtimeHomeOverrideForBench(b, tmpDir)
	_ = oldHome

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	mux := newServerMux()
	cleanup := func() {
		drainShadowWarmup(2 * time.Second)
		upstreamSrv.Close()
	}
	return mux, cleanup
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
	defer cleanup()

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
			defer cleanup()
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
