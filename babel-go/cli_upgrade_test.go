package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestTarGz(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, data := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0755,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func buildTestZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func sha256DigestHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDetectInstallMethodCrossPlatform(t *testing.T) {
	cases := []struct {
		name string
		path string
		want installMethod
	}{
		{"macos_arm_homebrew_cellar", "/opt/homebrew/Cellar/babel-compiler/2.2.0/bin/babel", installMethodHomebrew},
		{"macos_arm_homebrew_bin", "/opt/homebrew/bin/babel", installMethodHomebrew},
		{"macos_intel_homebrew_cellar", "/usr/local/Cellar/babel-compiler/2.2.0/bin/babel", installMethodHomebrew},
		{"linuxbrew_cellar", "/home/linuxbrew/.linuxbrew/Cellar/babel-compiler/2.2.0/bin/babel", installMethodHomebrew},
		{"linuxbrew_bin", "/home/linuxbrew/.linuxbrew/bin/babel", installMethodHomebrew},
		{"windows_scoop_current", `C:\Users\alice\scoop\apps\babel-compiler\current\babel.exe`, installMethodScoop},
		{"windows_scoop_uppercase", `C:\Users\ALICE\SCOOP\APPS\BABEL-COMPILER\2.2.0\babel.exe`, installMethodScoop},
		{"windows_scoop_shim", `C:\Users\alice\scoop\shims\babel.exe`, installMethodScoop},
		{"dev_go_build_unix", "/var/folders/ab/cd/T/go-build12345/b001/exe/babel", installMethodDev},
		{"dev_go_build_windows", `C:\Users\alice\AppData\Local\Temp\go-build9999\b001\exe\babel.exe`, installMethodDev},
		{"dev_repo_bin", "/Users/alice/AIModels/BabelCompiler/bin/babel", installMethodDev},
		{"dev_babel_go_dir", "/Users/alice/Babel-Compiler/babel-go/babel", installMethodDev},
		{"dev_test_binary", "/tmp/babel-go.test", installMethodDev},
		{"standalone_local_bin", "/home/alice/.local/bin/babel", installMethodStandalone},
		{"standalone_usr_local_bin", "/usr/local/bin/babel", installMethodStandalone},
		{"standalone_windows_localappdata", `C:\Users\alice\AppData\Local\Babel\babel.exe`, installMethodStandalone},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectInstallMethod(tc.path); got != tc.want {
				t.Fatalf("detectInstallMethod(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}

	// Effective method turns standalone into dev when version == "dev", but preserves Homebrew.
	if m, _ := detectEffectiveInstallMethod("/home/alice/.local/bin/babel", "dev"); m != installMethodDev {
		t.Fatalf("expected dev for standalone path with version=dev, got %q", m)
	}
	if m, _ := detectEffectiveInstallMethod("/opt/homebrew/Cellar/babel-compiler/2.2.0/bin/babel", "dev"); m != installMethodHomebrew {
		t.Fatalf("expected homebrew even when version=dev, got %q", m)
	}

	// Git repo bin/ detection.
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(repoDir, "bin", "babel")
	if err := os.MkdirAll(filepath.Dir(binFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binFile, []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}
	if m, _ := detectEffectiveInstallMethod(binFile, "v2.2.0"); m != installMethodDev {
		t.Fatalf("expected dev for git repo bin/babel, got %q", m)
	}
}

func TestCompareSemverAndNormalize(t *testing.T) {
	if got := normalizeSemver("v2.3.1+build.9"); got != "2.3.1" {
		t.Fatalf("normalizeSemver = %q, want 2.3.1", got)
	}

	cases := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v2.2.0", "2.2.0", 0, true},
		{"v2.2.0", "v2.3.0", -1, true},
		{"v2.10.0", "v2.2.9", 1, true},
		{"v3.0.0", "v2.99.99", 1, true},
		{"v2.3.0-alpha.1", "v2.3.0-alpha.2", -1, true},
		{"v2.3.0-alpha.2", "v2.3.0-beta.1", -1, true},
		{"v2.3.0-rc.1", "v2.3.0", -1, true},
		{"v2.3.0", "v2.3.0-rc.1", 1, true},
		{"v2.2.0+abc", "v2.2.0+def", 0, true},
		{"dev", "v2.2.0", 0, false},
		{"v2.2.0", "not-a-ver", 0, false},
	}

	for _, tc := range cases {
		got, ok := compareSemver(tc.a, tc.b)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.ok)
		}
	}

	if !isNewerVersion("v2.3.0", "v2.2.0") {
		t.Fatalf("expected v2.3.0 > v2.2.0")
	}
	if isNewerVersion("v2.2.0", "v2.2.0") {
		t.Fatalf("expected same version not newer")
	}
	if isNewerVersion("v2.3.0", "dev") {
		t.Fatalf("expected dev not flagged as outdated by passive check")
	}
}

func TestArchiveExtractionRejectsPathTraversalAndSymlinks(t *testing.T) {
	tmp := t.TempDir()

	// 1. Tar path traversal rejected.
	badTarPath := filepath.Join(tmp, "bad.tar.gz")
	badTar := buildTestTarGz(t, map[string][]byte{"../babel": []byte("evil")})
	if err := os.WriteFile(badTarPath, badTar, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := extractBinaryFromTarGz(badTarPath, "babel"); err == nil || !strings.Contains(err.Error(), "unsafe archive path") {
		t.Fatalf("expected unsafe archive path error for tar, got %v", err)
	}

	// 2. Tar symlink rejected.
	symTarPath := filepath.Join(tmp, "sym.tar.gz")
	var symBuf bytes.Buffer
	gzw := gzip.NewWriter(&symBuf)
	tw := tar.NewWriter(gzw)
	_ = tw.WriteHeader(&tar.Header{Name: "babel", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	_ = tw.Close()
	_ = gzw.Close()
	if err := os.WriteFile(symTarPath, symBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := extractBinaryFromTarGz(symTarPath, "babel"); err == nil || !strings.Contains(err.Error(), "unsafe link") {
		t.Fatalf("expected unsafe link error for tar symlink, got %v", err)
	}

	// 3. Zip traversal rejected.
	badZipPath := filepath.Join(tmp, "bad.zip")
	badZip := buildTestZip(t, map[string][]byte{"../../babel.exe": []byte("evil")})
	if err := os.WriteFile(badZipPath, badZip, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := extractBinaryFromZip(badZipPath, "babel.exe"); err == nil || !strings.Contains(err.Error(), "unsafe zip entry path") {
		t.Fatalf("expected unsafe zip entry path error, got %v", err)
	}

	// 4. Valid zip extracts cleanly.
	goodZipPath := filepath.Join(tmp, "good.zip")
	wantBytes := []byte("MZ-fake-windows-binary")
	goodZip := buildTestZip(t, map[string][]byte{"babel.exe": wantBytes})
	if err := os.WriteFile(goodZipPath, goodZip, 0600); err != nil {
		t.Fatal(err)
	}
	gotBytes, err := extractBinaryFromZip(goodZipPath, "babel.exe")
	if err != nil {
		t.Fatalf("extractBinaryFromZip valid archive failed: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("zip extracted %q, want %q", gotBytes, wantBytes)
	}
}

func TestUpgradeTransactionalSwapAndCleanup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "babel.exe")
	stale := filepath.Join(dir, "babel.exe.old-deadbeef")
	if err := os.WriteFile(target, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale-backup"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := replaceBinaryTransactionalSwap(target, []byte("new-binary-v2.3.0")); err != nil {
		t.Fatalf("replaceBinaryTransactionalSwap failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-binary-v2.3.0" {
		t.Fatalf("target content = %q, want new-binary-v2.3.0", string(got))
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected stale .old-* file to be cleaned up, stat err=%v", err)
	}
}

func TestUpgradeEndToEndDownloadVerifySwapAndSelfHeal(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	binDir := filepath.Join(homeDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	binName := "babel"
	if runtime.GOOS == "windows" {
		binName = "babel.exe"
	}
	targetBin := filepath.Join(binDir, binName)
	if err := os.WriteFile(targetBin, []byte("old-v2.2.0-binary"), 0755); err != nil {
		t.Fatal(err)
	}

	assetName, innerBin, isZip, err := releaseAssetSpec("v2.3.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatalf("releaseAssetSpec: %v", err)
	}
	newBinaryPayload := []byte("#!/bin/sh\necho '{\"version\":\"v2.3.0\"}'\n")
	var archiveBytes []byte
	if isZip {
		archiveBytes = buildTestZip(t, map[string][]byte{innerBin: newBinaryPayload})
	} else {
		archiveBytes = buildTestTarGz(t, map[string][]byte{innerBin: newBinaryPayload})
	}
	archiveSHA := sha256DigestHex(archiveBytes)

	var tamperChecksum atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v2.3.0", http.StatusFound)
		case "/releases/download/v2.3.0/SHA256SUMS":
			hash := archiveSHA
			if tamperChecksum.Load() {
				hash = strings.Repeat("0", 64)
			}
			fmt.Fprintf(w, "%s  %s\n", hash, assetName)
		case "/releases/download/v2.3.0/" + assetName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("BABEL_RELEASE_BASE", srv.URL)
	t.Setenv("BABEL_DOWNLOAD_BASE", srv.URL+"/releases/download")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	origVer := version
	origExec := upgradeExecutableFunc
	origLookPath := upgradeLookPathFunc
	origRunCmd := upgradeRunCmdFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	origAlive := daemonProcessAliveFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeLookPathFunc = origLookPath
		upgradeRunCmdFunc = origRunCmd
		upgradeHasConfiguredTargetsFunc = origHasTargets
		daemonProcessAliveFunc = origAlive
	})

	version = "v2.2.0"
	upgradeExecutableFunc = func() (string, error) { return targetBin, nil }
	upgradeLookPathFunc = func(string) (string, error) { return targetBin, nil }

	var refreshCalled atomic.Bool
	upgradeRunCmdFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if len(args) >= 1 && args[0] == "version" {
			return []byte(`{"version":"v2.3.0"}`), nil
		}
		if len(args) >= 2 && args[0] == "install" && args[1] == "--refresh" {
			refreshCalled.Store(true)
			return []byte("refreshed claude"), nil
		}
		return nil, fmt.Errorf("unexpected cmd %s %v", name, args)
	}
	upgradeHasConfiguredTargetsFunc = func() bool { return true }

	// Create a live drifted daemon record so post-upgrade drift warning triggers.
	runtimeDir := filepath.Join(homeDir, ".babel_runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	driftedRec := instanceProofRecord{
		Addr:      "127.0.0.1:8080",
		PID:       424242,
		Token:     strings.Repeat("a", 64),
		Version:   "v2.2.0",
		Mode:      "active",
		StartedAt: time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339),
	}
	recBytes, _ := json.Marshal(driftedRec)
	if err := os.WriteFile(filepath.Join(runtimeDir, "instance-drift.json"), recBytes, 0600); err != nil {
		t.Fatal(err)
	}
	daemonProcessAliveFunc = func(pid int) bool { return pid == 424242 }

	// 1. --check must not modify target binary.
	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--check", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("--check failed code=%d stderr=%s stdout=%s", code, errBuf.String(), outBuf.String())
	}
	var checkDoc map[string]any
	if err := json.Unmarshal(outBuf.Bytes(), &checkDoc); err != nil {
		t.Fatalf("decode --check JSON: %v (raw=%s)", err, outBuf.String())
	}
	if checkDoc["update_available"] != true || checkDoc["latest_version"] != "v2.3.0" {
		t.Fatalf("unexpected --check payload: %+v", checkDoc)
	}
	if cur, _ := os.ReadFile(targetBin); string(cur) != "old-v2.2.0-binary" {
		t.Fatalf("--check unexpectedly modified binary: %q", string(cur))
	}

	// 2. Tampered checksum must fail and leave original binary untouched.
	tamperChecksum.Store(true)
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected code 1 on tampered checksum, got %d", code)
	}
	if !strings.Contains(outBuf.String(), "SHA256 checksum mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got stdout=%s stderr=%s", outBuf.String(), errBuf.String())
	}
	if cur, _ := os.ReadFile(targetBin); string(cur) != "old-v2.2.0-binary" {
		t.Fatalf("tampered checksum modified target binary: %q", string(cur))
	}

	// 3. Valid upgrade succeeds, swaps binary atomically, verifies PATH, runs install --refresh, and reports drifted daemon.
	tamperChecksum.Store(false)
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("valid upgrade failed code=%d stdout=%s stderr=%s", code, outBuf.String(), errBuf.String())
	}
	var upgDoc struct {
		Status           string                 `json:"status"`
		TargetVersion    string                 `json:"target_version"`
		SHA256           string                 `json:"sha256"`
		Refreshed        bool                   `json:"refreshed"`
		PathVerification pathVerificationResult `json:"path_verification"`
		DriftedDaemons   []daemonInstanceInfo   `json:"drifted_daemons"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &upgDoc); err != nil {
		t.Fatalf("decode upgrade JSON: %v (raw=%s)", err, outBuf.String())
	}
	if upgDoc.Status != "upgraded" || upgDoc.TargetVersion != "v2.3.0" || upgDoc.SHA256 != archiveSHA {
		t.Fatalf("unexpected upgrade doc: %+v", upgDoc)
	}
	if !upgDoc.PathVerification.Matched || upgDoc.PathVerification.ReportedVersion != "v2.3.0" {
		t.Fatalf("expected PATH verification match, got %+v", upgDoc.PathVerification)
	}
	if !upgDoc.Refreshed || !refreshCalled.Load() {
		t.Fatalf("expected post-upgrade install --refresh to run")
	}
	if len(upgDoc.DriftedDaemons) != 1 || upgDoc.DriftedDaemons[0].PID != 424242 {
		t.Fatalf("expected 1 drifted daemon, got %+v", upgDoc.DriftedDaemons)
	}
	gotBin, err := os.ReadFile(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBin, newBinaryPayload) {
		t.Fatalf("target binary not swapped: got %q", string(gotBin))
	}

	// 4. Already at v2.3.0 skips without --force.
	version = "v2.3.0"
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("up-to-date check failed code=%d", code)
	}
	if !strings.Contains(outBuf.String(), `"up_to_date"`) {
		t.Fatalf("expected up_to_date status, got %s", outBuf.String())
	}

	// 5. Dev build refuses without --force, succeeds with --force, and respects --no-refresh.
	version = "dev"
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected dev build to refuse without --force, got code %d", code)
	}
	if !strings.Contains(outBuf.String(), `"skipped_dev"`) {
		t.Fatalf("expected skipped_dev status, got %s", outBuf.String())
	}

	refreshCalled.Store(false)
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--force", "--no-refresh", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("expected dev build with --force to succeed, got code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if refreshCalled.Load() {
		t.Fatalf("expected --no-refresh to suppress install --refresh")
	}

	// 6. BABEL_NO_INSTALL_REFRESH=1 suppresses refresh too.
	t.Setenv("BABEL_NO_INSTALL_REFRESH", "1")
	refreshCalled.Store(false)
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--force", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("expected upgrade with BABEL_NO_INSTALL_REFRESH=1 to succeed, got code=%d", code)
	}
	if refreshCalled.Load() {
		t.Fatalf("expected BABEL_NO_INSTALL_REFRESH=1 to suppress install --refresh")
	}
}

func TestResolveLatestReleaseTagAPIFallback(t *testing.T) {
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer redirectSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.5.1"}`))
	}))
	defer apiSrv.Close()

	t.Setenv("BABEL_RELEASE_BASE", redirectSrv.URL)
	t.Setenv("BABEL_RELEASE_API_URL", apiSrv.URL)

	tag, err := resolveLatestReleaseTag(context.Background(), newUpgradeHTTPClient(5*time.Second))
	if err != nil {
		t.Fatalf("expected API fallback to succeed, got err=%v", err)
	}
	if tag != "v2.5.1" {
		t.Fatalf("expected v2.5.1 from API fallback, got %q", tag)
	}
}

