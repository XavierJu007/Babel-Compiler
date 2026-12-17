package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ==================== 1. Partial Failure Rollback (Claude & Gemini) ====================

func TestS9InstallPartialFailureRollback(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX directory permission rollback test requires non-root Unix")
	}

	t.Run("claude_restores_existing_settings_on_mcp_write_failure", func(t *testing.T) {
		home := t.TempDir()
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0700); err != nil {
			t.Fatal(err)
		}
		settingsPath := filepath.Join(claudeDir, "settings.json")
		origSettings := []byte("{\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://relay.example.com\"\n  },\n  \"theme\": \"dark\"\n}\n")
		if err := os.WriteFile(settingsPath, origSettings, 0640); err != nil {
			t.Fatal(err)
		}
		mcpPath := filepath.Join(home, ".claude.json")
		if err := os.WriteFile(mcpPath, []byte(`{"existing": true}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		// Make $HOME read-only so writing ~/.claude.json temp file fails while ~/.claude/settings.json succeeds.
		if err := os.Chmod(home, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(home, 0700) })

		ctx := installContext{
			HomeDir:   home,
			ServeAddr: "127.0.0.1:8080",
			BabelBin:  "/usr/local/bin/babel",
			Env:       func(string) string { return "" },
		}
		tgt := &claudeTarget{}
		_, err := tgt.Install(ctx, installOpts{Proxy: true, MCP: true})
		if err == nil {
			t.Fatal("expected claudeTarget.Install to fail when $HOME is unwritable")
		}
		got, readErr := os.ReadFile(settingsPath)
		if readErr != nil {
			t.Fatalf("read settings.json after rollback: %v", readErr)
		}
		if !bytes.Equal(got, origSettings) {
			t.Fatalf("settings.json was not rolled back!\ngot:\n%s\nwant:\n%s", string(got), string(origSettings))
		}
		info, statErr := os.Stat(settingsPath)
		if statErr != nil {
			t.Fatalf("stat settings.json: %v", statErr)
		}
		if info.Mode().Perm() != 0640 {
			t.Fatalf("settings.json mode = %04o; want 0640", info.Mode().Perm())
		}
	})

	t.Run("claude_removes_newly_created_settings_on_mcp_write_failure", func(t *testing.T) {
		home := t.TempDir()
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(home, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(home, 0700) })

		ctx := installContext{
			HomeDir:   home,
			ServeAddr: "127.0.0.1:8080",
			BabelBin:  "/usr/local/bin/babel",
			Env:       func(string) string { return "" },
		}
		_, err := (&claudeTarget{}).Install(ctx, installOpts{Proxy: true, MCP: true})
		if err == nil {
			t.Fatal("expected error when writing .claude.json fails")
		}
		settingsPath := filepath.Join(claudeDir, "settings.json")
		if _, statErr := os.Stat(settingsPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected newly created settings.json to be removed on rollback, statErr=%v", statErr)
		}
	})

	t.Run("gemini_restores_existing_env_on_settings_write_failure", func(t *testing.T) {
		home := t.TempDir()
		envDir := filepath.Join(home, "envdir")
		lockedDir := filepath.Join(home, "locked")
		if err := os.MkdirAll(envDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(lockedDir, 0700); err != nil {
			t.Fatal(err)
		}
		envPath := filepath.Join(envDir, ".env")
		origEnv := []byte("GOOGLE_GEMINI_BASE_URL=https://gemini-relay.example.com\nOTHER=1\n")
		if err := os.WriteFile(envPath, origEnv, 0640); err != nil {
			t.Fatal(err)
		}
		settingsPath := filepath.Join(lockedDir, "settings.json")
		if err := os.WriteFile(settingsPath, []byte(`{"existing": true}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedDir, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0700) })

		prior := &targetInstallState{
			TargetID: "gemini",
			ManagedPaths: map[string]string{
				"env":      envPath,
				"settings": settingsPath,
			},
			PreviousValues:  map[string]string{},
			PreviousExisted: map[string]bool{},
		}
		ctx := installContext{
			HomeDir:   home,
			ServeAddr: "127.0.0.1:8080",
			BabelBin:  "/usr/local/bin/babel",
			Env:       func(string) string { return "" },
		}
		_, err := (&geminiTarget{}).Install(ctx, installOpts{Proxy: true, MCP: true, PriorState: prior})
		if err == nil {
			t.Fatal("expected geminiTarget.Install to fail when settings.json dir is unwritable")
		}
		got, readErr := os.ReadFile(envPath)
		if readErr != nil {
			t.Fatalf("read .env after rollback: %v", readErr)
		}
		if !bytes.Equal(got, origEnv) {
			t.Fatalf("gemini .env was not rolled back!\ngot:\n%s\nwant:\n%s", string(got), string(origEnv))
		}
		info, statErr := os.Stat(envPath)
		if statErr != nil {
			t.Fatalf("stat .env: %v", statErr)
		}
		if info.Mode().Perm() != 0640 {
			t.Fatalf("gemini .env mode = %04o; want 0640", info.Mode().Perm())
		}
	})
}

