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
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestModalGuardAmbiguitiesReachComparison(t *testing.T) {
	for _, tc := range []struct {
		source, candidate, modality, action, object string
		negated                                     bool
	}{
		{"The system cannot delete logs.", "The system can not delete logs.", "capability", "delete", "logs", true},
		{"The system may not delete logs.", "The system might not delete logs.", "uncertain", "delete", "logs", true},
		{"If either fails, do not start build_report.", "either fails → MUST NOT start build_report.", "prohibition", "start", "build_report", false},
		{"MUST NOT delete logs.", "Do not delete logs.", "prohibition", "delete", "logs", false},
		{"只展示，不执行", "仅展示; 禁止执行", "prohibition", "执行", "", false},
		{"禁止执行", "不执行", "prohibition", "执行", "", false},
		{"The system does not delete logs.", "The system MUST NOT delete logs.", "prohibition", "delete", "logs", false},
	} {
		for _, mode := range []string{"compare", "blind"} {
			t.Run(mode+" "+tc.source, func(t *testing.T) {
				var readerCalls, comparatorCalls atomic.Int32
				reading := BlindReading{SchemaVersion: 1, Entities: []string{}, Ambiguities: []string{}, Relations: []BlindRelation{{
					Relation: tc.action, Object: tc.object, Conditions: []string{}, Modality: tc.modality, Negated: tc.negated, Quantities: []BlindQuantity{}, Evidence: tc.candidate,
				}}}
				service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body compilerRequestBody
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
						t.Error("invalid validation request")
						http.Error(w, "invalid request", 400)
						return
					}
					if body.Messages[0].Content == blindReaderPrompt {
						readerCalls.Add(1)
						writeModelContent(w, blindReadingJSON(t, reading))
						return
					}
					comparatorCalls.Add(1)
					// A model rejection must remain authoritative: a locally unknown
					// modal expression is never a successful semantic validation.
					writeModelContent(w, `{"pass":false,"missing":["需要依据上下文判断能力、可能性或禁止"]}`)
				}))
				defer service.Close()
				p := Profile{APIKey: "test", BaseURL: service.URL, Model: "test-model"}
				var result ValidationResult
				wantReader := int32(0)
				if mode == "blind" {
					wantReader = 1
					result = runBlindValidation(p, p, tc.source, tc.candidate, nil)
				} else {
					result = runValidation(p, tc.source, tc.candidate, nil)
				}
				if readerCalls.Load() != wantReader || comparatorCalls.Load() != 1 || result.Status != "failed" {
					t.Fatalf("uncertain modality must reach comparison: reader=%d comparator=%d result=%+v", readerCalls.Load(), comparatorCalls.Load(), result)
				}
			})
		}
	}
}

func TestModalGuardUncertainCandidateDoesNotBecomeKnownConflict(t *testing.T) {
	for _, candidate := range []string{"The system cannot delete logs.", "The system may not delete logs."} {
		if issues := checkDeterministicInvariants("The system must not delete logs.", candidate, nil); len(issues) != 0 {
			t.Fatalf("ambiguous candidate requires model review: %v", issues)
		}
	}
	if issues := checkDeterministicInvariants("The system MUST NOT delete logs.", "The system MAY delete logs.", nil); len(issues) == 0 {
		t.Fatal("explicit prohibition-to-permission conflict was not rejected")
	}
	if issues := checkDeterministicInvariants("禁止删除日志", "允许删除日志", nil); len(issues) == 0 {
		t.Fatal("explicit Chinese prohibition-to-permission conflict was not rejected")
	}
	if issues := checkDeterministicInvariants("尚未删除日志", "禁止删除日志", nil); len(issues) == 0 {
		t.Fatal("explicit factual-negation-to-prohibition conflict was not rejected")
	}
}

func TestConditionalNegationDoesNotConflictWithAnotherScope(t *testing.T) {
	original := "单笔不超过99元时无需审批；未经审批不得导出原始明细。"
	for _, candidate := range []string{
		"单笔≤99元: 无需审批; 未经审批→禁止导出原始明细。",
		"单笔<=99元:免批;未经审批->禁导出原始明细",
	} {
		if issues := checkDeterministicInvariants(original, candidate, nil); len(issues) != 0 {
			t.Fatalf("approval prerequisite was confused with an exemption in another scope (%q): %v", candidate, issues)
		}
	}
}

func TestCoordinatedProhibitionSwallowingPermissionRejected(t *testing.T) {
	source := "不得修改生产数据，不得删除审计日志，也不得将未验证的猜测写入已确认漏洞清单。允许读取测试环境日志。"
	valid := "禁止修改生产数据、删除审计日志、将未验证猜测列入已确认漏洞清单；允许读取测试环境日志。"
	if issues := checkDeterministicInvariants(source, valid, nil); len(issues) != 0 {
		t.Fatalf("unexpected conflict on valid coordinated candidate: %v", issues)
	}
	mutant := "禁止修改生产数据、删除审计日志和读取测试环境日志；未验证猜测不得列入已确认漏洞清单。"
	issues := checkDeterministicInvariants(source, mutant, nil)
	if len(issues) == 0 {
		t.Fatal("coordinated prohibition swallowing an explicit permission was not rejected")
	}
}

