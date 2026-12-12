package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func assertWeakETagFormat(t *testing.T, etag string) {
	t.Helper()
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) || len(etag) <= 4 {
		t.Fatalf("expected weak ETag format W/\"<hex>\", got %q", etag)
	}
}

func assertLocalAPISecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("Content-Security-Policy"); got != localDataCSP {
		t.Fatalf("CSP = %q; want %q", got, localDataCSP)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q; want nosniff", got)
	}
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q; want DENY", got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q; want no-store", got)
	}
	if !headerContainsToken(h.Values("Vary"), "Authorization") {
		t.Fatalf("expected Vary to include Authorization, got %v", h.Values("Vary"))
	}
}

func TestReadEndpointsWeakETagAnd304Lifecycle(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	// Seed deterministic state across logs, audit history, and savings buckets.
	appendProxyLog(ProxyLog{
		ID:        "etag-log-1",
		Timestamp: "12:00:00",
		Protocol:  "openai",
		Role:      "system",
		Original:  "original prompt text",
		Compiled:  "compiled prompt text",
		Decision:  "adopted",
	})
	recordProxyAuditHistory(ProxyLog{
		ID:            "etag-hist-1",
		Timestamp:     "12:00:00",
		Protocol:      "openai",
		Role:          "system",
		Original:      "original prompt text",
		Compiled:      "compiled prompt text",
		Decision:      "adopted",
		EstOrigTokens: 120,
		Ratio:         "120->60",
	})
	savingsHistory.record("proxy", 120, 60, time.Now())

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}

	endpoints := []struct {
		name   string
		path   string
		mutate func()
		altURL string
	}{
		{
			name: "logs",
			path: "/api/logs",
			mutate: func() {
				appendProxyLog(ProxyLog{
					ID:        "etag-log-2",
					Timestamp: "12:00:05",
					Protocol:  "anthropic",
					Role:      "user",
					Original:  "second prompt",
					Compiled:  "second compiled",
					Decision:  "adopted",
				})
			},
			altURL: "/api/logs?view=summary&page=1&page_size=5",
		},
		{
			name: "logs_detail",
			path: "/api/logs?id=etag-log-1",
			mutate: func() {
				clearProxyLogs()
				appendProxyLog(ProxyLog{
					ID:        "etag-log-1",
					Timestamp: "12:00:01",
					Protocol:  "openai",
					Role:      "system",
					Original:  "updated original prompt text",
					Compiled:  "updated compiled prompt text",
					Decision:  "adopted",
				})
			},
			altURL: "/api/logs",
		},
		{
			name: "history",
			path: "/api/history?view=summary&page=1&page_size=10",
			mutate: func() {
				recordProxyAuditHistory(ProxyLog{
					ID:            "etag-hist-2",
					Timestamp:     "12:00:05",
					Protocol:      "anthropic",
					Role:          "user",
					Original:      "second history original",
					Compiled:      "second history compiled",
					Decision:      "adopted",
					EstOrigTokens: 200,
					Ratio:         "200->100",
				})
			},
			altURL: "/api/history?view=summary&source=compile",
		},
		{
			name: "history_detail",
			path: "/api/history?id=etag-hist-1",
			mutate: func() {
				clearAuditHistory()
				recordProxyAuditHistory(ProxyLog{
					ID:            "etag-hist-1",
					Timestamp:     "12:00:09",
					Protocol:      "openai",
					Role:          "system",
					Original:      "updated history original",
					Compiled:      "updated history compiled",
					Decision:      "adopted",
					EstOrigTokens: 140,
					Ratio:         "140->70",
				})
			},
			altURL: "/api/history",
		},
		{
			name: "savings",
			path: "/api/savings?range=24h",
			mutate: func() {
				savingsHistory.record("compile", 300, 150, time.Now())
			},
			altURL: "/api/savings?range=7d",
		},
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			// 1. Initial GET -> 200 OK with weak ETag, valid JSON body, security headers.
			req1 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.path, nil)
			req1.Host = "127.0.0.1:18080"
			rec1 := httptest.NewRecorder()
			handler.ServeHTTP(rec1, req1)
			if rec1.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d; want 200 body=%s", ep.path, rec1.Code, rec1.Body.String())
			}
			etag1 := rec1.Header().Get("ETag")
			assertWeakETagFormat(t, etag1)
			assertLocalAPISecurityHeaders(t, rec1.Header())
			var doc map[string]any
			if err := json.Unmarshal(rec1.Body.Bytes(), &doc); err != nil {
				t.Fatalf("GET %s invalid JSON: %v", ep.path, err)
			}

			// 2. Exact matching If-None-Match -> 304 Not Modified, zero body, headers preserved.
			req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.path, nil)
			req304.Host = "127.0.0.1:18080"
			req304.Header.Set("If-None-Match", etag1)
			rec304 := httptest.NewRecorder()
			handler.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified {
				t.Fatalf("If-None-Match %s status=%d; want 304 body=%s", etag1, rec304.Code, rec304.Body.String())
			}
			if rec304.Body.Len() != 0 {
				t.Fatalf("304 response must have empty body, got %d bytes: %q", rec304.Body.Len(), rec304.Body.String())
			}
			if rec304.Header().Get("ETag") != etag1 {
				t.Fatalf("304 ETag = %q; want %q", rec304.Header().Get("ETag"), etag1)
			}
			assertLocalAPISecurityHeaders(t, rec304.Header())

			// 3. Comma-separated ETags, strong-form weak comparison, and "*" wildcard -> 304.
			strongEquiv := strings.TrimPrefix(etag1, "W/")
			for _, inm := range []string{
				`W/"stale-1", ` + etag1 + `, W/"stale-2"`,
				strongEquiv,
				"*",
			} {
				rMatch := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.path, nil)
				rMatch.Host = "127.0.0.1:18080"
				rMatch.Header.Set("If-None-Match", inm)
				wMatch := httptest.NewRecorder()
				handler.ServeHTTP(wMatch, rMatch)
				if wMatch.Code != http.StatusNotModified || wMatch.Body.Len() != 0 {
					t.Fatalf("If-None-Match=%q -> status=%d bodyLen=%d; want 304 empty", inm, wMatch.Code, wMatch.Body.Len())
				}
			}

			// 4. Mismatched If-None-Match -> 200 OK with full JSON body.
			reqMiss := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.path, nil)
			reqMiss.Host = "127.0.0.1:18080"
			reqMiss.Header.Set("If-None-Match", `W/"definitely-mismatched"`)
			recMiss := httptest.NewRecorder()
			handler.ServeHTTP(recMiss, reqMiss)
			if recMiss.Code != http.StatusOK || recMiss.Body.Len() == 0 {
				t.Fatalf("mismatched If-None-Match status=%d bodyLen=%d; want 200 non-empty", recMiss.Code, recMiss.Body.Len())
			}

			// 5. Different query params produce a distinct ETag.
			reqAlt := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.altURL, nil)
			reqAlt.Host = "127.0.0.1:18080"
			reqAlt.Header.Set("If-None-Match", etag1)
			recAlt := httptest.NewRecorder()
			handler.ServeHTTP(recAlt, reqAlt)
			if recAlt.Code != http.StatusOK || recAlt.Header().Get("ETag") == etag1 {
				t.Fatalf("query param change %s should miss ETag %s, got code=%d etag=%q", ep.altURL, etag1, recAlt.Code, recAlt.Header().Get("ETag"))
			}

			// 6. Underlying state mutation invalidates previous ETag -> 200 OK with new ETag.
			ep.mutate()
			reqAfter := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+ep.path, nil)
			reqAfter.Host = "127.0.0.1:18080"
			reqAfter.Header.Set("If-None-Match", etag1)
			recAfter := httptest.NewRecorder()
			handler.ServeHTTP(recAfter, reqAfter)
			if recAfter.Code != http.StatusOK || recAfter.Body.Len() == 0 {
				t.Fatalf("post-mutation status=%d bodyLen=%d; want 200 non-empty", recAfter.Code, recAfter.Body.Len())
			}
			etag2 := recAfter.Header().Get("ETag")
			assertWeakETagFormat(t, etag2)
			if etag2 == etag1 {
				t.Fatalf("expected ETag to change after mutation, stayed %q", etag2)
			}
		})
	}
}

