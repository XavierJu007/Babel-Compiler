package main

import (
	"strings"
	"testing"
)

func TestDomainGuidanceDoesNotMatchReadOnlyInsideThreadOnly(t *testing.T) {
	pack := getBuiltinDomainPacks()["application-security"]
	guidance := selectDomainGuidance([]DomainPack{pack}, "Keep the thread-only option unchanged.")
	if strings.Contains(guidance, `"canonical":"scope"`) || strings.Contains(guidance, "操作范围与副作用") {
		t.Fatalf("read-only matched inside the unrelated thread-only identifier: %s", guidance)
	}
	guidance = selectDomainGuidance([]DomainPack{pack}, "Use READ-ONLY access.")
	if !strings.Contains(guidance, `"canonical":"scope"`) {
		t.Fatalf("a complete read-only term should still select English-safe guidance, got: %s", guidance)
	}
	if strings.Contains(guidance, `"公开表达"`) || strings.Contains(guidance, `"示例"`) || containsHanScript(guidance) {
		t.Fatalf("English-only guidance leaked Chinese keys, canonical, or examples: %s", guidance)
	}
	zhGuidance := selectDomainGuidance([]DomainPack{pack}, "仅在测试环境执行只读检查。")
	if !strings.Contains(zhGuidance, `"公开表达":"操作范围与副作用"`) {
		t.Fatalf("Chinese prompt should keep full Chinese canonical guidance, got: %s", zhGuidance)
	}
}

func TestDomainTermsRequireBoundariesAroundEnglishPhrases(t *testing.T) {
	for _, tc := range []struct {
		text, term string
		want       bool
	}{
		{"keep the empty settings file", "empty set", false},
		{"myidempotency-key is a separate field", "Idempotency-Key", false},
		{"idempotency-keysuffix is a separate field", "Idempotency-Key", false},
		{"thread-only and read-onlyish are different identifiers", "read-only", false},
		{"thread-only; read-only", "read-only", true},
		{"an empty set", "empty set", true},
		{"send Idempotency-Key", "Idempotency-Key", true},
		{"仅允许read-only操作", "READ-ONLY", true},
		{"金额 >= 5", ">=", true},
		{"禁止修改订单", "禁止", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := domainTermMatches(strings.ToLower(tc.text), tc.term); got != tc.want {
				t.Fatalf("match %q in %q = %v; want %v", tc.term, tc.text, got, tc.want)
			}
		})
	}
}

func TestBuiltinDomainTriggerPrecisionShortGuidanceAndCommonReservation(t *testing.T) {
	isolateCompilerLibraries(t)

	// 1. Common pack must not trigger on ubiquitous stopwords or substring matches like 若干.
	common := getBuiltinDomainPacks()["common"]
	for _, benign := range []string{
		"If the user and system agree or not, it may or should wait after or before the check.",
		"如果若干条件成立，不得跳过检查，之前和之后都要记录。",
	} {
		if got := selectDomainGuidance([]DomainPack{common}, benign); got != "" {
			t.Fatalf("common unexpectedly triggered on stopword prose %q: %s", benign, got)
		}
	}

	// 2. Short prompts (<500 tok) omit 示例 while long prompts include 示例 (when non-English-only).
	shortZh := "仅当签名有效时允许处理请求，禁止修改生产数据。"
	shortGuidance := selectDomainGuidance([]DomainPack{common}, shortZh)
	if !strings.Contains(shortGuidance, `"公开表达":"条件与逻辑关系"`) || strings.Contains(shortGuidance, `"示例"`) {
		t.Fatalf("short prompt guidance should include entry without 示例: %s", shortGuidance)
	}
	longZh := shortZh + strings.Repeat(" 审批通过且保留审计记录。", 120)
	longGuidance := selectDomainGuidance([]DomainPack{common}, longZh)
	if !strings.Contains(longGuidance, `"示例"`) {
		t.Fatalf("long prompt guidance should include 示例: %s", longGuidance)
	}

	// 3. Common pack uses ASCII -> instead of →.
	relGuidance := selectDomainGuidance([]DomainPack{common}, "当阈值大于或等于50时保留边界。")
	if strings.Contains(relGuidance, "→") || !strings.Contains(relGuidance, "->") {
		t.Fatalf("expected ASCII -> in common/relations guidance, got: %s", relGuidance)
	}

	// 4. Case-sensitive HTTP methods & tightened coding-agent triggers eliminate false suggestions,
	//    while Chinese coding-agent prompts suggest coding-agent cleanly.
	for _, benign := range []string{
		"Get the config file, put it into /tmp, and delete the old backup.",
		"Verify the exact token count and timeout without adding any comment.",
	} {
		if got := suggestDomainsForText(benign, 2); len(got) != 0 {
			t.Fatalf("expected no auto-suggested domains for %q, got %+v", benign, got)
		}
	}
	zhAgent := "修改代码前先检查单元测试和调用方，禁止强推分支，不要泄露密钥和令牌。"
	zhSuggestions := suggestDomainsForText(zhAgent, 2)
	if len(zhSuggestions) == 0 || zhSuggestions[0].Name != "coding-agent" {
		t.Fatalf("expected coding-agent suggestion for Chinese agent prompt, got %+v", zhSuggestions)
	}

	// 5. Common entries are reserved within maxSelectedDomainEntries=8 even when >=8 other entries match.
	packs, err := resolveDomainPacks("", []string{"api-contract", "application-security", "concurrency", "coding-agent"})
	if err != nil {
		t.Fatal(err)
	}
	multiText := "仅当鉴权通过且权限校验完成，必须保留日志；允许测试环境只读。POST /orders 必须带 Idempotency-Key；处理 null 与 409；CAS version expectedVersion 原子更新；并发并行 retry 取消；修改代码前先检查调用方与单元测试，最小改动保留注释，禁止强推分支，不要泄露密钥令牌。"
	multiGuidance := selectDomainGuidance(packs, multiText)
	if !strings.Contains(multiGuidance, `"公开表达":"条件与逻辑关系"`) && !strings.Contains(multiGuidance, `"公开表达":"事实否定与规范模态"`) {
		t.Fatalf("expected common entries to be reserved within 8-entry cap, got: %s", multiGuidance)
	}
}
