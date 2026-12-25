package compression

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	logFoldMinLines             = 60
	logFoldMinBytes             = 2500
	logFoldMinFoldedLines       = 10
	logFoldMinContigRun         = 6
	logFoldHeadNonEmpty         = 8
	logFoldTailLines            = 12
	logFoldAnchorContextRadius  = 2
	logFoldMinByteReductionPct  = 20
	logFoldMaxScanBytes         = 2 * 1024 * 1024
	logFoldMaxLines             = 40000
	logFoldMarkerPrefix         = "[... "
	logFoldMarkerSuffix         = " lines folded ...]"
)

// FoldLongBuildOrTestLog deterministically folds long historical build, test, CI,
// compiler, linter, installer, or repetitive multi-line command logs while preserving:
//   - Head context (first 8 non-empty lines)
//   - Tail summary (last 12 lines)
//   - EVERY diagnostic/anchor line (errors, failures, fatals, panics, exceptions,
//     assertions, tracebacks, stack frames, source file:line references, warnings,
//     critical/deadlock/segfault/undefined/cannot find/expected...got.../exit status|code)
//     PLUS ±2 surrounding context lines around every anchor
//   - Trailing recognized XML blocks (<system-reminder>, <environment_context>) verbatim
//
// Contiguous non-anchor runs of >= 6 lines collapse into `[... N lines folded ...]`.
// Source code (including line-number-guttered files), structured JSON documents,
// unified git diffs, and non-repetitive prose are strictly skipped.
// Adopts ONLY when net byte reduction >= 20% and linesFolded >= 10.
func FoldLongBuildOrTestLog(raw string) (folded string, changed bool, linesFolded int) {
	if len(raw) == 0 || len(raw) > logFoldMaxScanBytes {
		return raw, false, 0
	}
	trimmedRaw := strings.TrimSpace(raw)
	if trimmedRaw == "" || strings.HasPrefix(trimmedRaw, "[Babel ") {
		return raw, false, 0
	}
	if strings.Contains(raw, logFoldMarkerSuffix) {
		return raw, false, 0
	}

	cleaned := cleanToolResultANSIAndCR(raw)
	body, trailer := splitCmdXMLTrailer(cleaned)
	trimmedBody := strings.TrimSpace(body)
	if trimmedBody == "" {
		return raw, false, 0
	}

	// Quick trigger check: must be >= 60 lines OR >= 2500 bytes.
	lineCount := strings.Count(body, "\n") + 1
	if lineCount < logFoldMinLines && len(raw) < logFoldMinBytes {
		return raw, false, 0
	}
	if lineCount > logFoldMaxLines || lineCount < logFoldHeadNonEmpty+logFoldTailLines+logFoldMinFoldedLines {
		return raw, false, 0
	}

	// Strictly skip structured JSON documents (object or array).
	if (strings.HasPrefix(trimmedBody, "{") && strings.HasSuffix(trimmedBody, "}")) ||
		(strings.HasPrefix(trimmedBody, "[") && strings.HasSuffix(trimmedBody, "]")) {
		if _, ok := parseSingleJSONDocument(trimmedBody); ok {
			return raw, false, 0
		}
	}

	// Strictly skip unified git diffs (handled by dedicated git diff distiller & cross-turn diff folding).
	if looksLikeGitDiff(body) {
		return raw, false, 0
	}

	lines := strings.Split(body, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}

	// Strictly skip source code (with line-number gutters or recognized code structure).
	if hasConsistentLogNumberGutter(lines) || looksLikeCodeToolOutput(body) {
		return raw, false, 0
	}

	if !looksLikeLogOrRepetitiveCommandOutput(lines) {
		return raw, false, 0
	}

	n := len(lines)
	keep := make([]bool, n)

	// 1) Preserve head context: first 8 non-empty lines (and any blanks up through the 8th).
	nonEmptyHead := 0
	for i := 0; i < n && nonEmptyHead < logFoldHeadNonEmpty; i++ {
		keep[i] = true
		if strings.TrimSpace(lines[i]) != "" {
			nonEmptyHead++
		}
	}

	// 2) Preserve tail summary: last 12 lines.
	tailStart := n - logFoldTailLines
	if tailStart < 0 {
		tailStart = 0
	}
	for i := tailStart; i < n; i++ {
		keep[i] = true
	}

	// 3) Preserve EVERY diagnostic/anchor line PLUS ±2 context lines around each anchor.
	for i := 0; i < n; i++ {
		if !isLogFoldAnchorLine(lines[i]) {
			continue
		}
		lo := i - logFoldAnchorContextRadius
		if lo < 0 {
			lo = 0
		}
		hi := i + logFoldAnchorContextRadius
		if hi >= n {
			hi = n - 1
		}
		for k := lo; k <= hi; k++ {
			keep[k] = true
		}
	}

	// 4) Emit kept lines and collapse contiguous non-anchor runs of >= 6 lines.
	var out strings.Builder
	out.Grow(len(body) / 2)
	firstOut := true
	writeLine := func(s string) {
		if !firstOut {
			out.WriteByte('\n')
		}
		firstOut = false
		out.WriteString(s)
	}

	totalFolded := 0
	for i := 0; i < n; {
		if keep[i] {
			writeLine(lines[i])
			i++
			continue
		}
		j := i
		for j < n && !keep[j] {
			j++
		}
		runLen := j - i
		if runLen >= logFoldMinContigRun {
			writeLine(fmt.Sprintf("%s%d%s", logFoldMarkerPrefix, runLen, logFoldMarkerSuffix))
			totalFolded += runLen
		} else {
			for k := i; k < j; k++ {
				writeLine(lines[k])
			}
		}
		i = j
	}

	if totalFolded < logFoldMinFoldedLines {
		return raw, false, 0
	}

	if trailer != "" {
		out.WriteByte('\n')
		out.WriteString(trailer)
	}
	res := out.String()
	if !utf8.ValidString(res) {
		return raw, false, 0
	}
	// Adopt ONLY when net byte reduction >= 20% against both raw and ANSI-cleaned input.
	if len(res)*100 > len(raw)*(100-logFoldMinByteReductionPct) ||
		len(res)*100 > len(cleaned)*(100-logFoldMinByteReductionPct) {
		return raw, false, 0
	}
	return res, true, totalFolded
}

