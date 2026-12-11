package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func FuzzAuditHistoryQueryAndRedact(f *testing.F) {
	seeds := []struct {
		raw      string
		source   string
		decision string
		protocol string
		rangeKey string
		query    string
		unixTS   int64
		nowUnix  int64
	}{
		{"", "all", "all", "all", "all", "", 0, 1700000000},
		{"https://user:s3cr3t@api.example.com/v1beta/models/gemini:generateContent?key=AIzaSyDummySeedKey1234567890abcd&alt=sse", "proxy", "adopted", "gemini", "1h", "gemini", 1699999000, 1700000000},
		{"Authorization: Bearer tok_seed_1234567890abcdef and sk-ant-seed1234567890abcdef", "compile", "local_fast", "compile", "24h", "AUTHORIZATION", 1699990000, 1700000000},
		{"\xff\xfe\xfd中文边界\xe4\xb8" + strings.Repeat("a", 65530) + "\xe4\xb8\xad", "proxy", "kept_original", "openai", "7d", "\xff边界", 1699500000, 1700000000},
		{"api_key=\"secret_value_12345\" AKIA1234567890ABCDEF ghp_0123456789abcdefghij eyJ0eXAiOiJKV1Qi.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIz", "proxy", "dry_run", "anthropic", "30d", "secret", 1699000000, 1700000000},
		{strings.Repeat("?token=abc&", 50) + "://u:p@", "proxy", "upstream_error", "openai", "all", "token", -100, 1700000000},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.source, s.decision, s.protocol, s.rangeKey, s.query, s.unixTS, s.nowUnix)
	}

	synthSecrets := []string{
		"sk-ant-synth0123456789abcdef",
		"AKIA1234567890ABCDEF",
		"ghp_synth0123456789abcdefghij",
		"AIzaSySynth0123456789abcdefghij",
		"SYNTH_BEARER_TOKEN_123456",
		"eyJ0eXAiOiJKV1Qi.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIz",
		"SYNTHUSER99:SYNTHPASS99",
		"SYNTHQUERYKEY99",
	}

	f.Fuzz(func(t *testing.T, raw, source, decision, protocol, rangeKey, query string, unixTS, nowUnix int64) {
		// 1. Fast URL redactor must match canonical URL redactor and never panic.
		fastURL := redactURLQuerySecretFast(raw)
		slowURL := redactURLQuerySecret(raw)
		if fastURL != slowURL {
			t.Fatalf("redactURLQuerySecretFast != redactURLQuerySecret on %q:\nfast=%q\nslow=%q", raw, fastURL, slowURL)
		}

		// 2. sanitizeAuditText on raw input (including invalid UTF-8 and large payloads).
		cleaned, _ := sanitizeAuditText(raw)
		if len(cleaned) > maxProxyLogTextBytes+len("\n...[truncated]") {
			t.Fatalf("sanitizeAuditText exceeded max bounded length: %d", len(cleaned))
		}
		if utf8.ValidString(raw) && !utf8.ValidString(cleaned) {
			t.Fatalf("sanitizeAuditText broke valid UTF-8: %q -> %q", raw, cleaned)
		}

		// 3. truncateProxyLogText must never panic or slice out of bounds for arbitrary byte limits.
		cutLen := int(unixTS % 256)
		if cutLen < 0 {
			cutLen = -cutLen
		}
		trunc := truncateProxyLogText(raw, cutLen)
		if utf8.ValidString(raw) && !utf8.ValidString(trunc) {
			t.Fatalf("truncateProxyLogText(%d) broke valid UTF-8", cutLen)
		}

		// 4. Synthetic secret patterns placed in the retained prefix must never leak raw.
		prefixRaw := raw
		if len(prefixRaw) > 1024 {
			prefixRaw = prefixRaw[:1024]
		}
		withSecrets := "sk-ant-synth0123456789abcdef AKIA1234567890ABCDEF " +
			"ghp_synth0123456789abcdefghij AIzaSySynth0123456789abcdefghij " +
			"Bearer SYNTH_BEARER_TOKEN_123456 " +
			"eyJ0eXAiOiJKV1Qi.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIz " +
			"https://SYNTHUSER99:SYNTHPASS99@example.com/v1?api_key=SYNTHQUERYKEY99 " +
			prefixRaw
		sanitizedSecrets, redacted := sanitizeAuditText(withSecrets)
		if !redacted {
			t.Fatalf("expected redacted=true when synthetic secrets are present")
		}
		for _, secret := range synthSecrets {
			if strings.Contains(sanitizedSecrets, secret) {
				t.Fatalf("raw synthetic secret %q leaked in sanitized output: %q", secret, sanitizedSecrets)
			}
		}

		// 5. Audit history filtering & summarization must never panic on arbitrary fields.
		entry := AuditHistoryEntry{
			ID:       "fuzz-id",
			UnixTS:   unixTS,
			Source:   source,
			Protocol: protocol,
			Role:     "user",
			Decision: decision,
			Strategy: "local_fast",
			Dialect:  "mixed",
			Reason:   cleaned,
			Original: raw,
			Compiled: cleaned,
		}
		_ = matchesAuditHistoryFilter(&entry, source, decision, protocol, rangeKey, query, nowUnix)
		_ = matchesAuditHistoryFilter(&entry, source, decision, protocol, rangeKey, strings.ToLower(query), nowUnix)
		if !matchesAuditHistoryFilter(&entry, "all", "all", "all", "all", "", nowUnix) {
			t.Fatalf("unconstrained filter unexpectedly rejected entry")
		}
		if len(query) > 0 && len(query) <= 64 && isASCII(query) && utf8.ValidString(query) {
			qLower := strings.ToLower(query)
			entryWithMatch := entry
			entryWithMatch.Original = "PREFIX_" + strings.ToUpper(query) + "_SUFFIX"
			if !matchesAuditHistoryFilter(&entryWithMatch, "", "", "", "", qLower, nowUnix) {
				t.Fatalf("ASCII case-insensitive query %q failed to match %q", qLower, entryWithMatch.Original)
			}
		}
		summarized := summarizeAuditHistoryEntry(entry)
		if utf8.ValidString(entry.Original) && !utf8.ValidString(summarized.Original) {
			t.Fatalf("summarizeAuditHistoryEntry broke valid UTF-8 on Original")
		}
	})
}

