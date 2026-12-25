package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestCLIGuardOfflineLifecycle(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	// Point --serve to an unused loopback port so CLI exercises offline config/ledger path deterministically.
	const deadLoopback = "127.0.0.1:1"

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIGuard(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// 1. Default status (--json).
	code, out, errOut := run("status", "--serve", deadLoopback, "--json")
	if code != 0 {
		t.Fatalf("guard status failed: code=%d stderr=%s", code, errOut)
	}
	var st GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode status JSON: %v out=%s", err, out)
	}
	if !st.Guardrails.LoopDetectionEnabled || st.Guardrails.LoopThreshold != 4 || st.Guardrails.LoopHardStop || st.TierRouting.Enabled {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// 2. Seed offline ledger file and verify offline status computes actual spend accurately.
	seedStore := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	_ = seedStore.AppendRequest(telemetry.RequestCompleted{
		RequestID:           "cli-guard-offline-1",
		Timestamp:           time.Now().Add(-5 * time.Minute),
		Protocol:            "anthropic",
		UpstreamModel:       "claude-sonnet-4",
		Outcome:             "passthrough",
		Mode:                "live",
		UpstreamOK:          true,
		OriginalTokens:      100_000,
		SentTokens:          100_000,
		ModelCallsAccounted: true,
		PricingSnapshot: telemetry.PricingSnapshot{
			ConsumerInputUSDPer1M: 15.0,
			Configured:            true,
			ConsumerConfigured:    true,
		},
		PricingBasis: telemetry.PricingBasisModelSnapshot,
	})
	if err := seedStore.Save(ledgerFilePath()); err != nil {
		t.Fatalf("save offline ledger: %v", err)
	}

	// 3. Configure guardrails & fast-tier routing via `babel guard set`.
	code, out, errOut = run(
		"set",
		"--serve", deadLoopback,
		"--loop-hard-stop",
		"--loop-threshold", "5",
		"--loop-window", "180",
		"--hourly-budget", "2.5",
		"--daily-budget", "20",
		"--budget-hard-stop",
		"--tier-routing", "on",
		"--fast-model", "claude-haiku-4-5",
		"--fast-upstream-url", "https://api.anthropic.com",
		"--max-prompt-tokens", "900",
		"--skip-if-tools-used=false",
		"--json",
	)
	if code != 0 {
		t.Fatalf("guard set failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode set JSON: %v out=%s", err, out)
	}
	if !st.Guardrails.LoopHardStop || st.Guardrails.LoopThreshold != 5 || st.Guardrails.LoopWindowSeconds != 180 ||
		st.Guardrails.HourlyBudgetUSD != 2.5 || st.Guardrails.DailyBudgetUSD != 20 || !st.Guardrails.BudgetHardStop {
		t.Fatalf("unexpected set guardrails: %+v", st.Guardrails)
	}
	if !st.TierRouting.Enabled || st.TierRouting.FastModel != "claude-haiku-4-5" ||
		st.TierRouting.FastUpstreamURL != "https://api.anthropic.com" || st.TierRouting.MaxPromptTokens != 900 || st.TierRouting.SkipIfToolsUsed {
		t.Fatalf("unexpected set tier_routing: %+v", st.TierRouting)
	}
	if st.HourlySpendUSD != 1.5 || st.DailySpendUSD != 1.5 {
		t.Fatalf("expected offline spend 1.5000, got 1h=%.4f 24h=%.4f", st.HourlySpendUSD, st.DailySpendUSD)
	}

	// Verify file exists with 0600 permissions.
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(guardrailsConfigFilePath())
		if err != nil {
			t.Fatalf("stat guardrails.json: %v", err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("expected 0600 permissions, got %#o", info.Mode().Perm())
		}
	}

	// 4. Partial update preserves untouched fields and toggles booleans back off cleanly.
	code, out, errOut = run("set", "--serve", deadLoopback, "--loop-hard-stop=false", "--tier-routing", "off", "--json")
	if code != 0 {
		t.Fatalf("partial guard set failed: code=%d err=%s", code, errOut)
	}
	var stAfterPartial GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stAfterPartial); err != nil {
		t.Fatal(err)
	}
	if stAfterPartial.Guardrails.LoopHardStop || stAfterPartial.Guardrails.LoopThreshold != 5 || stAfterPartial.Guardrails.HourlyBudgetUSD != 2.5 || stAfterPartial.TierRouting.Enabled || stAfterPartial.TierRouting.FastModel != "claude-haiku-4-5" {
		t.Fatalf("partial set clobbered unrelated fields: %+v / %+v", stAfterPartial.Guardrails, stAfterPartial.TierRouting)
	}

	// 5. Human-readable status in English mode (zero Chinese leakage) and Chinese mode.
	t.Setenv("BABEL_LANG", "en")
	code, out, errOut = run("status", "--serve", deadLoopback)
	if code != 0 {
		t.Fatalf("human status EN failed: code=%d err=%s", code, errOut)
	}
	if containsHanRune(out + errOut) {
		t.Fatalf("EN output leaked Chinese:\nstdout=%s\nstderr=%s", out, errOut)
	}
	if !strings.Contains(out, "Loop detection") || !strings.Contains(out, "$1.5000") {
		t.Fatalf("unexpected EN human output: %s", out)
	}

	t.Setenv("BABEL_LANG", "zh")
	code, out, errOut = run("status", "--serve", deadLoopback)
	if code != 0 || !strings.Contains(out, "死循环检测") || !strings.Contains(out, "美元预算") {
		t.Fatalf("unexpected ZH human output: code=%d out=%s err=%s", code, out, errOut)
	}

	// 6. Trigger an in-process alert, verify `reset --alerts-only` keeps config, then full `reset` restores defaults.
	proxyGuardrails.mu.Lock()
	proxyGuardrails.recordAlertLocked(time.Now(), GuardrailAlert{Kind: guardAlertKindLoop, Severity: guardSeverityWarn, Detail: "test alert"})
	proxyGuardrails.mu.Unlock()

	code, out, errOut = run("reset", "--alerts-only", "--serve", deadLoopback, "--json")
	if code != 0 {
		t.Fatalf("reset --alerts-only failed: code=%d err=%s", code, errOut)
	}
	var stAlertsReset GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stAlertsReset); err != nil {
		t.Fatal(err)
	}
	if stAlertsReset.AlertsTotal != 0 || stAlertsReset.Guardrails.HourlyBudgetUSD != 2.5 {
		t.Fatalf("reset --alerts-only should clear alerts and keep budget 2.5, got %+v", stAlertsReset)
	}

	code, out, errOut = run("reset", "--serve", deadLoopback, "--json")
	if code != 0 {
		t.Fatalf("full guard reset failed: code=%d err=%s", code, errOut)
	}
	var stFullReset GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stFullReset); err != nil {
		t.Fatal(err)
	}
	if stFullReset.Guardrails.HourlyBudgetUSD != 0 || stFullReset.Guardrails.LoopThreshold != 4 || stFullReset.TierRouting.Enabled || stFullReset.TierRouting.FastModel != "" || !stFullReset.TierRouting.SkipIfToolsUsed {
		t.Fatalf("full reset did not restore defaults: %+v", stFullReset)
	}
}