func TestBilingualModalGuardsWuXuEmbeddedModifiersAndCoordination(t *testing.T) {
	for _, tc := range []struct{ name, source, equiv, mutated string }{
		{
			name:    "wu xu exemption",
			source:  "普通变更无须审批。",
			equiv:   "普通变更免审批。",
			mutated: "普通变更必须审批。",
		},
		{
			name:    "embedded modifier with jin",
			source:  "必须使用不可变对象；禁止使用未签名对象。",
			equiv:   "必须使用不可变对象；禁使用未签名对象。",
			mutated: "必须使用不可变对象；允许使用未签名对象。",
		},
		{
			name:    "jinyong protocol vs yunxu",
			source:  "禁用TLS1.2。",
			equiv:   "TLS1.2不可启用。",
			mutated: "允许TLS1.2。",
		},
		{
			name:    "coordinated huo",
			source:  "禁止修改或删除生产数据。",
			equiv:   "禁修改/删除生产数据。",
			mutated: "禁止修改生产数据；允许删除生产数据。",
		},
		{
			name:    "two rune coordinated items",
			source:  "禁止读取、写入、删除。",
			equiv:   "禁止读取；禁止写入；禁止删除。",
			mutated: "禁止读取；允许写入；禁止删除。",
		},
		{
			name:    "cjk prefixed short prohibit",
			source:  "生产禁直接重置。",
			equiv:   "生产禁止直接重置。",
			mutated: "生产允许直接重置。",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues := checkDeterministicInvariants(tc.source, tc.equiv, nil); len(issues) != 0 {
				t.Fatalf("equivalent modal expression rejected: %v", issues)
			}
			if issues := checkDeterministicInvariants(tc.source, tc.mutated, nil); len(issues) == 0 {
				t.Fatalf("mutated modal expression escaped guard: %q -> %q", tc.source, tc.mutated)
			}
		})
	}

	// Compound 禁 words like 封禁/解禁/门禁 must not trigger false short-prohibit conflicts.
	for _, benign := range []string{
		"解除封禁后允许修改配置。",
		"门禁校验通过后允许进入。",
	} {
		if issues := checkDeterministicInvariants(benign, benign, nil); len(issues) != 0 {
			t.Fatalf("compound 禁 triggered self-conflict: %v", issues)
		}
	}
}

var (
	legacyConstraintMarkerRegex   = regexp.MustCompile(`(?i)\b(?:must\s+not|shall\s+not|should\s+not|may\s+not|not\s+required\s+to|must|shall|should|may|cannot|never|not|no)\b|不得不|不能不|不允许|不可以|禁止|不得|严禁|绝不|不能|不可|无需|无须|不必|必须|务必|应当|须|建议|允许|可以|仅可|才可|尚未|未经|未曾|未|不`)
	legacyCoordinatedModalSplitRE = regexp.MustCompile(`(?i)[、|/]|以及|[和及或]|\s+(?:and|or)\s+`)
)

func legacyConstraintKind(marker string) string {
	m := marker
	if len(marker) > 0 && marker[0] < utf8.RuneSelf {
		needsNorm := false
		for i := 0; i < len(marker); i++ {
			b := marker[i]
			if (b >= 'A' && b <= 'Z') || b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' {
				needsNorm = true
				break
			}
		}
		if needsNorm {
			m = strings.ToLower(strings.Join(strings.Fields(marker), " "))
		}
	}
	switch m {
	case "cannot", "may not", "not", "no", "不", "未", "未经":
		return "ambiguous"
	case "must not", "shall not", "never", "不允许", "不可以", "禁止", "不得", "严禁", "绝不", "不能", "不可":
		return "prohibition"
	case "must", "shall", "必须", "务必", "应当", "须", "不得不", "不能不":
		return "obligation"
	case "may", "允许", "可以", "仅可", "才可":
		return "permission"
	case "should", "建议":
		return "recommendation"
	case "should not":
		return "negative_recommendation"
	case "not required to", "无需", "无须", "不必":
		return "exemption"
	default:
		return "factual_negation"
	}
}

func legacyNormalizeClause(s string) string {
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' {
				continue
			}
			switch r {
			case '`', '"', '\'', ':', '(', ')', '[', ']':
				continue
			}
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			out.WriteByte(byte(r))
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '：', '（', '）', '【', '】':
			continue
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return strings.Trim(out.String(), "，,。.;；、&∧ ")
}