func TestUpgradePathShadowSkipsRefreshAndWarns(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	binDir := filepath.Join(homeDir, ".local", "bin")
	shadowDir := filepath.Join(homeDir, "shadow", "bin")
	_ = os.MkdirAll(binDir, 0755)
	_ = os.MkdirAll(shadowDir, 0755)
	binName := "babel"
	if runtime.GOOS == "windows" {
		binName = "babel.exe"
	}
	targetBin := filepath.Join(binDir, binName)
	shadowBin := filepath.Join(shadowDir, binName)
	_ = os.WriteFile(targetBin, []byte("old"), 0755)
	_ = os.WriteFile(shadowBin, []byte("shadow"), 0755)

	assetName, innerBin, isZip, _ := releaseAssetSpec("v2.3.0", runtime.GOOS, runtime.GOARCH)
	payload := []byte("new-v2.3.0")
	var archive []byte
	if isZip {
		archive = buildTestZip(t, map[string][]byte{innerBin: payload})
	} else {
		archive = buildTestTarGz(t, map[string][]byte{innerBin: payload})
	}
	sha := sha256DigestHex(archive)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v2.3.0/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", sha, assetName)
		case "/releases/download/v2.3.0/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("BABEL_DOWNLOAD_BASE", srv.URL+"/releases/download")
	t.Setenv("PATH", shadowDir+string(os.PathListSeparator)+binDir)

	origVer := version
	origExec := upgradeExecutableFunc
	origLookPath := upgradeLookPathFunc
	origRunCmd := upgradeRunCmdFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeLookPathFunc = origLookPath
		upgradeRunCmdFunc = origRunCmd
		upgradeHasConfiguredTargetsFunc = origHasTargets
	})

	version = "v2.2.0"
	upgradeExecutableFunc = func() (string, error) { return targetBin, nil }
	upgradeLookPathFunc = func(string) (string, error) { return shadowBin, nil }
	var refreshCalled atomic.Bool
	upgradeRunCmdFunc = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if len(args) >= 1 && args[0] == "version" {
			return []byte(`{"version":"v2.1.0"}`), nil
		}
		if len(args) >= 2 && args[0] == "install" && args[1] == "--refresh" {
			refreshCalled.Store(true)
		}
		return nil, nil
	}
	upgradeHasConfiguredTargetsFunc = func() bool { return true }

	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"v2.3.0"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("expected code 0 with shadow warning, got %d stderr=%s", code, errBuf.String())
	}
	if refreshCalled.Load() {
		t.Fatalf("expected install --refresh to be skipped when PATH is shadowed")
	}
	if !strings.Contains(outBuf.String(), "PATH shadow detected") {
		t.Fatalf("expected shadow warning in output, got:\n%s", outBuf.String())
	}
}