// ==================== 2. UTF-8 BOM Handling Across Install Targets ====================

func TestS9InstallUTF8BOMHandling(t *testing.T) {
	home := t.TempDir()
	ctx := installContext{
		HomeDir:   home,
		ServeAddr: "127.0.0.1:8080",
		BabelBin:  "/usr/local/bin/babel",
		Env:       func(string) string { return "" },
	}

	// 1. Codex config.toml with UTF-8 BOM: no duplicate openai_base_url, relay backed up & restored.
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(codexDir, "config.toml")
	origCodex := utf8BOM + "openai_base_url = \"https://relay.example.com/v1\"\nmodel = \"o3\"\n"
	if err := os.WriteFile(codexPath, []byte(origCodex), 0600); err != nil {
		t.Fatal(err)
	}
	codex := &codexTarget{}
	res1, err := codex.Install(ctx, installOpts{Proxy: true, MCP: true})
	if err != nil {
		t.Fatalf("codex BOM install failed: %v", err)
	}
	if len(res1.BackedUp) != 1 || res1.BackedUp[0].URL != "https://relay.example.com/v1" {
		t.Fatalf("codex BOM install failed to back up relay: %+v", res1.BackedUp)
	}
	afterCodex, _ := os.ReadFile(codexPath)
	if count := strings.Count(string(afterCodex), "openai_base_url"); count != 1 {
		t.Fatalf("expected exactly 1 openai_base_url key, got %d:\n%s", count, string(afterCodex))
	}
	// Re-install is idempotent.
	res2, err := codex.Install(ctx, installOpts{Proxy: true, MCP: true, PriorState: res1.NewState})
	if err != nil {
		t.Fatalf("codex BOM reinstall failed: %v", err)
	}
	afterCodex2, _ := os.ReadFile(codexPath)
	if !bytes.Equal(afterCodex, afterCodex2) {
		t.Fatalf("codex BOM reinstall not idempotent:\nfirst:\n%s\nsecond:\n%s", string(afterCodex), string(afterCodex2))
	}
	// Uninstall restores original content.
	if _, err := codex.Uninstall(ctx, uninstallOpts{PriorState: res2.NewState}); err != nil {
		t.Fatalf("codex BOM uninstall failed: %v", err)
	}
	restoredCodex, _ := os.ReadFile(codexPath)
	if string(restoredCodex) != origCodex {
		t.Fatalf("codex BOM uninstall mismatch:\ngot:  %q\nwant: %q", string(restoredCodex), origCodex)
	}

	// 2. Claude settings.json + .claude.json with UTF-8 BOM.
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(utf8BOM+`{"env":{"ANTHROPIC_BASE_URL":"https://anth-relay.example.com"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(utf8BOM+`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cRes, err := (&claudeTarget{}).Install(ctx, installOpts{Proxy: true, MCP: true})
	if err != nil {
		t.Fatalf("claude BOM install failed: %v", err)
	}
	if len(cRes.BackedUp) != 1 || cRes.BackedUp[0].URL != "https://anth-relay.example.com" {
		t.Fatalf("claude BOM install failed to back up relay: %+v", cRes.BackedUp)
	}

	// 3. Gemini .env + settings.json with UTF-8 BOM.
	geminiDir := filepath.Join(home, ".gemini")
	if err := os.MkdirAll(geminiDir, 0700); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(geminiDir, ".env")
	origGemEnv := utf8BOM + "GOOGLE_GEMINI_BASE_URL=https://gem-relay.example.com\n"
	if err := os.WriteFile(envPath, []byte(origGemEnv), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geminiDir, "settings.json"), []byte(utf8BOM+`{"theme":"light"}`), 0600); err != nil {
		t.Fatal(err)
	}
	gRes, err := (&geminiTarget{}).Install(ctx, installOpts{Proxy: true, MCP: true})
	if err != nil {
		t.Fatalf("gemini BOM install failed: %v", err)
	}
	if len(gRes.BackedUp) != 1 || gRes.BackedUp[0].URL != "https://gem-relay.example.com" {
		t.Fatalf("gemini BOM install failed to back up relay: %+v", gRes.BackedUp)
	}
	afterGemEnv, _ := os.ReadFile(envPath)
	if count := strings.Count(string(afterGemEnv), "GOOGLE_GEMINI_BASE_URL"); count != 1 {
		t.Fatalf("gemini BOM .env duplicated key (%d):\n%s", count, string(afterGemEnv))
	}
	if _, err := (&geminiTarget{}).Uninstall(ctx, uninstallOpts{PriorState: gRes.NewState}); err != nil {
		t.Fatalf("gemini BOM uninstall failed: %v", err)
	}
	restoredGemEnv, _ := os.ReadFile(envPath)
	if string(restoredGemEnv) != origGemEnv {
		t.Fatalf("gemini BOM .env restore mismatch:\ngot:  %q\nwant: %q", string(restoredGemEnv), origGemEnv)
	}

	// 4. OpenCode opencode.jsonc with UTF-8 BOM and comments.
	ocDir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(ocDir, 0700); err != nil {
		t.Fatal(err)
	}
	ocPath := filepath.Join(ocDir, "opencode.jsonc")
	origOC := utf8BOM + "{\n  // keep comment\n  \"provider\": {\n    \"openai\": {\n      \"options\": {\n        \"baseURL\": \"https://oc-relay.example.com/v1\",\n      },\n    },\n  },\n}\n"
	if err := os.WriteFile(ocPath, []byte(origOC), 0600); err != nil {
		t.Fatal(err)
	}
	ocRes, err := (&opencodeTarget{}).Install(ctx, installOpts{Proxy: true, MCP: true})
	if err != nil {
		t.Fatalf("opencode BOM install failed: %v", err)
	}
	if len(ocRes.BackedUp) != 1 || ocRes.BackedUp[0].URL != "https://oc-relay.example.com/v1" {
		t.Fatalf("opencode BOM install failed to back up relay: %+v", ocRes.BackedUp)
	}
	afterOC, _ := os.ReadFile(ocPath)
	if !strings.Contains(string(afterOC), "// keep comment") {
		t.Fatalf("opencode BOM install dropped comment:\n%s", string(afterOC))
	}
	if _, err := (&opencodeTarget{}).Uninstall(ctx, uninstallOpts{PriorState: ocRes.NewState}); err != nil {
		t.Fatalf("opencode BOM uninstall failed: %v", err)
	}
	restoredOC, _ := os.ReadFile(ocPath)
	if !strings.Contains(string(restoredOC), "https://oc-relay.example.com/v1") {
		t.Fatalf("opencode BOM uninstall did not restore relay:\n%s", string(restoredOC))
	}
}

