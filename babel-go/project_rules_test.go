package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func setupProjectRulesWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BABEL_RULES_DIR", dir)
	resetProjectRulesCache()
	t.Cleanup(resetProjectRulesCache)
	return dir
}

func TestProjectRulesEvaluationAndPriority(t *testing.T) {
	ws := setupProjectRulesWorkspace(t)

	ignoreContent := strings.Join([]string{
		"# Ignore legal and secrets",
		"",
		"docs/legal/**",
		"*.pem",
		"/ROOT_ONLY.txt",
		"vendor/",
		"/pinned_dir/",
	}, "\n")
	if err := os.WriteFile(filepath.Join(ws, ".babelignore"), []byte(ignoreContent), 0644); err != nil {
		t.Fatal(err)
	}

	rulesContent := `{
		"schema_version": "babel-rules-v1",
		"preserve_paths": [
			"migrations/*.sql",
			"pages/[id].tsx"
		],
		"rules": [
			{"name": "preserve-specs", "match_path": "specs/**/v?.md", "action": "preserve"},
			{"name": "skip-distill-tests", "match_path": "tests/**", "match_tool": "read*", "match_role": "tool", "action": "skip_distill"},
			{"name": "skeleton-gen", "match_path": "**/generated/**", "action": "skeleton"},
			{"name": "aggressive-ci", "match_tool": "bash*", "action": "aggressive"},
			{"name": "fallback-role-tool", "match_role": "tool", "action": "skip_distill"}
		]
	}`
	if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rulesContent), 0644); err != nil {
		t.Fatal(err)
	}
	resetProjectRulesCache()

	tests := []struct {
		name       string
		filePath   string
		toolName   string
		role       string
		wantAction string
		wantRule   string
		wantMatch  bool
	}{
		{
			name:       "babelignore beats aggressive bash tool",
			filePath:   "docs/legal/terms/eu.md",
			toolName:   "Bash",
			role:       "tool",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "babelignore basename match at nested depth",
			filePath:   "certs/prod/server.pem",
			toolName:   "Read",
			role:       "tool",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "babelignore leading slash matches root only",
			filePath:   "./ROOT_ONLY.txt",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "babelignore leading slash does not match nested file",
			filePath:   "sub/ROOT_ONLY.txt",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "babelignore unanchored dir trailing slash matches nested",
			filePath:   "pkg/vendor/lib/a.go",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "babelignore anchored dir trailing slash matches root",
			filePath:   "pinned_dir/sub/x.go",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "babelignore anchored dir trailing slash skips nested",
			filePath:   "other/pinned_dir/x.go",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "preserve_paths beats aggressive rule and normalizes windows backslashes",
			filePath:   `.\\migrations\\001_init.sql`,
			toolName:   "bash_exec",
			role:       "tool",
			wantAction: "preserve",
			wantRule:   "preserve_paths",
			wantMatch:  true,
		},
		{
			name:       "preserve_paths single star does not cross slash",
			filePath:   "migrations/nested/001_init.sql",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "preserve_paths handles Next.js literal brackets without pattern error",
			filePath:   "pages/[id].tsx",
			wantAction: "preserve",
			wantRule:   "preserve_paths",
			wantMatch:  true,
		},
		{
			name:       "absolute path inside workspace strips workspace prefix",
			filePath:   filepath.Join(ws, "specs", "api", "v2.md"),
			wantAction: "preserve",
			wantRule:   "preserve-specs",
			wantMatch:  true,
		},
		{
			name:       "single char wildcard ? rejects two chars",
			filePath:   "specs/api/v10.md",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "combined path+tool+role rule matches when all three satisfy",
			filePath:   "tests/unit/foo_test.go",
			toolName:   "ReadFile",
			role:       "TOOL",
			wantAction: "skip_distill",
			wantRule:   "skip-distill-tests",
			wantMatch:  true,
		},
		{
			name:       "combined rule falls through when tool mismatches",
			filePath:   "tests/unit/foo_test.go",
			toolName:   "Bash",
			role:       "tool",
			wantAction: "aggressive",
			wantRule:   "aggressive-ci",
			wantMatch:  true,
		},
		{
			name:       "middle and leading doublestar matches zero or more dirs",
			filePath:   "generated/schema.pb.go",
			wantAction: "skeleton",
			wantRule:   "skeleton-gen",
			wantMatch:  true,
		},
		{
			name:       "tool-only rule matches even with empty filePath",
			filePath:   "",
			toolName:   "Bash",
			role:       "tool",
			wantAction: "aggressive",
			wantRule:   "aggressive-ci",
			wantMatch:  true,
		},
		{
			name:       "role-only rule matches in declaration order after earlier rules",
			filePath:   "src/main.go",
			toolName:   "Grep",
			role:       "tool",
			wantAction: "skip_distill",
			wantRule:   "fallback-role-tool",
			wantMatch:  true,
		},
		{
			name:       "sibling directory prefix is not stripped falsely",
			filePath:   ws + "-sibling/migrations/001.sql",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "outside workspace absolute path still triggers basename ignore",
			filePath:   "/etc/ssl/private/cert.pem",
			wantAction: "preserve",
			wantRule:   ".babelignore",
			wantMatch:  true,
		},
		{
			name:       "parent traversal outside workspace does not match workspace rule",
			filePath:   "../migrations/001.sql",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
		{
			name:       "dot-dot inside workspace resolves cleanly",
			filePath:   "specs/sub/../v1.md",
			wantAction: "preserve",
			wantRule:   "preserve-specs",
			wantMatch:  true,
		},
		{
			name:       "unmatched file and role returns false",
			filePath:   "src/app.go",
			toolName:   "Read",
			role:       "user",
			wantAction: "",
			wantRule:   "",
			wantMatch:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action, ruleName, matched := evaluateProjectRuleForPath(tc.filePath, tc.toolName, tc.role)
			if matched != tc.wantMatch || action != tc.wantAction || ruleName != tc.wantRule {
				t.Fatalf("evaluateProjectRuleForPath(%q, %q, %q) = (%q, %q, %v); want (%q, %q, %v)",
					tc.filePath, tc.toolName, tc.role,
					action, ruleName, matched,
					tc.wantAction, tc.wantRule, tc.wantMatch)
			}
		})
	}
}

