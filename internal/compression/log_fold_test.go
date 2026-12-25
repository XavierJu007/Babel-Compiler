package compression

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func makeLargeCILogFixture(passBefore, passAfter int) string {
	var b strings.Builder
	b.WriteString("$ go test -v -race ./...\n")
	b.WriteString("go version go1.24.2 darwin/arm64\n")
	b.WriteString("CI_ENV=github-actions runner=ubuntu-latest\n")
	b.WriteString("Compiling github.com/acme/svc/core\n")
	b.WriteString("Compiling github.com/acme/svc/router\n")
	b.WriteString("Compiling github.com/acme/svc/auth\n")
	b.WriteString("Compiling github.com/acme/svc/billing\n")
	b.WriteString("Starting test suite execution...\n")
	for i := 1; i <= passBefore; i++ {
		fmt.Fprintf(&b, "=== RUN   TestUnitAlpha_%03d\n", i)
		fmt.Fprintf(&b, "--- PASS: TestUnitAlpha_%03d (0.00s)\n", i)
	}
	b.WriteString("context_before_2: preparing auth token fixture\n")
	b.WriteString("context_before_1: invoking VerifyToken with rotated key\n")
	b.WriteString("    auth_test.go:123: expected status 200, got 401 unauthorized\n")
	b.WriteString("context_after_1: token signature digest=deadbeef\n")
	b.WriteString("context_after_2: cleanup temp keyring\n")
	for i := 1; i <= passAfter; i++ {
		fmt.Fprintf(&b, "ok  \tgithub.com/acme/svc/pkg%03d\t0.01%ds\n", i, i%9)
	}
	b.WriteString("WARNING: deprecated TLS 1.1 fallback detected in legacy adapter\n")
	for i := 1; i <= 18; i++ {
		fmt.Fprintf(&b, "Downloading artifact-chunk-%03d.tar.gz 100%%\n", i)
	}
	b.WriteString("Traceback (most recent call last):\n")
	b.WriteString("  File \"/app/worker.py\", line 88, in dispatch\n")
	b.WriteString("    raise RuntimeError(\"cannot find upstream pool\")\n")
	b.WriteString("  at processBatch (src/runner.ts:45:12)\n")
	for i := 1; i <= 16; i++ {
		fmt.Fprintf(&b, "Compiling unit_%03d.o ... done\n", i)
	}
	b.WriteString("Summary: 120 passed, 1 failed\n")
	b.WriteString("FAIL\tgithub.com/acme/svc/auth\t1.420s\n")
	b.WriteString("exit status 1\n")
	return b.String()
}

func TestFoldLongBuildOrTestLogPreservesHeadTailAnchorsAndContext(t *testing.T) {
	raw := makeLargeCILogFixture(30, 25)
	folded, changed, linesFolded := FoldLongBuildOrTestLog(raw)
	if !changed || linesFolded < 10 {
		t.Fatalf("expected long CI log folded: changed=%v linesFolded=%d", changed, linesFolded)
	}
	if !utf8.ValidString(folded) {
		t.Fatalf("folded output is not valid UTF-8")
	}
	if len(folded)*100 > len(raw)*80 {
		t.Fatalf("expected >=20%% byte reduction: %d -> %d", len(raw), len(folded))
	}
	if !strings.Contains(folded, " lines folded ...]") {
		t.Fatalf("expected [... N lines folded ...] marker in:\n%s", folded)
	}

	// Head (first 8 non-empty lines), tail (last 12 lines), EVERY anchor, and ±2 context lines preserved!
	for _, want := range []string{
		"$ go test -v -race ./...",
		"go version go1.24.2 darwin/arm64",
		"Starting test suite execution...",
		"context_before_2: preparing auth token fixture",
		"context_before_1: invoking VerifyToken with rotated key",
		"auth_test.go:123: expected status 200, got 401 unauthorized",
		"context_after_1: token signature digest=deadbeef",
		"context_after_2: cleanup temp keyring",
		"WARNING: deprecated TLS 1.1 fallback detected in legacy adapter",
		"Traceback (most recent call last):",
		`File "/app/worker.py", line 88, in dispatch`,
		`cannot find upstream pool`,
		"at processBatch (src/runner.ts:45:12)",
		"Summary: 120 passed, 1 failed",
		"FAIL\tgithub.com/acme/svc/auth\t1.420s",
		"exit status 1",
	} {
		if !strings.Contains(folded, want) {
			t.Fatalf("folded log missing critical line %q:\n%s", want, folded)
		}
	}

	// Passing spam in the middle MUST be folded away.
	if strings.Contains(folded, "TestUnitAlpha_015") || strings.Contains(folded, "artifact-chunk-010.tar.gz") {
		t.Fatalf("expected repetitive passing/download spam folded:\n%s", folded)
	}

	// Strictly idempotent on second call.
	if folded2, ch2, lf2 := FoldLongBuildOrTestLog(folded); ch2 || lf2 != 0 || folded2 != folded {
		t.Fatalf("expected FoldLongBuildOrTestLog idempotent: ch2=%v lf2=%d", ch2, lf2)
	}
}

