package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestAPIReportAuthMethodAndQueryValidation(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	const tok = "report-api-secret-token-42"
	t.Setenv("BABEL_AUTH_TOKEN", tok)

	// 1. Missing auth -> 401 with Cache-Control: no-store & Vary headers.
	req := httptest.NewRequest(http.MethodGet, "/api/report", nil)
	rec := httptest.NewRecorder()
	handleAPIReport(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status=%d, want 401", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("401 Cache-Control=%q, want no-store", got)
	}
	if !headerContainsToken(rec.Header().Values("Vary"), "Authorization") || !headerContainsToken(rec.Header().Values("Vary"), "X-Babel-Auth-Token") {
		t.Fatalf("401 missing Vary tokens: %v", rec.Header().Values("Vary"))
	}

	// 2. Wrong auth -> 401.
	req = httptest.NewRequest(http.MethodGet, "/api/report", nil)
	req.Header.Set("X-Babel-Auth-Token", "wrong-token")
	rec = httptest.NewRecorder()
	handleAPIReport(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong auth status=%d, want 401", rec.Code)
	}

	// 3. Non-GET methods -> 405 with Allow: GET.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req = httptest.NewRequest(method, "/api/report", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec = httptest.NewRecorder()
		handleAPIReport(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status=%d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
			t.Fatalf("%s Allow=%q, want GET", method, allow)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s Cache-Control=%q, want no-store", method, got)
		}
	}

	// 4. Invalid range -> 400.
	for _, badRange := range []string{"30d", "all", "0h", "../7d"} {
		req = httptest.NewRequest(http.MethodGet, "/api/report?range="+badRange, nil)
		req.Header.Set("X-Babel-Auth-Token", tok)
		rec = httptest.NewRecorder()
		handleAPIReport(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("range=%q status=%d, want 400", badRange, rec.Code)
		}
	}

	// 5. Invalid format -> 400.
	for _, badFmt := range []string{"csv", "html", "yaml", "markdown"} {
		req = httptest.NewRequest(http.MethodGet, "/api/report?format="+badFmt, nil)
		req.Header.Set("X-Babel-Auth-Token", tok)
		rec = httptest.NewRecorder()
		handleAPIReport(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("format=%q status=%d, want 400", badFmt, rec.Code)
		}
	}

	// 6. Default params -> range=7d, format=json.
	req = httptest.NewRequest(http.MethodGet, "/api/report", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	handleAPIReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("default GET status=%d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("json Content-Type=%q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("json Cache-Control=%q, want no-store", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", nosniff)
	}
	var doc SavingsReportSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode default JSON: %v", err)
	}
	if doc.Range != "7d" {
		t.Fatalf("default range=%q, want 7d", doc.Range)
	}
	if doc.GeneratedAt == "" || doc.Version == "" {
		t.Fatalf("expected non-empty generated_at & version, got %+v", doc)
	}

	// 7. format=md headers & attachment filename for each valid range.
	for _, rng := range []string{"1h", "24h", "7d"} {
		req = httptest.NewRequest(http.MethodGet, "/api/report?range="+rng+"&format=md", nil)
		req.Header.Set("X-Babel-Auth-Token", tok)
		rec = httptest.NewRecorder()
		handleAPIReport(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("md range=%s status=%d, want 200", rng, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
			t.Fatalf("md Content-Type=%q, want text/markdown; charset=utf-8", ct)
		}
		wantDisp := fmt.Sprintf(`attachment; filename="babel-savings-report-%s.md"`, rng)
		if cd := rec.Header().Get("Content-Disposition"); cd != wantDisp {
			t.Fatalf("md Content-Disposition=%q, want %q", cd, wantDisp)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("md Cache-Control=%q, want no-store", cc)
		}
		if strings.HasPrefix(rec.Body.String(), utf8BOM) {
			t.Fatalf("md output must not have UTF-8 BOM")
		}
		if !strings.Contains(rec.Body.String(), "# Babel Savings Report ("+rng+")") {
			t.Fatalf("md output missing title for range %s:\n%s", rng, rec.Body.String())
		}
	}
}

func TestAPIReportAggregatesLedgerXRaySessionsAndGuardrails(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	now := time.Now().UTC()

	// Seed 6 distinct clients, 6 distinct models, 6 distinct protocols to verify top-5 capping & sorting.
	protos := []string{"anthropic", "openai", "responses", "gemini", "mcp_bridge", "custom_proto"}
	for i := 0; i < 6; i++ {
		count := 6 - i // client-0 has 6 reqs, ..., client-5 has 1 req
		for j := 0; j < count; j++ {
			orig := int64(2000)
			saved := int64(0)
			outcome := "passthrough"
			reason := telemetry.ReasonTooShort
			if j%2 == 0 {
				saved = int64(600 + i*10)
				outcome = "adopted"
				reason = telemetry.ReasonAdoptedLocal
			}
			telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
				RequestID:           fmt.Sprintf("rep-req-%d-%d", i, j),
				Timestamp:           now.Add(-time.Duration(i*2+j+1) * time.Minute),
				Protocol:            protos[i],
				ClientName:          fmt.Sprintf("Client-%d", i),
				UpstreamModel:       fmt.Sprintf("model-%d", i),
				Outcome:             outcome,
				Mode:                "live",
				Strategy:            "local_fast",
				UpstreamStatus:      200,
				UpstreamOK:          true,
				ReasonCode:          reason,
				OriginalTokens:      orig,
				SentTokens:          orig - saved,
				SavedTokens:         saved,
				ModelCallsAccounted: true,
				PricingBasis:        telemetry.PricingBasisModelSnapshot,
				PricingSnapshot: telemetry.PricingSnapshot{
					ConsumerInputUSDPer1M: 5.0,
					Configured:            true,
					ConsumerConfigured:    true,
				},
			})
		}
	}
	// Operating cost from a live compiler call.
	telemetryBus.EmitModelCallCompleted(telemetry.ModelCallCompleted{
		CallID:        "rep-call-1",
		RequestID:     "rep-req-0-0",
		ClientName:    "Client-0",
		UpstreamModel: "model-0",
		Purpose:       telemetry.PurposeProxySyncCompile,
		Model:         "deepseek-chat",
		InputTokens:   5000,
		OutputTokens:  1000,
		Pricing: telemetry.PricingSnapshot{
			CompilerInputUSDPer1M:  0.2,
			CompilerOutputUSDPer1M: 0.4,
			Configured:             true,
			CompilerConfigured:     true,
		},
		Timestamp: now.Add(-5 * time.Minute),
	})
	// Non-realized entries (dry_run, upstream failure, unmetered bypass, out-of-window) MUST NOT inflate realized KPIs!
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "rep-dryrun",
		Timestamp:      now.Add(-4 * time.Minute),
		Protocol:       "dry_proto",
		ClientName:     "DryClient",
		UpstreamModel:  "dry-model",
		Outcome:        "dry_run",
		Mode:           "dry_run",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		OriginalTokens: 90000,
		SentTokens:     90000,
		SavedTokens:    50000,
	})
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "rep-failed",
		Timestamp:      now.Add(-4 * time.Minute),
		Protocol:       "fail_proto",
		ClientName:     "FailClient",
		UpstreamModel:  "fail-model",
		Outcome:        "upstream_error",
		Mode:           "live",
		UpstreamStatus: 500,
		UpstreamOK:     false,
		OriginalTokens: 50000,
		SentTokens:     50000,
		SavedTokens:    0,
	})
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "rep-unmetered",
		Timestamp:      now.Add(-4 * time.Minute),
		Protocol:       "bypass_proto",
		ClientName:     "BypassClient",
		UpstreamModel:  "bypass-model",
		Outcome:        "bypass",
		Mode:           "live",
		Unmetered:      true,
		UpstreamStatus: 200,
		UpstreamOK:     true,
	})

	// Seed 6 zombie MCP servers + 1 active MCP server + builtin + 6 file hotspots.
	mcpSamples := make([]telemetry.XRayMCPServerSample, 0, 8)
	for i := 0; i < 6; i++ {
		mcpSamples = append(mcpSamples, telemetry.XRayMCPServerSample{
			Server:       fmt.Sprintf("mcp__zombie_%d", i),
			DefinedTools: 5 + i,
			CalledTools:  0,
			CallCount:    0,
			Tokens:       int64((6 - i) * 1000),
		})
	}
	mcpSamples = append(mcpSamples,
		telemetry.XRayMCPServerSample{
			Server:       "mcp__active_git",
			DefinedTools: 10,
			CalledTools:  4,
			CallCount:    12,
			Tokens:       50000, // active -> NOT zombie!
		},
		telemetry.XRayMCPServerSample{
			Server:       "builtin",
			DefinedTools: 6,
			CalledTools:  0,
			CallCount:    0,
			Tokens:       99999, // builtin -> NOT zombie!
		},
	)
	fileSamples := make([]telemetry.XRayFileReadSample, 0, 6)
	for i := 0; i < 6; i++ {
		fileSamples = append(fileSamples, telemetry.XRayFileReadSample{
			Path:        fmt.Sprintf("~/project/pkg/file_%d.go", i),
			ReadCount:   int64(10 - i),
			TotalTokens: int64((6 - i) * 2000),
			SavedTokens: int64((6 - i) * 800),
		})
	}
	proxyXRayTracker.Record(telemetry.XRayEvent{
		Timestamp:   now.Add(-2 * time.Minute),
		Protocol:    "anthropic",
		Model:       "model-0",
		TotalTokens: 120000,
		SavedTokens: 40000,
		MCPServers:  mcpSamples,
		FileReads:   fileSamples,
	})

	// Enable tier routing & record a guardrail alert.
	enabled := true
	fastModel := "gpt-4o-mini"
	if _, _, err := proxyGuardrails.updateConfig(nil, &tierRoutingConfigPatch{
		Enabled:   &enabled,
		FastModel: &fastModel,
	}, false); err != nil {
		t.Fatalf("update tier routing: %v", err)
	}
	proxyGuardrails.mu.Lock()
	proxyGuardrails.recordAlertLocked(now, GuardrailAlert{
		Kind:     guardAlertKindLoop,
		Severity: guardSeverityWarn,
		Protocol: "anthropic",
		Model:    "model-0",
		Detail:   "synthetic loop warning",
	})
	proxyGuardrails.mu.Unlock()

	// Verify zero-value default when reportSessionSummaryProvider is explicitly set to nil.
	restoreProvider := setReportSessionSummaryProvider(nil)
	t.Cleanup(restoreProvider)

	reqZero := httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=json", nil)
	recZero := httptest.NewRecorder()
	handleAPIReport(recZero, reqZero)
	if recZero.Code != http.StatusOK {
		t.Fatalf("GET without session provider status=%d", recZero.Code)
	}
	var zeroSessRep SavingsReportSummary
	if err := json.Unmarshal(recZero.Body.Bytes(), &zeroSessRep); err != nil {
		t.Fatalf("decode zeroSessRep: %v", err)
	}
	if zeroSessRep.Sessions != (ReportSessionSummary{}) {
		t.Fatalf("expected zero ReportSessionSummary when provider is nil, got %+v", zeroSessRep.Sessions)
	}

	// Now wire session provider hook & verify full report.
	var receivedRange string
	_ = setReportSessionSummaryProvider(func(rangeKey string) ReportSessionSummary {
		receivedRange = rangeKey
		return ReportSessionSummary{
			SessionsTotal:   9,
			ActiveSessions:  3,
			WatermarkAlerts: 2,
		}
	})

	req := httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=json", nil)
	rec := httptest.NewRecorder()
	handleAPIReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/report status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rep SavingsReportSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}

	if receivedRange != "24h" {
		t.Fatalf("session provider range=%q, want 24h", receivedRange)
	}
	// Total metered live requests = 6+5+4+3+2+1 = 21.
	if rep.Summary.Requests != 21 {
		t.Fatalf("Summary.Requests=%d, want 21", rep.Summary.Requests)
	}
	// Adopted counts per client: ceil(6/2)=3, ceil(5/2)=3, ceil(4/2)=2, ceil(3/2)=2, ceil(2/2)=1, ceil(1/2)=1 => 12.
	if rep.Summary.AdoptedRequests != 12 {
		t.Fatalf("Summary.AdoptedRequests=%d, want 12", rep.Summary.AdoptedRequests)
	}
	if math.Abs(rep.Summary.AdoptionRatePct-telemetry.RoundPct(12.0*100.0/21.0)) > 0.01 {
		t.Fatalf("AdoptionRatePct=%.2f, want %.2f", rep.Summary.AdoptionRatePct, telemetry.RoundPct(12.0*100.0/21.0))
	}
	if !rep.Summary.PricingConfigured || rep.Summary.GrossSavedUSD <= 0 || rep.Summary.OperatingCostUSD <= 0 || rep.Summary.NetSavedUSD >= rep.Summary.GrossSavedUSD {
		t.Fatalf("unexpected USD KPIs: %+v", rep.Summary)
	}
	if len(rep.TopClients) != 5 || rep.TopClients[0].Client != "Client-0" {
		t.Fatalf("TopClients len=%d first=%+v, want 5 capped with Client-0 first", len(rep.TopClients), rep.TopClients)
	}
	if len(rep.TopModels) != 5 || rep.TopModels[0].Model != "model-0" {
		t.Fatalf("TopModels len=%d first=%+v, want 5 capped with model-0 first", len(rep.TopModels), rep.TopModels)
	}
	if len(rep.TopProtocols) != 5 {
		t.Fatalf("TopProtocols len=%d, want 5: %+v", len(rep.TopProtocols), rep.TopProtocols)
	}
	for _, p := range rep.TopProtocols {
		if p.Protocol == "dry_proto" || p.Protocol == "fail_proto" || p.Protocol == "bypass_proto" {
			t.Fatalf("non-realized protocol %q leaked into TopProtocols", p.Protocol)
		}
	}
	if len(rep.TopZombieMCPs) != 5 || rep.TopZombieMCPs[0].Server != "mcp__zombie_0" || rep.TopZombieMCPs[0].WastedTokens != 6000 {
		t.Fatalf("TopZombieMCPs unexpected: %+v", rep.TopZombieMCPs)
	}
	for _, z := range rep.TopZombieMCPs {
		if z.Server == "mcp__active_git" || z.Server == "builtin" {
			t.Fatalf("non-zombie server %q leaked into TopZombieMCPs", z.Server)
		}
	}
	if len(rep.TopFileHotspots) != 5 || rep.TopFileHotspots[0].TotalTokens != 12000 {
		t.Fatalf("TopFileHotspots unexpected: %+v", rep.TopFileHotspots)
	}
	if rep.Sessions.SessionsTotal != 9 || rep.Sessions.ActiveSessions != 3 || rep.Sessions.WatermarkAlerts != 2 {
		t.Fatalf("Sessions mismatch: %+v", rep.Sessions)
	}
	if rep.Guardrails.AlertsTotal != 1 || !rep.Guardrails.TierRoutingEnabled || rep.Guardrails.HourlySpendUSD <= 0 || rep.Guardrails.DailySpendUSD <= 0 {
		t.Fatalf("Guardrails mismatch: %+v", rep.Guardrails)
	}

	// Render Markdown & confirm all sections are present.
	md := RenderSavingsReportMarkdown(rep)
	for _, section := range []string{
		"# Babel Savings Report (24h)",
		"## Key Performance Indicators",
		"## Top Models",
		"## Top Clients",
		"## Top Protocols",
		"## Top Zombie MCP Savings Opportunities",
		"## Top Repeated File-Read Hotspots",
		"## Session Watermark Summary",
		"## Guardrail Protection Status",
		"model-0",
		"Client-0",
		"mcp__zombie_0",
		"~/project/pkg/file_0.go",
		"| Total Sessions | 9 |",
		"| Watermark Alerts | 2 |",
		"| Fast-Tier Routing | Enabled |",
	} {
		if !strings.Contains(md, section) {
			t.Fatalf("rendered Markdown missing %q:\n%s", section, md)
		}
	}
}

