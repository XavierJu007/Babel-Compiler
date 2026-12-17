package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func isolateInitTestEnv(t *testing.T) (string, string) {
	t.Helper()
	home := isolateInstallTestEnv(t)
	cfgPath := filepath.Join(home, ".babel_config.json")
	t.Setenv("BABEL_CONFIG", cfgPath)
	// Disable live Ollama probe by default so tests never depend on host Ollama.
	origOllama := ollamaTagsEndpoint
	ollamaTagsEndpoint = ""
	t.Cleanup(func() { ollamaTagsEndpoint = origOllama })
	return home, cfgPath
}

func TestInitYesZeroConfigLocalOnlyDefaults(t *testing.T) {
	home, cfgPath := isolateInitTestEnv(t)
	// Create a fake Claude dir so init reports detected agents.
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{}`)

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{"--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("babel init --yes failed (code %d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	var rep initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal init json: %v\n%s", err, out.String())
	}
	if !rep.OK {
		t.Fatalf("expected ok=true")
	}
	if rep.StrategyPreset != StrategyPresetLocalOnly {
		t.Fatalf("StrategyPreset = %q, want local_only", rep.StrategyPreset)
	}
	if rep.Upstreams.Anthropic != officialAnthropicUpstream ||
		rep.Upstreams.OpenAI != officialOpenAIUpstream ||
		rep.Upstreams.Gemini != officialGeminiUpstream {
		t.Fatalf("unexpected default upstreams: %+v", rep.Upstreams)
	}
	if len(rep.DetectedAgents) != 1 || rep.DetectedAgents[0].ID != "claude" {
		t.Fatalf("expected claude detected, got %+v", rep.DetectedAgents)
	}

	// Verify file exists with 0600 permissions on Unix and matches saved profile.
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat saved config: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("config file mode = %04o, want 0600", info.Mode().Perm())
	}
	cfg := loadConfig()
	prof := getActiveProfile(cfg, "")
	if prof.StrategyPreset != StrategyPresetLocalOnly {
		t.Fatalf("persisted StrategyPreset = %q, want local_only", prof.StrategyPreset)
	}
	if prof.UpstreamOpenAI != officialOpenAIUpstream {
		t.Fatalf("persisted UpstreamOpenAI = %q, want %q", prof.UpstreamOpenAI, officialOpenAIUpstream)
	}
}

func TestInitPreservesRelaysAndIgnoresLoopbackSelfLoops(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	// Anthropic is a real relay, while OpenAI and Gemini point to loopback Babel!
	t.Setenv("ANTHROPIC_BASE_URL", "https://my-anthropic-relay.example.com")
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:8080/v1")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "http://localhost:8080")

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{"--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("babel init failed: %s %s", out.String(), errBuf.String())
	}

	var rep initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.Upstreams.Anthropic != "https://my-anthropic-relay.example.com" {
		t.Fatalf("expected Anthropic relay preserved, got %q", rep.Upstreams.Anthropic)
	}
	if rep.Upstreams.OpenAI != officialOpenAIUpstream {
		t.Fatalf("expected loopback OPENAI_BASE_URL ignored -> official default, got %q", rep.Upstreams.OpenAI)
	}
	if rep.Upstreams.Gemini != officialGeminiUpstream {
		t.Fatalf("expected loopback GOOGLE_GEMINI_BASE_URL ignored -> official default, got %q", rep.Upstreams.Gemini)
	}
	if len(rep.Upstreams.IgnoredLoopback) != 2 {
		t.Fatalf("expected 2 ignored loopback env vars, got %+v", rep.Upstreams.IgnoredLoopback)
	}

	// Re-running init when explicit --upstream-openai points to --serve must fail closed!
	out.Reset()
	errBuf.Reset()
	code = runInitCommand([]string{"--yes", "--serve", "127.0.0.1:8080", "--upstream-openai", "http://127.0.0.1:8080/v1"}, strings.NewReader(""), &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected self-loop --upstream-openai to be rejected")
	}
}

func TestInitBalancedConfigPersistenceAndKeyMasking(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	secret := "sk-super-secret-plaintext-key-987654321"

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{
		"--yes",
		"--compiler-url", "https://api.deepseek.com/chat/completions",
		"--compiler-model", "deepseek-chat",
		"--compiler-key", secret,
		"--skip-probe",
	}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("babel init balanced failed: stdout=%s stderr=%s", out.String(), errBuf.String())
	}
	// Plaintext API key must NEVER appear in stdout or stderr!
	if strings.Contains(out.String(), secret) || strings.Contains(errBuf.String(), secret) {
		t.Fatalf("plaintext API key leaked to output!\nstdout=%s\nstderr=%s", out.String(), errBuf.String())
	}

	cfg := loadConfig()
	prof := getActiveProfile(cfg, "")
	if prof.StrategyPreset != StrategyPresetBalanced {
		t.Fatalf("StrategyPreset = %q, want balanced", prof.StrategyPreset)
	}
	if prof.Model != "deepseek-chat" || !prof.DisableThinking {
		t.Fatalf("expected deepseek-chat with DisableThinking=true, got model=%q disable_thinking=%v", prof.Model, prof.DisableThinking)
	}
	if prof.APIKey != secret {
		t.Fatalf("expected key persisted in 0600 config file")
	}

	// Also verify env:VAR_NAME ref + JSON output never leaks resolved secret value.
	t.Setenv("DEEPSEEK_API_KEY", "sk-env-secret-should-never-appear")
	out.Reset()
	errBuf.Reset()
	code = runInitCommand([]string{
		"--yes",
		"--compiler-url", "https://api.deepseek.com/chat/completions",
		"--compiler-model", "deepseek-chat",
		"--compiler-key", "env:DEEPSEEK_API_KEY",
		"--skip-probe",
		"--json",
	}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("babel init env key failed: %s %s", out.String(), errBuf.String())
	}
	if strings.Contains(out.String(), "sk-env-secret-should-never-appear") {
		t.Fatalf("env secret value leaked in JSON output: %s", out.String())
	}
	var rep initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.Compiler.APIKeyMasked != "env:DEEPSEEK_API_KEY" {
		t.Fatalf("APIKeyMasked = %q, want env:DEEPSEEK_API_KEY", rep.Compiler.APIKeyMasked)
	}
}

func TestInitProbeFailureStillSavesConfigAndOllamaDetection(t *testing.T) {
	_, cfgPath := isolateInitTestEnv(t)

	// Fake local Ollama server for /api/tags AND failing compiler endpoint.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:7b"},{"name":"llama3.2:3b"}]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
		}
	}))
	defer srv.Close()
	ollamaTagsEndpoint = srv.URL + "/api/tags"

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{
		"--yes",
		"--compiler-url", srv.URL + "/v1/chat/completions",
		"--compiler-model", "qwen2.5:7b",
		"--compiler-key", "bad-key",
		"--json",
	}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected init to succeed and save config even when probe fails (code %d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	var rep initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(rep.DetectedOllamaModels) != 2 || rep.DetectedOllamaModels[0] != "qwen2.5:7b" {
		t.Fatalf("expected Ollama models detected, got %+v", rep.DetectedOllamaModels)
	}
	if rep.Probe == nil || rep.Probe.OK {
		t.Fatalf("expected probe failure recorded, got %+v", rep.Probe)
	}
	if !pathExists(cfgPath) {
		t.Fatalf("config file was not saved after failed probe")
	}
	cfg := loadConfig()
	if getActiveProfile(cfg, "").StrategyPreset != StrategyPresetBalanced {
		t.Fatalf("expected balanced preset saved even on probe warning")
	}
}

func TestInitInteractivePromptsOllamaAndCustomUpstreams(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	var out, errBuf bytes.Buffer
	ui := newCLIUI(&out, &errBuf)
	choices := &initWizardChoices{
		AnthropicUpstream: officialAnthropicUpstream,
		OpenAIUpstream:    officialOpenAIUpstream,
		GeminiUpstream:    officialGeminiUpstream,
		Preset:            StrategyPresetLocalOnly,
	}
	// Answer: customize upstreams? yes -> custom anthropic -> keep openai -> keep gemini -> select option 4 (Ollama) -> accept model.
	input := strings.Join([]string{
		"y",
		"https://interactive-relay.example.com",
		"",
		"",
		"4",
		"",
	}, "\n") + "\n"

	runInitInteractivePrompts(bufio.NewReader(strings.NewReader(input)), &out, ui, choices, []string{"qwen2.5:7b"}, false, false)

	if choices.AnthropicUpstream != "https://interactive-relay.example.com" {
		t.Fatalf("interactive AnthropicUpstream = %q", choices.AnthropicUpstream)
	}
	if choices.OpenAIUpstream != officialOpenAIUpstream {
		t.Fatalf("interactive OpenAIUpstream = %q", choices.OpenAIUpstream)
	}
	if choices.Preset != StrategyPresetBalanced || choices.CompilerModel != "qwen2.5:7b" || choices.CompilerKey != "ollama" {
		t.Fatalf("unexpected interactive Ollama choices: %+v", choices)
	}
}

func TestInitRerunPreservesExistingConfigAndProbeSuccess(t *testing.T) {
	_, _ = isolateInitTestEnv(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"mock-mini","choices":[{"message":{"content":"pong"}}]}`))
	}))
	defer srv.Close()

	// First init with relay + compiler -> probe succeeds!
	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{
		"--yes",
		"--serve", "0.0.0.0:18080",
		"--upstream-anthropic", "https://saved-relay.example.com",
		"--compiler-url", srv.URL + "/v1/chat/completions",
		"--compiler-model", "mock-mini",
		"--compiler-key", "sk-test-local-key",
		"--json",
	}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("first init failed: %s %s", out.String(), errBuf.String())
	}
	var rep1 initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep1); err != nil {
		t.Fatalf("unmarshal rep1: %v", err)
	}
	if rep1.ServeAddr != "127.0.0.1:18080" {
		t.Fatalf("expected 0.0.0.0:18080 normalized to 127.0.0.1:18080, got %q", rep1.ServeAddr)
	}
	if rep1.Probe == nil || !rep1.Probe.OK || rep1.Probe.ProviderModel != "mock-mini" {
		t.Fatalf("expected successful probe, got %+v", rep1.Probe)
	}

	// Second init with --yes only (no flags) -> preserves saved relay and balanced preset!
	out.Reset()
	errBuf.Reset()
	code = runInitCommand([]string{"--yes", "--skip-probe", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("second init failed: %s %s", out.String(), errBuf.String())
	}
	var rep2 initCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep2); err != nil {
		t.Fatalf("unmarshal rep2: %v", err)
	}
	if rep2.Upstreams.Anthropic != "https://saved-relay.example.com" {
		t.Fatalf("second init lost saved Anthropic relay: %q", rep2.Upstreams.Anthropic)
	}
	if rep2.StrategyPreset != StrategyPresetBalanced {
		t.Fatalf("second init lost balanced preset when compiler already configured: %q", rep2.StrategyPreset)
	}

	// Invalid preset must fail cleanly.
	out.Reset()
	errBuf.Reset()
	if code := runInitCommand([]string{"--yes", "--preset", "invalid_preset"}, strings.NewReader(""), &out, &errBuf); code == 0 {
		t.Fatalf("expected invalid preset to fail")
	}
}

