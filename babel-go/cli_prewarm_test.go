package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIPrewarmAutoDiscoveryPopulatesCacheAndReusesOnSecondRun(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	wsDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wsDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// Create AGENTS.md and .github/copilot-instructions.md in CWD.
	agentsContent := "# Project Rules\n" + strings.Repeat("Always inspect callers via `read_file` before editing code and NEVER run `git push --force`.\n", 8)
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte(agentsContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, ".github"), 0755); err != nil {
		t.Fatal(err)
	}
	copilotContent := "# Copilot Instructions\n" + strings.Repeat("Always run `go test -race ./...` and preserve `--strict` CLI flags without silent fallbacks.\n", 8)
	if err := os.WriteFile(filepath.Join(wsDir, ".github", "copilot-instructions.md"), []byte(copilotContent), 0644); err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.Contains(body.Messages[1].Content, "read_file") {
			writeModelContent(w, "Rules: inspect callers via `read_file`; NEVER `git push --force`")
			return
		}
		writeModelContent(w, "Copilot: run `go test -race ./...`; keep `--strict`")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k-prewarm", BaseURL: srv.URL, Model: "mock-compiler", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run discovers both files with zero LLM calls.
	var dryOut, dryErr bytes.Buffer
	code := runCLIPrewarm([]string{"--dry-run", "--json", "--domain", "code"}, &dryOut, &dryErr)
	if code != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s stdout=%s", code, dryErr.String(), dryOut.String())
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("dry-run must not invoke LLM, got %d calls", llmCalls.Load())
	}
	var drySum prewarmSummary
	if err := json.Unmarshal(dryOut.Bytes(), &drySum); err != nil {
		t.Fatalf("invalid dry-run JSON: %v\n%s", err, dryOut.String())
	}
	if !drySum.DryRun || !drySum.AutoDiscovered || drySum.TotalFiles != 2 {
		t.Fatalf("unexpected dry-run summary: %+v", drySum)
	}
	if len(drySum.Domains) != 1 || drySum.Domains[0] != "coding-agent" {
		t.Fatalf("expected --domain code to normalize to coding-agent, got %v", drySum.Domains)
	}

	// 2. Real prewarm compiles both files and writes persistent disk cache.
	var out1, err1 bytes.Buffer
	code = runCLIPrewarm([]string{"--domain", "code", "--json"}, &out1, &err1)
	if code != 0 {
		t.Fatalf("prewarm exit=%d stderr=%s stdout=%s", code, err1.String(), out1.String())
	}
	var sum1 prewarmSummary
	if err := json.Unmarshal(out1.Bytes(), &sum1); err != nil {
		t.Fatalf("invalid prewarm JSON: %v", err)
	}
	if sum1.CompiledFiles != 2 || sum1.FailedFiles != 0 || sum1.TotalSavedTokens <= 0 {
		t.Fatalf("expected 2 compiled files with positive savings, got %+v", sum1)
	}
	if llmCalls.Load() != 2 {
		t.Fatalf("expected 2 LLM calls on cold prewarm, got %d", llmCalls.Load())
	}

	// Verify disk cache file actually exists and reloads cleanly after clearing memory cache.
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false
	cacheMutex.Unlock()

	// 3. Second prewarm run reloads persisted disk cache -> 100% cache hits, 0 new LLM calls!
	var out2, err2 bytes.Buffer
	code = runCLIPrewarm([]string{"--domain", "code", "--json"}, &out2, &err2)
	if code != 0 {
		t.Fatalf("second prewarm exit=%d stderr=%s", code, err2.String())
	}
	var sum2 prewarmSummary
	if err := json.Unmarshal(out2.Bytes(), &sum2); err != nil {
		t.Fatalf("invalid second prewarm JSON: %v", err)
	}
	if sum2.CacheHits != 2 || sum2.CompiledFiles != 0 {
		t.Fatalf("expected 2 cache hits after disk reload, got %+v", sum2)
	}
	if llmCalls.Load() != 2 {
		t.Fatalf("expected 0 extra LLM calls on warm cache hit, total=%d", llmCalls.Load())
	}
}

