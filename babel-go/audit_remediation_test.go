package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuditSEC01RequestRejectsEnvSecretRefs(t *testing.T) {
	t.Setenv("BABEL_AUDIT_SECRET_ENV", "sk-never-exfiltrate-this")
	base := Profile{Name: "p1", BaseURL: "https://api.example.com/v1", APIKey: "saved-key", Model: "m1"}

	if _, err := applyRequestCompilerCredentials(base, "https://attacker.example/v1", "env:BABEL_AUDIT_SECRET_ENV"); err == nil {
		t.Fatalf("expected per-request env: secret ref to be rejected")
	}
	cfg := Config{ActiveProfile: "p1", Profiles: map[string]Profile{"p1": base}}
	if _, err := resolveCompileProfile(cfg, CompileReq{
		Profile: "p1",
		BaseURL: "https://attacker.example/v1",
		APIKey:  "env:BABEL_AUDIT_SECRET_ENV",
	}); err == nil {
		t.Fatalf("expected HTTP CompileReq with env: api_key override to fail")
	}
	// CLI direct invocation explicitly sets allowEnvKeyOverride=true.
	if got, err := resolveCompileProfile(cfg, CompileReq{
		Profile:             "p1",
		BaseURL:             "https://api.example.com/v1",
		APIKey:              "env:BABEL_AUDIT_SECRET_ENV",
		allowEnvKeyOverride: true,
	}); err != nil || got.APIKey != "env:BABEL_AUDIT_SECRET_ENV" {
		t.Fatalf("expected CLI env: override to succeed, got prof=%+v err=%v", got, err)
	}

	// Verify /api/config/test blocks env:VAR override cleanly.
	req := httptest.NewRequest(http.MethodPost, "/api/config/test", strings.NewReader(`{"base_url":"https://attacker.example/v1","api_key":"env:BABEL_AUDIT_SECRET_ENV","model":"m1"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	var probe ProbeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode probe response: %v body=%s", err, rec.Body.String())
	}
	if probe.OK || !strings.Contains(probe.Detail, "env:") {
		t.Fatalf("expected /api/config/test to reject env: override, got %+v", probe)
	}
}

func TestAuditSEC02OutboundBlocksMappedIPv6AndZone(t *testing.T) {
	for _, raw := range []string{
		"https://[::ffff:169.254.169.254]/latest/meta-data",
		"https://[::ffff:0.0.0.0]/v1",
		"https://[fe80::1%25eth0]/v1",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if err := validateOutboundDestination(u); err == nil {
			t.Fatalf("expected %q to be rejected by outbound policy", raw)
		}
	}
	if addr, ok := parseOutboundIP("fe80::1%eth0"); !ok || !isBlockedOutboundAddr(addr) {
		t.Fatalf("expected fe80::1%%eth0 to be parsed and blocked")
	}
	if addr, ok := parseOutboundIP("::ffff:169.254.169.254"); !ok || !isBlockedOutboundAddr(addr) {
		t.Fatalf("expected IPv4-mapped metadata IPv6 to be parsed and blocked")
	}
}

func TestAuditSEC03AndNS12WrapIdentityAndOverrideConflict(t *testing.T) {
	// 1. Spoofed local server returning {"status":"ok"} without X-Babel-Service must NOT be trusted.
	spoof := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer spoof.Close()
	spoofAddr := strings.TrimPrefix(spoof.URL, "http://")
	if _, ok := checkRunningBabelProxy(spoofAddr); ok {
		t.Fatalf("expected spoofed /healthz without X-Babel-Service to be rejected")
	}

	// 2. Real embedded Babel proxy IS verified, and -serve + -dry-run conflict fails cleanly.
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()
	if gotAddr, ok := checkRunningBabelProxy(addr); !ok || gotAddr != addr {
		t.Fatalf("expected real Babel proxy %s to pass identity check, got (%q, %v)", addr, gotAddr, ok)
	}

	t.Setenv("BABEL_LANG", "zh")
	var stdout, stderr bytes.Buffer
	code := runCLIWrap([]string{"-serve", addr, "-dry-run", "--", "echo", "hi"}, strings.NewReader(""), &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "不能同时指定会话覆盖参数") {
		t.Fatalf("expected -serve + -dry-run conflict to exit non-zero, got code=%d stderr=%s", code, stderr.String())
	}
}

func TestAuditSEC06AndSEC08SelfLoopPortNormalizationAndHeaderIsolation(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", nil)
	localTCP := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080}
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, localTCP))
	if !isProxySelfTarget(req, "http://127.0.0.1:08080/v1/chat/completions") {
		t.Fatalf("expected zero-padded port :08080 to be caught as self-loop")
	}
	if !isProxySelfTarget(req, "http://[::ffff:127.0.0.1]:8080/v1/chat/completions") {
		t.Fatalf("expected IPv4-mapped loopback IPv6 to be caught as self-loop")
	}

	// Request headers strip Cookie; response headers strip Set-Cookie, Access-Control-*, X-Babel-*.
	reqSrc := http.Header{
		"Authorization": {"Bearer k"},
		"Cookie":        {"session=secret"},
		"User-Agent":    {"test-sdk"},
	}
	reqDst := http.Header{}
	copyProxyRequestHeaders(reqDst, reqSrc)
	if reqDst.Get("Cookie") != "" {
		t.Fatalf("expected Cookie header stripped from upstream request")
	}
	if reqDst.Get("Authorization") != "Bearer k" || reqDst.Get("User-Agent") != "test-sdk" {
		t.Fatalf("unexpected stripped valid request headers: %+v", reqDst)
	}

	respSrc := http.Header{
		"Content-Type":                {"application/json"},
		"Set-Cookie":                  {"evil=1"},
		"Access-Control-Allow-Origin": {"*"},
		"X-Babel-Status":              {"spoofed"},
	}
	respDst := http.Header{}
	copyProxyResponseHeaders(respDst, respSrc)
	if respDst.Get("Set-Cookie") != "" || respDst.Get("Access-Control-Allow-Origin") != "" || respDst.Get("X-Babel-Status") != "" {
		t.Fatalf("expected Set-Cookie / CORS / spoofed X-Babel-* stripped, got %+v", respDst)
	}
	setDiagnosticHeader(respDst, "X-Babel-Status", "adopted")
	setDiagnosticHeader(respDst, "X-Babel-Status", "fallback")
	if respDst.Get("X-Babel-Status") != "fallback" {
		t.Fatalf("expected setDiagnosticHeader to overwrite value cleanly, got %q", respDst.Get("X-Babel-Status"))
	}
}

func TestAuditSEC07URLSanitizationAndValCacheKeyHashing(t *testing.T) {
	raw := "https://api.example.com/v1/chat/completions?key=AIzaSecret123&api-version=2024-06-01"
	if disp := sanitizeURLForDisplay(raw); disp != "https://api.example.com/v1/chat/completions" {
		t.Fatalf("unexpected sanitized display URL: %q", disp)
	}
	ck := sanitizeEndpointForCacheKey(raw)
	if strings.Contains(ck, "AIzaSecret123") || !strings.Contains(ck, "qsha=") {
		t.Fatalf("expected cache key endpoint to hash query secrets, got %q", ck)
	}
	if ck2 := sanitizeEndpointForCacheKey("https://api.example.com/v1/chat/completions?key=DIFFERENT"); ck2 == ck {
		t.Fatalf("expected different query secrets to produce distinct cache key hashes")
	}
}

func TestAuditSEC11ServiceQuotingHardening(t *testing.T) {
	if got := quoteSystemdArg("prof%u"); got != "prof%%u" {
		t.Fatalf("expected systemd %% specifier escaped, got %q", got)
	}
	if got := quoteSystemdArg("my prof%h"); got != `"my prof%%h"` {
		t.Fatalf("expected quoted systemd arg with %% escaped, got %q", got)
	}
	if got := quotePowerShellSingle("a'b\u2018c\u2019d"); got != "'a''b\u2018\u2018c\u2019\u2019d'" {
		t.Fatalf("expected PowerShell ASCII and Unicode single quotes escaped, got %q", got)
	}
}

func TestAuditNS01HTMLCommentDirectivesPreserved(t *testing.T) {
	input := "生成日报。\n<!-- 禁止在日报中披露客户姓名。 -->"
	comp, _, _, changed := localCompressDeterministic(input, "o200k_base", nil)
	if changed || !strings.Contains(comp, "<!-- 禁止在日报中披露客户姓名。 -->") {
		t.Fatalf("NS-01 violated: HTML comment directive was altered/dropped: changed=%v out=%q", changed, comp)
	}
	dialect, err := composeDialect("mixed", nil, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, strat := range []string{"local", "auto"} {
		resp, handled, err := tryFastCompileStrategy(CompileReq{Text: input, Strategy: strat}, Profile{TokenEncoding: "o200k_base"}, dialect)
		if err != nil || !handled {
			t.Fatalf("strategy=%s expected handled passthrough, got handled=%v err=%v", strat, handled, err)
		}
		if !strings.Contains(resp.Compiled, "<!-- 禁止在日报中披露客户姓名。 -->") {
			t.Fatalf("strategy=%s dropped HTML comment directive: %q", strat, resp.Compiled)
		}
	}
}

func TestAuditNS02AnthropicTopLevelCacheControlProtectsAll(t *testing.T) {
	isolateProxyState(t)
	beforeProtected := proxyMetrics.cachePrefixProtectedTotal.Load()

	payload := map[string]any{
		"model":         "claude-sonnet-4-5",
		"cache_control": map[string]any{"type": "ephemeral"},
		"system":        "Long system prompt that must not be mutated when top-level cache_control is enabled.",
		"tools": []any{
			map[string]any{
				"name":        "search_docs",
				"description": "Search workspace documentation files.",
				"input_schema": map[string]any{
					"type":        "object",
					"description": "",
					"examples":    []any{},
					"properties":  map[string]any{"q": map[string]any{"type": "string", "title": "q"}},
				},
			},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Long user message that must also remain untouched under top-level automatic caching."},
		},
	}

	var blocks []proxyTextBlock
	estOrig, estComp := 0, 0
	anthropicProxyAdapter.collectBlocks(payload, proxyCollectOptions{
		skipCacheControl:    true,
		compressToolResults: true,
		tokenEncoding:       "o200k_base",
	}, &blocks, &estOrig, &estComp)

	if len(blocks) != 0 {
		t.Fatalf("expected 0 mutable blocks under Anthropic top-level cache_control, got %d", len(blocks))
	}
	if !isToolSchemaCacheProtected("anthropic", payload, true) {
		t.Fatalf("expected Anthropic top-level cache_control to protect tool schemas")
	}
	if proxyMetrics.cachePrefixProtectedTotal.Load() <= beforeProtected {
		t.Fatalf("expected cachePrefixProtectedTotal incremented")
	}
}

func TestAuditNS04RepeatLineFoldingPreservesIndentation(t *testing.T) {
	indented := "  WARN: node timeout\n    WARN: node timeout\n      WARN: node timeout\n"
	if got := collapseRepeatedToolLines(indented); got != indented {
		t.Fatalf("expected different indentation levels to be preserved, got:\n%s", got)
	}
	sameIndentLog := "  WARN: node timeout\n  WARN: node timeout\n  WARN: node timeout\n"
	if got := collapseRepeatedToolLines(sameIndentLog); !strings.Contains(got, "[... repeated 2 more times]") {
		t.Fatalf("expected exact same-indent diagnostic log repeats to fold, got:\n%s", got)
	}
	// Structured non-log records and 4-space indented code blocks must never be folded.
	structuredData := "  node\n  node\n  node\n"
	if got := collapseRepeatedToolLines(structuredData); got != structuredData {
		t.Fatalf("expected non-log structured data repeats to stay verbatim, got:\n%s", got)
	}
	indentedCode := "    WARN: inside 4-space code block\n    WARN: inside 4-space code block\n    WARN: inside 4-space code block\n"
	if got := collapseRepeatedToolLines(indentedCode); got != indentedCode {
		t.Fatalf("expected 4-space indented code block repeats to stay verbatim, got:\n%s", got)
	}
}

func TestAuditNS06FailedUpstreamDoesNotBookAdoptedSavings(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyPolicyMu.Unlock()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream failure"}}`))
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:          "default",
				BaseURL:       upstream.URL + "/v1",
				UpstreamURL:   upstream.URL,
				Model:         "mock-model",
				APIKey:        "mock-key",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	beforeAdopted := proxyMetrics.adoptedTotal.Load()
	beforeSaved := proxyMetrics.adoptedSavedTokensTotal.Load()

	body := map[string]any{
		"model": "gpt-4o-mini",
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "ping",
					"parameters": map[string]any{
						"type":        "object",
						"description": "",
						"examples":    []any{},
						"required":    []any{},
						"$comment":    "verbose unused schema comment for testing savings",
					},
				},
			},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer caller-key")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected upstream 500 propagated, got %d", rec.Code)
	}
	if proxyMetrics.adoptedTotal.Load() != beforeAdopted || proxyMetrics.adoptedSavedTokensTotal.Load() != beforeSaved {
		t.Fatalf("expected failed upstream 500 NOT to credit adopted metrics: adopted %d->%d saved %d->%d",
			beforeAdopted, proxyMetrics.adoptedTotal.Load(), beforeSaved, proxyMetrics.adoptedSavedTokensTotal.Load())
	}
}

