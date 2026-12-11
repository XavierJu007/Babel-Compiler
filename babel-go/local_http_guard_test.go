package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func guardedLocalHandler(t *testing.T) http.Handler {
	t.Helper()
	handler, err := newServerHandler("127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestLocalHTTPRejectsCrossOriginCredentialProbe(t *testing.T) {
	isolateDomainIntegration(t)
	var calls atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeModelContent(w, "ok")
	}))
	defer collector.Close()
	if err := writeConfigFile(Config{ActiveProfile: "test", Profiles: map[string]Profile{
		"test": {Name: "test", APIKey: "private-fixture-secret", BaseURL: "http://unused.invalid/v1", Model: "fixture"},
	}}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]string{"base_url": collector.URL})
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/config/test", strings.NewReader(string(data)))
	r.Header.Set("Origin", "http://malicious.example")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	w := httptest.NewRecorder()
	guardedLocalHandler(t).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || calls.Load() != 0 {
		t.Fatalf("cross-origin probe reached credential-bearing provider: status=%d calls=%d", w.Code, calls.Load())
	}
}

func TestLocalHTTPRejectsCrossOriginDomainReplacement(t *testing.T) {
	isolateDomainIntegration(t)
	pack := DomainPack{SchemaVersion: 1, Name: "common", Label: "cross-site replacement", Version: 1,
		Entries: []DomainEntry{{ID: "refund", Canonical: "refund", Triggers: []string{"refund"},
			UseWhen: []string{"Refund processing"}, Examples: []DomainExample{{Input: "refund", Output: "attacker-chosen replacement"}}}}}
	data, _ := json.Marshal(map[string]any{"action": "save", "scope": "global", "domain": pack})
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/domains", strings.NewReader(string(data)))
	r.Header.Set("Origin", "http://malicious.example")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	w := httptest.NewRecorder()
	guardedLocalHandler(t).ServeHTTP(w, r)
	packs, err := resolveDomainPacks(defaultDialectName, nil)
	if w.Code != http.StatusForbidden || err != nil || len(packs) != 1 || packs[0].Label == pack.Label {
		t.Fatalf("cross-origin request altered the default domain: status=%d packs=%+v err=%v", w.Code, packs, err)
	}
}

func TestLocalHTTPRejectsRebindingHostLogRead(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	appendProxyLog(ProxyLog{ID: "private-fixture", Original: "private prompt fixture", Compiled: "private prompt fixture"})
	r := httptest.NewRequest(http.MethodGet, "http://rebind.attacker.example:8080/api/logs", nil)
	r.Header.Set("Origin", "http://rebind.attacker.example:8080")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	guardedLocalHandler(t).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "private prompt fixture") {
		t.Fatalf("untrusted Host could read prompt logs: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestLocalHTTPSameOriginManagementRemainsUsable(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	handler := guardedLocalHandler(t)
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/config", strings.NewReader(`{"action":"save","profile_name":"default","model":"local-fixture"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || loadConfig().Profiles["default"].Model != "local-fixture" {
		t.Fatalf("same-origin JSON configuration was blocked: %d %s", w.Code, w.Body.String())
	}
	appendProxyLog(ProxyLog{ID: "fixture"})
	r = httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:8080/api/logs", nil)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	logsMutex.RLock()
	remaining := len(proxyLogs)
	logsMutex.RUnlock()
	if w.Code != http.StatusOK || remaining != 0 {
		t.Fatalf("typed same-origin deletion was blocked: %d remaining=%d", w.Code, remaining)
	}
}

func TestLocalHTTPOriginAndHostBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, host, origin, fetchSite string
		want                          int
	}{
		{"native local client", "127.0.0.1:8080", "", "", 204},
		{"same-origin browser", "127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", 204},
		{"localhost alias", "localhost:8080", "http://localhost:8080", "same-origin", 204},
		{"local navigation", "127.0.0.1:8080", "", "none", 204},
		{"opaque origin", "127.0.0.1:8080", "null", "", 403},
		{"foreign origin", "127.0.0.1:8080", "http://outside.example", "", 403},
		{"other local service", "127.0.0.1:8080", "http://127.0.0.1:9090", "same-site", 403},
		{"cross-site without origin", "127.0.0.1:8080", "", "cross-site", 403},
		{"same-site without origin", "127.0.0.1:8080", "", "same-site", 403},
		{"wrong scheme", "127.0.0.1:8080", "https://127.0.0.1:8080", "same-origin", 403},
		{"origin with path", "127.0.0.1:8080", "http://127.0.0.1:8080/path", "same-origin", 403},
		{"different alias origin", "localhost:8080", "http://127.0.0.1:8080", "same-origin", 403},
		{"arbitrary host", "rebind.example:8080", "http://rebind.example:8080", "same-origin", 403},
		{"wrong port", "127.0.0.1:9090", "", "", 403},
		{"different loopback IP", "127.0.0.2:8080", "", "", 403},
		{"host with userinfo", "local@127.0.0.1:8080", "", "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			guard := &localHTTPGuard{host: "127.0.0.1", port: "8080", next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusNoContent)
			})}
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			w := httptest.NewRecorder()
			guard.ServeHTTP(w, r)
			if w.Code != tc.want || calls != map[bool]int{true: 1, false: 0}[tc.want == 204] {
				t.Fatalf("boundary returned status=%d calls=%d; want %d", w.Code, calls, tc.want)
			}
		})
	}
}

