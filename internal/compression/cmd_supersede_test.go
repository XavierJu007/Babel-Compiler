package compression

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseShellCommandTargetWhitelistAndSafety(t *testing.T) {
	allowed := []struct {
		cmd  string
		kind string
	}{
		{"go test ./...", CmdKindTest},
		{"go test -race -v ./internal/compression/... -count=1", CmdKindTest},
		{"go test ./... 2>&1", CmdKindTest},
		{"go test ./... 2>&1 | tail -n 80", CmdKindTest},
		{"go test ./... | head -50", CmdKindTest},
		{"pytest tests/test_auth.py -q", CmdKindTest},
		{"python3 -m pytest -k login", CmdKindTest},
		{"vitest run src/", CmdKindTest},
		{"npx vitest run", CmdKindTest},
		{"jest --runInBand", CmdKindTest},
		{"npm test", CmdKindTest},
		{"pnpm test", CmdKindTest},
		{"cargo test --workspace", CmdKindTest},
		{"mvn test -Dtest=AuthTest", CmdKindTest},
		{"gradle test --info", CmdKindTest},
		{"./gradlew test", CmdKindTest},
		{"git status", CmdKindGitStatus},
		{"git status -sb", CmdKindGitStatus},
		{"git -C /repo/app status --porcelain", CmdKindGitStatus},
		{"git diff", CmdKindGitDiff},
		{"git diff --staged babel-go/proxy.go", CmdKindGitDiff},
		{"git --no-pager diff --stat HEAD~1", CmdKindGitDiff},
		{"rg 'foo|bar' internal/", CmdKindSearch},
		{"grep -rn HandleRequest babel-go/", CmdKindSearch},
		{"find internal -name '*.go' -type f", CmdKindSearch},
		{"go vet ./...", CmdKindLint},
		{"golangci-lint run ./...", CmdKindLint},
		{"ruff check src/", CmdKindLint},
		{"eslint src/components/", CmdKindLint},
		{"npx eslint src/", CmdKindLint},
		{"tsc --noEmit", CmdKindLint},
		{"npx tsc --noEmit -p tsconfig.json", CmdKindLint},
		{"biome check web/src", CmdKindLint},
	}

	for _, tc := range allowed {
		tgt, ok := ParseShellCommandTarget(tc.cmd, "")
		if !ok || tgt.Kind != tc.kind || tgt.Key == "" {
			t.Errorf("expected allowed %q -> kind=%q, got ok=%v tgt=%+v", tc.cmd, tc.kind, ok, tgt)
		}
	}

	// Normalization parity: `2>&1` normalizes to same key as bare command;
	// trailing `| head`/`| tail` stays distinct from full run so truncated views never supersede full runs.
	tBare, _ := ParseShellCommandTarget("go test ./...", "")
	tStderr, _ := ParseShellCommandTarget("go test ./... 2>&1", "")
	tTail, _ := ParseShellCommandTarget("go test ./... 2>&1 | tail -n 50", "")
	tTail2, _ := ParseShellCommandTarget("go test ./... | tail -50", "")
	if tBare.Key != tStderr.Key {
		t.Fatalf("expected 2>&1 to normalize to same key: %q vs %q", tBare.Key, tStderr.Key)
	}
	if tBare.Key == tTail.Key {
		t.Fatalf("truncated | tail run must NOT share key with full run: %q", tTail.Key)
	}
	if tTail.Key != tTail2.Key {
		t.Fatalf("equivalent tail flags should share key: %q vs %q", tTail.Key, tTail2.Key)
	}
	// Different cwd must produce different keys.
	tCwdA, _ := ParseShellCommandTarget("git status", "/repo/a")
	tCwdB, _ := ParseShellCommandTarget("git status", "/repo/b")
	if tCwdA.Key == tCwdB.Key {
		t.Fatalf("different cwd must not share key: %q", tCwdA.Key)
	}

	// CRITICAL SAFETY: ALL shell mutation/chaining/redirection/subshell & mutating commands MUST be rejected!
	rejected := []string{
		"",
		"go test ./... && echo done",
		"go test ./... || true",
		"go test ./... ; rm -rf /tmp/x",
		"go test ./... > out.txt",
		"go test ./... >> out.txt",
		"go test ./... 2> err.txt",
		"go test ./... < in.txt",
		"go test ./... | tee out.txt",
		"go test ./... | grep FAIL",
		"go test ./... | head -n 20 | tail -n 5",
		"go test ./... | head -n 20 > out.txt",
		"go test ./... | head -n 20 file.txt",
		"go test $(whoami)",
		`go test "$(rm -rf /)"`,
		"go test `whoami`",
		`go test "` + "`whoami`" + `"`,
		"go test ./... &\nrm -rf /",
		"go test ./...\nrm -rf /",
		"go test -c ./...",
		"go test -o /tmp/t.bin ./...",
		"go test -coverprofile=cov.out ./...",
		"rm -rf /tmp/foo",
		"mv a b",
		"git commit -m 'fix'",
		"git push origin main",
		"git checkout main",
		"git -c core.fsmonitor=evil status",
		"git diff --output=patch.diff",
		"git diff --ext-diff",
		"npm install lodash",
		"curl https://example.com",
		"find . -name '*.tmp' -delete",
		"find . -name '*.go' -exec rm {} ;",
		"find . -execdir sh -c 'id' +",
		"find . -ok rm {} ;",
		"find . -fprint out.txt",
		"rg --pre=cat foo src/",
		"golangci-lint run --fix ./...",
		"ruff check --fix src/",
		"ruff check --unsafe-fixes src/",
		"eslint --fix src/",
		"eslint -o report.json src/",
		"tsc",
		"tsc -b",
		"tsc --noEmit --watch",
		"biome check --write src/",
		"biome check --apply src/",
		"vitest -u",
		"jest --updateSnapshot",
		"mvn clean test",
		"mvn test install",
		"gradle clean test",
		"LD_PRELOAD=/evil.so go test ./...",
	}

	for _, cmd := range rejected {
		if tgt, ok := ParseShellCommandTarget(cmd, ""); ok {
			t.Errorf("SECURITY FAILURE: dangerous/mutating command %q was accepted as %+v", cmd, tgt)
		}
	}
}