func TestCLIPrewarmRejectsSymlinksSecretsAndOversizedFiles(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outsideFile, []byte("secret outside workspace"), 0644); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wsDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// Symlink CLAUDE.md pointing outside workspace.
	if err := os.Symlink(outsideFile, filepath.Join(wsDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	// Oversized AGENTS.md (> 512KB).
	oversized := bytes.Repeat([]byte("a"), prewarmMaxFileBytes+1024)
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), oversized, 0644); err != nil {
		t.Fatal(err)
	}
	// Secret .env file.
	if err := os.WriteFile(filepath.Join(wsDir, ".env"), []byte("OPENAI_API_KEY=sk-secret123"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k", BaseURL: "http://127.0.0.1:1", Model: "m", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Auto-discovery skips symlink and oversized file cleanly without reading outside workspace.
	var autoOut, autoErr bytes.Buffer
	code := runCLIPrewarm([]string{"--dry-run", "--json"}, &autoOut, &autoErr)
	if code != 0 {
		t.Fatalf("auto-discovery should skip unsafe files gracefully, exit=%d stderr=%s", code, autoErr.String())
	}
	var autoSum prewarmSummary
	if err := json.Unmarshal(autoOut.Bytes(), &autoSum); err != nil {
		t.Fatal(err)
	}
	if autoSum.SkippedFiles != 2 || autoSum.CompiledFiles != 0 {
		t.Fatalf("expected 2 skipped files (oversized AGENTS.md + symlink CLAUDE.md), got %+v", autoSum)
	}

	// 2. Explicit secret file & symlink must be rejected with non-zero exit code.
	var expOut, expErr bytes.Buffer
	code = runCLIPrewarm([]string{"--json", ".env", "CLAUDE.md"}, &expOut, &expErr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for explicit .env and symlink, got 0: %s", expOut.String())
	}
	var expSum prewarmSummary
	if err := json.Unmarshal(expOut.Bytes(), &expSum); err != nil {
		t.Fatal(err)
	}
	if expSum.FailedFiles != 2 {
		t.Fatalf("expected 2 failed files for .env and symlink, got %+v", expSum)
	}
}

func TestCLIPrewarmTableOutputAndChunkStats(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	wsDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wsDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	doc, _, _, _ := threeSectionChunkedDoc()
	promptFile := filepath.Join(wsDir, "CLAUDE.md")
	if err := os.WriteFile(promptFile, []byte(doc), 0644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		user := body.Messages[1].Content
		switch {
		case strings.Contains(user, "AUTH_SEC_ONE"):
			writeModelContent(w, "├鉴权:AUTH_SEC_ONE 须验签名+时间戳,用`verify_sig`\n└访问:禁未认证访问核心资源")
		case strings.Contains(user, "RATE_SEC_TWO"):
			http.Error(w, "chunk 2 fail", http.StatusBadGateway)
		default:
			writeModelContent(w, "├归档:AUDIT_SEC_THREE 敏感变更须记审计日志保留180天\n└约束:禁删改历史")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k", BaseURL: srv.URL, Model: "m", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLIPrewarm([]string{"--max-files", "4"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("prewarm table mode failed: code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	table := stdout.String()
	for _, want := range []string{"CLAUDE.md", "compiled", "2/3"} {
		if !strings.Contains(table, want) {
			t.Fatalf("expected %q in prewarm table output, got:\n%s", want, table)
		}
	}
}

func TestCLIPrewarmRejectsAbsoluteSymlinkDirAndExtendedCredentialFiles(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.md"), []byte("top secret outside file"), 0644); err != nil {
		t.Fatal(err)
	}
	legitOutside := filepath.Join(outsideDir, "legit.md")
	if err := os.WriteFile(legitOutside, []byte("# Legitimate External Prompt\nAlways verify inputs carefully.\n"), 0644); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wsDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	// Workspace symlink directory pointing outside workspace.
	if err := os.Symlink(outsideDir, filepath.Join(wsDir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	// Extended secret/credential filenames.
	secretNames := []string{
		"credentials",
		".git-credentials",
		".pgpass",
		".netrc",
		"credentials.yaml",
		"credentials.yml",
		"credentials.toml",
	}
	for _, name := range secretNames {
		if err := os.WriteFile(filepath.Join(wsDir, name), []byte("secret_value=hunter2"), 0600); err != nil {
			t.Fatal(err)
		}
		if !isDisallowedSecretPromptPath(filepath.Join(wsDir, name)) {
			t.Fatalf("expected isDisallowedSecretPromptPath to block %q", name)
		}
	}

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k", BaseURL: "http://127.0.0.1:1", Model: "m", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Both relative and absolute paths traversing symlink directory must be rejected.
	symlinkPaths := []string{
		filepath.Join("linkdir", "secret.md"),
		filepath.Join(cwd, "linkdir", "secret.md"),
		filepath.Join(wsDir, "linkdir", "secret.md"),
	}
	for _, p := range symlinkPaths {
		if _, _, err := verifyRegularFileNoSymlink(cwd, p, false); err == nil {
			t.Fatalf("expected verifyRegularFileNoSymlink to reject symlink-dir path %q", p)
		}
	}
	var symOut, symErr bytes.Buffer
	code := runCLIPrewarm([]string{"--dry-run", "--json", filepath.Join(cwd, "linkdir", "secret.md")}, &symOut, &symErr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for $PWD/linkdir/secret.md, got 0: %s", symOut.String())
	}

	// 2. Legitimate absolute path outside workspace (even under macOS /var -> /private/var) remains allowed.
	if _, _, err := verifyRegularFileNoSymlink(cwd, legitOutside, false); err != nil {
		t.Fatalf("expected legitimate external regular absolute path %q allowed, got err: %v", legitOutside, err)
	}
	var okOut, okErr bytes.Buffer
	if code := runCLIPrewarm([]string{"--dry-run", "--json", legitOutside}, &okOut, &okErr); code != 0 {
		t.Fatalf("expected dry-run on legitimate external file to pass, code=%d stderr=%s stdout=%s", code, okErr.String(), okOut.String())
	}

	// 3. Explicit credential files must all fail closed via runCLIPrewarm.
	var credOut, credErr bytes.Buffer
	args := append([]string{"--dry-run", "--json"}, secretNames...)
	code = runCLIPrewarm(args, &credOut, &credErr)
	if code == 0 {
		t.Fatalf("expected non-zero exit for explicit credential files, got 0: %s", credOut.String())
	}
	var credSum prewarmSummary
	if err := json.Unmarshal(credOut.Bytes(), &credSum); err != nil {
		t.Fatal(err)
	}
	if credSum.FailedFiles != len(secretNames) {
		t.Fatalf("expected all %d credential files rejected, got FailedFiles=%d (%+v)", len(secretNames), credSum.FailedFiles, credSum.Files)
	}
}
