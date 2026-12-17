package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
	"unsafe"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func isolateProxyLogsBenchState(b *testing.B) {
	b.Helper()
	b.Setenv("HOME", b.TempDir())
	prevRedact := isLogRedactEnabled()
	prevAsync := logRedactAsync.Load()
	logRedactAsync.Store(false)
	setLogRedactEnabled(true)

	logsMutex.Lock()
	prevLogs := proxyLogs
	prevMaxEntries := proxyLogsMaxEntries
	prevMaxBytes := proxyLogsMaxBytes
	proxyLogs = nil
	resetProxyLogPoolLocked()
	logsMutex.Unlock()

	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.dirty = false
	auditHistory.mu.Unlock()

	b.Cleanup(func() {
		logsMutex.Lock()
		proxyLogs = prevLogs
		proxyLogsMaxEntries = prevMaxEntries
		proxyLogsMaxBytes = prevMaxBytes
		rebuildProxyLogPoolLocked()
		logsMutex.Unlock()

		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.dirty = false
		auditHistory.mu.Unlock()

		setLogRedactEnabled(prevRedact)
		logRedactAsync.Store(prevAsync)
	})
}

func BenchmarkProxyLogsSearch(b *testing.B) {
	b.Run("SearchASCII2K_NoMatch", func(b *testing.B) {
		isolateProxyLogsBenchState(b)
		logsMutex.Lock()
		proxyLogsMaxEntries = maxProxyLogsEntriesCap
		proxyLogsMaxBytes = maxProxyLogsBytesCap
		logsMutex.Unlock()

		body := strings.Repeat("System prompt invariant requirement block with structured rules and constraints. ", 180) // ~15KB
		for i := 0; i < 2000; i++ {
			orig := fmt.Sprintf("req-%04d %s", i, body)
			comp := fmt.Sprintf("comp-%04d short summary", i)
			insertProxyLog(ProxyLog{
				ID:       fmt.Sprintf("px-bench-%04d", i),
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Reason:   "compiled ok",
				Original: orig,
				Compiled: comp,
			})
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			items, _, _ := queryProxyLogs("all", "nonexistent_needle_xyz", 1, 20, true)
			if len(items) != 0 {
				b.Fatalf("expected 0 items, got %d", len(items))
			}
		}
	})

	b.Run("SearchASCII2K_AllMatchPage1", func(b *testing.B) {
		isolateProxyLogsBenchState(b)
		logsMutex.Lock()
		proxyLogsMaxEntries = maxProxyLogsEntriesCap
		proxyLogsMaxBytes = maxProxyLogsBytesCap
		logsMutex.Unlock()

		body := strings.Repeat("System prompt invariant requirement block with structured rules and constraints. ", 180)
		for i := 0; i < 2000; i++ {
			insertProxyLog(ProxyLog{
				ID:       fmt.Sprintf("px-match-%04d", i),
				Protocol: "openai",
				Role:     "system",
				Decision: "adopted",
				Reason:   "compiled ok",
				Original: fmt.Sprintf("req-%04d %s", i, body),
				Compiled: fmt.Sprintf("comp-%04d short summary", i),
			})
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			items, _, _ := queryProxyLogs("all", "invariant", 1, 20, true)
			if len(items) != 20 {
				b.Fatalf("expected 20 items, got %d", len(items))
			}
		}
	})

	b.Run("RedactProxyLogClean15KB", func(b *testing.B) {
		isolateProxyLogsBenchState(b)
		body := strings.Repeat("Rule: verify https://docs.example.com/guide and check x = 1 + 2 before reply.\n", 190) // ~15KB
		entry := ProxyLog{
			ID:       "px-redact-clean",
			Protocol: "openai",
			Role:     "system",
			Decision: "kept_original",
			Reason:   "passthrough",
			Original: body,
			Compiled: body,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out := redactProxyLog(entry)
			if out.Redacted {
				b.Fatalf("unexpected redaction on clean prompt")
			}
		}
	})
}

