package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestCLIReportLiveHTTPWithHMACProofAndAuthGate(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	const authToken = "report-cli-hmac-token-999"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	t.Setenv("NO_COLOR", "1")

	prevProvider := reportSessionSummaryProvider
	reportSessionSummaryProvider = func(rangeKey string) ReportSessionSummary {
		return ReportSessionSummary{SessionsTotal: 5, ActiveSessions: 2, WatermarkAlerts: 1}
	}
	t.Cleanup(func() { reportSessionSummaryProvider = prevProvider })

	// Seed live telemetry.
	now := time.Now().UTC()
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "cli-rep-live-1",
		Timestamp:      now.Add(-5 * time.Minute),
		Protocol:       "anthropic",
		ClientName:     "Claude Code",
		UpstreamModel:  "claude-sonnet-4-5",
		Outcome:        "adopted",
		Mode:           "live",
		Strategy:       "local_fast",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		ReasonCode:     telemetry.ReasonAdoptedLocal,
		OriginalTokens: 10000,
		SentTokens:     6000,
		SavedTokens:    4000,
		PricingBasis:   telemetry.PricingBasisModelSnapshot,
		PricingSnapshot: telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: 3.0,
			Configured:            true,
			ConsumerConfigured:    true,
		},
	})
	proxyXRayTracker.Record(telemetry.XRayEvent{
		Timestamp:   now.Add(-3 * time.Minute),
		Protocol:    "anthropic",
		Model:       "claude-sonnet-4-5",
		TotalTokens: 10000,
		SavedTokens: 4000,
		MCPServers: []telemetry.XRayMCPServerSample{
			{Server: "mcp__playwright", DefinedTools: 8, CalledTools: 0, CallCount: 0, Tokens: 6400},
		},
		FileReads: []telemetry.XRayFileReadSample{
			{Path: "~/repo/babel-go/proxy.go", ReadCount: 4, TotalTokens: 3200, SavedTokens: 1200},
		},
	})

	// Start verified loopback mock server exposing /healthz (with HMAC proof) + handleAPIReport.
	var srvAddr string
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"4.2.0-test","proxy_speed":{"dry_run":false}}`))
	})
	mux.HandleFunc("/api/report", handleAPIReport)
	srv := httptest.NewServer(mux)
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerTestInstanceProof(t, srvAddr)
	defer func() {
		cleanupProof()
		srv.Close()
	}()

	// 1. Default format (md) and range (7d) to stdout (stderr stays empty).
	var stdout, stderr bytes.Buffer
	code := runCLIReport([]string{"--serve", srvAddr}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live md exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected clean stderr when writing to stdout, got %q", stderr.String())
	}
	mdOut := stdout.String()
	if strings.HasPrefix(mdOut, utf8BOM) {
		t.Fatalf("CLI markdown output must not contain UTF-8 BOM")
	}
	for _, want := range []string{
		"# Babel Savings Report (7d)",
		"claude-sonnet-4-5",
		"Claude Code",
		"anthropic",
		"mcp__playwright",
		"~/repo/babel-go/proxy.go",
		"| Total Sessions | 5 |",
		"| Watermark Alerts | 1 |",
	} {
		if !strings.Contains(mdOut, want) {
			t.Fatalf("live CLI md missing %q:\n%s", want, mdOut)
		}
	}

	// 2. --format json to stdout.
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", srvAddr, "--range", "24h", "--format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live json exit=%d stderr=%q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected clean stderr for json stdout, got %q", stderr.String())
	}
	var doc SavingsReportSummary
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode CLI json: %v\n%s", err, stdout.String())
	}
	if doc.Range != "24h" || doc.Summary.SavedTokens != 4000 || doc.Sessions.SessionsTotal != 5 || len(doc.TopZombieMCPs) != 1 {
		t.Fatalf("unexpected live CLI JSON report: %+v", doc)
	}

	// 3. -o <path>: writes atomically with 0600, no BOM, stdout empty, concise confirmation on stderr.
	t.Setenv("BABEL_LANG", "en")
	outFile := filepath.Join(t.TempDir(), "weekly.md")
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", srvAddr, "--range", "1h", "--format", "md", "-o", outFile}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("live -o exit=%d stderr=%q", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout when -o is used, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), outFile) || !strings.Contains(stderr.String(), "live_proxy") {
		t.Fatalf("expected concise stderr confirmation with path & source, got %q", stderr.String())
	}
	if containsHanRune(stderr.String()) {
		t.Fatalf("EN mode leaked Chinese to stderr: %q", stderr.String())
	}
	rawFile, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read written report: %v", err)
	}
	if bytes.HasPrefix(rawFile, []byte(utf8BOM)) {
		t.Fatalf("written report must not have UTF-8 BOM")
	}
	if !strings.Contains(string(rawFile), "# Babel Savings Report (1h)") {
		t.Fatalf("written file content unexpected:\n%s", string(rawFile))
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(outFile)
		if err != nil {
			t.Fatalf("stat outFile: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Fatalf("report file perm=%o, want 0600", perm)
		}
	}

	// 4. Verified live proxy returning 401 MUST exit 1 with BABEL_AUTH_TOKEN hint (no silent offline fallback).
	// Use a dedicated auth-gate server pinned to authToken because handleAPIReport reads BABEL_AUTH_TOKEN from process env.
	var gateAddr string
	gateMux := http.NewServeMux()
	gateMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(gateAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok","version":"4.2.0-test","proxy_speed":{"dry_run":false}}`))
	})
	gateMux.HandleFunc("/api/report", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != authToken {
			writeUnauthorizedAPI(w)
			return
		}
		handleAPIReport(w, r)
	})
	gateSrv := httptest.NewServer(gateMux)
	gateAddr = gateSrv.Listener.Addr().String()
	cleanupGate := registerTestInstanceProof(t, gateAddr)
	t.Setenv("BABEL_AUTH_TOKEN", "wrong-token")
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", gateAddr, "--format", "md"}, &stdout, &stderr)
	cleanupGate()
	gateSrv.Close()
	if code != 1 || !strings.Contains(stderr.String(), "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected exit 1 with BABEL_AUTH_TOKEN hint on 401, got code=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}

	// 5. Spoofed listener without HMAC proof MUST NEVER receive BABEL_AUTH_TOKEN and falls back to offline mode.
	var sawAuthHeader atomic.Bool
	spoofMux := http.NewServeMux()
	spoofMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		_, _ = w.Write([]byte(`{"status":"ok","version":"spoof","proxy_speed":{}}`))
	})
	spoofMux.HandleFunc("/api/report", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != "" || r.Header.Get("Authorization") != "" {
			sawAuthHeader.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	})
	spoofSrv := httptest.NewServer(spoofMux)
	defer spoofSrv.Close()
	spoofAddr := spoofSrv.Listener.Addr().String()

	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", spoofAddr, "--format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected offline fallback against spoofed listener, got code=%d stderr=%q", code, stderr.String())
	}
	if sawAuthHeader.Load() {
		t.Fatalf("SECURITY VIOLATION: babel report sent BABEL_AUTH_TOKEN to unverified spoofed listener")
	}
	var spoofDoc SavingsReportSummary
	if err := json.Unmarshal(stdout.Bytes(), &spoofDoc); err != nil {
		t.Fatalf("expected valid offline JSON fallback against spoofed listener, err=%v out=%s", err, stdout.String())
	}
	// Offline fallback has zero in-memory sessions (did not talk to the live mock server).
	if spoofDoc.Sessions.SessionsTotal != 0 {
		t.Fatalf("expected offline sessions=0 against spoofed listener, got %+v", spoofDoc.Sessions)
	}
}