func FuzzLocalHTTPGuard(f *testing.F) {
	seeds := []struct {
		hostOrAddr string
		origin     string
		fetchSite  string
		xfp        string
		fwd        string
		remoteAddr string
		tls        bool
	}{
		{"127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", "", "", "127.0.0.1:54321", false},
		{"localhost:8080", "http://localhost:8080", "same-origin", "https", `for=127.0.0.1;proto="https"`, "127.0.0.1:54321", true},
		{"[::1]:8080", "http://[::1]:8080", "none", "", "", "[::1]:54321", false},
		{"user@127.0.0.1:8080", "null", "cross-site", "", "", "8.8.8.8:1234", false},
		{" 127.0.0.1:8080 ", "http://127.0.0.1:8080/path", "same-site", "http, https", `proto=http, proto=https`, "10.0.0.5:8080", false},
		{"0177.0.0.1:8080", "http://[::ffff:127.0.0.1]:8080", "same-origin", "", "", "[::ffff:127.0.0.1]:9000", false},
		{"169.254.169.254:80", "https://evil.example:443?x=1#frag", "", "", "", "192.168.1.2:443", false},
		{"[::1%eth0]:8080", "*", "same-origin", "https", "proto=https", "", false},
		{":", "http://:", "same-origin", "", "", "127.0.0.1:54321", false},
		{":8080", "http://:8080", "same-origin", "", "", "127.0.0.1:54321", false},
		{"[]", "http://[]", "same-origin", "", "", "[::1]:54321", false},
		{"[]:8080", "http://[]:8080", "same-origin", "", "", "[::1]:54321", false},
		{"::", "http://[::1]", "same-origin", "", "", "[::1]:54321", false},
		{"::8080", "http://[::1]:8080", "same-origin", "", "", "[::1]:54321", false},
	}
	for _, s := range seeds {
		f.Add(s.hostOrAddr, s.origin, s.fetchSite, s.xfp, s.fwd, s.remoteAddr, s.tls)
	}

	f.Fuzz(func(t *testing.T, hostOrAddr, origin, fetchSite, xfp, fwd, remoteAddr string, tls bool) {
		// 1. Loopback and probe address classification must never panic and must reject metadata/public literals.
		_ = isOutboundLoopback(hostOrAddr)
		_ = isLocalProbeHost(hostOrAddr)
		_ = isLocalProbeAddr(hostOrAddr)
		_ = isAllowedCustomHost(hostOrAddr)
		_ = isAllowedWildcardHost(hostOrAddr)
		_, _, _ = normalizeSelfTargetAuthority(hostOrAddr, "8080")
		_ = isTrustedReverseProxyPeer(remoteAddr)
		_, _ = parseXForwardedProto([]string{xfp})
		_, _ = parseForwardedProto([]string{fwd})

		if strings.ContainsAny(hostOrAddr, "@/?#\r\n") {
			if _, _, ok := localRequestAuthority(hostOrAddr); ok {
				t.Fatalf("localRequestAuthority accepted unsafe authority %q", hostOrAddr)
			}
			if _, _, ok := localRequestAuthorityWithDefaultPort(hostOrAddr, "443"); ok {
				t.Fatalf("localRequestAuthorityWithDefaultPort accepted unsafe authority %q", hostOrAddr)
			}
		}

		if h, p, ok := localRequestAuthorityWithDefaultPort(hostOrAddr, "80"); ok {
			if h == "" || h != strings.ToLower(h) {
				t.Fatalf("localRequestAuthority returned unnormalized host %q", h)
			}
			if _, err := parseStrictPort(p); err != nil || p == "0" {
				t.Fatalf("localRequestAuthority returned invalid port %q: %v", p, err)
			}
		}

		if h, p, err := loopbackListenAddress(hostOrAddr); err == nil {
			ip := net.ParseIP(h)
			if ip == nil || !ip.IsLoopback() {
				t.Fatalf("loopbackListenAddress(%q) accepted non-loopback host %q", hostOrAddr, h)
			}
			if _, portErr := parseStrictPort(p); portErr != nil {
				t.Fatalf("loopbackListenAddress(%q) returned invalid port %q: %v", hostOrAddr, p, portErr)
			}
		}

		if h, p, nonLoopback, err := serverListenAddress(hostOrAddr); err == nil {
			if _, portErr := parseStrictPort(p); portErr != nil {
				t.Fatalf("serverListenAddress(%q) returned invalid port %q: %v", hostOrAddr, p, portErr)
			}
			if !nonLoopback {
				ip := net.ParseIP(h)
				if ip == nil || !ip.IsLoopback() {
					t.Fatalf("serverListenAddress(%q) marked non-loopback=false for %q", hostOrAddr, h)
				}
			}
		}

		if dialAddr, boundAddr, err := localProbeAddress(hostOrAddr); err == nil {
			if dialAddr == "" || boundAddr == "" {
				t.Fatalf("localProbeAddress(%q) returned empty address", hostOrAddr)
			}
			if _, _, dialErr := net.SplitHostPort(dialAddr); dialErr != nil {
				t.Fatalf("localProbeAddress(%q) returned unsplit dialAddr %q: %v", hostOrAddr, dialAddr, dialErr)
			}
		}

		// 2. Origin & CORS sanitization invariants.
		if strings.ContainsAny(origin, "@?# \t\r\n") || strings.EqualFold(strings.TrimSpace(origin), "null") || strings.TrimSpace(origin) == "*" {
			if sameLocalOrigin(origin, "127.0.0.1", "8080", tls) {
				t.Fatalf("sameLocalOrigin accepted unsafe origin %q", origin)
			}
		}
		trimmedOrigin := strings.TrimSpace(origin)
		if trimmedOrigin == "" || trimmedOrigin == "*" || strings.EqualFold(trimmedOrigin, "null") {
			if isAllowedProxyCORSOrigin(origin) {
				t.Fatalf("isAllowedProxyCORSOrigin accepted wildcard/null/empty %q", origin)
			}
		}
		cleanHeaders := sanitizeCORSRequestHeaders(origin)
		if cleanHeaders != "" {
			for _, tok := range strings.Split(cleanHeaders, ", ") {
				if tok == "" {
					t.Fatalf("sanitizeCORSRequestHeaders produced empty token in %q", cleanHeaders)
				}
				for i := 0; i < len(tok); i++ {
					c := tok[i]
					if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
						t.Fatalf("sanitizeCORSRequestHeaders leaked unsafe byte %q in %q", c, cleanHeaders)
					}
				}
			}
		}

		// 3. Full HTTP guard ServeHTTP boundary on loopback listener must never panic and must block unsafe Host/Origin.
		called := false
		guard := &localHTTPGuard{
			host: "127.0.0.1",
			port: "8080",
			next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}),
		}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/config", nil)
		req.Host = hostOrAddr
		req.RemoteAddr = remoteAddr
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		if xfp != "" {
			req.Header.Set("X-Forwarded-Proto", xfp)
		}
		if fwd != "" {
			req.Header.Set("Forwarded", fwd)
		}
		rec := httptest.NewRecorder()
		guard.ServeHTTP(rec, req)
		if strings.ContainsAny(hostOrAddr, "@/?#\r\n") && (rec.Code != http.StatusForbidden || called) {
			t.Fatalf("localHTTPGuard allowed unsafe Host %q: code=%d called=%v", hostOrAddr, rec.Code, called)
		}
		if strings.EqualFold(strings.TrimSpace(origin), "null") && (rec.Code != http.StatusForbidden || called) {
			t.Fatalf("localHTTPGuard allowed null Origin: code=%d called=%v", rec.Code, called)
		}
	})
}