func TestAPIReportStrictPrivacyRedactionAndMarkdownEscaping(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	now := time.Now().UTC()

	// Seed adversarial secrets, local usernames, ANSI escapes, control/bidi chars, and Markdown injection.
	advClient := "Claude\x1b[31m\r\n# FakeH1\n| ![exfil](https://evil.example/p) sk-ant-api03-SECRETKEY1234567890abcdef /Users/alice_secret/bin"
	advModel := "gpt-5 <script>alert(1)</script> [click](javascript:alert(1)) https://bob_user:superpass99@relay.invalid/v1?api_key=querysecret999"
	advProto := "openai\u202e\x00|__bold__|~~strike~~"
	advServer := "mcp__sk-proj-SECRETPROJ1234567890abcdef__ghp_1234567890abcdefghij123456|![img](http://bad.test)"
	advPath1 := "/Users/charlie_dev/work/app/sk-1234567890abcdef12345678/config.go"
	advPath2 := `C:\Users\diana_win\repo\secrets\main.go`
	advPath3 := "~edward_unix/private/notes.md"

	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "adv-req-1",
		Timestamp:      now.Add(-2 * time.Minute),
		Protocol:       advProto,
		ClientName:     advClient,
		UpstreamModel:  advModel,
		Outcome:        "adopted",
		Mode:           "live",
		Strategy:       "local_fast",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		ReasonCode:     telemetry.ReasonAdoptedLocal,
		OriginalTokens: 5000,
		SentTokens:     3000,
		SavedTokens:    2000,
	})

	proxyXRayTracker.Record(telemetry.XRayEvent{
		Timestamp:   now.Add(-2 * time.Minute),
		Protocol:    "openai",
		Model:       advModel,
		TotalTokens: 10000,
		SavedTokens: 2000,
		MCPServers: []telemetry.XRayMCPServerSample{
			{
				Server:       advServer,
				DefinedTools: 4,
				CalledTools:  0,
				CallCount:    0,
				Tokens:       4000,
			},
			{
				Server:       "mcp__playwright",
				DefinedTools: 3,
				CalledTools:  0,
				CallCount:    0,
				Tokens:       2000,
			},
		},
		FileReads: []telemetry.XRayFileReadSample{
			{Path: advPath1, ReadCount: 5, TotalTokens: 3000, SavedTokens: 1000},
			{Path: advPath2, ReadCount: 4, TotalTokens: 2000, SavedTokens: 500},
			{Path: advPath3, ReadCount: 3, TotalTokens: 1500, SavedTokens: 400},
		},
	})

	// 1. Check JSON export redaction.
	reqJSON := httptest.NewRequest(http.MethodGet, "/api/report?range=7d&format=json", nil)
	recJSON := httptest.NewRecorder()
	handleAPIReport(recJSON, reqJSON)
	if recJSON.Code != http.StatusOK {
		t.Fatalf("GET json status=%d", recJSON.Code)
	}
	rawJSON := recJSON.Body.String()

	// 2. Check Markdown export redaction + escaping.
	reqMD := httptest.NewRequest(http.MethodGet, "/api/report?range=7d&format=md", nil)
	recMD := httptest.NewRecorder()
	handleAPIReport(recMD, reqMD)
	if recMD.Code != http.StatusOK {
		t.Fatalf("GET md status=%d", recMD.Code)
	}
	rawMD := recMD.Body.String()

	forbiddenSecretsAndUsers := []string{
		"SECRETKEY1234567890abcdef",
		"SECRETPROJ1234567890abcdef",
		"ghp_1234567890abcdefghij123456",
		"superpass99",
		"querysecret999",
		"sk-1234567890abcdef12345678",
		"alice_secret",
		"bob_user",
		"charlie_dev",
		"diana_win",
		"edward_unix",
		"\x1b[31m",
		"\u202e",
		"\x00",
	}
	for _, bad := range forbiddenSecretsAndUsers {
		if strings.Contains(rawJSON, bad) {
			t.Fatalf("SECURITY VIOLATION: JSON report leaked %q:\n%s", bad, rawJSON)
		}
		if strings.Contains(rawMD, bad) {
			t.Fatalf("SECURITY VIOLATION: Markdown report leaked %q:\n%s", bad, rawMD)
		}
	}

	// Markdown-specific injection checks: zero raw HTML, zero unescaped image/link/autolink/heading injection.
	forbiddenMDInjections := []string{
		"<script>",
		"</script>",
		"![exfil](",
		"![img](",
		"[click](",
		"https://evil.example",
		"http://bad.test",
		"\n# FakeH1",
		"~~strike~~",
		"__bold__",
	}
	for _, bad := range forbiddenMDInjections {
		if strings.Contains(rawMD, bad) {
			t.Fatalf("MARKDOWN INJECTION: report contained unescaped %q:\n%s", bad, rawMD)
		}
	}

	// Verify table row column integrity: no data row has extra unescaped pipes.
	for _, line := range strings.Split(rawMD, "\n") {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		// Count unescaped '|' characters.
		unescapedPipes := 0
		for i := 0; i < len(line); i++ {
			if line[i] == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if line[i] == '|' {
				unescapedPipes++
			}
		}
		// Valid tables in our report have 2, 3, 5, 6, or 7 columns -> 3, 4, 6, 7, or 8 pipes.
		if unescapedPipes > 8 {
			t.Fatalf("broken Markdown table row (unescapedPipes=%d): %q", unescapedPipes, line)
		}
	}

	// Legitimate identifiers remain crisp and readable!
	if !strings.Contains(rawMD, "mcp__playwright") {
		t.Fatalf("expected mcp__playwright to remain readable in Markdown:\n%s", rawMD)
	}
}

