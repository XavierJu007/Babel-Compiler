package main

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

func referenceShortHash(s string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(h[:])[:12]
}

func TestComposeDialectPromptHashMatchesReferenceAndStreamsGuidance(t *testing.T) {
	isolateCompilerLibraries(t)

	cases := []struct {
		name    string
		mode    string
		domains []string
		text    string
	}{
		{
			name:    "zh_no_guidance_default",
			mode:    "",
			domains: nil,
			text:    "请保持输出简洁。",
		},
		{
			name:    "en_only_with_guidance",
			mode:    "mixed",
			domains: []string{"api-contract", "application-security"},
			text:    "POST /orders must include Idempotency-Key and verify caller_id == order.owner_id; only if authenticated, otherwise return HTTP 401. " + strings.Repeat("Check authorization scope and replay protection. ", 6),
		},
		{
			name:    "zh_long_guidance_multi_chunk",
			mode:    "code-audit",
			domains: []string{"common", "application-security", "api-contract", "concurrency"},
			text:    "仅当鉴权通过且携带幂等键 Idempotency-Key 时才允许扣减库存；若发生并发冲突必须使用 CAS 版本号原子更新，不得越权访问或跳过证据校验。",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := composeDialect(tc.mode, tc.domains, tc.text)
			if err != nil {
				t.Fatalf("composeDialect failed: %v", err)
			}
			clean, err := normalizeDialectMode(tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			packs, err := resolveDomainPacks(clean, expandAutoDomainNames(tc.domains, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			var fp strings.Builder
			fp.WriteByte('[')
			for i, p := range packs {
				if i > 0 {
					fp.WriteByte(',')
				}
				fp.WriteString(p.fingerprint)
			}
			fp.WriteByte(']')
			wantHash := referenceShortHash(d.Prompt + "\n" + d.Guidance + "\n" + fp.String())
			if d.PromptHash != wantHash {
				t.Fatalf("PromptHash mismatch: got %q want %q", d.PromptHash, wantHash)
			}
		})
	}

	// Verify fingerprint fallback when a DomainPack only populates string fingerprint.
	manualPacks := []DomainPack{{fingerprint: `{"name":"manual","version":1}`}}
	longGuidance := strings.Repeat("rule: preserve bounds <= 10s; ", 25)
	got := computeDialectPromptHash(composedCompilerPromptBytes, longGuidance, manualPacks)
	want := referenceShortHash(composedCompilerPrompt + "\n" + longGuidance + "\n[" + manualPacks[0].fingerprint + "]")
	if got != want {
		t.Fatalf("computeDialectPromptHash fallback mismatch: got %q want %q", got, want)
	}
}

func TestGuardsNumericFastPathsPreserveExactSemantics(t *testing.T) {
	// Operator matching: ASCII symbols, English phrases with word boundaries, Chinese operators, and non-operators.
	opCases := []struct {
		before, after string
		wantOp        string
	}{
		{"limit >= ", " ms", ">="},
		{"limit <= ", " ms", "<="},
		{"count != ", " items", "!="},
		{"x == ", " y", "="},
		{"x --- ", " y", ""},
		{"", " <= x", ">="},
		{"x <= ", " >= y", "<="},
		{"x <= ", " <= y", ""},
		{"count ", " items", ""},
		{"token ", " items", ""},
		{"ratio ", " items", ""},
		{"at least ", " items", ">="},
		{"AT MOST ", " items", "<="},
		{"greater than or equal to ", " items", ">="},
		{"Less Than Or Equal To ", " items", "<="},
		{"flat least ", " items", ""},
		{"不低于 ", " 元", ">="},
		{"不超过 ", " 次", "<="},
		{"must not exceed ", " ms", ""},
		{"¬(x >= ", ")", ""},
	}
	for _, tc := range opCases {
		if got := adjacentNumberOperator(tc.before, tc.after); got != tc.wantOp {
			t.Fatalf("adjacentNumberOperator(%q, %q) = %q, want %q", tc.before, tc.after, got, tc.wantOp)
		}
	}

	// Subject matching: length boundaries, mixed digits/identifiers, Han lengths.
	subjCases := []struct {
		prefix, op string
		want       string
	}{
		{"limit >= ", ">=", "limit"},
		{"1.2_ab >= ", ">=", "_ab"},
		{"1.2a >= ", ">=", ""},
		{strings.Repeat("a", 32) + " >= ", ">=", strings.Repeat("a", 32)},
		{"a" + strings.Repeat("1", 32) + " >= ", ">=", ""},
		{"退款额 <= ", "<=", "退款额"},
		{"额 <= ", "<=", ""},
		{"一二三四五六七八九十 <= ", "<=", "三四五六七八九十"},
		{"limit ", "", ""},
	}
	for _, tc := range subjCases {
		if got := adjacentNumberSubject(tc.prefix, tc.op); got != tc.want {
			t.Fatalf("adjacentNumberSubject(%q, %q) = %q, want %q", tc.prefix, tc.op, got, tc.want)
		}
	}

	// Per-second unit normalization including trailing Unicode ideographic space.
	nums := numberOccurrences("限流每秒 <= 50 次，或 per second >= 10 次，普通 3 次，每秒 <=\u3000 20 次")
	if len(nums) != 4 || nums[0].Unit != "req/s" || nums[1].Unit != "req/s" || nums[2].Unit != "次" || nums[3].Unit != "req/s" {
		t.Fatalf("unexpected numberOccurrences units: %+v", nums)
	}

	// Boundary case: end + 32 == len(s) must not panic in unitLimit rune alignment.
	exact32 := "5" + strings.Repeat(" ", 32)
	if got := numberOccurrences(exact32); len(got) != 1 || got[0].Value != "5" {
		t.Fatalf("exact end+32 boundary failed: %+v", got)
	}

	// Shared outline mask across structuralNumberSpans and legend checks.
	textWithList := "1. 超时上限 100 ms\n2. 重试上限 200 ms\n"
	mask := outlineLiteralMask(textWithList)
	gotWithMask := numberOccurrencesWithMask(textWithList, &mask)
	gotDirect := numberOccurrences(textWithList)
	if !reflect.DeepEqual(gotWithMask, gotDirect) || len(gotDirect) != 2 {
		t.Fatalf("numberOccurrencesWithMask drifted: %+v vs %+v", gotWithMask, gotDirect)
	}
}

func TestGuardsModalAndLegendFastPathsPreserveExactSemantics(t *testing.T) {
	// constraintClauses: English word boundaries, Chinese markers, short modals, coordination.
	en := "Format the output. Do not know why, but caller MUST NOT delete logs and should verify audit or trace."
	enClauses := constraintClauses(en)
	if len(enClauses) < 2 {
		t.Fatalf("expected English constraint clauses, got %+v", enClauses)
	}
	foundProhibit := false
	foundRec := false
	for _, c := range enClauses {
		if c.Kind == "prohibition" && strings.Contains(c.Body, "deletelogs") {
			foundProhibit = true
		}
		if c.Kind == "recommendation" && c.Body == "verifyaudit" {
			foundRec = true
		}
	}
	if !foundProhibit || !foundRec {
		t.Fatalf("missing expected English/coordinated clauses: %+v", enClauses)
	}

	// Word without coordination ("band", "order") must not split; "and"/"or" with space must split.
	if items := coordinatedModalItems("check band order"); items != nil {
		t.Fatalf("unexpected split on non-coordinated words: %+v", items)
	}
	if items := coordinatedModalItems("check logs OR verify trace"); len(items) != 2 {
		t.Fatalf("expected uppercase OR split, got %+v", items)
	}

	// Short modals skip compounds and keep uncompounded actions.
	shortClauses := constraintClauses("免费配送；禁用缓存；禁导出报表；免提交复核。")
	if len(shortClauses) != 2 || shortClauses[0].Kind != "prohibition" || shortClauses[1].Kind != "exemption" {
		t.Fatalf("short modal filtering drifted: %+v", shortClauses)
	}

	// Legend header detection with precheck and mask sharing.
	if h := hasNewlyAddedLegendHeader("普通说明", "普通约束: >= 10ms"); h != "" {
		t.Fatalf("unexpected legend rejection on clean text: %q", h)
	}
	if h := hasNewlyAddedLegendHeader("普通说明", "```md\nLegend: A=1\n```\n正文"); h != "" {
		t.Fatalf("fenced Legend triggered false positive: %q", h)
	}
	if h := hasNewlyAddedLegendHeader("普通说明", "**GLOSSARY**: A=1"); h != "glossary" {
		t.Fatalf("expected case-insensitive GLOSSARY header detection, got %q", h)
	}

	// Quoted literals fast-path on quote-free pathological braces.
	if got := protectedQuotedLiterals(strings.Repeat("{\n", 5000)); got != nil {
		t.Fatalf("expected nil for quote-free braces, got %v", got)
	}
}

func BenchmarkTechnicalTokens(b *testing.B) {
	sys15 := buildRealCodingAgentSystemPrompt()
	bilingualSpec := strings.Repeat("核心接口 POST /api/v2/transfers 必须校验 X-Idempotency-Key 与 fencing_token；使用 TLS1.3 / v2.1 协议并保持 userId 与 max_retries=3 一致。\n", 40)
	plainProse := strings.Repeat("Please review the pull request carefully and explain any risk clearly in concise language. 请在确认所有约束后再给出简洁说明。\n", 30)
	headersAndFlags := strings.Repeat("Require X-Request-ID, X-Signature-256, and X-Idempotency-Key; invoke git reset --hard or push --force-with-lease with --no-pager and --count=1.\n", 40)

	inputs := []struct {
		name string
		text string
	}{
		{"sys15", sys15},
		{"bilingual_spec", bilingualSpec},
		{"plain_prose", plainProse},
		{"headers_flags", headersAndFlags},
	}

	for _, in := range inputs {
		b.Run(in.name+"/before_regex", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = technicalTokensRegexRef(in.text)
			}
		})
		b.Run(in.name+"/after_scanner", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = technicalTokens(in.text)
			}
		})
	}
}

