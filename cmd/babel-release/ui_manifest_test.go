package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRelativeSHA256ManifestValidAndInvalid(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("F", 64)
	content := h1 + "  index.html\r\n" + h2 + " *assets/app-123.js\n\n"
	got, err := parseRelativeSHA256Manifest(content)
	if err != nil {
		t.Fatalf("parseRelativeSHA256Manifest valid: %v", err)
	}
	if got["index.html"] != h1 {
		t.Fatalf("unexpected index.html hash: %q", got["index.html"])
	}
	if got["assets/app-123.js"] != strings.ToLower(h2) {
		t.Fatalf("expected lowercase normalized hash, got %q", got["assets/app-123.js"])
	}

	invalid := []string{
		"",
		"short  index.html\n",
		strings.Repeat("z", 64) + "  index.html\n",
		h1 + "  ../escape.js\n",
		h1 + "  /abs/index.html\n",
		h1 + "  assets\\win.js\n",
		h1 + "  ./index.html\n",
		h1 + "  index.html\n" + h1 + "  index.html\n",
	}
	for _, tc := range invalid {
		if _, err := parseRelativeSHA256Manifest(tc); err == nil {
			t.Fatalf("expected error for invalid ui manifest %q", tc)
		}
	}
}

func TestVerifyUIDistManifestStrictChecks(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "dist")
	if err := os.MkdirAll(filepath.Join(uiDir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><div id=\"root\"></div>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "index-abc.js"), []byte("console.log('babel');"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "index-abc.css"), []byte("body{}"), 0644); err != nil {
		t.Fatal(err)
	}

	_, manifestBody, err := computeDirSHA256Manifest(uiDir)
	if err != nil {
		t.Fatalf("computeDirSHA256Manifest: %v", err)
	}
	manifestPath := filepath.Join(dir, "WEB_UI_SHA256SUMS")
	if err := os.WriteFile(manifestPath, []byte(manifestBody), 0644); err != nil {
		t.Fatal(err)
	}

	if err := verifyUIDistManifest(uiDir, manifestPath); err != nil {
		t.Fatalf("expected valid ui dist verification, got: %v", err)
	}

	// Extra unexpected file must fail.
	extra := filepath.Join(uiDir, "assets", "stale.js")
	if err := os.WriteFile(extra, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUIDistManifest(uiDir, manifestPath); err == nil || !strings.Contains(err.Error(), "unexpected file") {
		t.Fatalf("expected unexpected file error, got: %v", err)
	}
	_ = os.Remove(extra)

	// Modified content must fail.
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "index-abc.js"), []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUIDistManifest(uiDir, manifestPath); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected digest mismatch error, got: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "index-abc.js"), []byte("console.log('babel');"), 0644); err != nil {
		t.Fatal(err)
	}

	// Missing expected file must fail.
	if err := os.Remove(filepath.Join(uiDir, "assets", "index-abc.css")); err != nil {
		t.Fatal(err)
	}
	if err := verifyUIDistManifest(uiDir, manifestPath); err == nil || !strings.Contains(err.Error(), "missing expected file") {
		t.Fatalf("expected missing file error, got: %v", err)
	}

	// Manifest lacking index.html must fail.
	noIndexManifest := filepath.Join(dir, "NO_INDEX")
	if err := os.WriteFile(noIndexManifest, []byte(strings.Repeat("a", 64)+"  assets/index-abc.js\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUIDistManifest(uiDir, noIndexManifest); err == nil || !strings.Contains(err.Error(), "index.html") {
		t.Fatalf("expected missing index.html error, got: %v", err)
	}

	// Symlink inside ui dist must fail.
	symlinkPath := filepath.Join(uiDir, "assets", "link.js")
	if err := os.Symlink(filepath.Join(uiDir, "index.html"), symlinkPath); err != nil {
		t.Skipf("symlink unsupported on host: %v", err)
	}
	if err := verifyUIDistManifest(uiDir, manifestPath); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected disallowed symlink error, got: %v", err)
	}
}

func TestBuildReleaseRejectsMismatchedUIManifest(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	for _, rel := range []string{"go.mod", "LICENSE", "docs/THIRD_PARTY_NOTICES.md", "babel-go/main.go", "babel-go/ui/dist/index.html"} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("stub"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	badManifest := filepath.Join(dir, "WEB_UI_SHA256SUMS")
	if err := os.WriteFile(badManifest, []byte(strings.Repeat("0", 64)+"  index.html\n"), 0644); err != nil {
		t.Fatal(err)
	}
	err = buildReleaseWithOptions(releaseOptions{
		version:          "v1.8.0",
		commit:           strings.Repeat("a", 40),
		out:              filepath.Join(dir, "dist"),
		targetsSpec:      "linux",
		verifyUIManifest: badManifest,
	})
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected ui manifest mismatch error before build, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(statErr) {
		t.Fatal("failed ui manifest check should not create output dir")
	}
}
