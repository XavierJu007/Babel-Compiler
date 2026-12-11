package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestDeriveWrapUpstreams(t *testing.T) {
	noEnv := func(string) string { return "" }
	neverBabel := func(string) bool { return false }

	t.Run("unconfigured profile uses official anthropic/gemini defaults and omits openai", func(t *testing.T) {
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, noEnv, neverBabel)
		if got["anthropic"] != "https://api.anthropic.com" {
			t.Fatalf("anthropic=%q; want https://api.anthropic.com", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("gemini=%q; want https://generativelanguage.googleapis.com", got["gemini"])
		}
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected openai not to be derived when OPENAI_BASE_URL is empty, got %q", got["openai"])
		}
	})

	t.Run("inherits non-babel relay env vars", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "https://relay.example.com/v1",
			"ANTHROPIC_BASE_URL":     "https://claude-relay.example.com",
			"GOOGLE_GEMINI_BASE_URL": "https://gemini-relay.example.com",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if got["openai"] != env["OPENAI_BASE_URL"] || got["anthropic"] != env["ANTHROPIC_BASE_URL"] || got["gemini"] != env["GOOGLE_GEMINI_BASE_URL"] {
			t.Fatalf("expected env relays inherited, got %+v", got)
		}
	})

	t.Run("ignores env pointing back to babel and falls back to defaults", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "http://127.0.0.1:8080/v1",
			"ANTHROPIC_BASE_URL":     "http://127.0.0.1:8080",
			"GOOGLE_GEMINI_BASE_URL": "http://127.0.0.1:8080",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, func(string) bool { return true })
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected loopback babel OPENAI_BASE_URL to be ignored, got %q", got["openai"])
		}
		if got["anthropic"] != "https://api.anthropic.com" || got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected official defaults when env points to babel, got %+v", got)
		}
	})

	t.Run("skips all when profile sets UpstreamURL", func(t *testing.T) {
		env := map[string]string{"OPENAI_BASE_URL": "https://relay.example.com/v1"}
		got := deriveWrapUpstreams(Profile{UpstreamURL: "https://gateway.example.com"}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if len(got) != 0 {
			t.Fatalf("expected empty map when UpstreamURL is set, got %+v", got)
		}
	})

	t.Run("skips explicitly overridden protocol", func(t *testing.T) {
		explicit := map[string]bool{"anthropic": true}
		got := deriveWrapUpstreams(Profile{}, explicit, noEnv, neverBabel)
		if _, ok := got["anthropic"]; ok {
			t.Fatalf("expected explicit anthropic not to be derived, got %q", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected gemini still derived, got %+v", got)
		}
	})
}

func TestWrapLoopbackEnvURLAndStaleFallback(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// Allocate two closed ephemeral ports to guarantee no listener is running.
	allocUnusedAddr := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}

	deadDefaultAddr := allocUnusedAddr()
	oldDefault := defaultWrapReuseAddr
	defaultWrapReuseAddr = deadDefaultAddr
	t.Cleanup(func() { defaultWrapReuseAddr = oldDefault })

	deadTargetAddr := allocUnusedAddr()

	// Dead default Babel loopback URL -> treated as stale Babel and dropped.
	env := map[string]string{
		"OPENAI_BASE_URL":        "http://" + deadDefaultAddr + "/v1",
		"ANTHROPIC_BASE_URL":     "http://" + deadDefaultAddr,
		"GOOGLE_GEMINI_BASE_URL": "http://" + deadTargetAddr,
	}
	got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, func(raw string) bool {
		return isBabelWrapLoopbackEnvURL(raw, deadTargetAddr)
	})
	if _, ok := got["openai"]; ok {
		t.Fatalf("expected dead default Babel OPENAI_BASE_URL to be ignored, got %q", got["openai"])
	}
	if got["anthropic"] != "https://api.anthropic.com" {
		t.Fatalf("expected official anthropic default when stale Babel env set, got %q", got["anthropic"])
	}
	if got["gemini"] != "https://generativelanguage.googleapis.com" {
		t.Fatalf("expected official gemini default when stale target -serve env set, got %q", got["gemini"])
	}

	// Valid local relays on other ports (e.g. Ollama :11434 or httptest.Server) are preserved.
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer relaySrv.Close()

	relayEnv := map[string]string{
		"OPENAI_BASE_URL":    "http://127.0.0.1:11434/v1",
		"ANTHROPIC_BASE_URL": relaySrv.URL,
	}
	gotRelay := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return relayEnv[k] }, func(raw string) bool {
		return isBabelWrapLoopbackEnvURL(raw, deadTargetAddr)
	})
	if gotRelay["openai"] != "http://127.0.0.1:11434/v1" {
		t.Fatalf("expected Ollama local URL preserved, got %q", gotRelay["openai"])
	}
	if gotRelay["anthropic"] != relaySrv.URL {
		t.Fatalf("expected live httptest.Server local relay preserved, got %q", gotRelay["anthropic"])
	}

	// A live non-Babel upstream that happens to listen on defaultWrapReuseAddr is preserved.
	defaultWrapReuseAddr = relaySrv.Listener.Addr().String()
	if isBabelWrapLoopbackEnvURL(relaySrv.URL, "") {
		t.Fatalf("expected live non-Babel server on default port not to be treated as dead Babel proxy")
	}

	// A live Babel proxy on an ephemeral port is detected via instance proof and ignored.
	liveBabelAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()
	if !isBabelWrapLoopbackEnvURL("http://"+liveBabelAddr, "") {
		t.Fatalf("expected running Babel proxy %s to be detected", liveBabelAddr)
	}
}

