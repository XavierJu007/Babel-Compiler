package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unsafe"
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