func TestCLIGuardLiveHTTPWithHMACProof(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	const authToken = "guard-cli-live-secret-99"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)

	var srvAddr string
	var apiHits int
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Babel-Service", "babel-compiler")
		if ch := strings.TrimSpace(r.Header.Get("X-Babel-Instance-Challenge")); ch != "" {
			if proof, ok := signInstanceChallenge(srvAddr, ch); ok {
				w.Header().Set("X-Babel-Instance-Proof", proof)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      "ok",
			"version":     version,
			"proxy_speed": map[string]any{"proxy_mode": "active"},
		})
	})
	mux.HandleFunc("/api/guardrails", func(w http.ResponseWriter, r *http.Request) {
		apiHits++
		// Enforce the server's pinned startup token independently of client env changes in step 4.
		if r.Header.Get("X-Babel-Auth-Token") != authToken && r.Header.Get("Authorization") != "Bearer "+authToken {
			writeUnauthorizedAPI(w)
			return
		}
		handleAPIGuardrails(w, r)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvAddr = srv.Listener.Addr().String()
	cleanupProof := registerInstanceProof(srvAddr)
	defer cleanupProof()

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIGuard(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// 1. Live `set` hits POST /api/guardrails with HMAC proof + auth token.
	code, out, errOut := run(
		"set",
		"--serve", srvAddr,
		"--hourly-budget", "3.75",
		"--budget-hard-stop",
		"--tier-routing", "on",
		"--fast-model", "gpt-4o-mini",
		"--json",
	)
	if code != 0 {
		t.Fatalf("live guard set failed: code=%d out=%s err=%s", code, out, errOut)
	}
	var stSet GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stSet); err != nil {
		t.Fatalf("decode live set JSON: %v out=%s", err, out)
	}
	if stSet.Guardrails.HourlyBudgetUSD != 3.75 || !stSet.Guardrails.BudgetHardStop || !stSet.TierRouting.Enabled || stSet.TierRouting.FastModel != "gpt-4o-mini" {
		t.Fatalf("unexpected live set response: %+v", stSet)
	}

	// 2. Live `status` reflects live proxy state (including live alerts).
	proxyGuardrails.mu.Lock()
	proxyGuardrails.recordAlertLocked(time.Now(), GuardrailAlert{Kind: guardAlertKindHourlyBudget, Severity: guardSeverityBlocked, Detail: "live breach"})
	proxyGuardrails.mu.Unlock()

	code, out, errOut = run("status", "--serve", srvAddr, "--json")
	if code != 0 {
		t.Fatalf("live guard status failed: code=%d err=%s", code, errOut)
	}
	var stStatus GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stStatus); err != nil {
		t.Fatal(err)
	}
	if stStatus.AlertsTotal != 1 || len(stStatus.RecentAlerts) != 1 {
		t.Fatalf("expected live status to report 1 alert, got %+v", stStatus)
	}

	// 3. Live `reset --alerts-only` clears alert over HTTP while preserving budget.
	code, out, errOut = run("reset", "--alerts-only", "--serve", srvAddr, "--json")
	if code != 0 {
		t.Fatalf("live guard reset --alerts-only failed: code=%d err=%s", code, errOut)
	}
	var stReset GuardrailStatusResponse
	if err := json.Unmarshal([]byte(out), &stReset); err != nil {
		t.Fatal(err)
	}
	if stReset.AlertsTotal != 0 || stReset.Guardrails.HourlyBudgetUSD != 3.75 {
		t.Fatalf("unexpected live reset --alerts-only result: %+v", stReset)
	}
	if apiHits != 3 {
		t.Fatalf("expected 3 live /api/guardrails hits, got %d", apiHits)
	}

	// 4. Mismatched BABEL_AUTH_TOKEN fails cleanly on HTTP 401 without leaking secret.
	t.Setenv("BABEL_AUTH_TOKEN", "wrong-token")
	code, out, errOut = run("status", "--serve", srvAddr)
	if code == 0 {
		t.Fatalf("expected non-zero exit on HTTP 401, got 0 out=%s", out)
	}
	if !strings.Contains(errOut, "401") || strings.Contains(errOut, "wrong-token") {
		t.Fatalf("expected clean 401 error without leaking token, got stderr=%q", errOut)
	}
}

