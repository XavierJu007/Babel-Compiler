package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompileAPIReportsValidationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, audit, status        string
		upstreamStatus, wantStatus int
		strict                     bool
	}{
		{"rejected", `{"pass":false,"missing":["lost condition"]}`, "failed", 200, 422, true},
		{"unavailable", "temporarily unavailable", "error", 503, 502, true},
		{"malformed", "NOT PASS", "error", 200, 502, true},
		{"not audited", "", "not_run", 200, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateProxyState(t)
			const candidate = "Summarize the specification for the engineering team."
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				content := candidate
				if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
					content = tc.audit
					if tc.upstreamStatus != 200 {
						w.WriteHeader(tc.upstreamStatus)
						w.Write([]byte(content))
						return
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": content}}}})
			}))
			defer upstream.Close()
			body, _ := json.Marshal(CompileReq{
				Text:   "Please summarize the supplied specification clearly for the engineering team.",
				APIKey: "test", BaseURL: upstream.URL, Model: "test", NoCache: true, StrictGate: tc.strict,
			})
			w := httptest.NewRecorder()
			newServerMux().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/compile", strings.NewReader(string(body))))
			if w.Code != tc.wantStatus {
				t.Fatalf("status %d; want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			var response struct {
				Validation ValidationResult `json:"validation"`
				Compiled   string           `json:"compiled"`
				Detail     string           `json:"detail"`
			}
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.Validation.Status != tc.status {
				t.Fatalf("validation %q; want %q", response.Validation.Status, tc.status)
			}
			if response.Compiled != candidate {
				t.Fatal("response lost the current candidate needed for inspection")
			}
			if tc.wantStatus != http.StatusOK && (response.Detail == "" || len(response.Validation.Issues) == 0) {
				t.Fatal("rejected candidate lost its failure detail")
			}
		})
	}
}

func TestCompileAPIRequiresPOST(t *testing.T) {
	w := httptest.NewRecorder()
	newServerMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/compile", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("status %d, Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestServerConfigAndLogsAPIValidationAndMethods(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	seed := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "k-def", BaseURL: "https://api.example.invalid/v1", Model: "m-def", UpstreamURL: "https://safe.example.invalid/v1"},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	for _, badURL := range []string{"http://169.254.169.254/latest", "http://remote.example.invalid/v1", "file:///etc/passwd"} {
		body, _ := json.Marshal(map[string]any{
			"action":       "save",
			"profile_name": "default",
			"upstream_url": badURL,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/config with unsafe upstream_url %q returned %d; want 400 body=%s", badURL, w.Code, w.Body.String())
		}
	}
	if got := loadConfig().Profiles["default"].UpstreamURL; got != "https://safe.example.invalid/v1" {
		t.Fatalf("unsafe POST /api/config mutated stored UpstreamURL to %q", got)
	}

	for _, badBaseURL := range []string{
		"http://169.254.169.254/v1",
		"http://remote.example.invalid/v1",
		"https://user:pass@api.example.invalid/v1",
		"file:///etc/passwd",
	} {
		body, _ := json.Marshal(map[string]any{
			"action":       "save",
			"profile_name": "default",
			"base_url":     badBaseURL,
			"api_key":      "k-new",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/config with unsafe base_url %q returned %d; want 400 body=%s", badBaseURL, w.Code, w.Body.String())
		}
	}
	if got := loadConfig().Profiles["default"]; got.BaseURL != "https://api.example.invalid/v1" || got.APIKey != "k-def" {
		t.Fatalf("unsafe POST /api/config mutated stored BaseURL/APIKey: %+v", got)
	}

	// Partial save omitting base_url must keep a pre-existing legacy URL untouched without failing validation.
	cfgWithLegacy := loadConfig()
	cfgWithLegacy.Profiles["legacy"] = Profile{
		Name:    "legacy",
		APIKey:  "k-legacy",
		BaseURL: "http://compiler.invalid/v1",
		Model:   "m-legacy",
	}
	if err := writeConfigFile(cfgWithLegacy); err != nil {
		t.Fatal(err)
	}
	partialBody, _ := json.Marshal(map[string]any{
		"action":         "save",
		"profile_name":   "legacy",
		"token_encoding": "o200k_base",
	})
	partialW := httptest.NewRecorder()
	partialReq := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(partialBody)))
	partialReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(partialW, partialReq)
	if partialW.Code != http.StatusOK {
		t.Fatalf("partial save omitting base_url returned %d; want 200 body=%s", partialW.Code, partialW.Body.String())
	}
	if got := loadConfig().Profiles["legacy"]; got.BaseURL != "http://compiler.invalid/v1" || got.TokenEncoding != "o200k_base" {
		t.Fatalf("partial save altered BaseURL or failed to update TokenEncoding: %+v", got)
	}

	for _, tc := range []struct {
		path, method, allow string
	}{
		{"/api/config", http.MethodPut, "GET, POST"},
		{"/api/config", http.MethodDelete, "GET, POST"},
		{"/api/logs", http.MethodPut, "GET, POST, DELETE"},
		{"/api/logs", http.MethodPatch, "GET, POST, DELETE"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s returned status=%d Allow=%q; want 405 Allow=%q body=%s", tc.method, tc.path, w.Code, w.Header().Get("Allow"), tc.allow, w.Body.String())
		}
	}
}