func TestCLIReportOfflineFallbackReadsLedgerXRayAndGuardrails(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetProxyXRayTracker()
	t.Cleanup(resetProxyXRayTracker)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)
	t.Setenv("BABEL_AUTH_TOKEN", "")

	now := time.Now().UTC()

	// Persist local cost ledger file.
	lStore := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	if err := lStore.AppendRequest(telemetry.RequestCompleted{
		RequestID:      "off-rep-1",
		Timestamp:      now.Add(-15 * time.Minute),
		Protocol:       "responses",
		ClientName:     "Codex",
		UpstreamModel:  "gpt-5-codex",
		Outcome:        "adopted",
		Mode:           "live",
		Strategy:       "local_fast",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		ReasonCode:     telemetry.ReasonAdoptedLocal,
		OriginalTokens: 20000,
		SentTokens:     12000,
		SavedTokens:    8000,
		PricingBasis:   telemetry.PricingBasisModelSnapshot,
		PricingSnapshot: telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: 2.5,
			Configured:            true,
			ConsumerConfigured:    true,
		},
	}); err != nil {
		t.Fatalf("append offline ledger: %v", err)
	}
	if err := lStore.Save(ledgerFilePath()); err != nil {
		t.Fatalf("save offline ledger: %v", err)
	}

	// Persist local X-Ray snapshot file.
	xTracker := telemetry.NewXRayTracker(telemetry.DefaultMaxXRayEvents)
	xTracker.Record(telemetry.XRayEvent{
		Timestamp:   now.Add(-10 * time.Minute),
		Protocol:    "responses",
		Model:       "gpt-5-codex",
		TotalTokens: 20000,
		SavedTokens: 8000,
		MCPServers: []telemetry.XRayMCPServerSample{
			{Server: "mcp__offline_zombie", DefinedTools: 7, CalledTools: 0, CallCount: 0, Tokens: 9100},
		},
		FileReads: []telemetry.XRayFileReadSample{
			{Path: "/Users/offline_alice/work/service/api.go", ReadCount: 6, TotalTokens: 4500, SavedTokens: 1500},
		},
	})
	if err := xTracker.Save(xraySnapshotFilePath()); err != nil {
		t.Fatalf("save offline xray snapshot: %v", err)
	}

	// Persist local guardrails.json with tier routing enabled.
	gCfg := defaultGuardrailConfig()
	tCfg := defaultTierRoutingConfig()
	tCfg.Enabled = true
	tCfg.FastModel = "gpt-4o-mini"
	if err := saveGuardrailsConfigFileAtomic(guardrailsConfigFilePath(), gCfg, tCfg, now); err != nil {
		t.Fatalf("save offline guardrails.json: %v", err)
	}

	// Point --serve at a closed local port to trigger seamless offline fallback.
	closedSrv := httptest.NewServer(http.NewServeMux())
	deadAddr := closedSrv.Listener.Addr().String()
	closedSrv.Close()

	var stdout, stderr bytes.Buffer
	code := runCLIReport([]string{"--serve", deadAddr, "--range", "7d", "--format", "json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline json exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	rawJSON := stdout.String()
	var doc SavingsReportSummary
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode offline json: %v\n%s", err, rawJSON)
	}
	if doc.Summary.Requests != 1 || doc.Summary.SavedTokens != 8000 || !doc.Summary.PricingConfigured {
		t.Fatalf("offline ledger KPIs mismatch: %+v", doc.Summary)
	}
	if len(doc.TopClients) != 1 || doc.TopClients[0].Client != "Codex" {
		t.Fatalf("offline TopClients mismatch: %+v", doc.TopClients)
	}
	if len(doc.TopModels) != 1 || doc.TopModels[0].Model != "gpt-5-codex" {
		t.Fatalf("offline TopModels mismatch: %+v", doc.TopModels)
	}
	if len(doc.TopProtocols) != 1 || doc.TopProtocols[0].Protocol != "responses" {
		t.Fatalf("offline TopProtocols mismatch: %+v", doc.TopProtocols)
	}
	if len(doc.TopZombieMCPs) != 1 || doc.TopZombieMCPs[0].Server != "mcp__offline_zombie" || doc.TopZombieMCPs[0].WastedTokens != 9100 {
		t.Fatalf("offline TopZombieMCPs mismatch: %+v", doc.TopZombieMCPs)
	}
	if len(doc.TopFileHotspots) != 1 || doc.TopFileHotspots[0].Path != "~/work/service/api.go" {
		t.Fatalf("offline TopFileHotspots mismatch: %+v", doc.TopFileHotspots)
	}
	if !doc.Guardrails.TierRoutingEnabled || doc.Guardrails.HourlySpendUSD <= 0 || doc.Guardrails.DailySpendUSD <= 0 {
		t.Fatalf("offline Guardrails mismatch: %+v", doc.Guardrails)
	}
	// Privacy check: ZERO local filesystem paths or usernames leaked into exported JSON!
	for _, secretPath := range []string{ledgerFilePath(), xraySnapshotFilePath(), guardrailsConfigFilePath(), "offline_alice"} {
		if secretPath != "" && strings.Contains(rawJSON, secretPath) {
			t.Fatalf("PRIVACY VIOLATION: offline JSON leaked local path/user %q:\n%s", secretPath, rawJSON)
		}
	}

	// Also verify offline Markdown output.
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "--range", "7d", "--format", "md"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline md exit=%d stderr=%q", code, stderr.String())
	}
	mdOut := stdout.String()
	for _, want := range []string{"gpt-5-codex", "Codex", "responses", "mcp__offline_zombie", "~/work/service/api.go", "| Fast-Tier Routing | Enabled |"} {
		if !strings.Contains(mdOut, want) {
			t.Fatalf("offline md missing %q:\n%s", want, mdOut)
		}
	}
	if strings.Contains(mdOut, "offline_alice") {
		t.Fatalf("PRIVACY VIOLATION: offline md leaked username offline_alice:\n%s", mdOut)
	}
}

