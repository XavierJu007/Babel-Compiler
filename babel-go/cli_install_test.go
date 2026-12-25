package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type installContractFixture struct {
	id                    string
	supportsProxy         bool
	supportsMCP           bool
	relayURL              string // pre-existing non-Babel relay URL (if proxy-supported)
	setupAbsent           func(t *testing.T, home string)
	setupPresentWithRelay func(t *testing.T, home string) (primaryPath string, siblingMarker string)
	setupFreshEmpty       func(t *testing.T, home string) (primaryPath string)
	verifyInstalled       func(t *testing.T, home, serveAddr string, expectProxy, expectMCP bool)
	verifyRestoredRelay   func(t *testing.T, home, expectedRelay, siblingMarker string)
	verifyRemovedAdded    func(t *testing.T, home string)
}

func isolateInstallTestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("GEMINI_CLI_HOME", "")
	t.Setenv("SHELL", "/bin/zsh")
	t.Setenv("BABEL_CONFIG", filepath.Join(home, ".babel_config.json"))
	t.Setenv("BABEL_SERVE_ADDR", "")
	t.Setenv("BABEL_LANG", "en")
	t.Setenv("NO_COLOR", "1")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")
	setConfigPathOverride("")
	t.Cleanup(func() {
		setConfigPathOverride("")
		configMutex.Lock()
		configCache.valid = false
		configMutex.Unlock()
	})
	return home
}