func BenchmarkGuardsLiteral(b *testing.B) {
	sys15 := buildRealCodingAgentSystemPrompt()
	sys15Comp, _, _, _ := localCompressDeterministic(sys15, "o200k_base", nil)
	if sys15Comp == "" {
		sys15Comp = sys15
	}
	bilingualOrig := "核心接口 `POST /api/v1/settlements` 必须携带 `X-Idempotency-Key` 与 `fencing_token`；请求体 <= 10 MB，限流每秒 <= 200 次，超时 30 秒且最多重试 3 次。"
	bilingualComp := "`POST /api/v1/settlements`: MUST带`X-Idempotency-Key`+`fencing_token`; 请求体<=10 MB, 限流<=200req/s, 超时30s, 重试<=3次。"
	plainOrig := strings.Repeat("Please review the request carefully and summarize the behavior without changing meaning. ", 20)
	plainComp := strings.Repeat("Review request and summarize behavior without changing meaning. ", 20)

	b.Run("checkLiteralInvariants/sys15", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = checkLiteralInvariants(sys15, sys15Comp)
		}
	})
	b.Run("checkLiteralInvariants/plain_prose", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = checkLiteralInvariants(plainOrig, plainComp)
		}
	})
	b.Run("checkDeterministicInvariants/bilingual_spec", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = checkDeterministicInvariants(bilingualOrig, bilingualComp, nil)
		}
	})
}