// hasConsistentLogNumberGutter reports whether lines carry a consistent monotonic
// source-code line-number gutter ("   1→...", "1: ...", "1 | ...", "1\t...", "L1: ...").
func hasConsistentLogNumberGutter(lines []string) bool {
	if len(lines) < 6 {
		return false
	}
	checked := 0
	matched := 0
	prevNo := 0
	var style gutterStyle
	for _, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		checked++
		if checked > 40 {
			break
		}
		p, ok := parseFileNumberedLine(raw)
		if !ok {
			if matched == 0 && checked <= 2 {
				// Allow optional 1-line file header before numbered source lines.
				continue
			}
			return false
		}
		if matched == 0 {
			style = p.style
			prevNo = p.lineNo
			matched = 1
			continue
		}
		if p.style != style || p.lineNo <= prevNo {
			return false
		}
		prevNo = p.lineNo
		matched++
	}
	return matched >= 6
}

func looksLikeLogOrRepetitiveCommandOutput(lines []string) bool {
	logSignals := 0
	nonEmpty := 0
	proseLongLines := 0
	uniqueTemplates := make(map[string]struct{}, 64)

	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		nonEmpty++
		if nonEmpty > 160 {
			break
		}
		if hasBuildTestCILogSignal(t) {
			logSignals++
		}
		if len(t) > 120 && strings.Count(t, " ") >= 16 && !strings.ContainsAny(t, "=[]|/\t:") {
			proseLongLines++
		}
		tmpl := normalizeLogFoldTemplate(t)
		uniqueTemplates[tmpl] = struct{}{}
	}
	if nonEmpty < 16 {
		return false
	}
	if logSignals >= 2 {
		return true
	}
	// Reject pure multi-sentence prose documents with no log/build/command signals.
	if proseLongLines*3 >= nonEmpty {
		return false
	}
	// Generic repetitive multi-line command output: many lines share normalized templates.
	return len(uniqueTemplates)*100 <= nonEmpty*65
}

func normalizeLogFoldTemplate(t string) string {
	// Collapse digits, hex runs, and short variable tokens into '#' so repetitive
	// output lines (compile units, downloads, test cases, timestamps) group cleanly.
	maxScan := len(t)
	if maxScan > 96 {
		maxScan = 96
	}
	var b strings.Builder
	b.Grow(maxScan)
	inDigits := false
	for i := 0; i < maxScan; i++ {
		c := t[i]
		if c >= '0' && c <= '9' {
			if !inDigits {
				b.WriteByte('#')
				inDigits = true
			}
			continue
		}
		inDigits = false
		b.WriteByte(c)
	}
	return b.String()
}

