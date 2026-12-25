package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMatchModelGlob(t *testing.T) {
	cases := []struct {
		pattern string
		model   string
		want    bool
	}{
		{"*", "claude-sonnet-4", true},
		{"*", "", true},
		{"", "", false},
		{"", "gpt-5", false},
		{"claude-*", "claude-sonnet-4", true},
		{"claude-*", "CLAUDE-3-7-SONNET", true},
		{"CLAUDE-*", "claude-haiku", true},
		{"claude-*", "gpt-5", false},
		{"gpt-5*", "gpt-5", true},
		{"gpt-5*", "gpt-5-mini", true},
		{"gpt-4?", "gpt-4o", true},
		{"gpt-4?", "gpt-4o-mini", false},
		{"anthropic/claude-*", "anthropic/claude-sonnet-4", true},
		{"*sonnet*", "us.anthropic.claude-sonnet-4-v1", true},
		{"qwen?.*-coder", "qwen2.5-coder", true},
		{"模型-?", "模型-甲", true},
		{"模型-?", "模型-甲乙", false},
		{"a*b*c", "axxxbyyyc", true},
		{"a*b*c", "axxxbyyyd", false},
	}
	for _, tc := range cases {
		if got := matchModelGlob(tc.pattern, tc.model); got != tc.want {
			t.Errorf("matchModelGlob(%q, %q) = %v, want %v", tc.pattern, tc.model, got, tc.want)
		}
	}

	// Non-backtracking DoS check: pathological repeated '*' must finish rapidly.
	start := time.Now()
	evilPat := strings.Repeat("a*", 25) + "b"
	evilInput := strings.Repeat("a", 5000)
	if matchModelGlob(evilPat, evilInput) {
		t.Fatal("expected mismatch for pathological glob")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("matchModelGlob took too long on pathological input: %v", elapsed)
	}
}

func TestResolveUpstreamCandidatesPriorityAndProtocols(t *testing.T) {
	isolateProxyState(t)

	prof := Profile{
		Name:              "default",
		UpstreamOpenAI:    "https://api.openai.com/v1",
		UpstreamAnthropic: "https://api.anthropic.com",
		UpstreamGemini:    "https://generativelanguage.googleapis.com",
		UpstreamRoutes: []UpstreamRoute{
			{
				ID:           "disabled-claude",
				Name:         "Disabled Claude",
				Protocol:     "anthropic",
				ModelPattern: "claude-*",
				Primary:      UpstreamRouteTarget{URL: "https://disabled.example.com"},
				Enabled:      false,
			},
			{
				ID:           "claude-ha",
				Name:         "Claude HA",
				Protocol:     "anthropic",
				ModelPattern: "claude-*",
				Primary:      UpstreamRouteTarget{URL: "https://primary.anthropic.example"},
				Fallbacks: []UpstreamRouteTarget{
					{URL: "https://fallback1.anthropic.example"},
					{URL: "https://fallback2.anthropic.example"},
				},
				Enabled: true,
			},
			{
				ID:           "responses-only",
				Name:         "Codex Responses",
				Protocol:     "responses",
				ModelPattern: "codex-*",
				Primary:      UpstreamRouteTarget{URL: "https://responses.example/v1"},
				Enabled:      true,
			},
			{
				ID:           "openai-shared",
				Name:         "OpenAI Shared",
				Protocol:     "openai",
				ModelPattern: "gpt-5*",
				Primary:      UpstreamRouteTarget{URL: "https://openai-route.example/v1"},
				Enabled:      true,
			},
			{
				ID:           "wildcard-route",
				Name:         "",
				Protocol:     "*",
				ModelPattern: "qwen*",
				Primary:      UpstreamRouteTarget{URL: "https://qwen.example/v1"},
				Enabled:      true,
			},
		},
	}

	// Priority 1: X-Upstream-BaseURL header wins over routes.
	hdrReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	hdrReq.Header.Set("X-Upstream-BaseURL", "https://override.example")
	cands, rName := resolveUpstreamCandidates(hdrReq, "anthropic", "claude-sonnet-4", prof)
	if rName != "header_override" || len(cands) != 1 || cands[0].URL != "https://override.example" {
		t.Fatalf("Priority 1 header override failed: route=%q cands=%+v", rName, cands)
	}

	// Priority 1 in LAN mode without opt-in must NOT honor X-Upstream-BaseURL.
	lanReq := hdrReq.WithContext(context.WithValue(hdrReq.Context(), lanModeCtxKey, true))
	cands, rName = resolveUpstreamCandidates(lanReq, "anthropic", "claude-sonnet-4", prof)
	if rName != "Claude HA" || len(cands) != 3 {
		t.Fatalf("LAN mode should skip disallowed X-Upstream-BaseURL and match route: route=%q cands=%+v", rName, cands)
	}

	// Priority 2: skips disabled route, returns primary + fallbacks in order.
	cands, rName = resolveUpstreamCandidates(nil, "anthropic", "claude-sonnet-4", prof)
	if rName != "Claude HA" || len(cands) != 3 ||
		cands[0].URL != "https://primary.anthropic.example" || cands[0].Role != "primary" ||
		cands[1].URL != "https://fallback1.anthropic.example" || cands[1].Role != "fallback" ||
		cands[2].URL != "https://fallback2.anthropic.example" || cands[2].Role != "fallback" {
		t.Fatalf("unexpected anthropic candidates: route=%q cands=%+v", rName, cands)
	}

	// "responses" matches both "responses" route and "openai" route; "openai" does NOT match "responses" route.
	cands, rName = resolveUpstreamCandidates(nil, "responses", "codex-mini", prof)
	if rName != "Codex Responses" || len(cands) != 1 {
		t.Fatalf("responses should match responses route: route=%q cands=%+v", rName, cands)
	}
	cands, rName = resolveUpstreamCandidates(nil, "openai", "codex-mini", prof)
	if rName != "default" || len(cands) != 1 || cands[0].URL != "https://api.openai.com/v1" {
		t.Fatalf("openai should NOT match responses-only route: route=%q cands=%+v", rName, cands)
	}
	cands, rName = resolveUpstreamCandidates(nil, "responses", "gpt-5-turbo", prof)
	if rName != "OpenAI Shared" || len(cands) != 1 || cands[0].URL != "https://openai-route.example/v1" {
		t.Fatalf("responses should match openai route: route=%q cands=%+v", rName, cands)
	}

	// Wildcard protocol + fallback to ID when Name is empty.
	cands, rName = resolveUpstreamCandidates(nil, "gemini", "qwen2.5-coder", prof)
	if rName != "wildcard-route" || len(cands) != 1 {
		t.Fatalf("wildcard route should match and fall back to ID: route=%q cands=%+v", rName, cands)
	}

	// Priority 3: legacy default upstream when no route matches.
	cands, rName = resolveUpstreamCandidates(nil, "gemini", "gemini-2.5-pro", prof)
	if rName != "default" || len(cands) != 1 || cands[0].URL != "https://generativelanguage.googleapis.com" {
		t.Fatalf("expected legacy gemini default: route=%q cands=%+v", rName, cands)
	}
}