// ==================== 3. /dev/null TTY Misdetection & FORCE_COLOR=0 ====================

func TestS9DevNullNotTerminalAndForceColorZero(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()

	if isTerminalFile(devNull) {
		t.Fatalf("isTerminalFile(%s) = true; want false", os.DevNull)
	}
	if isTerminalReader(devNull) {
		t.Fatalf("isTerminalReader(%s) = true; want false", os.DevNull)
	}
	if isTerminalWriter(devNull) {
		t.Fatalf("isTerminalWriter(%s) = true; want false", os.DevNull)
	}

	setCLIColorMode("")
	t.Cleanup(func() { setCLIColorMode("") })
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	for _, offVal := range []string{"0", "false", "FALSE", " False "} {
		t.Setenv("FORCE_COLOR", offVal)
		if resolveColorEnabled(false) {
			t.Fatalf("FORCE_COLOR=%q enabled color on non-TTY", offVal)
		}
		if resolveColorEnabled(true) {
			t.Fatalf("FORCE_COLOR=%q enabled color on TTY", offVal)
		}
	}
	t.Setenv("FORCE_COLOR", "1")
	if !resolveColorEnabled(false) {
		t.Fatal("FORCE_COLOR=1 should enable color on non-TTY")
	}
}

// ==================== 4. Corrupt Config Surfaces Errors ====================