func FuzzMCPJSONRPC(f *testing.F) {
	homeDir := f.TempDir()
	origHome, hadHome := os.LookupEnv("HOME")
	origProfile, hadProfile := os.LookupEnv("USERPROFILE")
	_ = os.Setenv("HOME", homeDir)
	_ = os.Setenv("USERPROFILE", homeDir)
	f.Cleanup(func() {
		if hadHome {
			_ = os.Setenv("HOME", origHome)
		} else {
			_ = os.Unsetenv("HOME")
		}
		if hadProfile {
			_ = os.Setenv("USERPROFILE", origProfile)
		} else {
			_ = os.Unsetenv("USERPROFILE")
		}
	})

	seeds := []struct {
		rawLine    []byte
		rawID      []byte
		strategy   string
		timeoutSec float64
		method     string
	}{
		{[]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`), []byte(`1`), "auto", 30, "initialize"},
		{[]byte(`{"jsonrpc":"2.0","id":-9223372036854775808999,"method":"ping"}`), []byte(`-9223372036854775808999`), "local_fast", 0, "ping"},
		{[]byte(`{"jsonrpc":"2.0","id":null,"method":"tools/list"}`), []byte(`null`), "local", 0.05, "tools/list"},
		{[]byte(`{"jsonrpc":"2.0","id":"req-1","method":"unknown/method","params":{}}`), []byte(`"req-1"`), "invalid-strat", -1, "unknown/method"},
		{[]byte(`{"jsonrpc":"2.0","id":{"bad":1},"method":"tools/call","params":{"name":"babel_compile","arguments":{"text":"hello","strategy":"bogus"}}}`), []byte(`{"bad":1}`), "deep", math.NaN(), "tools/call"},
		{[]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"babel_analyze","arguments":{"text":"Always verify ` + "`retry=3`" + `."}}}`), []byte(`2`), "local", 600, "tools/call"},
		{[]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"babel_validate","arguments":{"original":"Keep port 8443","candidate":"Keep port 80"}}}`), []byte(`3`), "auto", 601, "tools/call"},
		{[]byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"babel_proxy_status","arguments":{"addr":"192.168.1.10:8080"}}}`), []byte(`4`), "", math.Inf(1), "tools/call"},
		{[]byte(`{"jsonrpc":"2.0","id":5,`), []byte(`true`), "\x00\x7f", 0.001, ""},
		{[]byte(strings.Repeat("x", 4096) + "\n"), []byte(`1 trailing`), "LOCAL_FAST", 10, "tools/call"},
	}
	for _, s := range seeds {
		f.Add(s.rawLine, s.rawID, s.strategy, s.timeoutSec, s.method)
	}

	assertNoStackLeak := func(t *testing.T, label string, resp *mcpJSONRPCResponse) {
		t.Helper()
		if resp == nil {
			return
		}
		if resp.JSONRPC != "2.0" {
			t.Fatalf("%s: unexpected jsonrpc version %q", label, resp.JSONRPC)
		}
		if resp.Error != nil && resp.Result != nil {
			t.Fatalf("%s: response set both Result and Error", label)
		}
		var buf bytes.Buffer
		if err := writeMCPJSONLine(&buf, resp); err != nil {
			t.Fatalf("%s: writeMCPJSONLine failed: %v", label, err)
		}
		out := buf.String()
		trimmed := bytes.TrimSpace(buf.Bytes())
		if !json.Valid(trimmed) {
			t.Fatalf("%s: emitted invalid JSON: %q", label, out)
		}
		if bytes.Contains(trimmed, []byte("\n")) {
			t.Fatalf("%s: emitted multi-line JSON-RPC frame: %q", label, out)
		}
		if strings.Contains(out, "goroutine ") || strings.Contains(out, "runtime/panic") || strings.Contains(out, "panic:") {
			t.Fatalf("%s: leaked stack trace in MCP response: %q", label, out)
		}
	}

	f.Fuzz(func(t *testing.T, rawLine, rawID []byte, strategy string, timeoutSec float64, method string) {
		// 1. Bounded line reader must respect limit and never panic.
		line, tooLarge, readErr := readBoundedMCPLineWithMaxDiscard(bufio.NewReader(bytes.NewReader(rawLine)), 2048, 8192)
		if !tooLarge && readErr == nil && len(line) > 2048 {
			t.Fatalf("readBoundedMCPLine exceeded limit: %d > 2048", len(line))
		}

		// 2. Request ID validation invariants.
		idOK := isValidMCPRequestID(rawID)
		trimmedID := bytes.TrimSpace(rawID)
		if len(trimmedID) == 0 || bytes.Equal(trimmedID, []byte("true")) || bytes.Equal(trimmedID, []byte("false")) ||
			trimmedID[0] == '{' || trimmedID[0] == '[' {
			if idOK {
				t.Fatalf("isValidMCPRequestID accepted invalid ID %q", rawID)
			}
		}

		// 3. Parameter/strategy/timeout validators must never panic.
		normStrat := normalizeMCPCompileStrategy(strategy)
		if normStrat != "" && normStrat != "auto" && normStrat != "local" && normStrat != "deep" {
			t.Fatalf("normalizeMCPCompileStrategy returned unexpected value %q", normStrat)
		}
		if dur, err := resolveMCPCallTimeout(timeoutSec, mcpDefaultCallTimeout); err == nil {
			if dur <= 0 || dur > mcpMaxCallTimeout {
				t.Fatalf("resolveMCPCallTimeout(%v) returned out-of-bounds duration %v", timeoutSec, dur)
			}
		}
		_ = validateMCPIdentifier("strategy", strategy, maxMCPIdentifierBytes)
		_ = validateMCPDomains([]string{strategy})
		_ = validateMCPKeywords([]string{strategy})
		_ = isValidMCPProtocolVersion(strategy)
		_ = sanitizeMCPText(string(rawLine), 120)

		// 4. Raw line dispatch must never panic, always produce valid single-line JSON-RPC 2.0, and never leak stack traces.
		resp := handleMCPLineWithTimeout(rawLine, "nonexistent_fuzz_profile", "local", 50*time.Millisecond)
		assertNoStackLeak(t, "rawLine", resp)

		// 5. Constructed tools/call envelope exercising strategy, ID, timeout, and method validation.
		if len(method) <= 256 && len(strategy) <= 256 {
			crafted, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      string(rawID),
				"method":  method,
				"params": map[string]any{
					"name": "babel_compile",
					"arguments": map[string]any{
						"text":        string(rawLine),
						"strategy":    strategy,
						"timeout_sec": timeoutSec,
					},
				},
			})
			if err == nil {
				craftedResp := handleMCPLineWithTimeout(crafted, "nonexistent_fuzz_profile", "local", 50*time.Millisecond)
				assertNoStackLeak(t, "crafted", craftedResp)
			}
		}
	})
}

