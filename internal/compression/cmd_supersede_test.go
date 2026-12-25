package compression

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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

func makeSampleDirListing(prefix string, entries int) string {
	var b strings.Builder
	b.WriteString(prefix + "\n")
	for i := 1; i <= entries; i++ {
		fmt.Fprintf(&b, "├── %s/module_%03d/handler_%03d.go\n", prefix, i, i)
	}
	fmt.Fprintf(&b, "└── %s/main.go\n", prefix)
	fmt.Fprintf(&b, "\n%d directories, %d files\n", entries, entries+1)
	return b.String()
}

func makeMultiFileGitDiff(files []string, hunksPerFile int) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n", f, f)
		b.WriteString("index 1111111..2222222 100644\n")
		fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", f, f)
		for h := 1; h <= hunksPerFile; h++ {
			fmt.Fprintf(&b, "@@ -%d,6 +%d,10 @@ func hunk%d() {\n", h*20, h*20, h)
			for j := 0; j < 8; j++ {
				fmt.Fprintf(&b, "+    val_%d_%d := computeDiffPayload(%q, %d)\n", h, j, f, j)
			}
		}
	}
	return b.String()
}

func TestParseDirListCommandsAndMutatingSafety(t *testing.T) {
	allowedDirList := []struct {
		cmd       string
		recursive bool
	}{
		{"tree", true},
		{"tree src", true},
		{"tree -L 2 internal", true},
		{"find src", true},
		{"find . -maxdepth 3", true},
		{"find internal -type f", true},
		{"ls -R src", true},
		{"ls -laR src", true},
		{"ls -la src", false},
		{"rg --files", true},
		{"rg --files internal", true},
		{"fd", true},
		{"fd . internal", true},
	}
	for _, tc := range allowedDirList {
		tgt, ok := ParseShellCommandTarget(tc.cmd, "/repo")
		if !ok || tgt.Kind != CmdKindDirList || tgt.Recursive != tc.recursive {
			t.Errorf("expected dir_list %q (rec=%v), got ok=%v tgt=%+v", tc.cmd, tc.recursive, ok, tgt)
		}
	}

	// MCP dedicated directory listing tools
	m1, okM1 := ParseDedicatedDirListTarget("mcp__fs__list_directory", map[string]any{"path": "internal/compression"})
	if !okM1 || m1.Kind != CmdKindDirList || m1.Recursive {
		t.Fatalf("expected list_directory parsed as non-recursive dir_list, got ok=%v tgt=%+v", okM1, m1)
	}
	m2, okM2 := ParseDedicatedDirListTarget("list_dir", map[string]any{})
	if !okM2 || m2.Kind != CmdKindDirList || m2.Root != "." {
		t.Fatalf("expected empty-arg list_dir defaulted to '.', got ok=%v tgt=%+v", okM2, m2)
	}
	m3, okM3 := ParseDedicatedDirListTarget("mcp__fs__directory_tree", map[string]any{"path": "internal"})
	if !okM3 || m3.Kind != CmdKindDirList || !m3.Recursive {
		t.Fatalf("expected directory_tree parsed as recursive dir_list, got ok=%v tgt=%+v", okM3, m3)
	}

	// Safety: mutating commands MUST NEVER be accepted!
	mutating := []string{
		"git apply fix.patch",
		"git commit -m 'msg'",
		"rm -rf build/",
		"mv src/a.go src/b.go",
		"cp src/a.go src/b.go",
		"find . -delete",
		"find src -exec rm {} ;",
		"fd -x rm",
		"fd --exec=sh",
		"fd -X rm",
		"fd --exec-batch rm",
		"tree -o listing.txt src",
		"tree --output=listing.txt src",
	}
	for _, bad := range mutating {
		if tgt, ok := ParseShellCommandTarget(bad, "/repo"); ok {
			t.Errorf("SECURITY FAILURE: mutating command %q accepted as %+v", bad, tgt)
		}
	}
}

