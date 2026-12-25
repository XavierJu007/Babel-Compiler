package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLIRulesLifecycle(t *testing.T) {
	ws := setupProjectRulesWorkspace(t)

	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIRules(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	// 1. Empty workspace `show --json` returns clean status with non-nil arrays.
	code, out, errOut := run("show", "--dir", ws, "--json")
	if code != 0 {
		t.Fatalf("rules show on empty workspace failed: code=%d stderr=%s", code, errOut)
	}
	var st ProjectRulesStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode show JSON: %v out=%s", err, out)
	}
	if st.RulesLoaded || st.IgnoreLoaded || st.Error != "" {
		t.Fatalf("unexpected empty workspace status: %+v", st)
	}
	if st.PreservePaths == nil || st.IgnorePatterns == nil || st.Rules == nil {
		t.Fatalf("expected non-nil empty slices in status: %+v", st)
	}

	// 2. Human-readable `show` prints onboarding hint.
	code, out, errOut = run("show", "--dir", ws)
	if code != 0 {
		t.Fatalf("human rules show failed: code=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "babel rules init") {
		t.Fatalf("expected init hint in human output, got %q", out)
	}

	// 3. `init` creates both .babelrules.json and .babelignore atomically.
	code, out, errOut = run("init", "--dir", ws, "--json")
	if code != 0 {
		t.Fatalf("rules init failed: code=%d out=%s stderr=%s", code, out, errOut)
	}
	var initRes cliRulesInitResult
	if err := json.Unmarshal([]byte(out), &initRes); err != nil {
		t.Fatalf("decode init JSON: %v out=%s", err, out)
	}
	if !initRes.OK || len(initRes.Created) != 2 || len(initRes.Overwritten) != 0 {
		t.Fatalf("unexpected init result: %+v", initRes)
	}

	// 4. `show --json` after `init` loads both starter files cleanly with zero error.
	code, out, errOut = run("show", "--dir", ws, "--json")
	if code != 0 {
		t.Fatalf("rules show after init failed: code=%d stderr=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode show JSON after init: %v", err)
	}
	if !st.RulesLoaded || !st.IgnoreLoaded || st.Error != "" {
		t.Fatalf("expected starter files loaded cleanly, got %+v", st)
	}
	if len(st.PreservePaths) == 0 || len(st.IgnorePatterns) == 0 || len(st.Rules) == 0 {
		t.Fatalf("expected starter patterns and rules populated, got %+v", st)
	}

	// 5. Modify .babelrules.json and verify `init` WITHOUT --force refuses overwrite and leaves file untouched.
	customRules := `{"schema_version":"babel-rules-v1","preserve_paths":["custom/**"],"rules":[{"name":"custom-rule","match_path":"api/**","action":"skip_distill"}]}`
	rulesPath := filepath.Join(ws, ".babelrules.json")
	if err := os.WriteFile(rulesPath, []byte(customRules), 0644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = run("init", "--dir", ws)
	if code == 0 {
		t.Fatal("expected init without --force to refuse overwriting existing files")
	}
	if !strings.Contains(errOut, "--force") {
		t.Fatalf("expected --force hint in stderr, got %q", errOut)
	}
	gotBytes, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != customRules {
		t.Fatalf("existing .babelrules.json was unexpectedly modified: %q", string(gotBytes))
	}

	// 6. `init --force` overwrites existing regular files cleanly.
	code, out, errOut = run("init", "--dir", ws, "--force", "--json")
	if code != 0 {
		t.Fatalf("init --force failed: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &initRes); err != nil {
		t.Fatal(err)
	}
	if !initRes.OK || len(initRes.Overwritten) != 2 {
		t.Fatalf("expected 2 overwritten files, got %+v", initRes)
	}

	// 7. `test` evaluates starter rules accurately across path, tool, priority, and unmatched cases.
	testCases := []struct {
		name       string
		args       []string
		wantMatch  bool
		wantAction string
		wantRule   string
	}{
		{
			name:       "babelignore beats aggressive bash tool",
			args:       []string{"test", "--dir", ws, "--path", "docs/legal/terms.md", "--tool", "Bash", "--role", "tool", "--json"},
			wantMatch:  true,
			wantAction: "preserve",
			wantRule:   ".babelignore",
		},
		{
			name:       "preserve_paths sql migration",
			args:       []string{"test", "--dir", ws, "--path", "migrations/002_add_idx.sql", "--json"},
			wantMatch:  true,
			wantAction: "preserve",
			wantRule:   "preserve_paths",
		},
		{
			name:       "rules specs preserve",
			args:       []string{"test", "--dir", ws, "--path", "specs/v42/rules.md", "--json"},
			wantMatch:  true,
			wantAction: "preserve",
			wantRule:   "preserve-specs",
		},
		{
			name:       "rules generated skeleton with positional path",
			args:       []string{"test", "internal/generated/types.go", "--dir", ws, "--json"},
			wantMatch:  true,
			wantAction: "skeleton",
			wantRule:   "skeleton-generated",
		},
		{
			name:       "rules bash tool aggressive",
			args:       []string{"test", "--dir", ws, "--tool", "Bash", "--role", "tool", "--json"},
			wantMatch:  true,
			wantAction: "aggressive",
			wantRule:   "aggressive-ci",
		},
		{
			name:       "unmatched path returns default action",
			args:       []string{"test", "--dir", ws, "--path", "src/main.go", "--tool", "Read", "--role", "tool", "--json"},
			wantMatch:  false,
			wantAction: "default",
			wantRule:   "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := run(tc.args...)
			if code != 0 {
				t.Fatalf("rules test failed: code=%d out=%s err=%s", code, out, errOut)
			}
			var res cliRulesTestResult
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatalf("decode test JSON: %v out=%s", err, out)
			}
			if res.Matched != tc.wantMatch || res.Action != tc.wantAction || res.RuleName != tc.wantRule {
				t.Fatalf("unexpected test result: %+v (want matched=%v action=%q rule=%q)",
					res, tc.wantMatch, tc.wantAction, tc.wantRule)
			}
		})
	}

	// 8. Human-readable `test` output prints action and rule name.
	code, out, errOut = run("test", "--dir", ws, "--path", "specs/design.md")
	if code != 0 {
		t.Fatalf("human rules test failed: code=%d err=%s", code, errOut)
	}
	if !strings.Contains(out, "preserve-specs") || !strings.Contains(out, "preserve") {
		t.Fatalf("expected rule name and action in human output, got %q", out)
	}
}

func TestCLIRulesSafetyAndErrors(t *testing.T) {
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runCLIRules(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	t.Run("help and unknown subcommand and missing test flags", func(t *testing.T) {
		code, out, _ := run("--help")
		if code != 0 || !strings.Contains(out, "babel rules") {
			t.Fatalf("expected help output, code=%d out=%q", code, out)
		}
		code, _, errOut := run("bogus")
		if code != 2 || !strings.Contains(errOut, "bogus") {
			t.Fatalf("expected exit 2 on unknown subcommand, code=%d err=%q", code, errOut)
		}
		code, _, _ = run("test")
		if code != 2 {
			t.Fatalf("expected exit 2 when rules test has no path/tool/role, got %d", code)
		}
	})

	t.Run("init refuses symlinks even with --force and refuses non-regular files", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation may require elevated privileges on Windows")
		}
		ws := setupProjectRulesWorkspace(t)
		outside := filepath.Join(t.TempDir(), "victim.json")
		if err := os.WriteFile(outside, []byte("original-content"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(ws, ".babelrules.json")); err != nil {
			t.Fatal(err)
		}

		code, _, errOut := run("init", "--dir", ws, "--force")
		if code == 0 {
			t.Fatal("expected init --force to refuse symlink target")
		}
		if !strings.Contains(strings.ToLower(errOut), "symlink") && !strings.Contains(errOut, "符号链接") {
			t.Fatalf("expected symlink refusal message, got %q", errOut)
		}
		// Ensure victim outside file was untouched and .babelignore was NOT partially created.
		gotOutside, err := os.ReadFile(outside)
		if err != nil || string(gotOutside) != "original-content" {
			t.Fatalf("outside symlink target was modified: %q err=%v", string(gotOutside), err)
		}
		if _, err := os.Lstat(filepath.Join(ws, ".babelignore")); !os.IsNotExist(err) {
			t.Fatalf("expected pre-flight abort before writing .babelignore, got err=%v", err)
		}

		// Symlinked target directory must also be refused.
		linkDir := filepath.Join(t.TempDir(), "link-ws")
		realDir := t.TempDir()
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		code, _, _ = run("init", "--dir", linkDir)
		if code == 0 {
			t.Fatal("expected init to refuse symlinked workspace directory")
		}

		// Dangling symlink must also be refused by init --force.
		wsDangling := t.TempDir()
		if err := os.Symlink(filepath.Join(wsDangling, "missing-target"), filepath.Join(wsDangling, ".babelignore")); err != nil {
			t.Fatal(err)
		}
		code, _, _ = run("init", "--dir", wsDangling, "--force")
		if code == 0 {
			t.Fatal("expected init --force to refuse dangling symlink .babelignore")
		}

		// Missing --dir error must redact host username from path.
		code, _, errOut = run("show", "--dir", "/Users/secretuser99/nonexistent-babel-dir")
		if code == 0 {
			t.Fatal("expected non-zero exit for nonexistent --dir")
		}
		if strings.Contains(errOut, "secretuser99") {
			t.Fatalf("missing --dir error leaked username: %q", errOut)
		}

		// Directory named .babelignore must be refused even with --force.
		ws2 := t.TempDir()
		if err := os.Mkdir(filepath.Join(ws2, ".babelignore"), 0755); err != nil {
			t.Fatal(err)
		}
		code, _, _ = run("init", "--dir", ws2, "--force")
		if code == 0 {
			t.Fatal("expected init --force to refuse directory named .babelignore")
		}
	})

	t.Run("show and test surface malformed rule errors cleanly without crashing", func(t *testing.T) {
		ws := setupProjectRulesWorkspace(t)
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(`{"schema_version":"v999"}`), 0644); err != nil {
			t.Fatal(err)
		}
		code, out, _ := run("show", "--dir", ws, "--json")
		if code != 1 {
			t.Fatalf("expected exit 1 on malformed rules show, got %d", code)
		}
		var st ProjectRulesStatus
		if err := json.Unmarshal([]byte(out), &st); err != nil {
			t.Fatalf("expected valid JSON status even on error: %v out=%s", err, out)
		}
		if st.Error == "" || st.RulesLoaded {
			t.Fatalf("expected error populated and rules_loaded=false, got %+v", st)
		}

		code, out, _ = run("test", "--dir", ws, "--path", "src/a.go", "--json")
		if code != 1 {
			t.Fatalf("expected exit 1 on rules test with malformed rules, got %d", code)
		}
		var testRes cliRulesTestResult
		if err := json.Unmarshal([]byte(out), &testRes); err != nil {
			t.Fatalf("decode test JSON on error: %v out=%s", err, out)
		}
		if testRes.Error == "" || testRes.Matched || testRes.Action != "default" {
			t.Fatalf("unexpected test result on error: %+v", testRes)
		}
	})

	t.Run("refuses ancestor symlink directories in init, show, test, and atomic write", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation may require elevated privileges on Windows")
		}
		realRoot := t.TempDir()
		realSub := filepath.Join(realRoot, "nested", "repo")
		if err := os.MkdirAll(realSub, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realSub, ".babelignore"), []byte("secret/**\n"), 0644); err != nil {
			t.Fatal(err)
		}
		linkBase := t.TempDir()
		linkRoot := filepath.Join(linkBase, "symlink-ancestor")
		if err := os.Symlink(realRoot, linkRoot); err != nil {
			t.Fatal(err)
		}
		viaAncestor := filepath.Join(linkRoot, "nested", "repo")

		// `babel rules init --dir <symlink>/nested/repo` must fail and never write through symlink ancestor.
		code, _, errOut := run("init", "--dir", viaAncestor, "--force")
		if code == 0 {
			t.Fatalf("expected init through symlinked ancestor to fail")
		}
		if !strings.Contains(strings.ToLower(errOut), "symlink") && !strings.Contains(errOut, "符号链接") {
			t.Fatalf("expected symlink error message, got %q", errOut)
		}
		if _, err := os.Lstat(filepath.Join(realSub, ".babelrules.json")); !os.IsNotExist(err) {
			t.Fatalf("init through symlinked ancestor wrote .babelrules.json: err=%v", err)
		}

		// `babel rules show --dir` must reject both leaf symlink and symlinked ancestor.
		if code, _, _ := run("show", "--dir", linkRoot); code == 0 {
			t.Fatal("expected rules show to refuse leaf symlink --dir")
		}
		if code, _, _ := run("show", "--dir", viaAncestor); code == 0 {
			t.Fatal("expected rules show to refuse symlinked ancestor --dir")
		}
		if code, _, _ := run("test", "--dir", viaAncestor, "--path", "secret/a.txt"); code == 0 {
			t.Fatal("expected rules test to refuse symlinked ancestor --dir")
		}

		// Direct writeCLIRulesFileAtomic must reject symlinked target, non-regular target, and symlinked ancestor.
		outside := filepath.Join(t.TempDir(), "victim.json")
		if err := os.WriteFile(outside, []byte("untouched"), 0644); err != nil {
			t.Fatal(err)
		}
		symTarget := filepath.Join(realSub, ".babelrules.json")
		if err := os.Symlink(outside, symTarget); err != nil {
			t.Fatal(err)
		}
		if err := writeCLIRulesFileAtomic(symTarget, ".babelrules.json", []byte("{}"), 0644); err == nil {
			t.Fatal("expected writeCLIRulesFileAtomic to reject symlink target")
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != "untouched" {
			t.Fatalf("symlink victim was modified: %q err=%v", string(got), err)
		}
		if err := writeCLIRulesFileAtomic(filepath.Join(viaAncestor, "other.json"), "other.json", []byte("{}"), 0644); err == nil {
			t.Fatal("expected writeCLIRulesFileAtomic to reject symlinked ancestor dir")
		}
	})

	t.Run("show sanitizes terminal control and bidi display cells", func(t *testing.T) {
		rawCell := "ok\x1b[31m\u009b32m\u202eevil\nline\u2028sep"
		clean := sanitizeCLIRulesDisplayCell(rawCell)
		for _, forbidden := range []string{"\x1b", "\u009b", "\u202e", "\n", "\u2028"} {
			if strings.Contains(clean, forbidden) {
				t.Fatalf("sanitized cell %q still contains %q", clean, forbidden)
			}
		}
		if !strings.Contains(clean, "ok") || !strings.Contains(clean, "evil") {
			t.Fatalf("expected readable text preserved, got %q", clean)
		}

		ws := setupProjectRulesWorkspace(t)
		rulesWithBidi := "{\"schema_version\":\"babel-rules-v1\",\"preserve_paths\":[\"docs/\u202elegal/**\"],\"rules\":[{\"name\":\"r\u202ename\",\"match_path\":\"a/\u2066b/**\",\"action\":\"preserve\"}]}"
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rulesWithBidi), 0644); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := run("show", "--dir", ws)
		if code != 0 {
			t.Fatalf("rules show failed: code=%d err=%s", code, errOut)
		}
		if strings.Contains(out, "\u202e") || strings.Contains(out, "\u2066") {
			t.Fatalf("rules show output leaked raw bidi override runes: %q", out)
		}
	})
}