func TestUpgradePackageManagerDispatch(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v2.3.0", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)

	origVer := version
	origExec := upgradeExecutableFunc
	origRunCmd := upgradeRunCmdFunc
	origLookPath := upgradeLookPathFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeRunCmdFunc = origRunCmd
		upgradeLookPathFunc = origLookPath
		upgradeHasConfiguredTargetsFunc = origHasTargets
	})
	version = "v2.2.0"
	upgradeHasConfiguredTargetsFunc = func() bool { return false }

	// Homebrew dispatch
	upgradeExecutableFunc = func() (string, error) {
		return "/opt/homebrew/Cellar/babel-compiler/2.2.0/bin/babel", nil
	}
	upgradeLookPathFunc = func(string) (string, error) { return "/opt/homebrew/bin/babel", nil }
	var gotCmd string
	upgradeRunCmdFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "brew" {
			gotCmd = name + " " + strings.Join(args, " ")
			return []byte("upgraded"), nil
		}
		return []byte(`{"version":"v2.3.0"}`), nil
	}
	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("homebrew upgrade failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if gotCmd != "brew upgrade babel-compiler" {
		t.Fatalf("expected brew upgrade babel-compiler, got %q", gotCmd)
	}

	// Scoop dispatch
	upgradeExecutableFunc = func() (string, error) {
		return `C:\Users\dev\scoop\apps\babel-compiler\current\babel.exe`, nil
	}
	gotCmd = ""
	upgradeRunCmdFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "scoop" {
			gotCmd = name + " " + strings.Join(args, " ")
			return []byte("updated"), nil
		}
		return []byte(`{"version":"v2.3.0"}`), nil
	}
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("scoop upgrade failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if gotCmd != "scoop update babel-compiler" {
		t.Fatalf("expected scoop update babel-compiler, got %q", gotCmd)
	}
}

