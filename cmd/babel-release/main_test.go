package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

var babelReleaseBin string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "babel-release-bin-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create temp dir:", err)
		os.Exit(1)
	}
	binName := "babel-release"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	babelReleaseBin = filepath.Join(tmpDir, binName)
	buildCmd := exec.Command("go", "build", "-o", babelReleaseBin, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build babel-release failed: %v\n%s\n", err, out)
		_ = os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

func runBabelReleaseCLI(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(babelReleaseBin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("exec babel-release %v failed: %v", args, err)
	return -1, "", ""
}

func TestPackagesContainOnlyDistributionFiles(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := os.Mkdir("docs", 0755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"program": "test executable", "LICENSE": "license", "docs/THIRD_PARTY_NOTICES.md": "notices",
		"babel.config.json": "SECRET API KEY", "babel.cache.json": "PRIVATE PROMPT", "docs/private.md": "NOT FOR RELEASE",
	} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, zipFormat := range []bool{false, true} {
		t.Run(fmt.Sprintf("zip=%v", zipFormat), func(t *testing.T) {
			name := "babel"
			if zipFormat {
				name += ".exe"
			}
			files := packageFiles("program", name)
			first, second := filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")
			for _, path := range []string{first, second} {
				if err := writeArchive(path, files, zipFormat); err != nil {
					t.Fatal(err)
				}
			}
			one, _ := os.ReadFile(first)
			two, _ := os.ReadFile(second)
			if !bytes.Equal(one, two) {
				t.Fatal("archive output is not deterministic")
			}
			got := map[string]string{}
			check := func(entry string, mode os.FileMode, reader io.Reader) {
				t.Helper()
				wantMode := os.FileMode(0644)
				if entry == name {
					wantMode = 0755
				}
				if mode.Perm() != wantMode {
					t.Errorf("%s mode=%o, want %o", entry, mode.Perm(), wantMode)
				}
				data, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				got[entry] = string(data)
			}
			if zipFormat {
				reader, err := zip.NewReader(bytes.NewReader(one), int64(len(one)))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range reader.File {
					stream, err := entry.Open()
					if err != nil {
						t.Fatal(err)
					}
					check(entry.Name, entry.Mode(), stream)
					_ = stream.Close()
				}
			} else {
				compressed, err := gzip.NewReader(bytes.NewReader(one))
				if err != nil {
					t.Fatal(err)
				}
				defer compressed.Close()
				reader := tar.NewReader(compressed)
				for {
					entry, err := reader.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					check(entry.Name, entry.FileInfo().Mode(), reader)
				}
			}
			want := map[string]string{name: "test executable", "LICENSE": "license", "THIRD_PARTY_NOTICES.md": "notices", "START_HERE.txt": startHere}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("archive contains unexpected or missing distribution files: %v", got)
			}
			if err := writeArchive(first, files, zipFormat); err == nil {
				t.Fatal("overwrote an existing package")
			}
			after, _ := os.ReadFile(first)
			if !bytes.Equal(after, one) {
				t.Fatal("rejected overwrite changed the existing package")
			}
		})
	}
}

func TestChecksumsAreSortedAndCorrect(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"z.zip", "a.tar.gz"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeChecksums(dir, []string{"z.zip", "a.tar.gz"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x  a.tar.gz\n%x  z.zip\n", sha256.Sum256([]byte("a.tar.gz")), sha256.Sum256([]byte("z.zip")))
	if string(got) != want {
		t.Fatalf("unexpected checksum file: %s", got)
	}
}

func TestRejectsNonEmptyOutputAndUnsafeMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := emptyOutputDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := emptyOutputDir(dir); err == nil {
		t.Fatal("accepted nonempty directory")
	}
	if err := emptyOutputDir(filepath.Join(dir, "keep")); err == nil {
		t.Fatal("accepted a regular file as output directory")
	}
	for _, metadata := range [][2]string{{"../../v1.0.0", strings.Repeat("a", 40)}, {"v1.0.0 -X injected", strings.Repeat("a", 40)}, {"v1.0.0", "short"}, {"v1.0.0", strings.Repeat("a", 40) + " -X injected"}} {
		if err := buildRelease(metadata[0], metadata[1], filepath.Join(dir, "new")); err == nil {
			t.Fatal("accepted unsafe metadata")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); !os.IsNotExist(err) {
		t.Fatal("invalid metadata created an output directory")
	}
}

func TestSelectTargetsAndMacOSBundleMetadata(t *testing.T) {
	all, err := selectTargets("all")
	if err != nil || len(all) != 6 {
		t.Fatalf("expected all 6 targets, got %d (%v)", len(all), err)
	}
	wl, err := selectTargets("windows, linux")
	if err != nil || len(wl) != 4 {
		t.Fatalf("expected 4 windows+linux targets, got %d (%v)", len(wl), err)
	}
	mac, err := selectTargets("macos")
	if err != nil || len(mac) != 2 || mac[0].goos != "darwin" || mac[1].goos != "darwin" {
		t.Fatalf("expected 2 macos targets, got %+v (%v)", mac, err)
	}
	if _, err := selectTargets("plan9"); err == nil {
		t.Fatal("expected unknown target error")
	}

	if got := macosAppBundleVersion("v0.2.0-rc.1"); got != "0.2.0" {
		t.Fatalf("macosAppBundleVersion mismatch: %q", got)
	}
	if got := macosAppBundleVersion("v1.0.0"); got != "1.0.0" {
		t.Fatalf("macosAppBundleVersion v1.0.0 mismatch: %q", got)
	}
	plist := renderMacOSInfoPlist("v0.2.0", "6wyndoIin")
	for _, want := range []string{
		"<string>6wyndoIin</string>",
		"<string>0.2.0</string>",
		"<key>CFBundleExecutable</key>\n\t<string>BabelTray</string>",
		"<key>LSUIElement</key>\n\t<true/>",
		"<key>LSMinimumSystemVersion</key>\n\t<string>13.0</string>",
		"<string>Babel.icns</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("Info.plist missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "babel-launcher") {
		t.Fatalf("Info.plist should no longer reference legacy babel-launcher:\n%s", plist)
	}
	plistV1 := renderMacOSInfoPlist("v1.0.0", "6wyndoIin")
	for _, want := range []string{"<string>6wyndoIin</string>", "<string>1.0.0</string>", "<string>BabelTray</string>"} {
		if !strings.Contains(plistV1, want) {
			t.Fatalf("v1.0.0 Info.plist missing %q:\n%s", want, plistV1)
		}
	}

	if got, err := swiftTargetTripleForGoArch("arm64"); err != nil || got != "arm64-apple-macos13.0" {
		t.Fatalf("swiftTargetTripleForGoArch(arm64) = %q, %v", got, err)
	}
	if got, err := swiftTargetTripleForGoArch("amd64"); err != nil || got != "x86_64-apple-macos13.0" {
		t.Fatalf("swiftTargetTripleForGoArch(amd64) = %q, %v", got, err)
	}
	if _, err := swiftTargetTripleForGoArch("386"); err == nil {
		t.Fatal("expected error for unsupported macOS arch")
	}
}

func TestBuildReleaseWithOptionsValidationErrors(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	sha := strings.Repeat("a", 40)
	if err := buildReleaseWithOptions(releaseOptions{commit: sha, out: filepath.Join(dir, "dist")}); err == nil || !strings.Contains(err.Error(), "VERSION") {
		t.Fatalf("expected missing VERSION error, got %v", err)
	}

	if err := buildReleaseWithOptions(releaseOptions{
		version:     "v1.0.0",
		commit:      sha,
		out:         filepath.Join(dir, "dist"),
		targetsSpec: "plan9",
	}); err == nil || !strings.Contains(err.Error(), "unknown target selector") {
		t.Fatalf("expected unknown target selector error, got %v", err)
	}

	if err := buildReleaseWithOptions(releaseOptions{
		version:     "v1.0.0",
		commit:      sha,
		out:         filepath.Join(dir, "dist"),
		targetsSpec: "linux",
	}); err == nil || !strings.Contains(err.Error(), "missing release input") {
		t.Fatalf("expected missing release input error, got %v", err)
	}

	// Create minimal required files, verify buildDMG additionally checks babel.icns,
	// and verify non-empty output dir is rejected.
	for _, rel := range []string{"go.mod", "LICENSE", "docs/THIRD_PARTY_NOTICES.md", "babel-go/main.go"} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("stub"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "darwin" {
		if err := buildReleaseWithOptions(releaseOptions{
			version:     "v1.0.0",
			commit:      sha,
			out:         filepath.Join(dir, "dist"),
			targetsSpec: "macos",
			buildDMG:    true,
		}); err == nil || !strings.Contains(err.Error(), "babel.icns") {
			t.Fatalf("expected missing babel.icns error when -dmg set, got %v", err)
		}
		icnsFull := filepath.Join(dir, "babel-go", "assets", "babel.icns")
		if err := os.MkdirAll(filepath.Dir(icnsFull), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(icnsFull, []byte("stub-icns"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := buildReleaseWithOptions(releaseOptions{
			version:     "v1.0.0",
			commit:      sha,
			out:         filepath.Join(dir, "dist"),
			targetsSpec: "macos",
			buildDMG:    true,
		}); err == nil || !strings.Contains(err.Error(), filepath.Join("macos", "BabelTray", "main.swift")) {
			t.Fatalf("expected missing macos/BabelTray/main.swift error when -dmg set, got %v", err)
		}
	} else {
		if err := buildReleaseWithOptions(releaseOptions{
			version:     "v1.0.0",
			commit:      sha,
			out:         filepath.Join(dir, "dist"),
			targetsSpec: "macos",
			macosSignID: "6wyndoIin",
		}); err == nil || !strings.Contains(err.Error(), "requires running on macOS") {
			t.Fatalf("expected non-darwin signing error, got %v", err)
		}
	}

	nonEmptyOut := filepath.Join(dir, "nonempty")
	if err := os.MkdirAll(nonEmptyOut, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyOut, "existing"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := buildReleaseWithOptions(releaseOptions{
		version:     "v1.0.0",
		commit:      sha,
		out:         nonEmptyOut,
		targetsSpec: "linux",
	}); err == nil || !strings.Contains(err.Error(), "output directory must be empty") {
		t.Fatalf("expected non-empty output error, got %v", err)
	}
}

func TestBabelReleaseCLIDispatchAndSyncManifests(t *testing.T) {
	t.Run("help_and_flag_errors", func(t *testing.T) {
		code, _, stderr := runBabelReleaseCLI(t, "", "-h")
		if code != 0 || !strings.Contains(stderr, "-sync-manifests-from") {
			t.Fatalf("expected help exit 0 with flags on stderr, got code=%d stderr=%q", code, stderr)
		}

		code, _, _ = runBabelReleaseCLI(t, "", "-unknown-flag")
		if code != 2 {
			t.Fatalf("expected exit 2 for unknown flag, got %d", code)
		}

		code, _, stderr = runBabelReleaseCLI(t, "", "extra-positional")
		if code != 1 || !strings.Contains(stderr, "unexpected positional arguments") {
			t.Fatalf("expected positional arg rejection, got code=%d stderr=%q", code, stderr)
		}

		code, _, stderr = runBabelReleaseCLI(t, t.TempDir(), "-version", "bad", "-commit", strings.Repeat("a", 40))
		if code != 1 || !strings.Contains(stderr, "release:") {
			t.Fatalf("expected release error prefix, got code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("sync_manifests_cli", func(t *testing.T) {
		workDir := t.TempDir()
		sumsPath := filepath.Join(workDir, "SHA256SUMS")
		sumsText := strings.Join([]string{
			strings.Repeat("1", 64) + "  babel_v1.2.3_linux_amd64.tar.gz",
			strings.Repeat("2", 64) + "  babel_v1.2.3_linux_arm64.tar.gz",
			strings.Repeat("3", 64) + "  babel_v1.2.3_macos_amd64.tar.gz",
			strings.Repeat("4", 64) + "  babel_v1.2.3_macos_arm64.tar.gz",
			strings.Repeat("5", 64) + "  babel_v1.2.3_windows_amd64.zip",
			strings.Repeat("6", 64) + "  babel_v1.2.3_windows_arm64.zip",
		}, "\n") + "\n"
		if err := os.WriteFile(sumsPath, []byte(sumsText), 0644); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(workDir, "manifests")
		code, _, stderr := runBabelReleaseCLI(t, workDir,
			"-sync-manifests-from", sumsPath,
			"-manifests-version", "v1.2.3",
			"-manifests-dir", outDir,
		)
		if code != 0 || stderr != "" {
			t.Fatalf("sync manifests CLI failed: code=%d stderr=%q", code, stderr)
		}
		rbRaw, err := os.ReadFile(filepath.Join(outDir, "babel-compiler.rb"))
		if err != nil || !strings.Contains(string(rbRaw), `version "1.2.3"`) {
			t.Fatalf("unexpected synced Homebrew formula: err=%v body=%s", err, rbRaw)
		}
		scoopRaw, err := os.ReadFile(filepath.Join(outDir, "babel-compiler.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc scoopManifestDoc
		if err := json.Unmarshal(scoopRaw, &doc); err != nil || doc.Version != "1.2.3" {
			t.Fatalf("unexpected synced Scoop manifest: err=%v doc=%+v", err, doc)
		}

		// Omitting -manifests-version falls back to -version or VERSION file in cwd.
		if err := os.WriteFile(filepath.Join(workDir, "VERSION"), []byte("v1.2.3\n"), 0644); err != nil {
			t.Fatal(err)
		}
		outFallback := filepath.Join(workDir, "manifests-version-file")
		code, _, stderr = runBabelReleaseCLI(t, workDir,
			"-sync-manifests-from", sumsPath,
			"-manifests-dir", outFallback,
		)
		if code != 0 || stderr != "" {
			t.Fatalf("sync manifests fallback to VERSION failed: code=%d stderr=%q", code, stderr)
		}

		code, _, stderr = runBabelReleaseCLI(t, workDir, "-sync-manifests-from", filepath.Join(workDir, "missing"))
		if code != 1 || !strings.Contains(stderr, "sync manifests:") {
			t.Fatalf("expected sync manifests error, got code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("stage_installers_cli", func(t *testing.T) {
		repoRoot := repoRootPath(t)
		outDir := filepath.Join(t.TempDir(), "dist")
		code, _, stderr := runBabelReleaseCLI(t, repoRoot, "-stage-installers-dir", outDir)
		if code != 0 || stderr != "" {
			t.Fatalf("stage installers CLI failed: code=%d stderr=%q", code, stderr)
		}
		shInfo, err := os.Stat(filepath.Join(outDir, "install.sh"))
		if err != nil {
			t.Fatalf("missing staged install.sh: %v", err)
		}
		if runtime.GOOS != "windows" && shInfo.Mode().Perm()&0111 == 0 {
			t.Fatalf("staged install.sh is not executable: mode=%o", shInfo.Mode().Perm())
		}
		if psInfo, err := os.Stat(filepath.Join(outDir, "install.ps1")); err != nil || psInfo.Size() == 0 {
			t.Fatalf("missing or empty staged install.ps1: err=%v", err)
		}

		// #23: Pre-existing 0644 dist/install.sh must have +x (0755) explicitly restored.
		if runtime.GOOS != "windows" {
			stagedSh := filepath.Join(outDir, "install.sh")
			if err := os.Chmod(stagedSh, 0644); err != nil {
				t.Fatal(err)
			}
			code, _, stderr = runBabelReleaseCLI(t, repoRoot, "-stage-installers-dir", outDir)
			if code != 0 || stderr != "" {
				t.Fatalf("re-stage installers over 0644 install.sh failed: code=%d stderr=%q", code, stderr)
			}
			shInfo, err = os.Stat(stagedSh)
			if err != nil {
				t.Fatalf("stat re-staged install.sh: %v", err)
			}
			if shInfo.Mode().Perm() != 0755 {
				t.Fatalf("expected 0755 on pre-existing 0644 install.sh, got %o", shInfo.Mode().Perm())
			}
		}

		// Reject CRLF in install.sh
		badDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badDir, "install.sh"), []byte("#!/bin/sh\r\necho hi\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badDir, "install.ps1"), []byte("# ok\n"), 0644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr = runBabelReleaseCLI(t, badDir, "-stage-installers-dir", filepath.Join(badDir, "out"))
		if code != 1 || !strings.Contains(stderr, "stage installers:") {
			t.Fatalf("expected CRLF stage installers error, got code=%d stderr=%q", code, stderr)
		}
	})
}