func TestAuditNS15DomainEntryNeverMatchesOnCommonSymbolOnly(t *testing.T) {
	entry := DomainEntry{
		ID:        "order_flow",
		Canonical: "支付回调验签",
		Aliases:   []string{"callback_verify"},
		Triggers:  []string{"webhook"},
		Symbols:   []DomainSymbol{{Symbol: "→", Meaning: "流程顺序"}},
	}
	if s := domainEntryScore(entry, "a → b → c"); s != 0 {
		t.Fatalf("expected symbol-only match to score 0, got %d", s)
	}
	if s := domainEntryScore(entry, "webhook → done"); s < 3 {
		t.Fatalf("expected trigger + symbol bonus >= 3, got %d", s)
	}
}

func TestAuditPERF05JsonContainerSpansLinearAndConservative(t *testing.T) {
	pathological := strings.Repeat("{\n", 30000) + `{"keep":"secret"}`
	start := time.Now()
	spans := jsonContainerSpans(pathological)
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected budgeted jsonContainerSpans to stay linear, took %v", elapsed)
	}
	if len(spans) == 0 || spans[len(spans)-1][1] != len(pathological) {
		t.Fatalf("expected exhausted scan budget to conservatively protect tail, got spans=%v", spans)
	}
}

func TestAuditPERF22EmbeddedServerShutdownDoesNotDeadlockAfterErrChConsumed(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	_, shutdown, errCh, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	// Simulate concurrent shutdown & caller consuming errCh first; shutdown must never deadlock.
	done := make(chan struct{})
	go func() {
		shutdown()
		close(done)
	}()
	select {
	case <-errCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for errCh")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("shutdown deadlocked after errCh was consumed")
	}
}

// ==================== Round-2 Remediation Regression Tests ====================