func TestParseShellCommandArgsAndDedicatedSearch(t *testing.T) {
	// local_shell_call argv unwrapping: bash -lc / sh -c / direct exec
	tgt, ok := ParseShellCommandArgs([]string{"bash", "-lc", "go test ./internal/compression/... 2>&1"}, "/work")
	if !ok || tgt.Kind != CmdKindTest {
		t.Fatalf("expected bash -lc go test parsed, got ok=%v tgt=%+v", ok, tgt)
	}
	tgtDirect, ok2 := ParseShellCommandArgs([]string{"go", "test", "./internal/compression/..."}, "/work")
	if !ok2 || tgtDirect.Key != tgt.Key {
		t.Fatalf("expected direct argv key parity: %+v vs %+v", tgtDirect, tgt)
	}
	// Dangerous wrapped shell command MUST still be rejected.
	if _, okBad := ParseShellCommandArgs([]string{"bash", "-lc", "go test ./... && git push"}, "/work"); okBad {
		t.Fatalf("expected chained command inside bash -lc rejected")
	}
	if _, okBad2 := ParseShellCommandArgs([]string{"bash", "-c", "rm -rf /tmp/foo"}, ""); okBad2 {
		t.Fatalf("expected rm inside bash -c rejected")
	}

	// Dedicated search tools (Grep / grep_search / Glob / find_by_name)
	s1, okS1 := ParseDedicatedSearchTarget("Grep", map[string]any{"pattern": "handleProxy", "path": "./babel-go"})
	s2, okS2 := ParseDedicatedSearchTarget("grep", map[string]any{"path": "babel-go", "pattern": "handleProxy"})
	s3, okS3 := ParseDedicatedSearchTarget("Grep", map[string]any{"pattern": "otherSymbol", "path": "babel-go"})
	if !okS1 || !okS2 || !okS3 {
		t.Fatalf("expected dedicated grep tools parsed: %v %v %v", okS1, okS2, okS3)
	}
	if s1.Kind != CmdKindSearch || s1.Key != s2.Key {
		t.Fatalf("expected identical normalized search key: %q vs %q", s1.Key, s2.Key)
	}
	if s1.Key == s3.Key {
		t.Fatalf("different search patterns must have different keys")
	}
	g1, okG1 := ParseDedicatedSearchTarget("mcp__fs__find_by_name", map[string]any{"Pattern": "*.go", "SearchDirectory": "internal"})
	if !okG1 || g1.Kind != CmdKindSearch {
		t.Fatalf("expected MCP find_by_name parsed, got ok=%v tgt=%+v", okG1, g1)
	}
	if _, okEmpty := ParseDedicatedSearchTarget("grep_search", map[string]any{}); okEmpty {
		t.Fatalf("empty search args must be rejected")
	}
	if _, okWrite := ParseDedicatedSearchTarget("write_file", map[string]any{"path": "a.go"}); okWrite {
		t.Fatalf("non-search tool must be rejected")
	}
}