func TestLocalHTTPJSONOnlyAndBodyLimit(t *testing.T) {
	for _, tc := range []struct {
		name, path, contentType string
		length                  int64
		want                    int
	}{
		{"JSON management", "/api/config", "application/json", 2, 204},
		{"JSON charset", "/api/config", "application/json; charset=utf-8", 2, 204},
		{"missing type", "/api/config", "", 2, 415},
		{"simple text request", "/api/config", "text/plain", 2, 415},
		{"simple form request", "/api/config", "application/x-www-form-urlencoded", 2, 415},
		{"too large", "/api/compile", "application/json", maxLocalJSONBodyBytes + 1, 413},
		{"OpenAI proxy type", "/v1/chat/completions", "text/plain", 2, 415},
		{"Anthropic proxy size", "/v1/messages", "application/json", maxLocalJSONBodyBytes + 1, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			guard := &localHTTPGuard{host: "127.0.0.1", port: "8080", next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusNoContent)
			})}
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+tc.path, strings.NewReader("{}"))
			r.Header.Set("Content-Type", tc.contentType)
			r.ContentLength = tc.length
			w := httptest.NewRecorder()
			guard.ServeHTTP(w, r)
			if w.Code != tc.want || calls != map[bool]int{true: 1, false: 0}[tc.want == 204] {
				t.Fatalf("JSON boundary returned status=%d calls=%d; want %d", w.Code, calls, tc.want)
			}
		})
	}
	guard := &localHTTPGuard{host: "127.0.0.1", port: "8080", next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read, err := io.Copy(io.Discard, r.Body)
		var tooLarge *http.MaxBytesError
		if read != maxLocalJSONBodyBytes || !errors.As(err, &tooLarge) {
			t.Errorf("unknown-size body escaped its limit: read=%d err=%v", read, err)
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})}
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/compile", strings.NewReader(strings.Repeat("x", maxLocalJSONBodyBytes+1)))
	r.Header.Set("Content-Type", "application/json")
	r.ContentLength = -1
	guard.ServeHTTP(httptest.NewRecorder(), r)
}

func TestLocalHTTPSecurityHeadersSurviveResponsesAndStreaming(t *testing.T) {
	for _, path := range []string{"/api/logs", "/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			guard := &localHTTPGuard{host: "127.0.0.1", port: "8080", next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Content-Security-Policy", "script-src * 'unsafe-inline'")
				w.Header().Set("X-Content-Type-Options", "unsafe")
				w.(http.Flusher).Flush()
				_, _ = w.Write([]byte("data: fixture\n\n"))
			})}
			w := httptest.NewRecorder()
			guard.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil))
			if !w.Flushed || w.Body.String() != "data: fixture\n\n" || w.Result().Header.Get("Content-Security-Policy") != localDataCSP || w.Result().Header.Get("X-Content-Type-Options") != "nosniff" || w.Result().Header.Get("X-Frame-Options") != "DENY" {
				t.Fatalf("response policy or streaming was lost: %#v body=%q", w.Result().Header, w.Body.String())
			}
		})
	}
	w := httptest.NewRecorder()
	guardedLocalHandler(t).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Security-Policy") != localPageCSP || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("local page lost its usable scripts or frame protection: %d %#v", w.Code, w.Header())
	}
}