func TestS9CorruptConfigSurfacesErrors(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "corrupt_config.json")
	if err := os.WriteFile(cfgPath, []byte("{corrupt json!!!"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("BABEL_NO_UPDATE_CHECK", "1")

	// 1. babel doctor --json
	var out, errBuf bytes.Buffer
	code := runCLI([]string{"--config", cfgPath, "--lang", "en", "doctor", "--json"}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit from doctor on corrupt config; out=%s", out.String())
	}
	var doc doctorReport
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("doctor --json invalid JSON: %v\nout=%s", err, out.String())
	}
	if doc.OK {
		t.Fatalf("expected doctor OK=false on corrupt config: %+v", doc)
	}
	foundConfigFail := false
	for _, c := range doc.Checks {
		if c.Name == "config" && c.Status == "fail" && c.Detail != "" {
			foundConfigFail = true
		}
	}
	if !foundConfigFail {
		t.Fatalf("expected config: fail with parse error detail in doctor report: %+v", doc.Checks)
	}

	// 2. babel config show --json
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--config", cfgPath, "--lang", "en", "config", "show", "--json"}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit from config show on corrupt config; out=%s", out.String())
	}
	var errJSON map[string]any
	if err := json.Unmarshal(out.Bytes(), &errJSON); err != nil {
		t.Fatalf("config show --json invalid JSON: %v\nout=%s", err, out.String())
	}
	if strings.TrimSpace(fmt.Sprint(errJSON["error"])) == "" {
		t.Fatalf("config show --json missing error field: %v", errJSON)
	}

	// 3. babel config profiles --json
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--config", cfgPath, "--lang", "en", "config", "profiles", "--json"}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit from config profiles on corrupt config; out=%s", out.String())
	}
	errJSON = nil
	if err := json.Unmarshal(out.Bytes(), &errJSON); err != nil {
		t.Fatalf("config profiles --json invalid JSON: %v\nout=%s", err, out.String())
	}
	if strings.TrimSpace(fmt.Sprint(errJSON["error"])) == "" {
		t.Fatalf("config profiles --json missing error field: %v", errJSON)
	}

	// 4. babel status --json & human babel status
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--config", cfgPath, "--lang", "en", "status", "--json"}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit from status --json on corrupt config; out=%s", out.String())
	}
	var statusDoc map[string]any
	if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
		t.Fatalf("status --json invalid JSON: %v\nout=%s", err, out.String())
	}
	if strings.TrimSpace(fmt.Sprint(statusDoc["error"])) == "" {
		t.Fatalf("status --json missing top-level error: %v", statusDoc)
	}
	cfgObj, _ := statusDoc["config"].(map[string]any)
	if cfgObj == nil || strings.TrimSpace(fmt.Sprint(cfgObj["error"])) == "" {
		t.Fatalf("status --json missing config.error: %v", statusDoc)
	}
	if _, hasFake := cfgObj["active_profile"]; hasFake {
		t.Fatalf("status --json should not fabricate active_profile on corrupt config: %v", cfgObj)
	}

	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--config", cfgPath, "--lang", "en", "status"}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit from status on corrupt config")
	}
	if strings.Contains(out.String(), "(loaded)") {
		t.Fatalf("human status falsely reported (loaded) on corrupt config:\n%s", out.String())
	}
}

// ==================== 5. Windows Service Installer enableHint ====================

func TestS9WindowsServiceEnableHintPowerShellNative(t *testing.T) {
	home := `C:\Users\O'Brien Alice $HOME %TEMP%`
	spec, err := buildServiceSpec(serviceSpecOptions{
		OSName:     "windows",
		HomeDir:    home,
		BinPath:    `C:\Tools\babel.exe`,
		ListenAddr: "127.0.0.1:8080",
	})
	if err != nil {
		t.Fatalf("buildServiceSpec windows: %v", err)
	}
	if strings.Contains(spec.enableHint, "schtasks /Create") {
		t.Fatalf("windows enableHint still uses broken schtasks /Create: %s", spec.enableHint)
	}
	for _, want := range []string{
		"Register-ScheduledTask",
		"New-ScheduledTaskAction",
		"New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME",
		"O''Brien Alice $HOME %TEMP%",
	} {
		if !strings.Contains(spec.enableHint, want) {
			t.Fatalf("windows enableHint missing %q:\n%s", want, spec.enableHint)
		}
	}
}

// ==================== 6. MCP JSON-RPC 2.0 Invalid Request Conformance ====================

func TestS9MCPJSONRPC20InvalidRequests(t *testing.T) {
	invalidCases := []struct {
		name     string
		line     string
		wantCode int
	}{
		{"empty_object", `{}`, -32600},
		{"unknown_fields_only", `{"foo":"bar"}`, -32600},
		{"json_null", `null`, -32600},
		{"wrong_version_no_id", `{"jsonrpc":"1.0","method":"notifications/initialized"}`, -32600},
		{"number_primitive", `123`, -32600},
		{"string_primitive", `"str"`, -32600},
		{"empty_batch", `[]`, -32600},
		{"batch_array", `[{"jsonrpc":"2.0","id":2,"method":"ping"}]`, -32600},
		{"missing_method_no_id", `{"jsonrpc":"2.0"}`, -32600},
		{"non_string_method", `{"jsonrpc":"2.0","method":123}`, -32600},
		{"syntax_error", `{"jsonrpc":"2.0","id":1,`, -32700},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			resp := handleMCPLine([]byte(tc.line), "", "local")
			if resp == nil {
				t.Fatalf("expected error response (%d) for %s, got nil", tc.wantCode, tc.line)
			}
			if resp.Error == nil || resp.Error.Code != tc.wantCode {
				t.Fatalf("for %s got error %+v, want code %d", tc.line, resp.Error, tc.wantCode)
			}
			if string(resp.ID) != "null" {
				t.Fatalf("for %s got id=%s, want null", tc.line, string(resp.ID))
			}
			if strings.Contains(resp.Error.Message, "mcpJSONRPCRequest") {
				t.Fatalf("error message leaked Go struct name: %s", resp.Error.Message)
			}
		})
	}

	// Valid notification still emits no response.
	if resp := handleMCPLine([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), "", "local"); resp != nil {
		t.Fatalf("valid notification should return nil, got %+v", resp)
	}
	// Valid ping still succeeds.
	if resp := handleMCPLine([]byte(`{"jsonrpc":"2.0","id":42,"method":"ping"}`), "", "local"); resp == nil || resp.Error != nil {
		t.Fatalf("valid ping failed: %+v", resp)
	}
}