func makeVerboseGoTestFailure(testName string, passCount int) string {
	var b strings.Builder
	for i := 1; i <= passCount; i++ {
		fmt.Fprintf(&b, "=== RUN   TestHelper_%03d\n--- PASS: TestHelper_%03d (0.00s)\n", i, i)
	}
	fmt.Fprintf(&b, "=== RUN   %s\n", testName)
	fmt.Fprintf(&b, "    handler_test.go:88: expected status 200, got 503 for upstream check\n")
	fmt.Fprintf(&b, "--- FAIL: %s (0.02s)\n", testName)
	b.WriteString("FAIL\tgithub.com/acme/svc/router\t0.412s\n")
	return b.String()
}

func TestResolveCommandSupersedesEpochVsAggressive(t *testing.T) {
	tgt, ok := ParseShellCommandTarget("go test ./...", "")
	if !ok {
		t.Fatal("failed to parse go test")
	}
	oldOut1 := makeVerboseGoTestFailure("TestFoo", 25)
	oldOut2 := makeVerboseGoTestFailure("TestBar", 25)
	newPass := "ok  \tgithub.com/acme/svc/router\t0.180s\n"

	// 1) Epoch mode: ONLY supersedes within the SAME committed epoch!
	// Epoch 1 has turn 1 (oldOut1) and turn 3 (oldOut2).
	// Epoch 2 has turn 5 (oldOut1) and turn 8 (newPass, keep_recent / epoch 0).
	turns := []CommandTurn{
		{Text: oldOut1, Target: tgt, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: oldOut2, Target: tgt, TurnIndex: 3, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: oldOut1, Target: tgt, TurnIndex: 5, SlotGroup: 3, Mutable: true, Epoch: 2},
		{Text: newPass, Target: tgt, TurnIndex: 8, SlotGroup: 4, Mutable: false, Epoch: 0}, // keep_recent
	}

	epRes := ResolveCommandSupersedes(turns, true)
	// Turn 1 (idx 0) MUST fold pointing to Turn 3 (same epoch 1), preserving FAIL TestFoo!
	rw0, ok0 := epRes.Rewritten[0]
	if !ok0 {
		t.Fatalf("epoch mode: expected idx 0 superseded by same-epoch idx 1")
	}
	for _, want := range []string{
		"[Babel 过期命令输出已折叠：go test ./... 已被较新 turn=3 重新执行",
		"旧输出摘要：",
		"FAIL TestFoo",
		"字节 /",
		"行）]",
	} {
		if !strings.Contains(rw0, want) {
			t.Fatalf("epoch mode stub missing %q:\n%s", want, rw0)
		}
	}
	// Turn 3 (idx 1, newest in Epoch 1) MUST NOT be superseded by Epoch 2 (idx 2) or keep_recent (idx 3)!
	if _, mutated := epRes.Rewritten[1]; mutated {
		t.Fatalf("CACHE INVARIANT VIOLATION: epoch 1 turn 3 was retroactively mutated by later epoch!")
	}
	// Turn 5 (idx 2, sole run in Epoch 2) MUST NOT be superseded by uncommitted keep_recent turn 8 (idx 3)!
	if _, mutated := epRes.Rewritten[2]; mutated {
		t.Fatalf("CACHE INVARIANT VIOLATION: epoch 2 turn 5 was mutated using uncommitted keep_recent turn!")
	}

	// 2) Aggressive mode: walks newest -> oldest across ALL turns INCLUDING protected keep_recent anchor (idx 3)!
	aggRes := ResolveCommandSupersedes(turns, false)
	for _, idx := range []int{0, 1, 2} {
		rw, okIdx := aggRes.Rewritten[idx]
		if !okIdx {
			t.Fatalf("aggressive mode: expected older turn idx=%d superseded by keep_recent turn=8", idx)
		}
		if !strings.Contains(rw, "已被较新 turn=8 重新执行") {
			t.Fatalf("aggressive mode: expected idx=%d stub to point to turn=8, got:\n%s", idx, rw)
		}
	}
	if _, mutated := aggRes.Rewritten[3]; mutated {
		t.Fatalf("aggressive mode must never mutate keep_recent anchor idx=3")
	}
}

