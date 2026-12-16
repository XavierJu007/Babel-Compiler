package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var sha256HexPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

type scoopArchitectureEntry struct {
	URL  string `json:"url"`
	Hash string `json:"hash,omitempty"`
}

type scoopManifestDoc struct {
	Version      string `json:"version"`
	Description  string `json:"description"`
	Homepage     string `json:"homepage"`
	License      string `json:"license"`
	Architecture struct {
		AMD64 scoopArchitectureEntry `json:"64bit"`
		ARM64 scoopArchitectureEntry `json:"arm64"`
	} `json:"architecture"`
	Bin        string `json:"bin"`
	Checkver   string `json:"checkver"`
	Autoupdate struct {
		Architecture struct {
			AMD64 scoopArchitectureEntry `json:"64bit"`
			ARM64 scoopArchitectureEntry `json:"arm64"`
		} `json:"architecture"`
		Hash struct {
			URL string `json:"url"`
		} `json:"hash"`
	} `json:"autoupdate"`
}

func parseSHA256Sums(content string) (map[string]string, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make(map[string]string)
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if len(line) <= 65 {
			return nil, fmt.Errorf("checksum line %d is malformed", i+1)
		}
		hexPart := line[:64]
		if !sha256HexPattern.MatchString(hexPart) {
			return nil, fmt.Errorf("checksum line %d has invalid SHA256 digest", i+1)
		}
		if line[64] != ' ' && line[64] != '\t' {
			return nil, fmt.Errorf("checksum line %d missing whitespace separator", i+1)
		}
		name := strings.TrimSpace(line[64:])
		name = strings.TrimPrefix(name, "*")
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
			return nil, fmt.Errorf("checksum line %d has invalid filename %q", i+1, name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("duplicate checksum entry %q", name)
		}
		out[name] = strings.ToLower(hexPart)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("checksum file contains no entries")
	}
	return out, nil
}

func requireArchiveChecksum(sums map[string]string, archiveName string) (string, error) {
	hex, ok := sums[archiveName]
	if !ok || !sha256HexPattern.MatchString(hex) {
		return "", fmt.Errorf("missing valid SHA256 checksum for archive %s", archiveName)
	}
	return strings.ToLower(hex), nil
}

func renderHomebrewFormula(version string, sums map[string]string) (string, error) {
	version = strings.TrimSpace(version)
	if !versionPattern.MatchString(version) {
		return "", fmt.Errorf("invalid version %q for Homebrew formula; expected vX.Y.Z[-suffix]", version)
	}
	bareVersion := strings.TrimPrefix(version, "v")
	macArm, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_macos_arm64.tar.gz", version))
	if err != nil {
		return "", err
	}
	macAmd, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_macos_amd64.tar.gz", version))
	if err != nil {
		return "", err
	}
	linArm, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_linux_arm64.tar.gz", version))
	if err != nil {
		return "", err
	}
	linAmd, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_linux_amd64.tar.gz", version))
	if err != nil {
		return "", err
	}

	return fmt.Sprintf(`class BabelCompiler < Formula
  desc "Semantic prompt compiler & self-explanatory transparent LLM proxy"
  homepage "https://github.com/XavierJu007/Babel-Compiler"
  version %q
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_arm64.tar.gz"
      sha256 %q
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_macos_amd64.tar.gz"
      sha256 %q
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_arm64.tar.gz"
      sha256 %q
    else
      url "https://github.com/XavierJu007/Babel-Compiler/releases/download/v#{version}/babel_v#{version}_linux_amd64.tar.gz"
      sha256 %q
    end
  end

  def install
    bin.install "babel"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/babel version")
    assert_match version.to_s, shell_output("#{bin}/babel --version")
  end
end
`, bareVersion, macArm, macAmd, linArm, linAmd), nil
}

