package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func s10ContainsHan4E00To9FFF(s string) bool {
	for _, r := range s {
		if r >= '\u4e00' && r <= '\u9fff' {
			return true
		}
	}
	return false
}

func s10AssertEnglishGuidanceClean(t *testing.T, label, out string) {
	t.Helper()
	if s10ContainsHan4E00To9FFF(out) || containsHanScript(out) {
		t.Fatalf("%s leaked Han/CJK runes in englishOnly guidance: %q", label, out)
	}
	if out == "" {
		return
	}
	if utf8.RuneCountInString(out) > maxDomainGuidanceRunes {
		t.Fatalf("%s exceeded maxDomainGuidanceRunes (%d > %d)", label, utf8.RuneCountInString(out), maxDomainGuidanceRunes)
	}
	lines := strings.Split(out, "\n")
	if len(lines) > maxSelectedDomainEntries {
		t.Fatalf("%s exceeded maxSelectedDomainEntries (%d > %d)", label, len(lines), maxSelectedDomainEntries)
	}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("%s line %d is not valid JSON: %q", label, i, line)
		}
	}
}

func s10BuildFuzzEntry(blob []byte) DomainEntry {
	parts := bytes.Split(blob, []byte{0})
	get := func(i int) string {
		if i >= len(parts) {
			return ""
		}
		s := string(parts[i])
		if len(s) > 256 {
			s = s[:256]
		}
		return s
	}
	splitList := func(i int) []string {
		raw := get(i)
		if raw == "" {
			return nil
		}
		items := strings.Split(raw, "\x1f")
		if len(items) > 8 {
			items = items[:8]
		}
		return items
	}

	var symbols []DomainSymbol
	if symRaw := get(7); symRaw != "" {
		pairs := strings.Split(symRaw, "\x1f")
		if len(pairs) > 4 {
			pairs = pairs[:4]
		}
		for _, pair := range pairs {
			k, v, _ := strings.Cut(pair, "=")
			symbols = append(symbols, DomainSymbol{Symbol: k, Meaning: v})
		}
	}
	var examples []DomainExample
	if exRaw := get(8); exRaw != "" {
		pairs := strings.Split(exRaw, "\x1f")
		if len(pairs) > 4 {
			pairs = pairs[:4]
		}
		for _, pair := range pairs {
			in, out, _ := strings.Cut(pair, "=>")
			examples = append(examples, DomainExample{Input: in, Output: out})
		}
	}

	return DomainEntry{
		ID:             get(0),
		Canonical:      get(1),
		Aliases:        splitList(2),
		Triggers:       splitList(3),
		UseWhen:        splitList(4),
		Preserve:       splitList(5),
		DoNotMergeWith: splitList(6),
		Symbols:        symbols,
		Examples:       examples,
	}
}

