package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRootPath(t *testing.T, rel ...string) string {
	t.Helper()
	parts := append([]string{"..", ".."}, rel...)
	return filepath.Join(parts...)
}

func readRepoFile(t *testing.T, rel ...string) string {
	t.Helper()
	path := repoRootPath(t, rel...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestDocsHaveNoRemovedOpenAICompilerFallbackClaims(t *testing.T) {
	docFiles := [][]string{
		{"AGENTS.md"},
		{"README.md"},
		{"README.zh-CN.md"},
		{"PRODUCT.md"},
		{"docs", "usage", "proxy-quickstart.md"},
		{"docs", "usage", "validation.md"},
		{"docs", "usage", "reference.md"},
		{"docs", "usage", "reference.zh-CN.md"},
	}
	bannedPhrases := []string{
		"可回退编译地址",
		"forwards OpenAI requests to the *compiler model's* address",
		"requests went to the compiler model's address",
		"落到编译模型地址",
		"从编译请求 URL 推导",
		"沿用现有回退规则",
		"OpenAI 代理未指定基址时原样使用编译请求 URL",
	}

	for _, rel := range docFiles {
		body := readRepoFile(t, rel...)
		for _, phrase := range bannedPhrases {
			if strings.Contains(body, phrase) {
				t.Errorf("%s still contains removed OpenAI compiler fallback claim %q", filepath.Join(rel...), phrase)
			}
		}
	}
}

func TestAgentsDocCoversCurrentCLIAndProxyBehavior(t *testing.T) {
	agents := readRepoFile(t, "AGENTS.md")

	requiredSnippets := []struct {
		topic   string
		snippet string
	}{
		{"explicit OpenAI upstream flag", "-upstream-openai"},
		{"explicit missing-upstream HTTP 400", "HTTP 400"},
		{"doctor explicit upstream marker", "显式配置"},
		{"doctor missing upstream marker", "需覆盖"},
		{"custom-port wrap command", "babel wrap -serve"},
		{"custom-port doctor command", "babel doctor -serve"},
		{"decoupled upstream test endpoint", "/api/test/upstream"},
		{"decoupled compiler test endpoint", "/api/test/compiler"},
		{"decoupled proxy chain test endpoint", "/api/test/proxy"},
		{"graded partial proxy test status", "partial"},
		{"Dry-Run Lab endpoint", "/api/dry-run/lab"},
		{"Dry-Run Lab stop passthrough behavior", "passthrough"},
		{"Dry-Run Lab enable_compression behavior", "enable_compression"},
		{"Cost Ledger endpoint", "/api/ledger"},
		{"local_only strategy preset", "local_only"},
		{"instant strategy preset", "instant"},
		{"balanced strategy preset", "balanced"},
		{"custom strategy preset", "custom"},
	}

	for _, req := range requiredSnippets {
		if !strings.Contains(agents, req.snippet) {
			t.Errorf("AGENTS.md missing %s (%q)", req.topic, req.snippet)
		}
	}
}

func TestVersionAndPackagingManifestsStayAligned(t *testing.T) {
	version := strings.TrimSpace(readRepoFile(t, "VERSION"))
	if !versionPattern.MatchString(version) {
		t.Fatalf("VERSION %q does not match required vX.Y.Z[-suffix] format", version)
	}
	bareVersion := strings.TrimPrefix(version, "v")

	homebrew := readRepoFile(t, "packaging", "homebrew", "babel-compiler.rb")
	wantFormulaVersion := `version "` + bareVersion + `"`
	if !strings.Contains(homebrew, wantFormulaVersion) {
		t.Errorf("packaging/homebrew/babel-compiler.rb missing %s to match VERSION %s", wantFormulaVersion, version)
	}

	scoopRaw := readRepoFile(t, "packaging", "scoop", "babel-compiler.json")
	var scoop scoopManifestDoc
	if err := json.Unmarshal([]byte(scoopRaw), &scoop); err != nil {
		t.Fatalf("parse packaging/scoop/babel-compiler.json: %v", err)
	}
	if scoop.Version != bareVersion {
		t.Errorf("packaging/scoop/babel-compiler.json version=%q, want %q (from VERSION %s)", scoop.Version, bareVersion, version)
	}
	wantWinAmd := "/download/" + version + "/babel_" + version + "_windows_amd64.zip"
	wantWinArm := "/download/" + version + "/babel_" + version + "_windows_arm64.zip"
	if !strings.Contains(scoop.Architecture.AMD64.URL, wantWinAmd) {
		t.Errorf("scoop 64bit URL %q does not match VERSION %s", scoop.Architecture.AMD64.URL, version)
	}
	if !strings.Contains(scoop.Architecture.ARM64.URL, wantWinArm) {
		t.Errorf("scoop arm64 URL %q does not match VERSION %s", scoop.Architecture.ARM64.URL, version)
	}
}

func TestCIAndReleaseWorkflowGateAlignment(t *testing.T) {
	ci := readRepoFile(t, ".github", "workflows", "ci.yml")
	for _, want := range []string{
		"workflow_call:",
		"min_golden_reviewed:",
		"benchmark --enforce-gates",
		"benchmark --golden-only --enforce-gates",
		"benchmark review-status --min-golden-reviewed",
		"Informational Only",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf(".github/workflows/ci.yml missing %q", want)
		}
	}

	release := readRepoFile(t, ".github", "workflows", "release.yml")
	for _, want := range []string{
		"uses: ./.github/workflows/ci.yml",
		"needs: [verify]",
		"needs: [verify, build-web]",
		"needs: [verify, build-web, build-linux-windows, build-macos]",
	} {
		if !strings.Contains(release, want) {
			t.Errorf(".github/workflows/release.yml missing %q", want)
		}
	}
}

var (
	inlineCodeSpanRE = regexp.MustCompile("`[^`]*`")
	markdownLinkRE   = regexp.MustCompile(`!?\[[^\]]*\]\(([^)]+)\)`)
)

func TestDocsHaveNoBrokenRelativeLinks(t *testing.T) {
	rootAbs, err := filepath.Abs(repoRootPath(t))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	var files []string
	readmeMatches, err := filepath.Glob(filepath.Join(rootAbs, "README*.md"))
	if err != nil {
		t.Fatalf("glob README*.md: %v", err)
	}
	files = append(files, readmeMatches...)
	for _, name := range []string{"AGENTS.md", "PRODUCT.md", "DESIGN.md", "llms.txt"} {
		files = append(files, filepath.Join(rootAbs, name))
	}
	docsDir := filepath.Join(rootAbs, "docs")
	if err := filepath.WalkDir(docsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".md") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk docs/: %v", err)
	}

	checkedLinks := 0
	for _, filePath := range files {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("read %s: %v", filePath, err)
		}
		relDoc, _ := filepath.Rel(rootAbs, filePath)
		lines := strings.Split(string(raw), "\n")
		inFence := false
		fenceChar := byte(0)
		for idx, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				ch := trimmed[0]
				if !inFence {
					inFence = true
					fenceChar = ch
				} else if ch == fenceChar {
					inFence = false
					fenceChar = 0
				}
				continue
			}
			if inFence {
				continue
			}
			sanitized := inlineCodeSpanRE.ReplaceAllString(line, "")
			for _, m := range markdownLinkRE.FindAllStringSubmatch(sanitized, -1) {
				rawTarget := strings.TrimSpace(m[1])
				if rawTarget == "" {
					continue
				}
				if strings.HasPrefix(rawTarget, "<") {
					if end := strings.IndexByte(rawTarget, '>'); end > 1 {
						rawTarget = rawTarget[1:end]
					}
				} else if sp := strings.IndexAny(rawTarget, " \t"); sp > 0 {
					rawTarget = rawTarget[:sp]
				}
				lower := strings.ToLower(rawTarget)
				if strings.HasPrefix(rawTarget, "#") ||
					strings.HasPrefix(lower, "http://") ||
					strings.HasPrefix(lower, "https://") ||
					strings.HasPrefix(lower, "mailto:") ||
					strings.HasPrefix(lower, "tel:") ||
					strings.HasPrefix(lower, "data:") {
					continue
				}
				targetPath := rawTarget
				if hash := strings.IndexByte(targetPath, '#'); hash >= 0 {
					targetPath = targetPath[:hash]
				}
				if query := strings.IndexByte(targetPath, '?'); query >= 0 {
					targetPath = targetPath[:query]
				}
				if targetPath == "" {
					continue
				}
				resolved := filepath.Clean(filepath.Join(filepath.Dir(filePath), filepath.FromSlash(targetPath)))
				relResolved, relErr := filepath.Rel(rootAbs, resolved)
				if relErr != nil || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) {
					t.Errorf("%s:%d relative link %q escapes repository root", relDoc, idx+1, rawTarget)
					continue
				}
				if _, statErr := os.Stat(resolved); statErr != nil {
					t.Errorf("%s:%d broken relative link %q (resolved %s: %v)", relDoc, idx+1, rawTarget, relResolved, statErr)
				}
				checkedLinks++
			}
		}
	}
	if checkedLinks == 0 {
		t.Fatal("expected to check at least one relative markdown link")
	}
}