func TestCheckCachedUpdateCacheTTLAndDoNotTrack(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	var hits atomic.Int32
	var failServer atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failServer.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v2.4.0", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)

	origNow := upgradeNowFunc
	t.Cleanup(func() { upgradeNowFunc = origNow })
	fakeNow := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	upgradeNowFunc = func() time.Time { return fakeNow }

	// 1. DO_NOT_TRACK=1 makes zero network calls.
	t.Setenv("DO_NOT_TRACK", "1")
	res := checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 0 || res.UpdateAvailable || res.LatestVersion != "" {
		t.Fatalf("DO_NOT_TRACK should make zero network calls and return empty result; hits=%d res=%+v", hits.Load(), res)
	}

	// 2. BABEL_NO_UPDATE_CHECK=1 makes zero network calls.
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("BABEL_NO_UPDATE_CHECK", "1")
	res = checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 0 || res.UpdateAvailable || res.LatestVersion != "" {
		t.Fatalf("BABEL_NO_UPDATE_CHECK should make zero network calls; hits=%d res=%+v", hits.Load(), res)
	}

	// 3. Enabled: first call fetches and caches for 24h.
	t.Setenv("BABEL_NO_UPDATE_CHECK", "")
	res = checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 1 || !res.UpdateAvailable || res.LatestVersion != "v2.4.0" {
		t.Fatalf("first check failed: hits=%d res=%+v", hits.Load(), res)
	}

	// Within 24h -> served from cache (still 1 hit).
	fakeNow = fakeNow.Add(12 * time.Hour)
	res2 := checkCachedUpdate(context.Background(), "v2.4.0")
	if hits.Load() != 1 || res2.UpdateAvailable || res2.LatestVersion != "v2.4.0" {
		t.Fatalf("cached check should not refetch within 24h: hits=%d res=%+v", hits.Load(), res2)
	}

	// After 24h -> refetches; test failure backoff (1h).
	failServer.Store(true)
	fakeNow = fakeNow.Add(13 * time.Hour)
	resFail := checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 2 || resFail.Err == "" {
		t.Fatalf("expected refetch and error after 24h: hits=%d res=%+v", hits.Load(), resFail)
	}

	// Within 1h failure backoff -> no network hit.
	fakeNow = fakeNow.Add(30 * time.Minute)
	resBackoff := checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 2 || resBackoff.Err == "" {
		t.Fatalf("expected failure backoff within 1h: hits=%d res=%+v", hits.Load(), resBackoff)
	}

	// After 1h failure backoff -> retries and recovers.
	failServer.Store(false)
	fakeNow = fakeNow.Add(45 * time.Minute)
	resRecovered := checkCachedUpdate(context.Background(), "v2.2.0")
	if hits.Load() != 3 || !resRecovered.UpdateAvailable || resRecovered.LatestVersion != "v2.4.0" {
		t.Fatalf("expected recovery after 1h backoff: hits=%d res=%+v", hits.Load(), resRecovered)
	}
}