// FuzzDomainPackParseAndEnglishGuidance fuzzes domain pack JSON parsing,
// validateAndMarshalDomainPack round-tripping, formatDomainEntryGuidanceOpts(..., englishOnly=true),
// and selectDomainGuidanceWithState(..., englishOnly=true) to enforce ZERO Han runes
// in English-only guidance, valid JSON output, budget bounds, and prepared/unprepared parity.
func FuzzDomainPackParseAndEnglishGuidance(f *testing.F) {
	builtins := getBuiltinDomainPacks()
	builtinSlice := make([]DomainPack, 0, len(builtins))
	for _, p := range builtins {
		builtinSlice = append(builtinSlice, p)
	}
	var validBuiltinJSON []byte
	if p, ok := builtins["api-contract"]; ok {
		validBuiltinJSON, _ = validateAndMarshalDomainPack(p)
	}
	validCustomJSON := []byte(`{"schema_version":1,"name":"finance-ops","label":"Finance Rules","version":1,"entries":[{"id":"ledger_balance","canonical":"账本守恒","aliases":["ledger balance"],"triggers":["reconcile","LEDGER"],"use_when":["仅在中文使用","preserve exact decimals"],"preserve":["精度","rounding mode"],"do_not_merge_with":["毛利与净利","gross vs net"],"symbols":[{"symbol":"=","meaning":"等于"},{"symbol":"!=","meaning":"not equal"}],"examples":[{"input":"中文示例","output":"中文输出"},{"input":"keep 2 decimals","output":"2 decimals"}]}]}`)

	seeds := []struct {
		raw   []byte
		text  string
		blob  []byte
		flags uint8
	}{
		{validBuiltinJSON, "POST /orders requires Idempotency-Key and returns HTTP 400 when missing.", []byte("id1\x00中文规则\x00alias1\x1f别名\x00trigger\x1fHTTP\x00仅中文\x1fkeep exact error code\x00保留\x1fstatus\x00混淆\x1f400 vs 409\x00→=中文\x1f->=arrow\x00中文=>输出\x1finput=>output"), 1},
		{validCustomJSON, "Always reconcile LEDGER totals with exact decimals and only if valid.", []byte("全中文ID\x00全中文规范\x00\x00reconcile\x00仅在中文语境\x00仅保留中文\x00不要合并\x00∧=合取\x00入=>出"), 0},
		{[]byte(`{"schema_version":1,"name":"con","label":"bad","version":1,"entries":[{"id":"a","canonical":"b","use_when":["c"]}]}`), "hello world", []byte("ascii-id\x00漢字テスト\x00カタカナ\x1f한글\x00hello\x00日本語\x1fstrict ascii rule\x00\x00\x00\x00"), 2},
		{[]byte(`{"schema_version":1,"name":"auto","label":"bad","version":1,"entries":[{"id":"a","canonical":"b","use_when":["c"]}]}`), "test auto", []byte("id-\xff\xfe\x00\u4e00\u9fff\x00\x00test\x00rule \u3400\x1fvalid rule\x00\x00\x00\x00"), 3},
		{[]byte(`{broken`), "only if unless iff must not", []byte("   \x00   \x00\x00only if\x00\x00\x00\x00\x00"), 4},
		{[]byte(`{"schema_version":1,"name":"valid-name","label":"Valid","version":1,"entries":[{"id":"e1","canonical":"rule","use_when":["always"]}]} {"extra":1}`), "rule always", []byte("e1\x00rule\x00\x00rule\x00always\x00\x00\x00\x00"), 5},
		{[]byte("\xff\xfe"), "POST /v1/orders", []byte("id\x00canonical\x00A\x1fB\x00POST\x00when\x00keep\x00diff\x00a=b\x00in=>out"), 6},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.text, s.blob, s.flags)
	}

	combined := make([]DomainPack, len(builtinSlice)+1)
	copy(combined[1:], builtinSlice)

	f.Fuzz(func(t *testing.T, rawJSON []byte, text string, entryBlob []byte, flags uint8) {
		if len(rawJSON) > 16*1024 {
			rawJSON = rawJSON[:16*1024]
		}
		maxTextLen := 2048
		if flags&31 == 0 {
			maxTextLen = 8192
		}
		if len(text) > maxTextLen {
			text = text[:maxTextLen]
		}
		if len(entryBlob) > 1024 {
			entryBlob = entryBlob[:1024]
		}

		// 1. Strict parseDomainJSON + validateAndMarshalDomainPack round-trip.
		if parsed, err := parseDomainJSON(rawJSON); err == nil {
			if !validDomainName(parsed.Name) {
				t.Fatalf("parseDomainJSON accepted invalid domain name %q", parsed.Name)
			}
			if len(parsed.Entries) == 0 || len(parsed.Entries) > 128 {
				t.Fatalf("parseDomainJSON accepted invalid entries count %d", len(parsed.Entries))
			}
			marshaled, mErr := validateAndMarshalDomainPack(parsed)
			if mErr != nil {
				t.Fatalf("validateAndMarshalDomainPack rejected parsed pack: %v", mErr)
			}
			if !json.Valid(marshaled) || !utf8.Valid(marshaled) {
				t.Fatalf("validateAndMarshalDomainPack returned invalid JSON/UTF-8")
			}
			if len(marshaled) > maxDomainFileBytes {
				t.Fatalf("validateAndMarshalDomainPack exceeded maxDomainFileBytes: %d", len(marshaled))
			}
			if _, reErr := parseDomainJSON(marshaled); reErr != nil {
				t.Fatalf("re-parsing marshaled domain pack failed: %v\nJSON=%s", reErr, string(marshaled))
			}

			prepared := prepareDomainPack(parsed)
			enOut := selectDomainGuidanceWithState([]DomainPack{prepared}, text, toLowerDomainText(text), true)
			s10AssertEnglishGuidanceClean(t, "parsed-pack englishOnly", enOut)

			// Verify prepared (cached) vs unprepared (cloned) parity.
			unprepared := cloneDomainPack(parsed)
			enUnprep := selectDomainGuidanceWithState([]DomainPack{unprepared}, text, toLowerDomainText(text), true)
			if enOut != enUnprep {
				t.Fatalf("prepared vs unprepared englishOnly guidance diverged:\nprepared  =%q\nunprepared=%q", enOut, enUnprep)
			}
		}

		// 2. Direct validateAndMarshalDomainPack on loosely unmarshaled DomainPack.
		var loosePack DomainPack
		if err := json.Unmarshal(rawJSON, &loosePack); err == nil {
			if marshaled, mErr := validateAndMarshalDomainPack(loosePack); mErr == nil {
				if !json.Valid(marshaled) || !utf8.Valid(marshaled) || len(marshaled) > maxDomainFileBytes {
					t.Fatalf("validateAndMarshalDomainPack(loosePack) produced invalid output (len=%d)", len(marshaled))
				}
				if _, reErr := parseDomainJSON(marshaled); reErr != nil {
					t.Fatalf("validateAndMarshalDomainPack(loosePack) output failed parseDomainJSON: %v", reErr)
				}
			}
		}

		// 3. Direct arbitrary DomainEntry formatting in English-only and mixed modes.
		entry := s10BuildFuzzEntry(entryBlob)
		for _, includeExamples := range []bool{false, true} {
			snEn, szEn := formatDomainEntryGuidanceOpts(entry, includeExamples, true)
			if s10ContainsHan4E00To9FFF(snEn) || containsHanScript(snEn) {
				t.Fatalf("formatDomainEntryGuidanceOpts(includeExamples=%v, englishOnly=true) leaked Han/CJK: %q (entry=%+v)", includeExamples, snEn, entry)
			}
			if snEn == "" {
				if szEn != 0 {
					t.Fatalf("empty englishOnly snippet returned non-zero size %d", szEn)
				}
			} else {
				if !json.Valid([]byte(snEn)) {
					t.Fatalf("englishOnly snippet is not valid JSON: %q", snEn)
				}
				if szEn != utf8.RuneCountInString(snEn)+1 {
					t.Fatalf("englishOnly snippet size=%d, want %d", szEn, utf8.RuneCountInString(snEn)+1)
				}
			}

			snMixed, szMixed := formatDomainEntryGuidanceOpts(entry, includeExamples, false)
			if !json.Valid([]byte(snMixed)) {
				t.Fatalf("mixed snippet is not valid JSON: %q", snMixed)
			}
			if szMixed != utf8.RuneCountInString(snMixed)+1 {
				t.Fatalf("mixed snippet size=%d, want %d", szMixed, utf8.RuneCountInString(snMixed)+1)
			}
		}

		// 4. selectDomainGuidanceWithState(..., englishOnly=true) on arbitrary custom + builtin packs.
		customPack := DomainPack{
			SchemaVersion: domainSchemaVersion,
			Name:          "fuzz-custom",
			Label:         "Fuzz Custom",
			Version:       1,
			Entries:       []DomainEntry{entry},
		}
		if flags&1 != 0 {
			customPack.Name = "common"
		}
		prepCustom := prepareDomainPack(customPack)
		unprepCustom := cloneDomainPack(customPack)

		lower := toLowerDomainText(text)
		if utf8.ValidString(text) && lower != strings.ToLower(text) {
			t.Fatalf("toLowerDomainText(%q) = %q, want %q", text, lower, strings.ToLower(text))
		}

		enPrep := selectDomainGuidanceWithState([]DomainPack{prepCustom}, text, lower, true)
		enUnprep := selectDomainGuidanceWithState([]DomainPack{unprepCustom}, text, lower, true)
		s10AssertEnglishGuidanceClean(t, "custom-prepared", enPrep)
		s10AssertEnglishGuidanceClean(t, "custom-unprepared", enUnprep)
		if enPrep != enUnprep {
			t.Fatalf("custom prepared vs unprepared mismatch:\nprep  =%q\nunprep=%q", enPrep, enUnprep)
		}

		// Builtin packs + custom pack combined with englishOnly=true must NEVER emit any Han rune.
		combined[0] = prepCustom
		enCombined := selectDomainGuidanceWithState(combined, text, lower, true)
		s10AssertEnglishGuidanceClean(t, "combined-englishOnly", enCombined)

		// Natural selectDomainGuidance on English-only source text must ALSO emit zero Han runes.
		if isEnglishOnlySource(text) {
			autoOut := selectDomainGuidance(combined, text)
			s10AssertEnglishGuidanceClean(t, "auto-englishOnly-source", autoOut)
		}

		// validDomainName safety check on arbitrary text prefix.
		nameCand := text
		if len(nameCand) > 80 {
			nameCand = nameCand[:80]
		}
		if validDomainName(nameCand) {
			if len(nameCand) == 0 || len(nameCand) > 64 || strings.ContainsAny(nameCand, "/\\.") || nameCand == "auto" {
				t.Fatalf("validDomainName falsely accepted %q", nameCand)
			}
			for _, r := range nameCand {
				if unicode.IsUpper(r) || r > 127 {
					t.Fatalf("validDomainName falsely accepted non-lowercase ASCII in %q", nameCand)
				}
			}
		}
	})
}