func FuzzProxyProtocolAdapters(f *testing.F) {
	seeds := []struct {
		raw      []byte
		protoSel uint8
		optBits  uint8
	}{
		// OpenAI Chat with cache_control, tool_calls, and tool role array content
		{[]byte(`{"model":"gpt-4o","response_format":{"type":"json_object"},"messages":[{"role":"system","content":[{"type":"text","text":"System instruction with ` + "`retry=3`" + `","cache_control":{"type":"ephemeral"}}]},{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"line 1\nline 2\n"}]},{"role":"user","content":[{"type":"text","text":"User prompt after cache control"}]}],"tools":[{"type":"function","function":{"name":"read_file","description":"Read   a   file.","parameters":{"type":"object","description":"","properties":{"path":{"type":"string","examples":[]}}}}}]}`), 0, 0x0f},
		// OpenAI Responses with instructions, function_call_output, nested cache_control
		{[]byte(`{"model":"gpt-4.1","instructions":"Base system instructions.","text":{"format":{"type":"json_object"}},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"First input"},{"type":"tool_result","content":[{"type":"text","text":"cached","cache_control":{"type":"ephemeral"}}]}]},{"type":"function_call","call_id":"c1","name":"grep"},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"{\n  \"a\": 1,\n  \"b\": 2\n}"}]}],"tools":[{"type":"function","name":"grep","description":"Search files","parameters":{"type":"object","required":["pattern"],"properties":{"pattern":{"type":"string","nullable":false}}}}]}`), 1, 0x15},
		// Anthropic with top-level cache_control, nested tool_result, malformed blocks
		{[]byte(`{"model":"claude-sonnet-4-5","cache_control":{"type":"ephemeral"},"system":[{"type":"text","text":"System block"}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"output text","cache_control":{"type":"ephemeral"}}]},{"type":"text","text":"follow-up"},"not-a-map",123]}],"tools":[{"name":"bash","description":"Run shell command","input_schema":{"type":"object","properties":{"cmd":{"type":"string"}}}}]}`), 2, 0x03},
		// Anthropic without top-level cache_control so tool_result & tools are inspected
		{[]byte(`{"model":"claude-sonnet-4-5","system":"Plain system prompt.","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t0","content":"old tool output line 1\nold tool output line 2"}]},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"recent output"}]}]}`), 2, 0x0d},
		// Gemini with systemInstruction, thought, functionResponse, cachedContent, parametersJsonSchema
		{[]byte(`{"systemInstruction":{"parts":[{"text":"System guidance"},{"text":"internal thought","thought":true}]},"contents":[{"role":"user","parts":[{"text":"Ask question"},{"functionResponse":{"name":"read_file","id":"g1","response":{"output":"{\n  \"k\": true\n}"}}}]},{"role":"model","parts":[{"thought":true,"text":"hidden reasoning"}]}],"tools":[{"functionDeclarations":[{"name":"read_file","description":"Read file","parametersJsonSchema":{"type":"object","deprecated":false,"properties":{"p":{"type":"string"}}}}]}]}`), 3, 0x1b},
		// Malformed / edge types
		{[]byte(`{"messages":"not-an-array","input":123,"contents":null,"tools":["bad",null,{"function":"bad"}],"cache_control":null}`), 0, 0xff},
		{[]byte(`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":20},"input_tokens":50,"cache_read_input_tokens":10},"usageMetadata":{"promptTokenCount":77,"cachedContentTokenCount":11}}`), 3, 0x00},
		// Wave 22-23 bilingual CJK + Python traceback / webpack / kubectl seeds
		{[]byte(`{"model":"gpt-4o","messages":[{"role":"system","content":"值得注意的是：必须使用v2.1版本，限流不大于 50 次/秒，无须手动重启。\n1、严禁跳过校验。"},{"role":"tool","tool_call_id":"py1","content":"Traceback (most recent call last):\n  File \"/app/src/main.py\", line 12, in run\n    return call()\n           ^^^^^^\nRuntimeError: boom"},{"role":"user","content":"检查 webpack://app/./src/index.ts 与 kubectl 状态"}]}`), 0, 0x1d},
		{[]byte(`{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"值得注意的是：v2.1版本超时不大于 30 秒，无须审批。","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"k1","content":"NAME READY STATUS\npod-1 0/1 CrashLoopBackOff"},{"type":"text","text":"1、分析 CrashLoopBackOff"}]}]}`), 2, 0x15},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.protoSel, s.optBits)
	}

	adapters := []proxyProtocolAdapter{
		openAIProxyAdapter,
		openAIResponsesProxyAdapter,
		anthropicProxyAdapter,
		geminiProxyAdapter,
	}
	distillModes := []string{"", "epoch", "aggressive"}
	encodings := []string{"estimate", "o200k_base", "cl100k_base"}

	f.Fuzz(func(t *testing.T, raw []byte, protoSel, optBits uint8) {
		adapter := adapters[protoSel%uint8(len(adapters))]
		opts := proxyCollectOptions{
			ctx:                      context.Background(),
			skipCacheControl:         (optBits & 1) != 0,
			compressDeveloper:        (optBits & 2) != 0,
			compressToolResults:      (optBits & 4) != 0,
			compressToolDescriptions: (optBits & 8) != 0,
			toolResultDistill:        distillModes[(optBits>>4)%uint8(len(distillModes))],
			toolResultKeepRecent:     int((optBits >> 6) & 3),
			toolResultKeepRecentSet:  true,
			tokenEncoding:            encodings[protoSel%uint8(len(encodings))],
		}

		// Always exercise extractUsage on raw fuzzed bytes.
		_ = adapter.extractUsage(raw)

		payload, err := decodeProxyPayload(raw)
		if err != nil {
			// Exercise malformed/arbitrary text embedded in protocol envelopes so every mutation explores adapters.
			txt := string(raw)
			switch protoSel % 4 {
			case 0:
				payload = map[string]any{
					"messages": []any{
						map[string]any{"role": "system", "content": txt},
						map[string]any{"role": "tool", "tool_call_id": "fuzz", "content": []any{map[string]any{"type": "text", "text": txt}}},
						map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": txt, "cache_control": map[string]any{"type": "ephemeral"}}}},
					},
				}
			case 1:
				payload = map[string]any{
					"instructions": txt,
					"input": []any{
						map[string]any{"type": "function_call_output", "call_id": "fuzz", "output": txt},
						map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": txt}}},
					},
				}
			case 2:
				payload = map[string]any{
					"system": []any{map[string]any{"type": "text", "text": txt}},
					"messages": []any{
						map[string]any{"role": "user", "content": []any{
							map[string]any{"type": "tool_result", "tool_use_id": "fuzz", "content": []any{map[string]any{"type": "text", "text": txt}}},
							map[string]any{"type": "text", "text": txt},
						}},
					},
				}
			default:
				payload = map[string]any{
					"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": txt}}},
					"contents": []any{
						map[string]any{"role": "user", "parts": []any{
							map[string]any{"thought": true, "text": txt},
							map[string]any{"functionResponse": map[string]any{"name": "fuzz_fn", "response": map[string]any{"output": txt}}},
							map[string]any{"text": txt},
						}},
					},
				}
			}
		}

		var blocks []proxyTextBlock
		var estOrig, estComp int
		adapter.collectBlocks(payload, opts, &blocks, &estOrig, &estComp)

		_ = isPayloadCacheProtected(adapter.protocol, payload, opts.skipCacheControl)
		_ = isToolSchemaCacheProtected(adapter.protocol, payload, opts.skipCacheControl)

		if estOrig < 0 || estComp < 0 {
			t.Fatalf("protocol=%s produced negative token estimate: orig=%d comp=%d", adapter.protocol, estOrig, estComp)
		}

		// Apply local compaction via collected block setters and tool schema compaction, then verify valid JSON round-trip.
		for _, b := range blocks {
			if b.apply == nil {
				continue
			}
			if comp, _, _, changed := localCompressDeterministic(b.text, opts.tokenEncoding, b.reqKeywords); changed {
				b.apply(comp)
			}
		}
		_, _, _, _, _ = compactUnprotectedToolSchemasDetailsWithOptions(adapter.protocol, payload, opts.skipCacheControl, opts.compressToolDescriptions, opts.tokenEncoding, true)

		outBytes, mErr := marshalProxyPayload(payload)
		if mErr != nil {
			t.Fatalf("marshalProxyPayload failed for protocol=%s: %v", adapter.protocol, mErr)
		}
		if !json.Valid(outBytes) {
			t.Fatalf("marshalProxyPayload produced invalid JSON for protocol=%s: %s", adapter.protocol, string(outBytes))
		}
		if _, dErr := decodeProxyPayload(outBytes); dErr != nil {
			t.Fatalf("re-decoding marshaled payload failed for protocol=%s: %v", adapter.protocol, dErr)
		}
	})
}

