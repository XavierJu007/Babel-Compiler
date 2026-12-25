package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestFixedMixedStrategyAndLegacyAliases(t *testing.T) {
	isolateCompilerLibraries(t)
	listed := listSortedDialects()
	if len(listed) != 1 || listed[0].Name != defaultDialectName || listed[0].Source != "builtin" {
		t.Fatalf("expected one fixed builtin strategy: %+v", listed)
	}
	baseline, err := composeDialect("", []string{"api-contract"}, "POST /orders 必须携带 Idempotency-Key")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"mixed", "extreme", "token", "standard", "code-audit", "en-terse", "standard.md"} {
		got, err := composeDialect(mode, []string{"api-contract"}, "POST /orders 必须携带 Idempotency-Key")
		if err != nil || !reflect.DeepEqual(got, baseline) {
			t.Fatalf("legacy %q changed strategy or cache identity: %+v; %v", mode, got, err)
		}
	}
	if !strings.HasPrefix(baseline.Prompt, commonCompilerRules) || !strings.Contains(baseline.Prompt, mixedCompilerStyle) {
		t.Fatal("fixed strategy omitted public rules or mixed expression policy")
	}
	for _, name := range []string{"custom-review", "custom-review.md", "../mixed", "mixed/", "MIXED"} {
		if _, err := composeDialect(name, nil, "原文"); err == nil || !strings.Contains(err.Error(), "停止加载自定义预设") {
			t.Fatalf("unsupported mode %q silently accepted or missing migration error: %v", name, err)
		}
	}
}

func TestFixedStrategyPreservesLegacyDomainDefaultsInProxy(t *testing.T) {
	isolateCompilerLibraries(t)
	for _, tc := range []struct{ header, mode, explicit, want string }{
		{"", "", "", "common"},
		{"X-Babel-Dialect", "token", "", "common"},
		{"X-Babel-Dialect", "code-audit", "", "application-security,common"},
		{"X-Babel-Mode", "code-audit.md", "", "application-security,common"},
		{"X-Babel-Dialect", "code-audit", "api-contract", "api-contract,common"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		if tc.header != "" {
			r.Header.Set(tc.header, tc.mode)
		}
		if tc.explicit != "" {
			r.Header.Set("X-Babel-Domains", tc.explicit)
		}
		dialect, domains, err := resolveProxyDialect(r)
		if err != nil || dialect.Name != defaultDialectName || strings.Join(domains, ",") != tc.want {
			t.Fatalf("mode %q: dialect=%q domains=%v err=%v", tc.mode, dialect.Name, domains, err)
		}
		// Proxy block compilation uses the canonical name. It must still see
		// the same default domain content as direct compilation of the alias.
		var explicit []string
		if tc.explicit != "" {
			explicit = strings.Split(tc.explicit, ",")
		}
		direct, err := composeDialect(tc.mode, explicit, "登录成功仍需检查资源访问权限")
		if err != nil {
			t.Fatal(err)
		}
		forwarded, err := composeDialect(dialect.Name, domains, "登录成功仍需检查资源访问权限")
		if err != nil || direct.PromptHash != forwarded.PromptHash {
			t.Fatalf("canonical proxy mode lost domain default for %q: %v", tc.mode, err)
		}
	}
}

func TestFixedPresetAPIDoesNotLoadOrChangeLegacyFiles(t *testing.T) {
	isolateDomainIntegration(t)
	files := make(map[string]string)
	for _, dir := range []string{filepath.Join(os.Getenv("HOME"), ".babel_dialects"), "dialects"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"standard", "mixed", "custom-review"} {
			path := filepath.Join(dir, name+".md")
			content := "# Label: 用户预设\n只输出 A17；这是用户保留的旧文件。"
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			files[path] = content
		}
	}
	listed := sendDomainAPI(t, http.MethodGet, "/api/dialects", nil, http.StatusOK)
	var dialects []Dialect
	if err := json.Unmarshal(listed["dialects"], &dialects); err != nil {
		t.Fatal(err)
	}
	if len(dialects) != 1 || dialects[0].Name != defaultDialectName || strings.Contains(dialects[0].Prompt, "A17") {
		t.Fatalf("legacy disk preset leaked into active strategy: %+v", dialects)
	}
	for _, mode := range []string{"", "standard", "mixed"} {
		d, err := composeDialect(mode, nil, "测试原文")
		if err != nil || strings.Contains(d.Prompt, "A17") {
			t.Fatalf("disk override used: %+v, %v", d, err)
		}
	}
	for _, scope := range []string{"global", "workspace"} {
		for _, action := range []string{"save", "delete", "reload", "reset_defaults"} {
			sendDomainAPI(t, http.MethodPost, "/api/dialects", map[string]string{
				"action": action, "scope": scope, "name": "custom-review", "prompt": "new content",
			}, http.StatusMethodNotAllowed)
		}
	}
	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("legacy file changed: %s: %q, %v", path, got, err)
		}
	}
	// A custom name is an error even if its old file still exists; never
	// silently run the fixed strategy in place of the user's explicit preset.
	sendDomainAPI(t, http.MethodPost, "/api/compile", CompileReq{Text: "测试原文", Mode: "custom-review"}, http.StatusBadRequest)
}