func s10CheckScannerParity(t *testing.T, name, text string, scan func(string, func(int, int)), want [][2]int) {
	t.Helper()
	var got [][2]int
	scan(text, func(s, e int) {
		if s < 0 || e < s || e > len(text) {
			t.Fatalf("%s emitted out-of-bounds span [%d, %d) for len=%d", name, s, e, len(text))
		}
		got = append(got, [2]int{s, e})
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s scanner/regex mismatch for %q:\n got=%v\nwant=%v", name, text, got, want)
	}
}

func s10AssertChunkInvariants(t *testing.T, label, text string, mask []bool, chunks []string, checkMaskAt string) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatalf("%s returned 0 chunks for len=%d", label, len(text))
	}
	reassembled := strings.Join(chunks, "")
	if reassembled != text {
		t.Fatalf("%s failed lossless reassembly: got len=%d want len=%d", label, len(reassembled), len(text))
	}
	validInputUTF8 := utf8.ValidString(text)
	offset := 0
	for i, ch := range chunks {
		if text != "" && len(ch) == 0 {
			t.Fatalf("%s produced empty chunk[%d] for non-empty text", label, i)
		}
		if validInputUTF8 && !utf8.ValidString(ch) {
			t.Fatalf("%s split inside UTF-8 rune at chunk[%d] (offset=%d)", label, i, offset)
		}
		if i > 0 && len(mask) == len(text) {
			switch checkMaskAt {
			case "pos":
				if offset < len(mask) && mask[offset] {
					t.Fatalf("%s split at masked byte offset=%d", label, offset)
				}
			case "prev":
				if offset > 0 && mask[offset-1] {
					t.Fatalf("%s split immediately after masked byte offset=%d", label, offset)
				}
			}
		}
		offset += len(ch)
	}
}