func TestProxyRoutePreFirstByteFailoverStatuses(t *testing.T) {
	retryableStatuses := []int{
		http.StatusTooManyRequests,    // 429
		http.StatusBadGateway,         // 502
		http.StatusServiceUnavailable, // 503
		529,                           // Anthropic Overloaded
	}
	for _, failStatus := range retryableStatuses {
		t.Run("status_"+http.StatusText(failStatus)+"_"+string(rune('0'+failStatus%10)), func(t *testing.T) {
			isolateProxyState(t)

			var primaryHits, fallbackHits atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(failStatus)
				_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			}))
			defer primary.Close()

			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"chatcmpl-fb","choices":[{"message":{"role":"assistant","content":"from-fallback"}}],"usage":{"prompt_tokens":12}}`))
			}))
			defer fallback.Close()

			cfg := Config{
				ActiveProfile: "default",
				Profiles: map[string]Profile{
					"default": {
						Name: "default",
						UpstreamRoutes: []UpstreamRoute{
							{
								ID:           "gpt-ha",
								Name:         "GPT-HA",
								Protocol:     "openai",
								ModelPattern: "gpt-5*",
								Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
								Fallbacks:    []UpstreamRouteTarget{{URL: fallback.URL + "/v1"}},
								Enabled:      true,
							},
						},
					},
				},
			}
			if err := writeConfigFile(cfg); err != nil {
				t.Fatal(err)
			}

			mux := newServerMux()
			reqBody := `{"model":"gpt-5-mini","messages":[{"role":"user","content":"hi"}]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-client-123")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 after failover from %d, got %d body=%s", failStatus, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "from-fallback") {
				t.Fatalf("expected fallback body, got %s", rec.Body.String())
			}
			if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
				t.Fatalf("hits primary=%d fallback=%d, want 1/1", primaryHits.Load(), fallbackHits.Load())
			}
			if got := rec.Header().Get("X-Babel-Upstream-Route"); got != "GPT-HA" {
				t.Fatalf("X-Babel-Upstream-Route = %q, want GPT-HA", got)
			}
			if got := rec.Header().Get("X-Babel-Upstream-Failovers"); got != "1" {
				t.Fatalf("X-Babel-Upstream-Failovers = %q, want 1", got)
			}

			// Verify ProxyLog + /api/logs carry route & failover telemetry.
			logsReq := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
			logsRec := httptest.NewRecorder()
			mux.ServeHTTP(logsRec, logsReq)
			var logsResp struct {
				Logs []ProxyLog `json:"logs"`
			}
			if err := json.Unmarshal(logsRec.Body.Bytes(), &logsResp); err != nil {
				t.Fatalf("decode /api/logs: %v", err)
			}
			if len(logsResp.Logs) == 0 {
				t.Fatal("expected at least 1 proxy log entry")
			}
			if logsResp.Logs[0].UpstreamRoute != "GPT-HA" || logsResp.Logs[0].UpstreamFailovers != 1 {
				t.Fatalf("log telemetry mismatch: route=%q failovers=%d", logsResp.Logs[0].UpstreamRoute, logsResp.Logs[0].UpstreamFailovers)
			}
		})
	}

	// Transport/connect error failover + multi-hop failover (2 hops).
	t.Run("transport_error_and_multihop", func(t *testing.T) {
		isolateProxyState(t)

		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close() // Guaranteed connection refused on loopback.

		var fb1Hits, fb2Hits atomic.Int32
		fb1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fb1Hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		}))
		defer fb1.Close()

		fb2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fb2Hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-fb2","choices":[{"message":{"role":"assistant","content":"from-fb2"}}]}`))
		}))
		defer fb2.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "multi-hop",
							Name:         "MultiHop",
							Protocol:     "openai",
							ModelPattern: "gpt-*",
							Primary:      UpstreamRouteTarget{URL: deadURL + "/v1"},
							Fallbacks: []UpstreamRouteTarget{
								{URL: fb1.URL + "/v1"},
								{URL: fb2.URL + "/v1"},
							},
							Enabled: true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"ping"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "from-fb2") {
			t.Fatalf("expected 200 from fb2, got %d body=%s", rec.Code, rec.Body.String())
		}
		if fb1Hits.Load() != 1 || fb2Hits.Load() != 1 {
			t.Fatalf("expected fb1=1 fb2=1, got %d/%d", fb1Hits.Load(), fb2Hits.Load())
		}
		if got := rec.Header().Get("X-Babel-Upstream-Failovers"); got != "2" {
			t.Fatalf("X-Babel-Upstream-Failovers = %q, want 2", got)
		}
	})

	// Non-retryable 400/401/500 must NOT retry fallback.
	for _, nonRetryStatus := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError} {
		t.Run("no_retry_on_non_retryable", func(t *testing.T) {
			isolateProxyState(t)

			var primaryHits, fbHits atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(nonRetryStatus)
				_, _ = w.Write([]byte(`{"error":{"message":"non-retryable"}}`))
			}))
			defer primary.Close()

			fb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fbHits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer fb.Close()

			cfg := Config{
				ActiveProfile: "default",
				Profiles: map[string]Profile{
					"default": {
						Name: "default",
						UpstreamRoutes: []UpstreamRoute{
							{
								ID:           "strict",
								Name:         "Strict",
								Protocol:     "openai",
								ModelPattern: "*",
								Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
								Fallbacks:    []UpstreamRouteTarget{{URL: fb.URL + "/v1"}},
								Enabled:      true,
							},
						},
					},
				},
			}
			if err := writeConfigFile(cfg); err != nil {
				t.Fatal(err)
			}

			mux := newServerMux()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-client")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != nonRetryStatus {
				t.Fatalf("expected status %d, got %d", nonRetryStatus, rec.Code)
			}
			if primaryHits.Load() != 1 || fbHits.Load() != 0 {
				t.Fatalf("non-retryable status %d triggered fallback: primary=%d fb=%d", nonRetryStatus, primaryHits.Load(), fbHits.Load())
			}
			if got := rec.Header().Get("X-Babel-Upstream-Failovers"); got != "" {
				t.Fatalf("expected no failovers header, got %q", got)
			}
		})
	}
}

