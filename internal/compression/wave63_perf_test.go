package compression

import (
	"encoding/json"
	"io"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func referenceCleanToolResultANSIAndCR(s string) string {
	cleaned := s
	if strings.IndexByte(cleaned, '\x1b') >= 0 {
		if strings.Contains(cleaned, "\x1b]") {
			cleaned = localANSIOSCRE.ReplaceAllString(cleaned, "")
		}
		if strings.Contains(cleaned, "\x1b[") {
			cleaned = localANSIEscapeRE.ReplaceAllString(cleaned, "")
		}
	}
	if strings.Contains(cleaned, "\r") {
		lines := strings.Split(cleaned, "\n")
		changed := false
		for i, line := range lines {
			trailingCR := ""
			body := line
			if i < len(lines)-1 && strings.HasSuffix(line, "\r") {
				trailingCR = "\r"
				body = strings.TrimSuffix(line, "\r")
			}
			if !strings.Contains(body, "\r") {
				continue
			}
			frames := strings.Split(body, "\r")
			kept := frames[len(frames)-1]
			for j := len(frames) - 1; j >= 0; j-- {
				if strings.TrimSpace(frames[j]) != "" {
					kept = frames[j]
					break
				}
			}
			if kept+trailingCR != line {
				lines[i] = kept + trailingCR
				changed = true
			}
		}
		if changed {
			cleaned = strings.Join(lines, "\n")
		}
	}
	return cleaned
}

func TestWave63CleanToolResultANSIAndCRParity(t *testing.T) {
	cases := []string{
		"",
		"plain clean output with no escape or carriage return\nsecond line\n",
		"windows crlf line 1\r\nwindows crlf line 2\r\n",
		"trailing cr at eof\r",
		"progress 10%\rprogress 50%\rprogress 100%\n",
		"progress 10%\rprogress 100%\r\n",
		"frame1\r   \r\nnext",
		"\r\r\r",
		"\x1b[31mred\x1b[0m",
		"\x1b[1;32;40mbold green\x1b[0m",
		"\x1b[?25hcursor\x1b[?25l",
		"\x1b[0 !p\x1b[@\x1b[~end",
		"\x1b[mempty params",
		"\x1b[",
		"\x1b[123",
		"\x1b[12;34\x1b[31mred\x1b[0m",
		"\x1b\x1b[31mred",
		"\x1b[31\nnext",
		"\x1b[123\x7fafter",
		"\x1b[123\x80after",
		"\x1b]0;window title\x07body",
		"\x1b]\x07empty bel",
		"\x1b]8;;https://example.com/a?x=1\x07click\x1b]8;;\x07",
		"\x1b]0;title st\x1b\\body",
		"\x1b]\x1b\\empty st",
		"\x1b]133;A\x1b\\prompt\x1b]133;B\x1b\\",
		"\x1b]broken\x1b]0;ok\x07tail",
		"\x1b]broken\x1b\x1b\\tail",
		"\x1b]unclosed osc sequence",
		"\x1b]trailing esc\x1b",
		"\x1b]\x1b]0;nested\x07\x07",
		"\x1b[\x1b]0;title\x0731mcross pass",
		"\x1b[3\x1b]0;x\x071mcross pass 2",
		"\x1b\x1b]0;x\x07[31mcross pass 3",
		"\x1b]0;中文标题\x07\x1b[32m测试成功 🚀\x1b[0m\r\n第二行\r完成\n",
		"\xff\xfe\x1b]0;\xff\x07\x1b[31m\x80\x1b[0m",
		strings.Repeat("\x1b[000000", 200),
		strings.Repeat("\x1b]abcdef", 200),
	}
	for i, tc := range cases {
		got := cleanToolResultANSIAndCR(tc)
		want := referenceCleanToolResultANSIAndCR(tc)
		if got != want {
			t.Fatalf("case %d mismatch:\ninput: %q\ngot:   %q\nwant:  %q", i, tc, got, want)
		}
	}

	// Deterministic pseudo-random fuzz parity across mixed CSI/OSC/CR/UTF-8 bytes.
	alphabet := []string{
		"\x1b", "[", "]", "\x07", "\\", "\r", "\n", "0", "3", "1", ";", "?", " ", "/", "@", "m", "~",
		"a", "Z", "\x7f", "\xff", "中", "🚀",
	}
	rng := rand.New(rand.NewSource(6301))
	for i := 0; i < 500; i++ {
		var sb strings.Builder
		parts := 1 + rng.Intn(40)
		for j := 0; j < parts; j++ {
			sb.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		in := sb.String()
		got := cleanToolResultANSIAndCR(in)
		want := referenceCleanToolResultANSIAndCR(in)
		if got != want {
			t.Fatalf("random case %d mismatch:\ninput: %q\ngot:   %q\nwant:  %q", i, in, got, want)
		}
	}

	// Fast zero-alloc paths when no ESC/CR, CRLF-only, or unmatched ESC exist.
	for _, zeroCase := range []string{
		"clean text with zero escapes or carriage returns\nline 2\n",
		"crlf line 1\r\ncrlf line 2\r\n",
		"unmatched \x1b[12345\n and \x1b]unclosed",
	} {
		if allocs := testing.AllocsPerRun(50, func() {
			_ = cleanToolResultANSIAndCR(zeroCase)
		}); allocs != 0 {
			t.Fatalf("expected 0 allocs for %q, got %.1f", zeroCase, allocs)
		}
	}
}

func referenceParseSingleJSONDocument(trimmed string) (any, bool) {
	if !((strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"))) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if dec.Decode(&parsed) != nil {
		return nil, false
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, false
	}
	return parsed, true
}

func TestWave63ParseSingleJSONDocumentParity(t *testing.T) {
	longEscaped := `{"stdout":"` + strings.Repeat(`line \"quoted\" \\path\t\n`, 30) + `"}`
	longShrunkEscaped := `{"u":"` + strings.Repeat(`\u0041`, 120) + `"}`
	longInvalidUTF8 := `{"bad":"` + strings.Repeat("abc\xff\xfe", 80) + `"}`

	cases := []string{
		"",
		"{}",
		"[]",
		`{"a":1,"b":true,"c":false,"d":null,"e":"","f":"ok"}`,
		`{"dup":1,"dup":"second","nested":{"arr":[0,-1,1,2,3,4,5,10,200,404,500,-0,3.14159,-0.001,1e10,1E+10,1e-10,-0.0e+0,123456789012345678901234567890]}}`,
		"{\n\t\"k\" : [\r\n  \"hello\\nworld\\r\\t\\b\\f\\/\\\\\\\"\" , \t \"\\u0000\\u001f\\u0041\\u4e2d\\uFFFF\" ]\r\n}",
		`{"surrogates":["\uD83D\uDE00","\uD83D","\uDC00","\uDC00\uD83D","\uD83D\u0041","\uD83D\uD83D\uDE00","\uD83D\n"]}`,
		`{"utf8":"中文🚀\x7f","raw_invalid":"a` + "\xff" + `b","trunc":"` + "\xc3" + `","overlong":"` + "\xc0\xaf" + `","raw_surr":"` + "\xed\xa0\x80" + `","mixed":"` + "\xc3\\n\xff" + `","fffd":"` + "\xef\xbf\xbd" + `"}`,
		"{\"del\":\"a\x7fb\"}",
		longEscaped,
		longShrunkEscaped,
		longInvalidUTF8,
		// Invalid JSON / escapes / control chars / numbers / literals / trailing tokens / NDJSON
		`{"ctrl":"a` + "\x00" + `b"}`,
		`{"ctrl":"a` + "\x1f" + `b"}`,
		`{"bad_esc":"\a"}`,
		`{"bad_esc":"\'"}`,
		`{"bad_esc":"\x20"}`,
		`{"bad_u":"\u123"}`,
		`{"bad_u":"\u123g"}`,
		`{"bad_surr_hex":"\uD83D\uZZZZ"}`,
		`{"bad_surr_trunc":"\uD83D\u12"}`,
		`{"bad_surr_esc":"\uD83D\x"}`,
		`{"unterm":"abc\`,
		`{"unterm":"abc`,
		`[01]`,
		`[-01]`,
		`[+1]`,
		`[.5]`,
		`[1.]`,
		`[1e]`,
		`[1e+]`,
		`[1e-]`,
		`[-]`,
		`[1.2.3]`,
		`[0x10]`,
		`[NaN]`,
		`[Infinity]`,
		`[truefalse]`,
		`[tru]`,
		`[fals]`,
		`[nul]`,
		`[True]`,
		`{"a":1,}`,
		`[1,]`,
		`[,1]`,
		`{:1}`,
		`{1:2}`,
		`{"a"}`,
		`{"a":}`,
		`{`,
		`[`,
		`"hello"`,
		`123`,
		`true`,
		`null`,
		"{\"a\":1}\n{\"b\":2}",
		`[1][2]`,
		`{"a":1} {}`,
		`{"a":1},{}`,
		"{\"a\":1}\v{}",
		"{\"a\":1}\f{}",
		"\xef\xbb\xbf{\"a\":1}",
		"{\"a\":\xff1}",
	}

	for i, tc := range cases {
		got, gotOK := parseSingleJSONDocument(tc)
		want, wantOK := referenceParseSingleJSONDocument(tc)
		if gotOK != wantOK {
			t.Fatalf("case %d ok mismatch for %q: got=%v want=%v", i, tc, gotOK, wantOK)
		}
		if gotOK && !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d value mismatch for %q:\ngot:  %#v\nwant: %#v", i, tc, got, want)
		}
	}

	// Verify exact depth boundary: <= 128 accepted and matches encoding/json, 129 rejected.
	depth128Arr := strings.Repeat("[", 128) + strings.Repeat("]", 128)
	got128, ok128 := parseSingleJSONDocument(depth128Arr)
	want128, wantOK128 := referenceParseSingleJSONDocument(depth128Arr)
	if !ok128 || !wantOK128 || !reflect.DeepEqual(got128, want128) {
		t.Fatalf("depth 128 array parity failed: ok=(%v,%v)", ok128, wantOK128)
	}
	depth128Obj := strings.Repeat(`{"a":`, 128) + "1" + strings.Repeat("}", 128)
	got128Obj, ok128Obj := parseSingleJSONDocument(depth128Obj)
	want128Obj, wantOK128Obj := referenceParseSingleJSONDocument(depth128Obj)
	if !ok128Obj || !wantOK128Obj || !reflect.DeepEqual(got128Obj, want128Obj) {
		t.Fatalf("depth 128 object parity failed: ok=(%v,%v)", ok128Obj, wantOK128Obj)
	}

	depth129Arr := strings.Repeat("[", 129) + strings.Repeat("]", 129)
	if _, ok := parseSingleJSONDocument(depth129Arr); ok {
		t.Fatalf("expected depth 129 array to be rejected")
	}
	depth129Obj := strings.Repeat(`{"a":`, 129) + "1" + strings.Repeat("}", 129)
	if _, ok := parseSingleJSONDocument(depth129Obj); ok {
		t.Fatalf("expected depth 129 object to be rejected")
	}
}

func referenceScanTextFeatures(s string) TextFeatures {
	n := len(s)
	if n == 0 {
		return TextFeatures{}
	}
	var mask TextFeatureMask
	if s[0] == '\n' {
		mask |= FeatLeadingNewline
	}
	if s[n-1] == '\n' {
		mask |= FeatTrailingNewline
	}
	if s[n-1] == ' ' {
		mask |= FeatTrailingSpace
	}
	lineCount := 1
	consecutiveNL := 0
	prevSpace := false
	hasLT := false
	hasGT := false
	lineHRChars := 0
	var lastByte byte
	var lastNonSpaceByte byte
	var punctRunByte byte
	punctRun := 0
	candidateBoiler := false

	for i := 0; i < n; i++ {
		b := s[i]
		if b >= 0x80 {
			mask |= FeatNonASCII
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = b
			lastNonSpaceByte = b
			consecutiveNL = 0
			continue
		}
		switch b {
		case '\n':
			lineCount++
			if prevSpace {
				mask |= FeatTrailingSpace
			}
			if lastNonSpaceByte == '#' {
				mask |= FeatATXClosingHash
			}
			if hasLT && hasGT {
				mask |= FeatXMLWrapper
			}
			if lineHRChars >= 3 {
				mask |= FeatHRRule
			}
			consecutiveNL++
			if consecutiveNL >= 3 {
				mask |= FeatTripleNewline
			}
			hasLT = false
			hasGT = false
			lineHRChars = 0
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
			lastByte = b
			lastNonSpaceByte = 0
			continue
		case ' ':
			consecutiveNL = 0
			if prevSpace {
				mask |= FeatMultiSpace
			}
			prevSpace = true
			if !candidateBoiler && i+9 < n {
				nb := s[i+1]
				if nb == 'i' || nb == 'd' || nb == 'f' || nb == 'a' || nb == 'o' || nb == 'p' || nb == 's' || nb == 'w' {
					candidateBoiler = true
				}
			}
		case '\r':
			mask |= FeatCR
			consecutiveNL = 0
			prevSpace = false
		case '\t':
			mask |= FeatTab
			consecutiveNL = 0
			prevSpace = false
		case '\v', '\f':
			mask |= FeatTrailingSpace
			consecutiveNL = 0
			prevSpace = false
		case '{', '[':
			mask |= FeatJSONBrace
			consecutiveNL = 0
			prevSpace = false
		case '|':
			mask |= FeatPipe
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == '|' {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = '|'
				punctRun = 1
			}
		case '<':
			hasLT = true
			consecutiveNL = 0
			prevSpace = false
		case '>':
			hasGT = true
			consecutiveNL = 0
			prevSpace = false
		case '\x1b':
			mask |= FeatANSI
			consecutiveNL = 0
			prevSpace = false
		case '-', '*', '_', '=':
			lineHRChars++
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == b {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = b
				punctRun = 1
			}
		case '~', '.':
			consecutiveNL = 0
			prevSpace = false
			if punctRunByte == b {
				punctRun++
				if punctRun >= 3 {
					mask |= FeatBannerPunct
				}
			} else {
				punctRunByte = b
				punctRun = 1
			}
		default:
			consecutiveNL = 0
			if !candidateBoiler && (lastByte == 0 || lastByte == '\n' || lastByte == '\t' || prevSpace) && len(lineStartBoilerplateByByte[b]) > 0 {
				candidateBoiler = true
			}
			prevSpace = false
			punctRun = 0
			punctRunByte = 0
		}
		if b != ' ' && b != '|' && b != '-' && b != '*' && b != '_' && b != '=' && b != '~' && b != '.' {
			punctRun = 0
			punctRunByte = 0
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\v' && b != '\f' {
			lastNonSpaceByte = b
		}
		lastByte = b
	}
	if lastNonSpaceByte == '#' {
		mask |= FeatATXClosingHash
	}
	if hasLT && hasGT {
		mask |= FeatXMLWrapper
	}
	if lineHRChars >= 3 {
		mask |= FeatHRRule
	}
	if mask == 0 && s[0] == ' ' {
		if strings.TrimSpace(s) == "" {
			mask |= FeatTrailingSpace
		}
	}
	if candidateBoiler && mask&(FeatASCIIBoilerplate) == 0 {
		if hasASCIIBoilerplateInText(s) {
			mask |= FeatASCIIBoilerplate
		}
	}
	return TextFeatures{
		Mask:      mask,
		LineCount: lineCount,
	}
}

func TestWave63ScanTextFeaturesParity(t *testing.T) {
	// Verify lookup table aligns with lineStartBoilerplateByByte across all ASCII bytes.
	for b := 0; b < 128; b++ {
		hasRule := len(lineStartBoilerplateByByte[b]) > 0
		if hasRule && featCharClass[b] != featClassBoiler {
			t.Fatalf("byte 0x%02x has lineStartBoilerplateByByte rules but featCharClass=%d", b, featCharClass[b])
		}
		if !hasRule && featCharClass[b] == featClassBoiler {
			t.Fatalf("byte 0x%02x marked featClassBoiler without rules", b)
		}
	}

	cases := []string{
		"",
		" ",
		"   ",
		"\n",
		"\n\n\n",
		"clean lowercase ascii words 12345",
		"## Heading ##",
		"## Heading ##   \nNext",
		"foo\x00Please note that bar",
		"foo\x00in order to baz",
		"- - -",
		"===",
		"***",
		"___",
		"~~~",
		"...",
		"|||",
		"<instructions>\nbody\n</instructions>",
		"only < one side\nonly > other side",
		"We run checks in order to keep logs.",
		"Please note that this triggers boilerplate.",
		"\tKindly note that tabs work.",
		"alpha\vbeta\fgamma\r\n",
		"\x1b[31mred\x1b[0m",
		"中文提示文本与ASCII混合123",
		`{"k": [1, 2, 3]}`,
		" a23456789",
		" in order to ",
	}
	for i, tc := range cases {
		got := ScanTextFeatures(tc)
		want := referenceScanTextFeatures(tc)
		if got != want {
			t.Fatalf("case %d mismatch for %q: got=%+v want=%+v", i, tc, got, want)
		}
	}

	rng := rand.New(rand.NewSource(6302))
	pool := []string{
		"a", "P", "i", "w", "9", "#", " ", "\n", "\r", "\t", "\v", "\f", "\x00",
		"{", "[", "|", "<", ">", "\x1b", "-", "*", "_", "=", "~", ".", "中", "\xff",
		"Please note that ", " in order to ", " prior to ",
	}
	for i := 0; i < 500; i++ {
		var sb strings.Builder
		parts := 1 + rng.Intn(40)
		for j := 0; j < parts; j++ {
			sb.WriteString(pool[rng.Intn(len(pool))])
		}
		in := sb.String()
		got := ScanTextFeatures(in)
		want := referenceScanTextFeatures(in)
		if got != want {
			t.Fatalf("random case %d mismatch for %q: got=%+v want=%+v", i, in, got, want)
		}
	}
}

func TestWave63LocalCompressAndScanConcurrencyRace(t *testing.T) {
	prompts := []string{
		"Clean single paragraph without changes.",
		"---\ntitle:   keep   spacing\n---\n\n## Heading ##   \n\nPlease note that   in order to   verify, keep `code` and {\"a\":   1, \"b\":   [1,  2]}.\n\n\n| Col A   | Col B   |\n| ------- | ------: |\n| `a|b`   |    >= 5 |\n",
		strings.Repeat("Please note that   we validate requests  in order to  keep latency low.\n\n\n", 120) +
			"```json\n{\n  \"keep\":   true\n}\n```\n" +
			"Inline JSON: {\n  \"service\":   \"billing\",\n  \"retries\":   3\n}\n",
		// Exceeds 256 KB pool retention cap to exercise oversize non-pooling path under -race.
		strings.Repeat("Please note that   oversized prompt line   1234567890.\n", 5200),
		// Heavily shrunk candidate (<75% cap) to exercise string(outBuf) fallback path.
		strings.Repeat("Please note that   x\n\n\n\n\n\n\n\n", 60),
	}

	type expected struct {
		comp    string
		origTok int
		compTok int
		changed bool
		feats   TextFeatures
	}
	want := make([]expected, len(prompts))
	for i, p := range prompts {
		c, ot, ct, ch := LocalCompressDeterministic(p, nil, nil)
		// Also verify full-path parity (fast-exit vs full).
		fc, fot, fct, fch := localCompressDeterministicCore(p, nil, nil, 0, false, nil, 0, nil, false)
		if c != fc || ot != fot || ct != fct || ch != fch {
			t.Fatalf("prompt %d fast/full mismatch: fast=(%v %d->%d) full=(%v %d->%d)", i, ch, ot, ct, fch, fot, fct)
		}
		want[i] = expected{comp: c, origTok: ot, compTok: ct, changed: ch, feats: ScanTextFeatures(p)}
	}

	const workers = 12
	const iters = 8
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < iters; iter++ {
				for idx, p := range prompts {
					// Keep oversize prompt iterations modest under -race.
					if idx == 3 && iter > 1 {
						continue
					}
					gotFeats := ScanTextFeatures(p)
					if gotFeats != want[idx].feats {
						t.Errorf("worker %d prompt %d feats mismatch: got=%+v want=%+v", id, idx, gotFeats, want[idx].feats)
						return
					}
					c, ot, ct, ch := LocalCompressDeterministic(p, nil, nil)
					if c != want[idx].comp || ot != want[idx].origTok || ct != want[idx].compTok || ch != want[idx].changed {
						t.Errorf("worker %d prompt %d compress mismatch: got=(%v %d->%d len=%d) want=(%v %d->%d len=%d)",
							id, idx, ch, ot, ct, len(c), want[idx].changed, want[idx].origTok, want[idx].compTok, len(want[idx].comp))
						return
					}
					if idx < 3 {
						_ = compactInlineJSONSpans(p)
						_, _ = localCompactToolDescription(p)
						_ = compactEmbeddedJSONBlocks(p)
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

func BenchmarkWave63MicroParity(b *testing.B) {
	sys15k := strings.Repeat("Please note that the coding agent must follow repository rules in order to keep outputs deterministic and concise.\n", 130)
	ansiOut := strings.Repeat("\x1b[32mPASS\x1b[0m pkg/service/handler_test.go (0.01s)\r\n\x1b]0;go test\x07\x1b[1;33mWARN\x1b[0m retry=0\n", 80)
	var jb strings.Builder
	jb.WriteString(`{"status":"ok","exit_code":0,"items":[`)
	for i := 0; i < 60; i++ {
		if i > 0 {
			jb.WriteByte(',')
		}
		jb.WriteString(`{"id":1,"level":"info","status":"ok","msg":"processed request \"abc\" successfully\nline2"}`)
	}
	jb.WriteString(`]}`)
	jsonDoc := jb.String()

	b.Run("ScanTextFeatures/new", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = ScanTextFeatures(sys15k)
		}
	})
	b.Run("ScanTextFeatures/ref", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = referenceScanTextFeatures(sys15k)
		}
	})
	b.Run("cleanToolResultANSIAndCR/new", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = cleanToolResultANSIAndCR(ansiOut)
		}
	})
	b.Run("cleanToolResultANSIAndCR/ref", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = referenceCleanToolResultANSIAndCR(ansiOut)
		}
	})
	b.Run("parseSingleJSONDocument/new", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = parseSingleJSONDocument(jsonDoc)
		}
	})
	b.Run("parseSingleJSONDocument/ref", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = referenceParseSingleJSONDocument(jsonDoc)
		}
	})
}