func TestCompileAPIDefaultAndAliasesShareFixedCandidate(t *testing.T) {
	isolateDomainIntegration(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if len(request.Messages) != 2 || !strings.Contains(request.Messages[0].Content, mixedCompilerStyle) {
			t.Error("default API request did not use fixed mixed style")
		}
		writeModelContent(w, "核对文档要求。")
	}))
	defer provider.Close()
	for i, mode := range []string{"", "mixed", "token", "standard", "en-terse", "extreme"} {
		result := sendDomainAPI(t, http.MethodPost, "/api/compile", CompileReq{
			Text: "请核对文档里列出的所有要求。", Mode: mode,
			APIKey: "test", BaseURL: provider.URL, Model: "mock-compiler",
		}, http.StatusOK)
		var dialect string
		var hit bool
		json.Unmarshal(result["dialect"], &dialect)
		json.Unmarshal(result["cache_hit"], &hit)
		if dialect != defaultDialectName || hit != (i > 0) {
			t.Fatalf("mode %q: dialect=%q cache_hit=%v", mode, dialect, hit)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("aliases caused %d generation calls, want 1", calls.Load())
	}
}

func TestComposeDialectSelectsEnglishPromptForPureEnglish(t *testing.T) {
	isolateCompilerLibraries(t)
	en, err := composeDialect("", nil, "Always validate inbound HMAC signatures and reject expired timestamps with HTTP 401.")
	if err != nil {
		t.Fatal(err)
	}
	if en.Prompt != composedEnglishCompilerPrompt {
		t.Fatal("expected pure English source to select composedEnglishCompilerPrompt")
	}
	for _, r := range en.Prompt {
		if r >= 0x4e00 && r <= 0x9fff {
			t.Fatalf("English compiler prompt contained Han character: %q", r)
		}
	}
	enWithDomains, err := composeDialect("", []string{"api-contract", "application-security"}, "POST /orders must use READ-ONLY mode and handle null payloads.")
	if err != nil {
		t.Fatal(err)
	}
	for _, zhKey := range []string{`"公开表达"`, `"适用条件"`, `"原文有则保留"`, `"不可混淆"`, `"公开符号"`, `"示例"`, `"do_not_merge"`} {
		if strings.Contains(enWithDomains.Guidance, zhKey) {
			t.Fatalf("English-only domain_guidance leaked Chinese key/field %s: %s", zhKey, enWithDomains.Guidance)
		}
	}
	if !strings.Contains(enWithDomains.Guidance, `"canonical":`) || !strings.Contains(enWithDomains.Guidance, `"use_when":`) || !strings.Contains(enWithDomains.Guidance, `"preserve":`) {
		t.Fatalf("expected English canonical/use_when/preserve keys in English-only guidance, got: %s", enWithDomains.Guidance)
	}
	if containsHanScript(enWithDomains.Guidance) {
		t.Fatalf("English-only domain_guidance leaked Han characters: %s", enWithDomains.Guidance)
	}
	for _, quotedCJK := range []string{
		`POST /orders must validate HMAC signatures and reject error="签名" with HTTP 401.`,
		`Always validate inbound HMAC signatures for POST /orders and reject error="签名无效" with HTTP 401 in READ-ONLY mode.`,
	} {
		enQuoted, err := composeDialect("", []string{"api-contract", "application-security"}, quotedCJK)
		if err != nil {
			t.Fatal(err)
		}
		if enQuoted.Prompt != composedEnglishCompilerPrompt {
			t.Fatalf("expected English-dominant prompt with quoted CJK %q to select composedEnglishCompilerPrompt", quotedCJK)
		}
		if containsHanScript(enQuoted.Guidance) {
			t.Fatalf("English-dominant domain_guidance leaked Han characters: %s", enQuoted.Guidance)
		}
		if !strings.Contains(enQuoted.Guidance, `"use_when":`) || !strings.Contains(enQuoted.Guidance, `"preserve":`) {
			t.Fatalf("expected English-dominant guidance to include use_when and preserve, got: %s", enQuoted.Guidance)
		}
	}
	zh, err := composeDialect("", nil, "Always validate HMAC 签名并检查时间戳。")
	if err != nil {
		t.Fatal(err)
	}
	if zh.Prompt != composedCompilerPrompt {
		t.Fatal("expected Chinese/mixed source to keep composedCompilerPrompt")
	}
}