func TestUpgradePackageManagerRefreshUsesPATHAndRejectsExplicitVersion(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v2.3.0", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)

	origVer := version
	origExec := upgradeExecutableFunc
	origRunCmd := upgradeRunCmdFunc
	origLookPath := upgradeLookPathFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeRunCmdFunc = origRunCmd
		upgradeLookPathFunc = origLookPath
		upgradeHasConfiguredTargetsFunc = origHasTargets
	})
	version = "v2.2.0"
	upgradeHasConfiguredTargetsFunc = func() bool { return true }

	// #17: Homebrew install --refresh must invoke pathRes.FoundPath, NOT pre-upgrade Cellar path.
	upgradeExecutableFunc = func() (string, error) {
		return "/opt/homebrew/Cellar/babel-compiler/2.2.0/bin/babel", nil
	}
	upgradeLookPathFunc = func(string) (string, error) { return "/opt/homebrew/bin/babel", nil }
	var refreshBin string
	var pkgMgrCalls int
	upgradeRunCmdFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "brew" {
			pkgMgrCalls++
			return []byte("upgraded"), nil
		}
		if len(args) >= 2 && args[0] == "install" && args[1] == "--refresh" {
			refreshBin = name
			return []byte("refreshed"), nil
		}
		return []byte(`{"version":"v2.3.0"}`), nil
	}

	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("homebrew upgrade failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if refreshBin != "/opt/homebrew/bin/babel" {
		t.Fatalf("expected Homebrew refresh via PATH binary /opt/homebrew/bin/babel, got %q", refreshBin)
	}

	// #18: Explicit version pin rejected cleanly on Homebrew without calling brew.
	pkgMgrCalls = 0
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"v2.1.0", "--json"}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected Homebrew explicit version to fail with code 1, got %d (out=%s)", code, outBuf.String())
	}
	if pkgMgrCalls != 0 {
		t.Fatalf("expected brew not to be called when explicit version is rejected, calls=%d", pkgMgrCalls)
	}
	if !strings.Contains(outBuf.String(), "install.sh --version v2.1.0") || !strings.Contains(outBuf.String(), "babel upgrade") {
		t.Fatalf("expected clear error guidance for Homebrew explicit version, got:\n%s", outBuf.String())
	}

	// #17 + #18 for Scoop as well.
	upgradeExecutableFunc = func() (string, error) {
		return `C:\Users\dev\scoop\apps\babel-compiler\2.2.0\babel.exe`, nil
	}
	upgradeLookPathFunc = func(string) (string, error) {
		return `C:\Users\dev\scoop\shims\babel.exe`, nil
	}
	refreshBin = ""
	pkgMgrCalls = 0
	upgradeRunCmdFunc = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "scoop" {
			pkgMgrCalls++
			return []byte("updated"), nil
		}
		if len(args) >= 2 && args[0] == "install" && args[1] == "--refresh" {
			refreshBin = name
			return []byte("refreshed"), nil
		}
		return []byte(`{"version":"v2.3.0"}`), nil
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("scoop upgrade failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if refreshBin != `C:\Users\dev\scoop\shims\babel.exe` {
		t.Fatalf("expected Scoop refresh via PATH binary shim, got %q", refreshBin)
	}

	pkgMgrCalls = 0
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"v2.1.0", "--json"}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected Scoop explicit version to fail with code 1, got %d (out=%s)", code, outBuf.String())
	}
	if pkgMgrCalls != 0 {
		t.Fatalf("expected scoop not to be called when explicit version is rejected, calls=%d", pkgMgrCalls)
	}
	if !strings.Contains(outBuf.String(), "install.ps1 -Version v2.1.0") {
		t.Fatalf("expected clear error guidance for Scoop explicit version, got:\n%s", outBuf.String())
	}
}