func renderScoopManifest(version string, sums map[string]string) (string, error) {
	version = strings.TrimSpace(version)
	if !versionPattern.MatchString(version) {
		return "", fmt.Errorf("invalid version %q for Scoop manifest; expected vX.Y.Z[-suffix]", version)
	}
	bareVersion := strings.TrimPrefix(version, "v")
	winAmd, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_windows_amd64.zip", version))
	if err != nil {
		return "", err
	}
	winArm, err := requireArchiveChecksum(sums, fmt.Sprintf("babel_%s_windows_arm64.zip", version))
	if err != nil {
		return "", err
	}

	var doc scoopManifestDoc
	doc.Version = bareVersion
	doc.Description = "Semantic prompt compiler & self-explanatory transparent LLM proxy"
	doc.Homepage = "https://github.com/XavierJu007/Babel-Compiler"
	doc.License = "MIT"
	doc.Architecture.AMD64 = scoopArchitectureEntry{
		URL:  fmt.Sprintf("https://github.com/XavierJu007/Babel-Compiler/releases/download/%s/babel_%s_windows_amd64.zip", version, version),
		Hash: "sha256:" + winAmd,
	}
	doc.Architecture.ARM64 = scoopArchitectureEntry{
		URL:  fmt.Sprintf("https://github.com/XavierJu007/Babel-Compiler/releases/download/%s/babel_%s_windows_arm64.zip", version, version),
		Hash: "sha256:" + winArm,
	}
	doc.Bin = "babel.exe"
	doc.Checkver = "github"
	doc.Autoupdate.Architecture.AMD64 = scoopArchitectureEntry{
		URL: "https://github.com/XavierJu007/Babel-Compiler/releases/download/v$version/babel_v$version_windows_amd64.zip",
	}
	doc.Autoupdate.Architecture.ARM64 = scoopArchitectureEntry{
		URL: "https://github.com/XavierJu007/Babel-Compiler/releases/download/v$version/babel_v$version_windows_arm64.zip",
	}
	doc.Autoupdate.Hash.URL = "$baseurl/SHA256SUMS"

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func validateHomebrewFormula(version, rb string) error {
	bareVersion := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if strings.Contains(rb, "\r\n") {
		return fmt.Errorf("rendered Homebrew formula contains CRLF line endings")
	}
	if strings.Contains(rb, "REPLACE_WITH") || strings.Contains(rb, "# sha256") {
		return fmt.Errorf("rendered Homebrew formula contains unresolved SHA256 placeholders")
	}
	for _, want := range []string{
		fmt.Sprintf(`version %q`, bareVersion),
		`shell_output("#{bin}/babel version")`,
		`shell_output("#{bin}/babel --version")`,
	} {
		if !strings.Contains(rb, want) {
			return fmt.Errorf("rendered Homebrew formula missing %s", want)
		}
	}
	return nil
}

func validateScoopManifest(version, scoopJSON string) error {
	bareVersion := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if strings.Contains(scoopJSON, "REPLACE_WITH") {
		return fmt.Errorf("rendered Scoop manifest contains unresolved SHA256 placeholders")
	}
	var doc scoopManifestDoc
	if err := json.Unmarshal([]byte(scoopJSON), &doc); err != nil {
		return fmt.Errorf("rendered Scoop manifest is invalid JSON: %w", err)
	}
	if doc.Version != bareVersion {
		return fmt.Errorf("rendered Scoop manifest version=%q, want %q", doc.Version, bareVersion)
	}
	for arch, hash := range map[string]string{
		"64bit": doc.Architecture.AMD64.Hash,
		"arm64": doc.Architecture.ARM64.Hash,
	} {
		hexPart := strings.TrimPrefix(hash, "sha256:")
		if !strings.HasPrefix(hash, "sha256:") || !sha256HexPattern.MatchString(hexPart) {
			return fmt.Errorf("rendered Scoop manifest has invalid %s hash %q", arch, hash)
		}
	}
	if doc.Autoupdate.Hash.URL != "$baseurl/SHA256SUMS" {
		return fmt.Errorf("rendered Scoop manifest has unexpected autoupdate hash URL %q", doc.Autoupdate.Hash.URL)
	}
	return nil
}

func syncPackageManifests(checksumsPath, version, homebrewOutPath, scoopOutPath string) error {
	version = strings.TrimSpace(version)
	if version == "" {
		data, err := os.ReadFile("VERSION")
		if err != nil {
			return fmt.Errorf("read VERSION from repository root: %w", err)
		}
		version = strings.TrimSpace(string(data))
	}
	rawSums, err := os.ReadFile(checksumsPath)
	if err != nil {
		return fmt.Errorf("read checksums %s: %w", checksumsPath, err)
	}
	sums, err := parseSHA256Sums(string(rawSums))
	if err != nil {
		return err
	}
	rb, err := renderHomebrewFormula(version, sums)
	if err != nil {
		return err
	}
	if err := validateHomebrewFormula(version, rb); err != nil {
		return err
	}
	scoopJSON, err := renderScoopManifest(version, sums)
	if err != nil {
		return err
	}
	if err := validateScoopManifest(version, scoopJSON); err != nil {
		return err
	}
	for _, out := range []struct {
		path string
		body string
	}{
		{homebrewOutPath, rb},
		{scoopOutPath, scoopJSON},
	} {
		if err := os.MkdirAll(filepath.Dir(out.path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(out.path, []byte(out.body), 0644); err != nil {
			return err
		}
	}
	return nil
}