func hasBuildTestCILogSignal(t string) bool {
	// Test runners & CI progress prefixes
	for _, pfx := range [...]string{
		"=== RUN", "--- PASS:", "--- FAIL:", "--- SKIP:", "ok\t", "ok  ", "PASS", "FAIL",
		"PASSED", "FAILED", "✓ ", "✔ ", "√ ", "× ", "✖ ", "● ", "❯ ",
		"Compiling ", "Downloading ", "Downloaded ", "Installing ", "Installed ",
		"Building ", "Built ", "Fetching ", "Resolving ", "Resolved ", "Running ",
		"Checking ", "Linking ", "Packaging ", "Bundling ", "Uploading ", "Collecting ",
		"Using cached ", "Step ", "Stage ", "make[", "cmake ", "gcc ", "clang ", "g++ ",
		"javac ", "rustc ", "cargo ", "go test", "go build", "pytest", "npm ", "pnpm ",
		"yarn ", "pip ", "uv ", "docker ", "mvn ", "gradle ", "webpack", "vite ",
		"[INFO]", "[DEBUG]", "[TRACE]", "[WARN]", "[WARNING]", "[ERROR]", "[FATAL]",
		"INFO ", "DEBUG ", "TRACE ", "WARN ", "WARNING ", "ERROR ", "FATAL ",
		"info:", "debug:", "warn:", "warning:", "error:", "error[",
		"Traceback (", "goroutine ", "panic:", "exit status ", "exit code ",
	} {
		if strings.HasPrefix(t, pfx) {
			return true
		}
	}
	// BuildKit step prefix: `#12 ...`
	if len(t) >= 4 && t[0] == '#' && t[1] >= '0' && t[1] <= '9' && strings.Contains(t, " ") {
		return true
	}
	// Timestamp prefix: `2026-...` or `12:34:56` or `[12:34:56]`
	if len(t) >= 8 {
		if (t[0] == '2' && t[1] == '0' && t[4] == '-' && t[7] == '-') ||
			(t[0] >= '0' && t[0] <= '2' && t[2] == ':' && t[5] == ':') ||
			(t[0] == '[' && len(t) >= 10 && t[3] == ':' && t[6] == ':') {
			return true
		}
	}
	// Structured log key-values or test/build duration suffixes or progress bars
	if strings.Contains(t, "level=") || strings.Contains(t, " ... ok") ||
		strings.Contains(t, " ... FAILED") || strings.Contains(t, " PASSED") ||
		strings.Contains(t, " FAILED") || strings.Contains(t, "━━") ||
		strings.Contains(t, "100%") || hasSourceFileLineRef(t) {
		return true
	}
	return false
}

// isLogFoldAnchorLine reports whether a line is a diagnostic, error, failure,
// warning, crash, assertion, traceback, stack frame, exit status, or file:line anchor
// that MUST be preserved (along with ±2 context lines) by FoldLongBuildOrTestLog.
func isLogFoldAnchorLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, logFoldMarkerPrefix) && strings.HasSuffix(t, logFoldMarkerSuffix) {
		return false
	}

	// 1) Explicit failure / traceback / assertion prefixes.
	if strings.HasPrefix(t, "--- FAIL:") ||
		strings.HasPrefix(t, "FAIL\t") || strings.HasPrefix(t, "FAIL ") || t == "FAIL" ||
		strings.HasPrefix(t, "FAILED\t") || strings.HasPrefix(t, "FAILED ") || t == "FAILED" ||
		strings.HasPrefix(t, "Traceback (") ||
		strings.HasPrefix(t, "Caused by:") ||
		strings.HasPrefix(t, "E   ") || strings.HasPrefix(t, ">   ") ||
		strings.HasPrefix(t, "× ") || strings.HasPrefix(t, "✖ ") ||
		strings.HasPrefix(t, "● ") || strings.HasPrefix(t, "❯ ") ||
		strings.HasPrefix(t, "Expected:") || strings.HasPrefix(t, "Received:") ||
		strings.HasPrefix(t, "Actual:") || t == "- Expected" || t == "+ Received" ||
		strings.HasPrefix(t, "panicked at ") ||
		(strings.HasPrefix(t, "goroutine ") && strings.Contains(t, "[")) ||
		(strings.HasPrefix(t, "File \"") && strings.Contains(t, "\", line ")) ||
		(strings.HasPrefix(t, "____") && strings.HasSuffix(t, "____") && len(t) >= 12) ||
		(strings.HasPrefix(t, "---- ") && strings.HasSuffix(t, " stdout ----")) {
		return true
	}

	// 2) Stack frame lines (`at foo (src/a.ts:10:2)` / `at com.pkg.Cls.method(Cls.java:42)`).
	if strings.HasPrefix(t, "at ") && len(t) >= 6 &&
		(strings.Contains(t, "(") || strings.Contains(t, ":") || strings.Contains(t, "/") || strings.Contains(t, ".")) {
		return true
	}

	// 3) Source file:line or file(line,col) references (.go:123, .ts:45, .py:88, etc.).
	if hasSourceFileLineRef(t) {
		return true
	}

	// 4) Case-insensitive diagnostic keywords & assertion phrases.
	return hasLogFoldDiagnosticKeyword(t)
}