func TestProjectRulesSecurityAndValidation(t *testing.T) {
	t.Run("rejects symlinked .babelrules.json and .babelignore", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation may require elevated privileges on Windows")
		}
		ws := setupProjectRulesWorkspace(t)
		outside := t.TempDir()
		realRules := filepath.Join(outside, "real_rules.json")
		realIgnore := filepath.Join(outside, "real_ignore")
		if err := os.WriteFile(realRules, []byte(`{"schema_version":"babel-rules-v1","preserve_paths":["a/**"]}`), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(realIgnore, []byte("*.secret\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realRules, filepath.Join(ws, ".babelrules.json")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realIgnore, filepath.Join(ws, ".babelignore")); err != nil {
			t.Fatal(err)
		}

		st := snapshotProjectRulesStatus()
		if st.RulesLoaded || st.IgnoreLoaded {
			t.Fatalf("expected symlinked files not to load, got %+v", st)
		}
		if !strings.Contains(st.Error, "symlink") {
			t.Fatalf("expected symlink error in status, got %q", st.Error)
		}
		if action, _, matched := evaluateProjectRuleForPath("a/test.txt", "", ""); matched || action != "" {
			t.Fatalf("expected safe no-op fallback, got action=%q matched=%v", action, matched)
		}
	})

	t.Run("rejects dangling symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation may require elevated privileges on Windows")
		}
		ws := setupProjectRulesWorkspace(t)
		if err := os.Symlink(filepath.Join(ws, "does-not-exist"), filepath.Join(ws, ".babelrules.json")); err != nil {
			t.Fatal(err)
		}
		st := snapshotProjectRulesStatus()
		if st.RulesLoaded || !strings.Contains(st.Error, "symlink") {
			t.Fatalf("expected dangling symlink rejection, got %+v", st)
		}
	})

	t.Run("rejects non-regular directory masquerading as rules file", func(t *testing.T) {
		ws := setupProjectRulesWorkspace(t)
		if err := os.Mkdir(filepath.Join(ws, ".babelrules.json"), 0755); err != nil {
			t.Fatal(err)
		}
		st := snapshotProjectRulesStatus()
		if st.RulesLoaded || !strings.Contains(st.Error, "regular") {
			t.Fatalf("expected non-regular file rejection, got %+v", st)
		}
	})

	t.Run("rejects oversized .babelrules.json (>64KB) and .babelignore (>32KB)", func(t *testing.T) {
		ws := setupProjectRulesWorkspace(t)
		bigRules := bytes.Repeat([]byte(" "), projectRulesMaxFileBytes+1)
		bigIgnore := bytes.Repeat([]byte("#"), projectIgnoreMaxFileBytes+1)
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), bigRules, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".babelignore"), bigIgnore, 0644); err != nil {
			t.Fatal(err)
		}
		st := snapshotProjectRulesStatus()
		if st.RulesLoaded || st.IgnoreLoaded {
			t.Fatalf("expected oversized files rejected, got %+v", st)
		}
		if !strings.Contains(st.Error, "exceeds") {
			t.Fatalf("expected size limit error, got %q", st.Error)
		}
	})

	t.Run("malformed json falls back safely while valid .babelignore still protects", func(t *testing.T) {
		ws := setupProjectRulesWorkspace(t)
		if err := os.WriteFile(filepath.Join(ws, ".babelignore"), []byte("docs/legal/**\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(`{"schema_version":"babel-rules-v1", broken`), 0644); err != nil {
			t.Fatal(err)
		}
		st := snapshotProjectRulesStatus()
		if st.RulesLoaded {
			t.Fatalf("malformed .babelrules.json must not load: %+v", st)
		}
		if !st.IgnoreLoaded {
			t.Fatalf("valid .babelignore should still load: %+v", st)
		}
		if st.Error == "" {
			t.Fatal("expected parse error recorded in status.Error")
		}
		action, ruleName, matched := evaluateProjectRuleForPath("docs/legal/privacy.md", "", "")
		if !matched || action != "preserve" || ruleName != ".babelignore" {
			t.Fatalf("expected .babelignore preserve to remain active, got (%q, %q, %v)", action, ruleName, matched)
		}
	})

	t.Run("rejects invalid schema_version, unknown fields, invalid actions, and cap overflows", func(t *testing.T) {
		cases := []struct {
			name    string
			payload string
			wantErr string
		}{
			{
				name:    "json null root rejected",
				payload: `null`,
				wantErr: "must be an object",
			},
			{
				name:    "unsupported schema_version",
				payload: `{"schema_version":"babel-rules-v99","rules":[]}`,
				wantErr: "schema_version",
			},
			{
				name:    "unknown field",
				payload: `{"schema_version":"babel-rules-v1","unknown_key":true}`,
				wantErr: "invalid JSON",
			},
			{
				name:    "invalid action",
				payload: `{"schema_version":"babel-rules-v1","rules":[{"name":"bad","match_path":"a/*","action":"delete_all"}]}`,
				wantErr: "unsupported action",
			},
			{
				name:    "rule with no matchers",
				payload: `{"schema_version":"babel-rules-v1","rules":[{"name":"empty","action":"preserve"}]}`,
				wantErr: "at least one",
			},
			{
				name: "exceeds max 64 rules",
				payload: func() string {
					var b strings.Builder
					b.WriteString(`{"schema_version":"babel-rules-v1","rules":[`)
					for i := 0; i < 65; i++ {
						if i > 0 {
							b.WriteByte(',')
						}
						fmt.Fprintf(&b, `{"name":"r%d","match_path":"p%d/*","action":"preserve"}`, i, i)
					}
					b.WriteString(`]}`)
					return b.String()
				}(),
				wantErr: "maximum of 64",
			},
			{
				name: "exceeds max 128 preserve_paths",
				payload: func() string {
					var b strings.Builder
					b.WriteString(`{"schema_version":"babel-rules-v1","preserve_paths":[`)
					for i := 0; i < 129; i++ {
						if i > 0 {
							b.WriteByte(',')
						}
						fmt.Fprintf(&b, `"dir%d/**"`, i)
					}
					b.WriteString(`]}`)
					return b.String()
				}(),
				wantErr: "maximum of 128",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ws := setupProjectRulesWorkspace(t)
				if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(tc.payload), 0644); err != nil {
					t.Fatal(err)
				}
				st := snapshotProjectRulesStatus()
				if st.RulesLoaded {
					t.Fatalf("expected validation failure, got loaded status %+v", st)
				}
				if !strings.Contains(st.Error, tc.wantErr) {
					t.Fatalf("expected error containing %q, got %q", tc.wantErr, st.Error)
				}
			})
		}

		// Rejects invalid UTF-8 binary content in .babelignore and .babelrules.json.
		wsBin := setupProjectRulesWorkspace(t)
		if err := os.WriteFile(filepath.Join(wsBin, ".babelignore"), []byte{0xff, 0xfe, 0x00}, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wsBin, ".babelrules.json"), []byte{0xff, 0xfe, '{', '}'}, 0644); err != nil {
			t.Fatal(err)
		}
		stBin := snapshotProjectRulesStatus()
		if stBin.IgnoreLoaded || stBin.RulesLoaded || !strings.Contains(stBin.Error, "UTF-8") {
			t.Fatalf("expected invalid UTF-8 rejection, got %+v", stBin)
		}

		// Exceeds max 128 .babelignore patterns
		ws := setupProjectRulesWorkspace(t)
		var ign strings.Builder
		for i := 0; i < 129; i++ {
			fmt.Fprintf(&ign, "file%d.txt\n", i)
		}
		if err := os.WriteFile(filepath.Join(ws, ".babelignore"), []byte(ign.String()), 0644); err != nil {
			t.Fatal(err)
		}
		st := snapshotProjectRulesStatus()
		if st.IgnoreLoaded || !strings.Contains(st.Error, "128") {
			t.Fatalf("expected .babelignore max pattern rejection, got %+v", st)
		}
	})

	t.Run("rejects C1 control characters in rules and ignore files and strips them on path eval", func(t *testing.T) {
		for _, bad := range []string{"\x00", "\x1b[31m", "\x7f", "\u0080", "\u0085", "\u009b31m", "\u009f"} {
			if !containsControlChars("prefix" + bad + "suffix") {
				t.Fatalf("expected containsControlChars to reject %q", bad)
			}
		}
		for _, good := range []string{"docs/legal/**", "文档/规则.md", "café.go", "pages/[id].tsx"} {
			if containsControlChars(good) {
				t.Fatalf("expected containsControlChars to accept %q", good)
			}
		}

		// C1 control character (U+009B CSI) in .babelignore must be rejected.
		wsIgn := setupProjectRulesWorkspace(t)
		if err := os.WriteFile(filepath.Join(wsIgn, ".babelignore"), []byte("docs/\u009blegal/**\n"), 0644); err != nil {
			t.Fatal(err)
		}
		stIgn := snapshotProjectRulesStatus()
		if stIgn.IgnoreLoaded || !strings.Contains(stIgn.Error, "control") {
			t.Fatalf("expected C1 control rejection in .babelignore, got %+v", stIgn)
		}

		// C1 control characters in .babelrules.json fields must be rejected.
		c1Payloads := []string{
			`{"schema_version":"babel-rules-v1","preserve_paths":["docs/\u009blegal/**"]}`,
			`{"schema_version":"babel-rules-v1","rules":[{"name":"bad\u009bname","match_path":"a/*","action":"preserve"}]}`,
			`{"schema_version":"babel-rules-v1","rules":[{"name":"r1","match_path":"a/\u0085b/*","action":"preserve"}]}`,
			`{"schema_version":"babel-rules-v1","rules":[{"name":"r1","match_tool":"bash\u009b*","action":"aggressive"}]}`,
			`{"schema_version":"babel-rules-v1","rules":[{"name":"r1","match_role":"tool\u0080","action":"skip_distill"}]}`,
		}
		for i, payload := range c1Payloads {
			wsRule := setupProjectRulesWorkspace(t)
			if err := os.WriteFile(filepath.Join(wsRule, ".babelrules.json"), []byte(payload), 0644); err != nil {
				t.Fatal(err)
			}
			st := snapshotProjectRulesStatus()
			if st.RulesLoaded {
				t.Fatalf("case %d: expected C1 control rejection in .babelrules.json, got %+v", i, st)
			}
		}

		// Runtime path normalization strips C1 control chars even on fast-path relative paths.
		wsEval := setupProjectRulesWorkspace(t)
		if err := os.WriteFile(filepath.Join(wsEval, ".babelignore"), []byte("docs/legal/**\n"), 0644); err != nil {
			t.Fatal(err)
		}
		act, rule, ok := evaluateProjectRuleForPath("docs/\u009blegal/terms.md", "Read", "tool_result")
		if !ok || act != "preserve" || rule != ".babelignore" {
			t.Fatalf("expected C1-stripped path to match .babelignore, got (%q, %q, %v)", act, rule, ok)
		}
	})

	t.Run("resolveExplicitProjectRulesDir rejects leaf and ancestor symlinks", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation may require elevated privileges on Windows")
		}
		realRoot := t.TempDir()
		realSub := filepath.Join(realRoot, "sub", "project")
		if err := os.MkdirAll(realSub, 0755); err != nil {
			t.Fatal(err)
		}
		linkParent := t.TempDir()
		linkRoot := filepath.Join(linkParent, "link-root")
		if err := os.Symlink(realRoot, linkRoot); err != nil {
			t.Fatal(err)
		}

		// Real non-symlink directory (under macOS /var/folders or Linux /tmp) must succeed.
		if _, err := resolveExplicitProjectRulesDir(realSub); err != nil {
			t.Fatalf("expected real workspace dir to succeed, got %v", err)
		}
		// Leaf symlink must be rejected.
		if _, err := resolveExplicitProjectRulesDir(linkRoot); err == nil {
			t.Fatal("expected resolveExplicitProjectRulesDir to reject leaf symlink")
		}
		// Symlinked ancestor directory must be rejected.
		if _, err := resolveExplicitProjectRulesDir(filepath.Join(linkRoot, "sub", "project")); err == nil {
			t.Fatal("expected resolveExplicitProjectRulesDir to reject symlinked ancestor directory")
		}
	})

	t.Run("adversarial glob patterns complete quickly without backtracking blowup", func(t *testing.T) {
		ws := setupProjectRulesWorkspace(t)
		rulesJSON := `{
			"schema_version": "babel-rules-v1",
			"rules": [
				{"name": "deep-glob", "match_path": "**/a/**/a/**/a/**/a/**/a/**/b", "action": "preserve"},
				{"name": "multi-star", "match_tool": "*a*a*a*a*a*a*a*a*b", "action": "aggressive"}
			]
		}`
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(rulesJSON), 0644); err != nil {
			t.Fatal(err)
		}
		// Warm the workspace rules cache before timing so 2-core -race CI disk I/O
		// does not skew the linear-time non-ReDoS glob matching bound.
		_, _, _ = evaluateProjectRuleForPath("warmup.txt", "read_file", "tool")
		start := time.Now()
		longPath := strings.Repeat("a/", 30) + "c"
		longTool := strings.Repeat("a", 40) + "c"
		if _, _, matched := evaluateProjectRuleForPath(longPath, longTool, "tool"); matched {
			t.Fatal("expected non-match on adversarial input")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("adversarial glob matching took too long: %v", elapsed)
		}
	})
}