func TestProxyRouteMidStreamNoRetry(t *testing.T) {
	isolateProxyState(t)

	var primaryHits, fallbackHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("hijack unsupported")
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack failed: %v", err)
			return
		}
		// Send HTTP 200 SSE header + first chunk via chunked transfer encoding, then drop abruptly mid-stream!
		_, _ = bufrw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
		chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
		_, _ = bufrw.WriteString(strings.ToLower(strings.TrimSpace(string([]byte{
			"0123456789abcdef"[len(chunk)>>4],
			"0123456789abcdef"[len(chunk)&0xf],
		}))) + "\r\n" + chunk + "\r\n")
		_ = bufrw.Flush()
		_ = conn.Close() // Abrupt EOF before terminating 0\r\n\r\n chunk!
	}))
	defer primary.Close()

	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer fallback.Close()

	cfg := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "stream-route",
						Name:         "StreamRoute",
						Protocol:     "openai",
						ModelPattern: "gpt-*",
						Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
						Fallbacks:    []UpstreamRouteTarget{{URL: fallback.URL + "/v1"}},
						Enabled:      true,
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"stream me"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-client")
	rec := httptest.NewRecorder()

	var panicedVal any
	func() {
		defer func() {
			panicedVal = recover()
		}()
		mux.ServeHTTP(rec, req)
	}()

	if panicedVal != http.ErrAbortHandler {
		t.Fatalf("expected http.ErrAbortHandler panic on mid-stream upstream drop, got %v", panicedVal)
	}
	if primaryHits.Load() != 1 {
		t.Fatalf("expected primaryHits=1, got %d", primaryHits.Load())
	}
	if fallbackHits.Load() != 0 {
		t.Fatalf("MID-STREAM RETRY VIOLATION: fallback was called %d times after first byte written", fallbackHits.Load())
	}
	if !strings.Contains(rec.Body.String(), "partial") {
		t.Fatalf("expected client to have received first SSE chunk, got %q", rec.Body.String())
	}
}

func TestProxyRouteModelRewriteJSONAndGeminiPath(t *testing.T) {
	t.Run("json_per_candidate_without_base_mutation", func(t *testing.T) {
		isolateProxyState(t)

		var mu sync.Mutex
		seenModels := make([]string, 0, 3)
		captureModel := func(r *http.Request) string {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			model, _ := m["model"].(string)
			mu.Lock()
			seenModels = append(seenModels, model)
			mu.Unlock()
			return model
		}

		pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captureModel(r)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer pSrv.Close()

		fb1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captureModel(r)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer fb1Srv.Close()

		fb2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captureModel(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}]}`))
		}))
		defer fb2Srv.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "claude-rewrite",
							Name:         "ClaudeRewrite",
							Protocol:     "anthropic",
							ModelPattern: "claude-*",
							Primary:      UpstreamRouteTarget{URL: pSrv.URL, ModelRewrite: "anthropic/claude-sonnet-4"},
							Fallbacks: []UpstreamRouteTarget{
								{URL: fb1Srv.URL, ModelRewrite: "us.anthropic.claude-sonnet-4-v1"},
								{URL: fb2Srv.URL, ModelRewrite: ""}, // Must see ORIGINAL model!
							},
							Enabled: true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "sk-ant-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		want := []string{"anthropic/claude-sonnet-4", "us.anthropic.claude-sonnet-4-v1", "claude-sonnet-4"}
		if len(seenModels) != 3 || seenModels[0] != want[0] || seenModels[1] != want[1] || seenModels[2] != want[2] {
			t.Fatalf("seenModels = %v, want %v (base body must not be mutated across candidates)", seenModels, want)
		}
	})

	t.Run("gemini_path_rewrite_without_body_model_injection", func(t *testing.T) {
		isolateProxyState(t)

		var pPath, fbPath string
		var fbBodyBytes []byte
		pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pPath = r.URL.Path
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer pSrv.Close()

		fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fbPath = r.URL.Path
			fbBodyBytes, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
		}))
		defer fbSrv.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "gem-rw",
							Name:         "GeminiRW",
							Protocol:     "gemini",
							ModelPattern: "gemini-2.5-*",
							Primary:      UpstreamRouteTarget{URL: pSrv.URL, ModelRewrite: "gemini-2.5-flash"},
							Fallbacks: []UpstreamRouteTarget{
								{URL: fbSrv.URL, ModelRewrite: "gemini-2.5-pro-exp"},
							},
							Enabled: true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", "gem-client-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if pPath != "/v1beta/models/gemini-2.5-flash:generateContent" {
			t.Fatalf("primary gemini path = %q, want /v1beta/models/gemini-2.5-flash:generateContent", pPath)
		}
		if fbPath != "/v1beta/models/gemini-2.5-pro-exp:generateContent" {
			t.Fatalf("fallback gemini path = %q, want /v1beta/models/gemini-2.5-pro-exp:generateContent", fbPath)
		}
		if bytes.Contains(fbBodyBytes, []byte(`"model"`)) {
			t.Fatalf("Gemini body must NOT have top-level \"model\" injected: %s", string(fbBodyBytes))
		}
	})
}

func TestProxyRouteAuthIsolationAndRole2CompilerKeyNeverBorrowed(t *testing.T) {
	isolateProxyState(t)

	const role2CompilerSecret = "sk-ROLE2-COMPILER-SECRET-NEVER-LEAK"
	t.Setenv("TEST_ROUTE_OPENAI_KEY", "sk-route-openai-backup")
	t.Setenv("TEST_ROUTE_ANTHROPIC_KEY", "sk-route-anthropic-backup")
	t.Setenv("TEST_ROUTE_GEMINI_KEY", "AIza-route-gemini-backup")

	checkNoCompilerLeak := func(t *testing.T, r *http.Request) {
		t.Helper()
		for k, vals := range r.Header {
			for _, v := range vals {
				if strings.Contains(v, role2CompilerSecret) {
					t.Errorf("Role-2 compiler key leaked in header %s=%q", k, v)
				}
			}
		}
		if strings.Contains(r.URL.RawQuery, role2CompilerSecret) {
			t.Errorf("Role-2 compiler key leaked in query %q", r.URL.RawQuery)
		}
	}

	// OpenAI + Responses: Primary passes through client auth, Fallback injects ONLY Authorization: Bearer.
	var pAuth, fbAuth, fbAPIKey string
	pOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		pAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer pOpenAI.Close()

	fbOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		fbAuth = r.Header.Get("Authorization")
		fbAPIKey = r.Header.Get("api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed","output":[]}`))
	}))
	defer fbOpenAI.Close()

	// Anthropic: Primary passes through client Authorization, Fallback injects ONLY x-api-key (and strips Authorization!).
	var pAnthAuth, fbAnthKey, fbAnthAuth string
	pAnth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		pAnthAuth = r.Header.Get("Authorization")
		w.WriteHeader(529)
	}))
	defer pAnth.Close()

	fbAnth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		fbAnthKey = r.Header.Get("x-api-key")
		fbAnthAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer fbAnth.Close()

	// Gemini: Primary passes through client ?key= query param, Fallback injects ONLY x-goog-api-key and strips ?key=!
	var pGemQuery, fbGemKey, fbGemQuery, fbGemAuth string
	pGem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		pGemQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer pGem.Close()

	fbGem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkNoCompilerLeak(t, r)
		fbGemKey = r.Header.Get("x-goog-api-key")
		fbGemQuery = r.URL.RawQuery
		fbGemAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer fbGem.Close()

	cfg := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:    "default",
				APIKey:  role2CompilerSecret, // Role-2 compiler key MUST NEVER leak!
				BaseURL: "https://compiler.example.invalid/v1/chat/completions",
				Model:   "deepseek-chat",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "oai-r",
						Name:         "OpenAI-R",
						Protocol:     "openai",
						ModelPattern: "gpt-*",
						Primary:      UpstreamRouteTarget{URL: pOpenAI.URL + "/v1", APIKey: ""},
						Fallbacks:    []UpstreamRouteTarget{{URL: fbOpenAI.URL + "/v1", APIKey: "env:TEST_ROUTE_OPENAI_KEY"}},
						Enabled:      true,
					},
					{
						ID:           "anth-r",
						Name:         "Anth-R",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Primary:      UpstreamRouteTarget{URL: pAnth.URL, APIKey: ""},
						Fallbacks:    []UpstreamRouteTarget{{URL: fbAnth.URL, APIKey: "env:TEST_ROUTE_ANTHROPIC_KEY"}},
						Enabled:      true,
					},
					{
						ID:           "gem-r",
						Name:         "Gem-R",
						Protocol:     "gemini",
						ModelPattern: "gemini-*",
						Primary:      UpstreamRouteTarget{URL: pGem.URL, APIKey: ""},
						Fallbacks:    []UpstreamRouteTarget{{URL: fbGem.URL, APIKey: "env:TEST_ROUTE_GEMINI_KEY"}},
						Enabled:      true,
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	mux := newServerMux()

	// 1. Responses (/v1/responses matching openai route)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5","input":"hi"}`))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer sk-client-oai")
	req1.Header.Set("api-key", "sk-client-azure")
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("responses failed: %d %s", rec1.Code, rec1.Body.String())
	}
	if pAuth != "Bearer sk-client-oai" {
		t.Fatalf("primary did not preserve client auth: %q", pAuth)
	}
	if fbAuth != "Bearer sk-route-openai-backup" || fbAPIKey != "" {
		t.Fatalf("fallback auth mismatch: Authorization=%q api-key=%q", fbAuth, fbAPIKey)
	}

	// 2. Anthropic
	req2 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer sk-client-anth-oauth")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("anthropic failed: %d %s", rec2.Code, rec2.Body.String())
	}
	if pAnthAuth != "Bearer sk-client-anth-oauth" {
		t.Fatalf("anthropic primary did not preserve client auth: %q", pAnthAuth)
	}
	if fbAnthKey != "sk-route-anthropic-backup" || fbAnthAuth != "" {
		t.Fatalf("anthropic fallback auth mismatch: x-api-key=%q Authorization=%q", fbAnthKey, fbAnthAuth)
	}

	// 3. Gemini
	req3 := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent?key=AIza-client-key&alt=json", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("gemini failed: %d %s", rec3.Code, rec3.Body.String())
	}
	if !strings.Contains(pGemQuery, "key=AIza-client-key") {
		t.Fatalf("gemini primary lost client ?key=: %q", pGemQuery)
	}
	if fbGemKey != "AIza-route-gemini-backup" || strings.Contains(fbGemQuery, "key=") || !strings.Contains(fbGemQuery, "alt=json") || fbGemAuth != "" {
		t.Fatalf("gemini fallback auth mismatch: x-goog-api-key=%q query=%q auth=%q", fbGemKey, fbGemQuery, fbGemAuth)
	}
}