func TestResolveCommandSupersedesDirectoryListingsAndOverlapSafety(t *testing.T) {
	tLsSub, _ := ParseShellCommandTarget("ls src/sub", "/repo")
	tLsLongSub, _ := ParseShellCommandTarget("ls -la src/sub", "/repo")
	tTreeRoot, _ := ParseShellCommandTarget("tree src", "/repo")
	tFlatRoot, _ := ParseShellCommandTarget("ls -la src", "/repo")
	tTruncTree, _ := ParseShellCommandTarget("tree src | head -n 20", "/repo")
	tOtherCwd, _ := ParseShellCommandTarget("tree src", "/other-repo")

	oldSubOut := makeSampleDirListing("src/sub", 22) + "\n<system-reminder>\nKeep me.\n</system-reminder>"
	newRootOut := makeSampleDirListing("src", 30)

	// 1) Recursive parent `tree src` supersedes older child `ls src/sub` (matching hidden/long parity) cleanly!
	turns := []CommandTurn{
		{Text: oldSubOut, Target: tLsSub, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: newRootOut, Target: tTreeRoot, TurnIndex: 3, SlotGroup: 2, Mutable: true, Epoch: 1},
	}
	res := ResolveCommandSupersedes(turns, true)
	rw0, ok := res.Rewritten[0]
	if !ok {
		t.Fatalf("expected child dir listing superseded by same-epoch parent tree")
	}
	if !strings.Contains(rw0, "[superseded directory listing: src/sub, ") ||
		!strings.Contains(rw0, "entries — see latest turn]") ||
		!strings.Contains(rw0, "<system-reminder>\nKeep me.\n</system-reminder>") {
		t.Fatalf("unexpected dir_list superseded stub:\n%s", rw0)
	}
	// Idempotent on second run!
	turns2 := []CommandTurn{
		{Text: rw0, Target: tLsSub, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		turns[1],
	}
	if res2 := ResolveCommandSupersedes(turns2, true); len(res2.Rewritten) != 0 {
		t.Fatalf("expected dir_list supersession idempotent, got %v", res2.Rewritten)
	}

	// 1b) Safety: `tree src` (without `-a`, non-long) MUST NOT supersede `ls -la src/sub`!
	treeOverLsLong := []CommandTurn{
		{Text: oldSubOut, Target: tLsLongSub, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: newRootOut, Target: tTreeRoot, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(treeOverLsLong, false); len(r.Rewritten) != 0 {
		t.Fatalf("non-hidden short tree must NOT supersede ls -la: %+v", r.Rewritten)
	}

	// 2) Safety: flat `ls -la src` MUST NOT supersede recursive `tree src`!
	flatOverRec := []CommandTurn{
		{Text: newRootOut, Target: tTreeRoot, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: oldSubOut, Target: tFlatRoot, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(flatOverRec, false); len(r.Rewritten) != 0 {
		t.Fatalf("flat ls must NOT supersede recursive tree: %+v", r.Rewritten)
	}

	// 3) Safety: truncated `tree src | head -n 20` MUST NOT supersede full `tree src`!
	truncOverFull := []CommandTurn{
		{Text: newRootOut, Target: tTreeRoot, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: oldSubOut, Target: tTruncTree, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(truncOverFull, false); len(r.Rewritten) != 0 {
		t.Fatalf("truncated | head tree must NOT supersede full tree: %+v", r.Rewritten)
	}

	// 4) Safety: different cwd MUST NOT supersede!
	diffCwd := []CommandTurn{
		{Text: newRootOut, Target: tTreeRoot, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: newRootOut, Target: tOtherCwd, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(diffCwd, false); len(r.Rewritten) != 0 {
		t.Fatalf("different cwd dir listings must NOT supersede each other: %+v", r.Rewritten)
	}
}

func TestResolveCommandSupersedesOverlappingGitDiffPerFileHunks(t *testing.T) {
	tDiffAll, _ := ParseShellCommandTarget("git diff", "/repo")
	tDiffAuth, _ := ParseShellCommandTarget("git diff pkg/auth.go", "/repo")
	tDiffStaged, _ := ParseShellCommandTarget("git diff --staged", "/repo")
	tDiffOtherRepo, _ := ParseShellCommandTarget("git diff", "/other-repo")

	oldDiff := makeMultiFileGitDiff([]string{"pkg/auth.go", "pkg/router.go"}, 2) + "\n<system-reminder>\nKeep diff reminder.\n</system-reminder>"
	newDiff := makeMultiFileGitDiff([]string{"pkg/auth.go", "pkg/metrics.go"}, 1)

	// 1) Newer `git diff pkg/auth.go` folds ONLY pkg/auth.go in older `git diff`, keeping pkg/router.go verbatim!
	turns := []CommandTurn{
		{Text: oldDiff, Target: tDiffAll, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: newDiff, Target: tDiffAuth, TurnIndex: 3, SlotGroup: 2, Mutable: true, Epoch: 1},
	}
	res := ResolveCommandSupersedes(turns, true)
	rw0, ok := res.Rewritten[0]
	if !ok {
		t.Fatalf("expected overlapping git diff file hunk folded in epoch mode")
	}
	if !strings.Contains(rw0, "[superseded git diff for pkg/auth.go: 2 hunks / ") ||
		!strings.Contains(rw0, "lines — updated in later turn]") {
		t.Fatalf("missing expected per-file git diff fold stub:\n%s", rw0)
	}
	if !strings.Contains(rw0, "diff --git a/pkg/router.go b/pkg/router.go") ||
		!strings.Contains(rw0, `computeDiffPayload("pkg/router.go", 7)`) {
		t.Fatalf("non-overlapping file pkg/router.go must be preserved verbatim:\n%s", rw0)
	}
	if strings.Contains(rw0, `computeDiffPayload("pkg/auth.go"`) {
		t.Fatalf("superseded pkg/auth.go hunk lines should have been folded:\n%s", rw0)
	}
	if !strings.Contains(rw0, "<system-reminder>\nKeep diff reminder.\n</system-reminder>") {
		t.Fatalf("XML trailer must be preserved verbatim:\n%s", rw0)
	}

	// Idempotent on second run!
	turnsAgain := []CommandTurn{
		{Text: rw0, Target: tDiffAll, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		turns[1],
	}
	if res2 := ResolveCommandSupersedes(turnsAgain, true); len(res2.Rewritten) != 0 {
		t.Fatalf("expected overlapping git diff folding idempotent, got:\n%v", res2.Rewritten)
	}

	// 2) Safety: --staged diff MUST NOT fold unstaged diff!
	stagedTurns := []CommandTurn{
		{Text: oldDiff, Target: tDiffAll, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: newDiff, Target: tDiffStaged, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(stagedTurns, false); len(r.Rewritten) != 0 {
		t.Fatalf("staged git diff must NOT fold unstaged git diff: %+v", r.Rewritten)
	}

	// 3) Safety: different repo cwd MUST NOT fold!
	otherRepoTurns := []CommandTurn{
		{Text: oldDiff, Target: tDiffAll, TurnIndex: 1, SlotGroup: 1, Mutable: true},
		{Text: newDiff, Target: tDiffOtherRepo, TurnIndex: 2, SlotGroup: 2, Mutable: false},
	}
	if r := ResolveCommandSupersedes(otherRepoTurns, false); len(r.Rewritten) != 0 {
		t.Fatalf("different repo cwd git diff must NOT fold: %+v", r.Rewritten)
	}

	// 4) Epoch cache safety: Epoch 1 diff MUST NOT be mutated by Epoch 2 diff!
	crossEpoch := []CommandTurn{
		{Text: oldDiff, Target: tDiffAll, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: newDiff, Target: tDiffAuth, TurnIndex: 5, SlotGroup: 2, Mutable: true, Epoch: 2},
	}
	if r := ResolveCommandSupersedes(crossEpoch, true); len(r.Rewritten) != 0 {
		t.Fatalf("CACHE INVARIANT VIOLATION: Epoch 1 git diff mutated by Epoch 2: %+v", r.Rewritten)
	}
}

func BenchmarkResolveCommandSupersedesDirListAndGitDiff(b *testing.B) {
	tLs, _ := ParseShellCommandTarget("ls src/sub", "/repo")
	tTree, _ := ParseShellCommandTarget("tree src", "/repo")
	tDiff1, _ := ParseShellCommandTarget("git diff", "/repo")
	tDiff2, _ := ParseShellCommandTarget("git diff pkg/auth.go", "/repo")
	dirOut := makeSampleDirListing("src/sub", 60)
	treeOut := makeSampleDirListing("src", 80)
	diff1 := makeMultiFileGitDiff([]string{"pkg/auth.go", "pkg/router.go", "pkg/store.go"}, 3)
	diff2 := makeMultiFileGitDiff([]string{"pkg/auth.go", "pkg/store.go"}, 2)
	turns := []CommandTurn{
		{Text: dirOut, Target: tLs, TurnIndex: 1, SlotGroup: 1, Mutable: true, Epoch: 1},
		{Text: diff1, Target: tDiff1, TurnIndex: 2, SlotGroup: 2, Mutable: true, Epoch: 1},
		{Text: treeOut, Target: tTree, TurnIndex: 3, SlotGroup: 3, Mutable: false, Epoch: 0},
		{Text: diff2, Target: tDiff2, TurnIndex: 4, SlotGroup: 4, Mutable: false, Epoch: 0},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := ResolveCommandSupersedes(turns, false)
		if len(res.Rewritten) != 2 {
			b.Fatalf("expected 2 folds, got %d", len(res.Rewritten))
		}
	}
}

func TestSplitCmdXMLTrailerLinearAdversarialAndMultiBlock(t *testing.T) {
	// P0-3 adversarial 20k-line <system-reminder> + trailing non-XML line MUST execute in <5ms!
	adv1 := strings.Repeat("<system-reminder>\n", 20000) + "trailing non-xml line\n"
	start := time.Now()
	body1, tr1 := splitCmdXMLTrailer(adv1)
	elapsed1 := time.Since(start)
	if tr1 != "" || body1 != adv1 {
		t.Fatalf("expected no trailer stripped on non-XML tail, got trailer len=%d", len(tr1))
	}
	if elapsed1 > 5*time.Millisecond {
		t.Fatalf("P0-3 REGRESSION: 20k-line adversarial <system-reminder> took %v (want <5ms)", elapsed1)
	}

	// Adversarial variant ending with ']' (passes fast suffix check but no backref prefix).
	adv2 := strings.Repeat("<system-reminder>a</system-reminder>\n", 20000) + "]\n"
	start2 := time.Now()
	body2, tr2 := splitCmdXMLTrailer(adv2)
	elapsed2 := time.Since(start2)
	if tr2 != "" || body2 != adv2 {
		t.Fatalf("expected no trailer stripped on lone ']' tail, got trailer len=%d", len(tr2))
	}
	if elapsed2 > 5*time.Millisecond {
		t.Fatalf("P0-3 REGRESSION: 20k-line adversarial ']' tail took %v (want <5ms)", elapsed2)
	}

	// Valid multi-block XML trailer stripped accurately.
	valid := "ok  \tpkg/a\t0.1s\n<system-reminder>\nr1\n</system-reminder>\n<environment_context>\ne1\n</environment_context>\n"
	vb, vt := splitCmdXMLTrailer(valid)
	if vb != "ok  \tpkg/a\t0.1s" || !strings.HasPrefix(vt, "<system-reminder>") || !strings.HasSuffix(vt, "</environment_context>") {
		t.Fatalf("unexpected multi-block XML split: body=%q trailer=%q", vb, vt)
	}
}

func TestCmdSupersedeRedTeamP1HardeningAndUTF8Display(t *testing.T) {
	// 1) Bundled/attached mutating short flags on fd & tree MUST be strictly rejected!
	bundledMutating := []string{
		"fd -Hx rm {}",
		"fd -xrm",
		"fd -IHX rm {}",
		"fd -Xrm",
		"fd -d 2 -Hx echo",
		"tree -ao out.txt src",
		"tree -oout.txt src",
		"tree -aLo 2 out.txt",
		"tree --output out.txt src",
	}
	for _, cmd := range bundledMutating {
		if tgt, ok := ParseShellCommandTarget(cmd, "/repo"); ok {
			t.Errorf("SECURITY FAILURE: bundled mutating command %q accepted as %+v", cmd, tgt)
		}
	}

	// 2) Repeated -C paths on git diff compose properly instead of overwriting.
	tComp1, ok1 := ParseShellCommandTarget("git -C a -C b diff", "/work")
	tComp2, ok2 := ParseShellCommandTarget("git -C /abs -C sub diff", "/work")
	if !ok1 || tComp1.Root != "/work/a/b" {
		t.Fatalf("expected repeated -C composed to /work/a/b, got ok=%v tgt=%+v", ok1, tComp1)
	}
	if !ok2 || tComp2.Root != "/abs/sub" {
		t.Fatalf("expected absolute -C + relative -C composed to /abs/sub, got ok=%v tgt=%+v", ok2, tComp2)
	}

	// 3) Non-plain git diff (revs/ranges/--no-index/-R/-U/MCP base+head) MUST NOT overlap plain working-tree git diff!
	tPlainDiff, _ := ParseShellCommandTarget("git diff", "/repo")
	oldDiff := makeMultiFileGitDiff([]string{"pkg/auth.go", "pkg/router.go"}, 2)
	newDiff := makeMultiFileGitDiff([]string{"pkg/auth.go"}, 1)

	nonPlainDiffCmds := []string{
		"git diff main..feature -- pkg/auth.go",
		"git diff HEAD~3 HEAD~2 -- pkg/auth.go",
		"git diff HEAD -- pkg/auth.go",
		"git diff main",
		"git diff origin/main",
		"git diff --no-index pkg/auth.go pkg/router.go",
		"git diff -R pkg/auth.go",
		"git diff -U10 pkg/auth.go",
		"git diff --unified=10 pkg/auth.go",
		"git diff -w pkg/auth.go",
	}
	for _, cmd := range nonPlainDiffCmds {
		tgt, ok := ParseShellCommandTarget(cmd, "/repo")
		if !ok {
			t.Fatalf("expected read-only git diff %q still parsed for exact-key match", cmd)
		}
		if tgt.Root != "" {
			t.Errorf("non-plain git diff %q MUST have empty Root to disable partial overlap, got %q", cmd, tgt.Root)
		}
		turns := []CommandTurn{
			{Text: oldDiff, Target: tPlainDiff, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: newDiff, Target: tgt, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		if r := ResolveCommandSupersedes(turns, false); len(r.Rewritten) != 0 {
			t.Errorf("non-plain %q falsely folded plain working-tree git diff: %+v", cmd, r.Rewritten)
		}
	}

	// MCP git_diff with base/head/commit/rev/ref MUST NOT overlap plain working-tree git diff!
	for _, args := range []map[string]any{
		{"base": "main", "head": "feature"},
		{"commit": "abc1234"},
		{"rev": "HEAD~1"},
		{"ref": "v1.0.0"},
	} {
		mcpDiff, ok := ParseDedicatedGitDiffTarget("mcp__git__git_diff", args)
		if !ok || mcpDiff.Root != "" {
			t.Fatalf("expected rev-scoped MCP git_diff %v to have empty Root, got ok=%v tgt=%+v", args, ok, mcpDiff)
		}
		turns := []CommandTurn{
			{Text: oldDiff, Target: tPlainDiff, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: newDiff, Target: mcpDiff, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		if r := ResolveCommandSupersedes(turns, false); len(r.Rewritten) != 0 {
			t.Errorf("rev-scoped MCP git_diff %v falsely folded plain working-tree diff: %+v", args, r.Rewritten)
		}
	}

	// 4) maxdepth <= 0 MUST NOT act as unlimited recursive overlap!
	dirOut := makeSampleDirListing("src", 30)
	tTreeSrc, _ := ParseShellCommandTarget("tree src", "/repo")
	tFindSrc, _ := ParseShellCommandTarget("find src", "/repo")
	zeroDepthCmds := []string{
		"find src -maxdepth 0",
		"find src -maxdepth -1",
		"rg --files --max-depth 0 src",
		"rg --files --max-depth=0 src",
		"fd -d 0 . src",
		"fd -d0 . src",
		"fd --max-depth=0 . src",
		"tree -L 0 src",
	}
	for _, cmd := range zeroDepthCmds {
		tgt, ok := ParseShellCommandTarget(cmd, "/repo")
		if ok && tgt.Kind == CmdKindDirList && tgt.Root != "" {
			t.Errorf("maxdepth<=0 command %q must NOT have non-empty dir overlap Root: %+v", cmd, tgt)
		}
		turns := []CommandTurn{
			{Text: dirOut, Target: tTreeSrc, TurnIndex: 1, SlotGroup: 1, Mutable: true},
			{Text: dirOut, Target: tgt, TurnIndex: 2, SlotGroup: 2, Mutable: false},
		}
		if r := ResolveCommandSupersedes(turns, false); len(r.Rewritten) != 0 {
			t.Errorf("maxdepth<=0 command %q falsely superseded tree src: %+v", cmd, r.Rewritten)
		}
	}

	// 5) Filter/root-shifting flags clear Root (exact-key only); TypeFilter / IncludeHidden / LongFormat parity!
	filterClearRootCmds := []string{
		"tree -P '*.go' src",
		"tree -I node_modules src",
		"ls -d src",
		"ls --ignore '*.log' src",
		"ls -I '*.log' src",
		"fd --base-directory /other",
		"fd --search-path src",
	}
	for _, cmd := range filterClearRootCmds {
		tgt, ok := ParseShellCommandTarget(cmd, "/repo")
		if !ok || tgt.Root != "" {
			t.Errorf("filtered/root-shifted %q must clear Root for exact-key only, got ok=%v tgt=%+v", cmd, ok, tgt)
		}
	}
	mcpFiltered, okMF := ParseDedicatedDirListTarget("list_dir", map[string]any{"path": "src", "pattern": "*.go"})
	if !okMF || mcpFiltered.Root != "" {
		t.Fatalf("filtered MCP list_dir must clear Root, got ok=%v tgt=%+v", okMF, mcpFiltered)
	}

	tRGFiles, _ := ParseShellCommandTarget("rg --files src", "/repo")
	if tRGFiles.TypeFilter != "f" {
		t.Fatalf("expected rg --files TypeFilter='f', got %+v", tRGFiles)
	}
	tTreeD, _ := ParseShellCommandTarget("tree -d src", "/repo")
	if tTreeD.TypeFilter != "d" {
		t.Fatalf("expected tree -d TypeFilter='d', got %+v", tTreeD)
	}
	tFindDirs, _ := ParseShellCommandTarget("find src -type d", "/repo")
	tLsShort, _ := ParseShellCommandTarget("ls src", "/repo")
	tLsLA, _ := ParseShellCommandTarget("ls -la src", "/repo")
	tTreeHidden, _ := ParseShellCommandTarget("tree -a src", "/repo")
	tLsLARec, _ := ParseShellCommandTarget("ls -laR src", "/repo")
	tLsLASub, _ := ParseShellCommandTarget("ls -la src/sub", "/repo")

	mustNotSupersede := []struct {
		name  string
		older CommandTarget
		newer CommandTarget
	}{
		{"tree without -a over find", tFindSrc, tTreeSrc},
		{"ls short over ls -la", tLsLA, tLsShort},
		{"rg --files over find -type d", tFindDirs, tRGFiles},
		{"rg --files over ls -la", tLsLA, tRGFiles},
		{"tree -d over tree full", tTreeSrc, tTreeD},
		{"tree -d over ls full", tLsShort, tTreeD},
	}
	for _, tc := range mustNotSupersede {
		if canDirListSupersede(tc.older, tc.newer) {
			t.Errorf("FALSE SUPERSESSION (%s): %+v must NOT supersede %+v", tc.name, tc.newer, tc.older)
		}
	}
	if !canDirListSupersede(tFindSrc, tTreeHidden) {
		t.Errorf("expected tree -a src to supersede find src")
	}
	if !canDirListSupersede(tLsLASub, tLsLARec) {
		t.Errorf("expected ls -laR src to supersede ls -la src/sub")
	}

	// 6) P2-3: sanitizeCmdDisplay must stay valid UTF-8 on long CJK strings.
	longCJK := "tree " + strings.Repeat("中文目录路径测试", 25)
	disp := sanitizeCmdDisplay(longCJK)
	if !utf8.ValidString(disp) {
		t.Fatalf("sanitizeCmdDisplay produced invalid UTF-8: %q", disp)
	}
	if !strings.HasSuffix(disp, "...") || utf8.RuneCountInString(disp) > maxCmdSupersedeDisplayLen+3 {
		t.Fatalf("unexpected CJK display truncation: lenRunes=%d disp=%q", utf8.RuneCountInString(disp), disp)
	}
}