func TestFoldLongBuildOrTestLogSpecialAnchorsAndZeroCounts(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "[INFO] boot stage %02d ready\n", i)
	}
	// Repetitive healthy linter lines with "0 errors, 0 warnings" MUST still fold!
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "[INFO] lint checked module_%02d: 0 errors, 0 warnings\n", i)
	}
	b.WriteString("CRITICAL: deadlock detected in worker pool\n")
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&b, "[DEBUG] heartbeat tick %02d ok\n", i)
	}
	b.WriteString("Process terminated with SEGFAULT (undefined reference to foo_bar)\n")
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&b, "[DEBUG] cleanup step %02d complete\n", i)
	}
	b.WriteString("exit code 139\n")

	folded, changed, linesFolded := FoldLongBuildOrTestLog(b.String())
	if !changed || linesFolded < 20 {
		t.Fatalf("expected fold on special anchors log: changed=%v linesFolded=%d\n%s", changed, linesFolded, folded)
	}
	for _, want := range []string{
		"CRITICAL: deadlock detected in worker pool",
		"SEGFAULT (undefined reference to foo_bar)",
		"exit code 139",
	} {
		if !strings.Contains(folded, want) {
			t.Fatalf("missing anchor %q:\n%s", want, folded)
		}
	}
	if strings.Contains(folded, "module_12: 0 errors") {
		t.Fatalf("expected repetitive 0-error lint lines folded:\n%s", folded)
	}
}

func TestFoldLongBuildOrTestLogRejectsCodeJSONDiffShortAndPreservesXMLTrailer(t *testing.T) {
	// 1) Short log (< 60 lines and < 2500 bytes) -> untouched.
	shortLog := strings.Repeat("--- PASS: TestQuick (0.00s)\n", 20)
	if out, ch, lf := FoldLongBuildOrTestLog(shortLog); ch || lf != 0 || out != shortLog {
		t.Fatalf("short log should not fold: ch=%v lf=%d", ch, lf)
	}

	// 2) Structured JSON -> untouched.
	var j strings.Builder
	j.WriteString("{\n")
	for i := 0; i < 80; i++ {
		comma := ","
		if i == 79 {
			comma = ""
		}
		fmt.Fprintf(&j, "  \"key_%03d\": \"value_payload_%03d_padding_text\"%s\n", i, i, comma)
	}
	j.WriteString("}\n")
	if out, ch, _ := FoldLongBuildOrTestLog(j.String()); ch || out != j.String() {
		t.Fatalf("structured JSON must NOT be folded by FoldLongBuildOrTestLog")
	}

	// 3) Source code with line-number gutters -> untouched.
	codeWithGutter := makeBenchGoSource(6)
	if out, ch, _ := FoldLongBuildOrTestLog(codeWithGutter); ch || out != codeWithGutter {
		t.Fatalf("guttered source code must NOT be folded by FoldLongBuildOrTestLog")
	}

	// 4) Unified git diff -> untouched.
	var diff strings.Builder
	diff.WriteString("diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n@@ -1,80 +1,80 @@\n")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&diff, "+line %03d added payload value in unified git diff\n", i)
	}
	if out, ch, _ := FoldLongBuildOrTestLog(diff.String()); ch || out != diff.String() {
		t.Fatalf("unified git diff must NOT be folded by FoldLongBuildOrTestLog")
	}

	// 5) XML trailer preserved verbatim.
	withTrailer := makeLargeCILogFixture(25, 20) + "\n<system-reminder>\nKeep this reminder verbatim.\n</system-reminder>"
	folded, ch, _ := FoldLongBuildOrTestLog(withTrailer)
	if !ch || !strings.Contains(folded, "<system-reminder>\nKeep this reminder verbatim.\n</system-reminder>") {
		t.Fatalf("expected XML trailer preserved verbatim, ch=%v:\n%s", ch, folded)
	}

	// 6) UTF-8 CJK log remains strictly UTF-8 valid.
	var cjk strings.Builder
	for i := 1; i <= 70; i++ {
		fmt.Fprintf(&cjk, "[INFO] 编译模块_%03d 状态正常 耗时 12ms\n", i)
	}
	cjk.WriteString("ERROR: 模块校验失败 auth.go:99: 签名不匹配\n")
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&cjk, "[INFO] 清理临时缓存_%03d 完成\n", i)
	}
	cjkFolded, cjkCh, _ := FoldLongBuildOrTestLog(cjk.String())
	if !cjkCh || !utf8.ValidString(cjkFolded) || !strings.Contains(cjkFolded, "签名不匹配") {
		t.Fatalf("expected CJK log folded cleanly with valid UTF-8: ch=%v\n%s", cjkCh, cjkFolded)
	}
}

