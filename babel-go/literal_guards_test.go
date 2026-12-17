package main

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestCodeLiteralsRespectEscapedOpenersOnly(t *testing.T) {
	for _, count := range []int{1, 3} {
		escaped := strings.Repeat("\\", count) + "`"
		source := "Show " + escaped + " on the left; keep the explanation short; show " + escaped + " on the right."
		candidate := "Left: " + escaped + "; keep explanation short; right: " + escaped + "."
		if code := codeLiterals(source); len(code) != 0 {
			t.Fatalf("%d preceding slashes must escape the opener: %+v", count, code)
		}
		if issues := checkDeterministicInvariants(source, candidate, nil); len(issues) != 0 {
			t.Fatalf("escaped backticks froze ordinary narrative: %v", issues)
		}
	}
	for _, count := range []int{0, 2, 4} {
		prefix := "Run " + strings.Repeat("\\", count) + "`"
		if issues := checkDeterministicInvariants(prefix+"send()`.", prefix+"drop()`.", nil); len(issues) == 0 {
			t.Fatalf("%d preceding slashes incorrectly disabled real code protection", count)
		}
	}
	// Backslashes are literal inside a code span: the next matching run still
	// closes it, even when that run immediately follows a backslash.
	code := codeLiterals("Run `send\\`; then `other`.")
	if len(code) != 2 || code[0].body != "send\\" || code[1].body != "other" {
		t.Fatalf("closing delimiter was treated as an escaped opener: %+v", code)
	}
	code = codeLiterals("Show \\` then `send()`.")
	if len(code) != 1 || code[0].body != "send()" {
		t.Fatalf("escaped prose marker swallowed a later real code span: %+v", code)
	}
}

func TestLiteralGuardsRejectAlteredTechnicalContent(t *testing.T) {
	for _, tc := range []struct{ name, source, candidate string }{
		{"quoted case", `Set the header to "X-Request-ID".`, `Set header to "x-request-id".`},
		{"empty string", `Keep note="" distinct from null.`, `Keep note=null distinct from null.`},
		{"escaped quotes", `Keep payload "say \"hello\" now".`, `Keep payload "say \"goodbye\" now".`},
		{"quote after contraction", `Don't translate 'READY'.`, `Keep 'ready'.`},
		{"quote after possessive", `The user's label is 'READY'.`, `User label: 'ready'.`},
		{"unicode quotes", `返回“完成”作为结果。`, `Return “done”.`},
		{"corner-quoted state", `渠道超时则返回「处理中」。`, `渠道超时→返回「已完成」。`},
		{"double-corner-quoted state", `状态保留为『待确认』。`, `状态: 『已确认』。`},
		{"inline code", "Read `userId`.", "Read `userIds`."},
		{"inline expression", "Run `send()`.", "Run `send() + retry()`."},
		{"long inline delimiter", "```send()```", "```drop()```"},
		{"fenced indent", "Use this code:\n```python\nif ready:\n    send()\n```", "Code:\n```python\nif ready:\nsend()\n```"},
		{"tilde fenced code", "~~~sh\nsend\n~~~", "~~~sh\ndrop\n~~~"},
		{"url suffix", "Send to https://api.example.test/orders?mode=read", "Send to https://api.example.test/orders?mode=reader"},
		{"absolute path", "Read /srv/app/config.json", "Read /srv/app/config.json.bak"},
		{"relative path", "Read ./config.json", "Read ./config.json.bak"},
		{"relative file path", "Read src/main.go", "Read src/main.go.bak"},
		{"windows path", `Read C:\app\config.json`, `Read C:\app\config.json.bak`},
		{"snake identifier", "Validate user_id before saving.", "Validate user_ids before saving."},
		{"camel identifier", "Validate userId before saving.", "Validate userIds before saving."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.candidate, nil); len(issues) == 0 {
				t.Fatal("known literal mutation escaped local checks")
			}
		})
	}
}