func isKnownSourceExt(ext string) bool {
	switch len(ext) {
	case 1:
		return ext == "c" || ext == "h"
	case 2:
		switch strings.ToLower(ext) {
		case "go", "ts", "js", "py", "rs", "cc", "hh", "cs", "rb", "kt", "sh":
			return true
		}
	case 3:
		switch strings.ToLower(ext) {
		case "tsx", "jsx", "mjs", "cjs", "cpp", "cxx", "hpp", "php", "sql", "yml", "vue", "zig":
			return true
		}
	case 4:
		switch strings.ToLower(ext) {
		case "java", "yaml", "json", "toml", "dart", "rust":
			return true
		}
	case 5:
		switch strings.ToLower(ext) {
		case "swift", "scala":
			return true
		}
	}
	return false
}

// hasSourceFileLineRef detects file:line (e.g. foo.go:123, src/app.ts:45:9, app.py:88)
// and TypeScript/MSBuild file(line,col) (e.g. client.ts(84,12)) anchors in a single scan.
func hasSourceFileLineRef(s string) bool {
	n := len(s)
	for i := 1; i < n-2; i++ {
		if s[i] != '.' {
			continue
		}
		// Require a filename character right before '.'.
		prev := s[i-1]
		if !isRE2WordByte(prev) && prev != '-' {
			continue
		}
		// Scan 1..5 ASCII letters for extension.
		eStart := i + 1
		eEnd := eStart
		for eEnd < n && eEnd-eStart < 5 && isASCIILetterByte(s[eEnd]) {
			eEnd++
		}
		if eEnd == eStart || eEnd >= n {
			continue
		}
		ext := s[eStart:eEnd]
		if !isKnownSourceExt(ext) {
			continue
		}
		sep := s[eEnd]
		if sep == ':' {
			// Match `.ext:<digits>` (reject `::` like pytest `test_a.py::test_ok`).
			dStart := eEnd + 1
			dEnd := dStart
			for dEnd < n && dEnd-dStart < 7 && s[dEnd] >= '0' && s[dEnd] <= '9' {
				dEnd++
			}
			if dEnd > dStart && (dEnd == n || !isASCIILetterByte(s[dEnd])) {
				return true
			}
		} else if sep == '(' {
			// Match `.ext(<line>,<col>)` or `.ext(<line>)`
			dStart := eEnd + 1
			dEnd := dStart
			for dEnd < n && dEnd-dStart < 7 && s[dEnd] >= '0' && s[dEnd] <= '9' {
				dEnd++
			}
			if dEnd > dStart && dEnd < n && (s[dEnd] == ',' || s[dEnd] == ')') {
				return true
			}
		}
	}
	return false
}

func isZeroNegatedMetricBoundary(c byte) bool {
	return c == ' ' || c == '\t' || c == ',' || c == '(' || c == '['
}

func isZeroNegatedMetricBefore(s string, pos int) bool {
	// Detect innocent zero-count summaries like "0 errors", "0 failed", "0 warnings", "no errors".
	// Only skip spaces/tabs (NEVER ':' or '=') and require a true delimiter before '0' (NEVER '-', '.', '/', ':')
	// so diagnostic lines like "pod-0: ERROR:", "worker-0 FAIL:", "v1.0 ERROR:", "step 0: FAIL:" are preserved.
	j := pos - 1
	for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
		j--
	}
	if j < 0 {
		return false
	}
	if s[j] == '0' {
		return j == 0 || isZeroNegatedMetricBoundary(s[j-1])
	}
	if j >= 1 && (s[j] == 'o' || s[j] == 'O') && (s[j-1] == 'n' || s[j-1] == 'N') {
		return j == 1 || isZeroNegatedMetricBoundary(s[j-2])
	}
	return false
}

