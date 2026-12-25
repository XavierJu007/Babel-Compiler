package verification

import (
	"context"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

type stubCaller struct {
	model   string
	outputs []string
	idx     int
	err     error
}

func (s *stubCaller) ModelName() string { return s.model }
func (s *stubCaller) Call(_ context.Context, _, _ string, _ float64, _ int) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	if s.idx >= len(s.outputs) {
		return "", nil
	}
	out := s.outputs[s.idx]
	s.idx++
	return out, nil
}

func TestLocalGuardsLiteralNumericModal(t *testing.T) {
	// Literal guard catches dropped CLI flag / technical token
	if issues := CheckLiteralInvariants("Run `babel doctor --json` with /api/config", "Run `babel doctor`"); len(issues) == 0 {
		t.Fatal("expected literal guard failure for dropped --json / /api/config")
	}

	// Numeric guard catches unit/operator/subject swap
	if issues := CheckDeterministicInvariants("退款额<=500元；运费<=200元", "退款额<=200元；运费<=500元", nil); len(issues) == 0 {
		t.Fatal("expected numeric guard failure for subject swap")
	}

	// Modal guard catches permission -> prohibition flip
	if issues := CheckDeterministicInvariants("允许导出报表", "禁导出报表", nil); len(issues) == 0 {
		t.Fatal("expected modal guard failure for polarity flip")
	}

	// Equivalent safe compression passes all guards
	rep := RunLocalGuards("count 至少 5，超时 30 秒", "count >= 5；超时 30s", nil)
	if !rep.Passed() {
		t.Fatalf("expected equivalent numeric rewrite to pass, got %+v", rep.AllIssues())
	}
}

func TestCompareAndBlindVerifiers(t *testing.T) {
	okCaller := &stubCaller{model: "test-judge", outputs: []string{`{"pass":true,"missing":[]}`}}
	res := RunCompare(context.Background(), okCaller, "audit", "必须保留日志 30 天", "须保留日志30d", nil)
	if res.Status != "passed" || res.Method != "llm_compare" {
		t.Fatalf("expected compare pass, got %+v", res)
	}

	failCaller := &stubCaller{model: "test-judge", outputs: []string{`{"pass":false,"missing":["缺少重试次数"]}`}}
	resFail := RunCompare(context.Background(), failCaller, "audit", "超时后重试", "超时处理", nil)
	if resFail.Status != "failed" || len(resFail.Issues) != 1 {
		t.Fatalf("expected compare fail, got %+v", resFail)
	}

	reader := &stubCaller{
		model: "test-reader",
		outputs: []string{
			`{"schema_version":1,"entities":["日志"],"relations":[{"subject":"系统","relation":"保留","object":"日志","modality":"obligation","quantities":[{"value":"30","unit":"d","applies_to":"日志"}],"evidence":"须保留日志30d"}],"ambiguities":[]}`,
		},
	}
	comparator := &stubCaller{
		model:   "test-comparator",
		outputs: []string{`{"pass":true,"missing":[]}`},
	}
	blindRes := RunBlind(context.Background(), reader, comparator, "reader", "comparator", "必须保留日志 30 天", "须保留日志30d", nil)
	if blindRes.Status != "passed" || blindRes.Method != "blind_read" || len(blindRes.Stages) != 3 {
		t.Fatalf("expected blind validation pass, got %+v", blindRes)
	}
}