func BenchmarkGuardsModal(b *testing.B) {
	sys15 := buildRealCodingAgentSystemPrompt()
	bilingualSpec := strings.Repeat("核心接口 POST /api/v2/transfers 必须校验 X-Idempotency-Key；不得修改生产数据或跳过审计，普通变更无须审批；MUST NOT delete audit logs.\n", 20)
	plainProse := strings.Repeat("Please review the pull request carefully and explain any risk clearly in concise language. 请在确认所有约束后再给出简洁说明。\n", 30)

	inputs := []struct {
		name string
		text string
	}{
		{"sys15", sys15},
		{"bilingual_spec", bilingualSpec},
		{"plain_prose", plainProse},
	}

	for _, in := range inputs {
		b.Run(in.name+"/before_regex", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = legacyConstraintClausesCore(in.text, true)
			}
		})
		b.Run(in.name+"/after_scanner", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = constraintClausesInvariant(in.text)
			}
		})
	}
}

func BenchmarkGuardsNumeric(b *testing.B) {
	sys15 := buildRealCodingAgentSystemPrompt()
	bilingualSpec := strings.Repeat("核心接口请求体 <= 10 MB，不得超过 20 MiB；限流每秒 <= 200 次，超时 30 秒且最多重试 3 次，5次/min 不大于 100 元，配置 `connect_timeout` <= 5s。\n", 20)
	plainProse := strings.Repeat("Please review the pull request carefully and explain any risk clearly in concise language. 请在确认所有约束后再给出简洁说明。\n", 30)

	inputs := []struct {
		name string
		text string
	}{
		{"sys15", sys15},
		{"bilingual_spec", bilingualSpec},
		{"plain_prose", plainProse},
	}

	for _, in := range inputs {
		b.Run(in.name+"/before_regex", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = legacyNumberOccurrences(in.text)
			}
		})
		b.Run(in.name+"/after_scanner", func(b *testing.B) {
			b.SetBytes(int64(len(in.text)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = numberOccurrencesWithMask(in.text, nil)
			}
		})
	}
}