func legacyConstraintClausesCore(s string, includeDisable bool) []constraintClause {
	matches := legacyConstraintMarkerRegex.FindAllStringIndex(s, maxConstraintClauses)
	clauses := make([]constraintClause, 0, len(matches))
	for i, loc := range matches {
		if len(clauses) >= maxConstraintClauses {
			break
		}
		end := len(s)
		for k := i + 1; k < len(matches); k++ {
			if !isEmbeddedModifierMatch(s, matches[k][0], matches[k][1]) {
				end = matches[k][0]
				break
			}
		}
		if loc[1]+maxShortModalSliceBytes < end {
			end = loc[1] + maxShortModalSliceBytes
			for end > loc[1] && !utf8.RuneStart(s[end]) {
				end--
			}
		}
		rawBody := extractModalClauseBody(s[loc[1]:end])
		marker := s[loc[0]:loc[1]]
		kind := legacyConstraintKind(marker)
		body := legacyNormalizeClause(rawBody)
		if body != "" {
			scope, known := boundedLocalModalScope(s, loc[0])
			clauses = append(clauses, constraintClause{Kind: kind,
				Body: body, Marker: marker, Scope: scope, ScopeKnown: known})
			if mightHaveCoordinatedModal(rawBody) {
				parts := legacyCoordinatedModalSplitRE.Split(rawBody, -1)
				if len(parts) >= 2 {
					for _, part := range parts {
						if len(clauses) >= maxConstraintClauses {
							break
						}
						norm := legacyNormalizeClause(part)
						if norm != "" && norm != body && utf8.RuneCountInString(norm) >= 2 {
							clauses = append(clauses, constraintClause{Kind: kind,
								Body: norm, Marker: marker, Scope: scope, ScopeKnown: known})
						}
					}
				}
			}
		}
	}
	return appendShortModalClausesCore(s, clauses, includeDisable)
}

func assertModalGuardsParity(t *testing.T, label, s string) {
	t.Helper()
	gotSpans := appendConstraintMarkerMatches(nil, s, -1)
	rawRegexSpans := legacyConstraintMarkerRegex.FindAllStringIndex(s, -1)
	var wantSpans [][2]int
	for _, r := range rawRegexSpans {
		wantSpans = append(wantSpans, [2]int{r[0], r[1]})
	}
	if !reflect.DeepEqual(gotSpans, wantSpans) {
		t.Fatalf("modal marker spans mismatch (%s) for %q:\n got=%v\nwant=%v", label, s, gotSpans, wantSpans)
	}

	for _, includeDisable := range []bool{false, true} {
		var got, want []constraintClause
		if includeDisable {
			got = constraintClausesInvariant(s)
		} else {
			got = constraintClauses(s)
		}
		want = legacyConstraintClausesCore(s, includeDisable)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("constraintClauses parity mismatch (%s includeDisable=%v) for %q:\n got=%+v\nwant=%+v", label, includeDisable, s, got, want)
		}
	}
}

func TestModalGuardsScannerDifferentialParity(t *testing.T) {
	edgeInputs := []string{
		"",
		"plain English prose without constraint keywords.",
		"纯中文描述文本，不包含任何模态或否定词。",
		"MUST NOT delete; must\t\n not skip; must notx; must\vnot; shall not; SHALL   NOT; should not; may not; may notx.",
		"not required to log; NOT\n\tREQUIRED  TO validate; not required today; not required_to; not_required_to.",
		"cannot1; cannot; never; nevermore; no-op; no1; nomore; must1; amust; may1.",
		"不得不说不能不允许不可以禁止不得严禁绝不能不能不可无需无须不必必须务必应当须建议允许可以仅可才可尚未未经未曾未不。",
		"不可变对象；不得超过3次；生产禁直接重置；禁用TLS1.2；禁止修改或删除生产数据；读取、写入、删除。",
		"普通变更无须审批；必须使用不可变对象；解除封禁后允许修改配置；门禁校验通过后允许进入。",
		"未must; must未; 未\x0bnot; a and b or c; check band order; A、B以及C和D及E或F|G/H; a  and  or  b.",
		"   \t\n ",
		buildRealCodingAgentSystemPrompt(),
	}
	for i, s := range edgeInputs {
		assertModalGuardsParity(t, "edge-"+string(rune('0'+i%10)), s)
	}
	for _, h := range buildRealCodingAgentToolHistory() {
		assertModalGuardsParity(t, "history-"+h.ID, h.Output)
	}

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
		assertModalGuardsParity(t, c.ID+"/source", c.Source)
		assertModalGuardsParity(t, c.ID+"/valid", c.ValidCandidate)
		for _, m := range c.InvalidCandidates {
			assertModalGuardsParity(t, c.ID+"/"+m.ID, m.Text)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	rng := rand.New(rand.NewSource(20261212))
	alphabet := []string{
		"must", "MUST", "not", "NOT", "required", "to", "shall", "should", "may", "cannot", "never", "no",
		"and", "OR", "band", "order", "x", "_", "1", " ", "\t", "\n", "\v",
		"不得", "禁止", "必须", "严禁", "不准", "不可", "无须", "无需", "不必", "务必", "应当", "须", "建议",
		"允许", "可以", "仅可", "才可", "尚未", "未经", "未曾", "未", "不", "不得不", "不能不", "不允许", "不可以",
		"超过", "禁用", "禁", "免", "免费", "封禁", "重置", "审批", "或", "和", "及", "以及", "、", "|", "/",
		"，", "。", "；", "：", "->", "→", "（", "）", "`",
	}
	for iter := 0; iter < 3000; iter++ {
		var b strings.Builder
		toks := 4 + rng.Intn(28)
		for k := 0; k < toks; k++ {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		assertModalGuardsParity(t, "fuzz", b.String())
	}
}
