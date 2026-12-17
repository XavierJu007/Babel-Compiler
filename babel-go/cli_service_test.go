package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLIServicePrintAllOSAndSecurityValidation(t *testing.T) {
	home := t.TempDir()

	// darwin plist print
	var out, errBuf bytes.Buffer
	code := runCLIService([]string{"print", "-os", "darwin", "-home", home, "-bin", "/usr/local/bin/babel & <app>", "-profile", "prod<1>", "-serve", "127.0.0.1:8080", "-dry-run"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("darwin print failed code=%d stderr=%s", code, errBuf.String())
	}
	plist := out.String()
	for _, want := range []string{
		"<string>com.babel-compiler.proxy</string>",
		"<string>/usr/local/bin/babel &amp; &lt;app&gt;</string>",
		"<string>-serve</string>",
		"<string>127.0.0.1:8080</string>",
		"<string>-profile</string>",
		"<string>prod&lt;1&gt;</string>",
		"<string>-dry-run</string>",
		"<key>RunAtLoad</key>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("darwin plist missing %q:\n%s", want, plist)
		}
	}

	// linux systemd unit print
	out.Reset()
	errBuf.Reset()
	code = runCLIService([]string{"print", "-os", "linux", "-home", home, "-bin", "/opt/my dir/babel", "-profile", "fast", "-serve", "localhost:8090"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("linux print failed code=%d stderr=%s", code, errBuf.String())
	}
	unit := out.String()
	for _, want := range []string{
		"[Unit]",
		"ExecStart=\"/opt/my dir/babel\" -serve 127.0.0.1:8090 -profile fast",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("linux unit missing %q:\n%s", want, unit)
		}
	}

	// windows launcher script print
	out.Reset()
	errBuf.Reset()
	code = runCLIService([]string{"print", "-os", "windows", "-home", home, "-bin", `C:\Tools\Bob's\babel.exe`, "-serve", "127.0.0.1:8081"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("windows print failed code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `& 'C:\Tools\Bob''s\babel.exe' '-serve' '127.0.0.1:8081'`) {
		t.Fatalf("windows launcher script escaping mismatch:\n%s", out.String())
	}

	// Allow explicit wildcard / private LAN addresses for trusted LAN and headless Linux deployments
	for _, lanArgs := range []struct {
		args []string
		want string
	}{
		{[]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", "0.0.0.0:18080"}, "ExecStart=/usr/local/bin/babel -serve 0.0.0.0:18080"},
		{[]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", ":18080"}, "ExecStart=/usr/local/bin/babel -serve 0.0.0.0:18080"},
		{[]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", "192.168.1.2:18080"}, "ExecStart=/usr/local/bin/babel -serve 192.168.1.2:18080"},
	} {
		out.Reset()
		errBuf.Reset()
		if c := runCLIService(lanArgs.args, &out, &errBuf); c != 0 {
			t.Fatalf("expected zero exit for LAN service args %v, got %d stderr=%s", lanArgs.args, c, errBuf.String())
		}
		if !strings.Contains(out.String(), lanArgs.want) {
			t.Fatalf("LAN service output missing %q:\n%s", lanArgs.want, out.String())
		}
	}

	// Reject non-local public IPs, hostnames, and newline injection
	for _, badArgs := range [][]string{
		{"print", "-os", "linux", "-serve", "192.0.2.1:8080"},
		{"print", "-os", "linux", "-serve", "outside.example:8080"},
		{"print", "-os", "linux", "-profile", "bad\nExecStart=/bin/sh"},
		{"print", "-os", "darwin", "-bin", "/bin/babel\n"},
	} {
		out.Reset()
		errBuf.Reset()
		if c := runCLIService(badArgs, &out, &errBuf); c == 0 {
			t.Fatalf("expected non-zero exit for unsafe args %v, got output:\n%s", badArgs, out.String())
		}
	}
}

func TestCLIServiceInstallAndUninstallRoundtrip(t *testing.T) {
	home := t.TempDir()
	cases := []struct {
		osName   string
		relPath  string
		wantHint string
	}{
		{"darwin", filepath.Join("Library", "LaunchAgents", "com.babel-compiler.proxy.plist"), "launchctl bootstrap"},
		{"linux", filepath.Join(".config", "systemd", "user", "babel-proxy.service"), "systemctl --user"},
		{"windows", filepath.Join(".babel", "babel-proxy-service.ps1"), "Register-ScheduledTask"},
	}
	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		if code := runCLIService([]string{"install", "-os", tc.osName, "-home", home, "-bin", "/usr/local/bin/babel"}, &out, &errBuf); code != 0 {
			t.Fatalf("install %s failed code=%d stderr=%s", tc.osName, code, errBuf.String())
		}
		if !strings.Contains(out.String(), tc.wantHint) {
			t.Fatalf("install %s missing hint %q:\n%s", tc.osName, tc.wantHint, out.String())
		}
		unitFile := filepath.Join(home, tc.relPath)
		if _, err := os.Stat(unitFile); err != nil {
			t.Fatalf("expected installed unit file %s: %v", unitFile, err)
		}

		out.Reset()
		errBuf.Reset()
		if code := runCLIService([]string{"uninstall", "-os", tc.osName, "-home", home}, &out, &errBuf); code != 0 {
			t.Fatalf("uninstall %s failed code=%d stderr=%s", tc.osName, code, errBuf.String())
		}
		if _, err := os.Stat(unitFile); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed on uninstall, stat err=%v", unitFile, err)
		}
	}
}

func TestCLIServiceProxyPolicyAndUpstreamFlags(t *testing.T) {
	home := t.TempDir()
	baseFlags := []string{
		"print",
		"-home", home,
		"-bin", "/usr/local/bin/babel",
		"-serve", "127.0.0.1:8080",
		"-profile", "prod",
		"-dry-run",
		"-proxy-domains", "auto,coding-agent",
		"-tool-result-keep", "4",
		"-compile-budget", "8s",
		"-upstream-url", "https://api.example.com/v1",
		"-upstream-openai", "https://api.openai.com/v1",
		"-upstream-anthropic", "https://api.anthropic.com",
		"-upstream-gemini", "https://generativelanguage.googleapis.com",
	}

	var out, errBuf bytes.Buffer
	if code := runCLIService(append(append([]string(nil), baseFlags...), "-os", "linux"), &out, &errBuf); code != 0 {
		t.Fatalf("linux print with policy flags failed code=%d stderr=%s", code, errBuf.String())
	}
	linuxUnit := out.String()
	for _, want := range []string{
		"-proxy-domains auto,coding-agent",
		"-tool-result-keep 4",
		"-compile-budget 8s",
		"-upstream-url https://api.example.com/v1",
		"-upstream-openai https://api.openai.com/v1",
		"-upstream-anthropic https://api.anthropic.com",
		"-upstream-gemini https://generativelanguage.googleapis.com",
	} {
		if !strings.Contains(linuxUnit, want) {
			t.Fatalf("linux unit missing %q:\n%s", want, linuxUnit)
		}
	}

	out.Reset()
	errBuf.Reset()
	if code := runCLIService(append(append([]string(nil), baseFlags...), "-os", "darwin"), &out, &errBuf); code != 0 {
		t.Fatalf("darwin print with policy flags failed code=%d stderr=%s", code, errBuf.String())
	}
	darwinPlist := out.String()
	for _, want := range []string{
		"<string>-proxy-domains</string>",
		"<string>auto,coding-agent</string>",
		"<string>-tool-result-keep</string>",
		"<string>4</string>",
		"<string>-compile-budget</string>",
		"<string>8s</string>",
		"<string>-upstream-anthropic</string>",
	} {
		if !strings.Contains(darwinPlist, want) {
			t.Fatalf("darwin plist missing %q:\n%s", want, darwinPlist)
		}
	}

	out.Reset()
	errBuf.Reset()
	if code := runCLIService(append(append([]string(nil), baseFlags...), "-os", "windows"), &out, &errBuf); code != 0 {
		t.Fatalf("windows print with policy flags failed code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `'-proxy-domains' 'auto,coding-agent' '-tool-result-keep' '4' '-compile-budget' '8s'`) {
		t.Fatalf("windows script missing expected flags:\n%s", out.String())
	}

	for _, badArgs := range [][]string{
		{"print", "-os", "linux", "-tool-result-keep", "-1"},
		{"print", "-os", "linux", "-tool-result-keep", "21"},
		{"print", "-os", "linux", "-compile-budget", "bogus"},
		{"print", "-os", "linux", "-proxy-domains", "nonexistent-domain"},
		{"print", "-os", "linux", "-upstream-openai", "http://169.254.169.254/v1"},
		{"print", "-os", "linux", "-upstream-url", "https://api.openai.com/v1\nExecStart=/bin/sh"},
	} {
		out.Reset()
		errBuf.Reset()
		if code := runCLIService(badArgs, &out, &errBuf); code == 0 {
			t.Fatalf("expected non-zero exit for invalid service args %v, got:\n%s", badArgs, out.String())
		}
	}
}

func TestCLIServiceEnvSecretGuidanceAndNoSecretLeak(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	const (
		mainSecret     = "sk-svc-main-secret-should-never-appear-123"
		fallbackSecret = "sk-svc-fallback-secret-should-never-appear-456"
	)
	t.Setenv("BABEL_SVC_MAIN_KEY", mainSecret)
	t.Setenv("BABEL_SVC_FALLBACK_KEY", fallbackSecret)

	cfg := Config{
		ActiveProfile: "prod",
		Profiles: map[string]Profile{
			"prod": {
				Name:            "prod",
				APIKey:          "env:BABEL_SVC_MAIN_KEY",
				BaseURL:         "https://api.deepseek.com/chat/completions",
				Model:           "deepseek-chat",
				FallbackProfile: "backup",
			},
			"backup": {
				Name:    "backup",
				APIKey:  "env:BABEL_SVC_FALLBACK_KEY",
				BaseURL: "https://api.openai.com/v1/chat/completions",
				Model:   "gpt-4o-mini",
			},
			"direct": {
				Name:    "direct",
				APIKey:  "sk-direct-literal-789",
				BaseURL: "https://api.openai.com/v1/chat/completions",
				Model:   "gpt-4o-mini",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	cases := []struct {
		osName    string
		unitRel   string
		wantGuide string
		wantUnit  string
	}{
		{"darwin", filepath.Join("Library", "LaunchAgents", "com.babel-compiler.proxy.plist"), "launchctl setenv", ""},
		{"linux", filepath.Join(".config", "systemd", "user", "babel-proxy.service"), "systemctl --user set-environment", "EnvironmentFile=-%h/.config/babel/service.env"},
		{"windows", filepath.Join(".babel", "babel-proxy-service.ps1"), "setx", ""},
	}

	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		code := runCLIService([]string{"install", "-os", tc.osName, "-home", home, "-bin", "/usr/local/bin/babel"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("install %s failed code=%d stderr=%s", tc.osName, code, errBuf.String())
		}
		warnText := errBuf.String()
		for _, want := range []string{"env:BABEL_SVC_MAIN_KEY", "env:BABEL_SVC_FALLBACK_KEY", tc.wantGuide} {
			if !strings.Contains(warnText, want) {
				t.Fatalf("%s stderr missing %q:\n%s", tc.osName, want, warnText)
			}
		}
		unitBytes, err := os.ReadFile(filepath.Join(home, tc.unitRel))
		if err != nil {
			t.Fatalf("read installed unit %s: %v", tc.osName, err)
		}
		unitStr := string(unitBytes)
		if tc.wantUnit != "" && !strings.Contains(unitStr, tc.wantUnit) {
			t.Fatalf("%s unit missing %q:\n%s", tc.osName, tc.wantUnit, unitStr)
		}
		for _, leaked := range []string{mainSecret, fallbackSecret} {
			if strings.Contains(out.String(), leaked) || strings.Contains(warnText, leaked) || strings.Contains(unitStr, leaked) {
				t.Fatalf("%s leaked secret value %q", tc.osName, leaked)
			}
		}

		// print should emit warning on stderr while keeping stdout unit-only
		out.Reset()
		errBuf.Reset()
		code = runCLIService([]string{"print", "-os", tc.osName, "-home", home, "-bin", "/usr/local/bin/babel"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("print %s failed code=%d stderr=%s", tc.osName, code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "env:BABEL_SVC_MAIN_KEY") {
			t.Fatalf("print %s expected warning on stderr, got %q", tc.osName, errBuf.String())
		}
		if strings.Contains(out.String(), "[Warning]") {
			t.Fatalf("print %s polluted stdout with warning:\n%s", tc.osName, out.String())
		}
	}

	// Direct-key profile should not trigger env:VAR warning.
	var out, errBuf bytes.Buffer
	code := runCLIService([]string{"install", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-profile", "direct"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("install direct failed code=%d stderr=%s", code, errBuf.String())
	}
	if strings.Contains(errBuf.String(), "env:") {
		t.Fatalf("expected no env: warning for direct-key profile, got:\n%s", errBuf.String())
	}
}

func TestCLIServicePermissionsEscapingAndAuthServeAddrGuidance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// 1. Installed unit files enforce 0600 permissions on POSIX and systemd quotes ';' / '$' / '%'.
	var out, errBuf bytes.Buffer
	code := runCLIService([]string{"install", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-profile", "a;b$c%d"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("install linux failed code=%d stderr=%s", code, errBuf.String())
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", "babel-proxy.service")
	info, err := os.Stat(unitPath)
	if err != nil {
		t.Fatalf("stat unit file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("expected unit file perm 0600, got %04o", info.Mode().Perm())
	}
	unitData, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unitData), `"a;b$$c%%d"`) {
		t.Fatalf("expected systemd quoting for ';' '$' '%%', got:\n%s", string(unitData))
	}

	// Reject arbitrary ASCII control characters (e.g., tab / ESC).
	for _, ctrl := range []string{"bad\targ", "bad\x1barg"} {
		out.Reset()
		errBuf.Reset()
		if c := runCLIService([]string{"print", "-os", "linux", "-home", home, "-profile", ctrl}, &out, &errBuf); c == 0 {
			t.Fatalf("expected control char %q to be rejected", ctrl)
		}
	}

	// 2. BABEL_AUTH_TOKEN forwarding guidance without leaking the secret token.
	const authSecret = "svc-auth-secret-should-never-leak-999"
	t.Setenv("BABEL_AUTH_TOKEN", authSecret)
	for _, tc := range []struct {
		osName    string
		wantGuide string
	}{
		{"darwin", "launchctl setenv BABEL_AUTH_TOKEN"},
		{"linux", "systemctl --user set-environment BABEL_AUTH_TOKEN"},
		{"windows", "setx BABEL_AUTH_TOKEN"},
	} {
		out.Reset()
		errBuf.Reset()
		if c := runCLIService([]string{"print", "-os", tc.osName, "-home", home, "-bin", "/usr/local/bin/babel"}, &out, &errBuf); c != 0 {
			t.Fatalf("print %s failed: %d %s", tc.osName, c, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), tc.wantGuide) {
			t.Fatalf("%s missing BABEL_AUTH_TOKEN guidance %q:\n%s", tc.osName, tc.wantGuide, errBuf.String())
		}
		if strings.Contains(out.String(), authSecret) || strings.Contains(errBuf.String(), authSecret) {
			t.Fatalf("%s leaked BABEL_AUTH_TOKEN secret!", tc.osName)
		}
	}

	// 3. Non-loopback -serve without BABEL_AUTH_TOKEN emits advisory warning.
	t.Setenv("BABEL_AUTH_TOKEN", "")
	out.Reset()
	errBuf.Reset()
	if c := runCLIService([]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", "0.0.0.0:18080"}, &out, &errBuf); c != 0 {
		t.Fatalf("LAN print failed: %d %s", c, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "BABEL_AUTH_TOKEN") {
		t.Fatalf("expected non-loopback BABEL_AUTH_TOKEN advisory, got:\n%s", errBuf.String())
	}

	// 4. BABEL_SERVE_ADDR in env when -serve flag is omitted emits clear notice.
	t.Setenv("BABEL_SERVE_ADDR", "0.0.0.0:18080")
	out.Reset()
	errBuf.Reset()
	if c := runCLIService([]string{"print", "-os", "darwin", "-home", home, "-bin", "/usr/local/bin/babel"}, &out, &errBuf); c != 0 {
		t.Fatalf("print with BABEL_SERVE_ADDR failed: %d %s", c, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "BABEL_SERVE_ADDR") {
		t.Fatalf("expected BABEL_SERVE_ADDR notice when -serve omitted, got:\n%s", errBuf.String())
	}
}

func TestCLIServiceHygienePortZeroConfigOverrideAndRelativeBin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// 1. Reject ephemeral port 0 for persistent OS service units.
	for _, zeroAddr := range []string{"127.0.0.1:0", ":0", "0.0.0.0:0", "[::1]:0"} {
		var out, errBuf bytes.Buffer
		code := runCLIService([]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", zeroAddr}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected port 0 addr %q to be rejected, got output:\n%s", zeroAddr, out.String())
		}
		if errBuf.Len() == 0 {
			t.Fatalf("expected error message on stderr for port 0 addr %q", zeroAddr)
		}
	}

	// 2. Propagate global --config override into ExecStart / ProgramArguments / PowerShell when -home is not overridden.
	customCfg := filepath.Join(home, "custom-service-config.json")
	if err := os.WriteFile(customCfg, []byte(`{"active_profile":"prod","profiles":{"prod":{"name":"prod","api_key":"env:SVC_CFG_KEY","base_url":"https://api.deepseek.com/chat/completions","model":"deepseek-chat"}}}`), 0600); err != nil {
		t.Fatalf("write customCfg: %v", err)
	}
	prevCfg := currentConfigPathOverride()
	setConfigPathOverride(customCfg)
	t.Cleanup(func() { setConfigPathOverride(prevCfg) })

	// Linux systemd: --config must appear BEFORE -serve so parseLeadingGlobalFlags consumes it on boot.
	var out, errBuf bytes.Buffer
	if code := runCLIService([]string{"print", "-os", "linux", "-bin", "/usr/local/bin/babel", "-serve", "127.0.0.1:8080"}, &out, &errBuf); code != 0 {
		t.Fatalf("linux print with --config override failed: code=%d stderr=%s", code, errBuf.String())
	}
	wantLinuxPrefix := "ExecStart=/usr/local/bin/babel --config " + quoteSystemdArg(customCfg) + " -serve 127.0.0.1:8080"
	if !strings.Contains(out.String(), wantLinuxPrefix) {
		t.Fatalf("linux unit missing --config propagation %q:\n%s", wantLinuxPrefix, out.String())
	}
	if !strings.Contains(errBuf.String(), "env:SVC_CFG_KEY") {
		t.Fatalf("expected stderr env:SVC_CFG_KEY warning from custom --config, got:\n%s", errBuf.String())
	}

	// Verify the emitted arg ordering actually parses through parseLeadingGlobalFlags.
	gf, rest, err := parseLeadingGlobalFlags([]string{"--config", customCfg, "-serve", "127.0.0.1:8080"})
	if err != nil || !gf.configSet || gf.configPath != customCfg || len(rest) < 2 || rest[0] != "-serve" {
		t.Fatalf("emitted service args failed parseLeadingGlobalFlags: gf=%+v rest=%v err=%v", gf, rest, err)
	}

	// Darwin plist propagation.
	out.Reset()
	errBuf.Reset()
	if code := runCLIService([]string{"print", "-os", "darwin", "-bin", "/usr/local/bin/babel", "-serve", "127.0.0.1:8080"}, &out, &errBuf); code != 0 {
		t.Fatalf("darwin print with --config override failed: code=%d stderr=%s", code, errBuf.String())
	}
	darwinOut := out.String()
	cfgIdx := strings.Index(darwinOut, "<string>--config</string>")
	serveIdx := strings.Index(darwinOut, "<string>-serve</string>")
	if cfgIdx < 0 || serveIdx < 0 || cfgIdx > serveIdx || !strings.Contains(darwinOut, "<string>"+serviceXMLEscape(customCfg)+"</string>") {
		t.Fatalf("darwin plist missing ordered --config before -serve:\n%s", darwinOut)
	}

	// When -home IS explicitly overridden, --config must NOT be propagated.
	out.Reset()
	errBuf.Reset()
	if code := runCLIService([]string{"print", "-os", "linux", "-home", home, "-bin", "/usr/local/bin/babel", "-serve", "127.0.0.1:8080"}, &out, &errBuf); code != 0 {
		t.Fatalf("linux print with explicit -home failed: code=%d stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "--config") {
		t.Fatalf("expected --config omitted when -home is explicitly overridden, got:\n%s", out.String())
	}

	// Reject control characters in --config override.
	setConfigPathOverride("/tmp/bad\nExecStart=/bin/sh")
	out.Reset()
	errBuf.Reset()
	if code := runCLIService([]string{"print", "-os", "linux", "-bin", "/usr/local/bin/babel"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected newline-injected --config override to be rejected, got:\n%s", out.String())
	}
	setConfigPathOverride("")

	// 3. Relative -bin paths for Unix service units (linux/darwin) must become absolute (never emit ./babel).
	for _, targetOS := range []string{"linux", "darwin"} {
		out.Reset()
		errBuf.Reset()
		code := runCLIService([]string{"print", "-os", targetOS, "-home", home, "-bin", "./babel", "-serve", "127.0.0.1:8080"}, &out, &errBuf)
		if runtime.GOOS == "windows" {
			if code == 0 {
				t.Fatalf("expected relative -bin rejected on windows for -os %s, got:\n%s", targetOS, out.String())
			}
			continue
		}
		if code != 0 {
			t.Fatalf("relative -bin resolution for -os %s failed: code=%d stderr=%s", targetOS, code, errBuf.String())
		}
		absBin, err := filepath.Abs("./babel")
		if err != nil {
			t.Fatalf("filepath.Abs: %v", err)
		}
		if strings.Contains(out.String(), "ExecStart=./babel") || strings.Contains(out.String(), "<string>./babel</string>") {
			t.Fatalf("%s unit emitted relative ./babel:\n%s", targetOS, out.String())
		}
		if !strings.Contains(out.String(), absBin) {
			t.Fatalf("%s unit did not contain resolved absolute path %q:\n%s", targetOS, absBin, out.String())
		}
	}
}