func TestUpgradeDoesNotDowngradeNewerStandaloneUnlessExplicit(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	binDir := filepath.Join(homeDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	binName := "babel"
	if runtime.GOOS == "windows" {
		binName = "babel.exe"
	}
	targetBin := filepath.Join(binDir, binName)
	if err := os.WriteFile(targetBin, []byte("newer-v2.4.0-binary"), 0755); err != nil {
		t.Fatal(err)
	}

	assetName22, innerBin, isZip, err := releaseAssetSpec("v2.2.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	v22Payload := []byte("explicit-v2.2.0-binary")
	var archive22 []byte
	if isZip {
		archive22 = buildTestZip(t, map[string][]byte{innerBin: v22Payload})
	} else {
		archive22 = buildTestTarGz(t, map[string][]byte{innerBin: v22Payload})
	}
	sha22 := sha256DigestHex(archive22)

	var downloadHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v2.3.0", http.StatusFound)
		case "/releases/download/v2.2.0/SHA256SUMS":
			downloadHits.Add(1)
			fmt.Fprintf(w, "%s  %s\n", sha22, assetName22)
		case "/releases/download/v2.2.0/" + assetName22:
			downloadHits.Add(1)
			_, _ = w.Write(archive22)
		default:
			downloadHits.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)
	t.Setenv("BABEL_DOWNLOAD_BASE", srv.URL+"/releases/download")

	origVer := version
	origExec := upgradeExecutableFunc
	origLookPath := upgradeLookPathFunc
	origRunCmd := upgradeRunCmdFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeLookPathFunc = origLookPath
		upgradeRunCmdFunc = origRunCmd
		upgradeHasConfiguredTargetsFunc = origHasTargets
	})
	version = "v2.4.0"
	upgradeExecutableFunc = func() (string, error) { return targetBin, nil }
	upgradeLookPathFunc = func(string) (string, error) { return targetBin, nil }
	upgradeRunCmdFunc = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte(`{"version":"v2.2.0"}`), nil
	}
	upgradeHasConfiguredTargetsFunc = func() bool { return false }

	// #19a: Bare `babel upgrade` when running v2.4.0 > latest v2.3.0 must NOT downgrade.
	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("bare upgrade on newer version failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), `"up_to_date"`) {
		t.Fatalf("expected up_to_date status for v2.4.0 > v2.3.0, got:\n%s", outBuf.String())
	}
	if downloadHits.Load() != 0 {
		t.Fatalf("expected zero download requests when skipping downgrade, got %d", downloadHits.Load())
	}
	if cur, _ := os.ReadFile(targetBin); string(cur) != "newer-v2.4.0-binary" {
		t.Fatalf("binary unexpectedly modified on bare upgrade: %q", string(cur))
	}

	// #19b: Explicit `babel upgrade v2.2.0` still allows intentional downgrade.
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{"v2.2.0", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("explicit downgrade v2.2.0 failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), `"upgraded"`) || !strings.Contains(outBuf.String(), `"v2.2.0"`) {
		t.Fatalf("expected explicit downgrade to report upgraded to v2.2.0, got:\n%s", outBuf.String())
	}
	if cur, _ := os.ReadFile(targetBin); !bytes.Equal(cur, v22Payload) {
		t.Fatalf("expected binary swapped to v2.2.0 payload, got %q", string(cur))
	}
}

