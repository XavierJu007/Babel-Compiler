package pipeline

import (
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

func TestResolveDecisionAndStageTrace(t *testing.T) {
	trace := NewStageTrace()
	trace.Record(StageExtractBlocks, "ok", 250*time.Microsecond, "提取 3 个文本块")
	trace.Record(StageLocalCompress, "ok", 600*time.Microsecond, "本地确定性压缩节省 120 Token")
	trace.Record(StageCacheLookup, "ok", 100*time.Microsecond, "命中编译缓存")
	trace.Record(StageLLMCompile, "skipped", 0, "已命中缓存跳过 LLM 编译")
	trace.Record(StageValidate, "ok", 400*time.Microsecond, "本地不变量校验通过")

	dec := ResolveDecision(RequestSummaryInput{
		Mutated:            true,
		HasBlocks:          true,
		OriginalTokens:     8420,
		SentTokens:         5128,
		SavedTokens:        3292,
		LocalFastSaved:     120,
		UsedCache:          true,
		CompilerConfigured: true,
		Validation:         verification.NewResult("passed", "local_checks"),
		CompileLatency:     2 * time.Millisecond,
		Trace:              trace,
	})

	if dec.Outcome != OutcomeAdopted || dec.Reason != telemetry.ReasonAdoptedCache {
		t.Fatalf("unexpected decision: %+v", dec)
	}
	if len(dec.Stages) != 5 {
		t.Fatalf("expected 5 stage timings, got %d", len(dec.Stages))
	}
	if dec.BabelStatusHeader() != "adopted" {
		t.Fatalf("BabelStatusHeader = %q, want adopted", dec.BabelStatusHeader())
	}
	if len(dec.WhyAdopted) < 2 {
		t.Fatalf("expected human-readable WhyAdopted bullets, got %+v", dec.WhyAdopted)
	}

	// Passthrough with unconfigured compiler should surface ReasonCompilerUnconfigured.
	unconf := ResolveDecision(RequestSummaryInput{
		HasBlocks:          true,
		OriginalTokens:     1200,
		SentTokens:         1200,
		CompilerConfigured: false,
		FallbackDecision:   "kept_original",
		FallbackStrategy:   "passthrough",
	})
	if unconf.Reason != telemetry.ReasonCompilerUnconfigured {
		t.Fatalf("expected compiler_unconfigured reason, got %s", unconf.Reason)
	}

	// Budget timeout forces Mutated=false and SavedTokens=0.
	timeout := ResolveDecision(RequestSummaryInput{
		BudgetExceeded: true,
		Mutated:        true,
		OriginalTokens: 3000,
		SavedTokens:    900,
	})
	if timeout.Mutated || timeout.SavedTokens != 0 || timeout.Reason != telemetry.ReasonBudgetTimeout {
		t.Fatalf("budget timeout failed to clear savings: %+v", timeout)
	}
}