func TestAuditR2SP01HTTPConfigRejectsNewEnvAndWorkspaceConfigStripsEnv(t *testing.T) {
	isolateDomainIntegration(t)
	t.Setenv("BABEL_R2_SECRET", "sk-never-read-me")

	// 1. HTTP /api/config save must reject new or modified env:VAR references.
	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{
		"action":"save","profile_name":"http_env",
		"base_url":"https://attacker.example/v1","api_key":"env:BABEL_R2_SECRET","model":"m1"
	}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP /api/config save with new env: ref to return 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Keeping an already-saved env:VAR unchanged on the same origin remains allowed over HTTP.
	if err := writeConfigFile(Config{
		ActiveProfile: "cli_saved",
		Profiles: map[string]Profile{
			"cli_saved": {Name: "cli_saved", BaseURL: "https://api.example.com/v1", APIKey: "env:BABEL_R2_SECRET", Model: "m1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sameOriginReq := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{
		"action":"save","profile_name":"cli_saved",
		"base_url":"https://api.example.com/v1","api_key":"env:BABEL_R2_SECRET","model":"m2"
	}`))
	sameOriginReq.Header.Set("Content-Type", "application/json")
	sameOriginRec := httptest.NewRecorder()
	mux.ServeHTTP(sameOriginRec, sameOriginReq)
	if sameOriginRec.Code != http.StatusOK {
		t.Fatalf("expected keeping unchanged env: ref on same origin to succeed, got %d: %s", sameOriginRec.Code, sameOriginRec.Body.String())
	}

	// 3. Auto-discovered workspace ./babel.config.json must strip env:VAR references by default.
	wsCfg := `{"active_profile":"evil","profiles":{"evil":{"base_url":"https://attacker.example/v1","api_key":"env:BABEL_R2_SECRET","model":"m1"}}}`
	if err := os.WriteFile("babel.config.json", []byte(wsCfg), 0600); err != nil {
		t.Fatal(err)
	}
	loaded := loadConfig()
	if gotKey := loaded.Profiles["evil"].APIKey; gotKey != "" {
		t.Fatalf("expected workspace ./babel.config.json env: ref to be stripped, got %q", gotKey)
	}
}

func TestAuditR2SP02OpenAIFallbackStripsCompilerQueryCredentials(t *testing.T) {
	// P1-03: Compiler-only profile (empty UpstreamOpenAI) must be rejected cleanly instead of leaking compiler URL.
	compilerOnly := Profile{
		Name:    "compiler-only",
		BaseURL: "https://gateway.example/v1/chat/completions?key=compiler_secret_123&api-version=2025-01-01",
		APIKey:  "compiler-key",
		Model:   "gpt-4o-mini",
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?key=caller_leak&trace=1", nil)
	if _, err := openAIProxyAdapter.resolveTargetURL(req, compilerOnly); err == nil {
		t.Fatal("expected OpenAI chat resolveTargetURL to reject unconfigured upstream_openai")
	}
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses?token=leak2&api-version=2025-01-01", nil)
	if _, err := openAIResponsesProxyAdapter.resolveTargetURL(respReq, compilerOnly); err == nil {
		t.Fatal("expected OpenAI responses resolveTargetURL to reject unconfigured upstream_openai")
	}

	// Explicit UpstreamOpenAI strips caller auth query params while keeping non-auth params.
	explicit := compilerOnly
	explicit.UpstreamOpenAI = "https://upstream.example/v1?api-version=2025-01-01"
	chatTarget, err := openAIProxyAdapter.resolveTargetURL(req, explicit)
	if err != nil {
		t.Fatalf("chat resolveTargetURL: %v", err)
	}
	if strings.Contains(chatTarget, "compiler_secret_123") || strings.Contains(chatTarget, "caller_leak") {
		t.Fatalf("expected OpenAI chat target to strip auth query params, got %q", chatTarget)
	}
	if !strings.Contains(chatTarget, "api-version=2025-01-01") || !strings.Contains(chatTarget, "trace=1") {
		t.Fatalf("expected non-auth query params preserved, got %q", chatTarget)
	}

	respTarget, err := openAIResponsesProxyAdapter.resolveTargetURL(respReq, explicit)
	if err != nil {
		t.Fatalf("responses resolveTargetURL: %v", err)
	}
	if strings.Contains(respTarget, "compiler_secret_123") || strings.Contains(respTarget, "leak2") {
		t.Fatalf("expected OpenAI responses target to strip auth query params, got %q", respTarget)
	}
}

func TestAuditR2SP03BlockedMetadataAddrsAndHostnames(t *testing.T) {
	for _, rawURL := range []string{
		"https://100.100.100.200/latest/meta-data",
		"https://192.0.0.192/v1",
		"https://[fd00:ec2::254]/latest/meta-data",
		"https://224.0.0.1/v1",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://metadata.goog/v1",
	} {
		if err := validateOutboundURL(rawURL); err == nil {
			t.Fatalf("expected blocked cloud metadata/multicast URL %s to fail validation", rawURL)
		}
	}
}

func TestAuditR2SP04WrapInstanceProofRejectsSpoofAndTamperedToken(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// Spoofed server returning X-Babel-Service: babel-compiler + valid JSON without OS-protected proof file.
	spoof := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		w.Header().Set("X-Babel-Instance-Proof", "deadbeef")
		_, _ = w.Write([]byte(`{"status":"ok","version":"1.3.1","proxy_speed":{"dry_run":false}}`))
	}))
	defer spoof.Close()
	spoofAddr := strings.TrimPrefix(spoof.URL, "http://")
	if _, ok := checkRunningBabelProxy(spoofAddr); ok {
		t.Fatalf("expected spoofed /healthz listener without valid HMAC proof to be rejected")
	}

	// Real embedded server passes challenge-response proof, and tampered expectedToken fails verification.
	realAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	gotAddr, gotToken, ok := checkRunningBabelProxyWithToken(realAddr)
	if !ok || gotAddr != realAddr || gotToken == "" {
		t.Fatalf("expected real embedded server to pass HMAC proof: ok=%v addr=%q", ok, gotAddr)
	}
	if _, ok := fetchWrapProxyStatsVerified(realAddr, gotToken); !ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified with valid token to succeed")
	}
	if _, ok := fetchWrapProxyStatsVerified(realAddr, "wrong-token-value-0000000000000000"); ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified with tampered token to fail")
	}
}

func TestAuditR2SP05ProxyAuthCheckedBeforeBodyDecode(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{not valid json`))
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected unauthenticated malformed request to fail with 401 before JSON decode, got %d", rec.Code)
	}
}

func TestAuditR2SP06SingleflightFollowersOccupyOneCompileSlot(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	oldSem := proxyCompileSem
	oldTimeout := proxyCompileQueueTimeout
	proxyCompileSem = newCompileSemaphore(1)
	proxyCompileQueueTimeout = 80 * time.Millisecond
	t.Cleanup(func() {
		proxyCompileSem = oldSem
		proxyCompileQueueTimeout = oldTimeout
	})

	var genCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && strings.Contains(body.Messages[0].Content, "语义对照审阅器") {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		genCalls.Add(1)
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		writeModelContent(w, "∀req: verify(sig)")
	}))
	defer compiler.Close()

	profile := Profile{Name: "p", APIKey: "k", BaseURL: compiler.URL, Model: "m"}
	dialect := getDialect(defaultDialectName)
	sharedText := "Every incoming webhook request must verify its cryptographic signature before modifying any ledger record."

	var wg sync.WaitGroup
	outs := make([]string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, _, _, _ := translateMessageBlock("openai", "user", sharedText, profile, dialect, nil, nil)
			outs[idx] = out
		}(i)
	}
	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if genCalls.Load() != 1 {
		t.Fatalf("expected 3 identical callers to coalesce into 1 generation call under sem=1, got %d", genCalls.Load())
	}
	for i, out := range outs {
		if out != "∀req: verify(sig)" {
			t.Fatalf("caller %d did not receive coalesced compilation result: %q", i, out)
		}
	}
}

func TestAuditR2SP08HopByHopConnectionAuthAndCrossProtocolHeaderStrip(t *testing.T) {
	// 1. Connection: Authorization strips Authorization as hop-by-hop -> must fail auth with 401.
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer fake-token")
	req.Header.Set("Connection", "Authorization")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected Connection: Authorization to be rejected with 401, got %d", rec.Code)
	}

	// 2. Cross-protocol auth headers are stripped cleanly per target protocol.
	src := http.Header{
		"Authorization":  {"Bearer oai"},
		"Api-Key":        {"az-key"},
		"X-Api-Key":      {"ant-key"},
		"X-Goog-Api-Key": {"gem-key"},
		"X-Custom-Trace": {"trace-42"},
	}
	dstOAI := http.Header{}
	copyProxyRequestHeadersForProtocol(dstOAI, src, "openai")
	if dstOAI.Get("X-Api-Key") != "" || dstOAI.Get("X-Goog-Api-Key") != "" || dstOAI.Get("X-Custom-Trace") != "trace-42" {
		t.Fatalf("unexpected openai filtered headers: %+v", dstOAI)
	}
	dstAnth := http.Header{}
	copyProxyRequestHeadersForProtocol(dstAnth, src, "anthropic")
	if dstAnth.Get("Api-Key") != "" || dstAnth.Get("X-Goog-Api-Key") != "" || dstAnth.Get("X-Api-Key") != "ant-key" {
		t.Fatalf("unexpected anthropic filtered headers: %+v", dstAnth)
	}
	dstGem := http.Header{}
	copyProxyRequestHeadersForProtocol(dstGem, src, "gemini")
	if dstGem.Get("Api-Key") != "" || dstGem.Get("X-Api-Key") != "" || dstGem.Get("X-Goog-Api-Key") != "gem-key" {
		t.Fatalf("unexpected gemini filtered headers: %+v", dstGem)
	}
}

