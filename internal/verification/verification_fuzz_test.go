package verification

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	s8FuzzOrigQuotedRE            = regexp.MustCompile(`"(?:\\[^\r\n]|[^"\\\r\n])*"|'(?:\\[^\r\n]|[^'\\\r\n])*'|“[^”\r\n]*”|‘[^’\r\n]*’|「[^」\r\n]*」|『[^』\r\n]*』`)
	s8FuzzOrigRefRE               = regexp.MustCompile(`(?i)\b(?:step|section|chapter|item|rule|clause|paragraph|point)\s+(?:no\.?\s*)?[0-9]+|第\s*[0-9一二三四五六七八九十百零〇]+\s*(?:步|章|节|条|项|段|句|部分)|(?:步骤|章节|条款)\s*[0-9一二三四五六七八九十百零〇]+|(?:参见|详见|见)\s*[(（]?[0-9一二三四五六七八九十百零〇]+[.、)）]|\b(?:see|refer\s+to)\s+[(#]?[0-9]+(?:[.)]|$)`)
	s8FuzzOrigPresRE              = regexp.MustCompile(`(?i)(?:原样保留|保留原|保持原|维持原|沿用原|必须保留|须保留|保留全部|保留所有).{0,12}(?:编号|序号|章节|提纲)|(?:不要|不得|禁止)(?:修改|改变|更改|删除|重排).{0,12}(?:编号|序号|章节)|(?:输出|回答|返回)(?:的)?(?:格式|模板|结构)\s*[:：]|(?:按|按照)(?:以下|下面|原有|指定).{0,12}(?:格式|模板).{0,8}(?:输出|回答|返回)|\b(?:preserve|retain|keep)\s+(?:the\s+)?(?:original\s+)?(?:numbering|numbers|section\s+numbers|outline)|\b(?:output|response|return)\s+(?:format|template|schema)\s*:`)
	s9FuzzOrigOutlineLabelRE      = regexp.MustCompile(`^([ ]{0,3})(?:#{1,6}[ \t]+)?([0-9]{1,3}|[一二三四五六七八九十百零〇]+)(\\?[.)、．])([ \t]*)(.+)$`)
	s9FuzzOrigOutlineDateOrUnitRE = regexp.MustCompile(`(?i)^(?:january|february|march|april|may|june|july|august|september|october|november|december|jan|feb|mar|apr|jun|jul|aug|sep|oct|nov|dec)(?:\b|\.)|^(?:元|万元|秒|分钟|小时|天|月|年|次|件|笔|位|毫秒|kg|g|ms|seconds?|minutes?|hours?|days?|mb|gb|tb|usd|cny)(?:$|\s)`)
)

