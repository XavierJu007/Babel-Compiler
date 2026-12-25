package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net"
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

func seedSampleLedgerEvents(now time.Time) ([]telemetry.RequestCompleted, []telemetry.ModelCallCompleted) {
	reqs := []telemetry.RequestCompleted{
		{
			RequestID:       "req-claude-1",
			Timestamp:       now.Add(-5 * time.Minute),
			Protocol:        "anthropic",
			ClientName:      "Claude Code",
			Profile:         "main",
			UpstreamModel:   "claude-sonnet-4-5",
			Outcome:         "adopted",
			Mode:            "live",
			Strategy:        "local_fast",
			UpstreamStatus:  200,
			UpstreamOK:      true,
			ReasonCode:      telemetry.ReasonAdoptedLocal,
			OriginalTokens:  2000,
			SentTokens:      1200,
			SavedTokens:     800,
			PricingBasis:    telemetry.PricingBasisModelSnapshot,
			PricingSnapshot: telemetry.PricingSnapshot{ConsumerInputUSDPer1M: 3.0, Configured: true, ConsumerConfigured: true},
		},
		{
			RequestID:       "req-codex-2",
			Timestamp:       now.Add(-3 * time.Minute),
			Protocol:        "responses",
			ClientName:      "Codex",
			Profile:         "main",
			UpstreamModel:   "gpt-5-codex",
			Outcome:         "passthrough",
			Mode:            "live",
			Strategy:        "short_prompt",
			UpstreamStatus:  200,
			UpstreamOK:      true,
			ReasonCode:      telemetry.ReasonTooShort,
			OriginalTokens:  400,
			SentTokens:      400,
			SavedTokens:     0,
			PricingBasis:    telemetry.PricingBasisModelSnapshot,
			PricingSnapshot: telemetry.PricingSnapshot{ConsumerInputUSDPer1M: 2.0, Configured: true, ConsumerConfigured: true},
		},
	}
	calls := []telemetry.ModelCallCompleted{
		{
			CallID:        "call-unpriced-1",
			RequestID:     "req-claude-1",
			ClientName:    "Claude Code",
			UpstreamModel: "claude-sonnet-4-5",
			Purpose:       telemetry.PurposeProxySyncCompile,
			Profile:       "main",
			Model:         "custom-compiler-unpriced",
			InputTokens:   300,
			OutputTokens:  120,
			PricingBasis:  telemetry.PricingBasisUnknown,
			Timestamp:     now.Add(-5 * time.Minute),
		},
	}
	return reqs, calls
}