func TestLiteralGuardsAllowMixedNarrativeAndUnchangedContent(t *testing.T) {
	for _, tc := range []struct{ name, source, candidate string }{
		{"mixed narrative", "请在保存前校验 user_id；目标是 https://api.example.test/orders。", "保存前 validate user_id; target=https://api.example.test/orders。"},
		{"apostrophes", "The user's account doesn't need the reader's permission.", "User account无需 reader permission."},
		{"unmarked prose", "Please review the request and reply in Chinese.", "Review request; 中文回复。"},
		{"corner-quoted state", "渠道超时则挂起为「处理中」。", "渠道超时→挂起「处理中」。"},
		{"inline markup", "Read the `userId` field.", "Read field userId."},
		{"backtick in code", "Run ``print(`ok`)``.", "Execute ``print(`ok`)``."},
		{"framing change", "Run:\n```sh\n  send\n```", "Execute:\n~~~sh\n  send\n~~~"},
		{"code unwrapped", "```text\n  keep  spacing\n```", "  keep  spacing"},
		{"ambiguous slash", "Compute rate = amount /count.", "Compute rate = amount ÷ count."},
		{"natural slash", "Review input/output and report the result.", "审查输入、输出并报告结果。"},
		{"quoted payload", `原样保留 "say \"hello\" now" 作为 payload。`, `payload: "say \"hello\" now"; keep exact.`},
		{"fenced code", "原样执行:\n```sh\n  printf 'hello  world'\n```", "Execute:\n```sh\n  printf 'hello  world'\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.candidate, nil); len(issues) != 0 {
				t.Fatalf("unchanged literal or unmarked narrative blocked: %s", strings.Join(issues, "; "))
			}
		})
	}
}

func TestLiteralGuardsRunBeforeBothValidationModes(t *testing.T) {
	const source = `系统可以将 "READY" 写入 user_id。`
	const validCandidate = `系统允许 store "READY" → user_id。`
	for _, mode := range []string{"compare", "blind"} {
		t.Run(mode, func(t *testing.T) {
			var readerCalls, comparisonCalls atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body compilerRequestBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
					t.Error("invalid validation request")
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				if body.Messages[0].Content == blindReaderPrompt {
					readerCalls.Add(1)
					reading := BlindReading{SchemaVersion: 1, Entities: []string{"系统", "user_id"}, Ambiguities: []string{}, Relations: []BlindRelation{{
						Subject: "系统", Relation: "store", Object: "user_id", Modality: "permission", Conditions: []string{}, Quantities: []BlindQuantity{}, Evidence: validCandidate,
					}}}
					writeModelContent(w, blindReadingJSON(t, reading))
					return
				}
				comparisonCalls.Add(1)
				writeModelContent(w, `{"pass":false,"missing":["fixture model rejection"]}`)
			}))
			defer service.Close()
			p := Profile{APIKey: "test", BaseURL: service.URL, Model: "mock-model"}
			validate := func(candidate string) ValidationResult {
				if mode == "blind" {
					return runBlindValidation(p, p, source, candidate, nil)
				}
				return runValidation(p, source, candidate, nil)
			}
			invalid := validate(strings.Replace(validCandidate, `"READY"`, `"ready"`, 1))
			if invalid.Status != "failed" || readerCalls.Load() != 0 || comparisonCalls.Load() != 0 || !strings.Contains(strings.Join(invalid.Issues, "; "), "技术字面量") {
				t.Fatalf("literal mutation reached a model: %+v; reader=%d comparison=%d", invalid, readerCalls.Load(), comparisonCalls.Load())
			}
			valid := validate(validCandidate)
			wantReader := int32(0)
			if mode == "blind" {
				wantReader = 1
			}
			if valid.Status != "failed" || comparisonCalls.Load() != 1 || readerCalls.Load() != wantReader || !strings.Contains(strings.Join(valid.Issues, "; "), "fixture model rejection") {
				t.Fatalf("unchanged literals must still undergo model comparison: %+v; reader=%d comparison=%d", valid, readerCalls.Load(), comparisonCalls.Load())
			}
		})
	}
}