func TestResolveCommandSupersedesGuardsAndXMLTrailer(t *testing.T) {
	diffTgt, _ := ParseShellCommandTarget("git diff", "")
	var diffBody strings.Builder
	diffBody.WriteString("diff --git a/pkg/auth.go b/pkg/auth.go\n--- a/pkg/auth.go\n+++ b/pkg/auth.go\n@@ -1,5 +1,5 @@\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&diffBody, "+line %d of substantial git diff output payload\n", i)
	}
	diffWithTrailer := diffBody.String() + "\n<system-reminder>\nKeep reminder verbatim.\n</system-reminder>"

	// Empty newer git diff (clean working tree) legitimately supersedes earlier verbose git diff!
	turns := []CommandTurn{
		{Text: diffWithTrailer, Target: diffTgt, TurnIndex: 2, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: "", Target: diffTgt, TurnIndex: 4, SlotGroup: 2, Mutable: true, Epoch: 1},
	}
	res := ResolveCommandSupersedes(turns, true)
	rw, ok := res.Rewritten[0]
	if !ok {
		t.Fatalf("expected older git diff superseded by newer clean git diff")
	}
	if !strings.Contains(rw, "pkg/auth.go") || !strings.Contains(rw, "<system-reminder>\nKeep reminder verbatim.\n</system-reminder>") {
		t.Fatalf("expected file summary + preserved XML trailer in stub:\n%s", rw)
	}

	// <tool_use_error> newer output must NEVER supersede an earlier valid output!
	errTurns := []CommandTurn{
		{Text: diffBody.String(), Target: diffTgt, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: "<tool_use_error>command rejected by user</tool_use_error>", Target: diffTgt, TurnIndex: 4, SlotGroup: 2, Mutable: false},
	}
	if errRes := ResolveCommandSupersedes(errTurns, false); len(errRes.Rewritten) != 0 {
		t.Fatalf("tool_use_error must never supersede earlier output: %+v", errRes.Rewritten)
	}

	// ProtectedAnchor must never be folded.
	protTurns := []CommandTurn{
		{Text: diffBody.String(), Target: diffTgt, TurnIndex: 2, SlotGroup: 1, Mutable: true, ProtectedAnchor: true},
		{Text: "diff --git a/x.go b/x.go\n+ok\n", Target: diffTgt, TurnIndex: 4, SlotGroup: 2, Mutable: false},
	}
	if protRes := ResolveCommandSupersedes(protTurns, false); len(protRes.Rewritten) != 0 {
		t.Fatalf("ProtectedAnchor must never be folded: %+v", protRes.Rewritten)
	}

	// Same turn + same slotGroup (e.g. stdout + stderr of one shell call) must never supersede each other.
	sameSlotTurns := []CommandTurn{
		{Text: diffBody.String(), Target: diffTgt, TurnIndex: 2, SlotGroup: 1, Mutable: true},
		{Text: "warning: trailing whitespace\n", Target: diffTgt, TurnIndex: 2, SlotGroup: 1, Mutable: true},
	}
	if sameRes := ResolveCommandSupersedes(sameSlotTurns, false); len(sameRes.Rewritten) != 0 {
		t.Fatalf("same turn/slotGroup must never supersede itself: %+v", sameRes.Rewritten)
	}
}