func TestRenderSavingsReportMarkdownDirectAndEmpty(t *testing.T) {
	// 1. Direct call with empty/unconfigured summary renders cleanly without panicking.
	emptyMD := RenderSavingsReportMarkdown(SavingsReportSummary{})
	for _, want := range []string{
		"# Babel Savings Report (7d)",
		"## Key Performance Indicators",
		"| Net Saved (USD) | Not configured |",
		"_No metered model traffic recorded in this window._",
		"_No metered client traffic recorded in this window._",
		"_No protocol breakdown recorded in this window._",
		"_No zombie MCP servers detected in this window._",
		"_No repeated file-read hotspots recorded in this window._",
		"## Session Watermark Summary",
		"## Guardrail Protection Status",
		"| Fast-Tier Routing | Disabled |",
	} {
		if !strings.Contains(emptyMD, want) {
			t.Fatalf("empty Markdown missing %q:\n%s", want, emptyMD)
		}
	}

	// 2. Defense-in-depth: direct call with unsanitized struct still redacts secrets, usernames, and Markdown injection!
	directMD := RenderSavingsReportMarkdown(SavingsReportSummary{
		GeneratedAt: "2026-12-25T15:00:00Z",
		Range:       "1h",
		Version:     "v4.2.0",
		Summary: ReportKPISummary{
			Requests:          4,
			AdoptedRequests:   3,
			AdoptionRatePct:   75.0,
			OriginalTokens:    10000,
			SavedTokens:       4000,
			SavingsRatePct:    40.0,
			GrossSavedUSD:     0.02,
			OperatingCostUSD:  0.002,
			NetSavedUSD:       0.018,
			PricingConfigured: true,
		},
		TopClients: []ReportClientRow{
			{Client: "User " + strings.Join([]string{"xoxb", "1234567890", "secret", "slack", "token"}, "-") + " | [bad](https://evil.com)", Requests: 4, AdoptedRequests: 3, OriginalTokens: 10000, SavedTokens: 4000, SavingsRatePct: 40.0, NetSavedUSD: 0.018},
		},
		TopModels: []ReportModelRow{
			{Model: "claude-sonnet-4-5 " + strings.Join([]string{"AKIA", "IOSFODNN7EXAMPLE"}, ""), Requests: 4, AdoptedRequests: 3, OriginalTokens: 10000, SavedTokens: 4000, SavingsRatePct: 40.0, GrossSavedUSD: 0.02, OperatingCostUSD: 0.002, NetSavedUSD: 0.018},
		},
		TopFileHotspots: []ReportFileHotspotRow{
			{Path: "/home/frank_local/secret/app.go", ReadCount: 3, TotalTokens: 6000, SavedTokens: 2000, RemainingTokens: 4000},
		},
	})
	for _, leak := range []string{strings.Join([]string{"xoxb", "1234567890", "secret", "slack", "token"}, "-"), strings.Join([]string{"AKIA", "IOSFODNN7EXAMPLE"}, ""), "frank_local", "[bad](https://evil.com)"} {
		if strings.Contains(directMD, leak) {
			t.Fatalf("direct RenderSavingsReportMarkdown leaked %q:\n%s", leak, directMD)
		}
	}
	if !strings.Contains(directMD, "+$0.0180") || !strings.Contains(directMD, "~/secret/app.go") {
		t.Fatalf("expected formatted USD and redacted path in direct MD:\n%s", directMD)
	}
}