func TestEmbeddedServerShutdownWaitsForActiveHandlersAndDrainsFlushers(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	oldShutdownTimeout := serverShutdownTimeout
	serverShutdownTimeout = 50 * time.Millisecond
	t.Cleanup(func() { serverShutdownTimeout = oldShutdownTimeout })

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k-test", BaseURL: "https://api.example.invalid/v1", Model: "gpt-4o-mini"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	reqEntered := make(chan struct{})
	var handlerDone atomic.Bool
	var enterOnce sync.Once

	oldHook := serverHandlerHook
	serverHandlerHook = func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/chat/completions" {
				enterOnce.Do(func() { close(reqEntered) })
				<-r.Context().Done()
				// Simulate post-cancellation handler unwinding (disk cache + proxy log write)
				// that must complete before shutdown stops flushers.
				time.Sleep(80 * time.Millisecond)
				cacheMutex.Lock()
				setDiskCacheEntryLocked("shutdown-unwind-key", CacheEntry{
					Compiled:   "shutdown-persisted-value",
					Model:      "gpt-4o-mini",
					Mode:       defaultDialectName,
					CreatedAt:  time.Now().Format(time.RFC3339),
					LastAccess: time.Now().Unix(),
				})
				cacheMutex.Unlock()
				scheduleDiskCacheSave()
				appendProxyLog(ProxyLog{
					ID:        "shutdown-unwind-log",
					Timestamp: time.Now().Format("15:04:05"),
					Protocol:  "openai",
					Role:      "system",
					Original:  "original prompt text",
					Compiled:  "compiled prompt text",
					Decision:  "adopted",
				})
				handlerDone.Store(true)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	t.Cleanup(func() { serverHandlerHook = oldHook })

	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		req, reqErr := http.NewRequest(
			http.MethodPost,
			"http://"+addr+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`),
		)
		if reqErr != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer consumer-key")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-reqEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for active handler entry")
	}

	shutdown()

	if !handlerDone.Load() {
		t.Fatal("shutdown returned before active unwinding handler finished")
	}
	<-clientDone

	rawCache, err := os.ReadFile(cacheFilePath())
	if err != nil {
		t.Fatalf("expected cache file flushed on shutdown: %v", err)
	}
	if !strings.Contains(string(rawCache), "shutdown-persisted-value") {
		t.Fatalf("cache file missing entry written during handler unwind: %s", string(rawCache))
	}
	rawAudit, err := os.ReadFile(auditHistoryFilePath())
	if err != nil {
		t.Fatalf("expected audit history file flushed on shutdown: %v", err)
	}
	if !strings.Contains(string(rawAudit), "shutdown-unwind-log") {
		t.Fatalf("audit history missing log appended during handler unwind: %s", string(rawAudit))
	}
}

func TestTargetKeyedCircuitBreakerResetsAcrossConfigHotReload(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)

	if err := writeConfigFile(Config{
		ActiveProfile: "broken",
		Profiles: map[string]Profile{
			"broken":  {Name: "broken", APIKey: "k-broken", BaseURL: "https://broken.example.invalid/v1", Model: "model-a", FallbackProfile: "fb-a"},
			"healthy": {Name: "healthy", APIKey: "k-healthy", BaseURL: "https://healthy.example.invalid/v1", Model: "model-b", FallbackProfile: "fb-b"},
			"fb-a":    {Name: "fb-a", APIKey: "k-fba", BaseURL: "https://fba.example.invalid/v1", Model: "fb-model-a"},
			"fb-b":    {Name: "fb-b", APIKey: "k-fbb", BaseURL: "https://fbb.example.invalid/v1", Model: "fb-model-b"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	cfg := loadConfig()
	brokenProf := cfg.Profiles["broken"]
	fbA := cfg.Profiles["fb-a"]
	compilerCB = newCircuitBreaker(2, time.Minute)
	fallbackCompilerCB = newCircuitBreaker(2, time.Minute)
	compilerCB.SyncTarget(compilerCBTargetKey(brokenProf))
	compilerCB.RecordFailureWithReason("broken primary")
	compilerCB.RecordFailureWithReason("broken primary")
	fallbackCompilerCB.SyncTarget(compilerCBTargetKey(fbA))
	fallbackCompilerCB.RecordFailureWithReason("broken fallback")
	fallbackCompilerCB.RecordFailureWithReason("broken fallback")
	if compilerCB.Status()["state"] != "OPEN" || fallbackCompilerCB.Status()["state"] != "OPEN" {
		t.Fatalf("expected both breakers OPEN before hot-reload: p=%+v fb=%+v", compilerCB.Status(), fallbackCompilerCB.Status())
	}

	// Hot-reload active profile via POST /api/config.
	switchBody := `{"action":"set_active","profile_name":"healthy"}`
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(switchBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/config set_active failed: %d %s", rec.Code, rec.Body.String())
	}

	if st := compilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("expected primary CB reset to CLOSED after hot-reload, got %+v", st)
	}
	if st := fallbackCompilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("expected fallback CB reset to CLOSED after hot-reload, got %+v", st)
	}

	// Direct disk config edit (external hot-reload) + /healthz must also reset CB for new target.
	cfg2 := loadConfig()
	prof := cfg2.Profiles["healthy"]
	compilerCB.RecordFailureWithReason("healthy-1 outage")
	compilerCB.RecordFailureWithReason("healthy-1 outage")
	if compilerCB.Status()["state"] != "OPEN" {
		t.Fatalf("expected CB OPEN before disk hot-reload, got %+v", compilerCB.Status())
	}
	prof.Model = "model-b-v2"
	cfg2.Profiles["healthy"] = prof
	if err := writeConfigFile(cfg2); err != nil {
		t.Fatal(err)
	}
	hzRec := httptest.NewRecorder()
	mux.ServeHTTP(hzRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if hzRec.Code != http.StatusOK {
		t.Fatalf("/healthz failed: %d", hzRec.Code)
	}
	if st := compilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("expected CB CLOSED after disk config hot-reload on /healthz, got %+v", st)
	}
}

func TestWeakETagResponsesIncludeVaryAuthTokenWithoutDroppingOrigin(t *testing.T) {
	assertVaryTokens := func(t *testing.T, label string, h http.Header, want ...string) {
		t.Helper()
		vals := h.Values("Vary")
		for _, tok := range want {
			if !headerContainsToken(vals, tok) {
				t.Fatalf("%s missing Vary token %q (got Vary=%v)", label, tok, vals)
			}
		}
	}

	// 1. Direct helper tests (200 OK & 304 Not Modified, preserving pre-existing Vary: Origin).
	t.Run("writeJSONWithWeakETag", func(t *testing.T) {
		rec1 := httptest.NewRecorder()
		rec1.Header().Add("Vary", "Origin")
		writeJSONWithWeakETag(rec1, httptest.NewRequest(http.MethodGet, "/api/test", nil), map[string]any{"k": "v"})
		if rec1.Code != http.StatusOK {
			t.Fatalf("status=%d want 200", rec1.Code)
		}
		assertVaryTokens(t, "weakETag 200", rec1.Header(), "Origin", "Authorization", "X-Babel-Auth-Token")

		rec304 := httptest.NewRecorder()
		rec304.Header().Add("Vary", "Origin")
		req304 := httptest.NewRequest(http.MethodGet, "/api/test", nil)
		req304.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
		writeJSONWithWeakETag(rec304, req304, map[string]any{"k": "v"})
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("status=%d want 304", rec304.Code)
		}
		assertVaryTokens(t, "weakETag 304", rec304.Header(), "Origin", "Authorization", "X-Babel-Auth-Token")
	})

	t.Run("writeJSONWithWeakETagAndSnapshotSeq", func(t *testing.T) {
		rec1 := httptest.NewRecorder()
		rec1.Header().Add("Vary", "Origin")
		writeJSONWithWeakETagAndSnapshotSeq(rec1, httptest.NewRequest(http.MethodGet, "/api/logs", nil), map[string]any{"logs": []any{}}, 1, 1700000000)
		if rec1.Code != http.StatusOK {
			t.Fatalf("status=%d want 200", rec1.Code)
		}
		assertVaryTokens(t, "snapshotETag 200", rec1.Header(), "Origin", "Authorization", "X-Babel-Auth-Token")

		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
		req304.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
		writeJSONWithWeakETagAndSnapshotSeq(rec304, req304, map[string]any{"logs": []any{}}, 2, 1700000005)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("status=%d want 304", rec304.Code)
		}
		assertVaryTokens(t, "snapshotETag 304", rec304.Header(), "Authorization", "X-Babel-Auth-Token")
	})

	t.Run("writeJSONWithRevisionETag", func(t *testing.T) {
		rec1 := httptest.NewRecorder()
		rec1.Header().Add("Vary", "Origin")
		writeJSONWithRevisionETag(rec1, httptest.NewRequest(http.MethodGet, "/api/history", nil), "rev-1", func() (any, error) {
			return map[string]any{"entries": []any{}}, nil
		})
		if rec1.Code != http.StatusOK {
			t.Fatalf("status=%d want 200", rec1.Code)
		}
		assertVaryTokens(t, "revisionETag 200", rec1.Header(), "Origin", "Authorization", "X-Babel-Auth-Token")

		rec304 := httptest.NewRecorder()
		rec304.Header().Add("Vary", "Origin")
		req304 := httptest.NewRequest(http.MethodGet, "/api/history", nil)
		req304.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
		writeJSONWithRevisionETag(rec304, req304, "rev-1", func() (any, error) {
			t.Fatal("buildPayload must not run on 304")
			return nil, nil
		})
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("status=%d want 304", rec304.Code)
		}
		assertVaryTokens(t, "revisionETag 304", rec304.Header(), "Origin", "Authorization", "X-Babel-Auth-Token")
	})

	// 2. Full server handler check with BABEL_AUTH_TOKEN across ETag endpoints.
	t.Run("handler_endpoints_emit_auth_Vary_on_200_and_304", func(t *testing.T) {
		isolateProxyState(t)
		const token = "w58-vary-auth-token-123456"
		t.Setenv("BABEL_AUTH_TOKEN", token)

		handler, err := newServerHandler("127.0.0.1:18080")
		if err != nil {
			t.Fatalf("newServerHandler: %v", err)
		}
		for _, ep := range []string{"/api/logs", "/api/history", "/api/ledger?range=24h"} {
			req1 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep, nil)
			req1.Header.Set("Origin", "http://127.0.0.1:18080")
			req1.Header.Set("X-Babel-Auth-Token", token)
			rec1 := httptest.NewRecorder()
			handler.ServeHTTP(rec1, req1)
			if rec1.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d body=%s", ep, rec1.Code, rec1.Body.String())
			}
			assertVaryTokens(t, ep+" 200", rec1.Header(), "Authorization", "X-Babel-Auth-Token")

			req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep, nil)
			req304.Header.Set("Origin", "http://127.0.0.1:18080")
			req304.Header.Set("X-Babel-Auth-Token", token)
			req304.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
			rec304 := httptest.NewRecorder()
			handler.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified {
				t.Fatalf("GET %s conditional status=%d want 304", ep, rec304.Code)
			}
			assertVaryTokens(t, ep+" 304", rec304.Header(), "Authorization", "X-Babel-Auth-Token")
		}
	})
}