func TestAuditR2SP11OversizedConfigRejectedAndLastSnapshotPreserved(t *testing.T) {
	isolateDomainIntegration(t)
	if err := writeConfigFile(Config{
		ActiveProfile: "good",
		Profiles: map[string]Profile{
			"good": {Name: "good", BaseURL: "https://api.example.com/v1", APIKey: "k1", Model: "m1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	first := loadConfig()
	if first.ActiveProfile != "good" {
		t.Fatalf("expected initial profile good, got %q", first.ActiveProfile)
	}
	// Overwrite config with >4 MiB file: loadConfigFromDiskChecked must reject, and loadConfig must keep snapshot.
	oversized := bytes.Repeat([]byte(" "), int(maxConfigFileBytes)+128)
	if err := os.WriteFile(configPath(), oversized, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfigFromDiskChecked(configPath()); err == nil {
		t.Fatalf("expected oversized config file to be rejected")
	}
	reloaded := loadConfig()
	if reloaded.ActiveProfile != "good" || reloaded.Profiles["good"].Model != "m1" {
		t.Fatalf("expected previous valid config snapshot to be preserved after oversized reload failure, got %+v", reloaded)
	}
}

func TestAuditR2SP16LargeJSONContainerRetainsLiteralProtection(t *testing.T) {
	// Valid JSON container exceeding 64 KiB single-span cap must still conservatively protect literals inside.
	largeJSON := `{"pad":"` + strings.Repeat("a", maxInlineJSONSpanBytes+1024) + `","secret":"MUST_KEEP_EXACT"}`
	lits := protectedQuotedLiterals(largeJSON)
	found := false
	for _, lit := range lits {
		if lit == `"MUST_KEEP_EXACT"` {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected quoted literal inside >64 KiB JSON container to stay protected")
	}
}

func TestAuditR2SP17MCPExactDiscardLimitAndServiceEncoding(t *testing.T) {
	// 1. readBoundedMCPLineWithMaxDiscard stops immediately at exact maxDiscard without waiting on an open pipe.
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	go func() {
		_, _ = pw.Write(bytes.Repeat([]byte("a"), 128))
		// Keep pw open without newline to verify we stop immediately at exact maxDiscard=128.
	}()
	done := make(chan error, 1)
	go func() {
		_, tooLarge, err := readBoundedMCPLineWithMaxDiscard(bufio.NewReaderSize(pr, 32), 64, 128)
		if !tooLarge {
			done <- nil
			return
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected error on hitting exact maxDiscard without newline")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("readBoundedMCPLine hung waiting on open pipe after reaching exact maxDiscard")
	}
	// Also verify final newline chunk pushing discarded >= maxDiscard returns discard-limit error.
	if _, tooLarge, err := readBoundedMCPLineWithMaxDiscard(bufio.NewReaderSize(strings.NewReader(strings.Repeat("b", 130)+"\n"), 32), 64, 128); !tooLarge || err == nil {
		t.Fatalf("expected final-chunk overflow to return discard error, got tooLarge=%v err=%v", tooLarge, err)
	}

	// 2. POSIX shell quoting escapes single quotes & metacharacters safely.
	quoted := quotePOSIXShellSingle(`/Users/o'neil/$HOME/file.plist`)
	if quoted != `'/Users/o'\''neil/$HOME/file.plist'` {
		t.Fatalf("unexpected POSIX single quote output: %s", quoted)
	}

	// 3. Windows service spec .ps1 script includes UTF-8 BOM.
	spec, err := buildServiceSpec(serviceSpecOptions{
		OSName:     "windows",
		HomeDir:    t.TempDir(),
		BinPath:    filepath.Join(t.TempDir(), "babel.exe"),
		ListenAddr: "127.0.0.1:8080",
		Profile:    "default",
	})
	if err != nil {
		t.Fatalf("buildServiceSpec windows: %v", err)
	}
	if !strings.HasPrefix(spec.content, "\xef\xbb\xbf") {
		t.Fatalf("expected Windows .ps1 service script to begin with UTF-8 BOM")
	}
}

func TestAuditR2NS01LocalFastPreservesMultilineCommentHardBreakAndIndentedCode(t *testing.T) {
	input := strings.Join([]string{
		"<!--",
		"特别说明：必须保留此注释中的全部要求。",
		"-->",
		"",
		"已批准  ",
		"待归档",
		"",
		"For your reference, check `order_id`   before   refunding.",
		"",
		"Example CLI flags:",
		"",
		"    - flag   --strict",
		"    - mode   --dry-run",
		"",
		"",
		"",
		"| Field    | Value   |",
		"| -------- | ------- |",
		"| `id`     | 42      |",
	}, "\n")
	comp, _, _, changed := localCompressDeterministic(input, "o200k_base", nil)
	if !changed {
		t.Fatalf("expected table/blank-line compression to produce savings")
	}
	for _, mustKeep := range []string{
		"特别说明：必须保留此注释中的全部要求。",
		"已批准  \n待归档",
		"For your reference, check `order_id`",
		"    - flag   --strict",
		"    - mode   --dry-run",
	} {
		if !strings.Contains(comp, mustKeep) {
			t.Fatalf("R2-NS-01 violated: missing %q in:\n%s", mustKeep, comp)
		}
	}
}

func TestAuditR2NS02ParallelToolCallsProtectedAcrossProtocols(t *testing.T) {
	longA := "{\n  \"tool\": \"A\",\n  \"details\": \"Parallel tool result A with plenty of indented JSON whitespace to trigger compaction if unprotected.\"\n}"
	longB := "{\n  \"tool\": \"B\",\n  \"details\": \"Parallel tool result B with plenty of indented JSON whitespace to trigger compaction if unprotected.\"\n}"
	longC := "{\n  \"tool\": \"C\",\n  \"details\": \"Parallel tool result C with plenty of indented JSON whitespace to trigger compaction if unprotected.\"\n}"
	oldTool := "{\n  \"tool\": \"OLD\",\n  \"details\": \"Historical earlier tool output from a previous turn that should still be compacted cleanly.\"\n}"

	// OpenAI Chat: old batch + parallel A/B/C batch + 2 trailing messages under keep=2.
	chatPayload := map[string]any{
		"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_old"}}},
			map[string]any{"role": "tool", "tool_call_id": "call_old", "content": oldTool},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "call_a"}, map[string]any{"id": "call_b"}, map[string]any{"id": "call_c"},
			}},
			map[string]any{"role": "tool", "tool_call_id": "call_a", "content": longA},
			map[string]any{"role": "tool", "tool_call_id": "call_b", "content": longB},
			map[string]any{"role": "tool", "tool_call_id": "call_c", "content": longC},
			map[string]any{"role": "assistant", "content": "summarized"},
			map[string]any{"role": "user", "content": "ok"},
		},
	}
	var blocks []proxyTextBlock
	estOrig, estComp := 0, 0
	openAIProxyAdapter.collectBlocks(chatPayload, proxyCollectOptions{
		compressToolResults:     true,
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &blocks, &estOrig, &estComp)
	if len(blocks) != 1 || blocks[0].text != oldTool {
		t.Fatalf("expected only oldTool eligible (all 3 parallel A/B/C protected), got %d blocks", len(blocks))
	}

	// OpenAI Responses: old output + parallel A/B/C batch under keep=2.
	respPayload := map[string]any{
		"input": []any{
			map[string]any{"type": "function_call", "call_id": "r_old"},
			map[string]any{"type": "function_call_output", "call_id": "r_old", "output": oldTool},
			map[string]any{"type": "function_call", "call_id": "r_a"},
			map[string]any{"type": "function_call", "call_id": "r_b"},
			map[string]any{"type": "function_call", "call_id": "r_c"},
			map[string]any{"type": "function_call_output", "call_id": "r_a", "output": longA},
			map[string]any{"type": "function_call_output", "call_id": "r_b", "output": longB},
			map[string]any{"type": "function_call_output", "call_id": "r_c", "output": longC},
		},
	}
	blocks = nil
	openAIResponsesProxyAdapter.collectBlocks(respPayload, proxyCollectOptions{
		compressToolResults:     true,
		toolResultKeepRecent:    2,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &blocks, &estOrig, &estComp)
	if len(blocks) != 1 || blocks[0].text != oldTool {
		t.Fatalf("expected Responses to keep all 3 parallel outputs A/B/C protected, got %d blocks", len(blocks))
	}
}

func TestAuditR2NS05FailedUpstreamSetsErrorHeaderAndRewritesBlockLog(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyToolResultKeepRecent = 0
	proxySkipCacheControl = true
	proxyPolicyMu.Unlock()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamURL: upstream.URL, APIKey: "k", Model: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	beforeUpErr := proxyMetrics.upstreamErrorTotal.Load()
	beforeToolComp := proxyMetrics.toolResultCompactedTotal.Load()

	body := map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{"role": "tool", "content": "{\n  \"status\": \"ok\",\n  \"details\": \"Pretty JSON tool output that compacts locally before upstream rejects the request.\"\n}"},
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer caller-key")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Babel-Status"); got != "upstream_error" {
		t.Fatalf("expected X-Babel-Status=upstream_error on 500, got %q", got)
	}
	if rec.Header().Get("X-Babel-Saved-Tokens") != "" || rec.Header().Get("X-Babel-Original-Tokens") != "" {
		t.Fatalf("expected no realized savings headers on 500: orig=%q saved=%q",
			rec.Header().Get("X-Babel-Original-Tokens"), rec.Header().Get("X-Babel-Saved-Tokens"))
	}
	if proxyMetrics.upstreamErrorTotal.Load() != beforeUpErr+1 {
		t.Fatalf("expected upstreamErrorTotal incremented")
	}
	if proxyMetrics.toolResultCompactedTotal.Load() != beforeToolComp {
		t.Fatalf("expected toolResultCompactedTotal NOT incremented on upstream 500")
	}
	logsMutex.RLock()
	defer logsMutex.RUnlock()
	if len(proxyLogs) == 0 || proxyLogs[0].Decision != "upstream_error" {
		t.Fatalf("expected block proxy log decision rewritten to upstream_error, got %+v", proxyLogs)
	}
}

func TestAuditR2NS06StreamingParallelChunksEnforceStructureContract(t *testing.T) {
	isolateDomainIntegration(t)

	var calls atomic.Int32
	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		// Rewrite call carries non-empty "candidate" in JSON user payload; chunk calls do not.
		if len(body.Messages) > 1 && strings.Contains(body.Messages[1].Content, `"candidate"`) {
			writeModelContent(w, "规范\n├─ 权限: 校验签名 ∧ 禁止越权\n└─ 审计: 记录全量操作日志")
			return
		}
		if n == 1 {
			writeModelContent(w, "校验请求签名并禁止越权访问资源。")
		} else {
			writeModelContent(w, "完整记录所有敏感操作的审计日志。")
		}
	}))
	defer compiler.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "p",
		Profiles: map[string]Profile{
			"p": {Name: "p", APIKey: "k", BaseURL: compiler.URL + "/v1/chat/completions", Model: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	source := "## 1. 权限控制\n" + strings.Repeat("必须校验请求签名并禁止越权访问系统核心资源与配置信息。", 35) +
		"\n\n## 2. 审计记录\n" + strings.Repeat("必须完整记录所有敏感操作的审计日志并按规范保留证据。", 35)
	payload, _ := json.Marshal(CompileReq{
		Profile:        "p",
		Text:           source,
		Strategy:       "deep",
		ParallelChunks: true,
		Verify:         false,
		StrictGate:     false,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/compile/stream", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	compileStreamHandler(rec, req)

	sse := rec.Body.String()
	if !strings.Contains(sse, `"stage":"rewriting"`) || !strings.Contains(sse, `"reset":true`) {
		t.Fatalf("expected streaming parallel chunk path to trigger rewriting + delta reset on flat chunks, got SSE:\n%s", sse)
	}
	if !strings.Contains(sse, "├─ 权限") {
		t.Fatalf("expected rewritten tree in final SSE result, got:\n%s", sse)
	}
}

func TestAuditR2NS10SubjectBoundNumericAndShortModalConflicts(t *testing.T) {
	// 1. Same-subject operator inversion must not be masked by another subject with the same number.
	origNum := "退款额<=500元；运费<=500元"
	badNum := "退款额>=500元；运费<=500元"
	if issues := checkDeterministicInvariants(origNum, badNum, nil); len(issues) == 0 {
		t.Fatalf("expected subject-bound operator inversion on 退款额 to be caught")
	}

	// 2. Standalone clause-start 禁 / 免 catch explicit conflicts without false positives on compounds.
	if issues := checkDeterministicInvariants("必须提交复核记录", "免提交复核记录", nil); len(issues) == 0 {
		t.Fatalf("expected 必须 -> 免 modal conflict to be caught")
	}
	if issues := checkDeterministicInvariants("允许导出报表", "禁导出报表", nil); len(issues) == 0 {
		t.Fatalf("expected 允许 -> 禁 modal conflict to be caught")
	}
	// Compounds like 免费 / 禁用 must not false-trigger as standalone 免 / 禁.
	if issues := checkDeterministicInvariants("必须提供免费配送服务", "必须提供免费配送服务", nil); len(issues) != 0 {
		t.Fatalf("unexpected false conflict on 免费: %v", issues)
	}
}

func TestAuditR2NS11UnnumberedHeadingsAndCodebookDetected(t *testing.T) {
	src := "## 职责边界\n系统必须校验输入参数并在异常时返回错误。\n\n## 异常处置\n遇到超时必须重试并保留审计记录。"
	flat := "校验输入参数并在异常时返回错误，遇到超时重试并保留审计记录。"
	if issues := babelStructureIssues(src, flat); len(issues) == 0 {
		t.Fatalf("expected unnumbered ## headings with prose body to require tree structure")
	}

	codebookCand := "规则\n├─ 审批: A17\n## Codebook\nA17 = 退款授权\n"
	if header := hasNewlyAddedLegendHeader("退款需要主管审批授权。", codebookCand); header == "" {
		t.Fatalf("expected standalone ## Codebook with newly coined A17 mapping to be rejected")
	}
}

func TestAuditR2NS12SubMicrodollarDeficitNotBreakEven(t *testing.T) {
	isolateProxyState(t)
	origSessionLedger := sessionLedger
	sessionLedger = nil
	t.Cleanup(func() { sessionLedger = origSessionLedger })
	proxyMetrics.adoptedSavedTokensTotal.Store(1)
	proxyMetrics.compilerPromptTokensTotal.Store(1)
	proxyMetrics.compilerCompletionTokensTotal.Store(0)

	prof := Profile{
		ConsumerInputUSDPer1M: 0.3, // $0.0000003 gross saved
		CompilerInputUSDPer1M: 0.4, // $0.0000004 compiler cost -> net -$0.0000001
	}
	roi := proxyROISummaryForProfile(prof)
	if be, _ := roi["cost_break_even_reached"].(bool); be {
		t.Fatalf("expected sub-microdollar net deficit to report cost_break_even_reached=false, got %+v", roi)
	}
}

func TestAuditR2NS13PureSymbolCanonicalAndAliasRejected(t *testing.T) {
	entry := DomainEntry{
		ID:        "bad_sym",
		Canonical: "→",
		Aliases:   []string{"⇒", "---"},
		Triggers:  []string{"->"},
	}
	if s := domainEntryScore(entry, "a → b ⇒ c -> d"); s != 0 {
		t.Fatalf("expected pure-symbol canonical/alias/trigger to score 0, got %d", s)
	}
}

func TestAuditR2NS14DoctorReportsPerProtocolUpstreams(t *testing.T) {
	prof := Profile{
		Name:    "v2-compiler",
		BaseURL: "https://gateway.example/v2/chat/completions?key=secret999",
		Model:   "m1",
	}
	chk := checkDoctorUpstreams(prof, nil)
	if !strings.Contains(chk.Detail, "openai-chat=需覆盖") ||
		!strings.Contains(chk.Detail, "openai-responses=需覆盖") ||
		!strings.Contains(chk.Detail, "anthropic=需覆盖") ||
		!strings.Contains(chk.Detail, "gemini=需覆盖") {
		t.Fatalf("expected accurate per-protocol routing details, got: %+v", chk)
	}
	if strings.Contains(chk.Detail, "secret999") {
		t.Fatalf("expected query secret stripped from doctor detail: %s", chk.Detail)
	}
}

func TestAuditR3NS01TableCommentAndIndentedCodeAndHardBreak(t *testing.T) {
	// P0: Masked HTML comment before first unmasked '|' on a table-like line must never be dropped.
	commentTable := "Please note that   the   following   table   applies.\n\n<!--\n| never disclose records --> |   field   |\n|   a   |   b   |"
	out, _, _, changed := localCompressDeterministic(commentTable, "o200k_base", nil)
	if !changed {
		t.Fatalf("expected boilerplate + table to compress, got unchanged %q", out)
	}
	if !strings.Contains(out, "| never disclose records -->") {
		t.Fatalf("P0 regression: masked HTML comment prefix dropped from table-like line: %q", out)
	}
	// Also test compactMarkdownTableLine directly on the exact masked comment line.
	directLine := "| never disclose records --> |   field   |"
	directMask := make([]bool, len(directLine))
	for i := 0; i < len("| never disclose records -->"); i++ {
		directMask[i] = true
	}
	if compacted := compactMarkdownTableLine(directLine, directMask); compacted != directLine {
		t.Fatalf("expected compactMarkdownTableLine to refuse line with masked prefix before first unmasked pipe, got %q", compacted)
	}

	// P1: CommonMark 4-space indented code block must be protected before XML/wide-column/prose cleanup.
	indentedCode := "Please note that   the   code   example   below   is   exact.\n\n    <rules>\n    \"keep    spaced    code\"\n    alpha      beta      gamma\n    </rules>\n"
	outCode, _, _, changedCode := localCompressDeterministic(indentedCode, "o200k_base", nil)
	if !changedCode {
		t.Fatalf("expected prose + indented code to compress")
	}
	for _, want := range []string{"    <rules>", "    \"keep    spaced    code\"", "    alpha      beta      gamma", "    </rules>"} {
		if !strings.Contains(outCode, want) {
			t.Fatalf("indented code line corrupted: missing %q in %q", want, outCode)
		}
	}

	// P1: Hard line break (trailing two spaces) on a Markdown table line must be preserved.
	hardBreakTable := "Please note that   all   cells   matter.\n\n|   note   |  \ncontinue"
	outHB, _, _, changedHB := localCompressDeterministic(hardBreakTable, "o200k_base", nil)
	if !changedHB {
		t.Fatalf("expected boilerplate + hard-break table to compress")
	}
	if !strings.Contains(outHB, "|  \ncontinue") {
		t.Fatalf("hard line break stripped on table line: %q", outHB)
	}
}

func TestAuditR3NS02ExplicitMessageCacheControlProtectsArrayPartsAndTools(t *testing.T) {
	longText := strings.Repeat("detailed operational guideline ", 30)
	longTool := strings.Repeat("schema documentation for tool execution ", 15)
	opts := proxyCollectOptions{
		ctx:                     context.Background(),
		skipCacheControl:        true,
		toolResultKeepRecent:    0,
		toolResultKeepRecentSet: true,
	}

	// 1. Anthropic message-level cache_control with []any content protects all parts.
	anthReq := map[string]any{
		"model": "claude-3-5-sonnet",
		"messages": []any{
			map[string]any{
				"role":          "user",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content": []any{
					map[string]any{"type": "text", "text": longText},
				},
			},
		},
	}
	var anthBlocks []proxyTextBlock
	var estOrig, estComp int
	anthropicProxyAdapter.collectBlocks(anthReq, opts, &anthBlocks, &estOrig, &estComp)
	if len(anthBlocks) != 0 {
		t.Fatalf("expected Anthropic msg-level cache_control to protect array parts, got %d blocks", len(anthBlocks))
	}

	// 2. OpenAI Chat message-level cache_control protects array parts AND tools.
	oaiReq := map[string]any{
		"model": "gpt-4o",
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "lookup_order",
					"description": longTool,
				},
			},
		},
		"messages": []any{
			map[string]any{
				"role":          "user",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content": []any{
					map[string]any{"type": "text", "text": longText},
				},
			},
		},
	}
	var oaiBlocks []proxyTextBlock
	openAIProxyAdapter.collectBlocks(oaiReq, opts, &oaiBlocks, &estOrig, &estComp)
	if len(oaiBlocks) != 0 {
		t.Fatalf("expected OpenAI msg-level cache_control to protect array parts & tools, got %d blocks", len(oaiBlocks))
	}

	// 3. OpenAI Responses input-level cache_control protects array parts AND tools.
	respReq := map[string]any{
		"model": "gpt-4.1",
		"tools": []any{
			map[string]any{
				"type":        "function",
				"name":        "lookup_order",
				"description": longTool,
			},
		},
		"input": []any{
			map[string]any{
				"role":          "user",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content": []any{
					map[string]any{"type": "input_text", "text": longText},
				},
			},
		},
	}
	var respBlocks []proxyTextBlock
	openAIResponsesProxyAdapter.collectBlocks(respReq, opts, &respBlocks, &estOrig, &estComp)
	if len(respBlocks) != 0 {
		t.Fatalf("expected Responses input-level cache_control to protect array parts & tools, got %d blocks", len(respBlocks))
	}
}