func TestCLIReportOutputFileAtomicSymlinkRejectionAndPermissions(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("BABEL_AUTH_TOKEN", "")
	t.Setenv("BABEL_LANG", "en")

	closedSrv := httptest.NewServer(http.NewServeMux())
	deadAddr := closedSrv.Listener.Addr().String()
	closedSrv.Close()

	baseDir := t.TempDir()

	// 1. Direct symlink pointing to existing file MUST be rejected and victim untouched.
	victim := filepath.Join(baseDir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep-intact"), 0600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	directLink := filepath.Join(baseDir, "direct-link.md")
	if err := os.Symlink(victim, directLink); err != nil {
		t.Skipf("symlink unsupported in test environment: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := runCLIReport([]string{"--serve", deadAddr, "-o", directLink}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected failure when -o targets direct symlink, got 0")
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on -o error, got %q", stdout.String())
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "symlink") {
		t.Fatalf("expected symlink rejection error, got %q", stderr.String())
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep-intact" {
		t.Fatalf("victim file was modified through symlink: %q", string(data))
	}

	// 2. Dangling symlink target MUST also be rejected.
	danglingTarget := filepath.Join(baseDir, "does-not-exist.md")
	danglingLink := filepath.Join(baseDir, "dangling-link.md")
	if err := os.Symlink(danglingTarget, danglingLink); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "-o", danglingLink}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected failure on dangling symlink target, got 0")
	}
	if _, statErr := os.Lstat(danglingTarget); !os.IsNotExist(statErr) {
		t.Fatalf("dangling symlink target was created!")
	}

	// 3. Symlinked parent directory MUST be rejected.
	realSub := filepath.Join(baseDir, "real-sub")
	if err := os.MkdirAll(realSub, 0700); err != nil {
		t.Fatalf("mkdir real-sub: %v", err)
	}
	linkSub := filepath.Join(baseDir, "link-sub")
	if err := os.Symlink(realSub, linkSub); err != nil {
		t.Fatalf("create dir symlink: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "-o", filepath.Join(linkSub, "report.md")}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected failure when parent dir is symlink, got 0")
	}
	if _, statErr := os.Lstat(filepath.Join(realSub, "report.md")); !os.IsNotExist(statErr) {
		t.Fatalf("file was created through symlinked parent dir!")
	}

	// 4. Directory target MUST be rejected.
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "-o", realSub}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected failure when -o points to directory, got 0")
	}

	// 5. Overwriting existing regular file (with 0644) atomically enforces 0600, no BOM, clean stdout.
	existingFile := filepath.Join(baseDir, "existing.json")
	if err := os.WriteFile(existingFile, []byte("old"), 0644); err != nil {
		t.Fatalf("write existing: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "--format", "json", "-o", existingFile}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("overwrite regular file exit=%d stderr=%q", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout with -o, got %q", stdout.String())
	}
	written, err := os.ReadFile(existingFile)
	if err != nil {
		t.Fatalf("read overwritten file: %v", err)
	}
	if bytes.HasPrefix(written, []byte(utf8BOM)) {
		t.Fatalf("overwritten JSON file must not have BOM")
	}
	var parsed SavingsReportSummary
	if err := json.Unmarshal(written, &parsed); err != nil {
		t.Fatalf("overwritten file is not valid JSON: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(existingFile)
		if err != nil {
			t.Fatalf("stat existingFile: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Fatalf("expected 0600 mode after atomic overwrite, got %o", perm)
		}
	}

	// 6. Creating nested non-symlink directories succeeds with 0600 mode.
	nestedOut := filepath.Join(baseDir, "nested", "reports", "weekly.md")
	stdout.Reset()
	stderr.Reset()
	code = runCLIReport([]string{"--serve", deadAddr, "-o", nestedOut}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("nested -o exit=%d stderr=%q", code, stderr.String())
	}
	if _, err := os.Stat(nestedOut); err != nil {
		t.Fatalf("nested report file missing: %v", err)
	}
}

func TestCLIReportFlagValidationAndLocale(t *testing.T) {
	isolateProxyState(t)
	t.Setenv("BABEL_LANG", "en")

	// --help exits 0 and emits English usage without Chinese runes.
	var stdout, stderr bytes.Buffer
	code := runCLIReport([]string{"--help"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("--help exit=%d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "Usage: babel report") || containsHanRune(stdout.String()+stderr.String()) {
		t.Fatalf("unexpected EN --help output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// Usage error cases -> exit 2.
	badCases := [][]string{
		{"--range", "30d"},
		{"--format", "csv"},
		{"--serve", "evil.example.com:8080"},
		{"--serve", "0.0.0.0:8080"},
		{"extra-positional-arg"},
		{"-o", "a.md", "--output", "b.md"},
	}
	for _, tc := range badCases {
		stdout.Reset()
		stderr.Reset()
		code = runCLIReport(tc, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("args=%v exit=%d, want 2 (stdout=%q stderr=%q)", tc, code, stdout.String(), stderr.String())
		}
		if containsHanRune(stdout.String() + stderr.String()) {
			t.Fatalf("args=%v leaked Chinese in EN mode: stdout=%q stderr=%q", tc, stdout.String(), stderr.String())
		}
	}
}