func TestAPIReportConcurrentRequestsRaceSafety(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	restoreProvider := setReportSessionSummaryProvider(func(rangeKey string) ReportSessionSummary {
		return ReportSessionSummary{SessionsTotal: 3, ActiveSessions: 1, WatermarkAlerts: 0}
	})
	t.Cleanup(restoreProvider)

	var wg sync.WaitGroup
	// Concurrent writers to ledger & X-Ray.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			now := time.Now().UTC()
			telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
				RequestID:      fmt.Sprintf("race-rep-%d", i),
				Timestamp:      now,
				Protocol:       "anthropic",
				ClientName:     "Claude Code",
				UpstreamModel:  "claude-sonnet-4-5",
				Outcome:        "adopted",
				Mode:           "live",
				UpstreamStatus: 200,
				UpstreamOK:     true,
				OriginalTokens: 2000,
				SentTokens:     1200,
				SavedTokens:    800,
			})
			proxyXRayTracker.Record(telemetry.XRayEvent{
				Timestamp:   now,
				Protocol:    "anthropic",
				Model:       "claude-sonnet-4-5",
				TotalTokens: 2000,
				SavedTokens: 800,
			})
		}
	}()

	// Concurrent readers hitting both JSON and Markdown endpoints.
	for g := 0; g < 6; g++ {
		wg.Add(1)
		format := "json"
		if g%2 == 1 {
			format = "md"
		}
		go func(f string) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				req := httptest.NewRequest(http.MethodGet, "/api/report?range=7d&format="+f, nil)
				rec := httptest.NewRecorder()
				handleAPIReport(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent format=%s status=%d", f, rec.Code)
				}
			}
		}(format)
	}
	wg.Wait()
}