func TestLiteralGuardsProtectHeadersAndCLIFlags(t *testing.T) {
	for _, tc := range []struct{ name, source, equiv, mutated string }{
		{
			name:    "http header exact case and boundary",
			source:  "Require X-Request-ID and X-Signature-256 on inbound requests.",
			equiv:   "inbound req: require X-Request-ID & X-Signature-256.",
			mutated: "inbound req: require x-request-id & X-Signature-256-Extra.",
		},
		{
			name:    "cli flag exact match and boundary",
			source:  "Never run git reset --hard or push --force-with-lease.",
			equiv:   "never run git reset --hard | push --force-with-lease.",
			mutated: "never run git reset --hard-reset | push --force.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("equivalent expression rejected: %v", issues)
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("mutated header/flag escaped local check: %q -> %q", tc.source, tc.mutated)
			}
		})
	}
}

func TestLiteralGuardsMixedCJKVersionsPathsAndTrailingColons(t *testing.T) {
	for _, tc := range []struct{ name, source, equiv, mutated string }{
		{
			name:    "version token adjacent to CJK",
			source:  "必须使用v2.1版本接口。",
			equiv:   "须用 v2.1 version。",
			mutated: "必须使用v2.2版本接口。",
		},
		{
			name:    "version suffix boundary",
			source:  "必须使用v2.1版本接口。",
			equiv:   "必须使用v2.1。",
			mutated: "必须使用v2.1.3版本接口。",
		},
		{
			name:    "protocol token adjacent to CJK",
			source:  "必须启用TLS1.3协议。",
			equiv:   "须启用 TLS1.3。",
			mutated: "必须启用TLS1.2协议。",
		},
		{
			name:    "path adjacent to CJK suffix",
			source:  "请调用/api/v1/users接口获取列表。",
			equiv:   "调 /api/v1/users 获取列表。",
			mutated: "请调用/api/v2/orders接口获取列表。",
		},
		{
			name:    "path with trailing prose colon",
			source:  "接口 /api/v1/users: 必须鉴权。",
			equiv:   "接口 /api/v1/users：必须鉴权。",
			mutated: "接口 /api/v2/users: 必须鉴权。",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("equivalent bilingual literal rejected: %v", issues)
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("mutated bilingual literal escaped guard: %q -> %q", tc.source, tc.mutated)
			}
		})
	}
}

func technicalTokensRegexRef(s string) map[string]bool {
	tokens := make(map[string]bool)
	for _, loc := range technicalTokenRegex.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && isASCIIIdentifier(s[start-1]) {
			continue
		}
		token := s[start:end]
		isPath := strings.ContainsAny(token, "/\\")
		if isPath {
			token = strings.TrimRight(token, ".,;")
			if strings.HasSuffix(token, ":") {
				trail := len(s) == end
				if !trail {
					r, _ := utf8.DecodeRuneInString(s[end:])
					trail = unicode.IsSpace(r) || r > unicode.MaxASCII || strings.ContainsRune(".,;", r)
				}
				if trail {
					token = strings.TrimRight(strings.TrimSuffix(token, ":"), ".,;")
				}
			}
			if strings.HasPrefix(token, "/") && strings.Count(token, "/") == 1 && !strings.Contains(token, ".") {
				continue
			}
		} else {
			switch token {
			case "KiB", "MiB", "GiB", "TiB", "PiB":
				continue
			}
			identifier := strings.Contains(strings.Trim(token, "_"), "_") || strings.ContainsRune(token, '.')
			for i := 1; i < len(token); i++ {
				identifier = identifier || token[i-1] >= 'a' && token[i-1] <= 'z' && token[i] >= 'A' && token[i] <= 'Z'
			}
			if !identifier {
				continue
			}
		}
		if token != "" {
			tokens[token] = true
		}
	}
	if strings.Contains(s, "X-") {
		for _, loc := range technicalHeaderRegex.FindAllStringIndex(s, -1) {
			start, end := loc[0], loc[1]
			if (start > 0 && (isASCIIIdentifier(s[start-1]) || s[start-1] == '-')) ||
				(end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-')) {
				continue
			}
			tokens[s[start:end]] = true
		}
	}
	if strings.Contains(s, "--") {
		for _, loc := range technicalCLIFlagRegex.FindAllStringSubmatchIndex(s, -1) {
			start, end := loc[2], loc[3]
			if end < len(s) && (isASCIIIdentifier(s[end]) || s[end] == '-') {
				continue
			}
			tokens[s[start:end]] = true
		}
	}
	if len(tokens) == 0 {
		return nil
	}
	return tokens
}