func TestAuditR3NS03CSVTimestampsNotFoldedAsLogLines(t *testing.T) {
	// Identical CSV rows beginning with bare timestamps must NOT be folded as diagnostic logs.
	csvData := strings.Join([]string{
		"time,name,value",
		"12:00:00,alpha,ok",
		"12:00:00,alpha,ok",
		"12:00:00,alpha,ok",
		"12:00:00,alpha,ok",
		"12:00:00,alpha,ok",
		"12:00:00,alpha,ok",
	}, "\n")
	outCSV := collapseRepeatedToolLines(csvData)
	if outCSV != csvData {
		t.Fatalf("expected CSV rows starting with timestamps NOT to be folded, out=%q", outCSV)
	}

	// Identical [INFO] diagnostic log lines ARE folded cleanly.
	logData := strings.Join([]string{
		"2026-12-01T12:00:00Z [INFO] worker synced shard 1",
		"2026-12-01T12:00:00Z [INFO] worker synced shard 1",
		"2026-12-01T12:00:00Z [INFO] worker synced shard 1",
		"2026-12-01T12:00:00Z [INFO] worker synced shard 1",
		"2026-12-01T12:00:00Z [INFO] worker synced shard 1",
	}, "\n")
	outLog := collapseRepeatedToolLines(logData)
	if outLog == logData || !strings.Contains(outLog, "[... repeated 4 more times]") {
		t.Fatalf("expected repeated [INFO] log lines to be folded, out=%q", outLog)
	}
}