func s9RefNumberedOutlineLinesWithMask(text string, protected []bool) []numberedOutlineLine {
	var result []numberedOutlineLine
	for offset := 0; offset < len(text); {
		end := strings.IndexByte(text[offset:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += offset
		}
		line := strings.TrimSuffix(text[offset:end], "\r")
		if loc := s9FuzzOrigOutlineLabelRE.FindStringSubmatchIndex(line); loc != nil {
			label := line[loc[4]:loc[5]]
			punctuation := strings.TrimPrefix(line[loc[6]:loc[7]], "\\")
			space := line[loc[8]:loc[9]]
			body := strings.TrimSpace(line[loc[10]:loc[11]])
			number, _ := strconv.Atoi(label)
			arabicLabel := label[0] >= '0' && label[0] <= '9'
			first, _ := utf8.DecodeRuneInString(body)
			digitBody := unicode.IsDigit(first)
			start, stop := offset+loc[4], offset+loc[5]
			if body != "" && (!digitBody || space != "") && !s9FuzzOrigOutlineDateOrUnitRE.MatchString(body) &&
				!(arabicLabel && (punctuation == "." || punctuation == "．") && space == "") &&
				!outlineSpanProtected(protected, start, stop) {
				result = append(result, numberedOutlineLine{start, stop, body, line[loc[2]:loc[3]] + punctuation, number, digitBody})
			}
		}
		offset = end + 1
	}
	return result
}

func s8RefQuotedTexts(s string) []quotedText {
	if !strings.ContainsAny(s, "\"'“‘「『") {
		return nil
	}
	var result []quotedText
	for offset := 0; offset < len(s); {
		loc := s8FuzzOrigQuotedRE.FindStringIndex(s[offset:])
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

func s8RefIsEnglishOnlySource(text string) bool {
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

func s8HasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

// FuzzQuotedAndOutlineDifferential fuzzes the Sprint 5 linear quote and outline scanners
// against their reference regex/rune implementations, checking exact parity, slice bounds,
// invalid UTF-8 resilience, and bounded non-quadratic execution.
func FuzzQuotedAndOutlineDifferential(f *testing.F) {
	seeds := []string{
		"",
		`"`,
		`'`,
		`""`,
		`''`,
		`“”`,
		`‘’`,
		`「」`,
		`『』`,
		`don't translate "exact value" or 'literal'`,
		`it's a 'test's and users' 'ok' and don''t break`,
		`"a\"b" "a\\\"b" "a\\\\" 'a\'b' 'a\\'`,
		"\"a\\\"b\\\n\"ok\"",
		"\"a\\中b\" 'x\\日本語' \"\xe4\" \"\xff\" \"\\\xe4\"",
		"\xe2\x80\x9c未闭合\xe2\x80\"ok\" \xe3\x80\x8c未闭合\xe3\x80'ok'",
		"Follow step no. 1, SECTION NO.2, item no3, see (4), refer to #5.",
		"第十二部分 步骤三 章节二 条款1 参见（五） 详见1、 见2.",
		"preserve the original section numbers; keep outline; output format:",
		"原样保留全部原始编号，不要修改章节，按照指定格式输出，回答的模板：",
		"1. 概述\n正文内容\n2. 细节\n更多正文",
		"```go\n1. step 1\n2. keep numbering\n```\n普通正文",
		"~~~\n1. inside tilde fence\n~~~",
		"- list item\n    ~~~go\n    1. inside indented tilde fence\n    ~~~\n2. outside",
		"Hello English café naïve 🚀 \x80\xfe\xff",
		"Hello 中文 ひらがな カタカナ 한글",
		// Adversarial non-quadratic seeds (compact so fuzzer minimization stays instant):
		strings.Repeat(`\"`, 200) + ` 'real'`,
		strings.Repeat(`\'`, 200) + ` "real"`,
		strings.Repeat(`“`, 120) + `「real」`,
		strings.Repeat("a'", 200),
		strings.Repeat("`", 120) + "\n" + strings.Repeat("~~~ ", 120),
		"~~~\n" + strings.Repeat("~~~x ", 200),
		strings.Repeat("第", 120) + " " + strings.Repeat("1", 120),
		strings.Repeat("原样保留abcdefghijkl", 40) + "编号",
		strings.Repeat("output ", 120) + "format:",
		strings.Repeat("{", 256) + `"k":"v"`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8*1024 {
			s = s[:8*1024]
		}
		checkSlow := func(name string, d time.Duration) {
			if d > 500*time.Millisecond {
				t.Fatalf("O(n^2)/stall in %s: took %v on len=%d input=%q", name, d, len(s), s)
			}
		}

		// 1. quotedTexts differential equivalence + structural invariants.
		t0 := time.Now()
		gotQ := quotedTexts(s)
		checkSlow("quotedTexts", time.Since(t0))

		wantQ := s8RefQuotedTexts(s)
		if !reflect.DeepEqual(gotQ, wantQ) {
			t.Fatalf("quotedTexts mismatch on %q:\ngot  = %#v\nwant = %#v", s, gotQ, wantQ)
		}
		prevEnd := 0
		for idx, q := range gotQ {
			if q.start < prevEnd || q.start >= q.end || q.end > len(s) {
				t.Fatalf("quotedTexts[%d] invalid bounds [%d,%d] (prevEnd=%d, len=%d) on %q", idx, q.start, q.end, prevEnd, len(s), s)
			}
			if q.raw != s[q.start:q.end] {
				t.Fatalf("quotedTexts[%d] raw mismatch: %q != %q", idx, q.raw, s[q.start:q.end])
			}
			prevEnd = q.end
		}

		// 2. matchesOutlineReference & matchesOutlinePreserve differential equivalence.
		nonASCII := s8HasNonASCII(s)
		t0 = time.Now()
		gotRef := matchesOutlineReference(s, nonASCII)
		checkSlow("matchesOutlineReference", time.Since(t0))
		if want := s8FuzzOrigRefRE.MatchString(s); gotRef != want {
			t.Fatalf("matchesOutlineReference(%q, %v) = %v, want %v", s, nonASCII, gotRef, want)
		}
		t0 = time.Now()
		gotPres := matchesOutlinePreserve(s, nonASCII)
		checkSlow("matchesOutlinePreserve", time.Since(t0))
		if want := s8FuzzOrigPresRE.MatchString(s); gotPres != want {
			t.Fatalf("matchesOutlinePreserve(%q, %v) = %v, want %v", s, nonASCII, gotPres, want)
		}

		// 3. isEnglishOnlySource differential equivalence.
		if got, want := isEnglishOnlySource(s), s8RefIsEnglishOnlySource(s); got != want {
			t.Fatalf("isEnglishOnlySource(%q) = %v, want %v", s, got, want)
		}

		// 4. outlineLiteralMaskWithCode & outlineLabelsProtectedWithMask bounds & invariants.
		t0 = time.Now()
		mask, codeMask := outlineLiteralMaskWithCode(s, true)
		checkSlow("outlineLiteralMaskWithCode", time.Since(t0))
		if len(mask) != len(s) || len(codeMask) != len(s) {
			t.Fatalf("mask len mismatch: len(s)=%d len(mask)=%d len(codeMask)=%d", len(s), len(mask), len(codeMask))
		}
		for i := 0; i < len(s); i++ {
			if codeMask[i] && !mask[i] {
				t.Fatalf("codeMask[%d]=true but mask[%d]=false on %q", i, i, s)
			}
		}

		t0 = time.Now()
		protA := outlineLabelsProtectedWithMask(s, mask)
		checkSlow("outlineLabelsProtectedWithMask", time.Since(t0))
		protB := outlineLabelsProtected(s)
		if protA != protB {
			t.Fatalf("outlineLabelsProtectedWithMask != outlineLabelsProtected on %q: %v vs %v", s, protA, protB)
		}
		// Adversarial mismatched mask lengths must never panic.
		_ = outlineLabelsProtectedWithMask(s, nil)
		if len(mask) > 1 {
			_ = outlineLabelsProtectedWithMask(s, mask[:len(mask)/2])
		}
		_ = outlineLabelsProtectedWithMask(s, make([]bool, len(s)+8))

		// 5. Sprint 9 zero-regex parseOutlineLabel, matchesOutlineDateOrUnit,
		// numberedOutlineLinesWithMask, and compact-vs-wide delim parity.
		gotLbl, gotLblOK := parseOutlineLabel(s)
		wantLblLoc := s9FuzzOrigOutlineLabelRE.FindStringSubmatchIndex(s)
		if gotLblOK != (wantLblLoc != nil) {
			t.Fatalf("parseOutlineLabel(%q) ok=%v, want %v", s, gotLblOK, wantLblLoc != nil)
		}
		if gotLblOK {
			gotLoc := []int{0, len(s), 0, gotLbl.indentEnd, gotLbl.labelStart, gotLbl.labelEnd, gotLbl.punctStart, gotLbl.punctEnd, gotLbl.spaceStart, gotLbl.spaceEnd, gotLbl.bodyStart, len(s)}
			if !reflect.DeepEqual(gotLoc, wantLblLoc) {
				t.Fatalf("parseOutlineLabel(%q) loc=%v, want %v", s, gotLoc, wantLblLoc)
			}
		}
		if got, want := matchesOutlineDateOrUnit(s), s9FuzzOrigOutlineDateOrUnitRE.MatchString(s); got != want {
			t.Fatalf("matchesOutlineDateOrUnit(%q) = %v, want %v", s, got, want)
		}
		gotNumLines := numberedOutlineLinesWithMask(s, mask)
		wantNumLines := s9RefNumberedOutlineLinesWithMask(s, mask)
		if !reflect.DeepEqual(gotNumLines, wantNumLines) {
			t.Fatalf("numberedOutlineLinesWithMask mismatch on %q:\ngot  = %#v\nwant = %#v", s, gotNumLines, wantNumLines)
		}
		if wideDelims := scanOutlineCodeDelimsWide(s); len(wideDelims) > 0 {
			wideMask := make([]bool, len(s))
			matchOutlineCodeDelimsWide(s, wideDelims, func(openIdx, closeIdx int, _ bool) {
				for k := wideDelims[openIdx].start; k < wideDelims[closeIdx].end; k++ {
					wideMask[k] = true
				}
			})
			for _, d := range wideDelims {
				if d.end-d.start < 3 || wideMask[d.start] {
					continue
				}
				if d.indentSpaces && d.start-d.lineStart <= 3 {
					for k := d.lineStart; k < len(s); k++ {
						wideMask[k] = true
					}
					break
				}
			}
			if !reflect.DeepEqual(codeMask, wideMask) {
				t.Fatalf("compact vs wide codeMask mismatch on %q", s)
			}
		}

		// 6. Outline & JSON helpers bounds & panic safety.
		t0 = time.Now()
		spans := structuralNumberSpans(s)
		checkSlow("structuralNumberSpans", time.Since(t0))
		for i, sp := range spans {
			if sp[0] < 0 || sp[0] > sp[1] || sp[1] > len(s) {
				t.Fatalf("structuralNumberSpans[%d] out of range [%d,%d] for len=%d", i, sp[0], sp[1], len(s))
			}
			if i > 0 && spans[i-1][0] > sp[0] {
				t.Fatalf("structuralNumberSpans not sorted at %d: %v", i, spans)
			}
		}
		_ = outlineSourceTitles(s)
		_ = treeBranchCount(s)
		_ = bulletBranchCount(s)
		t0 = time.Now()
		_ = protectedQuotedLiterals(s)
		checkSlow("protectedQuotedLiterals", time.Since(t0))

		t0 = time.Now()
		jspans := jsonContainerSpans(s)
		checkSlow("jsonContainerSpans", time.Since(t0))
		for i, sp := range jspans {
			if sp[0] < 0 || sp[0] > sp[1] || sp[1] > len(s) {
				t.Fatalf("jsonContainerSpans[%d] out of range [%d,%d] for len=%d", i, sp[0], sp[1], len(s))
			}
		}
	})
}

// FuzzCheckLiteralAndNumericInvariants fuzzes literal, numeric, modal, and structure
// guards on adversarial (orig, cand) pairs including invalid UTF-8, huge numbers,
// hex literals, URLs, paths, CLI flags, and control characters.
func FuzzCheckLiteralAndNumericInvariants(f *testing.F) {
	type seed struct {
		orig string
		cand string
		kw   string
	}
	seeds := []seed{
		{"", "", ""},
		{"Run `babel doctor --json` with /api/config", "Run `babel doctor`", "json"},
		{"退款额<=500元；运费<=200元", "退款额<=200元；运费<=500元", ""},
		{"允许导出报表", "禁导出报表", ""},
		{"count 至少 5，超时 30 秒", "count >= 5；超时 30s", "count"},
		{"Mask 0x80ff, sentinel 0xdeadbeef, offset -0x10, upper 0XFF", "Mask 0x80ff, sentinel 0xdeadbeef, offset -0x10, upper 0XFF", ""},
		{"-0X0-", "-0X0-", ""},
		{"--0x10", "--0x10", ""},
		{"-v1.2.3-rc.1", "-v1.2.3-rc.1", ""},
		{"Resolve TS2345, E0308, SA1019 on v2.1.3-rc.1", "Fix TS2345, E0308, SA1019 on v2.1.3-rc.1", ""},
		{"Call https://api.example.com/v1/items?mode=read&limit=10 with --max-retries=3 and X-Babel-Status", "Call https://api.example.com/v1/items?mode=read&limit=10 --max-retries=3 X-Babel-Status", ""},
		{"1. 身份校验\n先校验签名与令牌。\n2. 限流策略\n每分钟最多 100 次请求。", "核心流程\n├ 校验签名令牌\n└ 限流<=100次/min", ""},
		{"Must not delete /var/log/app.log; may archive C:\\Logs\\app.log", "不得删除 /var/log/app.log；可归档 C:\\Logs\\app.log", ""},
		{"Value 99999999999999999999999999999999999999999999 and 1e309 and -0.00000000001%", "99999999999999999999999999999999999999999999 1e309 -0.00000000001%", ""},
		{"\x00\x01\x0b\x0c\x1b[31m\xff\xfe\xe4\xb8", "\x00\x01\x0b\x0c\x1b[31m\xff\xfe\xe4\xb8", "\xff"},
		{"返回固定字符串 \"OK\" 或 'ERR'；无需逐字保留 \"demo\"", "返回 \"OK\" 或 'ERR'", ""},
		{`{"key":"val","arr":[1,2,3]}`, `{"key":"val","arr":[1,2,3]}`, ""},
		{"图例:\nA=foo\n必须执行检查", "必须执行检查", ""},
		{"必须执行检查", "图例:\nA=foo\n必须执行检查", ""},
		{"must not allow x; shall keep y; cannot exceed 50ms", "must not allow x; shall keep y; <=50ms", ""},
		// Compact adversarial seed (kept small for fast fuzzer minimization):
		{strings.Repeat("1. item 500ms 0xff --flag /a/b/c ", 20), strings.Repeat("├ 500ms 0xff --flag /a/b/c\n", 20), ""},
	}
	for _, s := range seeds {
		f.Add(s.orig, s.cand, s.kw)
	}

	f.Fuzz(func(t *testing.T, orig, cand, kw string) {
		if len(orig) > 8*1024 {
			orig = orig[:8*1024]
		}
		if len(cand) > 8*1024 {
			cand = cand[:8*1024]
		}
		if len(kw) > 256 {
			kw = kw[:256]
		}
		var kws []string
		if kw != "" {
			kws = []string{kw}
		}

		// 1. Run all guards on adversarial (orig, cand) pair — zero panics, deterministic.
		lit1 := checkLiteralInvariants(orig, cand)
		lit2 := checkLiteralInvariants(orig, cand)
		if !reflect.DeepEqual(lit1, lit2) {
			t.Fatalf("checkLiteralInvariants non-deterministic on orig=%q cand=%q:\n1=%v\n2=%v", orig, cand, lit1, lit2)
		}

		det := checkDeterministicInvariants(orig, cand, kws)
		rep := RunLocalGuards(orig, cand, kws)
		if len(rep.AllIssues()) != len(det) {
			t.Fatalf("RunLocalGuards count %d != checkDeterministicInvariants count %d on orig=%q cand=%q", len(rep.AllIssues()), len(det), orig, cand)
		}

		_ = babelStructureIssues(orig, cand)
		_ = inheritedOutlineTitles(orig, cand)
		_ = numberOccurrences(orig)
		_ = extractStandaloneNumbers(orig)
		_ = constraintClauses(orig)
		_ = constraintClausesInvariant(orig)

		// 2. Self-identity invariant: identical text MUST NEVER fail literal or deterministic guards.
		if selfLit := checkLiteralInvariants(orig, orig); len(selfLit) > 0 {
			t.Fatalf("checkLiteralInvariants(orig, orig) false positive on %q: %v", orig, selfLit)
		}
		if selfDet := checkDeterministicInvariants(orig, orig, nil); len(selfDet) > 0 {
			t.Fatalf("checkDeterministicInvariants(orig, orig, nil) false positive on %q: %v", orig, selfDet)
		}
	})
}