// ==================== 7. CLI --json Error Contract & Flag Forwarding ====================

func TestS9CLIJSONErrorContractAndFlagForwarding(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "babel_config.json")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)

	errCmds := [][]string{
		{"--config", cfgPath, "config", "set", "--preset", "bogus", "--json"},
		{"--config", cfgPath, "config", "set", "--upstream-openai", "http://169.254.169.254/v1", "--json"},
		{"--config", cfgPath, "config", "set", "--reasoning-effort", "bogus", "--json"},
		{"--config", cfgPath, "config", "set", "--audit-profile", "missing-prof", "--json"},
		{"--config", cfgPath, "config", "set", "--json"},
	}
	for _, args := range errCmds {
		var out, errBuf bytes.Buffer
		code := runCLI(args, strings.NewReader(""), false, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit for %v; out=%s err=%s", args, out.String(), errBuf.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("invalid JSON stdout for %v: %v\nstdout=%q\nstderr=%q", args, err, out.String(), errBuf.String())
		}
		if strings.TrimSpace(fmt.Sprint(doc["error"])) == "" {
			t.Fatalf("missing error field for %v: %v", args, doc)
		}
	}

	// Leading -* flags forwarded in `babel config --json` and `babel cache --json`.
	for _, args := range [][]string{
		{"--config", cfgPath, "config", "--json"},
		{"--config", cfgPath, "cache", "--json"},
	} {
		var out, errBuf bytes.Buffer
		code := runCLI(args, strings.NewReader(""), false, &out, &errBuf)
		if code != 0 {
			t.Fatalf("expected exit 0 for %v, got %d stderr=%s", args, code, errBuf.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("invalid JSON stdout for %v: %v\nstdout=%q", args, err, out.String())
		}
	}
}

// ==================== 8. babel wrap Edge Cases ====================

func TestS9WrapEdgeCases(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// (a) Scheme normalization works for both probe and listenPref.
	if got := normalizeWrapServeAddr("http://127.0.0.1:18991/"); got != "127.0.0.1:18991" {
		t.Fatalf("normalizeWrapServeAddr(http) = %q", got)
	}
	if got := normalizeWrapServeAddr("HTTPS://127.0.0.1:18991"); got != "127.0.0.1:18991" {
		t.Fatalf("normalizeWrapServeAddr(https) = %q", got)
	}

	// (a) Offline wrap with `-serve http://127.0.0.1:<freePort>` binds ephemeral proxy cleanly.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := ln.Addr().String()
	_ = ln.Close()

	if runtime.GOOS != "windows" {
		var out, errBuf bytes.Buffer
		code := runCLIWrap([]string{"-q", "-serve", "http://" + freeAddr, "--", "/bin/sh", "-c", "printf '%s' \"$BABEL_PROXY_URL\""}, strings.NewReader(""), &out, &errBuf)
		if code != 0 {
			t.Fatalf("offline wrap with http:// -serve failed: code=%d stderr=%s", code, errBuf.String())
		}
		if out.String() != "http://"+freeAddr {
			t.Fatalf("BABEL_PROXY_URL = %q; want http://%s", out.String(), freeAddr)
		}
	}

	// (b) Mixed-case No_Proxy preserved when merging loopback exclusions.
	childEnv := buildWrapChildEnv([]string{
		"HTTP_PROXY=http://corp.proxy:8080",
		"No_Proxy=corp.internal,.example.org",
	}, "http://127.0.0.1:8080")
	envMap := make(map[string]string)
	for _, entry := range childEnv {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = v
		}
	}
	if !strings.Contains(envMap["NO_PROXY"], "corp.internal") || !strings.Contains(envMap["NO_PROXY"], "127.0.0.1") {
		t.Fatalf("NO_PROXY dropped mixed-case No_Proxy entries: %q", envMap["NO_PROXY"])
	}
	if runtime.GOOS != "windows" {
		if !strings.Contains(envMap["no_proxy"], "corp.internal") || !strings.Contains(envMap["no_proxy"], "127.0.0.1") {
			t.Fatalf("no_proxy dropped mixed-case No_Proxy entries: %q", envMap["no_proxy"])
		}
	}

	// (c) Dead BABEL_SERVE_ADDR loopback URL is recognized as stale Babel proxy and not self-wired.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln2.Addr().String()
	_ = ln2.Close()

	envLookup := func(k string) string {
		switch k {
		case "BABEL_SERVE_ADDR":
			return "http://" + deadAddr
		case "OPENAI_BASE_URL":
			return "http://" + deadAddr + "/v1"
		default:
			return ""
		}
	}
	targetServe := normalizeWrapServeAddr(envLookup("BABEL_SERVE_ADDR"))
	derived := deriveWrapUpstreams(Profile{}, map[string]bool{}, envLookup, func(raw string) bool {
		return isBabelWrapLoopbackEnvURL(raw, targetServe)
	})
	if _, wired := derived["openai"]; wired {
		t.Fatalf("expected stale BABEL_SERVE_ADDR loopback OPENAI_BASE_URL to be excluded, got %v", derived)
	}
}