func TestSprint3StrictTechnicalLiteralsAndURLPunctuation(t *testing.T) {
	// 1. Hex literals (positive, negative, uppercase 0X, range endpoint) MUST be preserved.
	hexCases := []struct {
		name string
		orig string
		comp string
		fail bool
	}{
		{
			name: "dropped_hex_mask",
			orig: "Mask the status flags with 0x80ff before shifting.",
			comp: "Mask status flags before shifting.",
			fail: true,
		},
		{
			name: "mutated_hex_literal",
			orig: "Abort when sentinel equals 0xdeadbeef or offset -0x10.",
			comp: "Abort if sentinel==0xdeadbabe or offset -0x10.",
			fail: true,
		},
		{
			name: "preserved_hex_literals",
			orig: "Use mask 0x80ff, sentinel 0xdeadbeef, offset -0x10, and upper 0XFF.",
			comp: "Mask 0x80ff, sentinel 0xdeadbeef, offset -0x10, upper 0XFF.",
			fail: false,
		},
		// 2. Compiler error codes (TS, Rust E0xxx, staticcheck SAxxxx) MUST be preserved.
		{
			name: "dropped_ts_error_code",
			orig: "Fix TypeScript error TS2345 and Rust E0308 before enabling SA1019.",
			comp: "Fix TypeScript error and Rust E0308 before enabling SA1019.",
			fail: true,
		},
		{
			name: "mutated_rust_error_code",
			orig: "Ignore lint SA1019 only after resolving E0308.",
			comp: "Ignore lint SA1019 only after resolving E0309.",
			fail: true,
		},
		{
			name: "preserved_compiler_codes",
			orig: "Resolve TS2345, E0308, and SA1019 in CI.",
			comp: "Fix TS2345, E0308, SA1019 in CI.",
			fail: false,
		},
		// 3. Semver pre-release tags MUST not lose or mutate their pre-release suffix.
		{
			name: "dropped_semver_prerelease_tag",
			orig: "Pin compiler release to v2.1.3-rc.1 and SDK 1.2.3-beta.2.",
			comp: "Pin compiler release to v2.1.3 and SDK 1.2.3-beta.2.",
			fail: true,
		},
		{
			name: "mutated_semver_prerelease_tag",
			orig: "Deploy image v2.1.3-rc.1 to staging.",
			comp: "Deploy v2.1.3-rc.2 to staging.",
			fail: true,
		},
		{
			name: "preserved_semver_prerelease",
			orig: "Upgrade from 1.2.3-alpha to v2.1.3-rc.1.",
			comp: "Upgrade 1.2.3-alpha -> v2.1.3-rc.1.",
			fail: false,
		},
		// 4. URL/path sentence-final !/? punctuation must NOT cause false-positive rejections,
		//    while mutating or appending query parameters MUST still be rejected.
		{
			name: "path_sentence_exclamation_allowed",
			orig: "Never call /api/v1/admin/delete in production!",
			comp: "禁止调用 /api/v1/admin/delete!",
			fail: false,
		},
		{
			name: "url_sentence_question_allowed",
			orig: "Did you verify https://api.example.com/health before rollout?",
			comp: "上线前检查 https://api.example.com/health?",
			fail: false,
		},
		{
			name: "url_query_param_added_rejected",
			orig: "Only call https://api.example.com/health during checks.",
			comp: "Call https://api.example.com/health?debug=1 during checks.",
			fail: true,
		},
		{
			name: "url_query_param_mutated_rejected",
			orig: "Fetch https://api.example.com/items?mode=read&limit=10.",
			comp: "Fetch https://api.example.com/items?mode=reader&limit=10.",
			fail: true,
		},
	}

	for _, tc := range hexCases {
		t.Run(tc.name, func(t *testing.T) {
			issues := CheckLiteralInvariants(tc.orig, tc.comp)
			if tc.fail && len(issues) == 0 {
				t.Fatalf("expected literal guard failure for %s, got pass\norig=%q\ncomp=%q", tc.name, tc.orig, tc.comp)
			}
			if !tc.fail && len(issues) > 0 {
				t.Fatalf("expected literal guard pass for %s, got issues=%v\norig=%q\ncomp=%q", tc.name, issues, tc.orig, tc.comp)
			}
		})
	}
}

func TestQuotedTextsDifferentialEquivalence(t *testing.T) {
	origRE := regexp.MustCompile(`"(?:\\[^\r\n]|[^"\\\r\n])*"|'(?:\\[^\r\n]|[^'\\\r\n])*'|“[^”\r\n]*”|‘[^’\r\n]*’|「[^」\r\n]*」|『[^』\r\n]*』`)
	refQuoted := func(s string) []quotedText {
		if !strings.ContainsAny(s, "\"'“‘「『") {
			return nil
		}
		var result []quotedText
		for offset := 0; offset < len(s); {
			loc := origRE.FindStringIndex(s[offset:])
			if loc == nil {
				break
			}
			start, end := offset+loc[0], offset+loc[1]
			raw := s[start:end]
			offset = end
			if raw[0] == '\'' && (start > 0 && isASCIIIdentifier(s[start-1]) || end < len(s) && isASCIIIdentifier(s[end])) {
				offset = start + 1
				continue
			}
			_, left := utf8.DecodeRuneInString(raw)
			_, right := utf8.DecodeLastRuneInString(raw)
			result = append(result, quotedText{start, end, raw, raw[left : len(raw)-right]})
		}
		return result
	}

	cases := []string{
		"",
		`"`,
		`'`,
		`""`,
		`''`,
		`“”`,
		`‘’`,
		`「」`,
		`『』`,
		`plain text with no quotes at all`,
		`don't translate "exact value" or 'literal'`,
		`don't say 'hello'`,
		`don't "say" 'hello'`,
		`it's a 'test's and users' 'ok'`,
		`don''t break 'real'`,
		`a'b "hello" c'`,
		`"a\"b" "a\\\"b" "a\\\\" 'a\'b' 'a\\'`,
		`"unclosed 'real' bar`,
		`'unclosed "real" bar`,
		`“unclosed "real" bar`,
		`「unclosed 『real』 bar`,
		"\"a\\\"b\\\n\"ok\"",
		"\"a\\\"b\\\"\n\"ok\"",
		"\"a\\\\\\\n\"ok\"",
		"\"multi\nline\" 'multi\rline' “multi\nline” 「multi\rline」",
		`“中文” ‘单引’ 「书名」 『双书名』`,
		`“a\"b” —破折号— •列表• “真引号”`,
		"\"a\\中b\" 'x\\日本語'",
		"\"\\xE2\"ok\"",
		"\xe2\"ok\" \xe3'ok' \"a\\\xe4\" \xe2\x80\"hi\"",
		strings.Repeat(`\"`, 200) + ` 'real'`,
		strings.Repeat(`\'`, 200) + ` "real"`,
		strings.Repeat(`“`, 100) + `「real」`,
	}

	for i, s := range cases {
		got := quotedTexts(s)
		want := refQuoted(s)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d mismatch for %q:\ngot  = %#v\nwant = %#v", i, s, got, want)
		}
	}

	// Deterministic differential fuzz over 2,000 mixed ASCII/CJK/escape/apostrophe strings.
	tokens := []string{
		`"`, `'`, `\`, `\n`, "\n", "\r", `a`, `1`, `_`, ` `, `don't`,
		`“`, `”`, `‘`, `’`, `「`, `」`, `『`, `』`, `—`, `中`, "\xe2", "\xe3", "\x80",
	}
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 2000; i++ {
		n := rng.Intn(40)
		var b strings.Builder
		for j := 0; j < n; j++ {
			b.WriteString(tokens[rng.Intn(len(tokens))])
		}
		s := b.String()
		got := quotedTexts(s)
		want := refQuoted(s)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fuzz %d mismatch for %q:\ngot  = %#v\nwant = %#v", i, s, got, want)
		}
	}
}

func hasAnyNonASCIIByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func TestOutlineMatchersDifferentialEquivalence(t *testing.T) {
	origRefRE := regexp.MustCompile(`(?i)\b(?:step|section|chapter|item|rule|clause|paragraph|point)\s+(?:no\.?\s*)?[0-9]+|第\s*[0-9一二三四五六七八九十百零〇]+\s*(?:步|章|节|条|项|段|句|部分)|(?:步骤|章节|条款)\s*[0-9一二三四五六七八九十百零〇]+|(?:参见|详见|见)\s*[(（]?[0-9一二三四五六七八九十百零〇]+[.、)）]|\b(?:see|refer\s+to)\s+[(#]?[0-9]+(?:[.)]|$)`)
	origPreserveRE := regexp.MustCompile(`(?i)(?:原样保留|保留原|保持原|维持原|沿用原|必须保留|须保留|保留全部|保留所有).{0,12}(?:编号|序号|章节|提纲)|(?:不要|不得|禁止)(?:修改|改变|更改|删除|重排).{0,12}(?:编号|序号|章节)|(?:输出|回答|返回)(?:的)?(?:格式|模板|结构)\s*[:：]|(?:按|按照)(?:以下|下面|原有|指定).{0,12}(?:格式|模板).{0,8}(?:输出|回答|返回)|\b(?:preserve|retain|keep)\s+(?:the\s+)?(?:original\s+)?(?:numbering|numbers|section\s+numbers|outline)|\b(?:output|response|return)\s+(?:format|template|schema)\s*:`)

	cases := []string{
		"",
		"plain English text without digits or keywords",
		"Follow step 1 carefully",
		"Check Step no 2 and SECTION NO. 3",
		"chapter no.4",
		"item no5",
		"rule\t6",
		"clause\n7",
		"paragraph  8",
		"point 99",
		"stepno 1",
		"xstep 1",
		"step . 1",
		"step no.. 1",
		"see 1.",
		"see (1)",
		"see #1",
		"see 1",
		"see 1\n",
		"see 1 ",
		"SEE (1.",
		"refer  to 2)",
		"refer\nto #3.",
		"refer to 4",
		"refer to 4\nnext",
		"oversee 1.",
		"prefer to 2)",
		"see ((1)",
		"第1步",
		"第 一 章",
		"第十二节",
		"第100条",
		"第零项",
		"第〇段",
		"第3句",
		"第 2 部分",
		"第 2 部",
		"第第1步",
		"步骤1",
		"章节 二",
		"条款三",
		"步骤",
		"见1.",
		"见(2)",
		"见（三）",
		"参见 4、",
		"详见（五）",
		"见((1)",
		"见1",
		"preserve numbering",
		"Retain the original section numbers",
		"KEEP original numbers",
		"keep the outline",
		"keep\tthe\noriginal\fsection numbers",
		"preserve section numbering",
		"keep the the numbers",
		"xkeep numbers",
		"keep numbers_extra",
		"keep xthe numbers",
		"section numbers",
		"output format:",
		"Response template :",
		"RETURN\nSCHEMA:",
		"myoutput format:",
		"output formats:",
		"原样保留编号",
		"保留原序号",
		"保持原章节",
		"维持原提纲",
		"沿用原编号",
		"必须保留序号",
		"须保留章节",
		"保留全部提纲",
		"保留所有编号",
		"原样保留123456789012编号",
		"原样保留1234567890123编号",
		"原样保留一二三四五六七八九十百零编号",
		"原样保留一二三四五六七八九十百零〇编号",
		"原样保留\r编号",
		"原样保留\n编号",
		"不要修改编号",
		"不得改变序号",
		"禁止更改章节",
		"不得删除编号",
		"禁止重排章节",
		"不要修改提纲",
		"禁止修改123456789012章节",
		"禁止修改1234567890123章节",
		"输出格式:",
		"回答的模板：",
		"返回结构 \t:",
		"输出格式",
		"按以下格式输出",
		"按照指定模板回答",
		"按原有123456789012格式12345678返回",
		"按原有1234567890123格式12345678返回",
		"按原有123456789012格式123456789返回",
		"按以下\n格式输出",
		"按以下\r格式输出",
		"按以下格式\n输出",
		"按以下格式\r输出",
		"按以下结构输出",
	}

	for i, s := range cases {
		nonASCII := hasAnyNonASCIIByte(s)
		if got, want := matchesOutlineReference(s, nonASCII), origRefRE.MatchString(s); got != want {
			t.Fatalf("outlineReference case %d mismatch for %q: got=%v want=%v", i, s, got, want)
		}
		if got, want := matchesOutlinePreserve(s, nonASCII), origPreserveRE.MatchString(s); got != want {
			t.Fatalf("outlinePreserve case %d mismatch for %q: got=%v want=%v", i, s, got, want)
		}
	}

	// Deterministic differential fuzz over 2,000 mixed English/CJK strings.
	refTokens := []string{
		"step", "SECTION", "chapter", "item", "rule", "clause", "paragraph", "point",
		"no", "NO.", ".", "(", ")", "#", "see", "refer", "to", "x", " ", "\t", "\n", "\r",
		"1", "23", "第", "一", "十", "〇", "步", "章", "部分", "部", "步骤", "章节", "条款",
		"参见", "详见", "见", "（", "）", "、",
	}
	presTokens := []string{
		"preserve", "RETAIN", "keep", "the", "original", "section", "numbering", "numbers",
		"outline", "output", "response", "return", "format", "template", "schema", ":", "：",
		" ", "\t", "\n", "\r", "x", "12345", "原样保留", "保留原", "须保留", "必须保留",
		"不要", "不得", "禁止", "修改", "删除", "编号", "序号", "章节", "提纲",
		"输出", "回答", "返回", "的", "格式", "模板", "结构", "按", "按照", "以下", "指定",
	}
	rng := rand.New(rand.NewSource(99))
	for i := 0; i < 2000; i++ {
		var rb, pb strings.Builder
		rn := rng.Intn(10)
		for j := 0; j < rn; j++ {
			rb.WriteString(refTokens[rng.Intn(len(refTokens))])
		}
		rs := rb.String()
		if got, want := matchesOutlineReference(rs, hasAnyNonASCIIByte(rs)), origRefRE.MatchString(rs); got != want {
			t.Fatalf("outlineReference fuzz %d mismatch for %q: got=%v want=%v", i, rs, got, want)
		}
		pn := rng.Intn(10)
		for j := 0; j < pn; j++ {
			pb.WriteString(presTokens[rng.Intn(len(presTokens))])
		}
		ps := pb.String()
		if got, want := matchesOutlinePreserve(ps, hasAnyNonASCIIByte(ps)), origPreserveRE.MatchString(ps); got != want {
			t.Fatalf("outlinePreserve fuzz %d mismatch for %q: got=%v want=%v", i, ps, got, want)
		}
	}
}