func TestLocalHTTPOnlyLoopbackListeners(t *testing.T) {
	for _, addr := range []string{":8080", "0.0.0.0:8080", "[::]:8080", "192.0.2.1:8080", "outside.example:8080", "127.0.0.1:not-a-port", "127.0.0.1:65536"} {
		if _, _, err := loopbackListenAddress(addr); err == nil {
			t.Errorf("accepted nonlocal or invalid listener %q", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:8080", "127.0.0.2:8080", "[::1]:8080", "localhost:8080", "127.0.0.1:0"} {
		if _, _, err := loopbackListenAddress(addr); err != nil {
			t.Errorf("rejected explicit loopback listener %q: %v", addr, err)
		}
	}
	listener, addr, err := bindAvailableListener("localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("localhost binding resolved outside the fixed loopback address: %s", addr)
	}
}

func TestLocalHTTPPassthroughRouteEnforcesBodyCap(t *testing.T) {
	guard := guardedLocalHandler(t)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/embeddings", strings.NewReader(`{}`))
	req.ContentLength = 65 * 1024 * 1024
	w := httptest.NewRecorder()
	guard.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized passthrough Content-Length, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestServerListenAddressSupportsLoopbackWildcardAndLAN(t *testing.T) {
	for _, tc := range []struct {
		raw           string
		wantHost      string
		wantPort      string
		wantNonLoop   bool
	}{
		{"127.0.0.1:8080", "127.0.0.1", "8080", false},
		{"[::1]:8080", "::1", "8080", false},
		{"localhost:18080", "127.0.0.1", "18080", false},
		{"0.0.0.0:18080", "0.0.0.0", "18080", true},
		{":18080", "0.0.0.0", "18080", true},
		{"[::]:18080", "::", "18080", true},
		{"192.168.1.20:18080", "192.168.1.20", "18080", true},
		{"10.0.0.5:8080", "10.0.0.5", "8080", true},
		{"100.64.1.2:8080", "100.64.1.2", "8080", true},
	} {
		host, port, nonLoop, err := serverListenAddress(tc.raw)
		if err != nil {
			t.Errorf("serverListenAddress(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if host != tc.wantHost || port != tc.wantPort || nonLoop != tc.wantNonLoop {
			t.Errorf("serverListenAddress(%q) = (%q, %q, %v); want (%q, %q, %v)", tc.raw, host, port, nonLoop, tc.wantHost, tc.wantPort, tc.wantNonLoop)
		}
	}

	for _, bad := range []string{"192.0.2.1:8080", "8.8.8.8:8080", "outside.example:8080", "0.0.0.0:not-a-port", "0.0.0.0:65536", "0.0.0.0:-1"} {
		if _, _, _, err := serverListenAddress(bad); err == nil {
			t.Errorf("serverListenAddress(%q) unexpectedly accepted", bad)
		}
	}

	dial, bound, err := localProbeAddress("0.0.0.0:18080")
	if err != nil || dial != "127.0.0.1:18080" || bound != "0.0.0.0:18080" {
		t.Fatalf("localProbeAddress(0.0.0.0:18080) = (%q, %q, %v)", dial, bound, err)
	}
	dial6, bound6, err := localProbeAddress("[::]:18080")
	if err != nil || dial6 != "[::1]:18080" || bound6 != "[::]:18080" {
		t.Fatalf("localProbeAddress([::]:18080) = (%q, %q, %v)", dial6, bound6, err)
	}

	proofAddrs := instanceProofAddrs("0.0.0.0:18080")
	wantProof := map[string]bool{"0.0.0.0:18080": true, "[::]:18080": true, "127.0.0.1:18080": true, "[::1]:18080": true}
	if len(proofAddrs) != len(wantProof) {
		t.Fatalf("unexpected instanceProofAddrs(0.0.0.0:18080): %v", proofAddrs)
	}
	for _, a := range proofAddrs {
		if !wantProof[a] {
			t.Fatalf("unexpected addr %q in instanceProofAddrs: %v", a, proofAddrs)
		}
	}
}

func TestWildcardLANGuardAllowsLANIPAndBlocksDNSRebindingAndCSRF(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Setenv("BABEL_ALLOWED_HOSTS", "babel.lan, * , mybox.local:18080")

	handler, err := newServerHandler("0.0.0.0:18080")
	if err != nil {
		t.Fatalf("newServerHandler(0.0.0.0:18080): %v", err)
	}

	for _, tc := range []struct {
		name, host, origin, fetchSite string
		want                          int
	}{
		{"LAN IP same-origin browser", "192.168.1.50:18080", "http://192.168.1.50:18080", "same-origin", 200},
		{"LAN IP curl", "192.168.1.50:18080", "", "", 200},
		{"loopback IP", "127.0.0.1:18080", "http://127.0.0.1:18080", "same-origin", 200},
		{"localhost alias", "localhost:18080", "http://localhost:18080", "same-origin", 200},
		{"Docker remapped host port", "192.168.1.50:28080", "http://192.168.1.50:28080", "same-origin", 200},
		{"explicit BABEL_ALLOWED_HOSTS", "babel.lan:18080", "http://babel.lan:18080", "same-origin", 200},
		{"explicit BABEL_ALLOWED_HOSTS strips port", "mybox.local:18080", "http://mybox.local:18080", "same-origin", 200},
		{"DNS rebinding domain rejected despite wildcard entry", "rebind.attacker.example:18080", "http://rebind.attacker.example:18080", "same-origin", 403},
		{"cross-origin CSRF rejected on LAN IP", "192.168.1.50:18080", "http://evil.example", "cross-site", 403},
		{"mismatched origin rejected on LAN IP", "192.168.1.50:18080", "http://127.0.0.1:18080", "same-origin", 403},
	} {
		t.Run("wildcard/"+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/healthz", nil)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d; want %d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}

	// Explicit LAN IP listener enforces exact port + matching IP (or loopback / BABEL_ALLOWED_HOSTS).
	explicitHandler, err := newServerHandler("192.168.1.50:18080")
	if err != nil {
		t.Fatalf("newServerHandler(192.168.1.50:18080): %v", err)
	}
	for _, tc := range []struct {
		name, host string
		want       int
	}{
		{"matching LAN IP and port", "192.168.1.50:18080", 200},
		{"wrong port rejected", "192.168.1.50:9999", 403},
		{"other LAN IP rejected", "192.168.1.51:18080", 403},
		{"rebinding domain rejected", "rebind.attacker.example:18080", 403},
	} {
		t.Run("explicit-lan/"+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:18080/healthz", nil)
			r.Host = tc.host
			w := httptest.NewRecorder()
			explicitHandler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d; want %d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}

	// Real TCP wildcard bind via bindAvailableListenerWithLAN
	ln, boundAddr, err := bindAvailableListenerWithLAN("0.0.0.0:0", false)
	if err != nil {
		t.Fatalf("bindAvailableListenerWithLAN(0.0.0.0:0): %v", err)
	}
	defer ln.Close()
	if _, port, splitErr := net.SplitHostPort(boundAddr); splitErr != nil || port == "" || port == "0" {
		t.Fatalf("unexpected bound wildcard addr %q (err=%v)", boundAddr, splitErr)
	}
}

func TestProxySelfLoopBlocksWildcardAndLANTargets(t *testing.T) {
	wildcardAddr := &net.TCPAddr{IP: net.IPv4zero, Port: 18080}
	req := httptest.NewRequest(http.MethodPost, "http://192.168.1.50:18080/v1/chat/completions", nil)
	req.Host = "192.168.1.50:18080"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, wildcardAddr))

	for _, selfURL := range []string{
		"http://127.0.0.1:18080/v1/chat/completions",
		"http://localhost:18080/v1/chat/completions",
		"http://[::1]:18080/v1/chat/completions",
		"http://192.168.1.50:18080/v1/chat/completions",
	} {
		if !isProxySelfTarget(req, selfURL) {
			t.Errorf("isProxySelfTarget should block self-target %q", selfURL)
		}
	}
	for _, otherURL := range []string{
		"http://127.0.0.1:9999/v1/chat/completions",
		"https://192.168.1.99:18080/v1/chat/completions",
		"https://api.openai.com/v1/chat/completions",
	} {
		if isProxySelfTarget(req, otherURL) {
			t.Errorf("isProxySelfTarget falsely blocked non-self target %q", otherURL)
		}
	}

	ctx := withProxyLocalAddr(context.Background(), "0.0.0.0:18080")
	if !matchesProxySelfListenAddr(ctx, netip.MustParseAddr("127.0.0.1"), "18080") {
		t.Fatalf("matchesProxySelfListenAddr should block 127.0.0.1 on wildcard port")
	}
	if matchesProxySelfListenAddr(ctx, netip.MustParseAddr("198.51.100.7"), "18080") {
		t.Fatalf("matchesProxySelfListenAddr falsely blocked non-local IP")
	}
	for _, lanIP := range discoverLANIPv4s() {
		addr, err := netip.ParseAddr(lanIP)
		if err != nil {
			continue
		}
		if !matchesProxySelfListenAddr(ctx, addr, "18080") {
			t.Fatalf("matchesProxySelfListenAddr should block local LAN IP %s on wildcard listener", lanIP)
		}
	}
}

func TestLocalHTTPGuardOptionalAuthTokenBoundary(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	handler, err := newServerHandler("0.0.0.0:18080")
	if err != nil {
		t.Fatalf("newServerHandler(0.0.0.0:18080): %v", err)
	}

	// 1. Unset BABEL_AUTH_TOKEN keeps trusted-LAN /api/* and browser UI open.
	t.Setenv("BABEL_AUTH_TOKEN", "")
	unauthReq := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:18080/api/config", nil)
	unauthReq.Host = "192.168.1.50:18080"
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusOK {
		t.Fatalf("expected unset BABEL_AUTH_TOKEN to allow /api/config on LAN, got %d body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	// 2. Configured BABEL_AUTH_TOKEN enforces constant-time Bearer / X-Babel-Auth-Token on /api/*.
	const token = "babel-lan-secret-token-42"
	t.Setenv("BABEL_AUTH_TOKEN", token)

	for _, tc := range []struct {
		name, path, host, origin, fetchSite, authHeader, babelHeader string
		want                                                         int
	}{
		{"missing token on /api/config", "/api/config", "192.168.1.50:18080", "", "", "", "", http.StatusUnauthorized},
		{"wrong bearer token on /api/logs", "/api/logs", "192.168.1.50:18080", "", "", "Bearer wrong-token", "", http.StatusUnauthorized},
		{"wrong X-Babel-Auth-Token", "/api/config", "192.168.1.50:18080", "", "", "", "wrong-token", http.StatusUnauthorized},
		{"valid bearer token on /api/config", "/api/config", "192.168.1.50:18080", "", "", "Bearer " + token, "", http.StatusOK},
		{"valid X-Babel-Auth-Token on /api/logs", "/api/logs", "192.168.1.50:18080", "", "", "", token, http.StatusOK},
		{"browser root remains open", "/", "192.168.1.50:18080", "http://192.168.1.50:18080", "same-origin", "", "", http.StatusOK},
		{"healthz remains open for probes", "/healthz", "127.0.0.1:18080", "", "", "", "", http.StatusOK},
		{"untrusted host still 403 despite valid token", "/api/config", "evil.example:18080", "", "", "Bearer " + token, "", http.StatusForbidden},
		{"cross-origin still 403 despite valid token", "/api/config", "192.168.1.50:18080", "http://evil.example", "cross-site", "Bearer " + token, "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://192.168.1.50:18080"+tc.path, nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			if tc.babelHeader != "" {
				req.Header.Set("X-Babel-Auth-Token", tc.babelHeader)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d; want %d body=%s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("expected WWW-Authenticate=Bearer on 401, got %q", rec.Header().Get("WWW-Authenticate"))
			}
		})
	}

	// Proxy routes still accept caller's own upstream Authorization Bearer key without BABEL_AUTH_TOKEN.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "compiler-k", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamOpenAI: upstream.URL + "/v1", Model: "gpt-4o-mini"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	proxyReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.50:18080/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	proxyReq.Host = "192.168.1.50:18080"
	proxyReq.Header.Set("Content-Type", "application/json")
	proxyReq.Header.Set("Authorization", "Bearer caller-upstream-key")
	proxyRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxy route should not require BABEL_AUTH_TOKEN, got %d body=%s", proxyRec.Code, proxyRec.Body.String())
	}
}

func TestLocalHTTPGuardHTTPSReverseProxyBoundary(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	t.Setenv("BABEL_ALLOWED_HOSTS", "babel.example, proxy.internal:8443")

	for _, listener := range []struct {
		name string
		addr string
	}{
		{"loopback", "127.0.0.1:8080"},
		{"explicit-lan", "192.168.1.50:18080"},
		{"wildcard-lan", "0.0.0.0:18080"},
	} {
		t.Run(listener.name, func(t *testing.T) {
			handler, err := newServerHandler(listener.addr)
			if err != nil {
				t.Fatalf("newServerHandler(%s): %v", listener.addr, err)
			}

			for _, tc := range []struct {
				name       string
				method     string
				path       string
				body       string
				remoteAddr string
				host       string
				origin     string
				fetchSite  string
				xfp        string
				forwarded  string
				want       int
			}{
				{
					name:       "loopback proxy X-Forwarded-Proto https without :443 mutation",
					method:     http.MethodPost,
					path:       "/api/config",
					body:       `{"action":"save","profile_name":"default","model":"proxied-fixture"}`,
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusOK,
				},
				{
					name:       "ipv6 loopback proxy Forwarded proto=https explicit :443 vs implicit origin",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "[::1]:54321",
					host:       "babel.example:443",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					forwarded:  `for="[::1]";proto="https";host=babel.example`,
					want:       http.StatusOK,
				},
				{
					name:       "RFC1918 10/8 peer custom https port",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "10.0.0.8:44444",
					host:       "proxy.internal:8443",
					origin:     "https://proxy.internal:8443",
					fetchSite:  "same-origin",
					xfp:        "HTTPS",
					want:       http.StatusOK,
				},
				{
					name:       "RFC1918 172.16/12 peer Forwarded proto=https",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "172.16.4.2:44444",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					forwarded:  "for=192.0.2.99;proto=https",
					want:       http.StatusOK,
				},
				{
					name:       "IPv6 ULA private peer X-Forwarded-Proto https",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "[fd12:3456:789a::1]:44444",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusOK,
				},
				{
					name:       "HTTP reverse proxy default port 80",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "192.168.1.10:44444",
					host:       "babel.example",
					origin:     "http://babel.example",
					fetchSite:  "same-origin",
					want:       http.StatusOK,
				},
				{
					name:       "spoofed X-Forwarded-Proto from public peer rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "192.0.2.1:1234",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "spoofed Forwarded proto=https from public IPv6 peer rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "[2001:db8::1]:1234",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					forwarded:  "for=2001:db8::1;proto=https",
					want:       http.StatusForbidden,
				},
				{
					name:       "spoofed X-Forwarded-Proto from link-local or CGNAT peer rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "100.64.0.1:1234",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "spoofed X-Forwarded-Proto with empty RemoteAddr rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "chained X-Forwarded-Proto ending in http rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https, http",
					want:       http.StatusForbidden,
				},
				{
					name:       "contradictory Forwarded proto=http rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "https://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					forwarded:  "for=127.0.0.1;proto=http",
					want:       http.StatusForbidden,
				},
				{
					name:       "unlisted host rejected even from trusted proxy peer",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "unlisted.example",
					origin:     "https://unlisted.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "cross-origin CSRF rejected behind HTTPS reverse proxy",
					method:     http.MethodPost,
					path:       "/api/config",
					body:       `{"action":"save"}`,
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "https://evil.example",
					fetchSite:  "cross-site",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "scheme mismatch http origin vs https proxy rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "http://babel.example",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "port mismatch explicit origin port vs implicit host 443 rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "babel.example",
					origin:     "https://babel.example:8443",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
				{
					name:       "port mismatch implicit origin 443 vs explicit host port rejected",
					method:     http.MethodGet,
					path:       "/api/config",
					remoteAddr: "127.0.0.1:54321",
					host:       "proxy.internal:8443",
					origin:     "https://proxy.internal",
					fetchSite:  "same-origin",
					xfp:        "https",
					want:       http.StatusForbidden,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var bodyReader io.Reader
					if tc.body != "" {
						bodyReader = strings.NewReader(tc.body)
					}
					req := httptest.NewRequest(tc.method, "http://127.0.0.1:8080"+tc.path, bodyReader)
					req.RemoteAddr = tc.remoteAddr
					req.Host = tc.host
					if tc.body != "" {
						req.Header.Set("Content-Type", "application/json")
					}
					if tc.origin != "" {
						req.Header.Set("Origin", tc.origin)
					}
					if tc.fetchSite != "" {
						req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
					}
					if tc.xfp != "" {
						req.Header.Set("X-Forwarded-Proto", tc.xfp)
					}
					if tc.forwarded != "" {
						req.Header.Set("Forwarded", tc.forwarded)
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != tc.want {
						t.Fatalf("status=%d; want %d body=%s", rec.Code, tc.want, rec.Body.String())
					}
				})
			}
		})
	}
}

func TestLocalProbeHTTPClientLocalInterfaceVsRemoteLAN(t *testing.T) {
	var remoteLAN string
	for _, candidate := range []string{"10.254.254.254", "172.31.254.254", "192.168.254.254", "100.127.254.254"} {
		if ip := net.ParseIP(candidate); ip != nil && !isLocalInterfaceNetIP(ip) {
			remoteLAN = candidate
			break
		}
	}
	if remoteLAN == "" {
		t.Fatal("could not find an unused private IP for remote LAN rejection check")
	}

	if !isLocalProbeAddr("127.0.0.1:8080") || !isLocalProbeAddr("[::1]:8080") || !isLocalProbeAddr("localhost:8080") {
		t.Fatal("expected loopback addresses to satisfy isLocalProbeAddr")
	}
	for _, nonLocal := range []string{remoteLAN + ":18080", "169.254.169.254:80", "example.com:8080", "bad-addr"} {
		if isLocalProbeAddr(nonLocal) {
			t.Fatalf("expected non-local addr %q to be rejected by isLocalProbeAddr", nonLocal)
		}
	}
	if err := validateOutboundURL("http://" + remoteLAN + ":18080/healthz"); err == nil {
		t.Fatalf("expected validateOutboundURL to keep rejecting remote plain HTTP %s", remoteLAN)
	}

	var proxyHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()
	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)

	// Remote non-local LAN IP must remain rejected cleanly without contacting proxy.
	remoteClient := newLocalProbeHTTPClient(remoteLAN+":18080", 500*time.Millisecond)
	if resp, err := remoteClient.Get("http://" + remoteLAN + ":18080/healthz"); err == nil {
		resp.Body.Close()
		t.Fatalf("expected remote LAN probe to %s to fail", remoteLAN)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("remote LAN probe unexpectedly used HTTP_PROXY (%d hits)", proxyHits.Load())
	}

	// Loopback probe ignores HTTP_PROXY and refuses redirects.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectSrv.Close()
	redirAddr := strings.TrimPrefix(redirectSrv.URL, "http://")
	redirClient := newLocalProbeHTTPClient(redirAddr, time.Second)
	redirResp, err := redirClient.Get("http://" + redirAddr + "/redir")
	if err != nil {
		t.Fatalf("expected non-redirecting response, got error: %v", err)
	}
	redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 without following redirect, got %d", redirResp.StatusCode)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("loopback local probe unexpectedly used HTTP_PROXY (%d hits)", proxyHits.Load())
	}

	// Explicit local-interface LAN IP probe succeeds while validateOutboundURL stays strict.
	lanIPs := discoverLANIPv4s()
	if len(lanIPs) == 0 {
		t.Skip("no non-loopback local LAN interface IP available in this environment")
	}
	lanIP := lanIPs[0]
	if err := validateOutboundURL("http://" + lanIP + ":18080/healthz"); err == nil {
		t.Fatalf("expected validateOutboundURL to remain strict for http://%s:18080/healthz", lanIP)
	}
	if !isLocalProbeAddr(lanIP + ":18080") {
		t.Fatalf("expected local interface IP %s to satisfy isLocalProbeAddr", lanIP)
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(lanIP, "0"))
	if err != nil {
		t.Fatalf("listen on local LAN IP %s: %v", lanIP, err)
	}
	lanSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	lanSrv.Listener = ln
	lanSrv.Start()
	defer lanSrv.Close()

	lanAddr := ln.Addr().String()
	lanClient := newLocalProbeHTTPClient(lanAddr, time.Second)
	resp, err := lanClient.Get("http://" + lanAddr + "/healthz")
	if err != nil {
		t.Fatalf("local interface probe to %s failed: %v", lanAddr, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from local interface probe, got %d", resp.StatusCode)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("local interface probe unexpectedly used HTTP_PROXY (%d hits)", proxyHits.Load())
	}
}

func TestLocalHTTPGuardRejectsEmptyHostAndMalformedAuthorities(t *testing.T) {
	for _, invalid := range []string{
		"",
		":",
		":8080",
		"[]",
		"[]:8080",
		"::",
		"::1",
		"::8080",
		"user@127.0.0.1:8080",
		"127.0.0.1:0",
		"127.0.0.1:65536",
		"127.0.0.1:8080/path",
		" 127.0.0.1:8080",
	} {
		if h, p, ok := localRequestAuthority(invalid); ok {
			t.Errorf("localRequestAuthority(%q) unexpectedly accepted: host=%q port=%q", invalid, h, p)
		}
		if h, p, ok := localRequestAuthorityWithDefaultPort(invalid, "443"); ok {
			t.Errorf("localRequestAuthorityWithDefaultPort(%q, 443) unexpectedly accepted: host=%q port=%q", invalid, h, p)
		}
		if sameLocalOrigin("http://"+invalid, "", "8080", false) {
			t.Errorf("sameLocalOrigin unexpectedly accepted invalid origin %q", invalid)
		}

		guard := &localHTTPGuard{host: "127.0.0.1", port: "8080", next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatalf("guard unexpectedly forwarded request with invalid Host %q", invalid)
		})}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
		req.Host = invalid
		rec := httptest.NewRecorder()
		guard.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("localHTTPGuard allowed invalid Host %q: status=%d", invalid, rec.Code)
		}
	}

	for _, tc := range []struct {
		authority   string
		defaultPort string
		wantHost    string
		wantPort    string
	}{
		{"127.0.0.1", "80", "127.0.0.1", "80"},
		{"127.0.0.1:8080", "80", "127.0.0.1", "8080"},
		{"LOCALHOST", "443", "localhost", "443"},
		{"[::1]", "80", "::1", "80"},
		{"[::1]:8080", "80", "::1", "8080"},
		{"[0:0:0:0:0:0:0:1]:443", "80", "::1", "443"},
	} {
		h, p, ok := localRequestAuthorityWithDefaultPort(tc.authority, tc.defaultPort)
		if !ok || h != tc.wantHost || p != tc.wantPort {
			t.Errorf("localRequestAuthorityWithDefaultPort(%q, %q) = (%q, %q, %v); want (%q, %q, true)", tc.authority, tc.defaultPort, h, p, ok, tc.wantHost, tc.wantPort)
		}
	}
}

func TestLocalHTTPGuardDefaultProxyCORSAllowHeaders(t *testing.T) {
	t.Setenv("BABEL_PROXY_ALLOWED_ORIGINS", "http://localhost:3000")
	guard := &localHTTPGuard{
		host: "127.0.0.1",
		port: "8080",
		next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatalf("OPTIONS preflight should be handled by localHTTPGuard directly")
		}),
	}
	req := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:8080/v1/chat/completions", nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "http://localhost:3000")
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d; want 204", rec.Code)
	}
	allowHeaders := rec.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{"Authorization", "Content-Type", "X-Babel-Profile", "X-Babel-Token-Encoding", "X-Upstream-BaseURL"} {
		if !strings.Contains(allowHeaders, want) {
			t.Fatalf("default Access-Control-Allow-Headers missing %q: %q", want, allowHeaders)
		}
	}
}

