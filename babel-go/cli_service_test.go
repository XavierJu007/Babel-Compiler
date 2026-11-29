package main

import (
	"bytes"
	"os"
	"path/filepath"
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

	// Reject non-loopback addresses and newline injection
	for _, badArgs := range [][]string{
		{"print", "-os", "linux", "-serve", "0.0.0.0:8080"},
		{"print", "-os", "linux", "-serve", "192.168.1.2:8080"},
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
		{"windows", filepath.Join(".babel", "babel-proxy-service.ps1"), "schtasks /Create"},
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