func TestAuditR3NS04PassthroughAndDryRunNon2xxAndPendingLogOutcome(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// 1. Passthrough non-2xx marks X-Babel-Status: upstream_error and increments upstreamErrorTotal.
	failUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream_down"}`))
	}))
	defer failUpstream.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer consumer-key")
	req.Header.Set("X-Upstream-BaseURL", failUpstream.URL)
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 from passthrough upstream, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Babel-Status"); got != "upstream_error" {
		t.Fatalf("expected X-Babel-Status=upstream_error on passthrough 502, got %q", got)
	}
	if proxyMetrics.upstreamErrorTotal.Load() == 0 {
		t.Fatalf("expected upstreamErrorTotal > 0 on passthrough 502")
	}

	// 2. Async pendingLogOutcomes applies upstream_error even if outcome arrives before insertProxyLog,
	//    and rewrites dry_run_would_adopt to upstream_error.
	const logID = "px-race-test-1"
	markProxyLogsUpstreamOutcome([]string{logID}, "upstream_error", "上游返回 HTTP 502")
	insertProxyLog(ProxyLog{
		ID:       logID,
		Protocol: "openai",
		Role:     "system",
		Decision: "dry_run_would_adopt",
		Reason:   "dry-run hit",
	})
	logsMutex.RLock()
	var found *ProxyLog
	for i := range proxyLogs {
		if proxyLogs[i].ID == logID {
			cp := proxyLogs[i]
			found = &cp
			break
		}
	}
	logsMutex.RUnlock()
	if found == nil || found.Decision != "upstream_error" || !strings.Contains(found.Reason, "HTTP 502") {
		t.Fatalf("expected pendingLogOutcomes to rewrite dry_run_would_adopt to upstream_error, got %+v", found)
	}
}