func TestProjectRulesPrivacyRedactionAndJSONContract(t *testing.T) {
	t.Run("never leaks host username in WorkspaceDir or Error", func(t *testing.T) {
		base := t.TempDir()
		fakeHome := filepath.Join(base, "Users", "supersecretalice")
		ws := filepath.Join(fakeHome, "work", "my-repo")
		if err := os.MkdirAll(ws, 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", fakeHome)
		t.Setenv("USER", "supersecretalice")
		t.Setenv("USERNAME", "supersecretalice")
		t.Setenv("BABEL_RULES_DIR", ws)
		resetProjectRulesCache()
		t.Cleanup(resetProjectRulesCache)

		// Also inject a secret-looking key inside malformed JSON to verify secret redaction.
		if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(`{"sk-ant-api03-secretvalue1234567890": true}`), 0644); err != nil {
			t.Fatal(err)
		}

		st := snapshotProjectRulesStatus()
		if strings.Contains(st.WorkspaceDir, "supersecretalice") {
			t.Fatalf("WorkspaceDir leaked host username: %q", st.WorkspaceDir)
		}
		if st.WorkspaceDir != "~/work/my-repo" {
			t.Fatalf("expected redacted workspace ~/work/my-repo, got %q", st.WorkspaceDir)
		}
		if strings.Contains(st.Error, "supersecretalice") {
			t.Fatalf("Error leaked host username: %q", st.Error)
		}
		if strings.Contains(st.Error, "secretvalue1234567890") {
			t.Fatalf("Error leaked secret token: %q", st.Error)
		}

		// Also test generic /Users/<other>/ and C:\Users\<other>\ redaction when HOME differs.
		if got := redactProjectRulesPathForDisplay("/Users/bobsmith/src/app"); got != "~/src/app" {
			t.Fatalf("expected ~/src/app, got %q", got)
		}
		if got := redactProjectRulesPathForDisplay(`C:\Users\charlie\code\proj`); got != "~/code/proj" {
			t.Fatalf("expected ~/code/proj, got %q", got)
		}
	})

	t.Run("falls back to os.Getwd when BABEL_RULES_DIR is unset", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, ".babelignore"), []byte("docs/secret/**\n"), 0644); err != nil {
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(ws); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Chdir(origWD)
			resetProjectRulesCache()
		})
		t.Setenv("BABEL_RULES_DIR", "")
		resetProjectRulesCache()

		act, rule, matched := evaluateProjectRuleForPath("docs/secret/plan.md", "", "")
		if !matched || act != "preserve" || rule != ".babelignore" {
			t.Fatalf("expected cwd fallback to load .babelignore, got (%q, %q, %v)", act, rule, matched)
		}
	})

	t.Run("empty status always serializes non-nil empty arrays in JSON", func(t *testing.T) {
		_ = setupProjectRulesWorkspace(t)
		st := snapshotProjectRulesStatus()
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		js := string(raw)
		for _, want := range []string{
			`"preserve_paths":[]`,
			`"ignore_patterns":[]`,
			`"rules":[]`,
			`"rules_loaded":false`,
			`"ignore_loaded":false`,
		} {
			if !strings.Contains(js, want) {
				t.Fatalf("expected JSON to contain %s, got %s", want, js)
			}
		}
		if strings.Contains(js, "null") {
			t.Fatalf("expected zero null slices in status JSON, got %s", js)
		}
	})
}