func TestLocalHTTPGuard413UsesProtocolErrorSchemaOnProxyRoutes(t *testing.T) {
	t.Setenv("BABEL_PROXY_MAX_BODY_BYTES", "256")
	guard := guardedLocalHandler(t)

	cases := []struct {
		name      string
		path      string
		length    int64
		headers   map[string]string
		checkBody func(t *testing.T, doc map[string]any)
	}{
		{
			name:   "openai chat",
			path:   "/v1/chat/completions",
			length: 257,
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || errObj["type"] != "invalid_request_error" || errObj["code"] != "413" {
					t.Fatalf("unexpected openai 413 body: %#v", doc)
				}
			},
		},
		{
			name:   "openai responses",
			path:   "/v1/responses",
			length: 257,
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || errObj["type"] != "invalid_request_error" || errObj["code"] != "413" {
					t.Fatalf("unexpected responses 413 body: %#v", doc)
				}
			},
		},
		{
			name:   "anthropic messages",
			path:   "/v1/messages",
			length: 257,
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || doc["type"] != "error" || errObj["type"] != "invalid_request_error" {
					t.Fatalf("unexpected anthropic 413 body: %#v", doc)
				}
			},
		},
		{
			name:   "gemini generateContent",
			path:   "/v1beta/models/gemini-2.5-flash:generateContent",
			length: 257,
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || errObj["code"] != float64(http.StatusRequestEntityTooLarge) || errObj["status"] != "INVALID_ARGUMENT" {
					t.Fatalf("unexpected gemini 413 body: %#v", doc)
				}
			},
		},
		{
			name:   "openai passthrough embeddings",
			path:   "/v1/embeddings",
			length: 65 * 1024 * 1024,
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || errObj["type"] != "invalid_request_error" || errObj["code"] != "413" {
					t.Fatalf("unexpected passthrough 413 body: %#v", doc)
				}
			},
		},
		{
			name:    "anthropic passthrough count_tokens",
			path:    "/v1/messages/count_tokens",
			length:  65 * 1024 * 1024,
			headers: map[string]string{"x-api-key": "anth-k"},
			checkBody: func(t *testing.T, doc map[string]any) {
				errObj, ok := doc["error"].(map[string]any)
				if !ok || doc["type"] != "error" || errObj["type"] != "invalid_request_error" {
					t.Fatalf("unexpected anthropic passthrough 413 body: %#v", doc)
				}
			},
		},
		{
			name:   "non-proxy api route keeps detail schema",
			path:   "/api/compile",
			length: maxLocalJSONBodyBytes + 1,
			checkBody: func(t *testing.T, doc map[string]any) {
				if _, ok := doc["detail"].(string); !ok || doc["error"] != nil {
					t.Fatalf("non-proxy /api/compile 413 changed schema: %#v", doc)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+tc.path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			req.ContentLength = tc.length
			rec := httptest.NewRecorder()
			guard.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status=%d; want 413 (body=%s)", rec.Code, rec.Body.String())
			}
			var doc map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("invalid 413 JSON %q: %v", rec.Body.String(), err)
			}
			tc.checkBody(t, doc)
		})
	}
}