func TestInitRefusesToOverwriteMalformedConfig(t *testing.T) {
	_, cfgPath := isolateInitTestEnv(t)
	broken := `{"active_profile": "prod", "profiles": {`
	mustWriteTestFile(t, cfgPath, broken)

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{"--yes", "--skip-probe"}, strings.NewReader(""), &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected babel init to fail on malformed config, got code 0")
	}
	if got := mustReadTestFile(t, cfgPath); got != broken {
		t.Fatalf("malformed config was modified/clobbered:\ngot:  %q\nwant: %q", got, broken)
	}
}

func TestInitInteractivePromptsWarnsAndRepromptsOnInvalidSelection(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	t.Setenv("BABEL_LANG", "en")

	// 1. Invalid inputs "99" and "abc" warn and re-prompt; valid "2" then succeeds.
	var out, errBuf bytes.Buffer
	ui := newCLIUI(&out, &errBuf)
	choices := &initWizardChoices{
		AnthropicUpstream: officialAnthropicUpstream,
		OpenAIUpstream:    officialOpenAIUpstream,
		GeminiUpstream:    officialGeminiUpstream,
		Preset:            StrategyPresetLocalOnly,
	}
	input := strings.Join([]string{
		"n",
		"99",
		"abc",
		"2",
		"env:DEEPSEEK_API_KEY",
	}, "\n") + "\n"
	runInitInteractivePrompts(bufio.NewReader(strings.NewReader(input)), &out, ui, choices, nil, false, false)

	if !strings.Contains(out.String(), `Invalid selection "99"`) || !strings.Contains(out.String(), `Invalid selection "abc"`) {
		t.Fatalf("expected warnings for invalid menu selections, got:\n%s", out.String())
	}
	if choices.Preset != StrategyPresetBalanced || choices.CompilerModel != defaultDeepSeekCompilerModel || choices.CompilerKey != "env:DEEPSEEK_API_KEY" {
		t.Fatalf("expected re-prompt selection 2 (DeepSeek) to apply, got %+v", choices)
	}

	// 2. Invalid input followed immediately by EOF must warn and terminate cleanly on default.
	out.Reset()
	errBuf.Reset()
	choicesEOF := &initWizardChoices{
		AnthropicUpstream: officialAnthropicUpstream,
		OpenAIUpstream:    officialOpenAIUpstream,
		GeminiUpstream:    officialGeminiUpstream,
		Preset:            StrategyPresetLocalOnly,
	}
	runInitInteractivePrompts(bufio.NewReader(strings.NewReader("n\n99\n")), &out, newCLIUI(&out, &errBuf), choicesEOF, nil, false, false)
	if !strings.Contains(out.String(), `Invalid selection "99"`) {
		t.Fatalf("expected invalid selection warning before EOF fallback, got:\n%s", out.String())
	}
	if choicesEOF.Preset != StrategyPresetLocalOnly {
		t.Fatalf("expected EOF fallback to default local_only, got %+v", choicesEOF)
	}
}

