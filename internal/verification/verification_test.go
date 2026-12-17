package verification

import (
	"context"
	"testing"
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