func buildInstallContractFixtures() []installContractFixture {
	return []installContractFixture{
		{
			id:            "claude",
			supportsProxy: true,
			supportsMCP:   true,
			relayURL:      "https://anthropic-relay.example.com",
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				settingsPath := filepath.Join(home, ".claude", "settings.json")
				mustWriteTestFile(t, settingsPath, `{
  "theme": "dark",
  "env": {
    "ANTHROPIC_BASE_URL": "https://anthropic-relay.example.com",
    "CUSTOM_SIBLING": "keep-me"
  }
}
`)
				mcpPath := filepath.Join(home, ".claude.json")
				mustWriteTestFile(t, mcpPath, `{
  "hasCompletedOnboarding": true,
  "mcpServers": {
    "existing": {
      "command": "existing-mcp",
      "args": []
    }
  }
}
`)
				return settingsPath, "keep-me"
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				settingsPath := filepath.Join(home, ".claude", "settings.json")
				mustWriteTestFile(t, settingsPath, "{\n  \"theme\": \"dark\"\n}\n")
				return settingsPath
			},
			verifyInstalled: func(t *testing.T, home, serveAddr string, expectProxy, expectMCP bool) {
				settingsPath := filepath.Join(home, ".claude", "settings.json")
				obj, _, err := readJSONObjectFile(settingsPath)
				if err != nil {
					t.Fatalf("read claude settings: %v", err)
				}
				if obj["theme"] != "dark" {
					t.Fatalf("claude sibling key lost: %#v", obj)
				}
				if expectProxy {
					envMap, _ := obj["env"].(map[string]any)
					if got := envMap["ANTHROPIC_BASE_URL"]; got != "http://"+serveAddr {
						t.Fatalf("claude ANTHROPIC_BASE_URL = %v, want http://%s", got, serveAddr)
					}
				}
				if expectMCP {
					mcpPath := filepath.Join(home, ".claude.json")
					mcpObj, _, err := readJSONObjectFile(mcpPath)
					if err != nil {
						t.Fatalf("read .claude.json: %v", err)
					}
					servers, _ := mcpObj["mcpServers"].(map[string]any)
					if _, ok := servers["babel"]; !ok {
						t.Fatalf("claude mcpServers.babel missing: %#v", servers)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, expectedRelay, siblingMarker string) {
				obj, _, err := readJSONObjectFile(filepath.Join(home, ".claude", "settings.json"))
				if err != nil {
					t.Fatalf("read claude settings: %v", err)
				}
				envMap, _ := obj["env"].(map[string]any)
				if got := envMap["ANTHROPIC_BASE_URL"]; got != expectedRelay {
					t.Fatalf("claude relay not restored: got %v, want %s", got, expectedRelay)
				}
				if got := envMap["CUSTOM_SIBLING"]; got != siblingMarker {
					t.Fatalf("claude sibling env lost: got %v", got)
				}
				mcpObj, _, err := readJSONObjectFile(filepath.Join(home, ".claude.json"))
				if err != nil {
					t.Fatalf("read .claude.json: %v", err)
				}
				servers, _ := mcpObj["mcpServers"].(map[string]any)
				if _, exists := servers["babel"]; exists {
					t.Fatalf("claude mcpServers.babel not removed")
				}
				if _, exists := servers["existing"]; !exists {
					t.Fatalf("claude sibling mcp server lost")
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				obj, _, err := readJSONObjectFile(filepath.Join(home, ".claude", "settings.json"))
				if err != nil {
					t.Fatalf("read claude settings: %v", err)
				}
				if _, hasEnv := obj["env"]; hasEnv {
					t.Fatalf("claude added env object was not pruned: %#v", obj)
				}
				if obj["theme"] != "dark" {
					t.Fatalf("claude sibling theme lost: %#v", obj)
				}
			},
		},
		{
			id:            "codex",
			supportsProxy: true,
			supportsMCP:   true,
			relayURL:      "https://openai-relay.example.com/v1",
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				cfgPath := filepath.Join(home, ".codex", "config.toml")
				mustWriteTestFile(t, cfgPath, `# User top comment
model = "o3"
openai_base_url = "https://openai-relay.example.com/v1" # relay comment

# Sibling MCP comment
[mcp_servers.other]
command = "other-mcp"
args = ["--stdio"]
`)
				return cfgPath, "# Sibling MCP comment"
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				cfgPath := filepath.Join(home, ".codex", "config.toml")
				mustWriteTestFile(t, cfgPath, "# Keep header comment\nmodel = \"o3\"\n\n[projects.\"/tmp/demo\"]\ntrust_level = \"trusted\"\n")
				return cfgPath
			},
			verifyInstalled: func(t *testing.T, home, serveAddr string, expectProxy, expectMCP bool) {
				raw := mustReadTestFile(t, filepath.Join(home, ".codex", "config.toml"))
				if expectProxy {
					got, ok := tomlGetString(raw, "", "openai_base_url")
					if !ok || got != "http://"+serveAddr+"/v1" {
						t.Fatalf("codex openai_base_url = %q (ok=%v), want http://%s/v1\n%s", got, ok, serveAddr, raw)
					}
				}
				if expectMCP {
					if !tomlHasSection(raw, "mcp_servers.babel") {
						t.Fatalf("codex [mcp_servers.babel] missing:\n%s", raw)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, expectedRelay, siblingMarker string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".codex", "config.toml"))
				got, ok := tomlGetString(raw, "", "openai_base_url")
				if !ok || got != expectedRelay {
					t.Fatalf("codex relay not restored: got %q (ok=%v), want %s\n%s", got, ok, expectedRelay, raw)
				}
				if !strings.Contains(raw, "# User top comment") || !strings.Contains(raw, "# relay comment") || !strings.Contains(raw, siblingMarker) {
					t.Fatalf("codex comments lost:\n%s", raw)
				}
				if tomlHasSection(raw, "mcp_servers.babel") {
					t.Fatalf("codex [mcp_servers.babel] not removed:\n%s", raw)
				}
				if !tomlHasSection(raw, "mcp_servers.other") {
					t.Fatalf("codex sibling table [mcp_servers.other] lost:\n%s", raw)
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".codex", "config.toml"))
				if _, ok := tomlGetString(raw, "", "openai_base_url"); ok {
					t.Fatalf("codex added openai_base_url was not removed:\n%s", raw)
				}
				if !strings.Contains(raw, "# Keep header comment") || !strings.Contains(raw, `model = "o3"`) || !strings.Contains(raw, `[projects."/tmp/demo"]`) {
					t.Fatalf("codex sibling content corrupted:\n%s", raw)
				}
			},
		},
		{
			id:            "gemini",
			supportsProxy: true,
			supportsMCP:   true,
			relayURL:      "https://gemini-relay.example.com",
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				envPath := filepath.Join(home, ".gemini", ".env")
				mustWriteTestFile(t, envPath, "# Gemini env comment\nGEMINI_MODEL=gemini-2.5-pro\nGOOGLE_GEMINI_BASE_URL=https://gemini-relay.example.com\n")
				settingsPath := filepath.Join(home, ".gemini", "settings.json")
				mustWriteTestFile(t, settingsPath, "{\n  \"theme\": \"GitHub\",\n  \"mcpServers\": {\n    \"sibling\": {\"command\": \"sib\"}\n  }\n}\n")
				return envPath, "GEMINI_MODEL=gemini-2.5-pro"
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				settingsPath := filepath.Join(home, ".gemini", "settings.json")
				mustWriteTestFile(t, settingsPath, "{\n  \"theme\": \"GitHub\"\n}\n")
				return settingsPath
			},
			verifyInstalled: func(t *testing.T, home, serveAddr string, expectProxy, expectMCP bool) {
				if expectProxy {
					envRaw := mustReadTestFile(t, filepath.Join(home, ".gemini", ".env"))
					got, ok := dotenvGet(envRaw, "GOOGLE_GEMINI_BASE_URL")
					if !ok || got != "http://"+serveAddr {
						t.Fatalf("gemini GOOGLE_GEMINI_BASE_URL = %q (ok=%v), want http://%s", got, ok, serveAddr)
					}
				}
				if expectMCP {
					obj, _, err := readJSONObjectFile(filepath.Join(home, ".gemini", "settings.json"))
					if err != nil {
						t.Fatalf("read gemini settings: %v", err)
					}
					servers, _ := obj["mcpServers"].(map[string]any)
					if _, ok := servers["babel"]; !ok {
						t.Fatalf("gemini mcpServers.babel missing: %#v", servers)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, expectedRelay, siblingMarker string) {
				envRaw := mustReadTestFile(t, filepath.Join(home, ".gemini", ".env"))
				got, ok := dotenvGet(envRaw, "GOOGLE_GEMINI_BASE_URL")
				if !ok || got != expectedRelay {
					t.Fatalf("gemini relay not restored: got %q, want %s\n%s", got, expectedRelay, envRaw)
				}
				if !strings.Contains(envRaw, siblingMarker) || !strings.Contains(envRaw, "# Gemini env comment") {
					t.Fatalf("gemini .env sibling/comment lost:\n%s", envRaw)
				}
				obj, _, err := readJSONObjectFile(filepath.Join(home, ".gemini", "settings.json"))
				if err != nil {
					t.Fatalf("read gemini settings: %v", err)
				}
				servers, _ := obj["mcpServers"].(map[string]any)
				if _, exists := servers["babel"]; exists {
					t.Fatalf("gemini mcpServers.babel not removed")
				}
				if _, exists := servers["sibling"]; !exists {
					t.Fatalf("gemini sibling mcp server lost")
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				if pathExists(filepath.Join(home, ".gemini", ".env")) {
					t.Fatalf("gemini newly created .env should be removed when empty on uninstall")
				}
				obj, _, err := readJSONObjectFile(filepath.Join(home, ".gemini", "settings.json"))
				if err != nil {
					t.Fatalf("read gemini settings: %v", err)
				}
				if obj["theme"] != "GitHub" {
					t.Fatalf("gemini sibling theme lost")
				}
			},
		},
		{
			id:            "opencode",
			supportsProxy: true,
			supportsMCP:   true,
			relayURL:      "https://opencode-openai-relay.example.com/v1",
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				cfgPath := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
				mustWriteTestFile(t, cfgPath, `{
  // Top-level OpenCode comment
  "theme": "tokyonight", /* inline block comment */
  "provider": {
    "openai": {
      "options": {
        // Keep this relay comment
        "baseURL": "https://opencode-openai-relay.example.com/v1", // trailing comment
        "timeout": 30000
      }
    }
  }
}
`)
				return cfgPath, "// Keep this relay comment"
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				cfgPath := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
				mustWriteTestFile(t, cfgPath, "{\n  // Keep my comment\n  \"theme\": \"tokyonight\" // theme comment\n}\n")
				return cfgPath
			},
			verifyInstalled: func(t *testing.T, home, serveAddr string, expectProxy, expectMCP bool) {
				raw := mustReadTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
				stripped, err := stripJSONC(raw)
				if err != nil || !json.Valid(stripped) {
					t.Fatalf("opencode jsonc invalid after install: err=%v\n%s", err, raw)
				}
				if expectProxy {
					gotOAI, okOAI, _ := jsoncGetString(raw, []string{"provider", "openai", "options", "baseURL"})
					if !okOAI || gotOAI != "http://"+serveAddr+"/v1" {
						t.Fatalf("opencode openai baseURL = %q (ok=%v)", gotOAI, okOAI)
					}
					gotAnth, okAnth, _ := jsoncGetString(raw, []string{"provider", "anthropic", "options", "baseURL"})
					if !okAnth || gotAnth != "http://"+serveAddr {
						t.Fatalf("opencode anthropic baseURL = %q (ok=%v)", gotAnth, okAnth)
					}
				}
				if expectMCP {
					ok, _ := jsoncHasPath(raw, []string{"mcp", "babel"})
					if !ok {
						t.Fatalf("opencode mcp.babel missing:\n%s", raw)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, expectedRelay, siblingMarker string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
				stripped, err := stripJSONC(raw)
				if err != nil || !json.Valid(stripped) {
					t.Fatalf("opencode jsonc invalid after uninstall: err=%v\n%s", err, raw)
				}
				gotOAI, okOAI, _ := jsoncGetString(raw, []string{"provider", "openai", "options", "baseURL"})
				if !okOAI || gotOAI != expectedRelay {
					t.Fatalf("opencode openai relay not restored: got %q, want %s\n%s", gotOAI, expectedRelay, raw)
				}
				if hasAnth, _ := jsoncHasPath(raw, []string{"provider", "anthropic"}); hasAnth {
					t.Fatalf("opencode added provider.anthropic should be pruned on uninstall:\n%s", raw)
				}
				if hasMCP, _ := jsoncHasPath(raw, []string{"mcp"}); hasMCP {
					t.Fatalf("opencode added mcp should be pruned on uninstall:\n%s", raw)
				}
				for _, keep := range []string{"// Top-level OpenCode comment", "/* inline block comment */", siblingMarker, "// trailing comment", `"timeout": 30000`} {
					if !strings.Contains(raw, keep) {
						t.Fatalf("opencode comment/sibling %q lost:\n%s", keep, raw)
					}
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"))
				if hasProv, _ := jsoncHasPath(raw, []string{"provider"}); hasProv {
					t.Fatalf("opencode added provider not pruned:\n%s", raw)
				}
				if !strings.Contains(raw, "// Keep my comment") || !strings.Contains(raw, "// theme comment") {
					t.Fatalf("opencode comments lost:\n%s", raw)
				}
			},
		},
		{
			id:            "shell",
			supportsProxy: true,
			supportsMCP:   false,
			relayURL:      "https://shell-relay.example.com",
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				rcPath := filepath.Join(home, ".zshrc")
				mustWriteTestFile(t, rcPath, "# Existing zshrc\nexport PATH=\"$HOME/.local/bin:$PATH\"\nexport ANTHROPIC_BASE_URL=\"https://shell-relay.example.com\"\n")
				return rcPath, `export PATH="$HOME/.local/bin:$PATH"`
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				rcPath := filepath.Join(home, ".zshrc")
				mustWriteTestFile(t, rcPath, "# My zshrc\nalias ll='ls -la'\n")
				return rcPath
			},
			verifyInstalled: func(t *testing.T, home, serveAddr string, expectProxy, _ bool) {
				raw := mustReadTestFile(t, filepath.Join(home, ".zshrc"))
				if expectProxy {
					if !strings.Contains(raw, shellProxyBlockStart) || !strings.Contains(raw, shellProxyBlockEnd) {
						t.Fatalf("shell marker block missing:\n%s", raw)
					}
					if !strings.Contains(raw, `export OPENAI_BASE_URL="http://`+serveAddr+`/v1"`) {
						t.Fatalf("shell OPENAI_BASE_URL missing:\n%s", raw)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, expectedRelay, siblingMarker string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".zshrc"))
				if strings.Contains(raw, shellProxyBlockStart) || strings.Contains(raw, shellProxyBlockEnd) {
					t.Fatalf("shell marker block not removed:\n%s", raw)
				}
				if !strings.Contains(raw, siblingMarker) || !strings.Contains(raw, expectedRelay) {
					t.Fatalf("shell existing lines lost:\n%s", raw)
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".zshrc"))
				if strings.Contains(raw, shellProxyBlockStart) {
					t.Fatalf("shell marker block still present:\n%s", raw)
				}
				if !strings.Contains(raw, "alias ll='ls -la'") {
					t.Fatalf("shell user alias lost:\n%s", raw)
				}
			},
		},
		{
			id:            "cursor",
			supportsProxy: false,
			supportsMCP:   true,
			setupPresentWithRelay: func(t *testing.T, home string) (string, string) {
				mcpPath := filepath.Join(home, ".cursor", "mcp.json")
				mustWriteTestFile(t, mcpPath, "{\n  \"mcpServers\": {\n    \"keep\": {\"command\": \"keep-bin\"}\n  }\n}\n")
				return mcpPath, "keep-bin"
			},
			setupFreshEmpty: func(t *testing.T, home string) string {
				mcpPath := filepath.Join(home, ".cursor", "mcp.json")
				mustWriteTestFile(t, mcpPath, "{\n  \"other\": true\n}\n")
				return mcpPath
			},
			verifyInstalled: func(t *testing.T, home, _ string, _, expectMCP bool) {
				if expectMCP {
					obj, _, err := readJSONObjectFile(filepath.Join(home, ".cursor", "mcp.json"))
					if err != nil {
						t.Fatalf("read cursor mcp.json: %v", err)
					}
					servers, _ := obj["mcpServers"].(map[string]any)
					if _, ok := servers["babel"]; !ok {
						t.Fatalf("cursor mcpServers.babel missing: %#v", servers)
					}
				}
			},
			verifyRestoredRelay: func(t *testing.T, home, _, siblingMarker string) {
				raw := mustReadTestFile(t, filepath.Join(home, ".cursor", "mcp.json"))
				if strings.Contains(raw, `"babel"`) {
					t.Fatalf("cursor mcpServers.babel not removed:\n%s", raw)
				}
				if !strings.Contains(raw, siblingMarker) {
					t.Fatalf("cursor sibling mcp server lost:\n%s", raw)
				}
			},
			verifyRemovedAdded: func(t *testing.T, home string) {
				obj, _, err := readJSONObjectFile(filepath.Join(home, ".cursor", "mcp.json"))
				if err != nil {
					t.Fatalf("read cursor mcp.json: %v", err)
				}
				if _, exists := obj["mcpServers"]; exists {
					t.Fatalf("cursor added mcpServers should be pruned:\n%#v", obj)
				}
				if obj["other"] != true {
					t.Fatalf("cursor sibling key lost")
				}
			},
		},
	}
}

func mustWriteTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustReadTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestInstallTargetContracts(t *testing.T) {
	fixtures := buildInstallContractFixtures()
	for _, fx := range fixtures {
		fx := fx
		t.Run(fx.id, func(t *testing.T) {
			target, ok := findAgentTarget(fx.id)
			if !ok {
				t.Fatalf("target %s not registered", fx.id)
			}
			if target.SupportsProxy() != fx.supportsProxy {
				t.Fatalf("SupportsProxy=%v, want %v", target.SupportsProxy(), fx.supportsProxy)
			}
			if target.SupportsMCP() != fx.supportsMCP {
				t.Fatalf("SupportsMCP=%v, want %v", target.SupportsMCP(), fx.supportsMCP)
			}

			// 1. Detection: absent vs present.
			t.Run("detect_absent_and_present", func(t *testing.T) {
				home := isolateInstallTestEnv(t)
				ctx := installContext{HomeDir: home, ServeAddr: "127.0.0.1:8080", BabelBin: "/usr/local/bin/babel", Env: os.Getenv}
				if det := target.Detect(ctx); det.Installed {
					t.Fatalf("expected %s absent in fresh home, got %+v", fx.id, det)
				}
				fx.setupFreshEmpty(t, home)
				if det := target.Detect(ctx); !det.Installed {
					t.Fatalf("expected %s detected after setup, got %+v", fx.id, det)
				}
			})

			// 2 & 3 & 4. Fresh install (proxy & --mcp) + idempotent re-install/--refresh + symmetric uninstall restoring relay!
			t.Run("install_idempotent_refresh_and_restore_relay", func(t *testing.T) {
				home := isolateInstallTestEnv(t)
				primaryPath, siblingMarker := fx.setupPresentWithRelay(t, home)

				installArgs := []string{"--target", fx.id, "--yes", "--serve", "127.0.0.1:8080"}
				if fx.supportsMCP {
					installArgs = append(installArgs, "--mcp")
				}
				var out, errBuf bytes.Buffer
				if code := runInstallCommand(installArgs, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("install failed (code %d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
				}
				if !hasConfiguredInstallTargets() {
					t.Fatalf("expected hasConfiguredInstallTargets() == true after install")
				}
				fx.verifyInstalled(t, home, "127.0.0.1:8080", fx.supportsProxy, fx.supportsMCP)
				afterFirst := mustReadTestFile(t, primaryPath)

				// Re-install identically -> must be idempotent and preserve original relay backup.
				out.Reset()
				errBuf.Reset()
				if code := runInstallCommand(installArgs, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("re-install failed: %s", errBuf.String())
				}
				afterSecond := mustReadTestFile(t, primaryPath)
				if afterSecond != afterFirst {
					t.Fatalf("re-install was not idempotent:\n--- first ---\n%s\n--- second ---\n%s", afterFirst, afterSecond)
				}

				// --refresh with new port -> updates port without clobbering original relay backup!
				out.Reset()
				errBuf.Reset()
				if code := runInstallCommand([]string{"--refresh", "--serve", "127.0.0.1:8089", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("refresh failed: %s", errBuf.String())
				}
				fx.verifyInstalled(t, home, "127.0.0.1:8089", fx.supportsProxy, fx.supportsMCP)

				// Uninstall -> must restore exact original relay URL & preserve sibling comments/keys!
				out.Reset()
				errBuf.Reset()
				if code := runUninstallCommand([]string{"--target", fx.id, "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("uninstall failed: stdout=%s stderr=%s", out.String(), errBuf.String())
				}
				fx.verifyRestoredRelay(t, home, fx.relayURL, siblingMarker)
				if hasConfiguredInstallTargets() {
					t.Fatalf("expected hasConfiguredInstallTargets() == false after uninstalling last target")
				}
			})

			// 4b. Uninstall removes keys added when none existed before.
			t.Run("uninstall_removes_newly_added_keys", func(t *testing.T) {
				home := isolateInstallTestEnv(t)
				fx.setupFreshEmpty(t, home)

				installArgs := []string{"--target", fx.id, "--yes"}
				if !fx.supportsProxy && fx.supportsMCP {
					installArgs = append(installArgs, "--mcp")
				}
				var out, errBuf bytes.Buffer
				if code := runInstallCommand(installArgs, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("install failed: %s", errBuf.String())
				}
				out.Reset()
				errBuf.Reset()
				if code := runUninstallCommand([]string{"--target", fx.id, "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("uninstall failed: %s", errBuf.String())
				}
				fx.verifyRemovedAdded(t, home)
			})

			// 5. --print-config writes clean snippet to stdout with ZERO filesystem writes.
			t.Run("print_config_zero_writes", func(t *testing.T) {
				home := isolateInstallTestEnv(t)
				var out, errBuf bytes.Buffer
				args := []string{"--print-config", fx.id}
				if fx.supportsMCP {
					args = append(args, "--mcp")
				}
				if code := runInstallCommand(args, strings.NewReader(""), &out, &errBuf); code != 0 {
					t.Fatalf("--print-config failed (code %d): %s", code, errBuf.String())
				}
				if strings.TrimSpace(out.String()) == "" {
					t.Fatalf("--print-config produced empty output")
				}
				entries, err := os.ReadDir(home)
				if err != nil {
					t.Fatalf("readdir home: %v", err)
				}
				if len(entries) != 0 {
					t.Fatalf("--print-config wrote files to home: %v", entries)
				}
			})
		})
	}
}

func TestInstallAutoSavesRelayToBabelConfig(t *testing.T) {
	home := isolateInstallTestEnv(t)
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
  "env": {
    "ANTHROPIC_BASE_URL": "https://relay-anthropic.example.com"
  }
}`)
	mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), `openai_base_url = "https://relay-openai.example.com/v1"
`)

	var out, errBuf bytes.Buffer
	code := runInstallCommand([]string{"--target", "claude,codex", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("install failed: stdout=%s stderr=%s", out.String(), errBuf.String())
	}

	cfg := loadConfig()
	prof := getActiveProfile(cfg, "")
	if prof.UpstreamAnthropic != "https://relay-anthropic.example.com" {
		t.Fatalf("expected Babel UpstreamAnthropic seeded from Claude relay, got %q", prof.UpstreamAnthropic)
	}
	if prof.UpstreamOpenAI != "https://relay-openai.example.com/v1" {
		t.Fatalf("expected Babel UpstreamOpenAI seeded from Codex relay, got %q", prof.UpstreamOpenAI)
	}
}

func TestInitThenInstallPreservesAgentRelaysOverOfficialDefaults(t *testing.T) {
	home, _ := isolateInitTestEnv(t)

	// 1. User runs `babel init --yes --preset local_only --skip-probe` before wiring agents.
	// Config now holds official default upstreams (Anthropic/OpenAI/Gemini).
	var out, errBuf bytes.Buffer
	if code := runInitCommand([]string{"--yes", "--preset", "local_only", "--skip-probe"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("init failed: %s %s", out.String(), errBuf.String())
	}
	initProf := getActiveProfile(loadConfig(), "")
	if initProf.UpstreamAnthropic != officialAnthropicUpstream || initProf.UpstreamOpenAI != officialOpenAIUpstream || initProf.UpstreamGemini != officialGeminiUpstream {
		t.Fatalf("expected official defaults after init, got %+v", initProf)
	}

	// 2. Agent configs hold custom relays (not exported in shell env).
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
  "env": {
    "ANTHROPIC_BASE_URL": "https://relay.example.com",
    "CUSTOM_VAR": "keep-me"
  }
}`)
	mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), `openai_base_url = "https://openai-custom-relay.example.com/v1"
`)
	mustWriteTestFile(t, filepath.Join(home, ".gemini", ".env"), "GOOGLE_GEMINI_BASE_URL=https://gemini-custom-relay.example.com\n")

	// 3. Run `babel install --target=claude,codex,gemini --yes --serve 127.0.0.1:18999 --json`.
	out.Reset()
	errBuf.Reset()
	if code := runInstallCommand([]string{"--target", "claude,codex,gemini", "--yes", "--serve", "127.0.0.1:18999", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("install failed: %s %s", out.String(), errBuf.String())
	}
	var rep installCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal install json: %v\n%s", err, out.String())
	}
	if len(rep.SavedBabelUpstreams) != 3 {
		t.Fatalf("expected 3 custom relays saved to Babel config, got %+v", rep.SavedBabelUpstreams)
	}

	// 4. Verify ~/.babel_config.json upgraded all three official defaults to the custom relays!
	afterProf := getActiveProfile(loadConfig(), "")
	if afterProf.UpstreamAnthropic != "https://relay.example.com" {
		t.Fatalf("UpstreamAnthropic = %q, want https://relay.example.com", afterProf.UpstreamAnthropic)
	}
	if afterProf.UpstreamOpenAI != "https://openai-custom-relay.example.com/v1" {
		t.Fatalf("UpstreamOpenAI = %q, want https://openai-custom-relay.example.com/v1", afterProf.UpstreamOpenAI)
	}
	if afterProf.UpstreamGemini != "https://gemini-custom-relay.example.com" {
		t.Fatalf("UpstreamGemini = %q, want https://gemini-custom-relay.example.com", afterProf.UpstreamGemini)
	}

	// 5. Existing custom relay in ~/.babel_config.json MUST NOT be silently clobbered
	// when wiring another agent with a different custom relay (should emit notice instead).
	mustWriteTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"), `{
  "provider": {
    "anthropic": {
      "options": {
        "baseURL": "https://other-anthropic-relay.example.com"
      }
    }
  }
}`)
	out.Reset()
	errBuf.Reset()
	if code := runInstallCommand([]string{"--target", "opencode", "--yes", "--serve", "127.0.0.1:18999", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("install opencode failed: %s %s", out.String(), errBuf.String())
	}
	var repOC installCommandReport
	if err := json.Unmarshal(out.Bytes(), &repOC); err != nil {
		t.Fatalf("unmarshal opencode install json: %v", err)
	}
	if got := getActiveProfile(loadConfig(), "").UpstreamAnthropic; got != "https://relay.example.com" {
		t.Fatalf("existing custom relay was clobbered: got %q, want https://relay.example.com", got)
	}
	if !strings.Contains(strings.Join(repOC.Notices, "\n"), "https://other-anthropic-relay.example.com") {
		t.Fatalf("expected notice explaining existing custom relay was kept, got %+v", repOC.Notices)
	}
}

func TestInstallRefreshOnlyTouchesRecordedTargets(t *testing.T) {
	home := isolateInstallTestEnv(t)
	// Both claude and codex exist on disk, but we only install claude (without MCP).
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"theme":"dark"}`)
	codexOrig := "# Untouched Codex\nmodel = \"o3\"\n"
	codexPath := filepath.Join(home, ".codex", "config.toml")
	mustWriteTestFile(t, codexPath, codexOrig)

	var out, errBuf bytes.Buffer
	if code := runInstallCommand([]string{"--target", "claude", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("install claude failed: %s", errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runInstallCommand([]string{"--refresh", "--serve", "127.0.0.1:8091", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("refresh failed: %s", errBuf.String())
	}

	// Codex MUST remain untouched!
	if got := mustReadTestFile(t, codexPath); got != codexOrig {
		t.Fatalf("--refresh modified unconfigured codex:\n%s", got)
	}
	// Claude must have updated port AND still no .claude.json MCP file created!
	if pathExists(filepath.Join(home, ".claude.json")) {
		t.Fatalf("--refresh unexpectedly enabled MCP for proxy-only claude install")
	}
	obj, _, err := readJSONObjectFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read claude settings: %v", err)
	}
	envMap, _ := obj["env"].(map[string]any)
	if envMap["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:8091" {
		t.Fatalf("claude port not refreshed: %#v", envMap)
	}
}

func TestInstallAutoSkipsOptInShellAndWarnsOnCursorAndDaemon(t *testing.T) {
	home := isolateInstallTestEnv(t)
	zshrcOrig := "# User shell profile\nexport FOO=bar\n"
	mustWriteTestFile(t, filepath.Join(home, ".zshrc"), zshrcOrig)
	mustWriteTestFile(t, filepath.Join(home, ".cursor", "mcp.json"), `{"mcpServers":{}}`)
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"theme":"dark"}`)

	var out, errBuf bytes.Buffer
	code := runInstallCommand([]string{"--target", "auto", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("auto install failed: %s %s", out.String(), errBuf.String())
	}
	var rep installCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal install JSON: %v\n%s", err, out.String())
	}

	// Shell profile must NOT be touched by --target=auto!
	if got := mustReadTestFile(t, filepath.Join(home, ".zshrc")); got != zshrcOrig {
		t.Fatalf("--target=auto modified opt-in .zshrc:\n%s", got)
	}
	// Cursor notice must explain cloud routing, and cursor mcp.json must NOT be modified without --mcp.
	if !strings.Contains(strings.Join(rep.Notices, "\n"), "Cursor") {
		t.Fatalf("expected Cursor cloud-routed notice, got %+v", rep.Notices)
	}
	// No daemon running -> prominent warning must be present!
	if rep.DaemonRunning {
		t.Fatalf("expected DaemonRunning=false when no daemon is running")
	}
	if len(rep.Warnings) == 0 || !strings.Contains(rep.Warnings[0], "babel serve") {
		t.Fatalf("expected daemon warning mentioning babel serve, got %+v", rep.Warnings)
	}
}

func TestInstallCursorProxyOnlySkipsWithExplanation(t *testing.T) {
	home := isolateInstallTestEnv(t)
	mcpPath := filepath.Join(home, ".cursor", "mcp.json")
	orig := `{"mcpServers":{"keep":{"command":"x"}}}`
	mustWriteTestFile(t, mcpPath, orig)

	var out, errBuf bytes.Buffer
	code := runInstallCommand([]string{"--target", "cursor", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("cursor install failed: %s", errBuf.String())
	}
	var rep installCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].Status != "skipped" {
		t.Fatalf("expected cursor proxy-only skipped, got %+v", rep.Results)
	}
	if !strings.Contains(strings.Join(rep.Results[0].Notes, " "), "127.0.0.1") {
		t.Fatalf("expected 127.0.0.1 cloud explanation, got %+v", rep.Results[0].Notes)
	}
	if mustReadTestFile(t, mcpPath) != orig {
		t.Fatalf("cursor mcp.json should not be modified without --mcp")
	}
}

func TestInstallCustomEnvOverrides(t *testing.T) {
	home := isolateInstallTestEnv(t)
	customClaude := filepath.Join(home, "custom-claude")
	customCodex := filepath.Join(home, "custom-codex")
	t.Setenv("CLAUDE_CONFIG_DIR", customClaude)
	t.Setenv("CODEX_HOME", customCodex)

	mustWriteTestFile(t, filepath.Join(customClaude, "settings.json"), `{"a":1}`)
	mustWriteTestFile(t, filepath.Join(customCodex, "config.toml"), `model_provider = "myrelay"

[model_providers.myrelay]
name = "My Relay"
base_url = "https://provider-relay.example.com/v1"
`)

	var out, errBuf bytes.Buffer
	if code := runInstallCommand([]string{"--target", "claude,codex", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("install with custom env failed: %s", errBuf.String())
	}
	// Verify CLAUDE_CONFIG_DIR/.claude.json used for MCP.
	if !pathExists(filepath.Join(customClaude, ".claude.json")) {
		t.Fatalf("expected MCP file at $CLAUDE_CONFIG_DIR/.claude.json")
	}
	// Verify Codex updated [model_providers.myrelay].base_url surgically!
	codexRaw := mustReadTestFile(t, filepath.Join(customCodex, "config.toml"))
	got, ok := tomlGetString(codexRaw, "model_providers.myrelay", "base_url")
	if !ok || got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("codex provider base_url = %q (ok=%v)\n%s", got, ok, codexRaw)
	}

	// Uninstall must restore exact [model_providers.myrelay].base_url!
	out.Reset()
	errBuf.Reset()
	if code := runUninstallCommand([]string{"--target", "codex", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("uninstall codex failed: %s", errBuf.String())
	}
	codexAfter := mustReadTestFile(t, filepath.Join(customCodex, "config.toml"))
	gotAfter, okAfter := tomlGetString(codexAfter, "model_providers.myrelay", "base_url")
	if !okAfter || gotAfter != "https://provider-relay.example.com/v1" {
		t.Fatalf("codex provider base_url not restored: %q (ok=%v)\n%s", gotAfter, okAfter, codexAfter)
	}
}

func TestClassifyExecutableForRemovalSafety(t *testing.T) {
	origVersion := version
	t.Cleanup(func() { version = origVersion })

	version = "v2.3.0"
	if kind, _, hint := classifyExecutableForRemoval("/opt/homebrew/Cellar/babel-compiler/2.3.0/bin/babel"); kind != "homebrew" || !strings.Contains(hint, "brew uninstall") {
		t.Fatalf("homebrew classify = %q, hint=%q", kind, hint)
	}
	if kind, _, hint := classifyExecutableForRemoval(`C:\Users\dev\scoop\apps\babel-compiler\current\babel.exe`); kind != "scoop" || !strings.Contains(hint, "scoop uninstall") {
		t.Fatalf("scoop classify = %q, hint=%q", kind, hint)
	}

	// Git checkout must NEVER be classified standalone!
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	repoBin := filepath.Join(repoDir, "bin", "babel")
	mustWriteTestFile(t, repoBin, "stub")
	if kind, _, _ := classifyExecutableForRemoval(repoBin); kind != "source_checkout" {
		t.Fatalf("git checkout binary classified as %q, want source_checkout", kind)
	}

	// Standalone release binary in clean directory -> standalone.
	standaloneDir := t.TempDir()
	standaloneBin := filepath.Join(standaloneDir, "babel")
	mustWriteTestFile(t, standaloneBin, "stub")
	if kind, _, _ := classifyExecutableForRemoval(standaloneBin); kind != "standalone" {
		t.Fatalf("standalone binary classified as %q, want standalone", kind)
	}

	// Dev build must NEVER be deleted even outside a git dir!
	version = "dev"
	if kind, _, _ := classifyExecutableForRemoval(standaloneBin); kind != "source_checkout" {
		t.Fatalf("dev version binary classified as %q, want source_checkout", kind)
	}
}

func TestInstallLiveDaemonDetectedSuppressesWarning(t *testing.T) {
	home := isolateInstallTestEnv(t)
	mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"theme":"dark"}`)

	cleanup := registerInstanceProof("127.0.0.1:18765")
	defer cleanup()

	var out, errBuf bytes.Buffer
	code := runInstallCommand([]string{"--target", "claude", "--serve", "127.0.0.1:18765", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("install failed: stdout=%s stderr=%s", out.String(), errBuf.String())
	}
	var rep installCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !rep.DaemonRunning || rep.DaemonPID != os.Getpid() {
		t.Fatalf("expected live daemon detected (pid=%d), got %+v", os.Getpid(), rep)
	}
	if len(rep.Warnings) != 0 {
		t.Fatalf("expected zero warnings when daemon is running, got %+v", rep.Warnings)
	}
}

func TestFormatEditorsEdgeCases(t *testing.T) {
	t.Run("toml_multiline_and_windows_path", func(t *testing.T) {
		orig := "# top\r\nprompt = \"\"\"\r\n[mcp_servers.babel]\r\nfake = true\r\n\"\"\"\r\nopenai_base_url = 'https://lit.example.com/v1'\r\n\r\n# next table comment\r\n[projects.\"/a\"]\r\ntrust = true\r\n"
		updated, prev, had := tomlSetString(orig, "", "openai_base_url", "http://127.0.0.1:8080/v1")
		if !had || prev != "https://lit.example.com/v1" {
			t.Fatalf("tomlSetString prev=%q had=%v", prev, had)
		}
		updated = tomlUpsertTable(updated, "mcp_servers.babel", []string{
			"command = " + tomlQuoteString(`C:\Users\dev\Babel\babel.exe`),
			`args = ["mcp"]`,
		})
		if !strings.Contains(updated, `command = "C:\\Users\\dev\\Babel\\babel.exe"`) {
			t.Fatalf("windows path not properly TOML-escaped:\n%s", updated)
		}
		if !strings.Contains(updated, "\r\n") {
			t.Fatalf("CRLF line endings not preserved")
		}
		// Multiline literal must remain untouched!
		if !strings.Contains(updated, "fake = true") {
			t.Fatalf("multiline string was corrupted:\n%s", updated)
		}
		// Deleting real [mcp_servers.babel] must preserve both multiline literal and # next table comment!
		restored, deleted := tomlDeleteTable(updated, "mcp_servers.babel")
		if !deleted {
			t.Fatalf("expected mcp_servers.babel deleted")
		}
		if !strings.Contains(restored, "fake = true") || !strings.Contains(restored, "# next table comment") {
			t.Fatalf("comments or multiline literal damaged on delete:\n%s", restored)
		}
	})

	t.Run("jsonc_trailing_commas_and_comment_only_object", func(t *testing.T) {
		src := "{\n  // outer comment\n  \"theme\": \"dark\", // inline comment\n  \"empty\": {\n    // keep comment inside empty object\n  },\n}\n"
		updated, err := jsoncSetValue(src, []string{"provider", "openai", "options", "baseURL"}, "http://127.0.0.1:8080/v1")
		if err != nil {
			t.Fatalf("jsoncSetValue failed: %v", err)
		}
		stripped, err := stripJSONC(updated)
		if err != nil || !json.Valid(stripped) {
			t.Fatalf("invalid JSONC after set: err=%v\n%s", err, updated)
		}
		cleaned, deleted, err := jsoncDeleteKey(updated, []string{"provider", "openai", "options", "baseURL"}, 3)
		if err != nil || !deleted {
			t.Fatalf("jsoncDeleteKey failed: deleted=%v err=%v", deleted, err)
		}
		stripped2, err := stripJSONC(cleaned)
		if err != nil || !json.Valid(stripped2) {
			t.Fatalf("invalid JSONC after delete: err=%v\n%s", err, cleaned)
		}
		for _, keep := range []string{"// outer comment", "// inline comment", "// keep comment inside empty object"} {
			if !strings.Contains(cleaned, keep) {
				t.Fatalf("comment %q lost:\n%s", keep, cleaned)
			}
		}
	})

	// #6: nested/stray markers fail safely without deleting intervening user lines.
	t.Run("marker_nested_and_stray_rejected", func(t *testing.T) {
		nested := "# >>> babel-proxy >>>\nexport USER_KEEP=1\n# >>> babel-proxy >>>\nexport OPENAI_BASE_URL=\"http://127.0.0.1:8080/v1\"\n# <<< babel-proxy <<<\n"
		if _, err := upsertMarkerBlock(nested, shellProxyBlockStart, shellProxyBlockEnd, "export X=1"); err == nil {
			t.Fatalf("expected nested marker block error on upsert")
		}
		if _, _, err := removeMarkerBlock(nested, shellProxyBlockStart, shellProxyBlockEnd); err == nil {
			t.Fatalf("expected nested marker block error on remove")
		}
		strayClose := "export USER_KEEP=1\n# <<< babel-proxy <<<\n"
		if _, err := upsertMarkerBlock(strayClose, shellProxyBlockStart, shellProxyBlockEnd, "export X=1"); err == nil {
			t.Fatalf("expected stray closing marker error on upsert")
		}
		if _, _, err := removeMarkerBlock(strayClose, shellProxyBlockStart, shellProxyBlockEnd); err == nil {
			t.Fatalf("expected stray closing marker error on remove")
		}
	})

	// #10: multiline TOML string value replaced/deleted cleanly without orphaned continuation lines.
	t.Run("toml_multiline_value_set_and_delete", func(t *testing.T) {
		src := "model = \"o3\"\nopenai_base_url = \"\"\"\nhttps://multiline-relay.example.com/v1\"\"\" # keep inline\nother = \"ok\"\n"
		got, ok := tomlGetString(src, "", "openai_base_url")
		if !ok || got != "https://multiline-relay.example.com/v1" {
			t.Fatalf("tomlGetString multiline = %q (ok=%v)", got, ok)
		}
		updated, prev, had := tomlSetString(src, "", "openai_base_url", "http://127.0.0.1:8080/v1")
		if !had || prev != "https://multiline-relay.example.com/v1" {
			t.Fatalf("tomlSetString multiline prev=%q had=%v", prev, had)
		}
		if strings.Contains(updated, "multiline-relay.example.com") || strings.Contains(updated, `"""`) {
			t.Fatalf("orphaned multiline lines left behind:\n%s", updated)
		}
		if !strings.Contains(updated, `openai_base_url = "http://127.0.0.1:8080/v1" # keep inline`) || !strings.Contains(updated, `other = "ok"`) {
			t.Fatalf("unexpected multiline replacement:\n%s", updated)
		}
		deletedSrc, deleted := tomlDeleteKey(src, "", "openai_base_url")
		if !deleted || strings.Contains(deletedSrc, "multiline-relay.example.com") || !strings.Contains(deletedSrc, `other = "ok"`) {
			t.Fatalf("tomlDeleteKey multiline failed (deleted=%v):\n%s", deleted, deletedSrc)
		}
	})

	// #11: nested TOML arrays `[\n  [1]\n]` are NOT mistaken for `[table]` headers.
	t.Run("toml_nested_array_not_table_header", func(t *testing.T) {
		src := "model = \"o3\"\nmatrix = [\n  [1, 2],\n  [\"foo\"]\n]\n\n[projects.\"/a\"]\ntrust = true\n"
		updated, _, _ := tomlSetString(src, "", "openai_base_url", "http://127.0.0.1:8080/v1")
		arrEnd := strings.Index(updated, "\n]\n")
		keyIdx := strings.Index(updated, `openai_base_url = "http://127.0.0.1:8080/v1"`)
		tblIdx := strings.Index(updated, `[projects."/a"]`)
		if arrEnd < 0 || keyIdx < 0 || tblIdx < 0 || !(keyIdx > arrEnd && keyIdx < tblIdx) {
			t.Fatalf("root key inserted inside nested array or wrong table:\n%s", updated)
		}
	})

	// #14: duplicate dotenv keys follow last-assignment-wins semantics.
	t.Run("dotenv_duplicate_keys_last_wins", func(t *testing.T) {
		src := "GOOGLE_GEMINI_BASE_URL=https://first.example.com\nOTHER=1\nGOOGLE_GEMINI_BASE_URL=https://second.example.com\n"
		got, ok := dotenvGet(src, "GOOGLE_GEMINI_BASE_URL")
		if !ok || got != "https://second.example.com" {
			t.Fatalf("dotenvGet duplicate = %q (ok=%v), want https://second.example.com", got, ok)
		}
		updated, prev, had := dotenvSet(src, "GOOGLE_GEMINI_BASE_URL", "http://127.0.0.1:8080")
		if !had || prev != "https://second.example.com" {
			t.Fatalf("dotenvSet duplicate prev=%q had=%v", prev, had)
		}
		if effective, _ := dotenvGet(updated, "GOOGLE_GEMINI_BASE_URL"); effective != "http://127.0.0.1:8080" {
			t.Fatalf("effective dotenv value after set = %q\n%s", effective, updated)
		}
	})
}

// TestInstallAuditRegressions covers confirmed audit defects #1, #2, #3, #4, #5, #12, #13, #15, #22.
func TestInstallAuditRegressions(t *testing.T) {
	// #1: preflight prevents partial target write; multi-target saves completed target state incrementally.
	t.Run("partial_failure_preserves_backup_and_preflights", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		claudeSettings := filepath.Join(home, ".claude", "settings.json")
		claudeSettingsOrig := `{"env":{"ANTHROPIC_BASE_URL":"https://claude-relay.example.com"}}`
		mustWriteTestFile(t, claudeSettings, claudeSettingsOrig)
		mustWriteTestFile(t, filepath.Join(home, ".claude.json"), `{corrupt-json`)

		// Single-target Claude with --mcp must fail preflight BEFORE touching settings.json.
		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code == 0 {
			t.Fatalf("expected claude --mcp install to fail on corrupt .claude.json")
		}
		if got := mustReadTestFile(t, claudeSettings); got != claudeSettingsOrig {
			t.Fatalf("claude settings.json was overwritten despite .claude.json parse failure:\n%s", got)
		}

		// Fix .claude.json, break Gemini settings.json -> multi-target claude,gemini --mcp:
		// Claude succeeds and its state+relay MUST persist even though Gemini fails!
		mustWriteTestFile(t, filepath.Join(home, ".claude.json"), `{}`)
		geminiEnv := filepath.Join(home, ".gemini", ".env")
		geminiEnvOrig := "GOOGLE_GEMINI_BASE_URL=https://gemini-relay.example.com\n"
		mustWriteTestFile(t, geminiEnv, geminiEnvOrig)
		mustWriteTestFile(t, filepath.Join(home, ".gemini", "settings.json"), `{corrupt-gemini`)

		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--target", "claude,gemini", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code == 0 {
			t.Fatalf("expected multi-target install to fail on corrupt gemini settings.json")
		}
		// Gemini .env must stay untouched (preflight!).
		if got := mustReadTestFile(t, geminiEnv); got != geminiEnvOrig {
			t.Fatalf("gemini .env was modified despite corrupt settings.json:\n%s", got)
		}
		// Claude backup state AND Babel upstream MUST already be saved!
		if !hasConfiguredInstallTargets() {
			t.Fatalf("claude state was lost when subsequent target gemini failed")
		}
		if got := getActiveProfile(loadConfig(), "").UpstreamAnthropic; got != "https://claude-relay.example.com" {
			t.Fatalf("claude relay was not persisted to Babel config before gemini failed: got %q", got)
		}
		// Uninstalling Claude must still restore https://claude-relay.example.com cleanly!
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall claude failed: %s", errBuf.String())
		}
		obj, _, err := readJSONObjectFile(claudeSettings)
		if err != nil {
			t.Fatal(err)
		}
		envMap, _ := obj["env"].(map[string]any)
		if envMap["ANTHROPIC_BASE_URL"] != "https://claude-relay.example.com" {
			t.Fatalf("claude relay not restored after partial multi-target failure: %#v", envMap)
		}
	})

	// #2: proxy-only uninstall never deletes pre-existing babel MCP entry; --mcp install backs up and restores custom babel MCP entry.
	t.Run("preexisting_babel_mcp_preserved_and_restored", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"theme":"dark"}`)
		customClaudeMCP := `{"mcpServers":{"babel":{"command":"/custom/babel","args":["mcp","-profile","work"]}}}`
		mustWriteTestFile(t, filepath.Join(home, ".claude.json"), customClaudeMCP)
		mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), "model = \"o3\"\n\n[mcp_servers.babel]\ncommand = \"/custom/babel\"\nargs = [\"mcp\", \"-profile\", \"work\"]\n")
		mustWriteTestFile(t, filepath.Join(home, ".gemini", "settings.json"), customClaudeMCP)
		mustWriteTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"), "{\n  \"mcp\": {\n    \"babel\": {\"type\": \"local\", \"command\": [\"/custom/babel\", \"mcp\", \"-profile\", \"work\"], \"enabled\": true}\n  }\n}\n")

		// Part A: proxy-only install + uninstall MUST NOT delete any pre-existing babel MCP entries!
		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude,codex,gemini,opencode", "--proxy-only", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("proxy-only install failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude,codex,gemini,opencode", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("proxy-only uninstall failed: %s", errBuf.String())
		}
		for _, check := range []struct {
			path string
			want string
		}{
			{filepath.Join(home, ".claude.json"), `"/custom/babel"`},
			{filepath.Join(home, ".codex", "config.toml"), `command = "/custom/babel"`},
			{filepath.Join(home, ".gemini", "settings.json"), `"/custom/babel"`},
			{filepath.Join(home, ".config", "opencode", "opencode.jsonc"), `"/custom/babel"`},
		} {
			if raw := mustReadTestFile(t, check.path); !strings.Contains(raw, check.want) {
				t.Fatalf("proxy-only uninstall clobbered pre-existing MCP entry in %s:\n%s", check.path, raw)
			}
		}

		// Part B: --mcp install overwrites custom entry, --refresh keeps backup, uninstall restores exact custom entry!
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--target", "claude,codex,gemini,opencode", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("--mcp install failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--refresh", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("--refresh failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude,codex,gemini,opencode", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("--mcp uninstall failed: %s", errBuf.String())
		}
		for _, check := range []struct {
			path string
			want string
		}{
			{filepath.Join(home, ".claude.json"), `"/custom/babel"`},
			{filepath.Join(home, ".codex", "config.toml"), `command = "/custom/babel"`},
			{filepath.Join(home, ".gemini", "settings.json"), `"/custom/babel"`},
			{filepath.Join(home, ".config", "opencode", "opencode.jsonc"), `"/custom/babel"`},
		} {
			if raw := mustReadTestFile(t, check.path); !strings.Contains(raw, check.want) {
				t.Fatalf("--mcp uninstall did not restore pre-existing MCP entry in %s:\n%s", check.path, raw)
			}
		}
	})

	// #3 + re-audit #7: install preflights ~/.babel_config.json before mutating any agent files.
	t.Run("install_refuses_to_overwrite_malformed_babel_config", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		brokenCfg := `{"active_profile": "main", "profiles": {`
		cfgPath := filepath.Join(home, ".babel_config.json")
		mustWriteTestFile(t, cfgPath, brokenCfg)
		claudePath := filepath.Join(home, ".claude", "settings.json")
		claudeOrig := `{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com"}}`
		mustWriteTestFile(t, claudePath, claudeOrig)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--yes"}, strings.NewReader(""), &out, &errBuf); code == 0 {
			t.Fatalf("expected install to fail on malformed babel config")
		}
		if got := mustReadTestFile(t, cfgPath); got != brokenCfg {
			t.Fatalf("malformed babel config was overwritten: %q", got)
		}
		if got := mustReadTestFile(t, claudePath); got != claudeOrig {
			t.Fatalf("claude settings.json was mutated before babel config preflight failed:\n%s", got)
		}
		if hasConfiguredInstallTargets() {
			t.Fatalf("install-state.json should not be populated when babel config preflight fails")
		}
	})

	// #4: concurrent installs serialize via state lock without dropping targets.
	t.Run("concurrent_installs_preserve_all_targets", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{}`)
		mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), "model = \"o3\"\n")

		done := make(chan int, 2)
		go func() {
			var o, e bytes.Buffer
			done <- runInstallCommand([]string{"--target", "claude", "--yes"}, strings.NewReader(""), &o, &e)
		}()
		go func() {
			var o, e bytes.Buffer
			done <- runInstallCommand([]string{"--target", "codex", "--yes"}, strings.NewReader(""), &o, &e)
		}()
		if c1, c2 := <-done, <-done; c1 != 0 || c2 != 0 {
			t.Fatalf("concurrent installs failed: codes %d, %d", c1, c2)
		}
		st, ok, err := loadInstallStateForHome(home)
		if err != nil || !ok {
			t.Fatalf("load state failed: ok=%v err=%v", ok, err)
		}
		if _, hasClaude := st.Targets["claude"]; !hasClaude {
			t.Fatalf("lost claude target under concurrent install: %+v", st.Targets)
		}
		if _, hasCodex := st.Targets["codex"]; !hasCodex {
			t.Fatalf("lost codex target under concurrent install: %+v", st.Targets)
		}
	})

	// #5: changing CLAUDE_CONFIG_DIR / CODEX_HOME / GEMINI_CLI_HOME after install still refreshes & restores original files.
	t.Run("changed_env_dirs_restore_original_files", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		origClaude := filepath.Join(home, "claude-orig")
		origCodex := filepath.Join(home, "codex-orig")
		origGeminiHome := filepath.Join(home, "gemini-orig")
		t.Setenv("CLAUDE_CONFIG_DIR", origClaude)
		t.Setenv("CODEX_HOME", origCodex)
		t.Setenv("GEMINI_CLI_HOME", origGeminiHome)

		mustWriteTestFile(t, filepath.Join(origClaude, "settings.json"), `{"env":{"ANTHROPIC_BASE_URL":"https://orig-claude.example.com"}}`)
		mustWriteTestFile(t, filepath.Join(origCodex, "config.toml"), "openai_base_url = \"https://orig-codex.example.com/v1\"\n")
		mustWriteTestFile(t, filepath.Join(origGeminiHome, ".gemini", ".env"), "GOOGLE_GEMINI_BASE_URL=https://orig-gemini.example.com\n")

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude,codex,gemini", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed: %s", errBuf.String())
		}

		// Point env vars at brand-new directories before refresh & uninstall.
		newClaude := filepath.Join(home, "claude-new")
		newCodex := filepath.Join(home, "codex-new")
		newGeminiHome := filepath.Join(home, "gemini-new")
		t.Setenv("CLAUDE_CONFIG_DIR", newClaude)
		t.Setenv("CODEX_HOME", newCodex)
		t.Setenv("GEMINI_CLI_HOME", newGeminiHome)

		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--refresh", "--serve", "127.0.0.1:8095", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("refresh after env move failed: %s", errBuf.String())
		}
		if pathExists(newClaude) || pathExists(newCodex) || pathExists(newGeminiHome) {
			t.Fatalf("refresh wrote into newly pointed env dirs instead of recorded managed paths")
		}

		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "all", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall after env move failed: %s", errBuf.String())
		}
		if got := mustReadTestFile(t, filepath.Join(origClaude, "settings.json")); !strings.Contains(got, "https://orig-claude.example.com") {
			t.Fatalf("orig claude file not restored: %s", got)
		}
		if got := mustReadTestFile(t, filepath.Join(origCodex, "config.toml")); !strings.Contains(got, "https://orig-codex.example.com/v1") {
			t.Fatalf("orig codex file not restored: %s", got)
		}
		if got := mustReadTestFile(t, filepath.Join(origGeminiHome, ".gemini", ".env")); !strings.Contains(got, "https://orig-gemini.example.com") {
			t.Fatalf("orig gemini file not restored: %s", got)
		}
	})

	// #12: uninstall preserves manual user URL edits made after babel install.
	t.Run("uninstall_preserves_post_install_user_edits", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		claudePath := filepath.Join(home, ".claude", "settings.json")
		codexPath := filepath.Join(home, ".codex", "config.toml")
		geminiPath := filepath.Join(home, ".gemini", ".env")
		ocPath := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
		mustWriteTestFile(t, claudePath, `{"env":{"ANTHROPIC_BASE_URL":"https://old-claude.example.com"}}`)
		mustWriteTestFile(t, codexPath, "openai_base_url = \"https://old-codex.example.com/v1\"\n")
		mustWriteTestFile(t, geminiPath, "GOOGLE_GEMINI_BASE_URL=https://old-gemini.example.com\n")
		mustWriteTestFile(t, ocPath, "{\n  \"provider\": {\"openai\": {\"options\": {\"baseURL\": \"https://old-oc.example.com/v1\"}}}\n}\n")

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude,codex,gemini,opencode", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed: %s", errBuf.String())
		}

		// User manually changes all 4 URLs to brand-new providers after install.
		mustWriteTestFile(t, claudePath, `{"env":{"ANTHROPIC_BASE_URL":"https://manual-claude.example.com"}}`)
		mustWriteTestFile(t, codexPath, "openai_base_url = \"https://manual-codex.example.com/v1\"\n")
		mustWriteTestFile(t, geminiPath, "GOOGLE_GEMINI_BASE_URL=https://manual-gemini.example.com\n")
		mustWriteTestFile(t, ocPath, "{\n  \"provider\": {\"openai\": {\"options\": {\"baseURL\": \"https://manual-oc.example.com/v1\"}}}\n}\n")

		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "all", "--yes", "--keep-cli", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed: %s", errBuf.String())
		}
		for _, check := range []struct {
			path string
			want string
		}{
			{claudePath, "https://manual-claude.example.com"},
			{codexPath, "https://manual-codex.example.com/v1"},
			{geminiPath, "https://manual-gemini.example.com"},
			{ocPath, "https://manual-oc.example.com/v1"},
		} {
			if raw := mustReadTestFile(t, check.path); !strings.Contains(raw, check.want) {
				t.Fatalf("uninstall clobbered manual user edit in %s:\n%s", check.path, raw)
			}
		}
		var rep uninstallCommandReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal uninstall json: %v", err)
		}
		for _, r := range rep.Results {
			if len(r.Notes) == 0 {
				t.Fatalf("expected explanatory note preserving manual edit for %s", r.TargetID)
			}
		}
	})

	// #13: independent local server on :8080 is backed up & restored when installing with --serve 127.0.0.1:9090.
	t.Run("independent_local_8080_preserved_with_custom_serve_port", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		claudePath := filepath.Join(home, ".claude", "settings.json")
		mustWriteTestFile(t, claudePath, `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8080"}}`)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--serve", "127.0.0.1:9090", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed: %s", errBuf.String())
		}
		obj, _, err := readJSONObjectFile(claudePath)
		if err != nil {
			t.Fatal(err)
		}
		envMap, _ := obj["env"].(map[string]any)
		if envMap["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:8080" {
			t.Fatalf("independent local :8080 server was discarded instead of restored: %#v", envMap)
		}
	})

	// #15: >53-bit integer precision preserved across JSON round-trip.
	t.Run("json_large_integer_precision_preserved", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		claudePath := filepath.Join(home, ".claude", "settings.json")
		mustWriteTestFile(t, claudePath, `{"largeId":9007199254740993,"theme":"dark"}`)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed: %s", errBuf.String())
		}
		if raw := mustReadTestFile(t, claudePath); !strings.Contains(raw, "9007199254740993") {
			t.Fatalf("large 64-bit integer lost precision on install:\n%s", raw)
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed: %s", errBuf.String())
		}
		if raw := mustReadTestFile(t, claudePath); !strings.Contains(raw, "9007199254740993") {
			t.Fatalf("large 64-bit integer lost precision on uninstall:\n%s", raw)
		}
	})

	// #22: IPv4 loopback 127.0.0.1 and IPv6 loopback [::1] are not treated as interchangeable.
	t.Run("daemon_addr_family_matching", func(t *testing.T) {
		cases := []struct {
			daemon string
			target string
			want   bool
		}{
			{"127.0.0.1:8080", "127.0.0.1:8080", true},
			{"127.0.0.1:8080", "127.0.0.2:8080", false},
			{"[::1]:8080", "[::1]:8080", true},
			{"[::1]:8080", "127.0.0.1:8080", false},
			{"127.0.0.1:8080", "[::1]:8080", false},
			{"0.0.0.0:8080", "127.0.0.1:8080", true},
			{"0.0.0.0:8080", "[::1]:8080", false},
			{"[::]:8080", "[::1]:8080", true},
			{"[::]:8080", "127.0.0.1:8080", true},
			{"127.0.0.1:8080", "localhost:8080", true},
			{"[::1]:8080", "localhost:8080", true},
			{"127.0.0.1:8080", "127.0.0.1:9090", false},
		}
		for _, tc := range cases {
			if got := daemonMatchesServeAddr(tc.daemon, tc.target); got != tc.want {
				t.Fatalf("daemonMatchesServeAddr(%q, %q) = %v, want %v", tc.daemon, tc.target, got, tc.want)
			}
		}
	})

	// Re-audit #4: unterminated TOML multiline string aborts cleanly without truncating config.toml.
	t.Run("toml_unterminated_multiline_aborts_without_truncation", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		codexPath := filepath.Join(home, ".codex", "config.toml")
		broken := "openai_base_url = \"\"\"\nhttps://relay.example.com/v1\nmodel = \"o3\"\n[mcp_servers.other]\ncommand = \"keep\"\n"
		mustWriteTestFile(t, codexPath, broken)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "codex", "--yes"}, strings.NewReader(""), &out, &errBuf); code == 0 {
			t.Fatalf("expected install to fail on unterminated TOML multiline string")
		}
		if got := mustReadTestFile(t, codexPath); got != broken {
			t.Fatalf("unterminated config.toml was truncated/modified:\n%s", got)
		}
	})

	// Re-audit #3: relative CODEX_HOME resolves to absolute ManagedPaths so uninstall works from another CWD.
	t.Run("relative_env_path_persisted_absolute_for_uninstall_from_other_cwd", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		dirA := filepath.Join(home, "dirA")
		dirB := filepath.Join(home, "dirB")
		if err := os.MkdirAll(dirA, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dirB, 0755); err != nil {
			t.Fatal(err)
		}
		codexFileA := filepath.Join(dirA, "rel-codex", "config.toml")
		mustWriteTestFile(t, codexFileA, "openai_base_url = \"https://rel-relay.example.com/v1\"\n")

		if err := os.Chdir(dirA); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", "./rel-codex")

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "codex", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install from dirA failed: %s", errBuf.String())
		}

		// Switch CWD to dirB while CODEX_HOME is still relative "./rel-codex".
		if err := os.Chdir(dirB); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "codex", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall from dirB failed: %s", errBuf.String())
		}
		if got := mustReadTestFile(t, codexFileA); !strings.Contains(got, "https://rel-relay.example.com/v1") {
			t.Fatalf("original relative-path codex config not restored from dirB:\n%s", got)
		}
	})

	// Re-audit #2: running babel uninstall twice preserves restored pre-existing custom babel MCP entries.
	t.Run("double_uninstall_preserves_restored_custom_mcp", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		mustWriteTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{}`)
		mustWriteTestFile(t, filepath.Join(home, ".claude.json"), `{"mcpServers":{"babel":{"command":"/custom/babel","args":["mcp","-profile","work"]}}}`)
		mustWriteTestFile(t, filepath.Join(home, ".codex", "config.toml"), "[mcp_servers.babel]\ncommand = \"/custom/babel\"\nargs = [\"mcp\", \"-profile\", \"work\"]\n")
		mustWriteTestFile(t, filepath.Join(home, ".cursor", "mcp.json"), `{"mcpServers":{"babel":{"command":"/custom/babel","args":["mcp","-profile","work"]}}}`)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude,codex,cursor", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed: %s", errBuf.String())
		}
		// 1st uninstall restores custom entries and removes install-state.json.
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "all", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("first uninstall failed: %s", errBuf.String())
		}
		// 2nd uninstall (prior == nil) MUST NOT delete the restored custom MCP entries!
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "all", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("second uninstall failed: %s", errBuf.String())
		}
		for _, p := range []string{
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".codex", "config.toml"),
			filepath.Join(home, ".cursor", "mcp.json"),
		} {
			if raw := mustReadTestFile(t, p); !strings.Contains(raw, "/custom/babel") {
				t.Fatalf("second uninstall deleted restored custom MCP entry in %s:\n%s", p, raw)
			}
		}
	})

	// Re-audit #6: legacy install-state without mcp_babel key does not mis-backup Babel's own MCP entry on refresh.
	t.Run("legacy_state_refresh_does_not_backup_babel_own_mcp", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		claudeMCP := filepath.Join(home, ".claude.json")
		mustWriteTestFile(t, claudeMCP, `{"mcpServers":{"babel":{"command":"/old/babel","args":["mcp"]}}}`)
		codexCfg := filepath.Join(home, ".codex", "config.toml")
		mustWriteTestFile(t, codexCfg, "[mcp_servers.babel]\ncommand = \"/old/babel\"\nargs = [\"mcp\"]\n")
		ocCfg := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
		mustWriteTestFile(t, ocCfg, "{\n  \"mcp\": {\"babel\": {\"type\": \"local\", \"command\": [\"/old/babel\", \"mcp\"], \"enabled\": true}}\n}\n")

		// Seed legacy state with MCPInstalled=true and NO "mcp_babel" entry in PreviousExisted.
		legacy := installState{
			Version:   1,
			ServeAddr: "127.0.0.1:8080",
			Targets: map[string]targetInstallState{
				"claude": {
					TargetID:        "claude",
					MCPInstalled:    true,
					ManagedPaths:    map[string]string{"mcp": claudeMCP},
					PreviousExisted: map[string]bool{"mcp_file": false, "mcp_servers_object": false},
				},
				"codex": {
					TargetID:        "codex",
					MCPInstalled:    true,
					ManagedPaths:    map[string]string{"config": codexCfg},
					PreviousExisted: map[string]bool{"config_file": false},
				},
				"opencode": {
					TargetID:        "opencode",
					MCPInstalled:    true,
					ManagedPaths:    map[string]string{"config": ocCfg},
					PreviousExisted: map[string]bool{"config_file": false, "path_mcp": false},
				},
			},
		}
		if err := saveInstallStateForHome(home, legacy); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--refresh", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("legacy refresh failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "all", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall after legacy refresh failed: %s", errBuf.String())
		}
		// All three files had config_file/mcp_file=false and should be cleanly removed (or contain no babel MCP).
		for _, p := range []string{claudeMCP, codexCfg, ocCfg} {
			if pathExists(p) && strings.Contains(mustReadTestFile(t, p), "babel") {
				t.Fatalf("legacy refresh falsely preserved Babel's own MCP entry in %s:\n%s", p, mustReadTestFile(t, p))
			}
		}
	})

	// Re-audit #14: CRLF opencode.jsonc restores multi-line mcp.babel without \r\r\n corruption.
	t.Run("opencode_crlf_mcp_restore_no_double_cr", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		ocPath := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
		orig := "{\r\n  // CRLF comment\r\n  \"mcp\": {\r\n    \"babel\": {\r\n      \"type\": \"local\",\r\n      \"command\": [\"/custom/babel\", \"mcp\"]\r\n    }\r\n  }\r\n}\r\n"
		mustWriteTestFile(t, ocPath, orig)

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "opencode", "--mcp", "--yes"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install opencode crlf failed: %s", errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "opencode", "--yes", "--keep-cli"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall opencode crlf failed: %s", errBuf.String())
		}
		got := mustReadTestFile(t, ocPath)
		if strings.Contains(got, "\r\r\n") {
			t.Fatalf("CRLF restore produced \\r\\r\\n corruption: %q", got)
		}
		if !strings.Contains(got, "/custom/babel") || !strings.Contains(got, "\r\n") {
			t.Fatalf("CRLF restore lost custom MCP or CRLF line endings: %q", got)
		}
	})
}

func TestInstallFormatsFuzzRegressions(t *testing.T) {
	t.Run("dotenv_unicode_space_and_control_roundtrip", func(t *testing.T) {
		for _, val := range []string{"\v", "\f", "\u00a0", "a\vb", "\x01ctrl\x7f", " leading", "trailing "} {
			out, _, _ := dotenvSet("KEEP=1\n", "FUZZ_KEY", val)
			got, ok := dotenvGet(out, "FUZZ_KEY")
			if !ok || got != val {
				t.Fatalf("dotenv round-trip mismatch for %q: got=%q ok=%v\nout=%q", val, got, ok, out)
			}
			if keep, keepOK := dotenvGet(out, "KEEP"); !keepOK || keep != "1" {
				t.Fatalf("dotenv sibling lost: got=%q ok=%v", keep, keepOK)
			}
		}
	})

	t.Run("jsonc_rejects_invalid_primitives_and_deep_nesting", func(t *testing.T) {
		for _, bad := range []string{`{"a": foo}`, `{"a": 123abc}`, `{"a": 01}`, `{"a": 1.}`, `{"a": --1}`} {
			if _, err := parseJSONCRoot(bad); err == nil {
				t.Fatalf("parseJSONCRoot accepted invalid JSONC %q", bad)
			}
			if _, err := jsoncSetValue(bad, []string{"b"}, "x"); err == nil {
				t.Fatalf("jsoncSetValue succeeded on invalid JSONC %q", bad)
			}
		}
		deep := strings.Repeat(`{"a":`, maxJSONCParseDepth+16) + `1` + strings.Repeat(`}`, maxJSONCParseDepth+16)
		if _, err := parseJSONCRoot(deep); err == nil {
			t.Fatalf("parseJSONCRoot accepted nesting beyond maxJSONCParseDepth")
		}
	})

	t.Run("jsonc_set_raw_value_validates_payload_and_result", func(t *testing.T) {
		base := "{\n  \"a\": 1,\n  \"b\": 2\n}\n"
		for _, badRaw := range []string{"", "{broken", "foo", "123 // trailing line comment"} {
			if out, err := jsoncSetRawValue(base, []string{"a"}, badRaw); err == nil {
				t.Fatalf("jsoncSetRawValue accepted invalid rawValue %q -> %q", badRaw, out)
			}
		}
		good, err := jsoncSetRawValue(base, []string{"a"}, "{\n    /* keep */\n    \"enabled\": true\n  }")
		if err != nil {
			t.Fatalf("jsoncSetRawValue rejected valid JSONC object: %v", err)
		}
		stripped, sErr := stripJSONC(good)
		if sErr != nil || !json.Valid(stripped) {
			t.Fatalf("jsoncSetRawValue valid object produced invalid JSON: err=%v\n%s", sErr, good)
		}
		if !strings.Contains(good, "/* keep */") {
			t.Fatalf("jsoncSetRawValue lost comment:\n%s", good)
		}
	})

	t.Run("toml_dotted_trailing_dot_array_table_inline_hash_and_multiline_array", func(t *testing.T) {
		// Trailing dot rejected in headers and keys.
		if _, err := parseTOMLDottedKey("a."); err == nil {
			t.Fatal("parseTOMLDottedKey accepted trailing dot")
		}
		if _, _, ok := parseTOMLTableHeader("[a.]"); ok {
			t.Fatal("parseTOMLTableHeader accepted [a.]")
		}

		// [[array_table]] must not be conflated with [table].
		arrTbl := "[[mcp_servers.babel]]\ncommand = \"arr\"\n"
		if tomlHasSection(arrTbl, "mcp_servers.babel") {
			t.Fatal("tomlHasSection falsely matched [[mcp_servers.babel]] as scalar table")
		}
		if _, ok := tomlGetString(arrTbl, "mcp_servers.babel", "command"); ok {
			t.Fatal("tomlGetString falsely matched key inside [[mcp_servers.babel]]")
		}
		if delOut, deleted := tomlDeleteTable(arrTbl, "mcp_servers.babel"); deleted || delOut != arrTbl {
			t.Fatalf("tomlDeleteTable deleted array-of-tables: deleted=%v out=%q", deleted, delOut)
		}

		// Inline '#' inside quoted string in non-string TOML value preserved cleanly on replacement.
		inlineHash := "k = { a = \"x#y\" } # real comment\nkeep = \"ok\"\n"
		repHash, _, existed := tomlSetString(inlineHash, "", "k", "newval")
		if !existed || !strings.Contains(repHash, `k = "newval" # real comment`) || strings.Contains(repHash, `y" }`) {
			t.Fatalf("tomlSetString corrupted inline-hash value (existed=%v):\n%s", existed, repHash)
		}

		// Multiline array value collapses cleanly on set and deletes completely without orphans.
		mlArr := "arr = [\n  \"one\",\n  \"two\"\n] # keep\n[sibling]\nk = \"v\"\n"
		repArr, _, hadArr := tomlSetString(mlArr, "", "arr", "scalar")
		if !hadArr || strings.Contains(repArr, `"one"`) || strings.Contains(repArr, `"two"`) || !strings.Contains(repArr, `arr = "scalar" # keep`) {
			t.Fatalf("tomlSetString left orphaned multiline array lines:\n%s", repArr)
		}
		delArr, delOK := tomlDeleteKey(mlArr, "", "arr")
		if !delOK || strings.Contains(delArr, `"one"`) || strings.Contains(delArr, `"two"`) || !strings.Contains(delArr, "[sibling]\nk = \"v\"") {
			t.Fatalf("tomlDeleteKey left orphaned multiline array lines:\n%s", delArr)
		}

		// Unterminated multiline array must never truncate trailing sections.
		untermArr := "arr = [\n  \"one\"\n[sibling]\nk = \"v\"\n"
		if out, del := tomlDeleteKey(untermArr, "", "arr"); del || !strings.Contains(out, "[sibling]") {
			t.Fatalf("tomlDeleteKey truncated unterminated multiline array: del=%v out=%q", del, out)
		}
	})
}