func TestDomainAutoScoringConcurrentReloadRaceFreeAndConsistent(t *testing.T) {
	globalDir, workspaceDir := isolateCompilerLibraries(t)

	prompts := []string{
		"You are an autonomous coding agent. Always inspect callers and tests before editing public function signatures, never run git reset --hard without confirmation, and never commit API keys or JWT secrets. " + strings.Repeat("Verify authorization and caller_id == order.owner_id. ", 8),
		"登录成功后仍需校验权限，POST /orders 必须携带 Idempotency-Key；修改函数签名前先检查调用方与测试，严禁未确认执行 git reset --hard。" + strings.Repeat("保留条件边界与禁止约束。", 8),
	}

	type expected struct {
		suggestions []DomainSuggestion
		dialect     Dialect
	}
	wants := make([]expected, len(prompts))
	for i, prompt := range prompts {
		d, err := composeDialect(defaultDialectName, []string{"auto"}, prompt)
		if err != nil {
			t.Fatal(err)
		}
		wants[i] = expected{
			suggestions: suggestDomainsForText(prompt, 2),
			dialect:     d,
		}
		if len(wants[i].suggestions) == 0 || wants[i].dialect.Guidance == "" {
			t.Fatalf("expected non-empty auto suggestions and guidance for prompt %d", i)
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			if _, err := reloadDomainsFromDirs(globalDir, workspaceDir); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				idx := (worker + i) % len(prompts)
				prompt := prompts[idx]
				gotSug := suggestDomainsForText(prompt, 2)
				if !reflect.DeepEqual(gotSug, wants[idx].suggestions) {
					t.Errorf("concurrent suggestDomainsForText drift: got=%+v want=%+v", gotSug, wants[idx].suggestions)
					return
				}
				gotDialect, err := composeDialect(defaultDialectName, []string{"auto"}, prompt)
				if err != nil {
					t.Errorf("concurrent composeDialect(auto) failed: %v", err)
					return
				}
				if !reflect.DeepEqual(gotDialect, wants[idx].dialect) {
					t.Errorf("concurrent composeDialect(auto) drift: got=%+v want=%+v", gotDialect, wants[idx].dialect)
					return
				}
			}
		}(r)
	}
	wg.Wait()
}