func TestProxyLogsSearchASCIIZeroAllocAndNonASCIIFallback(t *testing.T) {
	isolateProxyState(t)

	body := strings.Repeat("System instruction text without match. ", 300)
	for i := 0; i < 200; i++ {
		insertProxyLog(ProxyLog{
			ID:       fmt.Sprintf("search-%03d", i),
			Protocol: "openai",
			Role:     "system",
			Decision: "adopted",
			Reason:   "compiled",
			Original: fmt.Sprintf("turn-%03d %s", i, body),
			Compiled: fmt.Sprintf("short-%03d", i),
		})
	}
	insertProxyLog(ProxyLog{
		ID:       "search-cjk",
		Protocol: "anthropic",
		Role:     "user",
		Decision: "adopted",
		Reason:   "中文检索 Café",
		Original: "测试非ASCII大小写匹配 Café 关键词",
		Compiled: "short-cjk",
	})

	// Verify non-ASCII case-insensitive match still works.
	items, pag, _ := queryProxyLogs("all", "café", 1, 20, true)
	if len(items) != 1 || items[0].ID != "search-cjk" || pag["filtered_total"].(int) != 1 {
		t.Fatalf("expected non-ASCII search match for café, got items=%+v pag=%+v", items, pag)
	}

	// Verify ASCII non-matching filter allocates 0 B in matchesProxyLogFilter.
	item := ProxyLog{
		Role:     "system",
		Decision: "adopted",
		Reason:   "compiled ok",
		Protocol: "openai",
		Original: body,
		Compiled: body,
	}
	allocs := testing.AllocsPerRun(50, func() {
		if matchesProxyLogFilter(&item, "all", "nonexistent_needle") {
			t.Fatal("unexpected match")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for ASCII matchesProxyLogFilter, got %.1f", allocs)
	}
}

func TestProxyLogsRedactionParityAndZeroAllocFastPath(t *testing.T) {
	isolateAuditHistoryState(t)
	setLogRedactEnabled(true)

	samples := []string{
		"plain text without url or equals",
		"https://docs.example.com/v1/guide without userinfo or query",
		"https://alice:supersecretpass@relay.example.com/v1/chat/completions",
		"https://generativelanguage.googleapis.com/v1beta/models/m:generateContent?key=AIzaSyTest1234567890&alt=sse",
		"https://relay.example.com/hook?foo=1&token=tok_secret_value_99&sig=sig_abc123",
	}
	for i, sample := range samples {
		if got, want := redactURLQuerySecretFast(sample), redactURLQuerySecret(sample); got != want {
			t.Fatalf("redactURLQuerySecretFast parity mismatch[%d]:\n  got:  %q\n  want: %q", i, got, want)
		}
	}

	// Verify 0 B alloc fast-path on 15KB clean prompt containing normal URLs and '=' math.
	clean15KB := strings.Repeat("Check https://docs.example.com/guide and verify x = 1 + 2 before answering.\n", 190)
	if allocs := testing.AllocsPerRun(20, func() {
		if got := redactURLQuerySecretFast(clean15KB); got != clean15KB {
			t.Fatal("unexpected modification")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs for redactURLQuerySecretFast on clean 15KB prompt, got %.1f", allocs)
	}
	cleanEntry := ProxyLog{
		ID:       "clean-15kb",
		Protocol: "openai",
		Role:     "system",
		Decision: "kept_original",
		Reason:   "passthrough",
		Original: clean15KB,
		Compiled: clean15KB,
	}
	if allocs := testing.AllocsPerRun(20, func() {
		out := redactProxyLog(cleanEntry)
		if out.Redacted {
			t.Fatal("unexpected Redacted=true on clean entry")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs for redactProxyLog on clean 15KB entry, got %.1f", allocs)
	}

	// Verify expanded secretPatterns + URL query/userinfo + Role redaction in redactProxyLog and auditHistory.
	entry := redactProxyLog(ProxyLog{
		ID:       "px-redact-expanded",
		Protocol: "openai",
		Role:     `user x-api-key: hdr_secret_123456`,
		Decision: "adopted",
		Reason:   `upstream https://bob:pass1234@proxy.internal/v1?x-goog-api-key=goog_q_secret_99`,
		Original: `{"x-api-key": "json_api_secret_1", "x-goog-api-key": "json_goog_secret_2", "client_secret": "cs_secret_3456", "refresh_token": "rt_secret_7890"}`,
		Compiled: `client_secret=cs_inline_secret_11 refresh_token=rt_inline_secret_22`,
	})
	if !entry.Redacted {
		t.Fatalf("expected entry.Redacted = true")
	}
	for _, secret := range []string{
		"hdr_secret_123456",
		"pass1234",
		"goog_q_secret_99",
		"json_api_secret_1",
		"json_goog_secret_2",
		"cs_secret_3456",
		"rt_secret_7890",
		"cs_inline_secret_11",
		"rt_inline_secret_22",
	} {
		if strings.Contains(entry.Role, secret) ||
			strings.Contains(entry.Reason, secret) ||
			strings.Contains(entry.Original, secret) ||
			strings.Contains(entry.Compiled, secret) {
			t.Fatalf("secret %q leaked in redacted ProxyLog: %+v", secret, entry)
		}
	}

	// Verify appendProxyLog end-to-end with auditHistory preserves Redacted and redacted fields.
	appendProxyLog(ProxyLog{
		ID:       "px-e2e-redact-1",
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Ratio:    "100→50 tok",
		Reason:   "https://u:p@example.com/?token=tok_e2e_123456",
		Original: `{"client_secret": "cs_e2e_998877", "refresh_token": "rt_e2e_112233"}`,
		Compiled: "short",
	})
	hist, ok := findAuditHistoryByID("px-e2e-redact-1")
	if !ok || !hist.Redacted {
		t.Fatalf("expected redacted audit history entry, got ok=%v hist=%+v", ok, hist)
	}
	for _, secret := range []string{"tok_e2e_123456", "cs_e2e_998877", "rt_e2e_112233", "u:p@"} {
		if strings.Contains(hist.Original, secret) || strings.Contains(hist.Reason, secret) {
			t.Fatalf("secret %q leaked into auditHistory: %+v", secret, hist)
		}
	}
}

func TestProxyLogsPendingOutcomeNoteRedactedInAuditHistory(t *testing.T) {
	isolateAuditHistoryState(t)
	setLogRedactEnabled(false)

	const id = "px-pending-secret-note"
	markProxyLogsUpstreamOutcomeWithStatusSync([]string{id}, "upstream_error", "https://u:secretpass@bad.example/v1?key=AIzaPendingSecret12345", 502)
	appendProxyLog(ProxyLog{
		ID:       id,
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Ratio:    "100→50 tok",
		Original: "clean prompt",
		Compiled: "clean",
	})
	hist, ok := findAuditHistoryByID(id)
	if !ok || !hist.Redacted || strings.Contains(hist.Reason, "secretpass") || strings.Contains(hist.Reason, "AIzaPendingSecret12345") {
		t.Fatalf("expected pending outcome note redacted in audit history, got ok=%v hist=%+v", ok, hist)
	}

	// Status-only pending outcome with redaction disabled must also sanitize Reason in auditHistory.
	const statusOnlyID = "px-pending-status-only"
	markProxyLogsUpstreamOutcomeWithStatusSync([]string{statusOnlyID}, "", "", 200)
	appendProxyLog(ProxyLog{
		ID:       statusOnlyID,
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Ratio:    "100→50 tok",
		Reason:   "https://bob:pw@ex.com/?key=AIzaSECRET",
		Original: "o",
		Compiled: "o",
	})
	hist2, ok2 := findAuditHistoryByID(statusOnlyID)
	if !ok2 || !hist2.Redacted || strings.Contains(hist2.Reason, "bob:pw") || strings.Contains(hist2.Reason, "AIzaSECRET") {
		t.Fatalf("expected status-only pending outcome entry Reason redacted in audit history, got ok=%v hist=%+v", ok2, hist2)
	}
}

func TestProxyLogsOutcomeSyncAndPendingOrder(t *testing.T) {
	isolateAuditHistoryState(t)
	startAsyncLogRedaction()
	t.Cleanup(func() {
		drainAsyncLogRedaction(2 * time.Second)
		logRedactAsync.Store(false)
	})

	const id = "px-async-outcome-1"
	appendProxyLog(ProxyLog{
		ID:       id,
		Protocol: "openai",
		Role:     "system",
		Decision: "adopted",
		Ratio:    "200→100 tok",
		Original: "hello world",
		Compiled: "hello",
	})
	markProxyLogsUpstreamOutcomeWithStatus([]string{id}, "upstream_error", "status 503", 503)
	drainAsyncLogRedaction(2 * time.Second)

	got, ok := findProxyLogByID(id)
	if !ok || got.Decision != "upstream_error" || got.UpstreamStatus != 503 {
		t.Fatalf("unexpected proxy log after async outcome: ok=%v got=%+v", ok, got)
	}
	hist, hOK := findAuditHistoryByID(id)
	if !hOK || hist.Decision != "upstream_error" || hist.UpstreamStatus != 503 || hist.SavedTokens != 0 {
		t.Fatalf("unexpected audit history after async outcome: ok=%v hist=%+v", hOK, hist)
	}
}

func TestProxyLogsOversizedUnchangedSameAsOrigAliasesAndSkipsAlloc(t *testing.T) {
	isolateAuditHistoryState(t)
	setLogRedactEnabled(false)

	oversized := strings.Repeat("clean-line-without-secrets-0123456789\n", maxProxyLogTextBytes/38+120)
	if len(oversized) <= maxProxyLogTextBytes {
		t.Fatalf("expected oversized > %d bytes, got %d", maxProxyLogTextBytes, len(oversized))
	}

	// 1) redactProxyLogChecked (redaction disabled) aliases truncated Original to Compiled.
	out, redactedFlag := redactProxyLogChecked(ProxyLog{
		ID:       "px-oversized-unredacted",
		Protocol: "openai",
		Role:     "user",
		Decision: "kept_original",
		Original: oversized,
		Compiled: oversized,
	})
	if redactedFlag {
		t.Fatal("expected redactedFlag=false when redaction is disabled")
	}
	if out.Compiled != out.Original || !strings.HasSuffix(out.Original, "\n...[truncated]") {
		t.Fatalf("expected truncated Original==Compiled, got lenOrig=%d lenComp=%d", len(out.Original), len(out.Compiled))
	}
	if unsafe.StringData(out.Original) != unsafe.StringData(out.Compiled) {
		t.Fatal("expected redactProxyLogChecked to alias truncated Original and Compiled without extra alloc")
	}

	// 2) insertProxyLogWithSanitized (sanitized=true) aliases truncated Original to Compiled
	//    and propagates into auditHistory via sanitizeAuditHistoryEntry.
	insertProxyLogWithSanitized(ProxyLog{
		ID:       "px-oversized-sanitized",
		Protocol: "openai",
		Role:     "user",
		Decision: "kept_original",
		Original: oversized,
		Compiled: oversized,
	}, true)
	stored, ok := findProxyLogByID("px-oversized-sanitized")
	if !ok || stored.Compiled != stored.Original || !strings.HasSuffix(stored.Original, "\n...[truncated]") {
		t.Fatalf("unexpected stored ProxyLog: ok=%v lenOrig=%d lenComp=%d", ok, len(stored.Original), len(stored.Compiled))
	}
	if unsafe.StringData(stored.Original) != unsafe.StringData(stored.Compiled) {
		t.Fatal("expected insertProxyLogWithSanitized to alias truncated Original and Compiled")
	}
	hist, hOK := findAuditHistoryByID("px-oversized-sanitized")
	if !hOK || hist.Compiled != hist.Original || unsafe.StringData(hist.Original) != unsafe.StringData(hist.Compiled) {
		t.Fatalf("expected auditHistory entry to alias truncated Original and Compiled: ok=%v", hOK)
	}

	// 3) Distinct oversized Original and Compiled remain truncated independently.
	other := strings.Repeat("different-line-without-secrets-987654\n", maxProxyLogTextBytes/38+120)
	diffOut, _ := redactProxyLogChecked(ProxyLog{
		ID:       "px-oversized-diff",
		Protocol: "openai",
		Role:     "user",
		Decision: "adopted",
		Original: oversized,
		Compiled: other,
	})
	if diffOut.Compiled == diffOut.Original || !strings.HasSuffix(diffOut.Compiled, "\n...[truncated]") {
		t.Fatalf("expected distinct oversized Compiled to be truncated independently")
	}
}

func TestRedactSecretsPositiveNegativeAndDifferentialParity(t *testing.T) {
	rawRedact := func(s string) string {
		res := s
		for _, p := range secretPatterns {
			res = p.re.ReplaceAllString(res, p.repl)
		}
		return res
	}

	type tc struct {
		name         string
		input        string
		wantRedacted bool
		leaks        []string
	}
	cases := []tc{
		// Negative cases (must NOT redact, must allocate 0 B/op)
		{name: "clean_sys15", input: buildRealCodingAgentSystemPrompt(), wantRedacted: false},
		{name: "clean_urls_and_math", input: "Rule: verify https://docs.example.com/guide and check x = 1 + 2 before reply.", wantRedacted: false},
		{name: "near_miss_sk_word_boundary", input: "Use disk-1234567890abcdef and task-ant-1234567890abcdef in cache.", wantRedacted: false},
		{name: "near_miss_gh_snake", input: "Check high_priority_threshold and github_repo_id in config.", wantRedacted: false},
		{name: "near_miss_bearer_short", input: "Authorization: Bearer short123 or Bearer token must be valid.", wantRedacted: false},
		{name: "near_miss_key_backtick", input: "Redact query params like `key=` and `token=` before logging.", wantRedacted: false},
		{name: "near_miss_assign_short_or_empty", input: `{"api_key": "", "client_secret": "12345", "refresh_token": "abc", "password": "   "}`, wantRedacted: false},
		{name: "near_miss_assign_unrelated_words", input: `summary: "abcdef123456" format = "json_v2" token: short`, wantRedacted: false},

		// Positive cases (must redact all secret shapes cleanly)
		{name: "x_api_key_header", input: `x-api-key: hdr_secret_value_12345`, wantRedacted: true, leaks: []string{"hdr_secret_value_12345"}},
		{name: "x_goog_api_key_header_and_json", input: `{"x-goog-api-key": "AIzaSyGoogHeaderSecret1234567"}`, wantRedacted: true, leaks: []string{"AIzaSyGoogHeaderSecret1234567"}},
		{name: "bearer_mixed_case", input: `Authorization: bEaReR AbCdEf1234567890+=/`, wantRedacted: true, leaks: []string{"AbCdEf1234567890+=/"}},
		{name: "sk_variants", input: `keys sk-1234567890abcdef sk-ant-1234567890abcdef sk-proj-1234567890abcdef`, wantRedacted: true, leaks: []string{"1234567890abcdef"}},
		{name: "aiza_key", input: `AIzaSyTest1234567890abcdefg`, wantRedacted: true, leaks: []string{"AIzaSyTest1234567890abcdefg"}},
		{name: "query_key_param", input: `GET /v1/models?alt=json&KEY=query_key_secret_99&foo=bar`, wantRedacted: true, leaks: []string{"query_key_secret_99"}},
		{name: "client_secret_and_refresh_token", input: `client_secret="cs_val_987654" & refresh_token = 'rt_val_123456'`, wantRedacted: true, leaks: []string{"cs_val_987654", "rt_val_123456"}},
		{name: "assign_multiline_quotes_and_eq", input: "ACCESS-TOKEN\n  : 'tok_multi_123456' pwd==hunter22!", wantRedacted: true, leaks: []string{"tok_multi_123456", "hunter22!"}},
		{name: "unicode_fold_kelvin_and_long_s", input: "api_\u212aey=kelvin_secret_123 \u017fecret_key: long_s_secret_456 ?\u212aey=q_kelvin_789", wantRedacted: true, leaks: []string{"kelvin_secret_123", "long_s_secret_456", "q_kelvin_789"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := redactSecrets(c.input)
			want := rawRedact(c.input)
			if got != want {
				t.Fatalf("parity mismatch:\n got:  %q\n want: %q", got, want)
			}
			if c.wantRedacted && got == c.input {
				t.Fatalf("expected redaction on %q", c.input)
			}
			if !c.wantRedacted && got != c.input {
				t.Fatalf("unexpected redaction on %q -> %q", c.input, got)
			}
			for _, leak := range c.leaks {
				if strings.Contains(got, leak) {
					t.Fatalf("secret %q leaked in %q", leak, got)
				}
			}
		})
	}

	// Verify 0 allocs on sys15 and clean query/assign near-misses.
	for _, clean := range []string{
		buildRealCodingAgentSystemPrompt(),
		strings.Repeat("Rule: verify https://docs.example.com/guide and check x = 1 + 2 before reply.\n", 190),
	} {
		if allocs := testing.AllocsPerRun(20, func() {
			if got := redactSecrets(clean); got != clean {
				t.Fatal("unexpected modification")
			}
		}); allocs != 0 {
			t.Fatalf("expected 0 allocs for redactSecrets on clean prompt, got %.1f", allocs)
		}
	}

	// Query params parity via redactURLQuerySecretFast + redactSecrets across coding-agent tool outputs & fuzzed mix.
	for _, h := range buildRealCodingAgentToolHistory() {
		if got, want := redactSecrets(h.Output), rawRedact(h.Output); got != want {
			t.Fatalf("tool history %s parity mismatch", h.ID)
		}
	}

	rng := rand.New(rand.NewSource(20261212))
	frags := []string{
		"plain ", "https://u:p@ex.com/v1?key=AIzaSy1234567890abcdefghij&token=tok_123456 ",
		"x-api-key: ", "x-goog-api-key=", "client_secret=", "refresh_token:", "password = ", "pwd=",
		"Bearer ", "sk-ant-1234567890abcdef ", "ghp_0123456789abcdefghij ", "AKIA1234567890ABCDEF ",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig1234567890 ",
		"secret123 ", "\"abc\" ", "'xyz_987654' ", ":= ", "中文 ", "short ", "\n",
	}
	for iter := 0; iter < 500; iter++ {
		var b strings.Builder
		parts := 2 + rng.Intn(14)
		for k := 0; k < parts; k++ {
			b.WriteString(frags[rng.Intn(len(frags))])
		}
		s := b.String()
		if got, want := redactSecrets(s), rawRedact(s); got != want {
			t.Fatalf("fuzz parity mismatch on %q:\n got:  %q\n want: %q", s, got, want)
		}
		if gotURL, wantURL := redactURLQuerySecretFast(s), redactURLQuerySecret(s); gotURL != wantURL {
			t.Fatalf("url parity mismatch on %q:\n got:  %q\n want: %q", s, gotURL, wantURL)
		}
	}
}

func TestProxyLogsQuerySecretPrecheckParityAndZeroAlloc(t *testing.T) {
	// Clean text containing '?', '&', and '=' without secret query params must allocate 0 B/op.
	cleanQuery15KB := strings.Repeat("Search https://docs.example.com/path?q=golang&page=2 and check flag = a && b ? 1 : 0.\n", 170)
	if allocs := testing.AllocsPerRun(20, func() {
		if got := redactURLQuerySecretFast(cleanQuery15KB); got != cleanQuery15KB {
			t.Fatal("unexpected modification on clean query/code text")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs for redactURLQuerySecretFast on clean query/code 15KB text, got %.1f", allocs)
	}

	// Differential parity across all 15 query param names, userinfo variants, and Unicode fold chars.
	cases := []string{
		"https://user:pass@host.example/v1/chat?foo=1",
		"https://@host.example/v1/chat",
		"https://host.example/path?key=abc123&x=1",
		"https://host.example/path?api_key=abc&api-key=def&apikey=ghi",
		"https://host.example/path?x-api-key=abc&x-goog-api-key=def",
		"https://host.example/path?authorization=Bearer123&token=t1&access_token=at1&auth=a1",
		"https://host.example/path?secret=s1&sig=s2&signature=s3&password=p1&credential=c1",
		"https://host.example/path?\u212aey=kelvin_val&\u017fecret=longs_val",
		"https://host.example/path?key=&token=\"\"&sig=''",
		"https://user\vpass@example.com",
		"https://host.example/path?key=\vsecret123",
	}
	for i, c := range cases {
		if got, want := redactURLQuerySecretFast(c), redactURLQuerySecret(c); got != want {
			t.Fatalf("case[%d] parity mismatch for %q:\n got:  %q\n want: %q", i, c, got, want)
		}
	}
}

func TestProxyLogsRingPrependOrderingEvictionAndHygiene(t *testing.T) {
	isolateProxyState(t)

	logsMutex.Lock()
	prevMax := proxyLogsMaxEntries
	proxyLogsMaxEntries = 20
	logsMutex.Unlock()
	t.Cleanup(func() {
		logsMutex.Lock()
		proxyLogsMaxEntries = prevMax
		logsMutex.Unlock()
	})

	// Insert >3x maxEntries to cross both geometric growth and wrap/shift boundaries.
	const total = 75
	for i := 0; i < total; i++ {
		insertProxyLog(ProxyLog{
			ID:       fmt.Sprintf("ring-%03d", i),
			Protocol: "openai",
			Role:     "user",
			Decision: "kept_original",
			Original: fmt.Sprintf("unique-body-%03d", i),
			Compiled: fmt.Sprintf("unique-body-%03d", i),
		})
	}

	logsMutex.RLock()
	if len(proxyLogs) != 20 {
		logsMutex.RUnlock()
		t.Fatalf("expected 20 retained logs, got %d", len(proxyLogs))
	}
	for i := 0; i < 20; i++ {
		wantID := fmt.Sprintf("ring-%03d", total-1-i)
		if proxyLogs[i].ID != wantID {
			logsMutex.RUnlock()
			t.Fatalf("proxyLogs[%d].ID = %q; want %q", i, proxyLogs[i].ID, wantID)
		}
	}
	if len(proxyLogTextPool) != 20 {
		logsMutex.RUnlock()
		t.Fatalf("expected 20 unique interned bodies after eviction, got %d", len(proxyLogTextPool))
	}
	// Detachment safety: saving oldLogs then setting proxyLogs=nil must not alias new inserts.
	savedSnapshot := proxyLogs
	savedFirstID := savedSnapshot[0].ID
	logsMutex.RUnlock()

	logsMutex.Lock()
	proxyLogs = nil
	logsMutex.Unlock()

	insertProxyLog(ProxyLog{
		ID:       "detached-new",
		Protocol: "openai",
		Role:     "user",
		Decision: "kept_original",
		Original: "brand-new",
		Compiled: "brand-new",
	})
	if savedSnapshot[0].ID != savedFirstID {
		t.Fatalf("saved oldLogs snapshot was mutated by detached insert: got %q want %q", savedSnapshot[0].ID, savedFirstID)
	}

	// Hygiene bug #1: clearProxyLogs must also clear pendingLogInspectors & pendingLogInspectorOrder.
	clearProxyLogs()
	enrichProxyLogsInspector([]string{"not-yet-landed-1", "not-yet-landed-2"}, inspectorUpdatePayload{
		RequestID: "req-pending",
		Mode:      "live",
	})
	logsMutex.RLock()
	beforePending := len(pendingLogInspectors)
	beforeOrder := len(pendingLogInspectorOrder)
	logsMutex.RUnlock()
	if beforePending != 2 || beforeOrder != 2 {
		t.Fatalf("expected 2 stashed pending inspectors, got map=%d order=%d", beforePending, beforeOrder)
	}
	clearProxyLogs()
	logsMutex.RLock()
	afterPending := len(pendingLogInspectors)
	afterOrder := len(pendingLogInspectorOrder)
	afterPool := len(proxyLogTextPool)
	logsMutex.RUnlock()
	if afterPending != 0 || afterOrder != 0 || afterPool != 0 {
		t.Fatalf("clearProxyLogs left stale state: pending=%d order=%d pool=%d", afterPending, afterOrder, afterPool)
	}

	// Hygiene bug #2: stashPendingLogUpdate must zero popped string slot in backing array.
	m := make(map[string]int, maxPendingLogOutcomes)
	var order []string
	for i := 0; i < maxPendingLogOutcomes; i++ {
		stashPendingLogUpdate(m, &order, fmt.Sprintf("k-%d", i), i)
	}
	backing := order[:cap(order)]
	stashPendingLogUpdate(m, &order, "k-overflow", maxPendingLogOutcomes)
	if backing[0] != "" {
		t.Fatalf("expected popped order slot to be zeroed, got %q", backing[0])
	}
}

func TestProxyLogsSharedInspectorImmutableSlices(t *testing.T) {
	isolateProxyState(t)

	const blocks = 32
	ids := make([]string, 0, blocks)
	for i := 0; i < blocks; i++ {
		id := fmt.Sprintf("shared-insp-%02d", i)
		ids = append(ids, id)
		insertProxyLog(ProxyLog{
			ID:       id,
			Protocol: "openai",
			Role:     fmt.Sprintf("tool:t%d", i),
			Decision: "local_fast",
			Original: fmt.Sprintf("orig-%d", i),
			Compiled: fmt.Sprintf("comp-%d", i),
		})
	}

	upd := inspectorUpdatePayload{
		RequestID:     "req-shared-1",
		ClientName:    "Codex",
		UpstreamModel: "gpt-4o-mini",
		Mode:          "live",
		ReasonCode:    telemetry.ReasonAdoptedLocal,
		ReasonLabel:   "本地无损",
		BlockReasons:  []telemetry.BlockReason{{Role: "tools", Strategy: "local_tool_schema", ReasonCode: telemetry.ReasonAdoptedLocal}},
		WhyAdopted:    []string{"local fast path"},
		Stages:        []telemetry.StageTiming{{Name: "local_compress", Executed: true, Status: "passed"}},
		Metering:      &telemetry.MeteringDetail{OriginalTokens: 500, SentTokens: 300, SavedTokens: 200},
	}
	enrichProxyLogsInspector(ids, upd)

	// Mutate caller's original slices/struct to prove detachment.
	upd.BlockReasons[0].Role = "MUTATED"
	upd.WhyAdopted[0] = "MUTATED"
	upd.Stages[0].Status = "MUTATED"
	upd.Metering.OriginalTokens = 99999

	logsMutex.RLock()
	defer logsMutex.RUnlock()
	if len(proxyLogs) < blocks {
		t.Fatalf("expected at least %d logs, got %d", blocks, len(proxyLogs))
	}
	first := proxyLogs[0]
	last := proxyLogs[blocks-1]
	if first.BlockReasons[0].Role != "tools" || first.WhyAdopted[0] != "local fast path" || first.Stages[0].Status != "passed" || first.Metering.OriginalTokens != 500 {
		t.Fatalf("caller mutation leaked into stored ProxyLog: %+v", first)
	}
	if &first.BlockReasons[0] != &last.BlockReasons[0] || cap(first.BlockReasons) != len(first.BlockReasons) {
		t.Fatalf("expected immutable shared exact-cap BlockReasons across sibling blocks")
	}
	if &first.Stages[0] != &last.Stages[0] || cap(first.Stages) != len(first.Stages) {
		t.Fatalf("expected immutable shared exact-cap Stages across sibling blocks")
	}
	if &first.WhyAdopted[0] != &last.WhyAdopted[0] || cap(first.WhyAdopted) != len(first.WhyAdopted) {
		t.Fatalf("expected immutable shared exact-cap WhyAdopted across sibling blocks")
	}
	if first.Metering != last.Metering {
		t.Fatalf("expected shared immutable Metering pointer across sibling blocks")
	}
}

func TestDialectsIsEnglishOnlySourceASCIIFastPathParity(t *testing.T) {
	ref := func(text string) bool {
		hasASCIIAlpha := false
		for _, r := range text {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				hasASCIIAlpha = true
			}
			if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
				return false
			}
		}
		return hasASCIIAlpha
	}
	cases := []string{
		"",
		"1234567890 !@#$%^&*()",
		"Pure English prompt with numbers 42 and symbols -> <= >=.",
		"Café résumé naïve — Latin accents with ASCII alpha",
		"éèêë",
		"Hello 世界",
		"English with ひらがな",
		"English with カタカナ",
		"English with 한글",
		"🚀🔥✨ only emojis",
		"🚀 English with emojis 🔥",
		"invalid utf8 \xff\xfe bytes with ASCII",
		"\xff\xfe\xfd",
		buildRealCodingAgentSystemPrompt(),
	}
	for i, s := range cases {
		if got, want := isEnglishOnlySource(s), ref(s); got != want {
			t.Fatalf("case[%d] %q: got=%v want=%v", i, s, got, want)
		}
	}
}

func TestConfigLoadHotTTLAndImmediateInvalidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BABEL_CONFIG", "")
	setConfigPathOverride("")
	resetConfigCache()
	t.Cleanup(func() {
		setConfigPathOverride("")
		resetConfigCache()
	})

	cfgPath := filepath.Join(home, ".babel_config.json")
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", Model: "model-v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := loadConfigHot().Profiles["main"].Model; got != "model-v1" {
		t.Fatalf("initial loadConfigHot model=%q; want model-v1", got)
	}

	// 1. writeConfigFile must invalidate immediately (<250ms).
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", Model: "model-v2"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := loadConfigHot().Profiles["main"].Model; got != "model-v2" {
		t.Fatalf("after writeConfigFile loadConfigHot model=%q; want model-v2", got)
	}

	// 2. setConfigPathOverride must invalidate immediately.
	altPath := filepath.Join(home, "alt.json")
	if err := os.WriteFile(altPath, []byte(`{"active_profile":"alt","profiles":{"alt":{"name":"alt","model":"model-alt"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	setConfigPathOverride(altPath)
	if got := loadConfigHot().Profiles["alt"].Model; got != "model-alt" {
		t.Fatalf("after setConfigPathOverride loadConfigHot model=%q; want model-alt", got)
	}
	setConfigPathOverride("")
	if got := loadConfigHot().Profiles["main"].Model; got != "model-v2" {
		t.Fatalf("after clearing override loadConfigHot model=%q; want model-v2", got)
	}

	// 3. External disk edit is served from TTL cache briefly, then picked up after TTL or resetConfigCache.
	if err := os.WriteFile(cfgPath, []byte(`{"active_profile":"main","profiles":{"main":{"name":"main","model":"model-v3-external"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Exact loadConfig() still sees external disk edit immediately.
	if got := loadConfig().Profiles["main"].Model; got != "model-v3-external" {
		t.Fatalf("loadConfig() did not immediately see external disk edit, got %q", got)
	}
	// After another external edit, resetConfigCache forces loadConfigHot() to reload immediately.
	if err := os.WriteFile(cfgPath, []byte(`{"active_profile":"main","profiles":{"main":{"name":"main","model":"model-v4-reset"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	resetConfigCache()
	if got := loadConfigHot().Profiles["main"].Model; got != "model-v4-reset" {
		t.Fatalf("after resetConfigCache loadConfigHot model=%q; want model-v4-reset", got)
	}
}

func TestOpenAISSEHintSinglePassDifferentialParity(t *testing.T) {
	ref := func(b []byte) bool {
		return bytes.Contains(b, []byte(`"error"`)) ||
			bytes.Contains(b, []byte(`"response.failed"`)) ||
			bytes.Contains(b, []byte(`"response.incomplete"`)) ||
			bytes.Contains(b, []byte("finish_reason")) ||
			bytes.Contains(b, []byte("prompt_tokens"))
	}
	fixed := []string{
		"",
		`"error"`,
		`x"error"`,
		`"error"x`,
		`"erro"`,
		`error"`,
		`finish_reason`,
		`xfinish_reason`,
		`finish_reasonx`,
		`finish_reaso`,
		`prompt_tokens`,
		`prompt_token`,
		`"response.failed"`,
		`"response.incomplete"`,
		`"response.fail"`,
		`"response.completed"`,
		`{"id":"c1","choices":[{"index":0,"delta":{"content":"chunk with r . _ quotes \"e"}}]}`,
		`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":42}}`,
	}
	for _, s := range fixed {
		b := []byte(s)
		if got, want := hasOpenAISSEInterestingHint(b), ref(b); got != want {
			t.Fatalf("hint mismatch for %q: got=%v want=%v", s, got, want)
		}
	}
	rng := rand.New(rand.NewSource(20261217))
	frags := []string{`"`, `e`, `r`, `o`, `_`, `.`, `f`, `p`, `"error"`, `finish_reason`, `prompt_tokens`, `"response.`, `failed"`, `incomplete"`, `delta`, `content`, ` `, `{`, `}`}
	for iter := 0; iter < 500; iter++ {
		var buf bytes.Buffer
		parts := 1 + rng.Intn(12)
		for k := 0; k < parts; k++ {
			buf.WriteString(frags[rng.Intn(len(frags))])
		}
		b := buf.Bytes()
		if got, want := hasOpenAISSEInterestingHint(b), ref(b); got != want {
			t.Fatalf("random hint mismatch for %q: got=%v want=%v", string(b), got, want)
		}
	}
	// Verify Unicode whitespace around [DONE] still matches terminal identically.
	s := newOpenAISSEUsageSampler()
	s.Write([]byte("data: \u00a0[DONE]\u00a0\n\n"))
	if !s.IsComplete() {
		t.Fatal("expected NBSP-padded [DONE] to be recognized as terminal")
	}
}

func TestPassthroughFastPathMalformedJSONAndMultiProtocolParity(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	// 1. Differential parity of inspectPassthroughPayload across all 4 protocols (incl. reversed keys).
	protoCases := []struct {
		name  string
		proto string
		kind  protocol.Kind
		path  string
		body  string
	}{
		{
			name:  "openai_chat_reversed_keys",
			proto: "openai",
			kind:  protocol.KindOpenAI,
			path:  "/v1/chat/completions",
			body:  `{"stream":true,"messages":[{"content":"sys prompt","role":"system"},{"content":[{"text":"hello user","type":"text"}],"role":"user"},{"content":"tool out","role":"tool"}],"model":"gpt-4o"}`,
		},
		{
			name:  "openai_responses",
			proto: "openai",
			kind:  protocol.KindResponses,
			path:  "/v1/responses",
			body:  `{"model":"o3","instructions":"be terse","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"ping"}]},{"type":"function_call_output","output":"result-body"}]}`,
		},
		{
			name:  "anthropic_mixed",
			proto: "anthropic",
			kind:  protocol.KindAnthropic,
			path:  "/v1/messages",
			body:  `{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"sys rules"}],"messages":[{"content":[{"type":"text","text":"hi"},{"type":"tool_result","content":"tr-out"}],"role":"user"}]}`,
		},
		{
			name:  "gemini_generate_stream",
			proto: "gemini",
			kind:  protocol.KindGemini,
			path:  "/v1beta/models/gemini-2.5-pro:streamGenerateContent",
			body:  `{"systemInstruction":{"parts":[{"text":"sys g"}]},"contents":[{"role":"user","parts":[{"text":"hi g"},{"text":"secret thought","thought":true}]}]}`,
		},
	}
	for _, tc := range protoCases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			payload, err := decodeProxyPayload(raw)
			if err != nil {
				t.Fatalf("decodeProxyPayload: %v", err)
			}
			wantRole, wantSnap := extractProxyPromptSnapshot(tc.proto, payload)
			wantModel := protocol.For(tc.kind).ExtractModel(payload, tc.path)
			wantStream, _ := payload["stream"].(bool)
			if !wantStream && isGeminiStreamGeneratePath(tc.path) {
				wantStream = true
			}
			got, ok := inspectPassthroughPayload(context.Background(), raw, tc.proto, tc.kind, tc.path, "o200k_base")
			if !ok {
				t.Fatalf("inspectPassthroughPayload returned ok=false")
			}
			if got.upstreamModel != wantModel || got.isStream != wantStream || got.snapRole != wantRole || got.snapText != wantSnap {
				t.Fatalf("parity mismatch:\n got:  model=%q stream=%v role=%q snap=%q\n want: model=%q stream=%v role=%q snap=%q",
					got.upstreamModel, got.isStream, got.snapRole, got.snapText,
					wantModel, wantStream, wantRole, wantSnap)
			}
		})
	}

	// 2. Malformed JSON in passthrough mode MUST still return HTTP 400 (and never forward upstream).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":321}}\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", UpstreamOpenAI: upstream.URL + "/v1", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	ptMode := "passthrough"
	_ = updateProxyPolicy(proxyPolicyPatch{ProxyMode: &ptMode})
	mux := newServerMux()

	for _, bad := range []string{"", "{", "[1,2,3]", `{"model":"gpt-4o"} trailing`, `{"model":bad}`} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-test")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("passthrough malformed JSON %q returned status=%d; want 400", bad, rec.Code)
		}
	}

	// 3. Large (>64KB) streaming passthrough request preserves X-Babel-Status, upstreamModel, and SSE usage capture.
	largeRaw, _ := json.Marshal(map[string]any{
		"model":  "gpt-4o-large-sse",
		"stream": true,
		"messages": []map[string]any{
			{"role": "system", "content": strings.Repeat("Large passthrough system block. ", 2500)},
			{"role": "user", "content": "ok"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(largeRaw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "passthrough" {
		t.Fatalf("large SSE passthrough failed: code=%d status=%q", rec.Code, rec.Header().Get("X-Babel-Status"))
	}
	lookup := costLedger.QueryByRequestID(rec.Header().Get("X-Babel-Request-Id"))
	if !lookup.Found || lookup.Entry == nil || lookup.Entry.UpstreamModel != "gpt-4o-large-sse" || lookup.Entry.OriginalTokens != 321 || lookup.Entry.SentTokens != 321 || !lookup.Entry.ExactMetering {
		t.Fatalf("large SSE passthrough telemetry mismatch: %+v", lookup.Entry)
	}

	// 4. Transport idle-connection shutdown helper closes custom-timeout and local probe transports cleanly.
	_ = proxyOutboundTransportForTimeout(3 * time.Second)
	closeAllOutboundIdleConnections()
	sharedLocalProbeTransport.CloseIdleConnections()
}

func TestLogsWeakETagStableAcrossServerTimeUnixAndSnapshotSeq(t *testing.T) {
	// 1. Direct helper test: advancing server_time_unix & snapshot_seq must keep ETag
	// identical and return HTTP 304 on matching If-None-Match while 200 OK splices both.
	basePayload := func() map[string]any {
		return map[string]any{
			"instance_id": "inst-etag-test",
			"logs":        []ProxyLog{},
		}
	}

	req1 := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	rec1 := httptest.NewRecorder()
	writeJSONWithWeakETagAndSnapshotSeq(rec1, req1, basePayload(), 10, 1700000001)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first call status=%d; want 200", rec1.Code)
	}
	etag1 := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag1, `W/"`) {
		t.Fatalf("expected weak ETag, got %q", etag1)
	}
	var doc1 struct {
		InstanceID     string `json:"instance_id"`
		ServerTimeUnix int64  `json:"server_time_unix"`
		SnapshotSeq    uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &doc1); err != nil {
		t.Fatalf("unmarshal 1: %v body=%s", err, rec1.Body.String())
	}
	if doc1.InstanceID != "inst-etag-test" || doc1.ServerTimeUnix != 1700000001 || doc1.SnapshotSeq != 10 {
		t.Fatalf("unexpected doc1: %+v", doc1)
	}

	// Conditional GET after +65s wall-clock jump and higher snapshot_seq MUST return 304 with same ETag.
	req304 := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	req304.Header.Set("If-None-Match", etag1)
	rec304 := httptest.NewRecorder()
	writeJSONWithWeakETagAndSnapshotSeq(rec304, req304, basePayload(), 11, 1700000066)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 || rec304.Header().Get("ETag") != etag1 {
		t.Fatalf("expected 304 with identical ETag across server_time_unix jump: code=%d bodyLen=%d etag=%q want=%q",
			rec304.Code, rec304.Body.Len(), rec304.Header().Get("ETag"), etag1)
	}

	// Unconditional GET after +65s wall-clock jump MUST return 200 with updated server_time_unix & snapshot_seq and identical ETag.
	req2 := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	rec2 := httptest.NewRecorder()
	writeJSONWithWeakETagAndSnapshotSeq(rec2, req2, basePayload(), 12, 1700000067)
	if rec2.Code != http.StatusOK || rec2.Header().Get("ETag") != etag1 {
		t.Fatalf("expected 200 with identical ETag: code=%d etag=%q want=%q", rec2.Code, rec2.Header().Get("ETag"), etag1)
	}
	var doc2 struct {
		ServerTimeUnix int64  `json:"server_time_unix"`
		SnapshotSeq    uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &doc2); err != nil {
		t.Fatalf("unmarshal 2: %v body=%s", err, rec2.Body.String())
	}
	if doc2.ServerTimeUnix != 1700000067 || doc2.SnapshotSeq != 12 {
		t.Fatalf("expected updated server_time_unix=1700000067 & snapshot_seq=12, got %+v", doc2)
	}

	// Empty payload object edge case must also splice valid JSON cleanly.
	recEmpty := httptest.NewRecorder()
	writeJSONWithWeakETagAndSnapshotSeq(recEmpty, httptest.NewRequest(http.MethodGet, "/api/logs", nil), map[string]any{}, 13, 1700000068)
	var docEmpty struct {
		ServerTimeUnix int64  `json:"server_time_unix"`
		SnapshotSeq    uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &docEmpty); err != nil || docEmpty.ServerTimeUnix != 1700000068 || docEmpty.SnapshotSeq != 13 {
		t.Fatalf("empty object splice failed: err=%v doc=%+v body=%s", err, docEmpty, recEmpty.Body.String())
	}

	// 2. End-to-end GET /api/logs?view=summary&page=1&page_size=20 includes server_time_unix & snapshot_seq and honors 304.
	isolateDomainIntegration(t)
	isolateProxyState(t)
	mux := newServerMux()
	rA := httptest.NewRequest(http.MethodGet, "/api/logs?view=summary&page=1&page_size=20", nil)
	wA := httptest.NewRecorder()
	mux.ServeHTTP(wA, rA)
	if wA.Code != http.StatusOK {
		t.Fatalf("GET /api/logs status=%d body=%s", wA.Code, wA.Body.String())
	}
	var logsDoc struct {
		ServerTimeUnix int64  `json:"server_time_unix"`
		SnapshotSeq    uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(wA.Body.Bytes(), &logsDoc); err != nil || logsDoc.ServerTimeUnix <= 0 || logsDoc.SnapshotSeq == 0 {
		t.Fatalf("GET /api/logs missing server_time_unix/snapshot_seq: err=%v doc=%+v", err, logsDoc)
	}
	rB := httptest.NewRequest(http.MethodGet, "/api/logs?view=summary&page=1&page_size=20", nil)
	rB.Header.Set("If-None-Match", wA.Header().Get("ETag"))
	wB := httptest.NewRecorder()
	mux.ServeHTTP(wB, rB)
	if wB.Code != http.StatusNotModified || wB.Body.Len() != 0 {
		t.Fatalf("conditional GET /api/logs status=%d bodyLen=%d; want 304 empty", wB.Code, wB.Body.Len())
	}
}

func TestProxyLogsInspectorRedactionSEC02(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	setLogRedactEnabled(true)

	const (
		secretQuery  = "AIzaSySecret1234567890"
		secretSK     = "sk-proj-secret1234567890abcdef"
		secretBearer = "secret-tok-99999999"
	)
	rawSecrets := []string{secretQuery, secretSK, secretBearer}
	assertNoRawSecrets := func(label, body string) {
		t.Helper()
		for _, sec := range rawSecrets {
			if strings.Contains(body, sec) {
				t.Fatalf("%s leaked raw secret %q in payload:\n%s", label, sec, body)
			}
		}
	}

	// 1. Live sibling logs + pending (not-yet-landed) log enriched with secrets in every inspector field.
	for _, id := range []string{"sec02-live-1", "sec02-live-2"} {
		appendProxyLog(ProxyLog{
			ID:       id,
			Protocol: "gemini",
			Role:     "user",
			Decision: "kept_original",
			Original: "clean original text",
			Compiled: "clean original text",
		})
	}

	origEvidence := []string{
		`dropped literal: "https://generativelanguage.googleapis.com/v1beta/models?key=` + secretQuery + `"`,
		"token=" + secretSK,
	}
	origIssues := []string{
		"missing literal: Bearer " + secretBearer,
		"url ?key=" + secretQuery + " dropped",
	}
	upd := inspectorUpdatePayload{
		RequestID:     "req-sec02-live",
		ClientName:    "Gemini CLI",
		UpstreamModel: "gemini-2.5-pro",
		Mode:          "live",
		ReasonCode:    telemetry.ReasonValidationFailedFallback,
		ReasonLabel:   "校验失败 " + secretSK,
		ReasonDetail:  "dropped ?key=" + secretQuery + " and Bearer " + secretBearer + " and " + secretSK,
		BlockReasons: []telemetry.BlockReason{
			{
				Role:             "tool:?key=" + secretQuery,
				Strategy:         "deep",
				ReasonCode:       telemetry.ReasonValidationFailedFallback,
				ReasonLabel:      "fallback Bearer " + secretBearer,
				ValidationMethod: "local_guards",
			},
		},
		WhyAdopted: []string{"evidence " + secretSK + " & Bearer " + secretBearer},
		Stages: []telemetry.StageTiming{
			{
				Name:       "validate",
				Label:      "语义校验",
				Executed:   true,
				Status:     "failed",
				DurationMs: 12.5,
				Method:     "local_guards",
				Detail:     "validation rejected: ?key=" + secretQuery + " / " + secretSK,
				Evidence:   origEvidence,
				Attempts: []telemetry.ValidationAttempt{
					{
						Attempt:    1,
						Method:     "local_guards",
						Status:     "failed",
						DurationMs: 12.5,
						Detail:     "attempt failed for Bearer " + secretBearer,
						Issues:     origIssues,
					},
				},
			},
		},
		Metering: &telemetry.MeteringDetail{OriginalTokens: 300, SentTokens: 300, SavedTokens: 0},
	}

	enrichProxyLogsInspector([]string{"sec02-live-1", "sec02-live-2", "sec02-pending-1"}, upd)

	// Caller's original nested slices must remain untouched (no in-place mutation).
	if !strings.Contains(origEvidence[0], secretQuery) || !strings.Contains(origIssues[0], secretBearer) {
		t.Fatalf("enrichProxyLogsInspector mutated caller's nested slices in place")
	}

	// Land the pending entry after enrichment to verify pendingLogInspectors path.
	appendProxyLog(ProxyLog{
		ID:       "sec02-pending-1",
		Protocol: "gemini",
		Role:     "user",
		Decision: "kept_original",
		Original: "clean pending body",
		Compiled: "clean pending body",
	})

	// Also test direct appendProxyLog with pre-populated inspector fields & outcome note with secret.
	appendProxyLog(ProxyLog{
		ID:           "sec02-direct-1",
		Protocol:     "openai",
		Role:         "user",
		Decision:     "adopted",
		Original:     "clean body",
		Compiled:     "clean comp",
		ReasonDetail: "inline detail " + secretSK,
		Stages: []telemetry.StageTiming{{
			Name:     "validate",
			Detail:   "inline stage Bearer " + secretBearer,
			Evidence: []string{"https://example.com?key=" + secretQuery},
		}},
	})
	markProxyLogsUpstreamOutcomeWithStatusSync([]string{"sec02-direct-1"}, "upstream_error", "upstream failed at ?key="+secretQuery, 502)

	// Verify sibling slice sharing & exact-cap immutability preserved across live sibling logs.
	logsMutex.RLock()
	var live1, live2 ProxyLog
	for _, l := range proxyLogs {
		if l.ID == "sec02-live-1" {
			live1 = l
		} else if l.ID == "sec02-live-2" {
			live2 = l
		}
	}
	logsMutex.RUnlock()
	if !live1.Redacted || !live2.Redacted {
		t.Fatalf("expected Redacted=true on enriched proxy logs, got live1=%v live2=%v", live1.Redacted, live2.Redacted)
	}
	if unsafe.SliceData(live1.Stages) != unsafe.SliceData(live2.Stages) ||
		unsafe.SliceData(live1.Stages[0].Evidence) != unsafe.SliceData(live2.Stages[0].Evidence) ||
		unsafe.SliceData(live1.Stages[0].Attempts) != unsafe.SliceData(live2.Stages[0].Attempts) ||
		unsafe.SliceData(live1.Stages[0].Attempts[0].Issues) != unsafe.SliceData(live2.Stages[0].Attempts[0].Issues) {
		t.Fatalf("expected immutable shared nested stage slices across sibling ProxyLogs")
	}
	if cap(live1.Stages) != len(live1.Stages) ||
		cap(live1.Stages[0].Evidence) != len(live1.Stages[0].Evidence) ||
		cap(live1.Stages[0].Attempts) != len(live1.Stages[0].Attempts) ||
		cap(live1.Stages[0].Attempts[0].Issues) != len(live1.Stages[0].Attempts[0].Issues) {
		t.Fatalf("expected exact-capacity clamped slices on immutable stage slices")
	}

	// Verify HTTP endpoints /api/logs, /api/logs?id=..., /api/history, /api/history?id=... leak zero secrets.
	mux := newServerMux()
	for _, path := range []string{
		"/api/logs",
		"/api/logs?id=sec02-live-1",
		"/api/logs?id=sec02-pending-1",
		"/api/logs?id=sec02-direct-1",
		"/api/history",
		"/api/history?id=sec02-live-1",
		"/api/history?id=sec02-pending-1",
		"/api/history?id=sec02-direct-1",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		assertNoRawSecrets("GET "+path, rec.Body.String())
		if !strings.Contains(rec.Body.String(), "***[REDACTED]") {
			t.Fatalf("GET %s expected redacted markers in response: %s", path, rec.Body.String())
		}
	}

	// 2. Verify telemetry_bridge observation recorders scrub secrets before StageTrace / DryRunLab.
	tracker := &requestUsageTracker{}
	tctx := withRequestUsageTracker(context.Background(), tracker)
	recordRequestBlockReason(tctx, "tool:?key="+secretQuery, "deep", telemetry.ReasonValidationFailedFallback, "fallback "+secretSK, "local_guards")
	recordRequestLiteralRepairObservation(tctx, time.Millisecond, false, "repair failed for Bearer "+secretBearer)
	recordRequestValidationObservation(tctx, "local_guards", "failed", 2*time.Millisecond, []string{
		"dropped ?key=" + secretQuery,
		"dropped " + secretSK,
	})
	recordRequestValidationRejectionReused(tctx, "local_guards", []string{"cached rejection Bearer " + secretBearer})
	recordRequestValidationRepaired(tctx, "local_guards", true, "reused for ?key="+secretQuery)
	obs := tracker.snapshotObservations()
	obsJSON, err := json.Marshal(struct {
		BlockReasons     []telemetry.BlockReason
		PrimaryReason    string
		ValidationIssues []string
		RejIssues        []string
		Attempts         []telemetry.ValidationAttempt
	}{
		BlockReasons:     obs.blockReasons,
		PrimaryReason:    obs.primaryFallbackReason,
		ValidationIssues: obs.validationIssues,
		RejIssues:        obs.validationRejectionIssues,
		Attempts:         obs.validationAttempts,
	})
	if err != nil {
		t.Fatalf("marshal obs: %v", err)
	}
	assertNoRawSecrets("telemetry_bridge snapshotObservations", string(obsJSON))

	// 3. When logRedactEnabled=false, /api/logs preserves raw inspector fields while audit_history still redacts via COW without mutating proxyLogs.
	setLogRedactEnabled(false)
	appendProxyLog(ProxyLog{
		ID:       "sec02-noredact-1",
		Protocol: "openai",
		Role:     "user",
		Decision: "kept_original",
		Original: "clean text",
		Compiled: "clean text",
	})
	enrichProxyLogsInspector([]string{"sec02-noredact-1"}, upd)

	recLog := httptest.NewRecorder()
	mux.ServeHTTP(recLog, httptest.NewRequest(http.MethodGet, "/api/logs?id=sec02-noredact-1", nil))
	if recLog.Code != http.StatusOK || !strings.Contains(recLog.Body.String(), secretSK) {
		t.Fatalf("expected unredacted /api/logs when logRedactEnabled=false, code=%d body=%s", recLog.Code, recLog.Body.String())
	}
	recHist := httptest.NewRecorder()
	mux.ServeHTTP(recHist, httptest.NewRequest(http.MethodGet, "/api/history?id=sec02-noredact-1", nil))
	if recHist.Code != http.StatusOK {
		t.Fatalf("GET /api/history?id=sec02-noredact-1 status=%d", recHist.Code)
	}
	assertNoRawSecrets("GET /api/history (toggle off)", recHist.Body.String())
}