func TestIsEnglishOnlySourceDifferentialEquivalence(t *testing.T) {
	ref := func(text string) bool {
		hasASCIIAlpha := false
		for _, r := range text {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				hasASCIIAlpha = true
			}
			if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
				return false
			}
		}
		return hasASCIIAlpha
	}
	samples := []string{
		"", "12345!@#$%", "Hello world", "café naïve résumé", "Ελληνικά + English",
		"Hello 中文", "Hello ひらがな", "Hello カタカナ", "Hello 한글", "中文", "🚀 launch",
		"A\x80\xffB",
	}
	for _, s := range samples {
		if got, want := isEnglishOnlySource(s), ref(s); got != want {
			t.Fatalf("isEnglishOnlySource(%q) = %v, want %v", s, got, want)
		}
	}
}

func BenchmarkOutlineLiteralMaskPathological120KB(b *testing.B) {
	tilde120KB := "~~~\n" + strings.Repeat("~~~x ", 24000)
	bt120KB := "```\n" + strings.Repeat("```x ", 24000)
	manyTildeLines := strings.Repeat("~~~x\n", 24000)
	manyBTQuad := strings.Repeat("````x\n```\n", 12000)

	b.Run("tilde_120kb_singleline", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, _ = outlineLiteralMaskWithCode(tilde120KB, true)
		}
	})
	b.Run("backtick_120kb_singleline", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, _ = outlineLiteralMaskWithCode(bt120KB, true)
		}
	})
	b.Run("tilde_120kb_multiline", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, _ = outlineLiteralMaskWithCode(manyTildeLines, true)
		}
	})
	b.Run("backtick_120kb_quad_unmatched", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_, _ = outlineLiteralMaskWithCode(manyBTQuad, true)
		}
	})
}