// ==================== 9. install.sh POSIX Trap, Quoting & Relative Symlink ====================

func TestS9InstallShPOSIXTrapQuotingAndRelativeSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer test runs on Unix")
	}
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	installSh := filepath.Join(repoRoot, "install.sh")

	// 1. Syntax check across sh, bash --posix, and dash (if installed).
	for _, spec := range [][]string{
		{"sh", "-n", installSh},
		{"bash", "--posix", "-n", installSh},
	} {
		if out, err := exec.Command(spec[0], spec[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v syntax check failed: %v\n%s", spec, err, string(out))
		}
	}
	if _, err := os.Stat("/bin/dash"); err == nil {
		if out, err := exec.Command("/bin/dash", "-n", installSh).CombinedOutput(); err != nil {
			t.Fatalf("/bin/dash -n failed: %v\n%s", err, string(out))
		}
	}

	// Build a minimal valid tar.gz archive with a stub `babel` script.
	var osTag, archTag string
	switch runtime.GOOS {
	case "darwin":
		osTag = "macos"
	case "linux":
		osTag = "linux"
	default:
		t.Skip("unsupported OS for live install.sh run")
	}
	switch runtime.GOARCH {
	case "arm64", "amd64":
		archTag = runtime.GOARCH
	default:
		t.Skip("unsupported arch for live install.sh run")
	}
	const ver = "v2.3.0"
	assetName := fmt.Sprintf("babel_%s_%s_%s.tar.gz", ver, osTag, archTag)

	var tarBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gzw)
	stubScript := []byte("#!/bin/sh\necho 'Babel v2.3.0 (test)'\n")
	if err := tw.WriteHeader(&tar.Header{Name: "babel", Mode: 0755, Size: int64(len(stubScript))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(stubScript); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes := tarBuf.Bytes()
	sum := sha256.Sum256(archiveBytes)
	sumsBody := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/" + ver + "/" + assetName:
			_, _ = w.Write(archiveBytes)
		case "/releases/download/" + ver + "/SHA256SUMS":
			_, _ = w.Write([]byte(sumsBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 2. Test tricky BIN_DIR with single quote, double quote, and $VAR.
	tmp := t.TempDir()
	trickyDir := filepath.Join(tmp, `O'Brien "dir" $VAR`)
	cmd := exec.Command("sh", installSh, "--version", ver, "--bin-dir", trickyDir, "--no-color")
	cmd.Env = append(os.Environ(),
		"BABEL_DOWNLOAD_BASE="+srv.URL,
		"SHELL=/bin/zsh",
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("install.sh with tricky BIN_DIR failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}

	// Extract the printed `printf ... >> ~/.zshrc` line and verify sh -n & literal PATH roundtrip.
	var addCmdLine string
	for _, line := range strings.Split(stderr.String(), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "printf ") && strings.Contains(trimmed, ">> ~/.zshrc") {
			addCmdLine = trimmed
			break
		}
	}
	if addCmdLine == "" {
		t.Fatalf("expected quoted printf PATH hint in stderr:\n%s", stderr.String())
	}
	if out, err := exec.Command("sh", "-n", "-c", addCmdLine).CombinedOutput(); err != nil {
		t.Fatalf("printed PATH hint failed sh -n: %v\ncmd=%s\nout=%s", err, addCmdLine, string(out))
	}
	// Evaluate the hint into a temp profile and source it with VAR=INJECTED.
	fakeRC := filepath.Join(tmp, "fake_rc")
	evalScript := strings.Replace(addCmdLine, "~/.zshrc", quotePOSIXShellSingle(fakeRC), 1)
	if out, err := exec.Command("sh", "-eu", "-c", evalScript).CombinedOutput(); err != nil {
		t.Fatalf("evaluating PATH hint failed: %v\nout=%s", err, string(out))
	}
	checkCmd := exec.Command("sh", "-eu", "-c", fmt.Sprintf(`VAR=INJECTED; PATH=/usr/bin; . %s; printf '%%s' "$PATH"`, quotePOSIXShellSingle(fakeRC)))
	gotPath, err := checkCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sourcing generated rc failed: %v\nout=%s", err, string(gotPath))
	}
	wantPath := trickyDir + ":/usr/bin"
	if string(gotPath) != wantPath {
		t.Fatalf("sourced PATH = %q; want %q", string(gotPath), wantPath)
	}

	// 3. Relative symlink in earlier PATH dir pointing to installed binary must NOT trigger shadow warning.
	base2 := t.TempDir()
	realBinDir := filepath.Join(base2, "real")
	earlyDir := filepath.Join(base2, "early")
	if err := os.MkdirAll(realBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(earlyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "real", "babel"), filepath.Join(earlyDir, "babel")); err != nil {
		t.Fatal(err)
	}
	cmd2 := exec.Command("sh", installSh, "--version", ver, "--bin-dir", realBinDir, "--no-color")
	cmd2.Env = append(os.Environ(),
		"BABEL_DOWNLOAD_BASE="+srv.URL,
		"PATH="+earlyDir+":/usr/bin:/bin:/usr/sbin:/sbin",
	)
	stdout.Reset()
	stderr.Reset()
	cmd2.Stdout = &stdout
	cmd2.Stderr = &stderr
	if err := cmd2.Run(); err != nil {
		t.Fatalf("install.sh relative symlink run failed: %v\nstderr=%s", err, stderr.String())
	}
	if strings.Contains(stderr.String(), "shadows") {
		t.Fatalf("false-positive shadow warning for relative symlink pointing to same binary:\n%s", stderr.String())
	}

	// 4. Verify dash/POSIX SIGTERM trap exits 143 promptly instead of continuing.
	if _, err := os.Stat("/bin/dash"); err == nil {
		stopSlow := make(chan struct{})
		reqSeen := make(chan struct{}, 1)
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case reqSeen <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-stopSlow:
			case <-time.After(5 * time.Second):
			}
		}))
		defer func() {
			close(stopSlow)
			slowSrv.Close()
		}()
		trapCmd := exec.Command("/bin/dash", installSh, "--version", ver, "--bin-dir", filepath.Join(t.TempDir(), "bin"))
		trapCmd.Env = append(os.Environ(), "BABEL_DOWNLOAD_BASE="+slowSrv.URL)
		if err := trapCmd.Start(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-reqSeen:
		case <-time.After(2 * time.Second):
		}
		_ = trapCmd.Process.Signal(syscall.SIGTERM)
		waitErr := trapCmd.Wait()
		if waitErr == nil {
			t.Fatal("expected /bin/dash install.sh to exit non-zero on SIGTERM")
		}
	}
}