func TestCLIGuardValidationAndHelp(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIGuard(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	for _, helpArgs := range [][]string{
		{"--help"},
		{"status", "--help"},
		{"set", "--help"},
		{"reset", "--help"},
	} {
		code, out, _ := run(helpArgs...)
		if code != 0 || !strings.Contains(out, "babel guard") {
			t.Fatalf("help %v failed: code=%d out=%s", helpArgs, code, out)
		}
	}

	badInvocations := [][]string{
		{"unknown-action"},
		{"set"},
		{"set", "--loop-threshold", "1"},
		{"set", "--loop-threshold", "21"},
		{"set", "--loop-window", "10"},
		{"set", "--hourly-budget", "-5"},
		{"set", "--daily-budget", "-1"},
		{"set", "--tier-routing", "maybe"},
		{"set", "--loop-detection", "nope"},
		{"set", "--max-prompt-tokens", "10"},
		{"set", "--fast-upstream-url", "http://169.254.169.254/latest"},
		{"set", "--fast-upstream-url", "http://example.com/v1"},
		{"status", "--serve", "8.8.8.8:8080"},
		{"status", "extra-arg"},
		{"reset", "extra-arg"},
	}
	for _, args := range badInvocations {
		if code, _, _ := run(args...); code != 2 {
			t.Fatalf("expected exit 2 for %v, got %d", args, code)
		}
	}
}