func TestS8OutlineLiteralMaskLinearTimeAndIndentedTildeFence(t *testing.T) {
	// 1. Linear-time guarantee on pathological 120KB fence inputs (previously ~763ms-1.87s O(n^2)).
	pathological := []struct {
		name string
		text string
	}{
		{"tilde_120kb_singleline", "~~~\n" + strings.Repeat("~~~x ", 24000)},
		{"backtick_120kb_singleline", "```\n" + strings.Repeat("```x ", 24000)},
		{"tilde_120kb_multiline", strings.Repeat("~~~x\n", 24000)},
		{"backtick_120kb_quad_unmatched", strings.Repeat("````x\n```\n", 12000)},
	}
	for _, tc := range pathological {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Now()
			mask, codeMask := outlineLiteralMaskWithCode(tc.text, true)
			elapsed := time.Since(t0)
			if len(mask) != len(tc.text) || len(codeMask) != len(tc.text) {
				t.Fatalf("mask len mismatch: got (%d,%d) want %d", len(mask), len(codeMask), len(tc.text))
			}
			// Under -race, O(N) completes in a few milliseconds; O(n^2) would take seconds.
			if elapsed > 200*time.Millisecond {
				t.Fatalf("%s took %v (expected linear time <200ms)", tc.name, elapsed)
			}
			// Unmatched opener on line 0 must still mask the full tail.
			if !mask[0] || !mask[len(tc.text)-1] {
				t.Fatalf("%s expected full unclosed fence mask, got mask[0]=%v mask[last]=%v", tc.name, mask[0], mask[len(tc.text)-1])
			}
		})
	}

	// 2. 4-space-indented ~~~ fence inside a list item is masked & extracted consistently.
	indentedTilde := "- Step 1:\n    ~~~go\n    1. inside list fence\n    ~~~\n2. outside line\n"
	mask, codeMask := outlineLiteralMaskWithCode(indentedTilde, true)
	insideIdx := strings.Index(indentedTilde, "1. inside")
	outsideIdx := strings.Index(indentedTilde, "2. outside")
	if !mask[insideIdx] || !codeMask[insideIdx] {
		t.Fatalf("expected 4-space-indented ~~~ fence body to be masked (mask=%v codeMask=%v)", mask[insideIdx], codeMask[insideIdx])
	}
	if mask[outsideIdx] || codeMask[outsideIdx] {
		t.Fatalf("expected line after 4-space-indented ~~~ fence to remain unmasked")
	}
	codes := codeLiterals(indentedTilde)
	if len(codes) != 1 || codes[0].body != "    1. inside list fence" {
		t.Fatalf("unexpected codeLiterals for indented ~~~ fence: %+v", codes)
	}

	// 3. Top-level 0-space ~~~ fence must NOT be closed prematurely by an inner 4-space ~~~ line.
	nested := "~~~md\n    ~~~\nstill inside\n~~~\nafter"
	nMask, _ := outlineLiteralMaskWithCode(nested, true)
	stillIdx := strings.Index(nested, "still inside")
	afterIdx := strings.Index(nested, "after")
	if !nMask[stillIdx] {
		t.Fatalf("top-level ~~~ fence was prematurely closed by inner 4-space ~~~")
	}
	if nMask[afterIdx] {
		t.Fatalf("text after top-level ~~~ fence was unexpectedly masked")
	}
}

func TestS8StrictTechnicalLiteralSelfIdentity(t *testing.T) {
	selfCases := []string{
		"-0X0-",
		"--0x10",
		"-v1.2.3-rc.1",
		"--v1.2.3-alpha.1",
		"-0xdeadbeef-0x10",
		"range -0x10-0x20 and -1.0.0-beta.1",
	}
	for _, s := range selfCases {
		if issues := CheckLiteralInvariants(s, s); len(issues) != 0 {
			t.Fatalf("CheckLiteralInvariants(%q, %q) false positive: %v", s, s, issues)
		}
		if issues := CheckDeterministicInvariants(s, s, nil); len(issues) != 0 {
			t.Fatalf("CheckDeterministicInvariants(%q, %q) false positive: %v", s, s, issues)
		}
	}
	// Dropping legitimate negative hex or semver prerelease must still be caught.
	if issues := CheckLiteralInvariants("offset -0x10 and tag v1.2.3-rc.1", "offset 0x10 and tag v1.2.3-rc.1"); len(issues) == 0 {
		t.Fatal("expected dropped minus on -0x10 to be caught")
	}
	if issues := CheckLiteralInvariants("tag v1.2.3-rc.1", "tag v1.2.3"); len(issues) == 0 {
		t.Fatal("expected dropped prerelease tag on v1.2.3-rc.1 to be caught")
	}
}

func TestS9OutlineCompactDelimSizeAndWideParity(t *testing.T) {
	if sz := unsafe.Sizeof(outlineCodeDelimCompact{}); sz > 16 {
		t.Fatalf("outlineCodeDelimCompact size = %d bytes, want <= 16", sz)
	}

	cases := []string{
		"",
		"plain text without delimiters",
		"`a` and ``b ` c`` and \\`escaped\\`",
		"```go\n1. inside\n```\n2. outside",
		"   ~~~\ninside\n   ~~~\noutside",
		"- item\n    ~~~py\n    x = 1\n    ~~~\n2. outside",
		"```go\nunclosed fence\n1. keep",
		"```foo`bar```\nnext line",
		strings.Repeat("`a` ", 100),                     // > 64 stack buf, poolable
		strings.Repeat("````x\n```\n", 2500),           // > 4096 pool cap
		"~~~\n" + strings.Repeat("~~~x ", 5000) + "\n", // > 4096 pool cap, tilde
	}

	for idx, text := range cases {
		var stackBuf [64]outlineCodeDelimCompact
		compact, heapBuf, pooled := scanOutlineCodeDelimsCompact(text, stackBuf[:0])
		wide := scanOutlineCodeDelimsWide(text)
		if len(compact) != len(wide) {
			t.Fatalf("case %d: len(compact)=%d != len(wide)=%d", idx, len(compact), len(wide))
		}
		for i, c := range compact {
			w := wide[i]
			if int(c.start) != w.start || int(c.end) != w.end || int(c.start-c.col) != w.lineStart {
				t.Fatalf("case %d delim %d offset mismatch: compact=%+v wide=%+v", idx, i, c, w)
			}
			if (c.flags&delimFlagIndentSpaces != 0) != w.indentSpaces ||
				(c.flags&delimFlagRestEmpty != 0) != w.restEmpty ||
				(c.flags&delimFlagHasLaterBT != 0) != w.hasLaterBTOnLine ||
				(c.flags&delimFlagEscaped != 0) != w.escaped ||
				(c.flags&delimFlagHasNextLine != 0) != (w.lineEnd < len(text)) {
				t.Fatalf("case %d delim %d flags mismatch: compact=%+v wide=%+v", idx, i, c, w)
			}
		}

		type pair struct {
			open, close int
			fence       bool
		}
		var gotPairs, wantPairs []pair
		matchOutlineCodeDelimsCompact(compact, func(o, c int, isFence bool) {
			gotPairs = append(gotPairs, pair{o, c, isFence})
		})
		matchOutlineCodeDelimsWide(text, wide, func(o, c int, isFence bool) {
			wantPairs = append(wantPairs, pair{o, c, isFence})
		})
		releaseCompactOutlineDelims(heapBuf, pooled)
		if !reflect.DeepEqual(gotPairs, wantPairs) {
			t.Fatalf("case %d match parity mismatch:\ngot  = %v\nwant = %v", idx, gotPairs, wantPairs)
		}
	}
}