func TestInstallJSONSanitizesBackedUpAndSavedUpstreamURLs(t *testing.T) {
	home := isolateInstallTestEnv(t)
	cfgPath := filepath.Join(home, ".babel_config.json")
	t.Setenv("BABEL_CONFIG", cfgPath)
	t.Setenv("SHELL", "/bin/zsh")

	claudeURL := "https://anthropic-relay.example.com/v1?api_key=claudequerysecret&tenant=acme"
	openaiURL := "https://openai-relay.example.com/v1?key=openaiquerysecret"
	geminiUserinfoURL := "https://gemuser:gemsecretpass@gemini-relay.example.com/v1beta?key=gemquerysecret"

	claudePath := filepath.Join(home, ".claude", "settings.json")
	mustWriteTestFile(t, claudePath, `{"env":{"ANTHROPIC_BASE_URL":"`+claudeURL+`"}}`)
	geminiEnvPath := filepath.Join(home, ".gemini", ".env")
	mustWriteTestFile(t, geminiEnvPath, "GOOGLE_GEMINI_BASE_URL="+geminiUserinfoURL+"\n")
	zshrcPath := filepath.Join(home, ".zshrc")
	mustWriteTestFile(t, zshrcPath, "export OPENAI_BASE_URL=\""+openaiURL+"\"\n")

	var out, errBuf bytes.Buffer
	code := runInstallCommand([]string{"--target", "claude,gemini,shell", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf)
	if code != 0 {
		t.Fatalf("babel install --json failed (code %d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	rawJSON := out.String()
	for _, secret := range []string{"claudequerysecret", "openaiquerysecret", "gemsecretpass", "gemquerysecret"} {
		if strings.Contains(rawJSON, secret) || strings.Contains(errBuf.String(), secret) {
			t.Fatalf("babel install --json leaked URL secret %q!\nstdout=%s\nstderr=%s", secret, rawJSON, errBuf.String())
		}
	}

	var rep installCommandReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal install json: %v\n%s", err, rawJSON)
	}
	if len(rep.SavedBabelUpstreams) != 2 {
		t.Fatalf("expected 2 saved_babel_upstreams (anthropic + openai), got %+v", rep.SavedBabelUpstreams)
	}
	savedByProto := map[string]string{}
	for _, s := range rep.SavedBabelUpstreams {
		savedByProto[s.Protocol] = s.URL
	}
	if savedByProto["anthropic"] != "https://anthropic-relay.example.com/v1?tenant=acme" {
		t.Fatalf("saved anthropic URL = %q", savedByProto["anthropic"])
	}
	if savedByProto["openai"] != "https://openai-relay.example.com/v1" {
		t.Fatalf("saved openai URL = %q", savedByProto["openai"])
	}
	backedByProto := map[string]string{}
	for _, r := range rep.Results {
		for _, b := range r.BackedUp {
			backedByProto[b.Protocol] = b.URL
		}
	}
	if backedByProto["anthropic"] != "https://anthropic-relay.example.com/v1?tenant=acme" ||
		backedByProto["openai"] != "https://openai-relay.example.com/v1" ||
		backedByProto["gemini"] != "https://gemini-relay.example.com/v1beta" {
		t.Fatalf("unexpected sanitized backed_up_upstreams: %+v", backedByProto)
	}

	// Persisted Babel config must still retain the real working URLs.
	cfg := loadConfig()
	prof := getActiveProfile(cfg, "")
	if prof.UpstreamAnthropic != claudeURL || prof.UpstreamOpenAI != openaiURL {
		t.Fatalf("persisted Babel config lost real upstream URLs: anth=%q openai=%q", prof.UpstreamAnthropic, prof.UpstreamOpenAI)
	}

	// Uninstall must still restore the exact original Claude & Gemini URLs from install-state.json.
	out.Reset()
	errBuf.Reset()
	if code := runUninstallCommand([]string{"--target", "claude,gemini", "--keep-cli", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("uninstall claude,gemini failed: code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	restoredClaude := mustReadTestFile(t, claudePath)
	if !strings.Contains(restoredClaude, claudeURL) {
		t.Fatalf("uninstall did not restore original Claude URL:\n%s", restoredClaude)
	}
	restoredGemini := mustReadTestFile(t, geminiEnvPath)
	if !strings.Contains(restoredGemini, geminiUserinfoURL) {
		t.Fatalf("uninstall did not restore original Gemini URL:\n%s", restoredGemini)
	}
}

func TestInstallShellIgnoresGenericProfileEnvAndParsesFishAndPowerShell(t *testing.T) {
	t.Run("PROFILE_prod_does_not_clobber_cwd", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		workDir := t.TempDir()
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatalf("getwd: %v", err)
		}
		if err := os.Chdir(workDir); err != nil {
			t.Fatalf("chdir: %v", err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		// Generic CI/Unix env var PROFILE=prod MUST NEVER cause babel install --target shell
		// to create or overwrite <cwd>/prod, even when SHELL=pwsh or SHELL is unset.
		t.Setenv("PROFILE", "prod")
		t.Setenv("BABEL_PWSH_PROFILE", "")
		t.Setenv("SHELL", "pwsh")

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "shell", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("shell install with PROFILE=prod failed: code=%d out=%s err=%s", code, out.String(), errBuf.String())
		}
		if pathExists(filepath.Join(workDir, "prod")) {
			t.Fatalf("P1-4 regression: PROFILE=prod clobbered CWD file %s", filepath.Join(workDir, "prod"))
		}

		tgt := &shellTarget{}
		wantPath := tgt.powershellProfilePath(installContext{HomeDir: home, Env: os.Getenv})
		if filepath.Dir(wantPath) == workDir || filepath.Base(wantPath) == "prod" {
			t.Fatalf("powershellProfilePath resolved into CWD/prod: %q", wantPath)
		}
		if !pathExists(wantPath) {
			t.Fatalf("expected standard platform PowerShell profile at %s", wantPath)
		}

		// Also verify SHELL="" with no existing rc files does not touch <cwd>/prod even if <cwd>/prod exists.
		existingProd := filepath.Join(workDir, "prod")
		mustWriteTestFile(t, existingProd, "DO_NOT_TOUCH=1\n")
		home2 := isolateInstallTestEnv(t)
		t.Setenv("PROFILE", "prod")
		t.Setenv("BABEL_PWSH_PROFILE", "")
		t.Setenv("SHELL", "")
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--target", "shell", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("shell install with empty SHELL and PROFILE=prod failed: code=%d err=%s", code, errBuf.String())
		}
		if got := mustReadTestFile(t, existingProd); got != "DO_NOT_TOUCH=1\n" {
			t.Fatalf("P1-4 regression: existing CWD 'prod' file modified:\n%s", got)
		}
		_ = home2

		// Explicit BABEL_PWSH_PROFILE IS honored.
		explicitPS := filepath.Join(home, "custom-pwsh", "profile.ps1")
		t.Setenv("SHELL", "pwsh")
		t.Setenv("BABEL_PWSH_PROFILE", explicitPS)
		if got := tgt.powershellProfilePath(installContext{HomeDir: home, Env: os.Getenv}); got != explicitPS {
			t.Fatalf("BABEL_PWSH_PROFILE ignored: got %q want %q", got, explicitPS)
		}
	})

	t.Run("fish_and_powershell_env_parser_edge_cases", func(t *testing.T) {
		cases := []struct {
			name    string
			src     string
			key     string
			wantVal string
			wantOK  bool
		}{
			{
				name:   "fish_erase_with_inline_comment",
				src:    "set -e ANTHROPIC_BASE_URL # clear old relay\n",
				key:    "ANTHROPIC_BASE_URL",
				wantOK: false,
			},
			{
				name:    "fish_erase_clears_prior_assignment",
				src:     "set -gx ANTHROPIC_BASE_URL 'https://old-relay.example.com'\nset -e ANTHROPIC_BASE_URL # removed\n",
				key:     "ANTHROPIC_BASE_URL",
				wantOK:  false,
			},
			{
				name:    "fish_semicolon_chaining_quoted",
				src:     "set -gx OPENAI_BASE_URL 'https://fish-relay.example.com/v1'; echo hi\n",
				key:     "OPENAI_BASE_URL",
				wantVal: "https://fish-relay.example.com/v1",
				wantOK:  true,
			},
			{
				name:    "fish_semicolon_chaining_unquoted",
				src:     "set -gx OPENAI_BASE_URL https://fish-bare.example.com/v1; echo hi\n",
				key:     "OPENAI_BASE_URL",
				wantVal: "https://fish-bare.example.com/v1",
				wantOK:  true,
			},
			{
				name:    "fish_tab_separators_and_comment",
				src:     "set\t-gx\tGOOGLE_GEMINI_BASE_URL\t\"https://fish-tab.example.com/v1beta\"\t# trailing comment\n",
				key:     "GOOGLE_GEMINI_BASE_URL",
				wantVal: "https://fish-tab.example.com/v1beta",
				wantOK:  true,
			},
			{
				name:    "fish_quoted_hash_and_semicolon_preserved",
				src:     "set -gx ANTHROPIC_BASE_URL 'https://relay.example.com/v1?a=1;b=2#frag' # real comment\n",
				key:     "ANTHROPIC_BASE_URL",
				wantVal: "https://relay.example.com/v1?a=1;b=2#frag",
				wantOK:  true,
			},
			{
				name:   "fish_query_flag_ignored",
				src:    "set -q ANTHROPIC_BASE_URL https://not-a-value.example.com\n",
				key:    "ANTHROPIC_BASE_URL",
				wantOK: false,
			},
			{
				name:    "pwsh_mixed_case_Env_single_quote_with_inline_comment",
				src:     "$Env:OPENAI_BASE_URL = 'https://pwsh-relay.example.com/v1' # inline comment\n",
				key:     "OPENAI_BASE_URL",
				wantVal: "https://pwsh-relay.example.com/v1",
				wantOK:  true,
			},
			{
				name:    "pwsh_upper_ENV_double_quote_with_comment_no_space",
				src:     "$ENV:ANTHROPIC_BASE_URL = \"https://pwsh-anth.example.com\"#attached-comment\n",
				key:     "ANTHROPIC_BASE_URL",
				wantVal: "https://pwsh-anth.example.com",
				wantOK:  true,
			},
			{
				name:    "pwsh_bom_and_semicolon_chain",
				src:     "\xef\xbb\xbf$Env:GOOGLE_GEMINI_BASE_URL = 'https://pwsh-gem.example.com/v1beta'; Write-Host 'ok'\n",
				key:     "GOOGLE_GEMINI_BASE_URL",
				wantVal: "https://pwsh-gem.example.com/v1beta",
				wantOK:  true,
			},
			{
				name:    "pwsh_quoted_hash_preserved",
				src:     "$Env:OPENAI_BASE_URL = 'https://pwsh.example.com/v1#keep' # strip this\n",
				key:     "OPENAI_BASE_URL",
				wantVal: "https://pwsh.example.com/v1#keep",
				wantOK:  true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := extractShellEnvAssignment(tc.src, tc.key)
				if ok != tc.wantOK || got != tc.wantVal {
					t.Fatalf("extractShellEnvAssignment(%q, %q) = (%q, %v), want (%q, %v)",
						tc.src, tc.key, got, ok, tc.wantVal, tc.wantOK)
				}
			})
		}

		// Verify scanShellProfileRelays does NOT produce a bogus "#" backup on `set -e KEY # comment`.
		relays := scanShellProfileRelays("set -e ANTHROPIC_BASE_URL # comment\n$Env:OPENAI_BASE_URL = 'https://ps.example.com/v1' # comment\n")
		if len(relays) != 1 || relays[0].Protocol != "openai" || relays[0].URL != "https://ps.example.com/v1" {
			t.Fatalf("unexpected scanShellProfileRelays output: %+v", relays)
		}
	})
}

func TestInstallClaudeStatuslineReversibleLifecycle(t *testing.T) {
	t.Run("fresh_install_idempotent_refresh_and_uninstall_removes_key", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		settingsPath := filepath.Join(home, ".claude", "settings.json")
		mustWriteTestFile(t, settingsPath, "{\n  \"theme\": \"dark\"\n}\n")

		// 1. Default install WITHOUT --statusline must NOT add statusLine.
		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("default claude install failed (%d): %s %s", code, errBuf.String(), out.String())
		}
		obj, _, err := readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		if _, hasSL := obj["statusLine"]; hasSL {
			t.Fatalf("opt-in invariant violated: statusLine added without --statusline: %#v", obj)
		}

		// 2. Install WITH --statusline writes statusLine cleanly.
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--target", "claude", "--statusline", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("claude --statusline install failed (%d): %s %s", code, errBuf.String(), out.String())
		}
		var rep installCommandReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("decode install report: %v\n%s", err, out.String())
		}
		if len(rep.Results) != 1 || !rep.Results[0].StatuslineApplied {
			t.Fatalf("expected statusline_applied=true in report: %+v", rep.Results)
		}

		obj, _, err = readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings after --statusline: %v", err)
		}
		sl, ok := obj["statusLine"].(map[string]any)
		if !ok {
			t.Fatalf("expected statusLine object in settings.json, got %#v", obj["statusLine"])
		}
		wantCmd := formatClaudeStatuslineCommand(resolveInstallBabelBin())
		if sl["type"] != "command" || sl["command"] != wantCmd {
			t.Fatalf("unexpected statusLine = %#v, want command %q", sl, wantCmd)
		}

		// 3. Re-running --statusline and --refresh is idempotent.
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--target", "claude", "--statusline", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("second claude --statusline install failed (%d): %s", code, errBuf.String())
		}
		out.Reset()
		errBuf.Reset()
		if code := runInstallCommand([]string{"--refresh", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("refresh with statusline failed (%d): %s", code, errBuf.String())
		}
		st, exists, err := loadInstallStateForHome(home)
		if err != nil || !exists {
			t.Fatalf("load install-state: exists=%v err=%v", exists, err)
		}
		cst := st.Targets["claude"]
		if !cst.StatuslineInstalled || cst.PreviousExisted["status_line"] {
			t.Fatalf("unexpected claude state after idempotent install: %+v", cst)
		}

		// 4. Uninstall cleanly removes added statusLine and env while preserving theme.
		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed (%d): %s", code, errBuf.String())
		}
		obj, _, err = readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings after uninstall: %v", err)
		}
		if _, hasSL := obj["statusLine"]; hasSL {
			t.Fatalf("statusLine not removed on uninstall: %#v", obj)
		}
		if _, hasEnv := obj["env"]; hasEnv {
			t.Fatalf("added env not removed on uninstall: %#v", obj)
		}
		if obj["theme"] != "dark" {
			t.Fatalf("sibling theme lost on uninstall: %#v", obj)
		}
	})

	t.Run("preserves_and_restores_prior_user_statusline", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		settingsPath := filepath.Join(home, ".claude", "settings.json")
		mustWriteTestFile(t, settingsPath, `{
  "theme": "dark",
  "statusLine": {
    "type": "command",
    "command": "/usr/local/bin/my-custom-statusline.sh --compact",
    "padding": 0
  }
}
`)

		// Install twice to prove repeated installs never overwrite the backed-up user statusLine.
		for i := 0; i < 2; i++ {
			var out, errBuf bytes.Buffer
			if code := runInstallCommand([]string{"--target", "claude", "--statusline", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
				t.Fatalf("install #%d failed (%d): %s", i+1, code, errBuf.String())
			}
		}

		obj, _, err := readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		sl, _ := obj["statusLine"].(map[string]any)
		if sl["command"] != formatClaudeStatuslineCommand(resolveInstallBabelBin()) {
			t.Fatalf("expected Babel statusLine installed, got %#v", sl)
		}

		// Uninstall restores the exact original user-defined statusLine!
		var out, errBuf bytes.Buffer
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed (%d): %s", code, errBuf.String())
		}
		obj, _, err = readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings after uninstall: %v", err)
		}
		restored, ok := obj["statusLine"].(map[string]any)
		if !ok {
			t.Fatalf("prior statusLine not restored: %#v", obj)
		}
		if restored["type"] != "command" || restored["command"] != "/usr/local/bin/my-custom-statusline.sh --compact" {
			t.Fatalf("prior statusLine mismatch: %#v", restored)
		}
		if gotPad, ok := restored["padding"].(json.Number); !ok || gotPad.String() != "0" {
			t.Fatalf("prior statusLine padding lost: %#v", restored)
		}
	})

	t.Run("uninstall_respects_manually_edited_statusline", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		settingsPath := filepath.Join(home, ".claude", "settings.json")
		mustWriteTestFile(t, settingsPath, "{\n  \"theme\": \"dark\"\n}\n")

		var out, errBuf bytes.Buffer
		if code := runInstallCommand([]string{"--target", "claude", "--statusline", "--yes", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("install failed (%d): %s", code, errBuf.String())
		}

		// User manually edits statusLine to another tool.
		obj, _, _ := readJSONObjectFile(settingsPath)
		obj["statusLine"] = map[string]any{"type": "command", "command": "/opt/custom/bar"}
		if err := writeJSONObjectFileAtomic(settingsPath, obj, 0600); err != nil {
			t.Fatalf("write modified settings: %v", err)
		}

		out.Reset()
		errBuf.Reset()
		if code := runUninstallCommand([]string{"--target", "claude", "--yes", "--keep-cli", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
			t.Fatalf("uninstall failed (%d): %s", code, errBuf.String())
		}
		after, _, err := readJSONObjectFile(settingsPath)
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		sl, _ := after["statusLine"].(map[string]any)
		if sl["command"] != "/opt/custom/bar" {
			t.Fatalf("manually modified statusLine was clobbered: %#v", after)
		}
	})

	t.Run("print_config_claude_statusline_is_readonly", func(t *testing.T) {
		home := isolateInstallTestEnv(t)
		var out, errBuf bytes.Buffer
		code := runInstallCommand([]string{"--print-config", "claude", "--statusline"}, strings.NewReader(""), &out, &errBuf)
		if code != 0 {
			t.Fatalf("--print-config claude --statusline failed (%d): %s", code, errBuf.String())
		}
		snippet := out.String()
		for _, want := range []string{`"statusLine"`, `"type": "command"`, `statusline --format claude`, `"ANTHROPIC_BASE_URL"`} {
			if !strings.Contains(snippet, want) {
				t.Fatalf("--print-config snippet missing %q:\n%s", want, snippet)
			}
		}
		entries, err := os.ReadDir(home)
		if err != nil {
			t.Fatalf("readdir home: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("--print-config claude --statusline wrote files to home: %v", entries)
		}
	})

	t.Run("statusline_and_proxy_only_conflict", func(t *testing.T) {
		_ = isolateInstallTestEnv(t)
		var out, errBuf bytes.Buffer
		code := runInstallCommand([]string{"--target", "claude", "--statusline", "--proxy-only", "--json"}, strings.NewReader(""), &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit for --statusline + --proxy-only, got 0")
		}
	})
}