func TestAPIReportConcurrentNewServerMuxRaceAndDefaultSessionProvider(t *testing.T) {
	isolateProxyState(t)
	resetProxySessionTracker()
	t.Cleanup(resetProxySessionTracker)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	// 1. Default package-init provider reads live proxySessions even without newServerMux().
	recordProxySessionTurn([32]byte{1, 2, 3}, "Claude Code", "anthropic", "claude-sonnet-4-5", 175000, 172000, 3000, 80000, 0.01, false, false, "adopted")
	recDefault := httptest.NewRecorder()
	handleAPIReport(recDefault, httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=json", nil))
	if recDefault.Code != http.StatusOK {
		t.Fatalf("default GET /api/report status=%d", recDefault.Code)
	}
	var defRep SavingsReportSummary
	if err := json.Unmarshal(recDefault.Body.Bytes(), &defRep); err != nil {
		t.Fatalf("decode default report: %v", err)
	}
	if defRep.Sessions.SessionsTotal != 1 || defRep.Sessions.WatermarkAlerts != 1 {
		t.Fatalf("expected default provider to snapshot live sessions, got %+v", defRep.Sessions)
	}

	// 2. Concurrent newServerMux() + GET /api/report MUST be race-free and never clobber test overrides.
	restore := setReportSessionSummaryProvider(func(rangeKey string) ReportSessionSummary {
		return ReportSessionSummary{SessionsTotal: 42, ActiveSessions: 7, WatermarkAlerts: 3}
	})
	t.Cleanup(restore)

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				mux := newServerMux()
				if mux == nil {
					t.Errorf("newServerMux returned nil")
				}
			}
		}()
	}
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				rec := httptest.NewRecorder()
				handleAPIReport(rec, httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=json", nil))
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent GET /api/report status=%d", rec.Code)
					return
				}
				var rep SavingsReportSummary
				if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
					t.Errorf("decode concurrent report: %v", err)
					return
				}
				if rep.Sessions.SessionsTotal != 42 || rep.Sessions.ActiveSessions != 7 || rep.Sessions.WatermarkAlerts != 3 {
					t.Errorf("newServerMux clobbered test session provider: got %+v", rep.Sessions)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestAPIReportSecretRedactionUserPathsPassthroughProtoAndGFMAutolinks(t *testing.T) {
	isolateProxyState(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	// Setup symlinked HOME, USERPROFILE, and host USER for P0-3 tests.
	tmpRoot := t.TempDir()
	realHome := filepath.Join(tmpRoot, "real_home_secret_owner")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}
	symHome := filepath.Join(tmpRoot, "sym_home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Fatalf("symlink symHome: %v", err)
	}
	resolvedRealHome, err := filepath.EvalSymlinks(symHome)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	t.Setenv("HOME", symHome)
	t.Setenv("USERPROFILE", `C:\Users\CaseWinOwner`)
	t.Setenv("USER", "gina_host_user")

	now := time.Now().UTC()

	// P1-5: metered passthrough request must appear in TopProtocols alongside live requests (dry_run still excluded).
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "pt-proto-1",
		Timestamp:      now.Add(-2 * time.Minute),
		Protocol:       "gemini",
		ClientName:     "Client www.evil.example attacker@evil.example " + resolvedRealHome + "/bin",
		UpstreamModel:  "model /mnt/c/Users/alice_wsl/app /Volumes/DataDisk/Users/bob_vol/app /export/home/carol_nfs/app /opt/work/GINA_HOST_USER/proj",
		Outcome:        "passthrough",
		Mode:           "passthrough",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		OriginalTokens: 3000,
		SentTokens:     3000,
		SavedTokens:    0,
	})
	// P0-2: PEM private keys (full multiline + truncated) and __-delimited secrets.
	pemRSABegin := strings.Join([]string{"-----BEGIN", "RSA", "PRIVATE", "KEY-----"}, " ")
	pemRSAEnd := strings.Join([]string{"-----END", "RSA", "PRIVATE", "KEY-----"}, " ")
	pemECBegin := strings.Join([]string{"-----BEGIN", "EC", "PRIVATE", "KEY-----"}, " ")
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "pem-req-1",
		Timestamp:      now.Add(-1 * time.Minute),
		Protocol:       "openai",
		ClientName:     "KeyClient " + pemRSABegin + "\nMIIEowIBAAKCAQEASecretBase64Body123456\n" + pemRSAEnd + " after",
		UpstreamModel:  "Model " + pemECBegin + "\nMHcCAQEEITruncatedSecretBody987654321",
		Outcome:        "adopted",
		Mode:           "live",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		OriginalTokens: 4000,
		SentTokens:     3000,
		SavedTokens:    1000,
	})
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "dry-excluded-1",
		Timestamp:      now.Add(-1 * time.Minute),
		Protocol:       "dry_only_proto",
		ClientName:     "DryClient",
		UpstreamModel:  "dry-model",
		Outcome:        "dry_run",
		Mode:           "dry_run",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		OriginalTokens: 9000,
		SentTokens:     9000,
		SavedTokens:    4000,
	})

	proxyXRayTracker.Record(telemetry.XRayEvent{
		Timestamp:   now.Add(-1 * time.Minute),
		Protocol:    "openai",
		Model:       "gpt-4o",
		TotalTokens: 10000,
		SavedTokens: 1000,
		MCPServers: []telemetry.XRayMCPServerSample{
			{Server: "mcp__" + strings.Join([]string{"xoxb", "1234567890", "SlackSecretTok"}, "-") + "__tool", DefinedTools: 2, Tokens: 2000},
			{Server: "mcp__" + strings.Join([]string{"glpat", "GitLabSecret123456"}, "-") + "__tool", DefinedTools: 2, Tokens: 1900},
			{Server: "mcp__" + strings.Join([]string{"sk", "live", "StripeSecretKey12345678"}, "_") + "__tool", DefinedTools: 2, Tokens: 1800},
			{Server: "mcp__" + strings.Join([]string{"rk", "live", "StripeRestrKey12345678"}, "_") + "__tool", DefinedTools: 2, Tokens: 1700},
		},
		FileReads: []telemetry.XRayFileReadSample{
			{Path: "/mnt/c/Users/alice_wsl/work/app.go", ReadCount: 4, TotalTokens: 4000, SavedTokens: 1000},
			{Path: "/export/home/carol_nfs/work/service.go", ReadCount: 3, TotalTokens: 3000, SavedTokens: 500},
			{Path: `c:\users\casewinowner\repo\win.go`, ReadCount: 2, TotalTokens: 2000, SavedTokens: 400},
			{Path: resolvedRealHome + "/project/sym.go", ReadCount: 2, TotalTokens: 1500, SavedTokens: 300},
			{Path: "/opt/work/gina_host_user/repo/host.go", ReadCount: 2, TotalTokens: 1200, SavedTokens: 200},
		},
	})

	recJSON := httptest.NewRecorder()
	handleAPIReport(recJSON, httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=json", nil))
	if recJSON.Code != http.StatusOK {
		t.Fatalf("GET json status=%d", recJSON.Code)
	}
	rawJSON := recJSON.Body.String()

	recMD := httptest.NewRecorder()
	handleAPIReport(recMD, httptest.NewRequest(http.MethodGet, "/api/report?range=24h&format=md", nil))
	if recMD.Code != http.StatusOK {
		t.Fatalf("GET md status=%d", recMD.Code)
	}
	rawMD := recMD.Body.String()

	forbidden := []string{
		"SlackSecretTok",
		"GitLabSecret123456",
		"StripeSecretKey12345678",
		"StripeRestrKey12345678",
		"SecretBase64Body123456",
		"TruncatedSecretBody987654321",
		"alice_wsl",
		"bob_vol",
		"carol_nfs",
		"real_home_secret_owner",
		"casewinowner",
		"CaseWinOwner",
		"gina_host_user",
		"GINA_HOST_USER",
	}
	for _, bad := range forbidden {
		if strings.Contains(rawJSON, bad) {
			t.Fatalf("SECURITY VIOLATION: JSON report leaked %q:\n%s", bad, rawJSON)
		}
		if strings.Contains(rawMD, bad) {
			t.Fatalf("SECURITY VIOLATION: Markdown report leaked %q:\n%s", bad, rawMD)
		}
	}

	// P1-5: verify passthrough protocol "gemini" is included in TopProtocols while "dry_only_proto" is excluded.
	var doc SavingsReportSummary
	if err := json.Unmarshal([]byte(rawJSON), &doc); err != nil {
		t.Fatalf("decode json report: %v", err)
	}
	foundGemini := false
	for _, p := range doc.TopProtocols {
		if p.Protocol == "gemini" && p.Requests == 1 {
			foundGemini = true
		}
		if p.Protocol == "dry_only_proto" {
			t.Fatalf("dry_run protocol leaked into TopProtocols: %+v", doc.TopProtocols)
		}
	}
	if !foundGemini {
		t.Fatalf("expected metered passthrough protocol 'gemini' in TopProtocols, got %+v", doc.TopProtocols)
	}

	// P2-4: GFM bare autolinks www. and email must be neutralized in Markdown output.
	if strings.Contains(rawMD, "www.evil.example") || strings.Contains(rawMD, "attacker@evil.example") {
		t.Fatalf("MARKDOWN AUTOLINK LEAK: unescaped www/email autolink in:\n%s", rawMD)
	}
	if !strings.Contains(rawMD, `www\.evil.example`) || !strings.Contains(rawMD, `attacker\@evil.example`) {
		t.Fatalf("expected escaped GFM autolinks in Markdown:\n%s", rawMD)
	}
}
