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