func BenchmarkResolveCommandSupersedes(b *testing.B) {
	tgtTest, _ := ParseShellCommandTarget("go test ./... 2>&1 | tail -n 100", "/workspace/app")
	tgtDiff, _ := ParseShellCommandTarget("git diff", "/workspace/app")
	failOut := makeVerboseGoTestFailure("TestCriticalFlow", 40)
	passOut := "ok  \tgithub.com/acme/svc/router\t0.140s\n"
	turns := make([]CommandTurn, 0, 16)
	for i := 1; i <= 14; i++ {
		if i%2 == 1 {
			turns = append(turns, CommandTurn{
				Text:      failOut,
				Target:    tgtTest,
				TurnIndex: i,
				SlotGroup: i,
				Mutable:   true,
				Epoch:     (i-1)/4 + 1,
			})
		} else {
			turns = append(turns, CommandTurn{
				Text:      failOut,
				Target:    tgtDiff,
				TurnIndex: i,
				SlotGroup: i,
				Mutable:   true,
				Epoch:     (i-1)/4 + 1,
			})
		}
	}
	turns = append(turns,
		CommandTurn{Text: passOut, Target: tgtTest, TurnIndex: 15, SlotGroup: 15, Mutable: false, Epoch: 0},
		CommandTurn{Text: "", Target: tgtDiff, TurnIndex: 16, SlotGroup: 16, Mutable: false, Epoch: 0},
	)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := ResolveCommandSupersedes(turns, false)
		if len(res.Rewritten) == 0 {
			b.Fatal("expected superseded rewrites")
		}
	}
}

func TestParseShellCommandTargetRedTeamP1FlagHardening(t *testing.T) {
	rejected := []string{
		// go test mutating/exec double-dash, =val, test.* prefix, and -mod forms.
		"go test -c=true ./...",
		"go test --c ./...",
		"go test --c=true ./...",
		"go test --o=out.bin ./...",
		"go test --o out.bin ./...",
		"go test --coverprofile=cov.out ./...",
		"go test --coverprofile cov.out ./...",
		"go test -test.coverprofile=cov.out ./...",
		"go test --cpuprofile=cpu.out ./...",
		"go test --memprofile=mem.out ./...",
		"go test --blockprofile=block.out ./...",
		"go test --mutexprofile=mutex.out ./...",
		"go test --trace=trace.out ./...",
		"go test --outputdir=/tmp ./...",
		"go test -exec 'rm -rf /tmp/x' ./...",
		"go test --exec=sh ./...",
		"go test -toolexec /bin/sh ./...",
		"go test --toolexec=/bin/sh ./...",
		"go test -mod=mod ./...",
		"go test --mod=mod ./...",
		"go test -mod mod ./...",
		"go test -mod=vendor ./...",
		"go test --mod vendor ./...",
		// go vet mutating/exec flags.
		"go vet -mod=mod ./...",
		"go vet --mod=mod ./...",
		"go vet -mod mod ./...",
		"go vet -mod=vendor ./...",
		"go vet -vettool=/tmp/evil ./...",
		"go vet --vettool /tmp/evil ./...",
		"go vet -toolexec=/bin/sh ./...",
		// tsc --noEmit false / override variants.
		"tsc --noEmit false",
		"tsc --noEmit=false",
		"tsc --noEmit=FALSE",
		"tsc --noEmit --noEmit=false",
		"tsc --noEmit=false --noEmit",
		"tsc --noEmit --noEmit false",
		"tsc --noEmit false --noEmit",
		"npx tsc --noEmit false",
		"pnpm tsc --noEmit=false",
	}
	for _, cmd := range rejected {
		if tgt, ok := ParseShellCommandTarget(cmd, ""); ok {
			t.Errorf("SECURITY FAILURE (P1-6): mutating command %q was accepted as %+v", cmd, tgt)
		}
	}

	allowed := []struct {
		cmd  string
		kind string
	}{
		{"go test -mod=readonly ./...", CmdKindTest},
		{"go test --mod readonly -cover ./...", CmdKindTest},
		{"go vet -mod=readonly ./...", CmdKindLint},
		{"tsc --noEmit", CmdKindLint},
		{"tsc --noEmit true", CmdKindLint},
		{"tsc --noEmit=true -p tsconfig.json", CmdKindLint},
	}
	for _, tc := range allowed {
		tgt, ok := ParseShellCommandTarget(tc.cmd, "")
		if !ok || tgt.Kind != tc.kind {
			t.Errorf("expected read-only command %q to remain allowed as %q, got ok=%v tgt=%+v", tc.cmd, tc.kind, ok, tgt)
		}
	}
}