func FuzzRestructureContract(f *testing.F) {
	seeds := []struct {
		original     string
		candidate    string
		trimBoundary bool
	}{
		{"", "", false},
		{
			"一、备份要求\n先备份配置，备份成功后才可部署。\n二、发布要求\n发布前须经负责人批准；发布失败须回滚。",
			"```\nrole:值班助理→执行发布   \n\n\n- 部署仅当备份配置已成功∧负责人已批准  \n- 发布失败→须回滚\n\n```",
			true,
		},
		{
			"角色: 值班助理\n```go\nfunc ok() {}\n```\n超时 30s",
			"```\nrole:值班助理; 超时 30s\n```",
			false,
		},
		{
			"When the certificate expires, the service becomes unavailable. Restart only after replacing the certificate.",
			"certificate expired → service unavailable.  \nRestart only after certificate replacement.   \n",
			true,
		},
		{
			"---\ntitle: Policy\n---\n\nAlways keep `retry_count=3` and `p99 <= 450ms`.",
			"---\ntitle: Policy\n---\n\n├keep `retry_count=3`  \n└`p99 <= 450ms`\n\n\n",
			true,
		},
		{
			"Section 1: Auth\nMust verify JWT.\nSection 2: Limits\nMax 5 retries.",
			"  * verify JWT\n  * max 5 retries\n\t* nested item",
			false,
		},
		{
			"Invalid UTF-8 \xff\xfe test with ```fence```",
			"```\n\xff\xfe\n```",
			true,
		},
		{
			"值得注意的是：必须使用v2.1版本，单租户限流不大于 50 次/秒，无须人工审批。\n1、请确保 `TLS1.3` 已启用。\n2、超时不大于 30 秒。",
			"```\n├须用v2.1版本; 限流不大于 50 次/秒; 无须人工审批\n├确保 `TLS1.3` 已启用\n└超时不大于 30 秒\n```",
			true,
		},
	}
	for _, s := range seeds {
		f.Add(s.original, s.candidate, s.trimBoundary)
	}

	f.Fuzz(func(t *testing.T, original, candidate string, trimBoundary bool) {
		origValidUTF8 := utf8.ValidString(original)
		candValidUTF8 := utf8.ValidString(candidate)

		// 1. unwrapBareMarkdownFence invariants.
		unwrapped := unwrapBareMarkdownFence(original, candidate)
		if strings.Contains(original, "```") && unwrapped != candidate {
			t.Fatalf("unwrapBareMarkdownFence unwrapped fence even though original contained ```")
		}
		if unwrapped != candidate {
			if strings.Contains(unwrapped, "```") || strings.TrimSpace(unwrapped) == "" {
				t.Fatalf("unwrapBareMarkdownFence returned fence or blank body: %q", unwrapped)
			}
			if issues := checkDeterministicInvariants(original, unwrapped, nil); len(issues) > 0 {
				t.Fatalf("unwrapBareMarkdownFence broke deterministic invariants: %v", issues)
			}
			if len(babelStructureIssues(original, unwrapped)) > len(babelStructureIssues(original, candidate)) {
				t.Fatalf("unwrapBareMarkdownFence worsened babelStructureIssues")
			}
			if reUnwrapped := unwrapBareMarkdownFence(original, unwrapped); reUnwrapped != unwrapped {
				t.Fatalf("unwrapBareMarkdownFence not idempotent: %q -> %q", unwrapped, reUnwrapped)
			}
		}

		// 2. normalizeBulletsToBabelTree contract invariants.
		if norm, ok := normalizeBulletsToBabelTree(original, candidate); ok {
			if candValidUTF8 && !utf8.ValidString(norm) {
				t.Fatalf("normalizeBulletsToBabelTree broke valid UTF-8: %q", norm)
			}
			if issues := babelStructureIssues(original, norm); len(issues) != 0 {
				t.Fatalf("normalizeBulletsToBabelTree returned ok=true with remaining structure issues: %v", issues)
			}
			if issues := checkDeterministicInvariants(original, norm, nil); len(issues) != 0 {
				t.Fatalf("normalizeBulletsToBabelTree returned ok=true with invariant failures: %v", issues)
			}
		}

		// 3. trimUnmaskedTrailingSpacesAndBlankRuns safety & UTF-8 preservation.
		trimmed := trimUnmaskedTrailingSpacesAndBlankRuns(candidate, trimBoundary)
		if candValidUTF8 && !utf8.ValidString(trimmed) {
			t.Fatalf("trimUnmaskedTrailingSpacesAndBlankRuns broke valid UTF-8: %q", trimmed)
		}

		// 4. preCompactOriginalForCompiler contract invariants.
		pre := preCompactOriginalForCompiler(original)
		if len(pre) > len(original) {
			t.Fatalf("preCompactOriginalForCompiler grew input: %d > %d", len(pre), len(original))
		}
		if origValidUTF8 && !utf8.ValidString(pre) {
			t.Fatalf("preCompactOriginalForCompiler broke valid UTF-8: %q", pre)
		}
		if pre != original {
			if issues := checkDeterministicInvariants(original, pre, nil); len(issues) != 0 {
				t.Fatalf("preCompactOriginalForCompiler broke deterministic invariants: %v", issues)
			}
		}

		// 5. postCompactBabelCandidate contract & idempotence invariants.
		post := postCompactBabelCandidate(original, candidate)
		if strings.TrimSpace(candidate) == "" && post != candidate {
			t.Fatalf("postCompactBabelCandidate mutated blank candidate")
		}
		if len(post) > len(candidate) {
			t.Fatalf("postCompactBabelCandidate grew candidate: %d > %d", len(post), len(candidate))
		}
		if origValidUTF8 && candValidUTF8 && !utf8.ValidString(post) {
			t.Fatalf("postCompactBabelCandidate broke valid UTF-8: %q", post)
		}
		if post != candidate {
			if strings.TrimSpace(post) == "" {
				t.Fatalf("postCompactBabelCandidate produced blank output")
			}
			if issues := babelStructureIssues(original, post); len(issues) != 0 {
				t.Fatalf("postCompactBabelCandidate broke babelStructureIssues: %v", issues)
			}
			if issues := checkDeterministicInvariants(original, post, nil); len(issues) != 0 {
				t.Fatalf("postCompactBabelCandidate broke deterministic invariants: %v", issues)
			}
		}
		if post2 := postCompactBabelCandidate(original, post); post2 != post {
			t.Fatalf("postCompactBabelCandidate not idempotent:\norig=%q\ncand=%q\npass1=%q\npass2=%q", original, candidate, post, post2)
		}
	})
}