func TestWrapLocalInterfaceIPProbeAndRemoteLANRejection(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var trapHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()
	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)

	var remoteLAN string
	for _, candidate := range []string{"10.254.254.254", "172.31.254.254", "192.168.254.254", "100.127.254.254"} {
		if ip := net.ParseIP(candidate); ip != nil && !isLocalInterfaceNetIP(ip) {
			remoteLAN = candidate
			break
		}
	}
	if remoteLAN == "" {
		t.Fatal("could not find unused private IP")
	}

	if _, _, ok := checkRunningBabelProxyWithToken(remoteLAN + ":18080"); ok {
		t.Fatalf("expected checkRunningBabelProxyWithToken(%s:18080) to reject remote LAN IP", remoteLAN)
	}
	if _, ok := fetchWrapProxyStatsVerified(remoteLAN+":18080", "dummy-token"); ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s:18080) to reject remote LAN IP", remoteLAN)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("remote LAN wrap probe hit HTTP_PROXY (%d hits)", trapHits.Load())
	}

	lanIPs := discoverLANIPv4s()
	if len(lanIPs) == 0 {
		t.Skip("no non-loopback local LAN interface IP available in this environment")
	}
	liveAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: net.JoinHostPort(lanIPs[0], "0"),
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(%s:0): %v", lanIPs[0], err)
	}
	defer shutdown()

	gotAddr, gotToken, ok := checkRunningBabelProxyWithToken(liveAddr)
	if !ok || gotAddr != liveAddr || gotToken == "" {
		t.Fatalf("checkRunningBabelProxyWithToken(%s) = (%q, len=%d, %v); want match", liveAddr, gotAddr, len(gotToken), ok)
	}
	if _, ok := fetchWrapProxyStatsVerified(liveAddr, gotToken); !ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s) with valid token to succeed", liveAddr)
	}
	if _, ok := fetchWrapProxyStatsVerified(liveAddr, "tampered-token-000000000000000000"); ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s) with tampered token to fail", liveAddr)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("local LAN wrap probe unexpectedly hit HTTP_PROXY (%d hits)", trapHits.Load())
	}
}
