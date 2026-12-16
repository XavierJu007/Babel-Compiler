package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func hostAssetLabel(t *testing.T) (string, string) {
	t.Helper()
	var osLabel string
	switch runtime.GOOS {
	case "darwin":
		osLabel = "macos"
	case "linux":
		osLabel = "linux"
	default:
		t.Skipf("install.sh execution test requires macOS or Linux (got %s)", runtime.GOOS)
	}
	var archLabel string
	switch runtime.GOARCH {
	case "arm64", "amd64":
		archLabel = runtime.GOARCH
	default:
		t.Skipf("install.sh execution test requires arm64 or amd64 (got %s)", runtime.GOARCH)
	}
	return osLabel, archLabel
}

func makeTestTarGz(t *testing.T, files map[string]struct {
	body string
	mode int64
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, f := range files {
		hdr := &tar.Header{
			Name:    name,
			Mode:    f.mode,
			Size:    int64(len(f.body)),
			ModTime: archiveTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func newMockReleaseServer(t *testing.T, tag, assetName string, archiveBytes []byte, checksumOverride string) *httptest.Server {
	t.Helper()
	sumBytes := sha256.Sum256(archiveBytes)
	sumHex := hex.EncodeToString(sumBytes[:])
	if checksumOverride != "" {
		sumHex = checksumOverride
	}
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, assetName)

	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
	})
	mux.HandleFunc("/releases/tag/"+tag, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("release " + tag))
	})
	mux.HandleFunc("/releases/download/"+tag+"/"+assetName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(archiveBytes)
	})
	mux.HandleFunc("/releases/download/"+tag+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(sumsBody))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func runInstallSh(t *testing.T, envOverrides map[string]string, args ...string) (int, string, string) {
	t.Helper()
	scriptPath := repoRootPath(t, "install.sh")
	cmdArgs := append([]string{scriptPath}, args...)
	cmd := exec.Command("sh", cmdArgs...)
	env := os.Environ()
	filtered := make([]string, 0, len(env)+len(envOverrides))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, override := envOverrides[key]; override {
			continue
		}
		if strings.HasPrefix(key, "BABEL_") {
			continue
		}
		filtered = append(filtered, kv)
	}
	for k, v := range envOverrides {
		filtered = append(filtered, k+"="+v)
	}
	cmd.Env = filtered
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("exec sh install.sh %v failed: %v", args, err)
	return -1, "", ""
}

func TestInstallShSyntaxAndPermissions(t *testing.T) {
	scriptPath := repoRootPath(t, "install.sh")
	raw := readRepoFile(t, "install.sh")
	if !strings.HasPrefix(raw, "#!/bin/sh\n") {
		t.Fatal("install.sh must start with POSIX #!/bin/sh and LF newline")
	}
	if strings.Contains(raw, "\r\n") {
		t.Fatal("install.sh must use LF line endings, found CRLF")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh syntax/permission check skipped on Windows")
	}
	info, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatalf("stat install.sh: %v", err)
	}
	if info.Mode().Perm()&0111 == 0 {
		t.Fatalf("install.sh must be executable, got mode %o", info.Mode().Perm())
	}
	out, err := exec.Command("sh", "-n", scriptPath).CombinedOutput()
	if err != nil {
		t.Fatalf("sh -n install.sh failed: %v\n%s", err, out)
	}
}

func TestInstallShEndToEndLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh execution test skipped on Windows")
	}
	osLabel, archLabel := hostAssetLabel(t)
	if _, err := exec.LookPath("curl"); err != nil {
		if _, errWget := exec.LookPath("wget"); errWget != nil {
			t.Skip("neither curl nor wget is available")
		}
	}

	const tag = "v2.9.0"
	assetName := fmt.Sprintf("babel_%s_%s_%s.tar.gz", tag, osLabel, archLabel)
	stubBinary := "#!/bin/sh\nif [ \"${1:-}\" = \"version\" ] || [ \"${1:-}\" = \"-version\" ] || [ \"${1:-}\" = \"--version\" ]; then\n  echo \"Babel " + tag + " (teststub, " + runtime.GOOS + "/" + runtime.GOARCH + ")\"\n  exit 0\nfi\nexit 1\n"
	archiveBytes := makeTestTarGz(t, map[string]struct {
		body string
		mode int64
	}{
		"babel": {body: stubBinary, mode: 0755},
	})

	goodSrv := newMockReleaseServer(t, tag, assetName, archiveBytes, "")
	tamperedSrv := newMockReleaseServer(t, tag, assetName, archiveBytes, strings.Repeat("0", 64))
	basePath := os.Getenv("PATH")

	t.Run("fresh_install_redirect_and_sha256_verify", func(t *testing.T) {
		fakeHome := t.TempDir()
		binDir := filepath.Join(fakeHome, ".local", "bin")

		// Run with default $HOME/.local/bin (not yet in PATH -> should print PATH export hint).
		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                basePath,
			"SHELL":               "/bin/zsh",
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--no-color")
		if code != 0 {
			t.Fatalf("fresh install failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}

		installedPath := filepath.Join(binDir, "babel")
		info, err := os.Stat(installedPath)
		if err != nil {
			t.Fatalf("expected installed binary at %s: %v", installedPath, err)
		}
		if info.Mode().Perm()&0111 == 0 {
			t.Fatalf("installed binary not executable: mode=%o", info.Mode().Perm())
		}
		entries, err := os.ReadDir(binDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".babel.tmp.") {
				t.Fatalf("leftover staging file found in %s: %s", binDir, entry.Name())
			}
		}

		for _, want := range []string{"Checksum verified", "Babel " + tag, "babel init", "babel serve", "babel upgrade"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("install stdout missing %q:\n%s", want, stdout)
			}
		}
		if !strings.Contains(stderr, "is not on your PATH") || !strings.Contains(stderr, "~/.zshrc") {
			t.Errorf("expected PATH hint for zsh on stderr, got:\n%s", stderr)
		}

		// Re-run with explicit --version (without leading v) and binDir on PATH -> no PATH warning.
		code, stdout, stderr = runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + basePath,
			"SHELL":               "/bin/bash",
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--version", "2.9.0", "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("re-install with --version failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if strings.Contains(stderr, "is not on your PATH") || strings.Contains(stderr, "shadows") {
			t.Errorf("unexpected PATH/shadow warning when binDir is first on PATH:\n%s", stderr)
		}
	})

	t.Run("tampered_sha256_fails_without_overwriting_existing_binary", func(t *testing.T) {
		fakeHome := t.TempDir()
		binDir := filepath.Join(fakeHome, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		existingPath := filepath.Join(binDir, "babel")
		const sentinel = "#!/bin/sh\necho ORIGINAL_BABEL_V1\n"
		if err := os.WriteFile(existingPath, []byte(sentinel), 0755); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + basePath,
			"BABEL_DOWNLOAD_BASE": tamperedSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code == 0 {
			t.Fatalf("expected non-zero exit on tampered SHA256SUMS\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if !strings.Contains(stderr, "SHA256 checksum mismatch") {
			t.Errorf("expected checksum mismatch error on stderr, got:\n%s", stderr)
		}
		gotBody, err := os.ReadFile(existingPath)
		if err != nil {
			t.Fatalf("existing binary disappeared after failed checksum: %v", err)
		}
		if string(gotBody) != sentinel {
			t.Fatalf("existing binary was modified despite SHA256 mismatch: got %q", string(gotBody))
		}
	})

	t.Run("path_shadow_detection_warns_accurately", func(t *testing.T) {
		fakeHome := t.TempDir()
		shadowDir := filepath.Join(fakeHome, "shadow-bin")
		binDir := filepath.Join(fakeHome, "target-bin")
		if err := os.MkdirAll(shadowDir, 0755); err != nil {
			t.Fatal(err)
		}
		shadowBin := filepath.Join(shadowDir, "babel")
		if err := os.WriteFile(shadowBin, []byte("#!/bin/sh\necho old-shadow\n"), 0755); err != nil {
			t.Fatal(err)
		}

		// Earlier shadowDir precedes binDir in PATH -> must diagnose exact shadow.
		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                shadowDir + ":" + binDir + ":" + basePath,
			"SHELL":               "/bin/zsh",
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("install with shadow failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		for _, want := range []string{"shadows", shadowBin, filepath.Join(binDir, "babel"), "Remediation"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("expected shadow warning containing %q on stderr, got:\n%s", want, stderr)
			}
		}

		// When binDir precedes shadowDir in PATH -> no shadow warning.
		code, _, stderr = runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + shadowDir + ":" + basePath,
			"SHELL":               "/bin/zsh",
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("install with binDir first failed (code=%d)\nstderr:\n%s", code, stderr)
		}
		if strings.Contains(stderr, "shadows") {
			t.Errorf("unexpected shadow warning when binDir precedes shadowDir:\n%s", stderr)
		}
	})

	t.Run("uninstall_removes_binary_and_is_idempotent", func(t *testing.T) {
		fakeHome := t.TempDir()
		binDir := filepath.Join(fakeHome, "bin")

		// Install first
		code, _, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + basePath,
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("setup install failed (code=%d): %s", code, stderr)
		}
		targetBin := filepath.Join(binDir, "babel")
		if _, err := os.Stat(targetBin); err != nil {
			t.Fatalf("expected installed binary before uninstall: %v", err)
		}

		// Uninstall without any network base (must work offline)
		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME": fakeHome,
			"PATH": binDir + ":" + basePath,
		}, "--uninstall", "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("uninstall failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if _, err := os.Stat(targetBin); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", targetBin, err)
		}
		if !strings.Contains(stdout, "Removed "+targetBin) || !strings.Contains(stdout, "babel uninstall") {
			t.Errorf("unexpected uninstall stdout:\n%s", stdout)
		}

		// Second uninstall is idempotent
		code, stdout, stderr = runInstallSh(t, map[string]string{
			"HOME": fakeHome,
			"PATH": binDir + ":" + basePath,
		}, "--uninstall", "--bin-dir", binDir, "--no-color")
		if code != 0 {
			t.Fatalf("idempotent second uninstall failed (code=%d)\nstderr:\n%s", code, stderr)
		}
		if !strings.Contains(stdout, "nothing to remove") {
			t.Errorf("expected idempotent notice on second uninstall, got:\n%s", stdout)
		}
	})

	t.Run("legacy_dash_version_fallback_and_quiet_env_overrides", func(t *testing.T) {
		legacyStub := "#!/bin/sh\nif [ \"${1:-}\" = \"-version\" ]; then\n  echo \"Babel " + tag + " (legacy-flag-only)\"\n  exit 0\nfi\nexit 2\n"
		legacyArchive := makeTestTarGz(t, map[string]struct {
			body string
			mode int64
		}{
			"babel": {body: legacyStub, mode: 0755},
		})
		legacySrv := newMockReleaseServer(t, tag, assetName, legacyArchive, "")

		fakeHome := t.TempDir()
		customBinDir := filepath.Join(fakeHome, "custom-bin")
		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                customBinDir + ":" + basePath,
			"BABEL_BIN_DIR":       customBinDir,
			"BABEL_VERSION":       tag,
			"BABEL_DOWNLOAD_BASE": legacySrv.URL,
		}, "--quiet", "--no-color")
		if code != 0 {
			t.Fatalf("legacy -version / quiet install failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if strings.TrimSpace(stdout) != "" {
			t.Errorf("expected empty stdout under --quiet, got:\n%s", stdout)
		}
		if strings.TrimSpace(stderr) != "" {
			t.Errorf("expected empty stderr when binDir is on PATH with no shadow, got:\n%s", stderr)
		}
		if _, err := os.Stat(filepath.Join(customBinDir, "babel")); err != nil {
			t.Fatalf("expected installed binary in BABEL_BIN_DIR: %v", err)
		}
	})

	t.Run("broken_binary_fails_verification_without_overwriting_existing_binary", func(t *testing.T) {
		brokenStub := "#!/bin/sh\nexit 42\n"
		brokenArchive := makeTestTarGz(t, map[string]struct {
			body string
			mode int64
		}{
			"babel": {body: brokenStub, mode: 0755},
		})
		brokenSrv := newMockReleaseServer(t, tag, assetName, brokenArchive, "")

		fakeHome := t.TempDir()
		binDir := filepath.Join(fakeHome, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		existingPath := filepath.Join(binDir, "babel")
		const sentinel = "#!/bin/sh\necho ORIGINAL_WORKING_BABEL\n"
		if err := os.WriteFile(existingPath, []byte(sentinel), 0755); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + basePath,
			"BABEL_DOWNLOAD_BASE": brokenSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code == 0 {
			t.Fatalf("expected non-zero exit when staged binary fails verification\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if !strings.Contains(stderr, "failed verification") {
			t.Errorf("expected verification failure on stderr, got:\n%s", stderr)
		}
		gotBody, err := os.ReadFile(existingPath)
		if err != nil {
			t.Fatalf("existing binary disappeared after verification failure: %v", err)
		}
		if string(gotBody) != sentinel {
			t.Fatalf("existing working binary was overwritten before verification: got %q", string(gotBody))
		}
		entries, err := os.ReadDir(binDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".babel.tmp.") {
				t.Fatalf("leftover staging file after verification failure: %s", entry.Name())
			}
		}
	})

	t.Run("refuses_to_install_when_target_is_existing_directory", func(t *testing.T) {
		fakeHome := t.TempDir()
		binDir := filepath.Join(fakeHome, "bin")
		targetDir := filepath.Join(binDir, "babel")
		if err := os.MkdirAll(targetDir, 0755); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                binDir + ":" + basePath,
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--bin-dir", binDir, "--no-color")
		if code == 0 {
			t.Fatalf("expected non-zero exit when target path is a directory\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if !strings.Contains(stderr, "is an existing directory") {
			t.Errorf("expected existing directory error on stderr, got:\n%s", stderr)
		}
		entries, err := os.ReadDir(targetDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected target directory %s to remain untouched, found %d entries", targetDir, len(entries))
		}
	})

	t.Run("rejects_unsafe_version_and_repo", func(t *testing.T) {
		fakeHome := t.TempDir()
		code, _, stderr := runInstallSh(t, map[string]string{
			"HOME":                fakeHome,
			"PATH":                basePath,
			"BABEL_DOWNLOAD_BASE": goodSrv.URL,
		}, "--version", "../evil", "--no-color")
		if code == 0 || !strings.Contains(stderr, "Invalid version") {
			t.Fatalf("expected invalid version rejection, got code=%d stderr=%q", code, stderr)
		}

		code, _, stderr = runInstallSh(t, map[string]string{
			"HOME":       fakeHome,
			"PATH":       basePath,
			"BABEL_REPO": "bad/repo/extra",
		}, "--version", "v2.9.0", "--no-color")
		if code == 0 || !strings.Contains(stderr, "Invalid BABEL_REPO") {
			t.Fatalf("expected invalid repo rejection, got code=%d stderr=%q", code, stderr)
		}
	})
}

func TestInstallPs1StructuralContract(t *testing.T) {
	ps1 := readRepoFile(t, "install.ps1")

	requiredMarkers := []struct {
		name   string
		marker string
	}{
		{"PowerShell 5.1 minimum requirement", "#Requires -Version 5.1"},
		{"TLS 1.2 support", "SecurityProtocolType]::Tls12"},
		{"version env var", "$env:BABEL_VERSION"},
		{"install dir env var", "$env:BABEL_INSTALL_DIR"},
		{"repo env var", "$env:BABEL_REPO"},
		{"download base override", "$env:BABEL_DOWNLOAD_BASE"},
		{"uninstall switch", "[switch]$Uninstall"},
		{"rate-limit-proof latest redirect", "releases/latest"},
		{"SHA256SUMS download", "SHA256SUMS"},
		{"SHA256 hash verification", "Get-FileHash"},
		{"SHA256 algorithm flag", "-Algorithm SHA256"},
		{"same-volume staging dir", ".staging-"},
		{"transactional rename-aside", "babel.exe.old-"},
		{"stale old binary cleanup", "Cleanup-StaleOldBinaries"},
		{"Ctrl+C / error finally rollback", "if (-not $committed)"},
		{"User PATH persistence", "GetEnvironmentVariable('Path', 'User')"},
		{"Machine PATH shadow check", "GetEnvironmentVariable('Path', 'Machine')"},
		{"shadow detector helper", "Find-ShadowBabel"},
		{"User PATH cleanup on uninstall", "Remove-FromUserPath"},
		{"pre-swap binary version verification", "& $extractedExe version"},
		{"pre-swap legacy version fallback", "& $extractedExe -version"},
		{"next step babel init", "babel init"},
		{"next step babel upgrade", "babel upgrade"},
	}

	for _, req := range requiredMarkers {
		if !strings.Contains(ps1, req.marker) {
			t.Errorf("install.ps1 missing %s (%q)", req.name, req.marker)
		}
	}

	// #20: -Uninstall must only remove $InstallDir from User PATH when directory is empty ($remaining.Count -eq 0).
	uninstallStart := strings.Index(ps1, "if ($Uninstall)")
	if uninstallStart < 0 {
		t.Fatal("install.ps1 missing 'if ($Uninstall)' block")
	}
	uninstallEnd := strings.Index(ps1[uninstallStart:], "\n    return\n}")
	if uninstallEnd < 0 {
		t.Fatal("install.ps1 missing end of 'if ($Uninstall)' block")
	}
	uninstallBlock := ps1[uninstallStart : uninstallStart+uninstallEnd]
	remIdx := strings.Index(uninstallBlock, "if ($remaining.Count -eq 0)")
	rmPathIdx := strings.Index(uninstallBlock, "Remove-FromUserPath -TargetDir $InstallDir")
	if remIdx < 0 || rmPathIdx < 0 || rmPathIdx < remIdx {
		t.Errorf("install.ps1 -Uninstall must guard Remove-FromUserPath inside 'if ($remaining.Count -eq 0)' (remIdx=%d, rmPathIdx=%d)", remIdx, rmPathIdx)
	}

	// #21: extracted binary version check must run BEFORE Install-BabelBinary replaces existing babel.exe.
	verifyIdx := strings.Index(ps1, "& $extractedExe version")
	swapIdx := strings.Index(ps1, "Install-BabelBinary -SourceExe $extractedExe -TargetDir $InstallDir")
	if verifyIdx < 0 || swapIdx < 0 || verifyIdx >= swapIdx {
		t.Errorf("install.ps1 must verify $extractedExe before calling Install-BabelBinary (verifyIdx=%d, swapIdx=%d)", verifyIdx, swapIdx)
	}
}

func TestReleaseWorkflowPublishesInstallersAndOptionalTapSync(t *testing.T) {
	release := readRepoFile(t, ".github", "workflows", "release.yml")

	required := []struct {
		name    string
		snippet string
	}{
		{"stage installers via babel-release", "-stage-installers-dir dist"},
		{"POSIX syntax check in release", "sh -n dist/install.sh"},
		{"installers included in SHA256SUMS", "install.sh install.ps1 | xargs sha256sum > SHA256SUMS"},
		{"installers uploaded as release assets", "dist/install.sh dist/install.ps1"},
		{"Homebrew formula version test check", `shell_output("#{bin}/babel version")`},
		{"Homebrew formula --version test check", `shell_output("#{bin}/babel --version")`},
		{"optional Homebrew Tap repo var", "vars.HOMEBREW_TAP_REPO"},
		{"optional Homebrew Tap token secret", "secrets.HOMEBREW_TAP_TOKEN"},
		{"optional Scoop Bucket repo var", "vars.SCOOP_BUCKET_REPO"},
		{"optional Scoop Bucket token secret", "secrets.SCOOP_BUCKET_TOKEN"},
		{"graceful Homebrew Tap skip notice", "Homebrew Tap Sync Skipped"},
		{"graceful Scoop Bucket skip notice", "Scoop Bucket Sync Skipped"},
	}

	for _, req := range required {
		if !strings.Contains(release, req.snippet) {
			t.Errorf(".github/workflows/release.yml missing %s (%q)", req.name, req.snippet)
		}
	}
}