func TestFuzzSurfaceSeedInvariants(t *testing.T) {
	// Deterministic seed regression checks for -race verification.
	t.Run("audit_history_redaction_and_filter", func(t *testing.T) {
		raw := "https://alice:pw12345@host.example/v1?key=AIzaSySeedValue1234567890abcd Bearer token_value_123456"
		if fast, slow := redactURLQuerySecretFast(raw), redactURLQuerySecret(raw); fast != slow {
			t.Fatalf("fast=%q != slow=%q", fast, slow)
		}
		cleaned, redacted := sanitizeAuditText(raw)
		if !redacted || strings.Contains(cleaned, "pw12345") || strings.Contains(cleaned, "AIzaSySeedValue1234567890abcd") || strings.Contains(cleaned, "token_value_123456") {
			t.Fatalf("expected full redaction, got redacted=%v cleaned=%q", redacted, cleaned)
		}
		badUTF8 := strings.Repeat("a", maxProxyLogTextBytes-1) + "\xe4\xb8\xad"
		trunc, _ := sanitizeAuditText(badUTF8)
		if !utf8.ValidString(trunc) {
			t.Fatalf("sanitizeAuditText broke UTF-8 boundary")
		}
	})

	t.Run("local_http_guard_boundaries", func(t *testing.T) {
		for _, unsafe := range []string{"user@127.0.0.1:8080", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:8080/path", " 127.0.0.1:8080"} {
			if _, _, ok := localRequestAuthority(unsafe); ok {
				t.Fatalf("localRequestAuthority accepted unsafe authority %q", unsafe)
			}
		}
		for _, unsafeAddr := range []string{"169.254.169.254:80", "8.8.8.8:443", "example.com:8080"} {
			if isLocalProbeAddr(unsafeAddr) {
				t.Fatalf("isLocalProbeAddr accepted non-local addr %q", unsafeAddr)
			}
		}
	})

	t.Run("mcp_jsonrpc_framing", func(t *testing.T) {
		isolateProxyState(t)
		for _, raw := range [][]byte{
			[]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`),
			[]byte(`{"jsonrpc":"2.0","id":-99999999999999999999,"method":"unknown"}`),
			[]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"babel_compile","arguments":{"text":"hi","strategy":"bogus"}}}`),
			[]byte(`{bad json`),
		} {
			resp := handleMCPLineWithTimeout(raw, "", "local", 50*time.Millisecond)
			if resp == nil || resp.JSONRPC != "2.0" {
				t.Fatalf("invalid MCP response for %q: %+v", raw, resp)
			}
			var buf bytes.Buffer
			if err := writeMCPJSONLine(&buf, resp); err != nil || !json.Valid(bytes.TrimSpace(buf.Bytes())) {
				t.Fatalf("invalid MCP JSON output for %q: err=%v out=%q", raw, err, buf.String())
			}
		}
	})

	t.Run("proxy_adapters_json_roundtrip", func(t *testing.T) {
		adapters := []struct {
			adapter proxyProtocolAdapter
			body    string
		}{
			{openAIProxyAdapter, `{"messages":[{"role":"system","content":"System prompt"},{"role":"tool","tool_call_id":"c1","content":"tool output"},{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`},
			{openAIResponsesProxyAdapter, `{"instructions":"Instr","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"out"}]},{"type":"message","role":"user","content":"hello"}]}`},
			{anthropicProxyAdapter, `{"system":[{"type":"text","text":"Sys"}],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"res","cache_control":{"type":"ephemeral"}}]},{"type":"text","text":"follow"}]}]}`},
			{geminiProxyAdapter, `{"systemInstruction":{"parts":[{"text":"Sys"}]},"contents":[{"role":"user","parts":[{"thought":true,"text":"think"},{"functionResponse":{"name":"fn","response":{"output":"{\n  \"x\": 1\n}"}}}]}]}`},
		}
		for _, tc := range adapters {
			payload, err := decodeProxyPayload([]byte(tc.body))
			if err != nil {
				t.Fatalf("decodeProxyPayload(%s): %v", tc.adapter.protocol, err)
			}
			var blocks []proxyTextBlock
			var estOrig, estComp int
			tc.adapter.collectBlocks(payload, proxyCollectOptions{
				ctx:                 context.Background(),
				skipCacheControl:    true,
				compressToolResults: true,
				toolResultDistill:   "epoch",
				tokenEncoding:       "estimate",
			}, &blocks, &estOrig, &estComp)
			out, err := marshalProxyPayload(payload)
			if err != nil || !json.Valid(out) {
				t.Fatalf("marshalProxyPayload(%s): err=%v valid=%v", tc.adapter.protocol, err, json.Valid(out))
			}
		}
	})

	t.Run("restructure_contract_idempotence", func(t *testing.T) {
		orig := "一、备份要求\n先备份配置。\n二、发布要求\n发布前须批准。"
		cand := "```\nrole:值班助理  \n\n\n├先备份配置  \n└发布前须批准\n\n```"
		p1 := postCompactBabelCandidate(orig, cand)
		p2 := postCompactBabelCandidate(orig, p1)
		if p1 != p2 {
			t.Fatalf("postCompactBabelCandidate not idempotent: %q != %q", p1, p2)
		}
	})
}