// ==================== 10. install.ps1 Portability Guards ====================

func TestS9InstallPs1PortabilityGuards(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatalf("read install.ps1: %v", err)
	}
	src := string(raw)

	// (a) Drive root preservation via Trim-TrailingPathSep.
	for _, want := range []string{
		"function Trim-TrailingPathSep",
		"^[A-Za-z]:$",
		"$InstallDir = Trim-TrailingPathSep -PathValue $InstallDir",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("install.ps1 missing drive-root preservation guard %q", want)
		}
	}
	if strings.Contains(src, "$InstallDir = $InstallDir.TrimEnd") {
		t.Fatal("install.ps1 still trims $InstallDir with raw TrimEnd")
	}

	// (b) WebException handler checks ResponseUri.AbsoluteUri before Headers['Location'].
	respIdx := strings.Index(src, "respObj.ResponseUri.AbsoluteUri")
	locIdx := strings.Index(src, "respObj.Headers['Location']")
	if respIdx < 0 || locIdx < 0 || respIdx > locIdx {
		t.Fatalf("install.ps1 WebException handler must check ResponseUri.AbsoluteUri before Headers['Location'] (respIdx=%d locIdx=%d)", respIdx, locIdx)
	}

	// (c) HKCU Environment Path read/write preserves REG_EXPAND_SZ via .NET RegistryKey.
	for _, want := range []string{
		"RegistryValueOptions]::DoNotExpandEnvironmentNames",
		"RegistryValueKind]::ExpandString",
		"Get-RawUserPath",
		"Set-RawUserPath",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("install.ps1 missing REG_EXPAND_SZ registry helper %q", want)
		}
	}
	if strings.Contains(src, "[Environment]::SetEnvironmentVariable('Path'") {
		t.Fatal("install.ps1 still uses SetEnvironmentVariable for User Path (downgrades REG_EXPAND_SZ)")
	}
}

// ==================== 11. Schema Clobber, Quoting & --lang en Leaks ====================