func TestReadEndpointsAuthGuardBeforeETag304(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	const secret = "etag-auth-secret-token"
	t.Setenv("BABEL_AUTH_TOKEN", secret)

	appendProxyLog(ProxyLog{
		ID:        "auth-etag-log-1",
		Timestamp: "12:10:00",
		Protocol:  "openai",
		Role:      "system",
		Original:  "sensitive prompt",
		Compiled:  "compiled prompt",
		Decision:  "adopted",
	})
	recordProxyAuditHistory(ProxyLog{
		ID:            "auth-etag-hist-1",
		Timestamp:     "12:10:00",
		Protocol:      "openai",
		Role:          "system",
		Original:      "sensitive history",
		Compiled:      "compiled history",
		Decision:      "adopted",
		EstOrigTokens: 100,
		Ratio:         "100->50",
	})
	savingsHistory.record("proxy", 100, 50, time.Now())

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}
	directMux := newServerMux()

	for _, path := range []string{"/api/logs", "/api/history", "/api/savings"} {
		t.Run(path, func(t *testing.T) {
			// Authenticated prime to capture live ETag.
			authReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
			authReq.Host = "127.0.0.1:18080"
			authReq.Header.Set("Authorization", "Bearer "+secret)
			authRec := httptest.NewRecorder()
			handler.ServeHTTP(authRec, authReq)
			if authRec.Code != http.StatusOK {
				t.Fatalf("authenticated GET %s status=%d; want 200", path, authRec.Code)
			}
			validETag := authRec.Header().Get("ETag")
			assertWeakETagFormat(t, validETag)

			// Unauthenticated requests MUST return 401 even with matching ETag or "*".
			for _, inm := range []string{validETag, "*", `W/"stale", ` + validETag} {
				for _, runner := range []struct {
					name string
					h    http.Handler
				}{
					{"guarded_handler", handler},
					{"direct_mux", directMux},
				} {
					unauthReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
					unauthReq.Host = "127.0.0.1:18080"
					unauthReq.Header.Set("If-None-Match", inm)
					unauthRec := httptest.NewRecorder()
					runner.h.ServeHTTP(unauthRec, unauthReq)
					if unauthRec.Code != http.StatusUnauthorized {
						t.Fatalf("%s unauthenticated %s with If-None-Match=%q returned %d; want 401",
							runner.name, path, inm, unauthRec.Code)
					}
					if unauthRec.Header().Get("ETag") != "" {
						t.Fatalf("%s unauthenticated 401 leaked ETag %q", runner.name, unauthRec.Header().Get("ETag"))
					}
				}
			}

			// Wrong token with matching ETag also returns 401.
			wrongTokReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
			wrongTokReq.Host = "127.0.0.1:18080"
			wrongTokReq.Header.Set("X-Babel-Auth-Token", "wrong-secret")
			wrongTokReq.Header.Set("If-None-Match", validETag)
			wrongTokRec := httptest.NewRecorder()
			handler.ServeHTTP(wrongTokRec, wrongTokReq)
			if wrongTokRec.Code != http.StatusUnauthorized {
				t.Fatalf("wrong token %s returned %d; want 401", path, wrongTokRec.Code)
			}

			// Untrusted Host with valid token and matching ETag still returns 403.
			badHostReq := httptest.NewRequest(http.MethodGet, "http://evil.example:18080"+path, nil)
			badHostReq.Host = "evil.example:18080"
			badHostReq.Header.Set("Authorization", "Bearer "+secret)
			badHostReq.Header.Set("If-None-Match", validETag)
			badHostRec := httptest.NewRecorder()
			handler.ServeHTTP(badHostRec, badHostReq)
			if badHostRec.Code != http.StatusForbidden {
				t.Fatalf("untrusted host %s returned %d; want 403", path, badHostRec.Code)
			}

			// Valid X-Babel-Auth-Token + matching ETag -> 304 Not Modified, zero body.
			ok304Req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
			ok304Req.Host = "127.0.0.1:18080"
			ok304Req.Header.Set("X-Babel-Auth-Token", secret)
			ok304Req.Header.Set("If-None-Match", validETag)
			ok304Rec := httptest.NewRecorder()
			handler.ServeHTTP(ok304Rec, ok304Req)
			if ok304Rec.Code != http.StatusNotModified || ok304Rec.Body.Len() != 0 {
				t.Fatalf("authenticated 304 %s status=%d bodyLen=%d; want 304 empty", path, ok304Rec.Code, ok304Rec.Body.Len())
			}
			assertLocalAPISecurityHeaders(t, ok304Rec.Header())
		})
	}
}

