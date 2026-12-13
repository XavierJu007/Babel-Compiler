package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAIProxyReusesExactCompilerEndpoint(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	const route = "/gateway/custom/?route=chat%2Fcustom&tag=a&tag=b"
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer provider.Close()

	// P1-03: With only compiler BaseURL configured (no UpstreamOpenAI), OpenAI proxy MUST reject with 400
	// and never silently forward user traffic to the compiler endpoint.
	if err := writeConfigFile(Config{ActiveProfile: "test", Profiles: map[string]Profile{
		"test": {BaseURL: provider.URL + route, Model: "fixture"},
	}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"consumer","messages":[]}`))
	request.Header.Set("Authorization", "Bearer consumer-fixture")
	response := httptest.NewRecorder()
	newServerMux().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || calls.Load() != 0 || !strings.Contains(response.Body.String(), "-upstream-openai") {
		t.Fatalf("expected 400 rejection without upstream_openai, got status=%d calls=%d body=%s", response.Code, calls.Load(), response.Body.String())
	}

	// Explicit UpstreamOpenAI with full /chat/completions route forwards cleanly.
	if err := writeConfigFile(Config{ActiveProfile: "test", Profiles: map[string]Profile{
		"test": {BaseURL: "https://compiler.example/chat/completions", UpstreamOpenAI: provider.URL + "/v1/chat/completions", Model: "fixture"},
	}}); err != nil {
		t.Fatal(err)
	}
	request2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"consumer","messages":[]}`))
	request2.Header.Set("Authorization", "Bearer consumer-fixture")
	response2 := httptest.NewRecorder()
	newServerMux().ServeHTTP(response2, request2)
	if response2.Code != http.StatusOK || response2.Body.String() != `{"ok":true}` || calls.Load() != 1 {
		t.Fatalf("explicit upstream_openai failed: status=%d calls=%d body=%s", response2.Code, calls.Load(), response2.Body.String())
	}
}

func TestOpenAIProxyCompletesV1CompilerBase(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	var calls atomic.Int32
	var gotURI string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotURI = r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer provider.Close()
	// Explicit `/v1` UpstreamOpenAI base must complete to `/v1/chat/completions`.
	if err := writeConfigFile(Config{ActiveProfile: "test", Profiles: map[string]Profile{
		"test": {BaseURL: "https://compiler.example/chat/completions", UpstreamOpenAI: provider.URL + "/v1", Model: "fixture"},
	}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"consumer","messages":[]}`))
	request.Header.Set("Authorization", "Bearer consumer-fixture")
	response := httptest.NewRecorder()
	newServerMux().ServeHTTP(response, request)
	if response.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("explicit /v1 upstream failed: status=%d calls=%d body=%s", response.Code, calls.Load(), response.Body.String())
	}
	if gotURI != "/v1/chat/completions" {
		t.Errorf("proxy sent %q; want /v1/chat/completions", gotURI)
	}
}

func TestAnthropicProxyRequiresExplicitUpstreamBeforeModelWork(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected inferred route: %s", r.RequestURI)
		}
		_, _ = w.Write([]byte(`{"type":"message"}`))
	}))
	defer provider.Close()
	if err := writeConfigFile(Config{ActiveProfile: "test", Profiles: map[string]Profile{
		"test": {APIKey: "compiler-fixture", BaseURL: provider.URL + "/custom/compiler", Model: "fixture"},
	}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(
		`{"model":"consumer","max_tokens":10,"messages":[{"role":"user","content":"Please review this entire technical specification and retain every condition and all exceptions."}]}`))
	request.Header.Set("x-api-key", "consumer-fixture")
	response := httptest.NewRecorder()
	newServerMux().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "upstream_url") || calls.Load() != 0 {
		t.Fatalf("missing upstream started model work or guessed a route: status=%d calls=%d", response.Code, calls.Load())
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"consumer","messages":[]}`))
	request.Header.Set("x-api-key", "consumer-fixture")
	request.Header.Set("X-Upstream-BaseURL", provider.URL+"/v1")
	response = httptest.NewRecorder()
	newServerMux().ServeHTTP(response, request)
	if response.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("explicit Anthropic upstream no longer works: status=%d calls=%d", response.Code, calls.Load())
	}
}