func TestS9SchemaClobberQuotingAndEnglishNoLeaks(t *testing.T) {
	isolateProxyState(t)

	// 1. ensureNestedMap rejects non-object existing values instead of clobbering user data.
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	badSettings := []byte(`{"env": "bad"}` + "\n")
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(settingsPath, badSettings, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := installContext{
		HomeDir:   home,
		ServeAddr: "127.0.0.1:8080",
		BabelBin:  "/usr/local/bin/babel",
		Env:       func(string) string { return "" },
	}
	if _, err := (&claudeTarget{}).Install(ctx, installOpts{Proxy: true}); err == nil {
		t.Fatal("expected error when settings.json has non-object \"env\"")
	}
	after, _ := os.ReadFile(settingsPath)
	if !bytes.Equal(after, badSettings) {
		t.Fatalf("settings.json was clobbered on schema error:\n%s", string(after))
	}

	// Cursor non-object mcpServers.
	cursorDir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte(`{"mcpServers": ["bad"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&cursorTarget{}).Install(ctx, installOpts{MCP: true}); err == nil {
		t.Fatal("expected error when cursor mcp.json has non-object \"mcpServers\"")
	}

	// 2. Shell target `source` note properly quotes paths containing spaces and single quotes.
	spaceHome := filepath.Join(t.TempDir(), "Alice O'Brien")
	if err := os.MkdirAll(spaceHome, 0700); err != nil {
		t.Fatal(err)
	}
	shellRes, err := (&shellTarget{}).Install(installContext{
		HomeDir:   spaceHome,
		ServeAddr: "127.0.0.1:8080",
		Env:       func(k string) string { if k == "SHELL" { return "/bin/zsh" }; return "" },
	}, installOpts{Proxy: true})
	if err != nil {
		t.Fatalf("shellTarget install failed: %v", err)
	}
	wantQuotedRC := quotePOSIXShellSingle(filepath.Join(spaceHome, ".zshrc"))
	if len(shellRes.Notes) == 0 || !strings.Contains(shellRes.Notes[0], "source "+wantQuotedRC) {
		t.Fatalf("shellTarget note missing quoted source path %q: %v", wantQuotedRC, shellRes.Notes)
	}

	// 3. --lang en has zero Chinese leaks in cli_tools.go errors and legacy compile metrics.
	prevLang := string(currentCLILocaleOverride())
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale(prevLang) })

	// (a) -glob no matches
	var out, errBuf bytes.Buffer
	outDir := filepath.Join(t.TempDir(), "out")
	code := runCLI([]string{"--lang", "en", "-glob", filepath.Join(t.TempDir(), "none-*.md"), "-out-dir", outDir}, strings.NewReader(""), false, &out, &errBuf)
	if code == 0 {
		t.Fatal("expected non-zero exit for unmatched -glob")
	}
	if containsHanRune(out.String() + errBuf.String()) {
		t.Fatalf("-glob unmatched leaked Chinese under --lang en:\n%s\n%s", out.String(), errBuf.String())
	}

	// (b) legacy single compile metrics
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--lang", "en", "-strategy", "local_fast", "{\n  \"alpha\": 1,\n  \"beta\": 2\n}"}, strings.NewReader(""), false, &out, &errBuf)
	if code != 0 {
		t.Fatalf("legacy local_fast compile failed: code=%d stderr=%s", code, errBuf.String())
	}
	if containsHanRune(out.String() + errBuf.String()) {
		t.Fatalf("legacy compile metrics leaked Chinese under --lang en:\nstdout=%s\nstderr=%s", out.String(), errBuf.String())
	}

	// (c) legacy batch compile summary
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a.json"), []byte("{\n  \"a\": 1,\n  \"b\": 2\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = runCLI([]string{"--lang", "en", "-glob", filepath.Join(srcDir, "*.json"), "-out-dir", outDir, "-strategy", "local_fast"}, strings.NewReader(""), false, &out, &errBuf)
	if code != 0 {
		t.Fatalf("batch local_fast compile failed: code=%d stderr=%s", code, errBuf.String())
	}
	if containsHanRune(out.String() + errBuf.String()) {
		t.Fatalf("batch compile summary leaked Chinese under --lang en:\nstdout=%s\nstderr=%s", out.String(), errBuf.String())
	}

	// (d) Direct cli_tools.go error helpers under --lang en.
	if _, err := expandCLIGlob(""); err == nil || containsHanRune(err.Error()) {
		t.Fatalf("expandCLIGlob empty error leaked Chinese or nil: %v", err)
	}
	if _, err := resolveContainedOutputPath(outDir, "../escape.txt"); err == nil || containsHanRune(err.Error()) {
		t.Fatalf("resolveContainedOutputPath error leaked Chinese or nil: %v", err)
	}
	if _, err := readBoundedRegularFile(srcDir, 1024); err == nil || containsHanRune(err.Error()) {
		t.Fatalf("readBoundedRegularFile dir error leaked Chinese or nil: %v", err)
	}
}
