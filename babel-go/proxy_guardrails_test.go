package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func boolPtr(v bool) *bool          { return &v }
func intPtr(v int) *int             { return &v }
func float64Ptr(v float64) *float64 { return &v }
func stringPtr(v string) *string    { return &v }

func TestGuardrailConfigDefaultsAndPersistence(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	gCfg, tCfg := getGuardrailAndTierConfig()
	if !gCfg.LoopDetectionEnabled || gCfg.LoopThreshold != 4 || gCfg.LoopWindowSeconds != 300 || gCfg.LoopHardStop {
		t.Fatalf("unexpected default GuardrailConfig: %+v", gCfg)
	}
	if gCfg.HourlyBudgetUSD != 0 || gCfg.DailyBudgetUSD != 0 || gCfg.BudgetHardStop {
		t.Fatalf("expected zero default budgets and opt-in hard stop: %+v", gCfg)
	}
	if tCfg.Enabled || tCfg.FastModel != "" || tCfg.FastUpstreamURL != "" || tCfg.MaxPromptTokens != 1200 || !tCfg.SkipIfToolsUsed {
		t.Fatalf("unexpected default TierRoutingConfig: %+v", tCfg)
	}

	// Explicitly flip default-true booleans to false and verify disk round-trip preserves false.
	updatedG, updatedT, err := updateGuardrailAndTierConfig(
		&guardrailConfigPatch{
			LoopDetectionEnabled: boolPtr(false),
			LoopThreshold:        intPtr(6),
			LoopWindowSeconds:    intPtr(180),
			LoopHardStop:         boolPtr(true),
			HourlyBudgetUSD:      float64Ptr(3.25),
			DailyBudgetUSD:       float64Ptr(25.5),
			BudgetHardStop:       boolPtr(true),
		},
		&tierRoutingConfigPatch{
			Enabled:         boolPtr(true),
			FastModel:       stringPtr("claude-haiku-4-5"),
			FastUpstreamURL: stringPtr("https://api.anthropic.com"),
			MaxPromptTokens: intPtr(900),
			SkipIfToolsUsed: boolPtr(false),
		},
	)
	if err != nil {
		t.Fatalf("updateGuardrailAndTierConfig failed: %v", err)
	}
	if updatedG.LoopDetectionEnabled || updatedG.LoopThreshold != 6 || updatedG.LoopWindowSeconds != 180 ||
		!updatedG.LoopHardStop || updatedG.HourlyBudgetUSD != 3.25 || updatedG.DailyBudgetUSD != 25.5 || !updatedG.BudgetHardStop {
		t.Fatalf("unexpected updated GuardrailConfig: %+v", updatedG)
	}
	if !updatedT.Enabled || updatedT.FastModel != "claude-haiku-4-5" || updatedT.FastUpstreamURL != "https://api.anthropic.com" ||
		updatedT.MaxPromptTokens != 900 || updatedT.SkipIfToolsUsed {
		t.Fatalf("unexpected updated TierRoutingConfig: %+v", updatedT)
	}

	cfgFile := guardrailsConfigFilePath()
	info, err := os.Lstat(cfgFile)
	if err != nil {
		t.Fatalf("guardrails.json not persisted at %s: %v", cfgFile, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 mode on %s, got %#o", cfgFile, info.Mode().Perm())
	}

	// Clear in-memory cache and verify full reload from disk preserves explicit false fields.
	resetProxyGuardrailsState()
	reloadedG, reloadedT := getGuardrailAndTierConfig()
	if reloadedG != updatedG {
		t.Fatalf("reloaded GuardrailConfig mismatch:\ngot:  %+v\nwant: %+v", reloadedG, updatedG)
	}
	if reloadedT != updatedT {
		t.Fatalf("reloaded TierRoutingConfig mismatch:\ngot:  %+v\nwant: %+v", reloadedT, updatedT)
	}

	// Symlink refusal on guardrails.json (both load and save must refuse symlinks).
	if runtime.GOOS != "windows" {
		target := filepath.Join(t.TempDir(), "evil.json")
		if err := os.WriteFile(target, []byte(`{"guardrails":{"loop_threshold":2}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(cfgFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, cfgFile); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if _, _, _, err := loadGuardrailsConfigFile(cfgFile); err == nil {
			t.Fatal("expected loadGuardrailsConfigFile to refuse symlink")
		}
		if err := saveGuardrailsConfigFileAtomic(cfgFile, defaultGuardrailConfig(), defaultTierRoutingConfig(), time.Now()); err == nil {
			t.Fatal("expected saveGuardrailsConfigFileAtomic to refuse overwriting symlink")
		}
	}
}

func TestGuardrailLoopDetectorAllProtocols(t *testing.T) {
	t.Run("openai_chat_warn_normalize_privacy_and_window", func(t *testing.T) {
		isolateProxyState(t)
		resetProxyGuardrailsState()
		t.Cleanup(resetProxyGuardrailsState)

		fakeNow := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		proxyGuardrails.mu.Lock()
		proxyGuardrails.nowFn = func() time.Time { return fakeNow }
		proxyGuardrails.mu.Unlock()

		secretToken := "sk-live-super-secret-99887766"
		makeOpenAIPayload := func(ts, dur, addr string) map[string]any {
			return map[string]any{
				"model": "gpt-4o",
				"messages": []any{
					map[string]any{"role": "system", "content": "You are a coding assistant with secret " + secretToken},
					map[string]any{"role": "user", "content": "Fix failing auth tests"},
					map[string]any{
						"role": "assistant",
						"tool_calls": []any{
							map[string]any{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "run_bash",
									"arguments": `{"cmd":"go test ./..."}`,
								},
							},
						},
					},
					map[string]any{
						"role":         "tool",
						"tool_call_id": "call_1",
						"content":      fmt.Sprintf("[%s] --- FAIL: TestAuth (%s) ptr=%s\nError: invalid token %s\nexit status 1", ts, dur, addr, secretToken),
					},
				},
			}
		}

		// Attempts 1..3: below default threshold 4 -> no alert.
		for i := 1; i <= 3; i++ {
			fakeNow = fakeNow.Add(10 * time.Second)
			dec := evaluateLoopGuard("openai", "gpt-4o", makeOpenAIPayload(
				fmt.Sprintf("2026-12-25T10:00:%02dZ", i*10),
				fmt.Sprintf("0.0%ds", i+10),
				fmt.Sprintf("0x14000%02x", i),
			))
			if dec.Triggered || dec.HardBlock {
				t.Fatalf("attempt %d should not trigger loop alert, got %+v", i, dec)
			}
		}

		// Attempt 4: reaches threshold 4 -> warn-only alert by default.
		fakeNow = fakeNow.Add(10 * time.Second)
		dec := evaluateLoopGuard("openai", "gpt-4o", makeOpenAIPayload("2026-12-25T10:00:40Z", "0.099s", "0xdeadbeef"))
		if !dec.Triggered || dec.HardBlock || dec.AlertKind != guardAlertKindLoop || dec.RepeatCount != 4 {
			t.Fatalf("expected warn-only loop trigger at repeat=4, got %+v", dec)
		}
		if !isPrintableASCII(dec.AlertHeader) || !strings.Contains(dec.AlertHeader, "loop_detected") {
			t.Fatalf("expected ASCII-safe AlertHeader, got %q", dec.AlertHeader)
		}

		// Privacy guarantee: secret token NEVER stored in alerts or headers!
		status := snapshotGuardrailStatus()
		if status.AlertsTotal != 1 || len(status.RecentAlerts) != 1 {
			t.Fatalf("expected 1 alert recorded, got total=%d len=%d", status.AlertsTotal, len(status.RecentAlerts))
		}
		alert := status.RecentAlerts[0]
		if alert.Kind != guardAlertKindLoop || alert.Severity != guardSeverityWarn || alert.RepeatCnt != 4 {
			t.Fatalf("unexpected alert metadata: %+v", alert)
		}
		if strings.Contains(alert.Detail, secretToken) || strings.Contains(dec.AlertHeader, secretToken) || strings.Contains(dec.LogAlert, secretToken) {
			t.Fatalf("PRIVACY VIOLATION: secret leaked into guardrail alert/header: detail=%q header=%q", alert.Detail, dec.AlertHeader)
		}
		if !strings.Contains(alert.Detail, "run_bash") {
			t.Fatalf("expected resolved tool name run_bash in alert detail, got %q", alert.Detail)
		}

		// Success turn (0 failed / PASS) must NOT trigger or increment loop count.
		successPayload := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "system", "content": "You are a coding assistant with secret " + secretToken},
				map[string]any{"role": "user", "content": "Fix failing auth tests"},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_2", "type": "function", "function": map[string]any{"name": "run_bash"}}}},
				map[string]any{"role": "tool", "tool_call_id": "call_2", "content": "PASS\n12 passed, 0 failed, 0 errors\nexit status 0"},
			},
		}
		if okDec := evaluateLoopGuard("openai", "gpt-4o", successPayload); okDec.Triggered {
			t.Fatalf("benign success tool output falsely triggered loop guard: %+v", okDec)
		}

		// Window expiration: advancing past 300s prunes old timestamps so next failure is count=1.
		fakeNow = fakeNow.Add(301 * time.Second)
		if expDec := evaluateLoopGuard("openai", "gpt-4o", makeOpenAIPayload("2026-12-25T10:06:00Z", "0.02s", "0x1")); expDec.Triggered {
			t.Fatalf("expected expired window to reset repeat count to 1, got %+v", expDec)
		}
	})

	t.Run("anthropic_responses_gemini_and_hard_stop_429", func(t *testing.T) {
		isolateProxyState(t)
		resetProxyGuardrailsState()
		t.Cleanup(resetProxyGuardrailsState)

		if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{
			LoopThreshold: intPtr(2),
			LoopHardStop:  boolPtr(true),
		}, nil); err != nil {
			t.Fatal(err)
		}

		// 1. Anthropic tool_result with is_error=true (even with terse error text).
		anthPayload := map[string]any{
			"model":  "claude-sonnet-4",
			"system": "Claude Code",
			"messages": []any{
				map[string]any{"role": "user", "content": "Run linter"},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu_1", "name": "Bash"}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "is_error": true, "content": "blocked by policy"}}},
			},
		}
		if dec1 := evaluateLoopGuard("anthropic", "claude-sonnet-4", anthPayload); dec1.Triggered {
			t.Fatalf("anthropic repeat 1 should not trigger: %+v", dec1)
		}
		dec2 := evaluateLoopGuard("anthropic", "claude-sonnet-4", anthPayload)
		if !dec2.Triggered || !dec2.HardBlock || dec2.RepeatCount != 2 {
			t.Fatalf("anthropic repeat 2 should hard-block: %+v", dec2)
		}

		rec := httptest.NewRecorder()
		writeGuardrailBlockResponse(rec, "anthropic", "req-anth-1", dec2)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected HTTP 429, got %d", rec.Code)
		}
		if rec.Header().Get("X-Babel-Status") != "guardrail_blocked" || !strings.Contains(rec.Header().Get("X-Babel-Guard-Alert"), "loop_detected") {
			t.Fatalf("missing guardrail headers: %+v", rec.Header())
		}
		var anthErr map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &anthErr); err != nil || anthErr["type"] != "error" {
			t.Fatalf("expected anthropic error JSON, got %q", rec.Body.String())
		}

		// 2. OpenAI Responses function_call_output.
		respPayload := map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"role": "user", "content": "Run python script"},
				map[string]any{"type": "function_call", "call_id": "fc_9", "name": "shell"},
				map[string]any{"type": "function_call_output", "call_id": "fc_9", "output": "Traceback (most recent call last):\n  File \"app.py\", line 12\nValueError: bad input"},
			},
		}
		_ = evaluateLoopGuard("responses", "gpt-5", respPayload)
		respDec := evaluateLoopGuard("responses", "gpt-5", respPayload)
		if !respDec.Triggered || !respDec.HardBlock {
			t.Fatalf("responses repeat 2 should hard-block: %+v", respDec)
		}

		// 3. Gemini functionResponse with error field.
		gemPayload := map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Run pytest"}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "run_cmd"}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run_cmd", "response": map[string]any{"error": "AssertionError: 1 != 2"}}}}},
			},
		}
		_ = evaluateLoopGuard("gemini", "gemini-2.5-pro", gemPayload)
		gemDec := evaluateLoopGuard("gemini", "gemini-2.5-pro", gemPayload)
		if !gemDec.Triggered || !gemDec.HardBlock {
			t.Fatalf("gemini repeat 2 should hard-block: %+v", gemDec)
		}
		recGem := httptest.NewRecorder()
		writeGuardrailBlockResponse(recGem, "gemini", "req-gem-1", gemDec)
		if recGem.Code != http.StatusTooManyRequests || !strings.Contains(recGem.Body.String(), `"code":429`) {
			t.Fatalf("expected gemini 429 JSON error, got code=%d body=%s", recGem.Code, recGem.Body.String())
		}
	})

	t.Run("normal_user_prose_does_not_false_positive_and_lru_bounded", func(t *testing.T) {
		isolateProxyState(t)
		resetProxyGuardrailsState()
		t.Cleanup(resetProxyGuardrailsState)

		if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{LoopThreshold: intPtr(2)}, nil); err != nil {
			t.Fatal(err)
		}
		prosePayload := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "user", "content": "Can you explain how error handling works in Go and why functions fail gracefully?"},
			},
		}
		for i := 0; i < 5; i++ {
			if dec := evaluateLoopGuard("openai", "gpt-4o", prosePayload); dec.Triggered {
				t.Fatalf("ordinary user prose falsely triggered loop guard: %+v", dec)
			}
		}

		// Verify bounded 512-key LRU capacity.
		for i := 0; i < 600; i++ {
			p := map[string]any{
				"model": "gpt-4o",
				"messages": []any{
					map[string]any{"role": "user", "content": fmt.Sprintf("session-%d", i)},
					map[string]any{"role": "tool", "name": "bash", "content": fmt.Sprintf("Error: unique failure key %c%c%c", 'a'+(i%26), 'a'+((i/26)%26), 'a'+((i/676)%26))},
				},
			}
			_ = evaluateLoopGuard("openai", "gpt-4o", p)
		}
		proxyGuardrails.mu.Lock()
		n := proxyGuardrails.loopTracker.len()
		proxyGuardrails.mu.Unlock()
		if n > guardrailMaxLoopTrackerKeys {
			t.Fatalf("loop tracker exceeded bounded capacity %d: got %d", guardrailMaxLoopTrackerKeys, n)
		}
	})
}

func TestGuardrailBudgetGuardSpendAndHardStop(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	baseNow := time.Now().Truncate(time.Second)
	fakeNow := baseNow
	proxyGuardrails.mu.Lock()
	proxyGuardrails.nowFn = func() time.Time { return fakeNow }
	proxyGuardrails.mu.Unlock()

	pricing := telemetry.PricingSnapshot{
		ConsumerInputUSDPer1M:  10.0, // $10 per 1M input tokens
		CompilerInputUSDPer1M:  1.0,
		CompilerOutputUSDPer1M: 2.0,
		CacheReadDiscount:      0.9,
		Configured:             true,
		ConsumerConfigured:     true,
		CompilerConfigured:     true,
	}

	// Event 1 (10m ago, inside 1h and 24h):
	// orig = 200k ($2.00), saved = 50k ($0.50), cached = 50k ($0.45 cache savings)
	// => net upstream spend = $2.00 - $0.50 - $0.45 = $1.05
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:            "budget-req-1h",
		Timestamp:            baseNow.Add(-10 * time.Minute),
		Protocol:             "anthropic",
		ClientName:           "Claude Code",
		UpstreamModel:        "claude-sonnet-4",
		Outcome:              "adopted",
		Mode:                 "live",
		Strategy:             "llm_compile",
		CompressionSource:    "llm",
		UpstreamOK:           true,
		OriginalTokens:       200_000,
		SentTokens:           150_000,
		SavedTokens:          50_000,
		UpstreamCachedTokens: 50_000,
		ModelCallsAccounted:  true,
		PricingSnapshot:      pricing,
		PricingBasis:         telemetry.PricingBasisModelSnapshot,
	})
	// Compiler operating spend (10m ago): $0.05 -> total 1h spend = $1.10!
	telemetryBus.EmitModelCallCompleted(telemetry.ModelCallCompleted{
		CallID:        "budget-mc-1h",
		RequestID:     "budget-req-1h",
		Timestamp:     baseNow.Add(-10 * time.Minute),
		Purpose:       telemetry.PurposeProxySyncCompile,
		Model:         "deepseek-chat",
		InputTokens:   50_000,
		OutputTokens:  0,
		Pricing:       pricing,
		CostUSD:       0.05,
		PricingBasis:  telemetry.PricingBasisModelSnapshot,
		ClientName:    "Claude Code",
		UpstreamModel: "claude-sonnet-4",
	})
	// Event 2 (3h ago, outside 1h, inside 24h):
	// orig = 300k ($3.00), saved = 0 => $3.00 upstream spend -> total 24h spend = $4.10!
	telemetryBus.EmitRequestCompleted(telemetry.RequestCompleted{
		RequestID:           "budget-req-24h",
		Timestamp:           baseNow.Add(-3 * time.Hour),
		Protocol:            "openai",
		ClientName:          "Codex",
		UpstreamModel:       "gpt-4o",
		Outcome:             "passthrough",
		Mode:                "live",
		Strategy:            "passthrough",
		CompressionSource:   "passthrough",
		UpstreamOK:          true,
		OriginalTokens:      300_000,
		SentTokens:          300_000,
		SavedTokens:         0,
		ModelCallsAccounted: true,
		PricingSnapshot:     pricing,
		PricingBasis:        telemetry.PricingBasisModelSnapshot,
	})

	hSpend, dSpend := currentGuardrailSpendsUSD(fakeNow)
	if hSpend != 1.10 || dSpend != 4.10 {
		t.Fatalf("unexpected window spends: hourly=%.4f (want 1.1000) daily=%.4f (want 4.1000)", hSpend, dSpend)
	}

	// Unlimited budgets (0) -> no alert.
	if dec := evaluateBudgetGuard("anthropic", "claude-sonnet-4"); dec.Triggered {
		t.Fatalf("zero budgets should not trigger: %+v", dec)
	}

	// Hourly limit $1.00 (warn-only by default): triggers warn alert + rate-limits duplicate alerts within 60s.
	if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{
		HourlyBudgetUSD: float64Ptr(1.00),
		DailyBudgetUSD:  float64Ptr(10.00),
		BudgetHardStop:  boolPtr(false),
	}, nil); err != nil {
		t.Fatal(err)
	}

	dec1 := evaluateBudgetGuard("anthropic", "claude-sonnet-4")
	if !dec1.Triggered || dec1.HardBlock || dec1.AlertKind != guardAlertKindHourlyBudget || dec1.SpendUSD != 1.10 || dec1.LimitUSD != 1.00 {
		t.Fatalf("expected hourly budget warn, got %+v", dec1)
	}
	if st := snapshotGuardrailStatus(); st.AlertsTotal != 1 {
		t.Fatalf("expected 1 alert after first breach, got %d", st.AlertsTotal)
	}

	// Second immediate check within 60s still returns Triggered=true, but alert log is rate-limited.
	fakeNow = fakeNow.Add(15 * time.Second)
	dec2 := evaluateBudgetGuard("anthropic", "claude-sonnet-4")
	if !dec2.Triggered || dec2.HardBlock {
		t.Fatalf("expected continued warn decision during cooldown, got %+v", dec2)
	}
	if st := snapshotGuardrailStatus(); st.AlertsTotal != 1 {
		t.Fatalf("expected alert rate-limiting to keep AlertsTotal=1 within 60s, got %d", st.AlertsTotal)
	}

	// After 61s cooldown, a new alert is recorded.
	fakeNow = fakeNow.Add(61 * time.Second)
	_ = evaluateBudgetGuard("anthropic", "claude-sonnet-4")
	if st := snapshotGuardrailStatus(); st.AlertsTotal != 2 {
		t.Fatalf("expected AlertsTotal=2 after cooldown, got %d", st.AlertsTotal)
	}

	// Switch to daily breach + opt-in BudgetHardStop=true.
	if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{
		HourlyBudgetUSD: float64Ptr(5.00),
		DailyBudgetUSD:  float64Ptr(4.00),
		BudgetHardStop:  boolPtr(true),
	}, nil); err != nil {
		t.Fatal(err)
	}

	blockDec := evaluateBudgetGuard("openai", "gpt-4o")
	if !blockDec.Triggered || !blockDec.HardBlock || blockDec.AlertKind != guardAlertKindDailyBudget || blockDec.BlockMessage == "" {
		t.Fatalf("expected daily budget hard stop, got %+v", blockDec)
	}
	// Even within cooldown, HardBlock MUST remain true on every subsequent request!
	blockDec2 := evaluateBudgetGuard("openai", "gpt-4o")
	if !blockDec2.HardBlock {
		t.Fatalf("expected HardBlock=true on every over-budget request even during alert cooldown")
	}
}

func TestTierRoutingClassifierAndSafety(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	simpleOpenAI := map[string]any{
		"model": "gpt-4o",
		"messages": []any{
			map[string]any{"role": "system", "content": "Be concise."},
			map[string]any{"role": "user", "content": "What is the time complexity of binary search?"},
		},
	}

	// 1. Default config (Enabled=false): STRICTLY NO-OP.
	if fm, fu, reason, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", simpleOpenAI, 80); ok || fm != "" || fu != "" || reason != "disabled" {
		t.Fatalf("default tier routing must be strictly no-op, got (%q, %q, %q, %v)", fm, fu, reason, ok)
	}

	// 2. Enabled=true with empty FastModel: STRICTLY NO-OP.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, reason, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", simpleOpenAI, 80); ok || reason != "missing_fast_model" {
		t.Fatalf("empty fast_model must be no-op, got ok=%v reason=%q", ok, reason)
	}

	// 3. Enabled with valid FastModel & FastUpstreamURL: routes low-complexity request cleanly.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		Enabled:         boolPtr(true),
		FastModel:       stringPtr("gpt-4o-mini"),
		FastUpstreamURL: stringPtr("https://fast.example.com/v1"),
		MaxPromptTokens: intPtr(1200),
		SkipIfToolsUsed: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	fm, fu, reason, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", simpleOpenAI, 120)
	if !ok || fm != "gpt-4o-mini" || fu != "https://fast.example.com/v1" || reason != "low_complexity" {
		t.Fatalf("expected low-complexity fast-tier hit, got (%q, %q, %q, %v)", fm, fu, reason, ok)
	}
	if hdr := formatTierRoutedHeader("gpt-4o", fm); hdr != "gpt-4o->gpt-4o-mini" || !isPrintableASCII(hdr) {
		t.Fatalf("unexpected tier header: %q", hdr)
	}

	// Verify candidate override preserves fallback chain and never sets compiler key.
	origCands := []resolvedUpstreamCandidate{{URL: "https://api.openai.com/v1", APIKey: "sk-route", Role: "primary"}}
	routedCands := applyFastTierCandidateOverride(origCands, fm, fu)
	if len(routedCands) != 2 || routedCands[0].URL != "https://fast.example.com/v1" || routedCands[0].ModelRewrite != "gpt-4o-mini" || routedCands[0].APIKey != "" || routedCands[1].Role != "fallback" {
		t.Fatalf("unexpected fast-tier candidates: %+v", routedCands)
	}
	if origCands[0].ModelRewrite != "" || origCands[0].Role != "primary" {
		t.Fatal("applyFastTierCandidateOverride mutated caller slice")
	}

	// 4. Reject if already fast model.
	if _, _, reason, ok := evaluateFastTierRouting(nil, "openai", "GPT-4O-MINI", simpleOpenAI, 120); ok || reason != "already_fast_model" {
		t.Fatalf("expected already_fast_model rejection, got ok=%v reason=%q", ok, reason)
	}

	// 5. Reject if origTokens > MaxPromptTokens.
	if _, _, reason, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", simpleOpenAI, 1201); ok || reason != "exceeds_max_prompt_tokens" {
		t.Fatalf("expected exceeds_max_prompt_tokens rejection, got ok=%v reason=%q", ok, reason)
	}

	// 6. Reject if tools used in history or tool_choice forces a tool (across protocols).
	toolCases := []struct {
		name    string
		proto   string
		payload map[string]any
	}{
		{
			name:  "openai_tool_history",
			proto: "openai",
			payload: map[string]any{
				"messages": []any{
					map[string]any{"role": "user", "content": "Check git"},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c1", "content": "clean"},
				},
			},
		},
		{
			name:  "openai_forced_tool_choice",
			proto: "openai",
			payload: map[string]any{
				"tool_choice": "required",
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			},
		},
		{
			name:  "anthropic_tool_use_history",
			proto: "anthropic",
			payload: map[string]any{
				"messages": []any{
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Read"}}},
				},
			},
		},
		{
			name:  "anthropic_forced_tool_choice",
			proto: "anthropic",
			payload: map[string]any{
				"tool_choice": map[string]any{"type": "any"},
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			},
		},
		{
			name:  "responses_function_call_output",
			proto: "responses",
			payload: map[string]any{
				"input": []any{
					map[string]any{"type": "function_call_output", "call_id": "fc1", "output": "ok"},
				},
			},
		},
		{
			name:  "gemini_function_call",
			proto: "gemini",
			payload: map[string]any{
				"contents": []any{
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "ls"}}}},
				},
			},
		},
		{
			name:  "gemini_forced_tool_config",
			proto: "gemini",
			payload: map[string]any{
				"toolConfig": map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}},
				"contents":   []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			},
		},
	}
	for _, tc := range toolCases {
		if _, _, reason, ok := evaluateFastTierRouting(nil, tc.proto, "claude-sonnet-4", tc.payload, 100); ok || reason != "tools_active" {
			t.Fatalf("%s: expected tools_active rejection, got ok=%v reason=%q", tc.name, ok, reason)
		}
	}

	// Turn-1 with tools[] defined + tool_choice="auto" and NO tool calls in history IS eligible.
	turn1WithTools := map[string]any{
		"model":       "claude-sonnet-4",
		"tool_choice": "auto",
		"tools":       []any{map[string]any{"name": "Read", "description": "Read file"}},
		"messages":    []any{map[string]any{"role": "user", "content": "What does HTTP 429 mean?"}},
	}
	if _, _, _, ok := evaluateFastTierRouting(nil, "anthropic", "claude-sonnet-4", turn1WithTools, 180); !ok {
		t.Fatal("expected turn-1 simple question with unused tool definitions to be eligible for fast tier")
	}

	// 7. Reject code diffs, multi-file edits, long stack traces, and deep reasoning.
	complexCases := []struct {
		name       string
		payload    map[string]any
		wantReason string
	}{
		{
			name: "git_diff",
			payload: map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "Review this:\ndiff --git a/main.go b/main.go\n@@ -1,2 +1,2 @@\n-old\n+new"}},
			},
			wantReason: "code_diff_detected",
		},
		{
			name: "multi_file_fences",
			payload: map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "```go\na\n```\n```go\nb\n```\n```go\nc\n```"}},
			},
			wantReason: "multi_file_edit",
		},
		{
			name: "long_stack_trace",
			payload: map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "Crash:\n  File \"a.py\", line 10, in f1\n  File \"b.py\", line 20, in f2\n  File \"c.py\", line 30, in f3\n  File \"d.py\", line 40, in f4\nRuntimeError: boom"}},
			},
			wantReason: "long_stack_trace",
		},
		{
			name: "deep_thinking_enabled",
			payload: map[string]any{
				"thinking": map[string]any{"type": "enabled", "budget_tokens": 4096},
				"messages": []any{map[string]any{"role": "user", "content": "Prove Fermat's theorem"}},
			},
			wantReason: "deep_reasoning_requested",
		},
	}
	for _, cc := range complexCases {
		if _, _, reason, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", cc.payload, 200); ok || reason != cc.wantReason {
			t.Fatalf("%s: expected rejection %q, got ok=%v reason=%q", cc.name, cc.wantReason, ok, reason)
		}
	}

	// 8. Self-loop protection on FastUpstreamURL via isProxySelfTarget.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		FastUpstreamURL: stringPtr("http://127.0.0.1:8080/v1"),
	}); err != nil {
		t.Fatal(err)
	}
	selfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/v1/chat/completions", nil)
	selfReq.Host = "127.0.0.1:8080"
	if _, _, reason, ok := evaluateFastTierRouting(selfReq, "openai", "gpt-4o", simpleOpenAI, 100); ok || reason != "fast_upstream_self_loop" {
		t.Fatalf("expected fast_upstream_self_loop rejection, got ok=%v reason=%q", ok, reason)
	}

	// 9. SkipIfToolsUsed=false allows routing even when tool history exists.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		FastUpstreamURL: stringPtr(""),
		SkipIfToolsUsed: boolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := evaluateFastTierRouting(nil, "openai", "gpt-4o", toolCases[0].payload, 100); !ok {
		t.Fatal("expected fast tier to allow tool history when SkipIfToolsUsed=false")
	}

	// 10. Gemini path-safety guard rejects traversal / invalid segment fast_model while allowing valid Gemini IDs.
	if _, _, err := updateGuardrailAndTierConfig(nil, &tierRoutingConfigPatch{
		FastModel: stringPtr("../evil-path"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, reason, ok := evaluateFastTierRouting(nil, "gemini", "gemini-2.5-pro", simpleOpenAI, 100); ok || reason != "invalid_gemini_fast_model" {
		t.Fatalf("expected invalid_gemini_fast_model rejection, got ok=%v reason=%q", ok, reason)
	}
}

func TestAPIGuardrailsAuthValidationAndHealthSummary(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	const tok = "guardrails-api-secret-42"
	t.Setenv("BABEL_AUTH_TOKEN", tok)

	// 1. Auth gate: missing or wrong token -> 401.
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/guardrails", nil)
	recUnauth := httptest.NewRecorder()
	handleAPIGuardrails(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth token, got %d", recUnauth.Code)
	}

	// 2. Method gate: PUT -> 405.
	reqPut := httptest.NewRequest(http.MethodPut, "/api/guardrails", nil)
	reqPut.Header.Set("X-Babel-Auth-Token", tok)
	recPut := httptest.NewRecorder()
	handleAPIGuardrails(recPut, reqPut)
	if recPut.Code != http.StatusMethodNotAllowed || recPut.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("expected 405 with Allow: GET, POST, got code=%d allow=%q", recPut.Code, recPut.Header().Get("Allow"))
	}

	// 3. GET returns defaults with non-null recent_alerts [].
	reqGet := httptest.NewRequest(http.MethodGet, "/api/guardrails", nil)
	reqGet.Header.Set("Authorization", "Bearer "+tok)
	recGet := httptest.NewRecorder()
	handleAPIGuardrails(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/guardrails failed: code=%d body=%s", recGet.Code, recGet.Body.String())
	}
	if !strings.Contains(recGet.Body.String(), `"recent_alerts":[]`) {
		t.Fatalf("expected non-null empty recent_alerts array, got: %s", recGet.Body.String())
	}

	// 4. POST validation rejects invalid bounds, SSRF URLs, unknown fields, and unknown actions.
	invalidBodies := []string{
		`{}`,
		`{"action":"drop_tables"}`,
		`{"unknown_field":true}`,
		`{"guardrails":{"loop_threshold":1}}`,
		`{"guardrails":{"loop_threshold":21}}`,
		`{"guardrails":{"loop_window_seconds":10}}`,
		`{"guardrails":{"loop_window_seconds":9999}}`,
		`{"guardrails":{"hourly_budget_usd":-1}}`,
		`{"guardrails":{"daily_budget_usd":-0.5}}`,
		`{"tier_routing":{"max_prompt_tokens":50}}`,
		`{"tier_routing":{"max_prompt_tokens":99999}}`,
		`{"tier_routing":{"fast_upstream_url":"http://169.254.169.254/latest/meta-data"}}`,
		`{"tier_routing":{"fast_upstream_url":"http://remote-insecure.example.com/v1"}}`,
		`{"tier_routing":{"fast_model":"bad\nmodel"}}`,
	}
	for _, body := range invalidBodies {
		req := httptest.NewRequest(http.MethodPost, "/api/guardrails", strings.NewReader(body))
		req.Header.Set("X-Babel-Auth-Token", tok)
		rec := httptest.NewRecorder()
		handleAPIGuardrails(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for body %s, got %d (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// 5. Valid POST updates both sections and explicitly serializes skip_if_tools_used: false.
	validBody := `{
		"guardrails": {
			"loop_detection_enabled": true,
			"loop_threshold": 2,
			"loop_window_seconds": 120,
			"loop_hard_stop": false,
			"hourly_budget_usd": 5.5,
			"daily_budget_usd": 50
		},
		"tier_routing": {
			"enabled": true,
			"fast_model": "deepseek-chat",
			"fast_upstream_url": "https://api.deepseek.com/v1",
			"max_prompt_tokens": 1500,
			"skip_if_tools_used": false
		}
	}`
	reqPost := httptest.NewRequest(http.MethodPost, "/api/guardrails", strings.NewReader(validBody))
	reqPost.Header.Set("X-Babel-Auth-Token", tok)
	recPost := httptest.NewRecorder()
	handleAPIGuardrails(recPost, reqPost)
	if recPost.Code != http.StatusOK {
		t.Fatalf("valid POST failed: code=%d body=%s", recPost.Code, recPost.Body.String())
	}
	if !strings.Contains(recPost.Body.String(), `"skip_if_tools_used":false`) {
		t.Fatalf("expected explicit skip_if_tools_used:false in response JSON: %s", recPost.Body.String())
	}

	// 6. Trigger an alert and verify /healthz summary fields + reset_alerts action.
	failPayload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "run"},
			map[string]any{"role": "tool", "name": "bash", "content": "panic: nil pointer dereference"},
		},
	}
	_ = evaluateLoopGuard("openai", "gpt-4o", failPayload)
	_ = evaluateLoopGuard("openai", "gpt-4o", failPayload)

	healthMap := make(map[string]any)
	applyGuardrailHealthSummary(healthMap)
	if healthMap["guardrail_alerts_total"] != int64(1) {
		t.Fatalf("expected guardrail_alerts_total=1 in /healthz, got %#v", healthMap["guardrail_alerts_total"])
	}
	if healthMap["tier_routing_enabled"] != true {
		t.Fatalf("expected tier_routing_enabled=true in /healthz, got %#v", healthMap["tier_routing_enabled"])
	}
	latest, ok := healthMap["latest_guardrail_alert"].(*GuardrailAlert)
	if !ok || latest == nil || latest.Kind != guardAlertKindLoop {
		t.Fatalf("expected latest_guardrail_alert in /healthz, got %#v", healthMap["latest_guardrail_alert"])
	}

	// POST reset_alerts clears alerts while preserving saved config.
	reqReset := httptest.NewRequest(http.MethodPost, "/api/guardrails", strings.NewReader(`{"action":"reset_alerts"}`))
	reqReset.Header.Set("X-Babel-Auth-Token", tok)
	recReset := httptest.NewRecorder()
	handleAPIGuardrails(recReset, reqReset)
	if recReset.Code != http.StatusOK {
		t.Fatalf("reset_alerts failed: code=%d body=%s", recReset.Code, recReset.Body.String())
	}
	var afterReset GuardrailStatusResponse
	if err := json.Unmarshal(recReset.Body.Bytes(), &afterReset); err != nil {
		t.Fatal(err)
	}
	if afterReset.AlertsTotal != 0 || len(afterReset.RecentAlerts) != 0 {
		t.Fatalf("expected alerts cleared, got total=%d len=%d", afterReset.AlertsTotal, len(afterReset.RecentAlerts))
	}
	if afterReset.Guardrails.HourlyBudgetUSD != 5.5 || !afterReset.TierRouting.Enabled || afterReset.TierRouting.FastModel != "deepseek-chat" {
		t.Fatalf("reset_alerts should preserve saved config, got %+v / %+v", afterReset.Guardrails, afterReset.TierRouting)
	}
	sumAfter := snapshotGuardrailHealthSummary()
	if sumAfter.GuardrailAlertsTotal != 0 || sumAfter.LatestGuardrailAlert != nil {
		t.Fatalf("expected cleared health summary after reset_alerts, got %+v", sumAfter)
	}
}

func TestGuardrailConcurrencyRace(t *testing.T) {
	isolateProxyState(t)
	resetProxyGuardrailsState()
	t.Cleanup(resetProxyGuardrailsState)

	if _, _, err := updateGuardrailAndTierConfig(
		&guardrailConfigPatch{
			LoopThreshold:   intPtr(3),
			HourlyBudgetUSD: float64Ptr(0.5),
		},
		&tierRoutingConfigPatch{
			Enabled:   boolPtr(true),
			FastModel: stringPtr("gpt-4o-mini"),
		},
	); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := map[string]any{
				"model": "gpt-4o",
				"messages": []any{
					map[string]any{"role": "user", "content": fmt.Sprintf("worker-%d", id%4)},
					map[string]any{"role": "tool", "name": "bash", "content": "Error: build failed\nexit status 1"},
				},
			}
			simple := map[string]any{
				"model":    "gpt-4o",
				"messages": []any{map[string]any{"role": "user", "content": "hello"}},
			}
			for i := 0; i < 20; i++ {
				_ = evaluateRequestGuardrails("openai", "gpt-4o", payload)
				_, _, _, _ = evaluateFastTierRouting(nil, "openai", "gpt-4o", simple, 50)
				_ = snapshotGuardrailHealthSummary()
				if i%7 == 0 {
					req := httptest.NewRequest(http.MethodGet, "/api/guardrails", nil)
					rec := httptest.NewRecorder()
					handleAPIGuardrails(rec, req)
				}
				if i == 10 && id%3 == 0 {
					req := httptest.NewRequest(http.MethodPost, "/api/guardrails", bytes.NewBufferString(`{"action":"reset_alerts"}`))
					rec := httptest.NewRecorder()
					handleAPIGuardrails(rec, req)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestProxyGuardrailsAndFastTierEndToEnd(t *testing.T) {
	isolateProxyState(t)

	var seenModels []string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m, _ := body["model"].(string)
		mu.Lock()
		seenModels = append(seenModels, m)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"` + m + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":32,"completion_tokens":4,"total_tokens":36}}`))
	}))
	defer upstream.Close()
	t.Setenv("BABEL_UPSTREAM_URL", upstream.URL)

	// 1. Configure loop threshold=2 (warn-only) + opt-in fast-tier routing to gpt-4o-mini.
	if _, _, err := updateGuardrailAndTierConfig(
		&guardrailConfigPatch{
			LoopDetectionEnabled: boolPtr(true),
			LoopThreshold:        intPtr(2),
			LoopHardStop:         boolPtr(false),
		},
		&tierRoutingConfigPatch{
			Enabled:   boolPtr(true),
			FastModel: stringPtr("gpt-4o-mini"),
		},
	); err != nil {
		t.Fatal(err)
	}

	// 2. Simple short prompt -> fast-tier routed to gpt-4o-mini with X-Babel-Tier-Routed header & ProxyLog.TierRouted.
	simpleBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"What is 2+2?"}]}`
	reqSimple := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(simpleBody))
	reqSimple.Header.Set("Authorization", "Bearer user-key")
	recSimple := httptest.NewRecorder()
	openAIProxyHandler(recSimple, reqSimple)
	if recSimple.Code != http.StatusOK {
		t.Fatalf("simple request status=%d body=%s", recSimple.Code, recSimple.Body.String())
	}
	if got := recSimple.Header().Get("X-Babel-Tier-Routed"); got != "gpt-4o->gpt-4o-mini" {
		t.Fatalf("expected X-Babel-Tier-Routed=gpt-4o->gpt-4o-mini, got %q", got)
	}
	mu.Lock()
	if len(seenModels) != 1 || seenModels[0] != "gpt-4o-mini" {
		mu.Unlock()
		t.Fatalf("expected upstream model gpt-4o-mini, got %v", seenModels)
	}
	mu.Unlock()

	// 3. Repeated identical tool failure (2x) -> warn-only X-Babel-Guard-Alert (still HTTP 200, NOT fast-tier because tools active).
	loopBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"fix tests"},{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","name":"bash","content":"FAIL: TestAuth\nexit status 1"}]}`
	for attempt := 1; attempt <= 2; attempt++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(loopBody))
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d status=%d body=%s", attempt, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Babel-Tier-Routed") != "" {
			t.Fatalf("tool-active request should not fast-tier route, got %q", rec.Header().Get("X-Babel-Tier-Routed"))
		}
		if attempt == 2 && !strings.Contains(rec.Header().Get("X-Babel-Guard-Alert"), "loop_detected") {
			t.Fatalf("expected X-Babel-Guard-Alert on 2nd failure, got %q", rec.Header().Get("X-Babel-Guard-Alert"))
		}
	}

	// 4. Enable opt-in loop_hard_stop -> 3rd identical failure returns HTTP 429 WITHOUT hitting upstream!
	if _, _, err := updateGuardrailAndTierConfig(&guardrailConfigPatch{LoopHardStop: boolPtr(true)}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	beforeBlockHits := len(seenModels)
	mu.Unlock()
	reqBlock := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(loopBody))
	reqBlock.Header.Set("Authorization", "Bearer user-key")
	recBlock := httptest.NewRecorder()
	openAIProxyHandler(recBlock, reqBlock)
	if recBlock.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on hard stop, got %d (%s)", recBlock.Code, recBlock.Body.String())
	}
	if recBlock.Header().Get("X-Babel-Status") != "guardrail_blocked" {
		t.Fatalf("expected X-Babel-Status=guardrail_blocked, got %q", recBlock.Header().Get("X-Babel-Status"))
	}
	if !strings.Contains(recBlock.Header().Get("X-Babel-Guard-Alert"), "severity=blocked") {
		t.Fatalf("expected blocked X-Babel-Guard-Alert, got %q", recBlock.Header().Get("X-Babel-Guard-Alert"))
	}
	mu.Lock()
	afterBlockHits := len(seenModels)
	mu.Unlock()
	if afterBlockHits != beforeBlockHits {
		t.Fatalf("hard-stopped request must not hit upstream (before=%d after=%d)", beforeBlockHits, afterBlockHits)
	}

	// 5. Verify ProxyLogs captured both TierRouted and GuardAlert cleanly.
	logsMutex.RLock()
	var sawTier, sawGuard bool
	for _, entry := range proxyLogs {
		if entry.TierRouted == "gpt-4o->gpt-4o-mini" {
			sawTier = true
		}
		if strings.Contains(entry.GuardAlert, "loop_detected") {
			sawGuard = true
		}
	}
	logsMutex.RUnlock()
	if !sawTier || !sawGuard {
		t.Fatalf("expected ProxyLogs with TierRouted & GuardAlert, got sawTier=%v sawGuard=%v", sawTier, sawGuard)
	}
}