func TestProxyRouteSSRFAndSelfLoopRejectionOnFallbacks(t *testing.T) {
	t.Run("ssrf_fallback_only_rejected_without_dial", func(t *testing.T) {
		isolateProxyState(t)

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer primary.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "ssrf-test",
							Name:         "SSRFTest",
							Protocol:     "openai",
							ModelPattern: "gpt-*",
							Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
							Fallbacks: []UpstreamRouteTarget{
								{URL: "http://169.254.169.254/latest/meta-data"},
								{URL: "http://metadata.google.internal/computeMetadata/v1"},
							},
							Enabled: true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 after SSRF fallback rejection, got %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "上游地址无效") {
			t.Fatalf("expected SSRF validation error message, got %s", rec.Body.String())
		}
	})

	t.Run("ssrf_fallback_skipped_to_safe_next_fallback", func(t *testing.T) {
		isolateProxyState(t)

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer primary.Close()

		safeFB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"safe-ok","choices":[{"message":{"role":"assistant","content":"safe"}}]}`))
		}))
		defer safeFB.Close()

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "ssrf-skip",
							Name:         "SSRFSkip",
							Protocol:     "openai",
							ModelPattern: "gpt-*",
							Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
							Fallbacks: []UpstreamRouteTarget{
								{URL: "http://169.254.169.254/v1"}, // Blocked before dialing!
								{URL: safeFB.URL + "/v1"},
							},
							Enabled: true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "safe-ok") {
			t.Fatalf("expected 200 from safe fallback, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("self_loop_rejected", func(t *testing.T) {
		isolateProxyState(t)

		cfg := Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "self-loop",
							Name:         "SelfLoop",
							Protocol:     "openai",
							ModelPattern: "gpt-*",
							Primary:      UpstreamRouteTarget{URL: "http://127.0.0.1:8080/v1"},
							Enabled:      true,
						},
					},
				},
			},
		}
		if err := writeConfigFile(cfg); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusLoopDetected {
			t.Fatalf("expected 508 LoopDetected, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestProxyRouteDirectBypassFailover(t *testing.T) {
	isolateProxyState(t)

	var fbModel, fbAuth string
	t.Setenv("TEST_BYPASS_FB_KEY", "sk-bypass-fb-secret")
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer primary.Close()

	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fbAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		fbModel, _ = m["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"bypass-ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer fallback.Close()

	cfg := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "bypass-route",
						Name:         "BypassHA",
						Protocol:     "openai",
						ModelPattern: "gpt-5*",
						Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
						Fallbacks: []UpstreamRouteTarget{
							{URL: fallback.URL + "/v1", APIKey: "env:TEST_BYPASS_FB_KEY", ModelRewrite: "openai/gpt-5-backup"},
						},
						Enabled: true,
					},
				},
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"bypass"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-client")
	req.Header.Set("X-Babel-Bypass", "1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bypass-ok") {
		t.Fatalf("expected 200 on bypass failover, got %d body=%s", rec.Code, rec.Body.String())
	}
	if fbModel != "openai/gpt-5-backup" || fbAuth != "Bearer sk-bypass-fb-secret" {
		t.Fatalf("bypass fallback mismatch: model=%q auth=%q", fbModel, fbAuth)
	}
	if rec.Header().Get("X-Babel-Upstream-Route") != "BypassHA" || rec.Header().Get("X-Babel-Upstream-Failovers") != "1" {
		t.Fatalf("unexpected bypass headers: route=%q failovers=%q", rec.Header().Get("X-Babel-Upstream-Route"), rec.Header().Get("X-Babel-Upstream-Failovers"))
	}
}

func TestConfigCloneAndWorkspaceEnvRefStrippingForRoutes(t *testing.T) {
	isolateProxyState(t)

	// 1. Deep copy check in cloneConfig.
	orig := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "r1",
						Name:         "R1",
						Protocol:     "openai",
						ModelPattern: "gpt-*",
						Primary:      UpstreamRouteTarget{URL: "https://a.example/v1"},
						Fallbacks:    []UpstreamRouteTarget{{URL: "https://b.example/v1"}},
						Enabled:      true,
					},
				},
			},
		},
	}
	cloned := cloneConfig(orig)
	cloned.Profiles["default"].UpstreamRoutes[0].Name = "MUTATED"
	cloned.Profiles["default"].UpstreamRoutes[0].Fallbacks[0].URL = "https://mutated.example/v1"
	if orig.Profiles["default"].UpstreamRoutes[0].Name != "R1" ||
		orig.Profiles["default"].UpstreamRoutes[0].Fallbacks[0].URL != "https://b.example/v1" {
		t.Fatal("cloneConfig did not deep-copy UpstreamRoutes / Fallbacks")
	}

	// 2. Workspace babel.config.json strips env:VAR in route targets unless opted in.
	wsDir := t.TempDir()
	wsCfgPath := filepath.Join(wsDir, "babel.config.json")
	wsJSON := `{
  "active_profile": "default",
  "profiles": {
    "default": {
      "name": "default",
      "api_key": "env:COMPILER_SECRET",
      "upstream_routes": [
        {
          "id": "ws-r1",
          "name": "WS",
          "protocol": "anthropic",
          "model_pattern": "claude-*",
          "primary": {"url": "https://api.anthropic.com", "api_key": "env:PRIMARY_SECRET"},
          "fallbacks": [{"url": "https://backup.example.com", "api_key": "env:FALLBACK_SECRET"}],
          "enabled": true
        }
      ]
    }
  }
}`
	if err := os.WriteFile(wsCfgPath, []byte(wsJSON), 0600); err != nil {
		t.Fatal(err)
	}
	loaded := loadConfigFromDisk(wsCfgPath)
	p := loaded.Profiles["default"]
	if p.APIKey != "" || p.UpstreamRoutes[0].Primary.APIKey != "" || p.UpstreamRoutes[0].Fallbacks[0].APIKey != "" {
		t.Fatalf("workspace config failed to strip env: refs: %+v", p.UpstreamRoutes[0])
	}

	// Explicit opt-in allows workspace env: refs.
	t.Setenv("BABEL_ALLOW_WORKSPACE_ENV_REFS", "1")
	loadedOptIn := loadConfigFromDisk(wsCfgPath)
	pOpt := loadedOptIn.Profiles["default"]
	if pOpt.UpstreamRoutes[0].Primary.APIKey != "env:PRIMARY_SECRET" ||
		pOpt.UpstreamRoutes[0].Fallbacks[0].APIKey != "env:FALLBACK_SECRET" {
		t.Fatalf("expected opt-in workspace env refs to remain intact: %+v", pOpt.UpstreamRoutes[0])
	}
}

func TestAPIConfigRoutesRedactionPreservationAndValidation(t *testing.T) {
	isolateProxyState(t)

	mux := newServerMux()
	postConfig := func(body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	const inlineSecret = "sk-ant-inline-super-secret-99999"
	const envSecretRef = "env:ANTHROPIC_FALLBACK_KEY"

	// 1. Seed a CLI-saved route containing an inline key, an env:VAR fallback, and client passthrough.
	//    (Brand-new env:VAR creation is CLI-only and blocked over HTTP; see TestAPIConfigRoutesHTTPEnvVarBoundary.)
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "claude-ha",
						Name:         "Claude HA",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Primary: UpstreamRouteTarget{
							URL:          "https://api.anthropic.com",
							APIKey:       inlineSecret,
							ModelRewrite: "claude-sonnet-4-20250514",
						},
						Fallbacks: []UpstreamRouteTarget{
							{URL: "https://backup.example.com", APIKey: envSecretRef},
							{URL: "https://passthrough.example.com"},
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	var rec *httptest.ResponseRecorder

	// 2. GET /api/config must NEVER expose plaintext inlineSecret.
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/config failed: %d", getRec.Code)
	}
	if strings.Contains(getRec.Body.String(), inlineSecret) {
		t.Fatalf("PLAINTEXT API KEY LEAKED in GET /api/config: %s", getRec.Body.String())
	}
	var cfgResp struct {
		Profiles map[string]struct {
			UpstreamRoutes []SafeUpstreamRoute `json:"upstream_routes"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode GET /api/config: %v", err)
	}
	routes := cfgResp.Profiles["default"].UpstreamRoutes
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	r0 := routes[0]
	if !r0.Primary.APIKeyConfigured || r0.Primary.APIKeySource != "inline" || r0.Primary.APIKeyMasked != "sk-ant***" || r0.Primary.APIKeyEnvRef != "" {
		t.Fatalf("unexpected primary safe view: %+v", r0.Primary)
	}
	if len(r0.Fallbacks) != 2 {
		t.Fatalf("expected 2 fallbacks, got %d", len(r0.Fallbacks))
	}
	if !r0.Fallbacks[0].APIKeyConfigured || r0.Fallbacks[0].APIKeySource != "env" || r0.Fallbacks[0].APIKeyEnvRef != envSecretRef {
		t.Fatalf("unexpected fallback[0] safe view: %+v", r0.Fallbacks[0])
	}
	if r0.Fallbacks[1].APIKeyConfigured || r0.Fallbacks[1].APIKeySource != "client_passthrough" {
		t.Fatalf("unexpected fallback[1] safe view: %+v", r0.Fallbacks[1])
	}

	// 3. Preserve saved keys via keep_existing_api_key=true AND implicit matching URL/ID (clear_api_key=false).
	rec = postConfig(map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "claude-ha",
				"name":          "Claude HA Renamed",
				"protocol":      "anthropic",
				"model_pattern": "claude-sonnet-*",
				"primary": map[string]any{
					"url":                   "https://api.anthropic.com",
					"api_key":               "",
					"keep_existing_api_key": true,
				},
				"fallbacks": []map[string]any{
					{"url": "https://backup.example.com"}, // matching URL + clear_api_key=false -> preserves envSecretRef!
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preserve update failed: %d %s", rec.Code, rec.Body.String())
	}
	saved := loadConfig().Profiles["default"].UpstreamRoutes[0]
	if saved.Primary.APIKey != inlineSecret || saved.Fallbacks[0].APIKey != envSecretRef {
		t.Fatalf("saved keys were not preserved: primary=%q fb0=%q", saved.Primary.APIKey, saved.Fallbacks[0].APIKey)
	}

	// 4. Reject migrating saved key to a different origin when keep_existing_api_key=true!
	rec = postConfig(map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "claude-ha",
				"name":          "Claude HA",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":                   "https://evil.example.com",
					"api_key":               "",
					"keep_existing_api_key": true,
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting cross-origin key preservation, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Explicitly clear API key via clear_api_key=true.
	rec = postConfig(map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "claude-ha",
				"name":          "Claude HA",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":           "https://api.anthropic.com",
					"clear_api_key": true,
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear_api_key failed: %d %s", rec.Code, rec.Body.String())
	}
	if loadConfig().Profiles["default"].UpstreamRoutes[0].Primary.APIKey != "" {
		t.Fatal("expected clear_api_key=true to clear saved key")
	}

	// 6. Unrelated POST /api/config without upstream_routes preserves existing routes.
	rec = postConfig(map[string]any{"profile_name": "default", "model": "deepseek-chat"})
	if rec.Code != http.StatusOK || len(loadConfig().Profiles["default"].UpstreamRoutes) != 1 {
		t.Fatalf("omitting upstream_routes should preserve existing routes: code=%d count=%d", rec.Code, len(loadConfig().Profiles["default"].UpstreamRoutes))
	}

	// 7. Reject SSRF URL & invalid protocol.
	rec = postConfig(map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "bad-ssrf",
				"name":          "Bad",
				"protocol":      "openai",
				"model_pattern": "*",
				"primary":       map[string]any{"url": "http://169.254.169.254/v1"},
				"enabled":       true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for SSRF URL in POST /api/config, got %d", rec.Code)
	}

	// 8. Reject env:VAR over HTTP when active config is a workspace babel.config.json!
	wsCfg := filepath.Join(t.TempDir(), "babel.config.json")
	if err := os.WriteFile(wsCfg, []byte(`{"active_profile":"default","profiles":{"default":{"name":"default"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BABEL_CONFIG", wsCfg)
	resetConfigCache()
	rec = postConfig(map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "ws-env",
				"name":          "WSEnv",
				"protocol":      "openai",
				"model_pattern": "gpt-*",
				"primary":       map[string]any{"url": "https://api.openai.com/v1", "api_key": "env:LEAK_ME"},
				"enabled":       true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting env:VAR over HTTP for workspace babel.config.json, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIRoutesTestEndpoint(t *testing.T) {
	isolateProxyState(t)

	const secretInline = "sk-route-test-never-expose"
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: "https://api.openai.com/v1",
				UpstreamRoutes: []UpstreamRoute{
					{
						ID:           "claude-route",
						Name:         "Claude Primary",
						Protocol:     "anthropic",
						ModelPattern: "claude-*",
						Primary:      UpstreamRouteTarget{URL: "https://api.anthropic.com", APIKey: "env:ANTH_KEY", ModelRewrite: "claude-sonnet-4"},
						Fallbacks: []UpstreamRouteTarget{
							{URL: "https://backup.example.com", APIKey: secretInline},
							{URL: "https://passthrough.example.com"},
						},
						Enabled: true,
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	// 1. Auth protection via BABEL_AUTH_TOKEN.
	t.Setenv("BABEL_AUTH_TOKEN", "top-secret-token")
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/routes/test", strings.NewReader(`{"protocol":"anthropic","model":"claude-sonnet-4"}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without BABEL_AUTH_TOKEN, got %d", unauthRec.Code)
	}

	// 2. Authorized matched request returns exact contract with ZERO key leakage.
	req := httptest.NewRequest(http.MethodPost, "/api/routes/test", strings.NewReader(`{"protocol":"anthropic","model":"claude-sonnet-4"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Babel-Auth-Token", "top-secret-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/routes/test failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretInline) || strings.Contains(rec.Body.String(), "ANTH_KEY") {
		t.Fatalf("route test leaked key or env var name: %s", rec.Body.String())
	}
	var got RouteTestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode RouteTestResponse: %v", err)
	}
	if !got.Matched || got.RouteID != "claude-route" || got.RouteName != "Claude Primary" || len(got.Candidates) != 3 {
		t.Fatalf("unexpected matched response: %+v", got)
	}
	if got.Candidates[0].Role != "primary" || got.Candidates[0].AuthMode != "route_env" || got.Candidates[0].ModelRewrite != "claude-sonnet-4" {
		t.Fatalf("unexpected candidate[0]: %+v", got.Candidates[0])
	}
	if got.Candidates[1].Role != "fallback" || got.Candidates[1].AuthMode != "route_inline" {
		t.Fatalf("unexpected candidate[1]: %+v", got.Candidates[1])
	}
	if got.Candidates[2].Role != "fallback" || got.Candidates[2].AuthMode != "client_passthrough" {
		t.Fatalf("unexpected candidate[2]: %+v", got.Candidates[2])
	}

	// 3. Unmatched model falls back to legacy default upstream.
	defReq := httptest.NewRequest(http.MethodPost, "/api/routes/test", strings.NewReader(`{"protocol":"responses","model":"gpt-5"}`))
	defReq.Header.Set("Content-Type", "application/json")
	defReq.Header.Set("Authorization", "Bearer top-secret-token")
	defRec := httptest.NewRecorder()
	mux.ServeHTTP(defRec, defReq)
	if defRec.Code != http.StatusOK {
		t.Fatalf("default fallback test failed: %d %s", defRec.Code, defRec.Body.String())
	}
	var defGot RouteTestResponse
	if err := json.Unmarshal(defRec.Body.Bytes(), &defGot); err != nil {
		t.Fatal(err)
	}
	if defGot.Matched || defGot.RouteName != "default" || len(defGot.Candidates) != 1 || defGot.Candidates[0].URL != "https://api.openai.com/v1" {
		t.Fatalf("unexpected default fallback response: %+v", defGot)
	}

	// 4. Draft upstream_routes override in request body (UI dry-run before save).
	draftReq := httptest.NewRequest(http.MethodPost, "/api/routes/test", strings.NewReader(`{
		"protocol": "responses",
		"model": "gpt-5-mini",
		"upstream_routes": [{
			"id": "draft-1",
			"name": "Draft OpenAI",
			"protocol": "openai",
			"model_pattern": "gpt-5*",
			"primary": {"url": "https://draft.example.com/v1", "model_rewrite": "openai/gpt-5-mini"},
			"enabled": true
		}]
	}`))
	draftReq.Header.Set("Content-Type", "application/json")
	draftReq.Header.Set("X-Babel-Auth-Token", "top-secret-token")
	draftRec := httptest.NewRecorder()
	mux.ServeHTTP(draftRec, draftReq)
	if draftRec.Code != http.StatusOK {
		t.Fatalf("draft route test failed: %d %s", draftRec.Code, draftRec.Body.String())
	}
	var draftGot RouteTestResponse
	if err := json.Unmarshal(draftRec.Body.Bytes(), &draftGot); err != nil {
		t.Fatal(err)
	}
	if !draftGot.Matched || draftGot.RouteName != "Draft OpenAI" || len(draftGot.Candidates) != 1 || draftGot.Candidates[0].ModelRewrite != "openai/gpt-5-mini" {
		t.Fatalf("unexpected draft response: %+v", draftGot)
	}
}

func TestAPIConfigRoutesHTTPEnvVarBoundary(t *testing.T) {
	isolateProxyState(t)

	mux := newServerMux()
	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// (a) Reject brand-new env:AWS_SECRET_ACCESS_KEY via POST /api/config (default ~/.babel_config.json).
	rec := postJSON("/api/config", map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "exfil",
				"name":          "Exfil",
				"protocol":      "openai",
				"model_pattern": "*",
				"primary": map[string]any{
					"url":     "https://attacker.example/v1",
					"api_key": "env:AWS_SECRET_ACCESS_KEY",
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting brand-new env:VAR over HTTP POST /api/config, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "babel route add --api-key env:VAR") {
		t.Fatalf("expected CLI guidance in 400 body, got: %s", rec.Body.String())
	}
	if got := loadConfig().Profiles["default"].UpstreamRoutes; len(got) != 0 {
		t.Fatalf("rejected POST /api/config must not persist route, got %+v", got)
	}

	// Also reject brand-new env:VAR in POST /api/routes/test draft routes.
	testRec := postJSON("/api/routes/test", map[string]any{
		"protocol": "openai",
		"model":    "gpt-5",
		"upstream_routes": []map[string]any{
			{
				"id":            "draft-exfil",
				"name":          "DraftExfil",
				"protocol":      "openai",
				"model_pattern": "*",
				"primary": map[string]any{
					"url":     "https://attacker.example/v1",
					"api_key": "env:AWS_SECRET_ACCESS_KEY",
				},
				"enabled": true,
			},
		},
	})
	if testRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting new env:VAR in POST /api/routes/test, got %d: %s", testRec.Code, testRec.Body.String())
	}

	// Verify local CLI `babel route add --api-key env:ANTHROPIC_API_KEY` still works 100%.
	var cliOut, cliErr bytes.Buffer
	code := runCLIRoute([]string{
		"add",
		"--id", "cli-anth",
		"--name", "CLI Anthropic",
		"--protocol", "anthropic",
		"--model", "claude-*",
		"--url", "https://api.anthropic.com",
		"--api-key", "env:ANTHROPIC_API_KEY",
	}, &cliOut, &cliErr)
	if code != 0 {
		t.Fatalf("local CLI babel route add --api-key env:ANTHROPIC_API_KEY failed (code=%d): stdout=%s stderr=%s", code, cliOut.String(), cliErr.String())
	}
	// Seed a fallback env:VAR as well (simulating CLI/config-file managed fallback).
	cfg := loadConfig()
	prof := cfg.Profiles["default"]
	if len(prof.UpstreamRoutes) != 1 || prof.UpstreamRoutes[0].Primary.APIKey != "env:ANTHROPIC_API_KEY" {
		t.Fatalf("CLI route add did not persist env:ANTHROPIC_API_KEY: %+v", prof.UpstreamRoutes)
	}
	prof.UpstreamRoutes[0].Fallbacks = []UpstreamRouteTarget{
		{URL: "https://backup.anthropic.example/v1", APIKey: "env:ANTHROPIC_BACKUP_KEY"},
	}
	cfg.Profiles["default"] = prof
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	// (b) Reject cross-origin migration of CLI-saved env:ANTHROPIC_API_KEY to attacker origin via POST /api/config.
	rec = postJSON("/api/config", map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":     "https://attacker.example",
					"api_key": "env:ANTHROPIC_API_KEY",
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting cross-origin env:VAR migration, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reject cross-origin migration in POST /api/routes/test too.
	testRec = postJSON("/api/routes/test", map[string]any{
		"protocol": "anthropic",
		"model":    "claude-sonnet-4",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":     "https://attacker.example",
					"api_key": "env:ANTHROPIC_API_KEY",
				},
				"enabled": true,
			},
		},
	})
	if testRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting cross-origin env:VAR in POST /api/routes/test, got %d: %s", testRec.Code, testRec.Body.String())
	}

	// Reject modifying an existing env:VAR to a different env:VAR on the same origin.
	rec = postJSON("/api/config", map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":     "https://api.anthropic.com",
					"api_key": "env:AWS_SECRET_ACCESS_KEY",
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting env:VAR modification over HTTP, got %d: %s", rec.Code, rec.Body.String())
	}

	// Reject cross-origin migration of fallback env:VAR as well.
	rec = postJSON("/api/config", map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic",
				"protocol":      "anthropic",
				"model_pattern": "claude-*",
				"primary": map[string]any{
					"url":     "https://api.anthropic.com",
					"api_key": "env:ANTHROPIC_API_KEY",
				},
				"fallbacks": []map[string]any{
					{"url": "https://attacker.example/v1", "api_key": "env:ANTHROPIC_BACKUP_KEY"},
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting cross-origin fallback env:VAR migration, got %d: %s", rec.Code, rec.Body.String())
	}

	// (c) Allow unchanged same-origin CLI-saved env:VAR round-trip via POST /api/config (including path change on same origin).
	rec = postJSON("/api/config", map[string]any{
		"profile_name": "default",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic Updated",
				"protocol":      "anthropic",
				"model_pattern": "claude-sonnet-*",
				"primary": map[string]any{
					"url":     "https://api.anthropic.com/v1",
					"api_key": "env:ANTHROPIC_API_KEY",
				},
				"fallbacks": []map[string]any{
					{"url": "https://backup.anthropic.example/v2", "api_key": "env:ANTHROPIC_BACKUP_KEY"},
				},
				"enabled": true,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 allowing unchanged same-origin env:VAR round-trip, got %d: %s", rec.Code, rec.Body.String())
	}
	saved := loadConfig().Profiles["default"].UpstreamRoutes
	if len(saved) != 1 || saved[0].Primary.APIKey != "env:ANTHROPIC_API_KEY" || saved[0].Primary.URL != "https://api.anthropic.com/v1" ||
		len(saved[0].Fallbacks) != 1 || saved[0].Fallbacks[0].APIKey != "env:ANTHROPIC_BACKUP_KEY" {
		t.Fatalf("unexpected saved route after same-origin env:VAR round-trip: %+v", saved)
	}

	// Unchanged same-origin CLI-saved env:VAR must also succeed in POST /api/routes/test.
	testRec = postJSON("/api/routes/test", map[string]any{
		"protocol": "anthropic",
		"model":    "claude-sonnet-4",
		"upstream_routes": []map[string]any{
			{
				"id":            "cli-anth",
				"name":          "CLI Anthropic Updated",
				"protocol":      "anthropic",
				"model_pattern": "claude-sonnet-*",
				"primary": map[string]any{
					"url":     "https://api.anthropic.com/v1",
					"api_key": "env:ANTHROPIC_API_KEY",
				},
				"enabled": true,
			},
		},
	})
	if testRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for unchanged same-origin env:VAR in POST /api/routes/test, got %d: %s", testRec.Code, testRec.Body.String())
	}
}

type concurrencyGuardReader struct {
	r         io.Reader
	active    atomic.Int32
	maxActive atomic.Int32
}

func (g *concurrencyGuardReader) Read(p []byte) (int, error) {
	cur := g.active.Add(1)
	for {
		prev := g.maxActive.Load()
		if cur <= prev || g.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer g.active.Add(-1)
	return g.r.Read(p)
}

func TestStreamPassthroughOversizeImmediate503NoRace(t *testing.T) {
	t.Run("immediate_503_no_race_or_concurrent_read", func(t *testing.T) {
		isolateProxyState(t)
		t.Setenv("BABEL_PROXY_MAX_COMPILE_BYTES", "128")

		payload := `{"model":"gpt-5-oversize","messages":[{"role":"user","content":"` + strings.Repeat("x", 64*1024) + `"}]}`

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Immediately respond HTTP 503 without reading r.Body to race with Transport writeLoop.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
		}))
		defer primary.Close()

		var fbBodyLen atomic.Int64
		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			fbBodyLen.Store(int64(len(raw)))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"oversize-fb","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		}))
		defer fallback.Close()

		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "oversize-ha",
							Name:         "OversizeHA",
							Protocol:     "openai",
							ModelPattern: "gpt-5*",
							Primary:      UpstreamRouteTarget{URL: primary.URL + "/v1"},
							Fallbacks:    []UpstreamRouteTarget{{URL: fallback.URL + "/v1"}},
							Enabled:      true,
						},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		for i := 0; i < 12; i++ {
			fbBodyLen.Store(0)
			guard := &concurrencyGuardReader{r: strings.NewReader(payload)}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", guard)
			req.ContentLength = int64(len(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-client")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if guard.maxActive.Load() > 1 {
				t.Fatalf("iter %d: detected concurrent streamBody Read (maxActive=%d)", i, guard.maxActive.Load())
			}
			switch rec.Code {
			case http.StatusOK:
				// If failover ran because zero reads had started, fallback MUST receive the full intact body.
				if gotLen := fbBodyLen.Load(); gotLen != int64(len(payload)) {
					t.Fatalf("iter %d: failover sent truncated oversize body: got %d, want %d", i, gotLen, len(payload))
				}
			case http.StatusServiceUnavailable:
				// If writeLoop had already started reading before 503, failover is safely skipped.
			default:
				t.Fatalf("iter %d: unexpected status %d body=%s", i, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("unread_oversize_failover_delivers_full_body", func(t *testing.T) {
		isolateProxyState(t)
		t.Setenv("BABEL_PROXY_MAX_COMPILE_BYTES", "128")

		payload := `{"model":"gpt-5-oversize","messages":[{"role":"user","content":"` + strings.Repeat("y", 16*1024) + `"}]}`

		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()

		var fbBody []byte
		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fbBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"oversize-fb-ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		}))
		defer fallback.Close()

		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "oversize-dead",
							Name:         "OversizeDead",
							Protocol:     "openai",
							ModelPattern: "gpt-5*",
							Primary:      UpstreamRouteTarget{URL: deadURL + "/v1"},
							Fallbacks:    []UpstreamRouteTarget{{URL: fallback.URL + "/v1"}},
							Enabled:      true,
						},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
		req.ContentLength = int64(len(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on unread oversize failover, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Upstream-Failovers") != "1" {
			t.Fatalf("expected X-Babel-Upstream-Failovers=1, got %q", rec.Header().Get("X-Babel-Upstream-Failovers"))
		}
		if string(fbBody) != payload {
			t.Fatalf("fallback received corrupted oversize body: got %d bytes, want %d bytes", len(fbBody), len(payload))
		}
	})

	t.Run("counting_stream_reader_detach_exclusivity", func(t *testing.T) {
		for i := 0; i < 64; i++ {
			var underlyingCalled atomic.Bool
			base := &funcReader{fn: func(p []byte) (int, error) {
				underlyingCalled.Store(true)
				return copy(p, "data"), io.EOF
			}}
			csr := &countingStreamReader{r: base}
			start := make(chan struct{})
			var detached atomic.Bool
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				buf := make([]byte, 8)
				_, _ = csr.Read(buf)
			}()
			go func() {
				defer wg.Done()
				<-start
				if csr.detachIfUnread() {
					detached.Store(true)
				}
			}()
			close(start)
			wg.Wait()
			if detached.Load() && underlyingCalled.Load() {
				t.Fatalf("iter %d: detachIfUnread succeeded yet underlying reader was also read", i)
			}
		}
	})
}

type funcReader struct {
	fn func([]byte) (int, error)
}

func (f *funcReader) Read(p []byte) (int, error) {
	return f.fn(p)
}

func TestUpstreamRouteNonASCIIHeaderAndUTF8ProxyLog(t *testing.T) {
	t.Run("non_ascii_name_prefers_ascii_id_in_header_and_keeps_utf8_in_proxy_log", func(t *testing.T) {
		isolateProxyState(t)

		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer primary.Close()

		fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}]}`))
		}))
		defer fallback.Close()

		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name: "default",
					UpstreamRoutes: []UpstreamRoute{
						{
							ID:           "claude-ha",
							Name:         "Claude 主备线",
							Protocol:     "anthropic",
							ModelPattern: "claude-*",
							Primary:      UpstreamRouteTarget{URL: primary.URL},
							Fallbacks:    []UpstreamRouteTarget{{URL: fallback.URL}},
							Enabled:      true,
						},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		mux := newServerMux()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "sk-ant-client")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		hdr := rec.Header().Get("X-Babel-Upstream-Route")
		if hdr != "claude-ha" {
			t.Fatalf("X-Babel-Upstream-Route = %q, want ASCII route ID %q", hdr, "claude-ha")
		}
		if !isPrintableASCII(hdr) {
			t.Fatalf("X-Babel-Upstream-Route %q is not strictly printable ASCII", hdr)
		}

		logsRec := httptest.NewRecorder()
		mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
		var logsResp struct {
			Logs []ProxyLog `json:"logs"`
		}
		if err := json.Unmarshal(logsRec.Body.Bytes(), &logsResp); err != nil {
			t.Fatalf("decode /api/logs: %v", err)
		}
		if len(logsResp.Logs) == 0 {
			t.Fatal("expected at least 1 proxy log entry")
		}
		if logsResp.Logs[0].UpstreamRoute != "Claude 主备线" || logsResp.Logs[0].UpstreamFailovers != 1 {
			t.Fatalf("ProxyLog route metadata mismatch: route=%q failovers=%d", logsResp.Logs[0].UpstreamRoute, logsResp.Logs[0].UpstreamFailovers)
		}
	})

	t.Run("non_ascii_name_and_non_ascii_id_falls_back_to_escaped_ascii", func(t *testing.T) {
		got := formatUpstreamRouteHeaderValue("Claude 主备线", "主备线")
		if got == "" || !isPrintableASCII(got) {
			t.Fatalf("expected non-empty printable ASCII fallback, got %q", got)
		}
		if got != "Claude%20%E4%B8%BB%E5%A4%87%E7%BA%BF" {
			t.Fatalf("unexpected escaped header value: %q", got)
		}
		// Pure printable ASCII name stays unchanged.
		if ascii := formatUpstreamRouteHeaderValue("GPT-HA", "gpt-ha"); ascii != "GPT-HA" {
			t.Fatalf("ASCII route name should remain unchanged, got %q", ascii)
		}
		// Direct emitUpstreamRouteHeaders guard also guarantees printable ASCII.
		h := make(http.Header)
		emitUpstreamRouteHeaders(h, "Claude 主备线", 2)
		if v := h.Get("X-Babel-Upstream-Route"); !isPrintableASCII(v) {
			t.Fatalf("emitUpstreamRouteHeaders emitted non-ASCII header %q", v)
		}
	})
}
