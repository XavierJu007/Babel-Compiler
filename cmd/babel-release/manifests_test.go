package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSHA256SumsValidAndInvalid(t *testing.T) {
	a := strings.Repeat("a", 64)
	b := strings.Repeat("B", 64)
	content := a + "  babel_v1.1.0_linux_amd64.tar.gz\r\n\r\n" + b + " *babel_v1.1.0_windows_amd64.zip\n"
	got, err := parseSHA256Sums(content)
	if err != nil {
		t.Fatalf("parseSHA256Sums valid: %v", err)
	}
	if got["babel_v1.1.0_linux_amd64.tar.gz"] != a {
		t.Fatalf("unexpected linux hash: %q", got["babel_v1.1.0_linux_amd64.tar.gz"])
	}
	if got["babel_v1.1.0_windows_amd64.zip"] != strings.ToLower(b) {
		t.Fatalf("expected lowercase normalized hash, got %q", got["babel_v1.1.0_windows_amd64.zip"])
	}

	invalidCases := []string{
		"",
		"not-a-hash  file.zip\n",
		strings.Repeat("g", 64) + "  file.zip\n",
		a + "  ../evil.zip\n",
		a + "  dup.zip\n" + a + "  dup.zip\n",
	}
	for _, tc := range invalidCases {
		if _, err := parseSHA256Sums(tc); err == nil {
			t.Fatalf("expected error for invalid checksums %q", tc)
		}
	}
}

func TestSyncPackageManifestsAndRejectsMissingArchive(t *testing.T) {
	dir := t.TempDir()
	hMacArm := strings.Repeat("1", 64)
	hMacAmd := strings.Repeat("2", 64)
	hLinArm := strings.Repeat("3", 64)
	hLinAmd := strings.Repeat("4", 64)
	hWinAmd := strings.Repeat("5", 64)
	hWinArm := strings.Repeat("6", 64)

	sumsText := strings.Join([]string{
		hLinAmd + "  babel_v1.1.0_linux_amd64.tar.gz",
		hLinArm + "  babel_v1.1.0_linux_arm64.tar.gz",
		hMacAmd + "  babel_v1.1.0_macos_amd64.tar.gz",
		hMacArm + "  babel_v1.1.0_macos_arm64.tar.gz",
		hWinAmd + "  babel_v1.1.0_windows_amd64.zip",
		hWinArm + "  babel_v1.1.0_windows_arm64.zip",
	}, "\n") + "\n"

	sumsPath := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, []byte(sumsText), 0644); err != nil {
		t.Fatal(err)
	}
	rbOut := filepath.Join(dir, "out", "babel-compiler.rb")
	scoopOut := filepath.Join(dir, "out", "babel-compiler.json")
	if err := syncPackageManifests(sumsPath, "v1.1.0", rbOut, scoopOut); err != nil {
		t.Fatalf("syncPackageManifests: %v", err)
	}

	rbBytes, err := os.ReadFile(rbOut)
	if err != nil {
		t.Fatal(err)
	}
	rb := string(rbBytes)
	if strings.Contains(rb, "REPLACE_WITH") || strings.Contains(rb, "# sha256") || strings.Contains(rb, "\r\n") {
		t.Fatalf("Homebrew formula still contains placeholder/commented hash/CRLF:\n%s", rb)
	}
	for _, want := range []string{
		`version "1.1.0"`,
		`sha256 "` + hMacArm + `"`,
		`sha256 "` + hLinAmd + `"`,
		`assert_match version.to_s, shell_output("#{bin}/babel version")`,
		`assert_match version.to_s, shell_output("#{bin}/babel --version")`,
	} {
		if !strings.Contains(rb, want) {
			t.Fatalf("Homebrew formula missing %q:\n%s", want, rb)
		}
	}

	scoopBytes, err := os.ReadFile(scoopOut)
	if err != nil {
		t.Fatal(err)
	}
	scoop := string(scoopBytes)
	if strings.Contains(scoop, "REPLACE_WITH") {
		t.Fatalf("Scoop manifest still contains placeholder:\n%s", scoop)
	}
	var doc scoopManifestDoc
	if err := json.Unmarshal(scoopBytes, &doc); err != nil {
		t.Fatalf("Scoop manifest invalid JSON: %v", err)
	}
	if doc.Version != "1.1.0" || doc.Architecture.AMD64.Hash != "sha256:"+hWinAmd || doc.Architecture.ARM64.Hash != "sha256:"+hWinArm {
		t.Fatalf("unexpected Scoop manifest doc: %+v", doc)
	}
	if doc.Autoupdate.Hash.URL != "$baseurl/SHA256SUMS" || !strings.Contains(doc.Autoupdate.Architecture.AMD64.URL, "$version") {
		t.Fatalf("autoupdate templates altered: %+v", doc.Autoupdate)
	}

	// Reject missing target archive
	incompletePath := filepath.Join(dir, "INCOMPLETE_SUMS")
	if err := os.WriteFile(incompletePath, []byte(hWinAmd+"  babel_v1.1.0_windows_amd64.zip\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := syncPackageManifests(incompletePath, "v1.1.0", rbOut, scoopOut); err == nil {
		t.Fatal("expected error when archive checksum is missing")
	}
}

func TestValidateManifestsAndCheckedInFormulaTestBlock(t *testing.T) {
	if err := validateHomebrewFormula("v1.0.0", "class BabelCompiler < Formula\n  version \"1.0.0\"\n  sha256 \"REPLACE_WITH\"\nend\n"); err == nil {
		t.Fatal("expected placeholder rejection for Homebrew formula")
	}
	if err := validateHomebrewFormula("v1.0.0", "class BabelCompiler < Formula\r\n  version \"1.0.0\"\r\nend\r\n"); err == nil {
		t.Fatal("expected CRLF rejection for Homebrew formula")
	}
	if err := validateScoopManifest("v1.0.0", `{"version":"1.0.0","architecture":{"64bit":{"hash":"sha256:REPLACE_WITH"}}}`); err == nil {
		t.Fatal("expected placeholder rejection for Scoop manifest")
	}

	checkedInRB := readRepoFile(t, "packaging", "homebrew", "babel-compiler.rb")
	for _, want := range []string{
		`shell_output("#{bin}/babel version")`,
		`shell_output("#{bin}/babel --version")`,
	} {
		if !strings.Contains(checkedInRB, want) {
			t.Errorf("packaging/homebrew/babel-compiler.rb missing %q", want)
		}
	}
}