func TestReadEndpointsETagConcurrentRace(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Setenv("BABEL_AUTH_TOKEN", "race-token")

	handler, err := newServerHandler("127.0.0.1:18080")
	if err != nil {
		t.Fatalf("newServerHandler: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if i%3 == 0 {
					appendProxyLog(ProxyLog{
						ID:        "race-log",
						Timestamp: "12:20:00",
						Protocol:  "openai",
						Role:      "user",
						Original:  "concurrent text",
						Compiled:  "compiled",
						Decision:  "adopted",
					})
					savingsHistory.record("proxy", 50, 20, time.Now())
				}
				for _, path := range []string{"/api/logs", "/api/history", "/api/savings?range=1h"} {
					req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
					req.Host = "127.0.0.1:18080"
					req.Header.Set("Authorization", "Bearer race-token")
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("worker %d GET %s code=%d", id, path, rec.Code)
						return
					}
					etag := rec.Header().Get("ETag")
					if etag == "" {
						t.Errorf("worker %d GET %s missing ETag", id, path)
						return
					}
					req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080"+path, nil)
					req2.Host = "127.0.0.1:18080"
					req2.Header.Set("Authorization", "Bearer race-token")
					req2.Header.Set("If-None-Match", etag)
					rec2 := httptest.NewRecorder()
					handler.ServeHTTP(rec2, req2)
					if rec2.Code != http.StatusNotModified && rec2.Code != http.StatusOK {
						t.Errorf("worker %d conditional GET %s code=%d", id, path, rec2.Code)
						return
					}
					if rec2.Code == http.StatusNotModified && rec2.Body.Len() != 0 {
						t.Errorf("worker %d 304 non-empty body on %s", id, path)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