func TestS9OutlineLabelAndDateOrUnitZeroRegexParity(t *testing.T) {
	labelCases := []string{
		"",
		" ",
		"1.",
		"1. ",
		"1.   ",
		"1. \t ",
		"1. foo",
		"   1. foo",
		"    1. foo",
		"123. foo",
		"1234. foo",
		"0. zero",
		"001) paren",
		"1\\. escaped dot",
		"1\\) escaped paren",
		"1\\、 escaped cjk comma",
		"1\\． escaped fullwidth dot",
		"1\\x bad escape",
		"# 1. heading",
		"   ######\t\t2) deep heading",
		"####### 1. seven hashes",
		"#1. no space after hash",
		"一、中文标题",
		"一百二十三．全角点",
		"〇. 零",
		"一2. mixed",
		"1. line1\nline2",
		"1. \n",
		"1.\t\xff\xfe",
		"1.foo",
		"1)foo",
		"1、foo",
		"1．foo",
		"1. 2026年",
		"1. January 2026",
		"1. 500ms",
	}
	for _, s := range labelCases {
		got, gotOK := parseOutlineLabel(s)
		wantLoc := s9FuzzOrigOutlineLabelRE.FindStringSubmatchIndex(s)
		wantOK := wantLoc != nil
		if gotOK != wantOK {
			t.Fatalf("parseOutlineLabel(%q) ok=%v, want %v (wantLoc=%v)", s, gotOK, wantOK, wantLoc)
		}
		if gotOK {
			gotLoc := []int{0, len(s), 0, got.indentEnd, got.labelStart, got.labelEnd, got.punctStart, got.punctEnd, got.spaceStart, got.spaceEnd, got.bodyStart, len(s)}
			if !reflect.DeepEqual(gotLoc, wantLoc) {
				t.Fatalf("parseOutlineLabel(%q) loc=%v, want %v", s, gotLoc, wantLoc)
			}
		}
	}

	dateUnitCases := []string{
		"",
		"january", "January.", "JANUARY 1", "january1", "jan", "jan.", "jan ", "jan_", "jan中",
		"february", "feb.", "march", "mar.", "april", "apr.", "may", "may.", "may1",
		"june", "jun.", "july", "jul.", "august", "aug.", "augu\u017ft.", "september", "sep.", "\u017fep.",
		"october", "oct.", "november", "nov.", "december", "dec.",
		"元", "元 ", "元\t", "元\v", "元a", "万元", "万元 ", "万", "秒", "分钟", "分", "小时", "小",
		"天", "月", "年", "次", "件", "笔", "位", "毫秒", "毫",
		"kg", "KG ", "\u212ag", "\u212aG\n", "kga", "g", "g ", "gb", "gb\r", "gba",
		"ms", "MS\f", "ms1", "second", "seconds", "SECOND ", "\u017fecond\u017f ", "secondss",
		"minute", "minutes ", "minute\v", "hour", "hours\t", "day", "days", "day\u017f ",
		"mb", "MB ", "tb", "usd", "USD\n", "cny", "CNY ", "cny.",
		"check", "return", "中文正文", "\xff\xfe",
	}
	for _, s := range dateUnitCases {
		got := matchesOutlineDateOrUnit(s)
		want := s9FuzzOrigOutlineDateOrUnitRE.MatchString(s)
		if got != want {
			t.Fatalf("matchesOutlineDateOrUnit(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestCheckBlindReadingGroundingConditionalModalityConflict(t *testing.T) {
	candidate := "Callers must not delete audit logs."
	for _, tc := range []struct {
		name       string
		candidate  string
		modality   string
		negated    bool
		conditions []string
		scope      string
		wantIssue  bool
	}{
		{
			name:       "conditional prohibition misread as permission",
			candidate:  candidate,
			modality:   "permission",
			conditions: []string{"env is prod"},
			wantIssue:  true,
		},
		{
			name:       "conditional prohibition misread as obligation",
			candidate:  candidate,
			modality:   "obligation",
			conditions: []string{"env is prod"},
			wantIssue:  true,
		},
		{
			name:       "scoped conditional prohibition misread as permission",
			candidate:  candidate,
			modality:   "permission",
			conditions: []string{"env is prod"},
			scope:      "prod",
			wantIssue:  true,
		},
		{
			name:       "subjectless conditional prohibition misread as permission",
			candidate:  "Must not delete audit logs if env is prod.",
			modality:   "permission",
			conditions: []string{"env is prod"},
			wantIssue:  true,
		},
		{
			name:       "conditional prohibition matched correctly",
			candidate:  candidate,
			modality:   "prohibition",
			negated:    true,
			conditions: []string{"env is prod"},
			wantIssue:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading := BlindReading{
				Entities: []string{"callers", "audit logs"},
				Relations: []BlindRelation{
					{
						Subject:    "callers",
						Relation:   "delete",
						Object:     "audit logs",
						Conditions: tc.conditions,
						Scope:      tc.scope,
						Modality:   tc.modality,
						Negated:    tc.negated,
						Evidence:   tc.candidate,
					},
				},
			}
			issues := CheckBlindReadingGrounding(reading, tc.candidate)
			if tc.wantIssue && len(issues) == 0 {
				t.Fatalf("expected modality conflict issue, got none")
			}
			if !tc.wantIssue && len(issues) > 0 {
				t.Fatalf("unexpected grounding issues: %v", issues)
			}
		})
	}
}

func TestW58CheckBlindReadingGroundingConditionalPermissionExceptions(t *testing.T) {
	hasModalityConflict := func(issues []string) bool {
		for _, iss := range issues {
			if strings.Contains(iss, "模态/否定与同一动作的引文冲突") {
				return true
			}
		}
		return false
	}

	validCases := []struct {
		name      string
		candidate string
		entities  []string
		rel       BlindRelation
	}{
		{
			name:      "english_may_conditional_exception",
			candidate: "Users must not delete records; if role==admin, users may delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; if role==admin, users may delete records.",
			},
		},
		{
			name:      "english_can_conditional_exception",
			candidate: "Users must not delete records; if role==admin, users can delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; if role==admin, users can delete records.",
			},
		},
		{
			name:      "english_allowed_conditional_exception",
			candidate: "Users must not delete records; if role==admin, users are allowed to delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; if role==admin, users are allowed to delete records.",
			},
		},
		{
			name:      "english_permitted_conditional_exception",
			candidate: "Users must not delete records; if role==admin, users are permitted to delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; if role==admin, users are permitted to delete records.",
			},
		},
		{
			name:      "english_trailing_if_conditional_exception",
			candidate: "Users must not delete records; users may delete records if role==admin.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; users may delete records if role==admin.",
			},
		},
		{
			name:      "english_post_comma_if_conditional_exception_with_condition",
			candidate: "Users must not delete records; users may delete records, if role==admin.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; users may delete records, if role==admin.",
			},
		},
		{
			name:      "chinese_post_comma_conditional_exception_with_condition",
			candidate: "禁止导出；可导出，仅限审批后。",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"仅限审批后"},
				Modality:   "permission",
				Evidence:   "禁止导出；可导出，仅限审批后。",
			},
		},
		{
			name:      "english_subjectless_prohibition_scoped_admins_allowed",
			candidate: "Must not delete records; admins are allowed to delete records.",
			entities:  []string{"admins", "records"},
			rel: BlindRelation{
				Subject:  "admins",
				Relation: "delete",
				Object:   "records",
				Modality: "permission",
				Evidence: "Must not delete records; admins are allowed to delete records.",
			},
		},
		{
			name:      "chinese_ke_conditional_exception_default_subject",
			candidate: "默认禁止导出；授权后可导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "默认",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"授权后"},
				Modality:   "permission",
				Evidence:   "默认禁止导出；授权后可导出",
			},
		},
		{
			name:      "chinese_ke_conditional_exception_subjectless",
			candidate: "禁止导出；授权后可导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"授权后"},
				Modality:   "permission",
				Evidence:   "禁止导出；授权后可导出",
			},
		},
		{
			name:      "chinese_keyi_conditional_exception",
			candidate: "禁止导出；授权后可以导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"授权后"},
				Modality:   "permission",
				Evidence:   "禁止导出；授权后可以导出",
			},
		},
		{
			name:      "chinese_yunxu_conditional_exception",
			candidate: "禁止导出；授权后允许导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"授权后"},
				Modality:   "permission",
				Evidence:   "禁止导出；授权后允许导出",
			},
		},
		{
			name:      "epistemic_may_uncertain_not_falsely_flagged",
			candidate: "The worker may fail under heavy load.",
			entities:  []string{"worker"},
			rel: BlindRelation{
				Subject:  "worker",
				Relation: "fail",
				Object:   "under heavy load",
				Modality: "uncertain",
				Evidence: "The worker may fail under heavy load.",
			},
		},
	}

	for _, tc := range validCases {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			issues := CheckBlindReadingGrounding(BlindReading{
				Entities:  tc.entities,
				Relations: []BlindRelation{tc.rel},
			}, tc.candidate)
			if len(issues) > 0 {
				t.Fatalf("expected valid conditional permission grounding to pass, got issues: %v", issues)
			}
		})
	}

	rejectCases := []struct {
		name      string
		candidate string
		entities  []string
		rel       BlindRelation
	}{
		{
			name:      "must_not_flipped_to_obligation",
			candidate: "Users must not delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:  "users",
				Relation: "delete",
				Object:   "records",
				Modality: "obligation",
				Evidence: "Users must not delete records.",
			},
		},
		{
			name:      "must_not_flipped_to_permission_without_exception",
			candidate: "Users must not delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:  "users",
				Relation: "delete",
				Object:   "records",
				Modality: "permission",
				Evidence: "Users must not delete records.",
			},
		},
		{
			name:      "must_not_flipped_to_conditional_permission_hallucinated_condition",
			candidate: "Users must not delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "permission",
				Evidence:   "Users must not delete records.",
			},
		},
		{
			name:      "conditional_exception_flipped_to_obligation",
			candidate: "Users must not delete records; if role==admin, users may delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"role==admin"},
				Modality:   "obligation",
				Evidence:   "Users must not delete records; if role==admin, users may delete records.",
			},
		},
		{
			name:      "conditional_exception_dropped_condition_unconditional_permission",
			candidate: "Users must not delete records; if role==admin, users may delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:  "users",
				Relation: "delete",
				Object:   "records",
				Modality: "permission",
				Evidence: "Users must not delete records; if role==admin, users may delete records.",
			},
		},
		{
			name:      "english_post_comma_if_dropped_condition_rejected",
			candidate: "Users must not delete records; users may delete records, if role==admin.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:  "users",
				Relation: "delete",
				Object:   "records",
				Modality: "permission",
				Evidence: "Users must not delete records; users may delete records, if role==admin.",
			},
		},
		{
			name:      "english_post_comma_only_if_dropped_condition_rejected",
			candidate: "Users must not delete records; users may delete records, only if role==admin.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:  "users",
				Relation: "delete",
				Object:   "records",
				Modality: "permission",
				Evidence: "Users must not delete records; users may delete records, only if role==admin.",
			},
		},
		{
			name:      "chinese_post_comma_jinxian_dropped_condition_rejected",
			candidate: "禁止导出；可导出，仅限审批后。",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:  "",
				Relation: "导出",
				Object:   "",
				Modality: "permission",
				Evidence: "禁止导出；可导出，仅限审批后。",
			},
		},
		{
			name:      "chinese_post_comma_danxu_dropped_condition_rejected",
			candidate: "禁止导出；可导出，但须经审批。",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:  "",
				Relation: "导出",
				Object:   "",
				Modality: "permission",
				Evidence: "禁止导出；可导出，但须经审批。",
			},
		},
		{
			name:      "chinese_post_comma_qianti_dropped_condition_rejected",
			candidate: "禁止导出；可导出，前提是经过审批。",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:  "",
				Relation: "导出",
				Object:   "",
				Modality: "permission",
				Evidence: "禁止导出；可导出，前提是经过审批。",
			},
		},
		{
			name:      "may_not_is_not_permission",
			candidate: "Users must not delete records; guests may not delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"guests"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; guests may not delete records.",
			},
		},
		{
			name:      "cannot_and_cant_not_permission",
			candidate: "Users must not delete records; guests can't delete records and cannot delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"guests"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; guests can't delete records and cannot delete records.",
			},
		},
		{
			name:      "not_allowed_is_not_permission",
			candidate: "Users must not delete records; guests are not allowed to delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"guests"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; guests are not allowed to delete records.",
			},
		},
		{
			name:      "not_permitted_is_not_permission",
			candidate: "Users must not delete records; guests are not permitted to delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"guests"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; guests are not permitted to delete records.",
			},
		},
		{
			name:      "no_guest_may_is_not_permission",
			candidate: "Users must not delete records; no guest may delete records.",
			entities:  []string{"users", "records"},
			rel: BlindRelation{
				Subject:    "users",
				Relation:   "delete",
				Object:     "records",
				Conditions: []string{"guests"},
				Modality:   "permission",
				Evidence:   "Users must not delete records; no guest may delete records.",
			},
		},
		{
			name:      "chinese_buke_is_not_permission",
			candidate: "禁止导出；未授权不可导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"未授权"},
				Modality:   "permission",
				Evidence:   "禁止导出；未授权不可导出",
			},
		},
		{
			name:      "chinese_bukeyi_and_buyunxu_not_permission",
			candidate: "禁止导出；未授权不可以导出，也不允许导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"未授权"},
				Modality:   "permission",
				Evidence:   "禁止导出；未授权不可以导出，也不允许导出",
			},
		},
		{
			name:      "chinese_keneng_is_not_permission",
			candidate: "禁止导出；可能导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"可能"},
				Modality:   "permission",
				Evidence:   "禁止导出；可能导出",
			},
		},
		{
			name:      "negated_permission_not_rescued",
			candidate: "禁止导出；授权后可导出",
			entities:  []string{"导出"},
			rel: BlindRelation{
				Subject:    "",
				Relation:   "导出",
				Object:     "",
				Conditions: []string{"授权后"},
				Modality:   "permission",
				Negated:    true,
				Evidence:   "禁止导出；授权后可导出",
			},
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			issues := CheckBlindReadingGrounding(BlindReading{
				Entities:  tc.entities,
				Relations: []BlindRelation{tc.rel},
			}, tc.candidate)
			if !hasModalityConflict(issues) {
				t.Fatalf("expected modality conflict issue, got: %v", issues)
			}
		})
	}
}