func hasLogFoldDiagnosticKeyword(s string) bool {
	n := len(s)
	if n < 4 {
		return false
	}
	matchWord := func(pos int, kw string) bool {
		end := pos + len(kw)
		if end > n || !strings.EqualFold(s[pos:end], kw) {
			return false
		}
		if pos > 0 && isRE2WordByte(s[pos-1]) {
			return false
		}
		if end < n && isRE2WordByte(s[end]) {
			return false
		}
		return true
	}
	matchExactWord := func(pos int, kw string) bool {
		end := pos + len(kw)
		if end > n || s[pos:end] != kw {
			return false
		}
		if pos > 0 && isRE2WordByte(s[pos-1]) {
			return false
		}
		if end < n && isRE2WordByte(s[end]) {
			return false
		}
		return true
	}
	matchCompoundSuffix := func(pos int, kw string) bool {
		end := pos + len(kw)
		if pos == 0 || !isRE2WordByte(s[pos-1]) || end > n || s[pos:end] != kw {
			return false
		}
		if end < n && isRE2WordByte(s[end]) {
			return false
		}
		return true
	}
	matchPrefixWord := func(pos int, kw string) bool {
		end := pos + len(kw)
		if end > n || !strings.EqualFold(s[pos:end], kw) {
			return false
		}
		if pos > 0 && isRE2WordByte(s[pos-1]) {
			return false
		}
		return true
	}

	hasExpected := false
	hasGot := false
	for i := 0; i < n; i++ {
		switch s[i] | 0x20 {
		case 'a':
			if matchWord(i, "assertion") || matchWord(i, "assertionerror") || matchWord(i, "assert") {
				return true
			}
		case 'c':
			if matchWord(i, "critical") || matchPrefixWord(i, "cannot find") ||
				matchPrefixWord(i, "crashloopbackoff") || matchPrefixWord(i, "core dumped") {
				return true
			}
		case 'd':
			if matchWord(i, "deadlock") {
				return true
			}
		case 'e':
			if s[i] == 'E' && (matchCompoundSuffix(i, "Error") || matchCompoundSuffix(i, "ERROR") ||
				matchCompoundSuffix(i, "Exception") || matchCompoundSuffix(i, "EXCEPTION")) {
				return true
			}
			if matchWord(i, "error") || matchWord(i, "errors") {
				if !isZeroNegatedMetricBefore(s, i) {
					return true
				}
			}
			if matchWord(i, "exception") || matchWord(i, "enoent") || matchWord(i, "eacces") ||
				matchWord(i, "econnrefused") || matchWord(i, "etimedout") ||
				matchPrefixWord(i, "exit status") || matchPrefixWord(i, "exit code") ||
				matchPrefixWord(i, "exited with") || matchPrefixWord(i, "err_pnpm_") {
				return true
			}
			if matchWord(i, "expected") {
				hasExpected = true
			}
		case 'f':
			if matchExactWord(i, "FIXME") {
				return true
			}
			if matchWord(i, "fail") || matchWord(i, "failed") || matchWord(i, "failure") || matchWord(i, "failures") {
				if !isZeroNegatedMetricBefore(s, i) {
					return true
				}
			}
			if matchWord(i, "fatal") {
				return true
			}
		case 'g':
			if matchWord(i, "got") {
				hasGot = true
			}
		case 'n':
			if matchPrefixWord(i, "no such file") || matchPrefixWord(i, "non-zero exit") {
				return true
			}
		case 'o':
			if matchPrefixWord(i, "oomkilled") {
				return true
			}
		case 'p':
			if matchWord(i, "panic") || matchWord(i, "panicked") || matchPrefixWord(i, "permission denied") {
				return true
			}
		case 's':
			if matchExactWord(i, "SECURITY") ||
				matchWord(i, "segfault") || matchWord(i, "sigsegv") || matchWord(i, "sigabrt") ||
				matchPrefixWord(i, "segmentation fault") {
				return true
			}
		case 't':
			if matchExactWord(i, "TODO") || matchWord(i, "traceback") {
				return true
			}
		case 'u':
			if matchWord(i, "undefined") {
				return true
			}
		case 'w':
			if matchWord(i, "warning") || matchWord(i, "warnings") || matchWord(i, "warn") {
				if !isZeroNegatedMetricBefore(s, i) {
					return true
				}
			}
		}
	}
	return hasExpected && hasGot
}