// FuzzChunkCompileAndAnalyzeInvariants fuzzes analyzePrompt, measureLiteralComposition,
// all 5 O(N) analyze scanners against regex ground truth, JSON/frontmatter/code masking,
// and all chunk-splitting strategies (compileChunkPlan + splitHeadingSectionChunksWithMask +
// splitSectionChunksWithMask + splitCompileChunksWithMinAndMask).
func FuzzChunkCompileAndAnalyzeInvariants(f *testing.F) {
	longEN := "---\nowner: platform\nversion: 3\n---\n\n" +
		strings.Repeat("# Section Heading\n\nAlways verify callers before changing any public API signature or HTTP route. Keep p99 <= 450ms and error rate < 0.5%.\n\n```go\nfunc check(id string) bool {\n\treturn id != \"\"\n}\n```\n\n{\"service\": \"orders\", \"retries\": 3, \"strict\": true}\n\n", 18)
	longZH := "---\r\nowner: 平台\r\n---\r\n\r\n" +
		strings.Repeat("## 第一章 安全规则\r\n\r\n请确保所有请求校验 X-Request-Id 与 user_id，单笔退款>=500元必须双签，禁止绕过权限控制。\r\n\r\n```json\r\n{\"action\":\"DENY\",\"max_retry\":3}\r\n```\r\n\r\n", 16)

	seeds := []struct {
		text    string
		target  uint16
		minTail uint16
		flags   uint8
	}{
		{longEN, 400, 120, 0},
		{longZH, 300, 100, 1},
		{"", 100, 50, 2},
		{"   \n\t\r\n  ", 100, 50, 3},
		{"---\na: 1\n---\n# H1\nbody\n## H2\nmore\n### H3\nend", 10, 5, 4},
		{"```go\n# Fake Heading Inside Fence\n\n{\"a\":1}\n```\n# Real Heading\nhello", 16, 8, 5},
		{"```unclosed fence\n# Not a heading\n\nmore text\n\nstill inside fence", 12, 4, 6},
		{strings.Repeat("{", 70) + `{"ok": true, "n": 1}` + strings.Repeat("}", 10), 20, 10, 7},
		{strings.Repeat("[\n", 80) + "note\n{\"k\": \"v\"}\nend", 20, 10, 8},
		{"\x1b[32mProgress 10%\rProgress 100%\x1b[0m\nDone p99<=200ms 5xx >= 0.5% --no-pager X-Goog-Api-Key /api/v1/users", 30, 10, 9},
		{"一、总则\n内容A\n\n二、细则\n内容B\n\n第3章 附录\n内容C", 8, 3, 10},
		{"invalid utf8 \xff\xfe\n\n# Heading\nbody `code` \"quoted\" <=-5.5KiB 100req/s 50元", 15, 5, 11},
	}
	for _, s := range seeds {
		f.Add(s.text, s.target, s.minTail, s.flags)
	}

	strategies := []string{"", "auto", "deep", "local"}

	f.Fuzz(func(t *testing.T, text string, target uint16, minTail uint16, flags uint8) {
		maxLen := 8192
		if flags&31 == 0 {
			maxLen = 24 * 1024
		}
		if len(text) > maxLen {
			text = text[:maxLen]
		}

		// 1. Differential parity of all 5 O(N) analyze.go scanners against regex ground truths
		// (only when valid UTF-8, since Go's regexp decodes invalid bytes as U+FFFD while
		// ASCII byte scanners inspect raw bytes directly).
		if utf8.ValidString(text) {
			var wantTech [][2]int
			for _, loc := range technicalTokenRegex.FindAllStringIndex(text, -1) {
				if loc[0] > 0 && isASCIIIdentifier(text[loc[0]-1]) {
					continue
				}
				if isTechnicalProtectedTokenRef(text[loc[0]:loc[1]]) {
					wantTech = append(wantTech, [2]int{loc[0], loc[1]})
				}
			}
			s10CheckScannerParity(t, "technicalProtected", text, scanTechnicalProtectedSpans, wantTech)

			var wantHeaders, wantFlags, wantCaps, wantNums [][2]int
			for _, loc := range technicalHeaderRegex.FindAllStringIndex(text, -1) {
				wantHeaders = append(wantHeaders, [2]int{loc[0], loc[1]})
			}
			for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(text, -1) {
				wantFlags = append(wantFlags, [2]int{loc[2], loc[3]})
			}
			for _, loc := range analyzeAllCapsConstRE.FindAllStringIndex(text, -1) {
				wantCaps = append(wantCaps, [2]int{loc[0], loc[1]})
			}
			for _, loc := range analyzeNumThresholdRE.FindAllStringIndex(text, -1) {
				wantNums = append(wantNums, [2]int{loc[0], loc[1]})
			}
			s10CheckScannerParity(t, "technicalHeader", text, scanTechnicalHeaderSpans, wantHeaders)
			s10CheckScannerParity(t, "technicalCLIFlag", text, scanTechnicalCLIFlagSpans, wantFlags)
			s10CheckScannerParity(t, "allCapsConst", text, scanAnalyzeAllCapsConstSpans, wantCaps)
			s10CheckScannerParity(t, "numThreshold", text, scanAnalyzeNumThresholdSpans, wantNums)
		} else {
			// On invalid UTF-8, scanners must still never panic or emit out-of-bounds spans.
			checkBounds := func(start, end int) {
				if start < 0 || end < start || end > len(text) {
					t.Fatalf("scanner emitted out-of-bounds [%d,%d) for len=%d", start, end, len(text))
				}
			}
			scanTechnicalProtectedSpans(text, checkBounds)
			scanTechnicalHeaderSpans(text, checkBounds)
			scanTechnicalCLIFlagSpans(text, checkBounds)
			scanAnalyzeAllCapsConstSpans(text, checkBounds)
			scanAnalyzeNumThresholdSpans(text, checkBounds)
		}

		// 2. Code / frontmatter masks & JSON span invariants.
		codeMask, fmEnd := findCodeAndFrontmatterMasks(text)
		if len(codeMask) != len(text) {
			t.Fatalf("len(codeMask)=%d != len(text)=%d", len(codeMask), len(text))
		}
		if fmEnd < 0 || fmEnd > len(text) {
			t.Fatalf("fmEnd=%d out of [0, %d]", fmEnd, len(text))
		}
		jsonSpans := findValidJSONSpansOutsideFences(text, nil, codeMask, fmEnd)
		prevEnd := fmEnd
		for i, sp := range jsonSpans {
			if sp[0] < prevEnd || sp[0] >= sp[1] || sp[1] > len(text) {
				t.Fatalf("invalid/overlapping JSON span[%d]=%v (prevEnd=%d len=%d)", i, sp, prevEnd, len(text))
			}
			if maskHasAnyTrue(codeMask, sp[0], sp[1]) {
				t.Fatalf("JSON span[%d]=%v overlaps codeMask", i, sp)
			}
			if !json.Valid([]byte(text[sp[0]:sp[1]])) {
				t.Fatalf("JSON span[%d]=%v is not valid JSON: %q", i, sp, text[sp[0]:sp[1]])
			}
			prevEnd = sp[1]
		}

		// 3. analyzePrompt & literal composition invariants.
		enc := "estimate"
		if flags&63 == 0 && len(text) <= 1024 {
			enc = "o200k_base"
		}
		var prof *Profile
		if flags&8 != 0 {
			prof = &Profile{
				TokenEncoding:          enc,
				CompilerInputUSDPer1M:  0.14,
				CompilerOutputUSDPer1M: 0.28,
				ConsumerInputUSDPer1M:  3.0,
			}
		}

		analysis, aErr := analyzePrompt(text, enc, prof)
		if strings.TrimSpace(text) == "" {
			if aErr == nil {
				t.Fatalf("analyzePrompt accepted blank input %q", text)
			}
			_ = measureLiteralComposition(text, enc)
		} else if !utf8.ValidString(text) {
			if aErr != nil {
				var tokErr *TokenMeasurementError
				if !errors.As(aErr, &tokErr) {
					t.Fatalf("analyzePrompt on invalid UTF-8 returned unexpected error type: %v", aErr)
				}
			}
			_ = measureLiteralComposition(text, enc)
		} else {
			if aErr != nil {
				t.Fatalf("analyzePrompt failed on non-blank valid UTF-8 input: %v", aErr)
			}
			if analysis.OriginalTokens < 0 || analysis.ProtectedTokens < 0 || analysis.JSONTokens < 0 ||
				analysis.CodeTokens < 0 || analysis.TechnicalTokens < 0 || analysis.ProseTokens < 0 {
				t.Fatalf("negative token composition in analyzePrompt: %+v", analysis)
			}
			if analysis.ProtectedTokens > analysis.OriginalTokens || analysis.JSONTokens > analysis.OriginalTokens ||
				analysis.CodeTokens > analysis.OriginalTokens || analysis.TechnicalTokens > analysis.ProtectedTokens ||
				analysis.ProseTokens != analysis.OriginalTokens-analysis.ProtectedTokens {
				t.Fatalf("inconsistent token composition bounds: %+v", analysis)
			}
			if math.IsNaN(analysis.ProtectedRatio) || math.IsInf(analysis.ProtectedRatio, 0) || analysis.ProtectedRatio < 0 || analysis.ProtectedRatio > 1 ||
				math.IsNaN(analysis.JSONRatio) || math.IsInf(analysis.JSONRatio, 0) || analysis.JSONRatio < 0 || analysis.JSONRatio > 1 {
				t.Fatalf("out-of-range ratios in analyzePrompt: %+v", analysis)
			}
			if analysis.OriginalChars != utf8.RuneCountInString(text) || analysis.Lines != strings.Count(text, "\n")+1 {
				t.Fatalf("char/line count mismatch: %+v", analysis)
			}
			switch analysis.Language {
			case "en", "zh", "mixed":
			default:
				t.Fatalf("unexpected Language %q", analysis.Language)
			}
			switch analysis.RecommendedStrategy {
			case "passthrough", "local_fast", "llm_compile", "llm_parallel":
			default:
				t.Fatalf("unexpected RecommendedStrategy %q", analysis.RecommendedStrategy)
			}
			if analysis.LocalFastTokens < 0 || analysis.LocalFastTokens > analysis.OriginalTokens ||
				analysis.LocalFastSavedTokens != analysis.OriginalTokens-analysis.LocalFastTokens {
				t.Fatalf("inconsistent local_fast token accounting: %+v", analysis)
			}
			if math.IsNaN(analysis.LocalFastSavedPct) || math.IsInf(analysis.LocalFastSavedPct, 0) ||
				analysis.LocalFastSavedPct < 0 || analysis.LocalFastSavedPct > 100 {
				t.Fatalf("invalid LocalFastSavedPct: %+v", analysis)
			}
			if analysis.EstimatedBreakEvenTurns < 0 || len(analysis.Reasons) == 0 {
				t.Fatalf("invalid break-even or empty reasons: %+v", analysis)
			}
		}

		// 4. Chunk mask & splitters lossless reassembly + boundary safety.
		mask := chunkLiteralMask(text)
		if len(mask) != len(text) {
			t.Fatalf("len(chunkLiteralMask)=%d != len(text)=%d", len(mask), len(text))
		}

		tVal := int(target % 512)
		mVal := int(minTail % 256)

		cHead := splitHeadingSectionChunksWithMask(text, tVal, mVal, mask)
		s10AssertChunkInvariants(t, "splitHeadingSectionChunksWithMask", text, mask, cHead, "pos")

		cSec := splitSectionChunksWithMask(text, tVal, mVal, mask)
		s10AssertChunkInvariants(t, "splitSectionChunksWithMask", text, mask, cSec, "prev")

		cComp := splitCompileChunksWithMinAndMask(text, tVal, mVal, mask)
		s10AssertChunkInvariants(t, "splitCompileChunksWithMinAndMask", text, mask, cComp, "prev")

		// Verify compileChunkPlan end-to-end across strategy & autoEnable combinations.
		strat := strategies[int(flags>>4)%len(strategies)]
		req := CompileReq{
			Text:           text,
			Strategy:       strat,
			ParallelChunks: (flags & 16) != 0,
		}
		_, plan := newCompileChunkPlan(req, (flags&32) != 0)
		planChunks := plan.selectChunks()
		s10AssertChunkInvariants(t, "compileChunkPlan.selectChunks", text, mask, planChunks, "")

		// Verify English chunk hints emit zero Han runes.
		if len(planChunks) > 0 {
			for idx := 0; idx < min(len(planChunks), 3); idx++ {
				hint, key := chunkPromptHintAndKey(Dialect{Name: "standard"}, Profile{Model: "m"}, planChunks, idx, true, true)
				if s10ContainsHan4E00To9FFF(hint) || containsHanScript(hint) {
					t.Fatalf("english chunkPromptHintAndKey leaked Han: %q", hint)
				}
				if key == "" {
					t.Fatalf("empty chunk cache key")
				}
			}
		}
	})
}