func TestFoldLongBuildOrTestLogRedTeamExceptionsAndZeroBoundary(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "[INFO] runner init step %02d ok\n", i)
	}
	addSpam := func(tag string) {
		for i := 1; i <= 14; i++ {
			fmt.Fprintf(&b, "[INFO] %s shard_%02d passed (0 errors, 0 warnings)\n", tag, i)
		}
	}
	anchors := []string{
		"TypeError: cannot read properties of null",
		"ValueError: invalid literal for int() with base 10",
		"RuntimeError: event loop is closed",
		"SyntaxError: unexpected token in config",
		"java.lang.NullPointerException: missing session header",
		"java.io.IOException: broken pipe on socket",
		"syscall open failed with ENOENT on /etc/missing.conf",
		"EACCES while opening credential cache",
		"connect upstream ECONNREFUSED 127.0.0.1:9090",
		"upstream request ETIMEDOUT after 30s",
		"open /var/run/secret.key: permission denied",
		"subprocess returned non-zero exit status 2",
		"SECURITY: untrusted certificate chain encountered",
		"TODO: rotate expired HMAC signing key",
		"FIXME: handle partial frame read",
		"pod-0: ERROR: readiness probe timed out",
		"worker-0 FAIL: heartbeat missed threshold",
		"v1.0 ERROR: schema checksum mismatch",
		"step 0: FAIL: artifact verification rejected",
	}
	for idx, anchor := range anchors {
		addSpam(fmt.Sprintf("phase_%02d", idx))
		b.WriteString(anchor + "\n")
	}
	addSpam("final")
	b.WriteString("Build finished.\n")

	folded, changed, linesFolded := FoldLongBuildOrTestLog(b.String())
	if !changed || linesFolded < 50 {
		t.Fatalf("expected long log folded: changed=%v linesFolded=%d\n%s", changed, linesFolded, folded)
	}
	for _, want := range anchors {
		if !strings.Contains(folded, want) {
			t.Fatalf("P1-1 REGRESSION: dropped critical diagnostic anchor %q:\n%s", want, folded)
		}
	}
	if strings.Contains(folded, "phase_03 shard_07 passed") {
		t.Fatalf("expected 0-error passing spam still folded cleanly:\n%s", folded)
	}
}

func BenchmarkLogFoldLongBuildOrTest(b *testing.B) {
	raw := makeLargeCILogFixture(120, 120) // ~540 lines
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		folded, ch, lf := FoldLongBuildOrTestLog(raw)
		if !ch || lf < 100 || len(folded) >= len(raw) {
			b.Fatal("expected fold")
		}
	}
}