func TestUpgradeDevBuildHintUsesExplicitOutputBinary(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/v2.3.0", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)

	origVer := version
	origExec := upgradeExecutableFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
	})
	version = "dev"
	upgradeExecutableFunc = func() (string, error) { return "/Users/dev/BabelCompiler/bin/babel", nil }

	const wantHint = "git pull && go build -o ./babel ./babel-go"

	// #26a: --check JSON upgrade_command.
	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--check", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("dev --check --json failed: code=%d", code)
	}
	if !strings.Contains(outBuf.String(), wantHint) {
		t.Fatalf("expected dev --check hint %q, got:\n%s", wantHint, outBuf.String())
	}

	// #26b: Dev refusal message.
	outBuf.Reset()
	errBuf.Reset()
	if code := runUpgradeCommand([]string{}, &outBuf, &errBuf); code != 1 {
		t.Fatalf("expected dev refusal exit 1, got %d", code)
	}
	if !strings.Contains(outBuf.String(), wantHint) {
		t.Fatalf("expected dev refusal hint %q, got:\n%s", wantHint, outBuf.String())
	}
}

func TestUpgradeMultiDaemonDriftSuggestsStopAll(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	binDir := filepath.Join(homeDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	binName := "babel"
	if runtime.GOOS == "windows" {
		binName = "babel.exe"
	}
	targetBin := filepath.Join(binDir, binName)
	if err := os.WriteFile(targetBin, []byte("old-v2.3.0-binary"), 0755); err != nil {
		t.Fatal(err)
	}

	assetName, innerBin, isZip, err := releaseAssetSpec("v2.3.1", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	newPayload := []byte("new-v2.3.1-binary")
	var archive []byte
	if isZip {
		archive = buildTestZip(t, map[string][]byte{innerBin: newPayload})
	} else {
		archive = buildTestTarGz(t, map[string][]byte{innerBin: newPayload})
	}
	sha := sha256DigestHex(archive)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v2.3.1", http.StatusFound)
		case "/releases/download/v2.3.1/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", sha, assetName)
		case "/releases/download/v2.3.1/" + assetName:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("BABEL_RELEASE_BASE", srv.URL)
	t.Setenv("BABEL_DOWNLOAD_BASE", srv.URL+"/releases/download")

	origVer := version
	origExec := upgradeExecutableFunc
	origLookPath := upgradeLookPathFunc
	origRunCmd := upgradeRunCmdFunc
	origHasTargets := upgradeHasConfiguredTargetsFunc
	origAlive := daemonProcessAliveFunc
	t.Cleanup(func() {
		version = origVer
		upgradeExecutableFunc = origExec
		upgradeLookPathFunc = origLookPath
		upgradeRunCmdFunc = origRunCmd
		upgradeHasConfiguredTargetsFunc = origHasTargets
		daemonProcessAliveFunc = origAlive
	})
	version = "v2.3.0"
	upgradeExecutableFunc = func() (string, error) { return targetBin, nil }
	upgradeLookPathFunc = func(string) (string, error) { return targetBin, nil }
	upgradeRunCmdFunc = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte(`{"version":"v2.3.1"}`), nil
	}
	upgradeHasConfiguredTargetsFunc = func() bool { return false }
	daemonProcessAliveFunc = func(pid int) bool { return pid == 83001 || pid == 83002 }

	writeTestInstanceRecord(t, homeDir, "instance-83001.json", instanceProofRecord{
		Addr: "127.0.0.1:18301", PID: 83001, Token: strings.Repeat("1", 64), Version: "v2.3.0",
		StartedAt: time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
	})
	writeTestInstanceRecord(t, homeDir, "instance-83002.json", instanceProofRecord{
		Addr: "127.0.0.1:18302", PID: 83002, Token: strings.Repeat("2", 64), Version: "v2.3.0",
		StartedAt: time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339),
	})

	var outBuf, errBuf bytes.Buffer
	if code := runUpgradeCommand([]string{"--no-refresh"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("upgrade failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "babel daemon stop all && babel serve") {
		t.Fatalf("expected upgrade drift notice to suggest `babel daemon stop all && babel serve` for 2 daemons, got:\n%s", outBuf.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestUpgradeAndUpdateCheckSanitizeOutboundErrors(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("BABEL_NO_UPDATE_CHECK", "")

	// 1. checkCachedUpdate failure with credential-bearing release/API URLs must never return or cache raw secrets.
	t.Setenv("BABEL_RELEASE_BASE", "http://reluser:relsecretpass@127.0.0.1:1/mirror?token=relquerysecret")
	t.Setenv("BABEL_RELEASE_API_URL", "http://apiuser:apisecretpass@127.0.0.1:1/api?api_key=apiquerysecret")
	res := checkCachedUpdate(context.Background(), "v2.2.0")
	if res.Err == "" {
		t.Fatalf("expected checkCachedUpdate to fail against unreachable release base")
	}
	cachePath, err := updateCheckCachePath()
	if err != nil {
		t.Fatalf("updateCheckCachePath: %v", err)
	}
	cachedRaw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("expected update-check.json written on failure: %v", err)
	}
	for _, secret := range []string{"relsecretpass", "relquerysecret", "apisecretpass", "apiquerysecret"} {
		if strings.Contains(res.Err, secret) {
			t.Fatalf("checkCachedUpdate result leaked secret %q: %s", secret, res.Err)
		}
		if strings.Contains(string(cachedRaw), secret) {
			t.Fatalf("update-check.json cached secret %q: %s", secret, string(cachedRaw))
		}
	}

	// 2. Non-redirect HTTP error from credential-bearing BABEL_RELEASE_BASE must sanitize latestURL.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer errSrv.Close()
	credBase := strings.Replace(errSrv.URL, "http://", "http://srvuser:srvsecretpass@", 1)
	t.Setenv("BABEL_RELEASE_BASE", credBase)
	t.Setenv("BABEL_RELEASE_API_URL", "")
	if _, err := resolveLatestReleaseTag(context.Background(), errSrv.Client()); err == nil {
		t.Fatalf("expected resolveLatestReleaseTag to fail on HTTP 502")
	} else if strings.Contains(err.Error(), "srvsecretpass") {
		t.Fatalf("resolveLatestReleaseTag leaked URL credential in non-redirect error: %v", err)
	}

	// 3. downloadAndVerifyReleaseBinary must sanitize proxy/query credentials on BOTH SHA256SUMS and asset client.Do errors.
	t.Setenv("BABEL_DOWNLOAD_BASE", "http://dluser:dlsecretpass@127.0.0.1:1/dl?key=dlquerysecret")
	proxyErrClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: dial tcp http://proxyuser:proxysecretpass@10.0.0.1:8080: connection refused")
		}),
	}
	if _, _, _, err := downloadAndVerifyReleaseBinary(context.Background(), proxyErrClient, "v2.3.0", "linux", "amd64"); err == nil {
		t.Fatalf("expected SHA256SUMS download failure")
	} else {
		for _, secret := range []string{"dlsecretpass", "dlquerysecret", "proxysecretpass"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("SHA256SUMS download error leaked secret %q: %v", secret, err)
			}
		}
	}

	assetName, _, _, err := releaseAssetSpec("v2.3.0", "linux", "amd64")
	if err != nil {
		t.Fatalf("releaseAssetSpec: %v", err)
	}
	assetFailClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/SHA256SUMS") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(strings.Repeat("a", 64) + "  " + assetName + "\n")),
					Header:     make(http.Header),
				}, nil
			}
			return nil, fmt.Errorf("proxyconnect tcp: dial tcp http://proxyuser:assetproxysecret@10.0.0.2:8080: reset")
		}),
	}
	if _, _, _, err := downloadAndVerifyReleaseBinary(context.Background(), assetFailClient, "v2.3.0", "linux", "amd64"); err == nil {
		t.Fatalf("expected asset download failure")
	} else {
		for _, secret := range []string{"dlsecretpass", "dlquerysecret", "assetproxysecret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("asset download error leaked secret %q: %v", secret, err)
			}
		}
	}
}