func TestInitBalancedWithoutCompilerKeyAccurateSummary(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	t.Setenv("BABEL_LANG", "en")

	var out, errBuf bytes.Buffer
	code := runInitCommand([]string{"--yes", "--preset", "balanced"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("init --yes --preset balanced failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	text := out.String()
	if strings.Contains(text, "add a compiler model anytime for balanced") || strings.Contains(text, "zero-key <1ms local compaction") {
		t.Fatalf("balanced summary should not show local_only copy:\n%s", text)
	}
	if !strings.Contains(text, "Strategy preset [balanced]") || !strings.Contains(text, "no compiler API key configured") {
		t.Fatalf("expected accurate balanced-without-key warning summary, got:\n%s", text)
	}

	// Verify local_only still prints the zero-key summary cleanly.
	out.Reset()
	errBuf.Reset()
	code = runInitCommand([]string{"--yes", "--preset", "local_only"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("init --yes --preset local_only failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Strategy preset [local_only] (zero-key <1ms local compaction") {
		t.Fatalf("expected local_only zero-key summary, got:\n%s", out.String())
	}
}

func TestInitInteractiveMasksSavedSecretsAndPreservesOnEnter(t *testing.T) {
	_, _ = isolateInitTestEnv(t)
	t.Setenv("BABEL_LANG", "en")

	savedKey := "sk-saved-plaintext-secret-987654321"
	anthCredURL := "https://anthropic-relay.example.com/v1?api_key=anthquerysecret&tenant=acme"
	openaiCredURL := "https://openai-relay.example.com/v1?key=openaigquerysecret"
	geminiCredURL := "https://gemini-relay.example.com/v1beta?token=gemquerysecret"
	compilerCredURL := "https://compiler-relay.example.com/v1/chat/completions?api_key=compquerysecret"

	// Persist initial config with plaintext key and credential-bearing URLs (simulating re-run of `babel init`).
	var setupOut, setupErr bytes.Buffer
	code := runInitCommand([]string{
		"--yes",
		"--upstream-anthropic", anthCredURL,
		"--upstream-openai", openaiCredURL,
		"--upstream-gemini", geminiCredURL,
		"--compiler-url", compilerCredURL,
		"--compiler-model", "deepseek-chat",
		"--compiler-key", savedKey,
		"--skip-probe",
	}, strings.NewReader(""), &setupOut, &setupErr)
	if code != 0 {
		t.Fatalf("seed config via init --yes failed: stdout=%s stderr=%s", setupOut.String(), setupErr.String())
	}

	cfg := loadConfig()
	prof := getActiveProfile(cfg, "")

	for _, tc := range []struct {
		name         string
		menuChoice   string
		extraEnters  int
		wantCompURL  string
		checkCompURL bool
	}{
		{"deepseek_enter_preserves_key", "2", 1, defaultDeepSeekCompilerURL, false},
		{"openai_enter_preserves_key", "3", 1, defaultOpenAICompilerURL, false},
		{"custom_enter_preserves_url_and_key", "4", 3, compilerCredURL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choices := &initWizardChoices{
				AnthropicUpstream: prof.UpstreamAnthropic,
				OpenAIUpstream:    prof.UpstreamOpenAI,
				GeminiUpstream:    prof.UpstreamGemini,
				Preset:            prof.StrategyPreset,
				CompilerURL:       prof.BaseURL,
				CompilerModel:     prof.Model,
				CompilerKey:       prof.APIKey,
			}
			// Answer: customize upstreams = y, Enter x3 (keep all 3 upstreams), pick menuChoice, Enter for compiler prompts.
			lines := []string{"y", "", "", "", tc.menuChoice}
			for i := 0; i < tc.extraEnters; i++ {
				lines = append(lines, "")
			}
			input := strings.Join(lines, "\n") + "\n"

			var out, errBuf bytes.Buffer
			runInitInteractivePrompts(bufio.NewReader(strings.NewReader(input)), &out, newCLIUI(&out, &errBuf), choices, nil, false, false)

			promptText := out.String()
			for _, secret := range []string{
				savedKey,
				"anthquerysecret",
				"openaigquerysecret",
				"gemquerysecret",
				"compquerysecret",
			} {
				if strings.Contains(promptText, secret) {
					t.Fatalf("interactive prompt leaked secret %q!\noutput:\n%s", secret, promptText)
				}
			}
			if !strings.Contains(promptText, "["+maskKey(savedKey)+"]") {
				t.Fatalf("expected masked key hint [%s] in prompt output:\n%s", maskKey(savedKey), promptText)
			}
			if !strings.Contains(promptText, "[https://anthropic-relay.example.com/v1?tenant=acme]") {
				t.Fatalf("expected sanitized Anthropic URL default in prompt output:\n%s", promptText)
			}
			if tc.checkCompURL && !strings.Contains(promptText, "[https://compiler-relay.example.com/v1/chat/completions]") {
				t.Fatalf("expected sanitized custom compiler URL default in prompt output:\n%s", promptText)
			}

			// Pressing Enter must preserve the real underlying secrets & URLs unchanged.
			if choices.CompilerKey != savedKey {
				t.Fatalf("Enter failed to preserve real CompilerKey: got %q, want %q", choices.CompilerKey, savedKey)
			}
			if choices.AnthropicUpstream != anthCredURL {
				t.Fatalf("Enter failed to preserve real AnthropicUpstream: got %q", choices.AnthropicUpstream)
			}
			if choices.OpenAIUpstream != openaiCredURL {
				t.Fatalf("Enter failed to preserve real OpenAIUpstream: got %q", choices.OpenAIUpstream)
			}
			if choices.GeminiUpstream != geminiCredURL {
				t.Fatalf("Enter failed to preserve real GeminiUpstream: got %q", choices.GeminiUpstream)
			}
			if choices.CompilerURL != tc.wantCompURL {
				t.Fatalf("CompilerURL = %q, want %q", choices.CompilerURL, tc.wantCompURL)
			}
		})
	}

	// Also verify userinfo in a pre-existing URL default is never echoed in prompt brackets.
	t.Run("userinfo_url_masked_in_prompt", func(t *testing.T) {
		userinfoURL := "https://relayuser:userinfosecret@anthropic-relay.example.com/v1"
		choices := &initWizardChoices{
			AnthropicUpstream: userinfoURL,
			OpenAIUpstream:    officialOpenAIUpstream,
			GeminiUpstream:    officialGeminiUpstream,
			Preset:            StrategyPresetLocalOnly,
		}
		var out, errBuf bytes.Buffer
		runInitInteractivePrompts(bufio.NewReader(strings.NewReader("y\n\n\n\n1\n")), &out, newCLIUI(&out, &errBuf), choices, nil, false, false)
		if strings.Contains(out.String(), "userinfosecret") {
			t.Fatalf("interactive prompt leaked URL userinfo:\n%s", out.String())
		}
		if choices.AnthropicUpstream != userinfoURL {
			t.Fatalf("Enter failed to preserve AnthropicUpstream: got %q", choices.AnthropicUpstream)
		}
	})
}