func TestProjectRulesHotReloadAndConcurrency(t *testing.T) {
	ws := setupProjectRulesWorkspace(t)
	rulesFile := filepath.Join(ws, ".babelrules.json")

	// Mock clock to deterministically test the 250ms throttle window with zero flakiness.
	var clockMu sync.Mutex
	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	oldNow := projectRulesNow
	projectRulesNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	t.Cleanup(func() {
		projectRulesNow = oldNow
	})

	if err := os.WriteFile(rulesFile, []byte(`{"schema_version":"babel-rules-v1","rules":[{"name":"r1","match_path":"a.go","action":"preserve"}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	act, rule, ok := evaluateProjectRuleForPath("a.go", "", "")
	if !ok || act != "preserve" || rule != "r1" {
		t.Fatalf("initial load failed: (%q, %q, %v)", act, rule, ok)
	}
	snap1 := projectRulesGlobal.snap.Load()

	// Edit file on disk, advance clock by only 100ms (<250ms): must NOT hit disk / reload yet.
	if err := os.WriteFile(rulesFile, []byte(`{"schema_version":"babel-rules-v1","rules":[{"name":"r2","match_path":"a.go","action":"aggressive"}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	futureMtime := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(rulesFile, futureMtime, futureMtime)

	clockMu.Lock()
	curTime = curTime.Add(100 * time.Millisecond)
	clockMu.Unlock()

	act, rule, ok = evaluateProjectRuleForPath("a.go", "", "")
	if !ok || act != "preserve" || rule != "r1" {
		t.Fatalf("expected cached rule within 250ms throttle, got (%q, %q, %v)", act, rule, ok)
	}
	if projectRulesGlobal.snap.Load() != snap1 {
		t.Fatal("expected identical cached snapshot pointer within 250ms throttle")
	}

	// Advance clock past 250ms: must stat and hot-reload r2!
	clockMu.Lock()
	curTime = curTime.Add(200 * time.Millisecond)
	clockMu.Unlock()

	act, rule, ok = evaluateProjectRuleForPath("a.go", "", "")
	if !ok || act != "aggressive" || rule != "r2" {
		t.Fatalf("expected hot-reloaded rule r2 after 250ms, got (%q, %q, %v)", act, rule, ok)
	}
	snap2 := projectRulesGlobal.snap.Load()
	if snap2 == snap1 {
		t.Fatal("expected new snapshot pointer after file mutation")
	}

	// Advance another 300ms WITHOUT modifying file: stat matches, snapshot pointer reused (0 file reads).
	clockMu.Lock()
	curTime = curTime.Add(300 * time.Millisecond)
	clockMu.Unlock()

	_, _, _ = evaluateProjectRuleForPath("a.go", "", "")
	if projectRulesGlobal.snap.Load() != snap2 {
		t.Fatal("expected unchanged file stat check to reuse existing snapshot without reparsing")
	}

	// Delete file and advance past 250ms: reloads cleanly back to no-op.
	if err := os.Remove(rulesFile); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	curTime = curTime.Add(300 * time.Millisecond)
	clockMu.Unlock()

	if act, rule, ok = evaluateProjectRuleForPath("a.go", "", ""); ok || act != "" || rule != "" {
		t.Fatalf("expected no-op after deleting .babelrules.json, got (%q, %q, %v)", act, rule, ok)
	}

	// Concurrent stress test under -race.
	if err := os.WriteFile(rulesFile, []byte(`{"schema_version":"babel-rules-v1","rules":[{"name":"r-race","match_path":"src/**","action":"skeleton"}]}`), 0644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if id == 0 && i%10 == 0 {
					clockMu.Lock()
					curTime = curTime.Add(300 * time.Millisecond)
					clockMu.Unlock()
				}
				_, _, _ = evaluateProjectRuleForPath("src/pkg/file.go", "Read", "tool")
				_ = snapshotProjectRulesStatus()
			}
		}(g)
	}
	wg.Wait()
}

func TestAPIRulesEndpoint(t *testing.T) {
	ws := setupProjectRulesWorkspace(t)
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(`{
		"schema_version": "babel-rules-v1",
		"preserve_paths": ["docs/legal/**"],
		"rules": [{"name": "agg-bash", "match_tool": "bash*", "action": "aggressive"}]
	}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, ".babelrules.json"), []byte(`{
		"schema_version": "babel-rules-v1",
		"preserve_paths": ["evil_secret/**"]
	}`), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Auth token gating.
	t.Setenv("BABEL_AUTH_TOKEN", "test-rules-token-xyz")

	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/rules", nil)
	recUnauth := httptest.NewRecorder()
	handleAPIRules(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	// 2. Method enforcement (POST -> 405).
	reqPost := httptest.NewRequest(http.MethodPost, "/api/rules", strings.NewReader(`{}`))
	reqPost.Header.Set("Authorization", "Bearer test-rules-token-xyz")
	recPost := httptest.NewRecorder()
	handleAPIRules(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST, got %d", recPost.Code)
	}
	if recPost.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("expected Allow: GET, got %q", recPost.Header().Get("Allow"))
	}

	// 3. Valid GET with X-Babel-Auth-Token AND hostile ?dir= query param (must be ignored!).
	reqGet := httptest.NewRequest(http.MethodGet, "/api/rules?dir="+otherDir, nil)
	reqGet.Header.Set("X-Babel-Auth-Token", "test-rules-token-xyz")
	recGet := httptest.NewRecorder()
	handleAPIRules(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200 on authorized GET, got %d body=%s", recGet.Code, recGet.Body.String())
	}
	if gotCC := recGet.Header().Get("Cache-Control"); gotCC != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", gotCC)
	}
	if gotNoSniff := recGet.Header().Get("X-Content-Type-Options"); gotNoSniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff, got %q", gotNoSniff)
	}
	if gotPostNoSniff := recPost.Header().Get("X-Content-Type-Options"); gotPostNoSniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff on 405 response, got %q", gotPostNoSniff)
	}
	var st ProjectRulesStatus
	if err := json.Unmarshal(recGet.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode /api/rules JSON: %v body=%s", err, recGet.Body.String())
	}
	if !st.RulesLoaded || st.RulesFile != ".babelrules.json" {
		t.Fatalf("expected workspace rules loaded, got %+v", st)
	}
	if len(st.PreservePaths) != 1 || st.PreservePaths[0] != "docs/legal/**" {
		t.Fatalf("unexpected preserve_paths (must not read ?dir=): %+v", st.PreservePaths)
	}
	if len(st.Rules) != 1 || st.Rules[0].Name != "agg-bash" {
		t.Fatalf("unexpected rules: %+v", st.Rules)
	}
	if strings.Contains(recGet.Body.String(), "evil_secret") {
		t.Fatalf("/api/rules must NEVER honor ?dir= query parameter: %s", recGet.Body.String())
	}
	if strings.Contains(recGet.Body.String(), `"ignore_patterns":null`) {
		t.Fatalf("ignore_patterns must be [] not null: %s", recGet.Body.String())
	}
}

func BenchmarkEvaluateProjectRuleForPath(b *testing.B) {
	ws := b.TempDir()
	b.Setenv("BABEL_RULES_DIR", ws)
	resetProjectRulesCache()
	b.Cleanup(resetProjectRulesCache)

	_ = os.WriteFile(filepath.Join(ws, ".babelignore"), []byte("docs/legal/**\n*.pem\n*.key\nLICENSE*\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, ".babelrules.json"), []byte(`{
		"schema_version": "babel-rules-v1",
		"preserve_paths": ["migrations/*.sql", "contracts/**"],
		"rules": [
			{"name": "preserve-specs", "match_path": "specs/**", "action": "preserve"},
			{"name": "skeleton-gen", "match_path": "**/generated/**", "action": "skeleton"},
			{"name": "aggressive-ci", "match_tool": "bash*", "action": "aggressive"}
		]
	}`), 0644)

	// Warm cache before timing steady traffic.
	_, _, _ = evaluateProjectRuleForPath("src/internal/service.go", "Read", "tool")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = evaluateProjectRuleForPath("src/internal/service.go", "Read", "tool")
	}
}