func assertTechnicalTokensParity(t *testing.T, label, s string) {
	t.Helper()
	got := technicalTokens(s)
	want := technicalTokensRegexRef(s)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("technicalTokens parity mismatch (%s) for %q:\n got=%v\nwant=%v", label, s, got, want)
	}
}

func TestLiteralTechnicalTokensScannerDifferentialParity(t *testing.T) {
	edgeInputs := []string{
		"",
		"plain English prose with no technical identifiers at all.",
		"纯中文叙述文本，不包含任何英文技术标识符。",
		"Validate user_id, userId, UPPER_CASE, _leading, trailing_, _both_, __, _a_b_, a__b.",
		"Binary units KiB MiB GiB TiB PiB vs KiB_1 MiB2 fooBar.",
		"Versions v2.1 TLS1.3 HTTP2.0 v2.1.3 v2.1a v2.1_beta v2_1.3 foo_v2.1 a0.1.2.",
		"URLs https://api.example.test/v1/orders?mode=read&k=1#frag http://foo:8080/x a+b://foo http:// now.",
		"Drives C:\\app\\config.json C:/app/config.json C:// C://foo C:\\ d:/",
		"Paths ./config.json ../shared/lib.go ~/bin/tool /srv/app/config.json /name /a.b /a/b/c.",
		"RelPaths src/main.go src/a.b/c.go a/b.txt. a/b..txt a/.txt a/..txt a/b.txt./baz a/b.txt/baz a/b/c 0foo/bar.go 1/foo 1/foo.txt .config/app.json ..foo/bar.go .../a.",
		"Boundaries and/or and/or_else 0foo_bar 0https://example.com a+b/c.txt ab:c://foo.",
		"Trailing punctuation /api/v1/users: 必须鉴权。 /api/v1/users:foo /api/v1/users.,; /api/v1/users:.",
		"Headers & CLI flags X-Request-ID X-Signature-256 --force-with-lease --hard-reset X-A-B.",
		"Header edges X-A X-AB X-ABC X-ABC- X-A-B- X-A--B X-ABC--D X-ABC_D X-A-B_C X-AB-X-CD X-AB-x-CD aX-ABC -X-ABC X-123 X-aBC X-ABC.def 中X-Req-1.",
		"CLI flag edges --a --ab ---flag ----flag --foo--bar --foo---bar a--flag _--flag --a --bar --123 --x-y_z --foo- 中--bar --v_1.",
		"Bilingual 必须使用v2.1版本接口。必须启用TLS1.3协议。请调用/api/v1/users接口获取列表。",
		strings.Repeat("a-b-c-d-", 200) + " " + strings.Repeat("a/b/c/d/", 200),
		buildRealCodingAgentSystemPrompt(),
	}
	for i, s := range edgeInputs {
		assertTechnicalTokensParity(t, "edge-"+string(rune('0'+i%10)), s)
	}
	for _, h := range buildRealCodingAgentToolHistory() {
		assertTechnicalTokensParity(t, "history-"+h.ID, h.Output)
	}

	// Verify exact parity across every eval/cases.jsonl prompt and candidate.
	f, err := os.Open(filepath.Join("..", "eval", "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c evalBenchmarkCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("decode case: %v", err)
		}
		assertTechnicalTokensParity(t, c.ID+"/source", c.Source)
		assertTechnicalTokensParity(t, c.ID+"/valid", c.ValidCandidate)
		for _, m := range c.InvalidCandidates {
			assertTechnicalTokensParity(t, c.ID+"/"+m.ID, m.Text)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	// Seeded deterministic fuzzing across tricky token shapes and CJK boundaries.
	rng := rand.New(rand.NewSource(20261211))
	alphabet := []string{
		"a", "B", "0", "9", "_", ".", "-", "/", "\\", ":", "~", "+", "?", "=", "&", "#", ",", ";", " ", "\n",
		"中", "文", "v2.1", "TLS1.3", "://", "./", "../", "~/", "X-", "--", "KiB", "user_id", "userId",
	}
	for iter := 0; iter < 3000; iter++ {
		var b strings.Builder
		toks := 4 + rng.Intn(24)
		for k := 0; k < toks; k++ {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		assertTechnicalTokensParity(t, "fuzz", b.String())
	}

	// Targeted header & CLI flag boundary parity fuzzing.
	hfAlphabet := []string{"X-", "--", "A", "b", "1", "_", "-", " ", ".", "/", "中"}
	for iter := 0; iter < 2000; iter++ {
		var b strings.Builder
		toks := 2 + rng.Intn(18)
		for k := 0; k < toks; k++ {
			b.WriteString(hfAlphabet[rng.Intn(len(hfAlphabet))])
		}
		assertTechnicalTokensParity(t, "header-flag-fuzz", b.String())
	}
}

func TestLiteralGuardsSprint3HexCodesSemverAndURLPunctuation(t *testing.T) {
	// Ensure babel-go wrapper checkLiteralInvariants preserves the new Sprint 3 invariants
	// without breaking any existing technicalTokens scanner parity.
	mustFail := []struct {
		name string
		orig string
		comp string
	}{
		{
			name: "hex_literal_changed",
			orig: "Verify magic header 0x89504e47 and flags 0x80ff.",
			comp: "Verify magic header 0x89504e47 and flags 0x80fe.",
		},
		{
			name: "compiler_error_code_dropped",
			orig: "Suppress TS2345 only after Rust E0308 and Go SA1019 are resolved.",
			comp: "Suppress TS2345 only after Rust and Go SA1019 are resolved.",
		},
		{
			name: "semver_prerelease_truncated",
			orig: "Roll back to v2.1.3-rc.1 if smoke fails.",
			comp: "Roll back to v2.1.3 if smoke fails.",
		},
		{
			name: "url_query_param_appended",
			orig: "Poll https://api.example.com/v1/status every 5s.",
			comp: "Poll https://api.example.com/v1/status?verbose=true every 5s.",
		},
	}
	for _, tc := range mustFail {
		if issues := checkLiteralInvariants(tc.orig, tc.comp); len(issues) == 0 {
			t.Fatalf("%s: expected literal guard rejection, got pass", tc.name)
		}
	}

	mustPass := []struct {
		name string
		orig string
		comp string
	}{
		{
			name: "sentence_final_bang_and_question",
			orig: "Never call /api/v1/admin/delete in prod! Did you check https://api.example.com/health?",
			comp: "禁调 /api/v1/admin/delete! 已查 https://api.example.com/health?",
		},
		{
			name: "all_strict_tokens_preserved",
			orig: "Fix TS2345 / E0308 / SA1019 on v2.1.3-rc.1 with mask 0x80ff.",
			comp: "修复 v2.1.3-rc.1 的 TS2345/E0308/SA1019，掩码 0x80ff。",
		},
	}
	for _, tc := range mustPass {
		if issues := checkLiteralInvariants(tc.orig, tc.comp); len(issues) > 0 {
			t.Fatalf("%s: expected literal guard pass, got %v", tc.name, issues)
		}
	}
}