func TestCLILedgerAndStatsLiveHTTPWithHMACProof(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	const authToken = "ledger-cli-secret-token-xyz"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)

	proxyAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	reqs, calls := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs {
		telemetryBus.EmitRequestCompleted(r)
	}
	for _, c := range calls {
		telemetryBus.EmitModelCallCompleted(c)
	}

	// 1. Live human output via `babel ledger` in English mode (zero Chinese leaks, upper-bound notice, breakdowns).
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--lang", "en", "ledger", "--serve", proxyAddr, "--range", "24h"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel ledger live EN exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	enOut := stdout.String()
	if containsHanRune(enOut + stderr.String()) {
		t.Fatalf("babel ledger --lang en leaked Chinese:\nstdout=%s\nstderr=%s", enOut, stderr.String())
	}
	for _, want := range []string{
		"live_proxy",
		"24h",
		"Metered requests: 2 / 2",
		"-800 / 2400 tok",
		"Net USD ROI:",
		"upper bound",
		"Claude Code",
		"claude-sonnet-4-5",
		"anthropic",
		"too_short",
	} {
		if !strings.Contains(enOut, want) {
			t.Fatalf("babel ledger EN output missing %q:\n%s", want, enOut)
		}
	}

	// 2. Live human output in Chinese mode.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--lang", "zh", "stats", "--serve", proxyAddr, "--range", "1h"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel stats live ZH exit=%d stderr=%q", code, stderr.String())
	}
	for _, want := range []string{"运行中代理", "实际代理节省", "净美元 ROI", "上限估计值", "Claude Code"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("babel stats ZH output missing %q:\n%s", want, stdout.String())
		}
	}

	// 3. Live `--json` matches `/api/ledger` structure.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"stats", "--serve", proxyAddr, "--range", "7d", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel stats --json exit=%d stderr=%q", code, stderr.String())
	}
	var doc cliLedgerPayload
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("invalid ledger JSON: %v\n%s", err, stdout.String())
	}
	if doc.Source != "live_proxy" || doc.Range != "7d" || doc.ProxyActual.SavedTokens != 800 || doc.ProxyActual.Requests != 2 {
		t.Fatalf("unexpected live JSON payload: %+v", doc)
	}
	if doc.Summary.UnknownOperatingCostCalls != 1 || len(doc.WhyNotCompressed) == 0 {
		t.Fatalf("expected unknown_operating_cost_calls=1 and why_not_compressed, got %+v", doc)
	}

	// 4. Live `--csv` starts with UTF-8 BOM and parses cleanly.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"ledger", "--serve", proxyAddr, "--csv"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel ledger --csv exit=%d stderr=%q", code, stderr.String())
	}
	csvRaw := stdout.String()
	if !strings.HasPrefix(csvRaw, utf8BOM) {
		t.Fatalf("expected UTF-8 BOM prefix on CSV output")
	}
	records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(csvRaw, utf8BOM))).ReadAll()
	if err != nil || len(records) < 6 {
		t.Fatalf("failed to parse live CSV: err=%v rows=%d", err, len(records))
	}

	// 5. Missing/wrong BABEL_AUTH_TOKEN on a verified live proxy returns exit 1 (does not silently fall back).
	var gateAddr string
	authGateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Babel-Service", "babel-compiler")
			if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
				if proof, ok := signInstanceChallenge(gateAddr, ch); ok {
					w.Header().Set("X-Babel-Instance-Proof", proof)
				}
			}
			_, _ = w.Write([]byte(`{"status":"ok","version":"test","proxy_speed":{}}`))
			return
		}
		if r.URL.Path == "/api/ledger" {
			if r.Header.Get("X-Babel-Auth-Token") != authToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"unauthorized"}`))
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer authGateSrv.Close()
	gateAddr = strings.TrimPrefix(authGateSrv.URL, "http://")
	unregGate := registerInstanceProof(gateAddr)
	defer unregGate()

	t.Setenv("BABEL_AUTH_TOKEN", "wrong-token")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"--lang", "en", "ledger", "--serve", gateAddr}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected exit 1 with BABEL_AUTH_TOKEN hint on 401, got code=%d stderr=%q", code, stderr.String())
	}

	// 6. Spoofed listener without HMAC proof must NEVER receive BABEL_AUTH_TOKEN and falls back to offline_ledger.
	var sawAuthHeader atomic.Bool
	spoofMux := http.NewServeMux()
	spoofMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		_, _ = w.Write([]byte(`{"status":"ok","version":"spoof","proxy_speed":{}}`))
	})
	spoofMux.HandleFunc("/api/ledger", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Babel-Auth-Token") != "" || r.Header.Get("Authorization") != "" {
			sawAuthHeader.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	})
	spoofSrv := httptest.NewServer(spoofMux)
	defer spoofSrv.Close()
	spoofAddr := strings.TrimPrefix(spoofSrv.URL, "http://")

	t.Setenv("BABEL_AUTH_TOKEN", authToken)
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"ledger", "--serve", spoofAddr, "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected offline fallback against spoofed listener, got code=%d stderr=%q", code, stderr.String())
	}
	if sawAuthHeader.Load() {
		t.Fatalf("SECURITY VIOLATION: babel ledger sent BABEL_AUTH_TOKEN to unverified spoofed listener")
	}
	var spoofFallback cliLedgerPayload
	if err := json.Unmarshal(stdout.Bytes(), &spoofFallback); err != nil || spoofFallback.Source != "offline_ledger" {
		t.Fatalf("expected source=offline_ledger against spoofed listener, got %+v err=%v", spoofFallback, err)
	}
}

func TestCLILedgerOfflineFallbackAndEmptyHint(t *testing.T) {
	isolateProxyState(t)

	// Allocate and immediately close a loopback port so nothing is listening.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	// 1. Empty offline ledger prints crisp actionable hint in EN & ZH.
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"en", "babel serve"},
		{"zh", "babel serve"},
	} {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"--lang", tc.lang, "ledger", "--serve", closedAddr}, strings.NewReader(""), true, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("offline empty (%s) exit=%d stderr=%q", tc.lang, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), tc.want) {
			t.Fatalf("offline empty (%s) missing hint %q:\n%s", tc.lang, tc.want, stdout.String())
		}
		if tc.lang == "en" && containsHanRune(stdout.String()+stderr.String()) {
			t.Fatalf("offline empty EN leaked Chinese:\n%s", stdout.String())
		}
	}

	// 2. Persist a real cost ledger file on disk and verify read-only offline snapshot.
	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	reqs, calls := seedSampleLedgerEvents(time.Now())
	for _, r := range reqs {
		store.OnRequestCompleted(r)
	}
	for _, c := range calls {
		store.OnModelCallCompleted(c)
	}
	lPath := ledgerFilePath()
	if err := store.Save(lPath); err != nil {
		t.Fatalf("store.Save(%s): %v", lPath, err)
	}
	beforeInfo, err := os.Stat(lPath)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"stats", "--serve", closedAddr, "--range", "24h", "--json"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline populated --json exit=%d stderr=%q", code, stderr.String())
	}
	var doc cliLedgerPayload
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal offline JSON: %v", err)
	}
	if doc.Source != "offline_ledger" || doc.Empty || doc.LedgerPath != lPath {
		t.Fatalf("unexpected offline metadata: %+v", doc)
	}
	if doc.ProxyActual.SavedTokens != 800 || doc.ProxyActual.Requests != 2 || doc.Coverage.MeteredRequests != 2 {
		t.Fatalf("unexpected offline metrics: actual=%+v cov=%+v", doc.ProxyActual, doc.Coverage)
	}
	afterInfo, err := os.Stat(lPath)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !beforeInfo.ModTime().Equal(afterInfo.ModTime()) || beforeInfo.Size() != afterInfo.Size() {
		t.Fatalf("offline ledger read mutated disk file")
	}

	// 3. Symlink rejection: offline ledger fallback must refuse to follow symlinks.
	if runtime.GOOS != "windows" {
		realTarget := filepath.Join(t.TempDir(), "real-ledger.json")
		if err := store.Save(realTarget); err != nil {
			t.Fatalf("save symlink target: %v", err)
		}
		if err := os.Remove(lPath); err != nil {
			t.Fatalf("remove original ledger: %v", err)
		}
		if err := os.Symlink(realTarget, lPath); err != nil {
			t.Fatalf("os.Symlink: %v", err)
		}
		stdout.Reset()
		stderr.Reset()
		code = runCLI([]string{"--lang", "en", "ledger", "--serve", closedAddr}, strings.NewReader(""), true, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("expected exit 1 when offline ledger path is a symlink, got code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(strings.ToLower(stderr.String()), "symlink") && !strings.Contains(strings.ToLower(stderr.String()), "regular") {
			t.Fatalf("expected symlink/regular-file error in stderr, got %q", stderr.String())
		}
	}
}

func TestCLILedgerCSVFormulaInjectionNeutralization(t *testing.T) {
	isolateProxyState(t)

	// Direct unit check on every required trigger character (=, +, -, @, |, \t, \r, \n) + leading spaces.
	cases := []struct {
		in   string
		want string
	}{
		{"=CMD()", "'=CMD()"},
		{"+1+2", "'+1+2"},
		{"-2.5", "'-2.5"},
		{"@SUM(A1:A2)", "'@SUM(A1:A2)"},
		{"|calc", "'|calc"},
		{"\t=foo", "'\t=foo"},
		{"\r+1", "'\r+1"},
		{"\n-2", "'\n-2"},
		{"  =SUM(A1)", "'  =SUM(A1)"},
		{" \t@HYPERLINK(\"x\")", "' \t@HYPERLINK(\"x\")"},
		{"  |calc", "'  |calc"},
		{"Claude Code", "Claude Code"},
		{"42.50", "42.50"},
	}
	for _, tc := range cases {
		if got := neutralizeLedgerCSVFormula(tc.in); got != tc.want {
			t.Fatalf("neutralizeLedgerCSVFormula(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}

	// End-to-end CSV export against persisted ledger with formula payloads + secret token.
	const rawSecret = "sk-ant-api03-supersecretcsvleak1234567890"
	now := time.Now()
	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	store.OnRequestCompleted(telemetry.RequestCompleted{
		RequestID:       "req-evil-1",
		Timestamp:       now.Add(-2 * time.Minute),
		Protocol:        "+1proto",
		ClientName:      "=HYPERLINK(\"http://evil\") " + rawSecret,
		UpstreamModel:   "-2*model",
		Outcome:         "passthrough",
		Mode:            "live",
		Strategy:        "|pipe_strat",
		UpstreamStatus:  200,
		UpstreamOK:      true,
		ReasonCode:      telemetry.ReasonCode("@SUM(A1:A2)"),
		ReasonLabel:     "\t=tab_formula",
		OriginalTokens:  500,
		SentTokens:      500,
		SavedTokens:     0,
		PricingSnapshot: telemetry.PricingSnapshot{ConsumerInputUSDPer1M: 3.0, Configured: true, ConsumerConfigured: true},
	})
	store.OnRequestCompleted(telemetry.RequestCompleted{
		RequestID:      "req-evil-2",
		Timestamp:      now.Add(-1 * time.Minute),
		Protocol:       "\n=nl_proto",
		ClientName:     "\r+cr_client",
		UpstreamModel:  "  =spaced_model",
		Outcome:        "adopted",
		Mode:           "live",
		Strategy:       "local_fast",
		UpstreamStatus: 200,
		UpstreamOK:     true,
		ReasonCode:     telemetry.ReasonAdoptedLocal,
		OriginalTokens: 1000,
		SentTokens:     600,
		SavedTokens:    400,
	})
	if err := store.Save(ledgerFilePath()); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"ledger", "--serve", closedAddr, "--csv"}, strings.NewReader(""), true, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("babel ledger --csv exit=%d stderr=%q", code, stderr.String())
	}
	rawCSV := stdout.String()
	if !strings.HasPrefix(rawCSV, utf8BOM) {
		t.Fatalf("CSV output must start with UTF-8 BOM")
	}
	if strings.Contains(rawCSV, rawSecret) {
		t.Fatalf("CSV output leaked raw secret:\n%s", rawCSV)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rawCSV, utf8BOM))).ReadAll()
	if err != nil {
		t.Fatalf("csv.ReadAll failed: %v\n%s", err, rawCSV)
	}
	// Every single cell in every data row must NEVER begin with an un-neutralized trigger char.
	for rIdx, row := range rows[1:] {
		for cIdx, cell := range row {
			if cell == "" {
				continue
			}
			if cell[0] == '\t' || cell[0] == '\r' || cell[0] == '\n' {
				t.Fatalf("row %d col %d starts with raw control trigger: %q", rIdx+1, cIdx, cell)
			}
			trimmed := strings.TrimLeft(cell, " \t\r\n")
			if trimmed != "" {
				switch trimmed[0] {
				case '=', '+', '-', '@', '|':
					t.Fatalf("row %d col %d was not neutralized against CSV formula injection: %q", rIdx+1, cIdx, cell)
				}
			}
		}
	}
	for _, want := range []string{
		"'=HYPERLINK",
		"'-2*model",
		"'+1proto",
		"'@SUM(A1:A2)",
		"'|pipe_strat",
		"'\r+cr_client",
		"'  =spaced_model",
	} {
		if !strings.Contains(rawCSV, want) {
			t.Fatalf("CSV missing neutralized cell %q:\n%s", want, rawCSV)
		}
	}
}

func TestCLILedgerValidationRejectsInvalidRangeNonLoopbackAndConflicts(t *testing.T) {
	isolateProxyState(t)

	const secretVal = "sk-ant-api03-verysecretaddrleak1234567"
	badCases := [][]string{
		{"--lang", "en", "ledger", "--range", "30d"},
		{"--lang", "en", "stats", "--range", "bogus"},
		{"--lang", "en", "ledger", "--serve", "192.168.1.50:8080"},
		{"--lang", "en", "ledger", "--serve", "0.0.0.0:18080"},
		{"--lang", "en", "ledger", "--serve", "http://user:" + secretVal + "@127.0.0.1:8080"},
		{"--lang", "en", "ledger", "--json", "--csv"},
		{"--lang", "en", "ledger", "extra-arg"},
	}
	for _, args := range badCases {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, strings.NewReader(""), true, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("args %v exit=%d; want 2 (stdout=%q stderr=%q)", args, code, stdout.String(), stderr.String())
		}
		combined := stdout.String() + stderr.String()
		if strings.Contains(combined, secretVal) {
			t.Fatalf("args %v leaked secret in error output: %q", args, combined)
		}
		if containsHanRune(combined) {
			t.Fatalf("args %v leaked Chinese under --lang en: %q", args, combined)
		}
	}

	// Help parity for `ledger` and `stats` across zh & en.
	for _, lang := range []string{"zh", "en"} {
		var helpOut, helpErr bytes.Buffer
		if code := runCLI([]string{"--lang", lang, "help", "ledger"}, strings.NewReader(""), true, &helpOut, &helpErr); code != 0 || helpErr.Len() != 0 {
			t.Fatalf("help ledger (%s) failed: %d %q", lang, code, helpErr.String())
		}
		for _, args := range [][]string{
			{"--lang", lang, "ledger", "--help"},
			{"--lang", lang, "stats", "--help"},
			{"--lang", lang, "help", "stats"},
		} {
			var out, errBuf bytes.Buffer
			if code := runCLI(args, strings.NewReader(""), true, &out, &errBuf); code != 0 || errBuf.Len() != 0 {
				t.Fatalf("%v failed: %d %q", args, code, errBuf.String())
			}
			if out.String() != helpOut.String() {
				t.Fatalf("help drift for %v:\ngot:\n%s\nwant:\n%s", args, out.String(), helpOut.String())
			}
		}
		if lang == "en" && containsHanRune(helpOut.String()) {
			t.Fatalf("ledger help EN leaked Chinese:\n%s", helpOut.String())
		}
	}
}