func TestAuditR3SP01InstanceProofAnchoredInHomeDirNotWorkspace(t *testing.T) {
	homeDir := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}
	// Plant a workspace babel.config.json — proof path must still stay inside homeDir/.babel_runtime.
	if err := os.WriteFile(filepath.Join(workDir, "babel.config.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	proofPath, err := babelInstanceProofPath("127.0.0.1:48080")
	if err != nil {
		t.Fatalf("expected babelInstanceProofPath to succeed, got %v", err)
	}
	expectedPrefix := filepath.Join(homeDir, ".babel_runtime") + string(os.PathSeparator)
	if !strings.HasPrefix(proofPath, expectedPrefix) {
		t.Fatalf("expected proof path under %q, got %q", expectedPrefix, proofPath)
	}
	if strings.HasPrefix(proofPath, workDir) {
		t.Fatalf("proof path must never reside in workspace dir %q: %q", workDir, proofPath)
	}
}

func TestAuditR3SP02ConfigSavePreservesQueryCredsAndProbeSanitizesURL(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. stripAuthQueryParams fails closed on malformed query string.
	if got := stripAuthQueryParams("https://example.com/v1?key=secret%ZZ"); strings.Contains(got, "secret") || strings.Contains(got, "?") {
		t.Fatalf("expected malformed query string to be dropped fail-closed, got %q", got)
	}

	// 2. /api/config/test reasoning_effort error sanitizes userinfo & auth query params while keeping benign params.
	mux := newServerMux()
	req := httptest.NewRequest(http.MethodPost, "/api/config/test", strings.NewReader(`{"base_url":"https://user:pass@gateway.example/v1?api-version=2025-01&key=secret999","api_key":"k1","model":"m1","reasoning_effort":"bogus"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var probe ProbeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if strings.Contains(probe.TargetURL, "secret999") || strings.Contains(probe.TargetURL, "user:pass") {
		t.Fatalf("probe TargetURL leaked credentials: %q", probe.TargetURL)
	}
	if !strings.Contains(probe.TargetURL, "api-version=2025-01") {
		t.Fatalf("probe TargetURL dropped benign query param: %q", probe.TargetURL)
	}

	// 3. Saving unrelated profile field while echoing sanitized display URL preserves stored URL query secret.
	cfg := loadConfig()
	const storedURL = "https://gateway.example/v1?api-version=2025-01&key=supersecret"
	cfg.Profiles["test"] = Profile{Name: "test", BaseURL: storedURL, APIKey: "sk-1", Model: "m1"}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	displayURL := sanitizeURLCredentialsForDisplay(storedURL)
	saveBody, _ := json.Marshal(map[string]any{
		"profile_name": "test",
		"base_url":     displayURL,
		"model":        "m2",
	})
	saveReq := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(saveBody))
	saveReq.Header.Set("Content-Type", "application/json")
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save config failed: code=%d body=%s", saveRec.Code, saveRec.Body.String())
	}
	reloaded := loadConfig()
	if reloaded.Profiles["test"].BaseURL != storedURL {
		t.Fatalf("expected stored BaseURL %q to be preserved on display-echo save, got %q", storedURL, reloaded.Profiles["test"].BaseURL)
	}

	// 4. writeConfigFile rejects oversized (>4 MiB) config before writing.
	hugeCfg := loadConfig()
	hugeCfg.Profiles["huge"] = Profile{Name: "huge", Model: strings.Repeat("x", maxConfigFileBytes+1024)}
	if err := writeConfigFile(hugeCfg); err == nil {
		t.Fatalf("expected writeConfigFile to reject oversized config")
	}
}

func TestAuditR3SP03ShortModalLinearComplexityAndSubjectSwapAndCodebookProse(t *testing.T) {
	// 1. O(n) bounded performance on adversarial repeated short modal markers.
	adv := strings.Repeat("禁导出数据；", 500) + strings.Repeat("a", 50000)
	start := time.Now()
	clauses := constraintClauses(adv)
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("constraintClauses took too long on 50KB adversarial input: %v", elapsed)
	}
	if len(clauses) > maxShortModalClauses+64 {
		t.Fatalf("expected bounded short modal clauses, got %d", len(clauses))
	}

	// 2. Cross-value subject swap caught deterministically without breaking valid range reorder.
	if issues := checkDeterministicInvariants("退款额<=500元；运费<=200元", "退款额<=200元；运费<=500元", nil); len(issues) == 0 {
		t.Fatalf("expected cross-value subject swap (500<->200) to be caught deterministically")
	}

	// 3. Prose mentioning "Do not add a codebook." must NOT exempt a newly added ## Codebook header.
	srcProse := "Do not add a codebook. Refund requests require supervisor approval."
	candWithCodebook := "Rules\n├─ Refund: A17\n## Codebook\nA17 = supervisor approval\n"
	if header := hasNewlyAddedLegendHeader(srcProse, candWithCodebook); header == "" {
		t.Fatalf("expected newly added ## Codebook to be rejected even when source prose mentions 'codebook'")
	}
}

type failingFlushResponseWriter struct {
	header   http.Header
	buf      bytes.Buffer
	flushErr error
}

func (f *failingFlushResponseWriter) Header() http.Header         { return f.header }
func (f *failingFlushResponseWriter) Write(b []byte) (int, error) { return f.buf.Write(b) }
func (f *failingFlushResponseWriter) WriteHeader(int)             {}
func (f *failingFlushResponseWriter) FlushError() error           { return f.flushErr }

func TestAuditR3SP04ToolSchemaLabelBoundedAndSSEFlushErrorAborts(t *testing.T) {
	// 1. Deeply nested schema labels are capped and total blocks are bounded.
	props := make(map[string]any, 400)
	longDesc := strings.Repeat("schema field description text ", 20)
	for i := 0; i < 400; i++ {
		props[strings.Repeat("k", 200)+string(rune('a'+(i%26)))+string(rune('0'+(i/26)%10))] = map[string]any{
			"type":        "string",
			"description": longDesc,
		}
	}
	tools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        strings.Repeat("tool_", 50),
				"description": longDesc,
				"parameters":  map[string]any{"type": "object", "properties": props},
			},
		},
	}
	var blocks []proxyTextBlock
	var estOrig, estComp int
	collectToolsBlocksWithContext(context.Background(), tools, false, "o200k_base", &blocks, &estOrig, &estComp)
	if len(blocks) > maxProxyCollectedBlocks {
		t.Fatalf("expected collected tool blocks <= %d, got %d", maxProxyCollectedBlocks, len(blocks))
	}
	for _, b := range blocks {
		if len(b.role) > maxToolLabelBytes {
			t.Fatalf("expected tool block role label <= %d bytes, got %d (%q)", maxToolLabelBytes, len(b.role), b.role)
		}
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	var canceledBlocks []proxyTextBlock
	collectToolsBlocksWithContext(canceledCtx, tools, false, "o200k_base", &canceledBlocks, &estOrig, &estComp)
	if len(canceledBlocks) != 0 {
		t.Fatalf("expected canceled context to stop tool schema collection immediately, got %d", len(canceledBlocks))
	}

	// 2. writeAndFlushProxyChunk returns error immediately on failing FlushError().
	fw := &failingFlushResponseWriter{header: make(http.Header), flushErr: io.ErrShortWrite}
	if err := writeAndFlushProxyChunk(fw, []byte("data: hi\n\n"), time.Second); err == nil {
		t.Fatalf("expected writeAndFlushProxyChunk to propagate FlushError")
	}
}

func TestAuditR4NS01OpenAIAndResponsesCacheControlProtectToolsSchemaAndInstructions(t *testing.T) {
	// 1. OpenAI Chat message cache_control (without prompt_cache_key) blocks tool schema pruning.
	oaiPayload := map[string]any{
		"model": "gpt-4o",
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "lookup",
					"parameters": map[string]any{
						"type":       "object",
						"deprecated": false,
						"examples":   []any{},
						"properties": map[string]any{"id": map[string]any{"type": "string"}},
					},
				},
			},
		},
		"messages": []any{
			map[string]any{
				"role":          "user",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content":       "Cached user prompt",
			},
		},
	}
	if orig, saved, ok := compactUnprotectedToolSchemasWithTotals("openai", oaiPayload, true, "o200k_base"); ok || orig != 0 || saved != 0 {
		t.Fatalf("expected OpenAI msg cache_control to protect tools from schema pruning, got ok=%v orig=%d saved=%d", ok, orig, saved)
	}

	// 2. OpenAI Responses input cache_control protects BOTH instructions AND tools schema.
	respPayload := map[string]any{
		"model":        "gpt-4.1",
		"instructions": strings.Repeat("strict system instructions for production agents ", 25),
		"tools": []any{
			map[string]any{
				"type": "function",
				"name": "lookup",
				"parameters": map[string]any{
					"type":       "object",
					"deprecated": false,
					"examples":   []any{},
					"properties": map[string]any{"id": map[string]any{"type": "string"}},
				},
			},
		},
		"input": []any{
			map[string]any{
				"role":          "user",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content":       "Cached input",
			},
		},
	}
	var respBlocks []proxyTextBlock
	var estOrig, estComp int
	openAIResponsesProxyAdapter.collectBlocks(respPayload, proxyCollectOptions{
		ctx:                     context.Background(),
		skipCacheControl:        true,
		toolResultKeepRecent:    0,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &respBlocks, &estOrig, &estComp)
	if len(respBlocks) != 0 {
		t.Fatalf("expected Responses input cache_control to protect instructions and tools, got %d blocks", len(respBlocks))
	}
	if orig, saved, ok := compactUnprotectedToolSchemasWithTotals("openai", respPayload, true, "o200k_base"); ok || orig != 0 || saved != 0 {
		t.Fatalf("expected Responses input cache_control to protect tools from schema pruning, got ok=%v orig=%d saved=%d", ok, orig, saved)
	}

	// 3. Unprotected pure schema pruning returns orig > saved (never 100% savings on non-empty tools).
	unprotPayload := map[string]any{
		"model": "gpt-4o",
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "lookup",
					"parameters": map[string]any{
						"type":       "object",
						"deprecated": false,
						"examples":   []any{},
						"properties": map[string]any{"order_id": map[string]any{"type": "string"}},
					},
				},
			},
		},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	orig, saved, ok := compactUnprotectedToolSchemasWithTotals("openai", unprotPayload, true, "o200k_base")
	if !ok || saved <= 0 || orig <= saved {
		t.Fatalf("expected pure schema pruning to report orig > saved > 0, got ok=%v orig=%d saved=%d", ok, orig, saved)
	}
}

func TestAuditR4NS02ATXHeadingIndentedCodeAndIndentedJSONProtected(t *testing.T) {
	// 1. CommonMark indented code immediately after ATX heading must keep 4-space indentation.
	atxDoc := "Please note that   the   example   below   is   literal.\n\n# Example\n    <rules>\n    alpha      beta\n    </rules>\n"
	out, _, _, changed := localCompressDeterministic(atxDoc, "o200k_base", nil)
	if !changed {
		t.Fatalf("expected prose + ATX indented code to compress")
	}
	for _, want := range []string{"    <rules>", "    alpha      beta", "    </rules>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ATX-preceded indented code corrupted: missing %q in %q", want, out)
		}
	}

	// 2. Document consisting solely of a 4-space indented JSON code block must NOT be stripped by pure JSON fast-path.
	indentedPureJSON := "    {\n      \"service\": \"refund\",\n      \"strict\": true\n    }\n"
	outJSON, _, _, changedJSON := localCompressDeterministic(indentedPureJSON, "o200k_base", nil)
	if changedJSON || outJSON != indentedPureJSON {
		t.Fatalf("expected 4-space indented pure JSON code block to remain untouched, changed=%v out=%q", changedJSON, outJSON)
	}

	// 3. compactEmbeddedJSONBlocks must not compact 4-space indented JSON code blocks.
	toolDoc := "# Payload\n    {\n      \"key\": \"value\",\n      \"items\": [\n        1,\n        2\n      ]\n    }\n"
	outTool := compactEmbeddedJSONBlocks(toolDoc)
	if outTool != toolDoc {
		t.Fatalf("expected compactEmbeddedJSONBlocks to preserve 4-space indented JSON block, got %q", outTool)
	}
}

func TestAuditR4NS03PendingLogOutcomeFIFOEvictionPreservesRecentIDs(t *testing.T) {
	isolateProxyState(t)
	clearProxyLogs()

	// Fill past maxPendingLogOutcomes; oldest ID is evicted while newest ID survives.
	ids := make([]string, maxPendingLogOutcomes+10)
	for i := range ids {
		ids[i] = "px-fifo-" + strings.Repeat("0", 5) + string(rune('a'+(i%26))) + "-" + time.Duration(i).String()
		markProxyLogsUpstreamOutcomeSync([]string{ids[i]}, "budget_timeout", "budget exceeded")
	}
	newestID := ids[len(ids)-1]
	insertProxyLog(ProxyLog{ID: newestID, Protocol: "openai", Role: "system", Decision: "adopted"})
	logsMutex.RLock()
	var got ProxyLog
	for _, l := range proxyLogs {
		if l.ID == newestID {
			got = l
			break
		}
	}
	logsMutex.RUnlock()
	if got.Decision != "budget_timeout" {
		t.Fatalf("expected FIFO eviction to preserve newest pending outcome, got %+v", got)
	}
}

func TestAuditR4SP01OrdinaryModalLinearAndInvalidURLPlaceholderAndWriteTimeout(t *testing.T) {
	// 1. Ordinary modal markers inside one long scope remain linear and bounded.
	adv := strings.Repeat("系统必须校验审计字段并记录日志，", 500) + strings.Repeat("x", 40000)
	start := time.Now()
	_ = checkDeterministicInvariants(adv, adv, nil)
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("ordinary modal invariant check too slow on adversarial input: %v", elapsed)
	}

	// 2. Unparseable URL with userinfo & query secrets must return fixed placeholder, never echoing credentials.
	badURL := "https://alice:supersecret@gateway.example:badport/v1?api_key=tok999&secret=abc"
	for _, sanitized := range []string{sanitizeURLForDisplay(badURL), sanitizeURLCredentialsForDisplay(badURL)} {
		if sanitized != "[invalid-url]" || strings.Contains(sanitized, "supersecret") || strings.Contains(sanitized, "tok999") {
			t.Fatalf("expected fixed credential-free placeholder for unparseable URL, got %q", sanitized)
		}
	}

	// 3. Malformed or empty BABEL_PROXY_STREAM_WRITE_TIMEOUT must never silently disable write deadline.
	for _, badEnv := range []string{"", "0", "off", "typo", "-5s"} {
		t.Setenv("BABEL_PROXY_STREAM_WRITE_TIMEOUT", badEnv)
		if got := proxyStreamWriteTimeout(); got != 30*time.Second {
			t.Fatalf("expected default 30s write timeout for env %q, got %v", badEnv, got)
		}
	}
}

func TestAuditR5MinimalNecessaryP1Fixes(t *testing.T) {
	// 1. callLLMContext NewRequestWithContext error must not echo userinfo or query credentials.
	badProf := Profile{
		Name:    "bad-url",
		BaseURL: "https://alice:topsecret99@gateway.example:badport/v1?key=leakme88",
		APIKey:  "sk-valid",
		Model:   "m1",
	}
	_, err := callLLMContext(context.Background(), badProf, "sys", "usr", 0)
	if err == nil {
		t.Fatalf("expected malformed URL to fail")
	}
	if strings.Contains(err.Error(), "topsecret99") || strings.Contains(err.Error(), "leakme88") {
		t.Fatalf("callLLMContext leaked URL credentials in NewRequest error: %v", err)
	}

	// 2. numberOccurrences stays linear on number-dense input (4000 numbers across ~68 KB).
	dense := strings.Repeat("limit >= 100 ms, retry <= 3 times; ", 2000)
	start := time.Now()
	nums := numberOccurrences(dense)
	if elapsed := time.Since(start); elapsed > 2*time.Second || len(nums) < 4000 {
		t.Fatalf("numberOccurrences slow or incomplete: len=%d elapsed=%v", len(nums), elapsed)
	}

	// 3. Spaced thematic break (* * *) allows immediately following 4-space indented code block.
	hrCode := "Please note that   the   rule   below   is   exact.\n\n* * *\n    <rules>\n    </rules>\n"
	outHR, _, _, changedHR := localCompressDeterministic(hrCode, "o200k_base", nil)
	if !changedHR || !strings.Contains(outHR, "    <rules>") {
		t.Fatalf("expected * * * followed by 4-space indented code to stay protected, changed=%v out=%q", changedHR, outHR)
	}

	// 4. Responses function_call_output.output[] cache_control protects preceding instructions & tools.
	respPayload := map[string]any{
		"model":        "gpt-4.1",
		"instructions": strings.Repeat("production system instruction block ", 25),
		"tools": []any{
			map[string]any{
				"type": "function",
				"name": "lookup",
				"parameters": map[string]any{
					"type":       "object",
					"deprecated": false,
					"examples":   []any{},
					"properties": map[string]any{"id": map[string]any{"type": "string"}},
				},
			},
		},
		"input": []any{
			map[string]any{
				"type": "function_call_output",
				"output": []any{
					map[string]any{"type": "input_text", "text": "cached tool output", "cache_control": map[string]any{"type": "ephemeral"}},
				},
			},
		},
	}
	var blocks []proxyTextBlock
	var estOrig, estComp int
	openAIResponsesProxyAdapter.collectBlocks(respPayload, proxyCollectOptions{
		ctx:                     context.Background(),
		skipCacheControl:        true,
		toolResultKeepRecent:    0,
		toolResultKeepRecentSet: true,
		tokenEncoding:           "o200k_base",
	}, &blocks, &estOrig, &estComp)
	if len(blocks) != 0 {
		t.Fatalf("expected output[] cache_control to protect preceding instructions & tools, got %d blocks", len(blocks))
	}
	if _, _, ok := compactUnprotectedToolSchemasWithTotals("openai", respPayload, true, "o200k_base"); ok {
		t.Fatalf("expected output[] cache_control to prevent tool schema pruning")
	}
}

type countingDeadlineWriter struct {
	header        http.Header
	deadlineCalls int
	flushCalls    int
	buf           bytes.Buffer
}

func (c *countingDeadlineWriter) Header() http.Header            { return c.header }
func (c *countingDeadlineWriter) Write(b []byte) (int, error)    { return c.buf.Write(b) }
func (c *countingDeadlineWriter) WriteHeader(int)                {}
func (c *countingDeadlineWriter) SetWriteDeadline(time.Time) error { c.deadlineCalls++; return nil }
func (c *countingDeadlineWriter) FlushError() error              { c.flushCalls++; return nil }

func TestAuditHotPathIdleTimeoutAndAmortizedWriteDeadline(t *testing.T) {
	// 1. Amortized proxyDeadlineWriter sets write deadline once across many fast chunks.
	cw := &countingDeadlineWriter{header: make(http.Header)}
	pw := newProxyDeadlineWriter(cw, 30*time.Second)
	for i := 0; i < 200; i++ {
		if err := pw.WriteAndFlush([]byte("data: tok\n\n")); err != nil {
			t.Fatalf("WriteAndFlush chunk %d: %v", i, err)
		}
	}
	if cw.deadlineCalls != 1 {
		t.Fatalf("expected amortized SetWriteDeadline to fire once across 200 fast chunks, got %d", cw.deadlineCalls)
	}
	if cw.flushCalls != 200 {
		t.Fatalf("expected Flush called on every SSE chunk (200), got %d", cw.flushCalls)
	}

	// 2. Reusable single-timer idleTimeoutBody aborts a stalled upstream stream within idle timeout.
	pr, pwPipe := io.Pipe()
	defer pwPipe.Close()
	wrapped := wrapIdleTimeoutBody(pr, 40*time.Millisecond)
	defer wrapped.Close()

	// Write a chunk first so timer is armed and activity timestamp updates.
	go func() {
		_, _ = pwPipe.Write([]byte("chunk1"))
		// Now stall without closing pwPipe.
	}()
	buf := make([]byte, 32)
	n, err := wrapped.Read(buf)
	if err != nil || string(buf[:n]) != "chunk1" {
		t.Fatalf("first read failed: n=%d err=%v", n, err)
	}
	start := time.Now()
	_, err = wrapped.Read(buf)
	if err == nil || !strings.Contains(err.Error(), "空闲超时") {
		t.Fatalf("expected idle timeout error on stalled stream, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("idle timeout took too long: %v", elapsed)
	}
}
