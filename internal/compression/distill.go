package compression

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const maxPooledDistillLines = 8192

var distillLinesPool sync.Pool

func splitLinesInto(s string, dst []string) []string {
	n := strings.Count(s, "\n") + 1
	var out []string
	if cap(dst) >= n {
		out = dst[:0]
	} else {
		out = make([]string, 0, n)
	}
	pos := 0
	for {
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			out = append(out, s[pos:])
			break
		}
		out = append(out, s[pos:pos+nl])
		pos += nl + 1
	}
	return out
}

const (
	minToolResultDistillRunes        = 2000
	distillCodeHeadLines             = 15
	distillCodeTailLines             = 10
	distillCodeMaxAnchors            = 80
	distillLogHeadLines              = 20
	distillLogTailLines              = 20
	distillLogMaxDiagLines           = 60
	distillJSONArraySampleKeepTotal  = 5
	distillJSONMaxStringRunes        = 512
	distillJSONKeepStringRunes       = 240
	distillJSONMaxDepth              = 12
	distillJSONWrappedStringMinRunes = 600
	distillJSONMaxNestDepth          = 2
)

var (
	distillDiagMarkerRE = regexp.MustCompile(`(?i)(?:error|fail(?:ed|ure)?|panic|fatal|critical|deadlock|emerg(?:ency)?|severe|warn(?:ing)?|exception|traceback|assertion|exit\s+(?:code|status)|status=|summary|total|passed|--- fail|^ok\t|✔|✖|CrashLoopBackOff|ImagePullBackOff|OOMKilled|Exited\s*\(|ERR_PNPM_)`)
)

func isRE2WordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hasRE2WordEnd(s string, end int) bool {
	return end == len(s) || !isRE2WordByte(s[end])
}

func skipRE2Spaces(s string, i int) (int, bool) {
	start := i
	for i < len(s) && isRE2ASCIIWhitespace(s[i]) {
		i++
	}
	return i, i > start
}

func skipRE2NonSpaces(s string, i int) (int, bool) {
	start := i
	for i < len(s) && !isRE2ASCIIWhitespace(s[i]) {
		i++
	}
	return i, i > start
}

// stripCodeLineGutterPrefix strips `^\s*(?:[1-9]\d*(?:[:|\t]|→)\s*)?`.
// Because no codeStructural or codeLineSyntax body alternative starts with [1-9],
// a leading [1-9] not followed by a valid gutter immediately returns ok=false.
func stripCodeLineGutterPrefix(line string) (string, bool) {
	n := len(line)
	i := 0
	for i < n && isRE2ASCIIWhitespace(line[i]) {
		i++
	}
	if i >= n {
		return "", false
	}
	if line[i] >= '1' && line[i] <= '9' {
		for i < n && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i >= n {
			return "", false
		}
		switch line[i] {
		case ':', '|', '\t':
			i++
		case 0xe2:
			if i+3 <= n && line[i+1] == 0x86 && line[i+2] == 0x92 {
				i += 3
			} else {
				return "", false
			}
		default:
			return "", false
		}
		for i < n && isRE2ASCIIWhitespace(line[i]) {
			i++
		}
		if i >= n {
			return "", false
		}
	}
	return line[i:], true
}

func matchesNonSpaceThenEq(s string, p int) bool {
	q, ok := skipRE2NonSpaces(s, p)
	if !ok {
		return false
	}
	if q > p+1 && strings.IndexByte(s[p+1:q], '=') >= 0 {
		return true
	}
	r, _ := skipRE2Spaces(s, q)
	return r < len(s) && s[r] == '='
}

func matchesRouterMethodWord(s string) bool {
	for _, m := range [...]string{"HandleFunc", "Handle", "Get", "Post", "Put", "Delete", "Use"} {
		if strings.HasPrefix(s, m) && hasRE2WordEnd(s, len(m)) {
			return true
		}
	}
	return false
}

// matchesCodeStructural is an exact zero-regex replacement for codeStructuralRE:
// ^\s*(?:[1-9]\d*(?:[:|\t]|→)\s*)?(?:package\s+\S+|import\s+|from\s+\S+\s+import|func\s+|async\s+def\s+|def\s+|class\s+|type\s+\S+\s+(?:struct|interface|enum|=)|export\s+(?:default\s+|async\s+)?(?:function|class|const|interface|type|enum)\b|(?:pub\s+)?(?:async\s+)?fn\s+|impl\b|trait\b|enum\b|const\s+\S+\s*=|var\s+\S+\s*=|Showing lines\b|(?:mux|router|app)\.(?:Handle|HandleFunc|Get|Post|Put|Delete|Use)\b|CREATE\s+TABLE\b|##\s|//\s*---|/\*.*?\*/|<!--.*?-->|TODO\b|FIXME\b|ERROR\b|FAIL\b|PANIC\b)
func matchesCodeStructural(line string) bool {
	rest, ok := stripCodeLineGutterPrefix(line)
	if !ok {
		return false
	}
	switch rest[0] {
	case 'p':
		if strings.HasPrefix(rest, "package") {
			if p, ok := skipRE2Spaces(rest, 7); ok && p < len(rest) {
				return true
			}
		} else if strings.HasPrefix(rest, "pub") {
			if p, ok := skipRE2Spaces(rest, 3); ok {
				if strings.HasPrefix(rest[p:], "async") {
					if p2, ok2 := skipRE2Spaces(rest, p+5); ok2 {
						p = p2
					}
				}
				if strings.HasPrefix(rest[p:], "fn") {
					if _, ok2 := skipRE2Spaces(rest, p+2); ok2 {
						return true
					}
				}
			}
		}
	case 'i':
		if strings.HasPrefix(rest, "import") {
			if _, ok := skipRE2Spaces(rest, 6); ok {
				return true
			}
		} else if strings.HasPrefix(rest, "impl") && hasRE2WordEnd(rest, 4) {
			return true
		}
	case 'f':
		if strings.HasPrefix(rest, "func") {
			if _, ok := skipRE2Spaces(rest, 4); ok {
				return true
			}
		} else if strings.HasPrefix(rest, "fn") {
			if _, ok := skipRE2Spaces(rest, 2); ok {
				return true
			}
		} else if strings.HasPrefix(rest, "from") {
			if p, ok := skipRE2Spaces(rest, 4); ok {
				if q, ok2 := skipRE2NonSpaces(rest, p); ok2 {
					if r, ok3 := skipRE2Spaces(rest, q); ok3 && strings.HasPrefix(rest[r:], "import") {
						return true
					}
				}
			}
		}
	case 'a':
		if strings.HasPrefix(rest, "async") {
			if p, ok := skipRE2Spaces(rest, 5); ok {
				if strings.HasPrefix(rest[p:], "def") {
					if _, ok2 := skipRE2Spaces(rest, p+3); ok2 {
						return true
					}
				} else if strings.HasPrefix(rest[p:], "fn") {
					if _, ok2 := skipRE2Spaces(rest, p+2); ok2 {
						return true
					}
				}
			}
		} else if strings.HasPrefix(rest, "app.") {
			return matchesRouterMethodWord(rest[4:])
		}
	case 'd':
		if strings.HasPrefix(rest, "def") {
			if _, ok := skipRE2Spaces(rest, 3); ok {
				return true
			}
		}
	case 'c':
		if strings.HasPrefix(rest, "class") {
			if _, ok := skipRE2Spaces(rest, 5); ok {
				return true
			}
		} else if strings.HasPrefix(rest, "const") {
			if p, ok := skipRE2Spaces(rest, 5); ok {
				return matchesNonSpaceThenEq(rest, p)
			}
		}
	case 'v':
		if strings.HasPrefix(rest, "var") {
			if p, ok := skipRE2Spaces(rest, 3); ok {
				return matchesNonSpaceThenEq(rest, p)
			}
		}
	case 't':
		if strings.HasPrefix(rest, "type") {
			if p, ok := skipRE2Spaces(rest, 4); ok {
				if q, ok2 := skipRE2NonSpaces(rest, p); ok2 {
					if r, ok3 := skipRE2Spaces(rest, q); ok3 && r < len(rest) {
						tail := rest[r:]
						if tail[0] == '=' || strings.HasPrefix(tail, "struct") || strings.HasPrefix(tail, "interface") || strings.HasPrefix(tail, "enum") {
							return true
						}
					}
				}
			}
		} else if strings.HasPrefix(rest, "trait") && hasRE2WordEnd(rest, 5) {
			return true
		}
	case 'e':
		if strings.HasPrefix(rest, "enum") && hasRE2WordEnd(rest, 4) {
			return true
		}
		if strings.HasPrefix(rest, "export") {
			if p, ok := skipRE2Spaces(rest, 6); ok {
				if strings.HasPrefix(rest[p:], "default") {
					if p2, ok2 := skipRE2Spaces(rest, p+7); ok2 {
						p = p2
					}
				} else if strings.HasPrefix(rest[p:], "async") {
					if p2, ok2 := skipRE2Spaces(rest, p+5); ok2 {
						p = p2
					}
				}
				tail := rest[p:]
				for _, kw := range [...]string{"function", "class", "const", "interface", "type", "enum"} {
					if strings.HasPrefix(tail, kw) && hasRE2WordEnd(tail, len(kw)) {
						return true
					}
				}
			}
		}
	case 'S':
		return strings.HasPrefix(rest, "Showing lines") && hasRE2WordEnd(rest, len("Showing lines"))
	case 'm':
		if strings.HasPrefix(rest, "mux.") {
			return matchesRouterMethodWord(rest[4:])
		}
	case 'r':
		if strings.HasPrefix(rest, "router.") {
			return matchesRouterMethodWord(rest[7:])
		}
	case 'C':
		if strings.HasPrefix(rest, "CREATE") {
			if p, ok := skipRE2Spaces(rest, 6); ok {
				return strings.HasPrefix(rest[p:], "TABLE") && hasRE2WordEnd(rest, p+5)
			}
		}
	case '#':
		return len(rest) >= 3 && rest[1] == '#' && isRE2ASCIIWhitespace(rest[2])
	case '/':
		if len(rest) >= 5 && rest[1] == '/' {
			p, _ := skipRE2Spaces(rest, 2)
			return strings.HasPrefix(rest[p:], "---")
		}
		if len(rest) >= 4 && rest[1] == '*' {
			if idx := strings.Index(rest[2:], "*/"); idx >= 0 {
				return strings.IndexByte(rest[2:2+idx], '\n') < 0
			}
		}
	case '<':
		if strings.HasPrefix(rest, "<!--") {
			if idx := strings.Index(rest[4:], "-->"); idx >= 0 {
				return strings.IndexByte(rest[4:4+idx], '\n') < 0
			}
		}
	case 'T':
		return strings.HasPrefix(rest, "TODO") && hasRE2WordEnd(rest, 4)
	case 'F':
		return (strings.HasPrefix(rest, "FIXME") && hasRE2WordEnd(rest, 5)) ||
			(strings.HasPrefix(rest, "FAIL") && hasRE2WordEnd(rest, 4))
	case 'E':
		return strings.HasPrefix(rest, "ERROR") && hasRE2WordEnd(rest, 5)
	case 'P':
		return strings.HasPrefix(rest, "PANIC") && hasRE2WordEnd(rest, 5)
	}
	return false
}

// matchesCodeLineSyntax is an exact zero-regex replacement for codeLineSyntaxRE:
// ^\s*(?:[1-9]\d*(?:[:|\t]|→)\s*)?(?:func +|type +|import +|package +|class +|def +|function +|export +|const +|var +|return(?:[ ;(]|$)|if +.*\{|\}\s*(?:else\b.*)?)
func matchesCodeLineSyntax(line string) bool {
	rest, ok := stripCodeLineGutterPrefix(line)
	if !ok {
		return false
	}
	switch rest[0] {
	case 'f':
		return strings.HasPrefix(rest, "func ") || strings.HasPrefix(rest, "function ")
	case 't':
		return strings.HasPrefix(rest, "type ")
	case 'i':
		if strings.HasPrefix(rest, "import ") {
			return true
		}
		if strings.HasPrefix(rest, "if ") {
			if brace := strings.IndexByte(rest[3:], '{'); brace >= 0 {
				return strings.IndexByte(rest[3:3+brace], '\n') < 0
			}
		}
	case 'p':
		return strings.HasPrefix(rest, "package ")
	case 'c':
		return strings.HasPrefix(rest, "class ") || strings.HasPrefix(rest, "const ")
	case 'd':
		return strings.HasPrefix(rest, "def ")
	case 'e':
		return strings.HasPrefix(rest, "export ")
	case 'v':
		return strings.HasPrefix(rest, "var ")
	case 'r':
		return strings.HasPrefix(rest, "return") && (len(rest) == 6 || rest[6] == ' ' || rest[6] == ';' || rest[6] == '(')
	case '}':
		return true
	}
	return false
}

type distillGutterKind uint8

const (
	distillGutterNone distillGutterKind = iota
	distillGutterColon
	distillGutterPipe
	distillGutterArrow
	distillGutterTab
)

func parseNumberedLineWithGutter(line string) (int, distillGutterKind, string, bool) {
	i := 0
	for i < len(line) && isRE2ASCIIWhitespace(line[i]) {
		i++
	}
	start := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	digitLen := i - start
	if digitLen == 0 || digitLen > 7 || i >= len(line) {
		return 0, distillGutterNone, "", false
	}
	// Reject leading-zero numeric IDs (e.g. "01\t...", "001: ...") so ID tables
	// are not mistaken for source line numbers.
	if digitLen > 1 && line[start] == '0' {
		return 0, distillGutterNone, "", false
	}
	var kind distillGutterKind
	var rest string
	switch line[i] {
	case ':':
		kind = distillGutterColon
		rest = line[i+1:]
	case '|':
		kind = distillGutterPipe
		rest = line[i+1:]
	case '\t':
		kind = distillGutterTab
		rest = line[i+1:]
	case 0xe2:
		// Claude Code Read arrow gutter: "→" (U+2192, UTF-8 E2 86 92).
		if i+3 <= len(line) && line[i+1] == 0x86 && line[i+2] == 0x92 {
			kind = distillGutterArrow
			rest = line[i+3:]
		} else {
			return 0, distillGutterNone, "", false
		}
	default:
		return 0, distillGutterNone, "", false
	}
	n, err := strconv.Atoi(line[start:i])
	if err != nil || n <= 0 {
		return 0, distillGutterNone, "", false
	}
	return n, kind, rest, true
}

func parseNumberedLineNo(line string) (int, bool) {
	n, _, _, ok := parseNumberedLineWithGutter(line)
	return n, ok
}

func isPythonTracebackFileLine(line string) bool {
	if len(line) < 12 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, `File "`) && strings.Contains(trimmed, `", line `)
}

func isPythonDepFrame(fileLine string) bool {
	return strings.Contains(fileLine, "site-packages") ||
		strings.Contains(fileLine, ".venv") ||
		strings.Contains(fileLine, "dist-packages") ||
		strings.Contains(fileLine, "/lib/python3.") ||
		strings.Contains(fileLine, `\lib\python3.`) ||
		strings.Contains(fileLine, "<frozen ")
}

func isPythonCaretLine(line string) bool {
	if len(line) == 0 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	hasCaret := false
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case '^':
			hasCaret = true
		case '~', ' ', '\t':
		default:
			return false
		}
	}
	return hasCaret
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}

func looksLikeCodeToolOutput(cleaned string) bool {
	if strings.Count(cleaned, "\n") < 29 {
		return false
	}
	arrowCount := 0
	nonTabPrevLineNo := 0
	nonTabPrevKind := distillGutterNone
	nonTabContigRun := 0
	nonTabContigMax := 0
	pipeTotalCount := 0
	pipeMultiColCount := 0
	tabTotalCount := 0
	tabMultiColCount := 0
	tabNonNumHeaderCount := 0
	tabPrevLineNo := 0
	tabContigRun := 0
	tabContigMax := 0
	codeSyntaxCount := 0
	codeStructCount := 0
	hasTracebackHeader := false
	pyFrameCount := 0
	jsFrameCount := 0
	goPanicCount := 0
	compilerDiagCount := 0
	pos := 0
	for lineNo := 0; lineNo < 200 && pos <= len(cleaned); lineNo++ {
		relNL := strings.IndexByte(cleaned[pos:], '\n')
		end := len(cleaned)
		if relNL >= 0 {
			end = pos + relNL
		}
		line := strings.TrimSuffix(cleaned[pos:end], "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Traceback (most recent call last):") {
			hasTracebackHeader = true
		}
		if isPythonTracebackFileLine(line) {
			pyFrameCount++
		}
		if isJSStackFrameLine(line) {
			jsFrameCount++
		}
		if strings.HasPrefix(trimmed, "panic:") || (strings.HasPrefix(trimmed, "goroutine ") && strings.Contains(trimmed, "]:")) {
			goPanicCount++
		}
		if _, _, _, _, ok := parseCompilerDiagLine(line); ok {
			compilerDiagCount++
		} else if _, _, ok := parseRustArrowLocation(line); ok {
			compilerDiagCount++
		}
		if lineNo < 120 && arrowCount < 8 {
			if ln, kind, rest, ok := parseNumberedLineWithGutter(line); ok {
				if kind == distillGutterTab {
					tabTotalCount++
					if tabPrevLineNo > 0 && ln == tabPrevLineNo+1 {
						tabContigRun++
					} else {
						tabContigRun = 1
					}
					tabPrevLineNo = ln
					if tabContigRun > tabContigMax {
						tabContigMax = tabContigRun
					}
					// A tab after non-whitespace content in rest indicates >=3 tab-separated columns (TSV).
					if strings.IndexByte(strings.TrimLeft(rest, " \t"), '\t') >= 0 {
						tabMultiColCount++
					}
					nonTabPrevLineNo = 0
					nonTabPrevKind = distillGutterNone
					nonTabContigRun = 0
				} else if kind == distillGutterArrow {
					arrowCount++
					tabPrevLineNo = 0
					tabContigRun = 0
				} else {
					if kind == distillGutterPipe {
						pipeTotalCount++
						if strings.Count(rest, "|") >= 2 {
							pipeMultiColCount++
						}
					}
					if nonTabPrevLineNo > 0 && kind == nonTabPrevKind && ln == nonTabPrevLineNo+1 {
						nonTabContigRun++
					} else {
						nonTabContigRun = 1
					}
					nonTabPrevLineNo = ln
					nonTabPrevKind = kind
					if nonTabContigRun > nonTabContigMax {
						nonTabContigMax = nonTabContigRun
					}
					tabPrevLineNo = 0
					tabContigRun = 0
				}
			} else {
				tabPrevLineNo = 0
				tabContigRun = 0
				nonTabPrevLineNo = 0
				nonTabPrevKind = distillGutterNone
				nonTabContigRun = 0
				if trimmed != "" && strings.IndexByte(trimmed, '\t') >= 0 {
					tabNonNumHeaderCount++
				}
			}
			if codeSyntaxCount < 3 && matchesCodeLineSyntax(line) {
				codeSyntaxCount++
			}
			if codeStructCount < 2 && matchesCodeStructural(line) {
				codeStructCount++
			}
		}
		if relNL < 0 {
			break
		}
		pos = end + 1
	}
	if (hasTracebackHeader && pyFrameCount >= 1) || pyFrameCount >= 2 || jsFrameCount >= 4 || goPanicCount >= 1 || compilerDiagCount >= 3 {
		return false
	}
	if arrowCount >= 8 {
		return true
	}
	// Reject multi-column pipe-delimited data tables (PSV: "1|alice|active|us-east-1").
	if pipeTotalCount >= 8 && pipeMultiColCount*2 >= pipeTotalCount {
		return false
	}
	// Colon/pipe numbered source lines must form a contiguous line-number run so
	// non-contiguous numeric ID dumps ("100: ...", "200: ...") are not misclassified.
	if nonTabContigMax >= 8 {
		return true
	}
	// Tab-numbered output (cat -n / codegraph_explore) must have contiguous line numbers,
	// must not look like multi-column TSV data, and must exhibit code syntax/structure
	// so 2-column numeric-ID TSV tables are not misclassified as code.
	if tabContigMax >= 8 && tabMultiColCount*2 < tabTotalCount &&
		(codeSyntaxCount >= 1 || (codeStructCount >= 1 && tabNonNumHeaderCount == 0)) {
		return true
	}
	if tabTotalCount >= 8 && tabMultiColCount*2 >= tabTotalCount {
		return false
	}
	return codeSyntaxCount >= 3
}

func isBabelOmittedJSONMarker(val any) bool {
	m, ok := val.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	_, has := m["_babel_omitted_items"]
	return has
}

func jsonNumberFloat(val any) (float64, bool) {
	switch n := val.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func isNonEmptyJSONErrVal(val any) bool {
	switch v := val.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		s := strings.TrimSpace(v)
		return s != "" && !strings.EqualFold(s, "none") && !strings.EqualFold(s, "null") && !strings.EqualFold(s, "nil") && !strings.EqualFold(s, "ok")
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		if f, ok := jsonNumberFloat(val); ok {
			return f != 0
		}
		return true
	}
}

func isAnomalousJSONLevel(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "error", "err", "fatal", "panic", "critical", "crit", "warn", "warning", "fail", "failed", "alert", "emerg":
		return true
	default:
		return false
	}
}

func isASCIILetterByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasJSONAnomalyText(s string) bool {
	n := len(s)
	if n < 4 {
		return false
	}
	matchWord := func(pos int, kw string) bool {
		end := pos + len(kw)
		if end > n || !strings.EqualFold(s[pos:end], kw) {
			return false
		}
		if pos > 0 && isASCIILetterByte(s[pos-1]) {
			return false
		}
		if end < n && isASCIILetterByte(s[end]) {
			return false
		}
		return true
	}
	matchSub := func(pos int, kw string) bool {
		end := pos + len(kw)
		return end <= n && strings.EqualFold(s[pos:end], kw)
	}
	for i := 0; i < n; i++ {
		switch s[i] | 0x20 {
		case 'c':
			if matchSub(i, "crashloopbackoff") || matchSub(i, "createcontainerconfigerror") {
				return true
			}
		case 'd':
			if matchSub(i, "degraded") {
				return true
			}
		case 'e':
			if matchWord(i, "error") || matchSub(i, "errimagepull") || matchSub(i, "err_pnpm_") || matchSub(i, "evicted") || matchSub(i, "exception") {
				return true
			}
			if matchSub(i, "exited") {
				j := i + len("exited")
				for j < n && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if j+1 < n && s[j] == '(' && s[j+1] >= '1' && s[j+1] <= '9' {
					return true
				}
			}
		case 'f':
			if matchWord(i, "fail") || matchWord(i, "failed") || matchWord(i, "failure") || matchSub(i, "fatal") {
				return true
			}
		case 'i':
			if matchSub(i, "imagepullbackoff") {
				return true
			}
		case 'o':
			if matchSub(i, "oomkilled") {
				return true
			}
		case 'p':
			if matchSub(i, "panic") {
				return true
			}
		case 's':
			if matchSub(i, "status") {
				j := i + len("status")
				if j < n && (s[j] == '=' || s[j] == ':' || s[j] == ' ' || s[j] == '\t') {
					for j < n && (s[j] == '=' || s[j] == ':' || s[j] == ' ' || s[j] == '\t') {
						j++
					}
					if j+2 < n && (s[j] == '4' || s[j] == '5') && s[j+1] >= '0' && s[j+1] <= '9' && s[j+2] >= '0' && s[j+2] <= '9' {
						return true
					}
				}
			}
		case 't':
			if matchSub(i, "timeout") || matchSub(i, "traceback") {
				return true
			}
			if matchSub(i, "timed") {
				j := i + len("timed")
				for j < n && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
				if matchSub(j, "out") {
					return true
				}
			}
		case 'u':
			if matchSub(i, "unhealthy") {
				return true
			}
		case 'w':
			if matchWord(i, "warn") || matchWord(i, "warning") {
				return true
			}
		}
	}
	return false
}

func isAnomalousJSONItem(val any, depth int) bool {
	if depth > 3 || val == nil {
		return false
	}
	switch v := val.(type) {
	case string:
		return hasJSONAnomalyText(v)
	case map[string]any:
		if len(v) == 1 {
			if _, ok := v["_babel_omitted_items"]; ok {
				return false
			}
		}
		for k, item := range v {
			switch strings.ToLower(k) {
			case "error", "err", "exception", "traceback", "stack", "failure", "failures":
				if isNonEmptyJSONErrVal(item) {
					return true
				}
			case "ok", "success", "healthy", "ready":
				if b, ok := item.(bool); ok && !b {
					return true
				}
				if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "false") {
					return true
				}
			case "status", "status_code", "http_status", "statuscode":
				if f, ok := jsonNumberFloat(item); ok && f >= 400 {
					return true
				}
			case "exit_code", "exitcode":
				if f, ok := jsonNumberFloat(item); ok && f != 0 {
					return true
				}
			case "level", "severity", "lvl":
				if s, ok := item.(string); ok && isAnomalousJSONLevel(s) {
					return true
				}
			}
			if isAnomalousJSONItem(item, depth+1) {
				return true
			}
		}
		return false
	case []any:
		limit := len(v)
		if limit > 32 {
			limit = 32
		}
		for i := 0; i < limit; i++ {
			if isAnomalousJSONItem(v[i], depth+1) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// jsonHasCollapsibleArray reports whether a parsed JSON document contains at least one
// array large enough to fold repeated healthy items while preserving all object keys.
func jsonHasCollapsibleArray(val any, depth int) bool {
	if depth > distillJSONMaxDepth || val == nil {
		return false
	}
	switch v := val.(type) {
	case []any:
		if len(v) > distillJSONArraySampleKeepTotal {
			return true
		}
		for _, item := range v {
			if jsonHasCollapsibleArray(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if jsonHasCollapsibleArray(item, depth+1) {
				return true
			}
		}
	}
	return false
}

// stripANSIOSC removes ANSI OSC sequences matching `\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`
// in a single linear byte scan, returning s unchanged with zero allocations when none match.
func stripANSIOSC(s string) string {
	n := len(s)
	scan := 0
	lastWrite := 0
	var b strings.Builder
	for scan < n {
		rel := strings.IndexByte(s[scan:], '\x1b')
		if rel < 0 {
			break
		}
		esc := scan + rel
		if esc+1 >= n {
			break
		}
		if s[esc+1] != ']' {
			scan = esc + 1
			continue
		}
		j := esc + 2
		for j < n && s[j] != '\x07' && s[j] != '\x1b' {
			j++
		}
		end := -1
		if j < n {
			if s[j] == '\x07' {
				end = j + 1
			} else if j+1 < n && s[j+1] == '\\' {
				end = j + 2
			}
		}
		if end > 0 {
			if lastWrite == 0 {
				b.Grow(n - (end - esc))
			}
			b.WriteString(s[lastWrite:esc])
			lastWrite = end
			scan = end
			continue
		}
		scan = j
	}
	if lastWrite == 0 {
		return s
	}
	b.WriteString(s[lastWrite:])
	return b.String()
}

// stripANSICSI removes ANSI CSI sequences matching `\x1b\[[0-9;?]*[ -/]*[@-~]`
// in a single linear byte scan, returning s unchanged with zero allocations when none match.
func stripANSICSI(s string) string {
	n := len(s)
	scan := 0
	lastWrite := 0
	var b strings.Builder
	for scan < n {
		rel := strings.IndexByte(s[scan:], '\x1b')
		if rel < 0 {
			break
		}
		esc := scan + rel
		if esc+1 >= n {
			break
		}
		if s[esc+1] != '[' {
			scan = esc + 1
			continue
		}
		j := esc + 2
		for j < n && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';' || s[j] == '?') {
			j++
		}
		for j < n && s[j] >= ' ' && s[j] <= '/' {
			j++
		}
		if j < n && s[j] >= '@' && s[j] <= '~' {
			if lastWrite == 0 {
				b.Grow(n - (j + 1 - esc))
			}
			b.WriteString(s[lastWrite:esc])
			lastWrite = j + 1
			scan = j + 1
			continue
		}
		scan = j
	}
	if lastWrite == 0 {
		return s
	}
	b.WriteString(s[lastWrite:])
	return b.String()
}

func cleanToolResultANSIAndCR(s string) string {
	cleaned := s
	if strings.IndexByte(cleaned, '\x1b') >= 0 {
		if strings.Contains(cleaned, "\x1b]") {
			cleaned = stripANSIOSC(cleaned)
		}
		if strings.Contains(cleaned, "\x1b[") {
			cleaned = stripANSICSI(cleaned)
		}
	}
	if strings.IndexByte(cleaned, '\r') >= 0 {
		cleaned = resolveTerminalCRProgress(cleaned)
	}
	return cleaned
}

func encodeCompactJSON(val any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(val); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

const distillJSONParserMaxDepth = 128

var (
	distillJSONEmptyArrayAny any = []any{}
	distillJSONStrEmpty      any = ""
	distillJSONStrOK         any = "ok"
	distillJSONStrInfo       any = "info"
	distillJSONStrWarn       any = "warn"
	distillJSONStrWarning    any = "warning"
	distillJSONStrError      any = "error"
	distillJSONStrFail       any = "fail"
	distillJSONStrFailed     any = "failed"
	distillJSONStrPass       any = "pass"
	distillJSONStrPassed     any = "passed"
	distillJSONStrDebug      any = "debug"
	distillJSONStrText       any = "text"
	distillJSONStrType       any = "type"
	distillJSONStrSuccess    any = "success"
	distillJSONStrRunning    any = "running"
	distillJSONStrHealthy    any = "healthy"
	distillJSONStrReady      any = "ready"
	distillJSONStrTrue       any = "true"
	distillJSONStrFalse      any = "false"

	distillJSONNumNeg1 any = json.Number("-1")
	distillJSONNum0    any = json.Number("0")
	distillJSONNum1    any = json.Number("1")
	distillJSONNum2    any = json.Number("2")
	distillJSONNum3    any = json.Number("3")
	distillJSONNum4    any = json.Number("4")
	distillJSONNum5    any = json.Number("5")
	distillJSONNum10   any = json.Number("10")
	distillJSONNum200  any = json.Number("200")
	distillJSONNum201  any = json.Number("201")
	distillJSONNum204  any = json.Number("204")
	distillJSONNum400  any = json.Number("400")
	distillJSONNum401  any = json.Number("401")
	distillJSONNum403  any = json.Number("403")
	distillJSONNum404  any = json.Number("404")
	distillJSONNum500  any = json.Number("500")
	distillJSONNum502  any = json.Number("502")
	distillJSONNum503  any = json.Number("503")
)

func internDistillJSONStringAny(s string) (any, bool) {
	switch s {
	case "":
		return distillJSONStrEmpty, true
	case "ok":
		return distillJSONStrOK, true
	case "info":
		return distillJSONStrInfo, true
	case "warn":
		return distillJSONStrWarn, true
	case "warning":
		return distillJSONStrWarning, true
	case "error":
		return distillJSONStrError, true
	case "fail":
		return distillJSONStrFail, true
	case "failed":
		return distillJSONStrFailed, true
	case "pass":
		return distillJSONStrPass, true
	case "passed":
		return distillJSONStrPassed, true
	case "debug":
		return distillJSONStrDebug, true
	case "text":
		return distillJSONStrText, true
	case "type":
		return distillJSONStrType, true
	case "success":
		return distillJSONStrSuccess, true
	case "running":
		return distillJSONStrRunning, true
	case "healthy":
		return distillJSONStrHealthy, true
	case "ready":
		return distillJSONStrReady, true
	case "true":
		return distillJSONStrTrue, true
	case "false":
		return distillJSONStrFalse, true
	default:
		return nil, false
	}
}

func internDistillJSONNumberAny(s string) (any, bool) {
	switch s {
	case "0":
		return distillJSONNum0, true
	case "1":
		return distillJSONNum1, true
	case "2":
		return distillJSONNum2, true
	case "3":
		return distillJSONNum3, true
	case "4":
		return distillJSONNum4, true
	case "5":
		return distillJSONNum5, true
	case "10":
		return distillJSONNum10, true
	case "-1":
		return distillJSONNumNeg1, true
	case "200":
		return distillJSONNum200, true
	case "201":
		return distillJSONNum201, true
	case "204":
		return distillJSONNum204, true
	case "400":
		return distillJSONNum400, true
	case "401":
		return distillJSONNum401, true
	case "403":
		return distillJSONNum403, true
	case "404":
		return distillJSONNum404, true
	case "500":
		return distillJSONNum500, true
	case "502":
		return distillJSONNum502, true
	case "503":
		return distillJSONNum503, true
	default:
		return nil, false
	}
}

type distillJSONParser struct {
	s     string
	pos   int
	depth int
	buf   []byte
}

func (p *distillJSONParser) skipWS() {
	s := p.s
	n := len(s)
	i := p.pos
	for i < n {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			p.pos = i
			return
		}
	}
	p.pos = i
}

func parseDistillJSONHex4(s string) (rune, bool) {
	var v rune
	for i := 0; i < 4; i++ {
		c := s[i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			v |= rune(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= rune(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}

func appendSanitizedUTF8String(dst []byte, src string) []byte {
	segStart := 0
	for i := 0; i < len(src); {
		if src[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(src[i:])
		if r == utf8.RuneError && size == 1 {
			if i > segStart {
				dst = append(dst, src[segStart:i]...)
			}
			dst = append(dst, 0xef, 0xbf, 0xbd)
			i++
			segStart = i
			continue
		}
		i += size
	}
	if segStart < len(src) {
		dst = append(dst, src[segStart:]...)
	}
	return dst
}

func findApproxJSONStringEndString(s string, pos int) int {
	n := len(s)
	for pos < n {
		b := s[pos]
		if b == '"' {
			return pos
		}
		if b == '\\' {
			pos += 2
			continue
		}
		pos++
	}
	return n
}

func (p *distillJSONParser) parseString() (string, bool) {
	s := p.s
	n := len(s)
	p.pos++ // skip opening '"'
	start := p.pos
	i := start
	hasHigh := false
	for i < n {
		b := s[i]
		if b == '"' {
			seg := s[start:i]
			if hasHigh && !utf8.ValidString(seg) {
				return p.parseStringSlow(start, start)
			}
			p.pos = i + 1
			return seg, true
		}
		if b == '\\' {
			if hasHigh && !utf8.ValidString(s[start:i]) {
				return p.parseStringSlow(start, start)
			}
			return p.parseStringSlow(start, i)
		}
		if b < 0x20 {
			return "", false
		}
		if b >= 0x80 {
			hasHigh = true
		}
		i++
	}
	return "", false
}

func (p *distillJSONParser) parseStringSlow(start, i int) (string, bool) {
	s := p.s
	n := len(s)
	estEnd := findApproxJSONStringEndString(s, i)
	estCap := estEnd - start
	var buf []byte
	dedicated := estCap >= 256
	if dedicated {
		buf = make([]byte, 0, estCap)
	} else {
		if cap(p.buf) < estCap {
			want := estCap
			if want < 64 {
				want = 64
			}
			p.buf = make([]byte, 0, want)
		}
		buf = p.buf[:0]
	}
	if i > start {
		buf = append(buf, s[start:i]...)
	}
	for i < n {
		segStart := i
		hasHigh := false
		for i < n {
			b := s[i]
			if b == '"' || b == '\\' || b < 0x20 {
				break
			}
			if b >= 0x80 {
				hasHigh = true
			}
			i++
		}
		if i > segStart {
			seg := s[segStart:i]
			if !hasHigh || utf8.ValidString(seg) {
				buf = append(buf, seg...)
			} else {
				buf = appendSanitizedUTF8String(buf, seg)
			}
		}
		if i >= n {
			break
		}
		b := s[i]
		if b == '"' {
			p.pos = i + 1
			if dedicated {
				if len(buf) == 0 {
					return "", true
				}
				if int64(len(buf))*4 >= int64(cap(buf))*3 {
					return unsafe.String(unsafe.SliceData(buf), len(buf)), true
				}
				return string(buf), true
			}
			p.buf = buf
			return string(buf), true
		}
		if b < 0x20 {
			return "", false
		}
		// b == '\\'
		i++
		if i >= n {
			return "", false
		}
		switch s[i] {
		case '"', '\\', '/':
			buf = append(buf, s[i])
			i++
		case 'b':
			buf = append(buf, '\b')
			i++
		case 'f':
			buf = append(buf, '\f')
			i++
		case 'n':
			buf = append(buf, '\n')
			i++
		case 'r':
			buf = append(buf, '\r')
			i++
		case 't':
			buf = append(buf, '\t')
			i++
		case 'u':
			i++
			if i+4 > n {
				return "", false
			}
			u1, ok := parseDistillJSONHex4(s[i : i+4])
			if !ok {
				return "", false
			}
			i += 4
			if utf16.IsSurrogate(u1) {
				if u1 <= 0xDBFF && i+6 <= n && s[i] == '\\' && s[i+1] == 'u' {
					u2, ok2 := parseDistillJSONHex4(s[i+2 : i+6])
					if !ok2 {
						return "", false
					}
					if u2 >= 0xDC00 && u2 <= 0xDFFF {
						buf = utf8.AppendRune(buf, utf16.DecodeRune(u1, u2))
						i += 6
						continue
					}
				}
				buf = utf8.AppendRune(buf, utf8.RuneError)
			} else {
				buf = utf8.AppendRune(buf, u1)
			}
		default:
			return "", false
		}
	}
	return "", false
}

func (p *distillJSONParser) parseStringAny() (any, bool) {
	s, ok := p.parseString()
	if !ok {
		return nil, false
	}
	if v, ok := internDistillJSONStringAny(s); ok {
		return v, true
	}
	return s, true
}

func (p *distillJSONParser) parseNumberAny() (any, bool) {
	s := p.s
	n := len(s)
	start := p.pos
	i := start
	if i < n && s[i] == '-' {
		i++
	}
	if i >= n {
		return nil, false
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return nil, false
	}
	if i < n && s[i] == '.' {
		i++
		if i >= n || s[i] < '0' || s[i] > '9' {
			return nil, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i >= n || s[i] < '0' || s[i] > '9' {
			return nil, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	p.pos = i
	seg := s[start:i]
	if v, ok := internDistillJSONNumberAny(seg); ok {
		return v, true
	}
	return json.Number(seg), true
}

func (p *distillJSONParser) parseObject() (map[string]any, bool) {
	p.pos++ // skip '{'
	p.depth++
	if p.depth > distillJSONParserMaxDepth {
		return nil, false
	}
	p.skipWS()
	m := make(map[string]any)
	if p.pos < len(p.s) && p.s[p.pos] == '}' {
		p.pos++
		p.depth--
		return m, true
	}
	for {
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != '"' {
			return nil, false
		}
		key, ok := p.parseString()
		if !ok {
			return nil, false
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		val, ok := p.parseValue()
		if !ok {
			return nil, false
		}
		m[key] = val
		p.skipWS()
		if p.pos >= len(p.s) {
			return nil, false
		}
		switch p.s[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			p.depth--
			return m, true
		default:
			return nil, false
		}
	}
}

func (p *distillJSONParser) parseArray() (any, bool) {
	p.pos++ // skip '['
	p.depth++
	if p.depth > distillJSONParserMaxDepth {
		return nil, false
	}
	p.skipWS()
	if p.pos < len(p.s) && p.s[p.pos] == ']' {
		p.pos++
		p.depth--
		return distillJSONEmptyArrayAny, true
	}
	arr := make([]any, 0, 4)
	for {
		val, ok := p.parseValue()
		if !ok {
			return nil, false
		}
		arr = append(arr, val)
		p.skipWS()
		if p.pos >= len(p.s) {
			return nil, false
		}
		switch p.s[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			p.depth--
			return arr, true
		default:
			return nil, false
		}
	}
}

func (p *distillJSONParser) parseValue() (any, bool) {
	p.skipWS()
	if p.pos >= len(p.s) {
		return nil, false
	}
	switch p.s[p.pos] {
	case '{':
		return p.parseObject()
	case '[':
		return p.parseArray()
	case '"':
		return p.parseStringAny()
	case 't':
		if p.pos+4 <= len(p.s) && p.s[p.pos:p.pos+4] == "true" {
			p.pos += 4
			return true, true
		}
		return nil, false
	case 'f':
		if p.pos+5 <= len(p.s) && p.s[p.pos:p.pos+5] == "false" {
			p.pos += 5
			return false, true
		}
		return nil, false
	case 'n':
		if p.pos+4 <= len(p.s) && p.s[p.pos:p.pos+4] == "null" {
			p.pos += 4
			return nil, true
		}
		return nil, false
	default:
		b := p.s[p.pos]
		if b == '-' || (b >= '0' && b <= '9') {
			return p.parseNumberAny()
		}
		return nil, false
	}
}

func parseSingleJSONDocument(trimmed string) (any, bool) {
	if !((strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"))) {
		return nil, false
	}
	p := distillJSONParser{s: trimmed}
	parsed, ok := p.parseValue()
	if !ok {
		return nil, false
	}
	p.skipWS()
	if p.pos != len(p.s) {
		return nil, false
	}
	return parsed, true
}

func distillJSONWrappedString(v string, origRunes int, jsonNestDepth int) (string, bool) {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" || strings.HasPrefix(trimmed, "[Babel ") {
		return v, false
	}
	cleaned := cleanToolResultANSIAndCR(v)
	trimmedClean := strings.TrimSpace(cleaned)
	if nestedParsed, isNestedJSON := parseSingleJSONDocument(trimmedClean); isNestedJSON {
		if jsonNestDepth < distillJSONMaxNestDepth {
			if nestedOut, ok := distillParsedJSONToolResult(nestedParsed, jsonNestDepth+1); ok && len(nestedOut) < len(v) {
				return nestedOut, true
			}
		}
		// Fail closed on valid nested JSON: never fall through to raw-string mid-slicing.
		return v, false
	}
	if cand := distillTextPayloadDeterministic(cleaned, origRunes); cand != "" && len(cand) < len(v) {
		return cand, true
	}
	if cleaned != v && len(cleaned) < len(v) {
		return cleaned, true
	}
	return v, false
}

func jsonStringHasFailureDiagnostic(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "fail") ||
		strings.Contains(lower, "error") ||
		strings.Contains(lower, "panic:") ||
		strings.Contains(lower, "fatal") ||
		strings.Contains(lower, "exception") ||
		strings.Contains(lower, "traceback") ||
		strings.Contains(lower, "assertion") ||
		strings.Contains(lower, "exit code") ||
		strings.Contains(lower, "exit status")
}

func distillJSONValue(val any, depth int, inFoldedArray bool, foldDeep bool, jsonNestDepth int) (any, bool) {
	if depth >= distillJSONMaxDepth {
		if !foldDeep {
			return val, false
		}
		switch v := val.(type) {
		case map[string]any:
			return map[string]any{"_babel_omitted_object_keys": len(v)}, true
		case []any:
			return []any{map[string]any{"_babel_omitted_items": len(v)}}, true
		}
		return val, false
	}
	switch v := val.(type) {
	case string:
		if inFoldedArray {
			if len(v) <= distillJSONMaxStringRunes {
				return v, false
			}
			trimmed := strings.TrimSpace(v)
			if strings.HasPrefix(trimmed, "[Babel ") || strings.Contains(v, "... [Babel 已折叠中间 ") {
				return v, false
			}
			runes := []rune(v)
			if len(runes) <= distillJSONMaxStringRunes {
				return v, false
			}
			if len(runes) >= distillJSONWrappedStringMinRunes {
				if distilled, ok := distillJSONWrappedString(v, len(runes), jsonNestDepth); ok {
					return distilled, true
				}
			}
			if jsonStringHasFailureDiagnostic(v) {
				// Never blind head-truncate a string inside a folded array that contains
				// failure/error diagnostics (e.g. mid-output FAIL/ERROR/Traceback).
				return v, false
			}
			omitted := len(runes) - distillJSONKeepStringRunes
			return fmt.Sprintf("%s... [%d chars omitted]", string(runes[:distillJSONKeepStringRunes]), omitted), true
		}
		if len(v) < distillJSONWrappedStringMinRunes {
			return v, false
		}
		origRunes := utf8.RuneCountInString(v)
		if origRunes < distillJSONWrappedStringMinRunes {
			return v, false
		}
		return distillJSONWrappedString(v, origRunes, jsonNestDepth)
	case []any:
		if len(v) <= distillJSONArraySampleKeepTotal {
			var out []any
			mutated := false
			for i, item := range v {
				nextItem, ch := distillJSONValue(item, depth+1, inFoldedArray, foldDeep, jsonNestDepth)
				if ch {
					if out == nil {
						out = make([]any, len(v))
						copy(out, v[:i])
					}
					mutated = true
				}
				if out != nil {
					out[i] = nextItem
				}
			}
			if !mutated {
				return v, false
			}
			return out, true
		}
		keep := make([]bool, len(v))
		keep[0] = true
		keep[1] = true
		keep[len(v)-1] = true
		keptAnomalies := 0
		for i := 2; i < len(v)-1; i++ {
			if isBabelOmittedJSONMarker(v[i]) {
				keep[i] = true
				continue
			}
			if keptAnomalies < 15 && isAnomalousJSONItem(v[i], 0) {
				keep[i] = true
				keptAnomalies++
			}
		}
		for i := 0; i < len(v); {
			if keep[i] {
				i++
				continue
			}
			j := i
			for j < len(v) && !keep[j] {
				j++
			}
			if j-i == 1 {
				keep[i] = true
			}
			i = j
		}
		out := make([]any, 0, 8+keptAnomalies)
		mutated := false
		for i := 0; i < len(v); {
			if keep[i] {
				nextItem, ch := distillJSONValue(v[i], depth+1, true, foldDeep, jsonNestDepth)
				if ch {
					mutated = true
				}
				out = append(out, nextItem)
				i++
				continue
			}
			j := i
			for j < len(v) && !keep[j] {
				j++
			}
			out = append(out, map[string]any{"_babel_omitted_items": j - i})
			mutated = true
			i = j
		}
		return out, mutated
	case map[string]any:
		// Preserve all object keys faithfully; never drop unknown business fields alphabetically.
		var out map[string]any
		mutated := false
		for k, item := range v {
			nextItem, ch := distillJSONValue(item, depth+1, inFoldedArray, foldDeep, jsonNestDepth)
			if ch {
				if out == nil {
					out = make(map[string]any, len(v))
					for pk, pv := range v {
						out[pk] = pv
					}
				}
				out[k] = nextItem
				mutated = true
			}
		}
		if !mutated {
			return v, false
		}
		return out, true
	default:
		return val, false
	}
}

func distillParsedJSONToolResult(parsed any, jsonNestDepth int) (string, bool) {
	hasCollapsibleArray := jsonHasCollapsibleArray(parsed, 0)
	nextVal, mutated := distillJSONValue(parsed, 0, false, hasCollapsibleArray, jsonNestDepth)
	if !mutated && !hasCollapsibleArray {
		return "", false
	}
	encoded, err := encodeCompactJSON(nextVal)
	if err != nil {
		return "", false
	}
	return encoded, true
}

func distillJSONNode(val any, depth int, inFoldedArray bool) any {
	out, _ := distillJSONValue(val, depth, inFoldedArray, true, 0)
	return out
}

func distillToolResultCode(lines []string, origRunes int) string {
	total := len(lines)
	var skelCandidate string
	if total >= 45 {
		raw := strings.Join(lines, "\n")
		if skeleton, lang, omitted, ok := distillCodeToSkeletonMeta(raw, ""); ok && omitted > 0 && len(skeleton) < len(raw) {
			hdr := fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与结构签名（AST骨架/%s），原 %d 行 / %d 字，已折叠 %d 行细节；如需细节可按行号重读]",
				lang, total, origRunes, omitted)
			candidate := hdr + "\n" + skeleton
			if len(candidate) < len(raw) {
				if len(candidate)*100 <= len(raw)*75 {
					return candidate
				}
				skelCandidate = candidate
			}
		}
	}
	keep := make([]bool, total)
	headEnd := distillCodeHeadLines
	if headEnd > total {
		headEnd = total
	}
	for i := 0; i < headEnd; i++ {
		keep[i] = true
	}
	tailStart := total - distillCodeTailLines
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for i := tailStart; i < total; i++ {
		keep[i] = true
	}
	anchors := 0
	for i := headEnd; i < tailStart && anchors < distillCodeMaxAnchors; i++ {
		if matchesCodeStructural(lines[i]) {
			keep[i] = true
			anchors++
		}
	}
	// Do not emit a marker for tiny 1..2 line gaps; keep those lines instead.
	for i := 0; i < total; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		if j-i < 3 {
			for k := i; k < j; k++ {
				keep[k] = true
			}
		}
		i = j
	}
	omittedTotal := 0
	for i := 0; i < total; i++ {
		if !keep[i] {
			omittedTotal++
		}
	}
	if omittedTotal == 0 {
		return skelCandidate
	}
	out := make([]string, 0, total-omittedTotal+16)
	out = append(out, fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与结构签名，原 %d 行 / %d 字，已折叠 %d 行细节；如需细节可按行号重读]", total, origRunes, omittedTotal))
	for i := 0; i < total; {
		if keep[i] {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		startLine := i + 1
		endLine := j
		if ln, ok := parseNumberedLineNo(lines[i]); ok {
			startLine = ln
		}
		if ln, ok := parseNumberedLineNo(lines[j-1]); ok {
			endLine = ln
		}
		out = append(out, fmt.Sprintf("... [omitted %d lines (L%d-L%d)] ...", j-i, startLine, endLine))
		i = j
	}
	fallback := strings.Join(out, "\n")
	if skelCandidate != "" && len(skelCandidate) <= len(fallback) {
		return skelCandidate
	}
	return fallback
}

func isNDJSONLineCandidate(trimmed string) bool {
	if len(trimmed) < 2 {
		return false
	}
	return (trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}') ||
		(trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']')
}

func normalizeLogSignatureText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	inDigits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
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

var ndjsonClassifierKeys = []string{
	"level", "severity", "lvl", "type", "event", "kind", "action", "op",
	"method", "path", "route", "service", "component", "module",
	"status", "status_code", "code", "ok", "success",
	"error", "err", "msg", "message", "note", "reason", "state", "stage", "phase",
}

const (
	ndjFieldLevel = iota
	ndjFieldSeverity
	ndjFieldLvl
	ndjFieldType
	ndjFieldEvent
	ndjFieldKind
	ndjFieldAction
	ndjFieldOp
	ndjFieldMethod
	ndjFieldPath
	ndjFieldRoute
	ndjFieldService
	ndjFieldComponent
	ndjFieldModule
	ndjFieldStatus
	ndjFieldStatusCode
	ndjFieldCode
	ndjFieldOk
	ndjFieldSuccess
	ndjFieldError
	ndjFieldErr
	ndjFieldMsg
	ndjFieldMessage
	ndjFieldNote
	ndjFieldReason
	ndjFieldState
	ndjFieldStage
	ndjFieldPhase
	ndjFieldException
	ndjFieldTraceback
	ndjFieldStack
	ndjFieldCount
)

var (
	rawJSONTrue  = json.RawMessage("true")
	rawJSONFalse = json.RawMessage("false")

	ndjsonErrLevelFields   = [...]int{ndjFieldLevel, ndjFieldSeverity, ndjFieldLvl}
	ndjsonErrStatusFields  = [...]int{ndjFieldStatus, ndjFieldStatusCode}
	ndjsonErrBoolFields    = [...]int{ndjFieldOk, ndjFieldSuccess}
	ndjsonErrPayloadFields = [...]int{ndjFieldError, ndjFieldErr, ndjFieldException, ndjFieldTraceback, ndjFieldStack}

	ndjsonClassifierFieldIDs = [...]int{
		ndjFieldLevel, ndjFieldSeverity, ndjFieldLvl, ndjFieldType, ndjFieldEvent,
		ndjFieldKind, ndjFieldAction, ndjFieldOp, ndjFieldMethod, ndjFieldPath,
		ndjFieldRoute, ndjFieldService, ndjFieldComponent, ndjFieldModule,
		ndjFieldStatus, ndjFieldStatusCode, ndjFieldCode, ndjFieldOk, ndjFieldSuccess,
		ndjFieldError, ndjFieldErr, ndjFieldMsg, ndjFieldMessage, ndjFieldNote,
		ndjFieldReason, ndjFieldState, ndjFieldStage, ndjFieldPhase,
	}
)

func ndjsonFieldIDFromBytes(k []byte) int {
	switch string(k) {
	case "level":
		return ndjFieldLevel
	case "severity":
		return ndjFieldSeverity
	case "lvl":
		return ndjFieldLvl
	case "type":
		return ndjFieldType
	case "event":
		return ndjFieldEvent
	case "kind":
		return ndjFieldKind
	case "action":
		return ndjFieldAction
	case "op":
		return ndjFieldOp
	case "method":
		return ndjFieldMethod
	case "path":
		return ndjFieldPath
	case "route":
		return ndjFieldRoute
	case "service":
		return ndjFieldService
	case "component":
		return ndjFieldComponent
	case "module":
		return ndjFieldModule
	case "status":
		return ndjFieldStatus
	case "status_code":
		return ndjFieldStatusCode
	case "code":
		return ndjFieldCode
	case "ok":
		return ndjFieldOk
	case "success":
		return ndjFieldSuccess
	case "error":
		return ndjFieldError
	case "err":
		return ndjFieldErr
	case "msg":
		return ndjFieldMsg
	case "message":
		return ndjFieldMessage
	case "note":
		return ndjFieldNote
	case "reason":
		return ndjFieldReason
	case "state":
		return ndjFieldState
	case "stage":
		return ndjFieldStage
	case "phase":
		return ndjFieldPhase
	case "exception":
		return ndjFieldException
	case "traceback":
		return ndjFieldTraceback
	case "stack":
		return ndjFieldStack
	default:
		return -1
	}
}

type ndjsonObjCapture struct {
	keySpans  [][2]int
	unescKeys []string
	keyOrder  []int
	rawData   []byte
	fields    [ndjFieldCount]json.RawMessage
	has       [ndjFieldCount]bool
}

func (c *ndjsonObjCapture) keyBytes(idx int) []byte {
	sp := c.keySpans[idx]
	if sp[0] >= 0 {
		return c.rawData[sp[0]:sp[1]]
	}
	return []byte(c.unescKeys[-sp[0]-1])
}

func (c *ndjsonObjCapture) UnmarshalJSON(data []byte) error {
	// encoding/json has already validated data as a single valid JSON object.
	c.keySpans = c.keySpans[:0]
	c.unescKeys = c.unescKeys[:0]
	c.has = [ndjFieldCount]bool{}
	c.rawData = data

	i := 1
	limit := len(data) - 1
	for i < limit {
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i >= limit {
			break
		}
		if data[i] == ',' {
			i++
			for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
				i++
			}
			if i >= limit {
				break
			}
		}
		keyQuoteStart := i
		i++
		kStart := i
		hasEsc := false
		for i < limit {
			b := data[i]
			if b == '\\' {
				hasEsc = true
				i += 2
				continue
			}
			if b == '"' {
				break
			}
			i++
		}
		kEnd := i
		if i < limit {
			i++
		}
		fIdx := -1
		if !hasEsc {
			c.keySpans = append(c.keySpans, [2]int{kStart, kEnd})
			fIdx = ndjsonFieldIDFromBytes(data[kStart:kEnd])
		} else {
			var ks string
			if err := json.Unmarshal(data[keyQuoteStart:kEnd+1], &ks); err != nil {
				return err
			}
			c.unescKeys = append(c.unescKeys, ks)
			c.keySpans = append(c.keySpans, [2]int{-len(c.unescKeys), 0})
			fIdx = ndjsonFieldIDFromBytes([]byte(ks))
		}
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i < limit && data[i] == ':' {
			i++
		}
		for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		vStart := i
		switch data[i] {
		case '"':
			i++
			for i < limit {
				b := data[i]
				if b == '\\' {
					i += 2
					continue
				}
				if b == '"' {
					i++
					break
				}
				i++
			}
		case '{', '[':
			depth := 0
			inStr := false
			for i < limit {
				b := data[i]
				if inStr {
					if b == '\\' {
						i += 2
						continue
					}
					if b == '"' {
						inStr = false
					}
					i++
					continue
				}
				if b == '"' {
					inStr = true
				} else if b == '{' || b == '[' {
					depth++
				} else if b == '}' || b == ']' {
					depth--
					if depth == 0 {
						i++
						break
					}
				}
				i++
			}
		default:
			for i < limit {
				b := data[i]
				if b == ',' || b == '}' || b == ' ' || b == '\t' || b == '\r' || b == '\n' {
					break
				}
				i++
			}
		}
		if fIdx >= 0 {
			c.fields[fIdx] = data[vStart:i]
			c.has[fIdx] = true
		}
	}
	return nil
}

type ndjsonArrCounter struct {
	count int
}

func (a *ndjsonArrCounter) UnmarshalJSON(data []byte) error {
	// encoding/json has already validated data as a single valid JSON array.
	i := 1
	limit := len(data) - 1
	for i < limit && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
		i++
	}
	if i >= limit {
		a.count = 0
		return nil
	}
	count := 1
	depth := 0
	inStr := false
	for i < limit {
		b := data[i]
		if inStr {
			if b == '\\' {
				i += 2
				continue
			}
			if b == '"' {
				inStr = false
			}
			i++
			continue
		}
		switch b {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 0 {
				count++
			}
		}
		i++
	}
	a.count = count
	return nil
}

func rawJSONStringToBuf(raw json.RawMessage, buf []byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return buf[:0], false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return append(buf[:0], inner...), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return buf[:0], false
	}
	return append(buf[:0], s...), true
}

func isNDJSONErrorLevelBytes(b []byte) bool {
	trimmed := bytes.TrimSpace(b)
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] >= 0x80 {
			switch strings.ToLower(string(trimmed)) {
			case "error", "err", "fatal", "panic", "critical", "crit", "alert", "emerg", "fail", "failed":
				return true
			default:
				return false
			}
		}
	}
	s := string(trimmed)
	switch len(trimmed) {
	case 3:
		return strings.EqualFold(s, "err")
	case 4:
		return strings.EqualFold(s, "fail") || strings.EqualFold(s, "crit")
	case 5:
		return strings.EqualFold(s, "error") || strings.EqualFold(s, "fatal") ||
			strings.EqualFold(s, "panic") || strings.EqualFold(s, "alert") ||
			strings.EqualFold(s, "emerg")
	case 6:
		return strings.EqualFold(s, "failed")
	case 8:
		return strings.EqualFold(s, "critical")
	default:
		return false
	}
}

func isNDJSONErrorRecordCapture(c *ndjsonObjCapture, strBuf []byte) (bool, []byte) {
	for _, fid := range ndjsonErrLevelFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) >= 2 && raw[0] == '"' {
				var okStr bool
				strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
				if okStr && isNDJSONErrorLevelBytes(strBuf) {
					return true, strBuf
				}
			}
		}
	}
	for _, fid := range ndjsonErrStatusFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) > 0 && (raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')) {
				if iv, err := strconv.ParseInt(string(raw), 10, 64); err == nil && iv >= 400 {
					return true, strBuf
				}
			}
		}
	}
	for _, fid := range ndjsonErrBoolFields {
		if c.has[fid] {
			if bytes.Equal(c.fields[fid], rawJSONFalse) {
				return true, strBuf
			}
		}
	}
	for _, fid := range ndjsonErrPayloadFields {
		if c.has[fid] {
			raw := c.fields[fid]
			if len(raw) >= 2 && raw[0] == '"' {
				var okStr bool
				strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
				if okStr && len(bytes.TrimSpace(strBuf)) > 0 {
					return true, strBuf
				}
			} else if len(raw) >= 2 && raw[0] == '{' && raw[len(raw)-1] == '}' {
				if len(bytes.TrimSpace(raw[1:len(raw)-1])) > 0 {
					return true, strBuf
				}
			}
		}
	}
	return false, strBuf
}

func appendNormalizedLogSignature(dst, s []byte) []byte {
	inDigits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if !inDigits {
				dst = append(dst, '#')
				inDigits = true
			}
			continue
		}
		inDigits = false
		dst = append(dst, c)
	}
	return dst
}

func isNDJSONLabelField(fid int) bool {
	switch fid {
	case ndjFieldLevel, ndjFieldSeverity, ndjFieldStatus, ndjFieldComponent, ndjFieldService, ndjFieldEvent, ndjFieldType:
		return true
	default:
		return false
	}
}

func appendNDJSONObjectSignature(c *ndjsonObjCapture, isErr bool, sigBuf, strBuf []byte) (int, []byte, []byte) {
	numKeys := len(c.keySpans)
	c.keyOrder = c.keyOrder[:0]
	for i := 0; i < numKeys; i++ {
		c.keyOrder = append(c.keyOrder, i)
	}
	if numKeys <= 32 {
		for i := 1; i < numKeys; i++ {
			cur := c.keyOrder[i]
			curB := c.keyBytes(cur)
			j := i - 1
			for j >= 0 && bytes.Compare(c.keyBytes(c.keyOrder[j]), curB) > 0 {
				c.keyOrder[j+1] = c.keyOrder[j]
				j--
			}
			c.keyOrder[j+1] = cur
		}
	} else {
		sort.Slice(c.keyOrder, func(i, j int) bool {
			return bytes.Compare(c.keyBytes(c.keyOrder[i]), c.keyBytes(c.keyOrder[j])) < 0
		})
	}

	sigBuf = append(sigBuf[:0], "obj:"...)
	uniqueKeys := 0
	var prevKey []byte
	for _, idx := range c.keyOrder {
		kb := c.keyBytes(idx)
		if uniqueKeys > 0 && bytes.Equal(kb, prevKey) {
			continue
		}
		if uniqueKeys > 0 {
			sigBuf = append(sigBuf, 0)
		}
		sigBuf = append(sigBuf, kb...)
		prevKey = kb
		uniqueKeys++
	}
	for i, fid := range ndjsonClassifierFieldIDs {
		if !c.has[fid] {
			continue
		}
		raw := c.fields[fid]
		if len(raw) == 0 {
			continue
		}
		k := ndjsonClassifierKeys[i]
		switch {
		case raw[0] == '"':
			var okStr bool
			strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
			if !okStr {
				continue
			}
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, 0)
			if !isErr && (fid == ndjFieldMsg || fid == ndjFieldMessage || fid == ndjFieldNote || fid == ndjFieldReason) {
				sigBuf = appendNormalizedLogSignature(sigBuf, strBuf)
			} else {
				sigBuf = append(sigBuf, strBuf...)
			}
		case bytes.Equal(raw, rawJSONTrue):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, "\x00true"...)
		case bytes.Equal(raw, rawJSONFalse):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, "\x00false"...)
		case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
			sigBuf = append(sigBuf, 1)
			sigBuf = append(sigBuf, k...)
			sigBuf = append(sigBuf, 0)
			sigBuf = append(sigBuf, raw...)
		}
	}
	return uniqueKeys, sigBuf, strBuf
}

func buildNDJSONObjectLabel(c *ndjsonObjCapture, keysCount int, lblBuf, strBuf []byte) ([]byte, []byte) {
	lblBuf = lblBuf[:0]
	lblCount := 0
	for i, fid := range ndjsonClassifierFieldIDs {
		if lblCount >= 3 {
			break
		}
		if !isNDJSONLabelField(fid) || !c.has[fid] {
			continue
		}
		raw := c.fields[fid]
		if len(raw) == 0 {
			continue
		}
		var val []byte
		switch {
		case raw[0] == '"':
			var okStr bool
			strBuf, okStr = rawJSONStringToBuf(raw, strBuf)
			if !okStr {
				continue
			}
			val = strBuf
		case bytes.Equal(raw, rawJSONTrue):
			val = rawJSONTrue
		case bytes.Equal(raw, rawJSONFalse):
			val = rawJSONFalse
		case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
			val = raw
		default:
			continue
		}
		if len(lblBuf) > 0 {
			lblBuf = append(lblBuf, ' ')
		}
		lblBuf = append(lblBuf, ndjsonClassifierKeys[i]...)
		lblBuf = append(lblBuf, '=')
		lblBuf = append(lblBuf, val...)
		lblCount++
	}
	if len(lblBuf) == 0 {
		lblBuf = strconv.AppendInt(lblBuf, int64(keysCount), 10)
		lblBuf = append(lblBuf, " keys"...)
	}
	return lblBuf, strBuf
}

func distillNDJSONRun(lines []string) ([]string, int) {
	n := len(lines)
	if n < 6 {
		return nil, 0
	}
	type parsedRec struct {
		sigID int
		isErr bool
	}
	recs := make([]parsedRec, n)
	sigToID := make(map[string]int, 8)
	labels := make([]string, 0, 8)

	var objCap ndjsonObjCapture
	var arrCap ndjsonArrCounter
	var lineBuf, sigBuf, strBuf, lblBuf []byte

	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if !isNDJSONLineCandidate(t) {
			return nil, 0
		}
		lineBuf = append(lineBuf[:0], t...)
		isErr := false
		uniqueKeys := 0
		if t[0] == '{' {
			if err := json.Unmarshal(lineBuf, &objCap); err != nil {
				return nil, 0
			}
			isErr, strBuf = isNDJSONErrorRecordCapture(&objCap, strBuf)
			uniqueKeys, sigBuf, strBuf = appendNDJSONObjectSignature(&objCap, isErr, sigBuf, strBuf)
		} else {
			if err := json.Unmarshal(lineBuf, &arrCap); err != nil {
				return nil, 0
			}
			sigBuf = append(sigBuf[:0], "arr:"...)
			sigBuf = strconv.AppendInt(sigBuf, int64(arrCap.count), 10)
		}

		sigID, exists := sigToID[string(sigBuf)]
		if !exists {
			if t[0] == '{' {
				lblBuf, strBuf = buildNDJSONObjectLabel(&objCap, uniqueKeys, lblBuf, strBuf)
			} else {
				lblBuf = append(lblBuf[:0], "array["...)
				lblBuf = strconv.AppendInt(lblBuf, int64(arrCap.count), 10)
				lblBuf = append(lblBuf, ']')
			}
			sigID = len(labels)
			sigToID[string(sigBuf)] = sigID
			labels = append(labels, string(lblBuf))
		}
		recs[i] = parsedRec{
			sigID: sigID,
			isErr: isErr,
		}
	}

	keep := make([]bool, n)
	keep[0] = true
	keep[n-1] = true
	errSigCount := make([]int, len(labels))
	normSigCount := make([]int, len(labels))
	keptErrUnique := 0
	keptNormUnique := 0
	for i := 0; i < n; i++ {
		r := recs[i]
		if r.isErr {
			errSigCount[r.sigID]++
			if errSigCount[r.sigID] <= 2 && keptErrUnique < 25 {
				if errSigCount[r.sigID] == 1 {
					keptErrUnique++
				}
				keep[i] = true
			}
		} else {
			normSigCount[r.sigID]++
			if normSigCount[r.sigID] == 1 && keptNormUnique < 12 {
				keptNormUnique++
				keep[i] = true
			}
		}
	}

	// Avoid emitting a fold marker for a single-line gap.
	for i := 0; i < n; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < n && !keep[j] {
			j++
		}
		if j-i < 2 {
			keep[i] = true
		}
		i = j
	}

	foldedTotal := 0
	for i := 0; i < n; i++ {
		if !keep[i] {
			foldedTotal++
		}
	}
	if foldedTotal == 0 {
		return nil, 0
	}

	out := make([]string, 0, n-foldedTotal+8)
	for i := 0; i < n; {
		if keep[i] {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		label := labels[recs[i].sigID]
		for j < n && !keep[j] {
			j++
		}
		out = append(out, fmt.Sprintf("... [folded %d NDJSON records (%s)] ...", j-i, label))
		i = j
	}
	return out, foldedTotal
}

func formatLocSampleList(locs []string) string {
	if len(locs) <= 36 {
		return strings.Join(locs, ", ")
	}
	var b strings.Builder
	for i := 0; i < 15; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(locs[i])
	}
	b.WriteString(", ..., ")
	for i := len(locs) - 10; i < len(locs); i++ {
		if i > len(locs)-10 {
			b.WriteString(", ")
		}
		b.WriteString(locs[i])
	}
	return b.String()
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseCompilerDiagLine(line string) (file, lineCol, code, msg string, ok bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", "", "", false
	}
	// TypeScript: path/file.ts(line,col): error TS2345: message
	for _, marker := range []string{"): error ", "): warning "} {
		if idx := strings.Index(line, marker); idx > 0 {
			openParen := strings.LastIndexByte(line[:idx], '(')
			if openParen > 0 {
				coords := line[openParen+1 : idx]
				if comma := strings.IndexByte(coords, ','); comma > 0 {
					ln := coords[:comma]
					col := coords[comma+1:]
					if isAllASCIIDigits(ln) && isAllASCIIDigits(col) {
						f := line[:openParen]
						if !strings.ContainsAny(f, " \t") && strings.ContainsAny(f, "./\\") {
							rest := line[idx+2:]
							codeVal := ""
							msgVal := rest
							if sp := strings.IndexByte(rest, ' '); sp > 0 {
								afterKind := rest[sp+1:]
								if colon := strings.Index(afterKind, ": "); colon > 0 && colon <= 16 && !strings.ContainsAny(afterKind[:colon], " \t") {
									codeVal = afterKind[:colon]
									msgVal = afterKind[colon+2:]
								}
							}
							return f, ln + ":" + col, codeVal, msgVal, true
						}
					}
				}
			}
		}
	}
	// Go / GCC / Rust / linter: path/file.go:line:col: message  OR  path/file.go:line: message
	// Skip Windows drive-letter colon (e.g. C:\repo\file.go:42:18: ...).
	searchFrom := 0
	if hasWindowsDrivePrefix(line) {
		searchFrom = 2
	}
	relColon1 := strings.IndexByte(line[searchFrom:], ':')
	if relColon1 <= 0 {
		return "", "", "", "", false
	}
	colon1 := searchFrom + relColon1
	f := line[:colon1]
	if strings.ContainsAny(f, " \t") || !strings.ContainsAny(f, "./\\") || strings.HasPrefix(f, "http") {
		return "", "", "", "", false
	}
	rest := line[colon1+1:]
	colon2 := strings.IndexByte(rest, ':')
	if colon2 <= 0 || colon2 > 8 || !isAllASCIIDigits(rest[:colon2]) {
		return "", "", "", "", false
	}
	ln := rest[:colon2]
	afterLn := rest[colon2+1:]
	if len(afterLn) > 0 && afterLn[0] == ' ' {
		return f, ln, "", strings.TrimSpace(afterLn), true
	}
	colon3 := strings.IndexByte(afterLn, ':')
	if colon3 > 0 && colon3 <= 8 && isAllASCIIDigits(afterLn[:colon3]) {
		col := afterLn[:colon3]
		afterCol := afterLn[colon3+1:]
		if len(afterCol) > 0 && afterCol[0] == ' ' {
			return f, ln + ":" + col, "", strings.TrimSpace(afterCol), true
		}
	}
	if sp := strings.IndexByte(afterLn, ' '); sp > 0 && sp <= 8 && isAllASCIIDigits(afterLn[:sp]) {
		col := afterLn[:sp]
		afterCol := afterLn[sp:]
		if strings.HasPrefix(afterCol, " - error ") || strings.HasPrefix(afterCol, " - warning ") {
			msgVal := strings.TrimSpace(afterCol)
			codeVal := ""
			if sp2 := strings.IndexByte(msgVal[2:], ' '); sp2 > 0 {
				afterKind := msgVal[2+sp2+1:]
				if colon := strings.Index(afterKind, ": "); colon > 0 && colon <= 16 && !strings.ContainsAny(afterKind[:colon], " \t") {
					codeVal = afterKind[:colon]
					msgVal = afterKind[colon+2:]
				}
			}
			return f, ln + ":" + col, codeVal, msgVal, true
		}
	}
	return "", "", "", "", false
}

func isJSStackFrameLine(line string) bool {
	if len(line) < 6 || (line[0] != ' ' && line[0] != '\t') {
		return false
	}
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "at ")
}

func parseJSStackFrame(line string) (isDep bool, normKey string, loc string) {
	trimmed := strings.TrimSpace(line)
	isDep = strings.Contains(trimmed, "node_modules/") ||
		strings.Contains(trimmed, "node_modules\\") ||
		strings.Contains(trimmed, "(node:") ||
		strings.Contains(trimmed, "internal/") ||
		strings.Contains(trimmed, "<anonymous>") ||
		strings.Contains(trimmed, "webpack://") ||
		strings.Contains(trimmed, "webpack-internal:///") ||
		strings.Contains(trimmed, "/.vite/") ||
		strings.Contains(trimmed, "/.next/") ||
		strings.Contains(trimmed, "/.pnpm/")
	// Strip trailing :line:col (with optional closing ')') so recursive/repeated frames share normKey.
	s := trimmed
	suffix := ""
	if strings.HasSuffix(s, ")") {
		s = s[:len(s)-1]
		suffix = ")"
	}
	lastColon := strings.LastIndexByte(s, ':')
	if lastColon > 0 && isAllASCIIDigits(s[lastColon+1:]) {
		prevColon := strings.LastIndexByte(s[:lastColon], ':')
		if prevColon > 0 && isAllASCIIDigits(s[prevColon+1:lastColon]) {
			loc = s[prevColon+1:]
			normKey = s[:prevColon] + suffix
			return isDep, normKey, loc
		}
		loc = s[lastColon+1:]
		normKey = s[:lastColon] + suffix
		return isDep, normKey, loc
	}
	return isDep, trimmed, ""
}

func isGoStackFramePair(lines []string, idx int) bool {
	if idx+1 >= len(lines) {
		return false
	}
	call := lines[idx]
	fileLine := lines[idx+1]
	if call == "" || call[0] == ' ' || call[0] == '\t' || call[0] == '#' || call[0] == '[' {
		return false
	}
	if strings.HasPrefix(call, "panic:") || strings.HasPrefix(call, "goroutine ") || strings.HasPrefix(call, "exit status ") {
		return false
	}
	if !strings.Contains(call, "(") || !strings.Contains(call, ".") {
		return false
	}
	if !strings.HasPrefix(fileLine, "\t") {
		return false
	}
	return strings.Contains(fileLine, ".go:")
}

func parseGoStackFramePair(call, fileLine string) (isStdlib bool, normCall, filePath, lineNo string) {
	for _, pfx := range []string{"runtime.", "runtime/", "testing.", "net/http.", "sync.", "syscall.", "internal/", "os.", "io.", "reflect."} {
		if strings.HasPrefix(call, pfx) {
			isStdlib = true
			break
		}
	}
	funcPart := call
	if paren := strings.IndexByte(call, '('); paren >= 0 {
		// Handle receiver like (*Router).HandleRequest0(0x...)
		if closeP := strings.Index(call[paren:], ")."); closeP >= 0 {
			nextParen := strings.IndexByte(call[paren+closeP+2:], '(')
			if nextParen >= 0 {
				funcPart = call[:paren+closeP+2+nextParen]
			}
		} else {
			funcPart = call[:paren]
		}
	}
	// Trim trailing digits on symbol name so HandleRequest0..31 fold together.
	end := len(funcPart)
	for end > 0 && funcPart[end-1] >= '0' && funcPart[end-1] <= '9' {
		end--
	}
	if end > 0 && end < len(funcPart) {
		normCall = funcPart[:end] + "*"
	} else {
		normCall = funcPart
	}
	trimmedFile := strings.TrimSpace(fileLine)
	if sp := strings.IndexByte(trimmedFile, ' '); sp > 0 {
		trimmedFile = trimmedFile[:sp]
	}
	if colon := strings.LastIndexByte(trimmedFile, ':'); colon > 0 && isAllASCIIDigits(trimmedFile[colon+1:]) {
		filePath = trimmedFile[:colon]
		lineNo = trimmedFile[colon+1:]
	} else {
		filePath = trimmedFile
	}
	return isStdlib, normCall, filePath, lineNo
}

func leadingIndentCols(line string) int {
	cols := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			cols++
		case '\t':
			cols += 4 - (cols % 4)
		default:
			return cols
		}
	}
	return cols
}

func foldStackTracesInLines(lines []string) ([]string, int) {
	out := make([]string, 0, len(lines))
	folded := 0
	for i := 0; i < len(lines); {
		// 0) Python traceback block ("Traceback (most recent call last):")
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "Traceback (most recent call last):") {
			type pyFrame struct {
				fileLine string
				body     []string
				isDep    bool
			}
			var frames []pyFrame
			j := i + 1
			for j < len(lines) && isPythonTracebackFileLine(lines[j]) {
				fileLine := lines[j]
				fileIndent := leadingIndentCols(fileLine)
				b := j + 1
				var body []string
				for b < len(lines) {
					nxt := lines[b]
					if isPythonTracebackFileLine(nxt) {
						break
					}
					trimmedNxt := strings.TrimSpace(nxt)
					if trimmedNxt == "" || leadingIndentCols(nxt) <= fileIndent ||
						strings.HasPrefix(trimmedNxt, "... [folded ") ||
						strings.HasPrefix(trimmedNxt, "[Previous line repeated ") {
						break
					}
					if isPythonCaretLine(nxt) {
						folded++
					} else {
						body = append(body, nxt)
					}
					b++
				}
				frames = append(frames, pyFrame{
					fileLine: fileLine,
					body:     body,
					isDep:    isPythonDepFrame(fileLine),
				})
				j = b
			}
			if len(frames) > 0 {
				out = append(out, lines[i])
				frameIndent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))] + "  "
				for k := 0; k < len(frames); {
					if frames[k].isDep {
						m := k + 1
						for m < len(frames) && frames[m].isDep {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].fileLine)
							out = append(out, frames[k].body...)
							if m == len(frames) && m-k >= 4 {
								out = append(out, fmt.Sprintf("%s... [folded %d site-packages/stdlib frames] ...", frameIndent, m-k-2))
								out = append(out, frames[m-1].fileLine)
								out = append(out, frames[m-1].body...)
								folded += m - k - 2
							} else {
								out = append(out, fmt.Sprintf("%s... [folded %d site-packages/stdlib frames] ...", frameIndent, m-k-1))
								folded += m - k - 1
							}
							k = m
							continue
						}
					}
					out = append(out, frames[k].fileLine)
					out = append(out, frames[k].body...)
					k++
				}
				i = j
				continue
			}
		}

		// 1) JS/TS stack frame run (>= 4 consecutive "    at " frames)
		if isJSStackFrameLine(lines[i]) {
			j := i + 1
			for j < len(lines) && isJSStackFrameLine(lines[j]) {
				j++
			}
			if j-i >= 4 {
				type jsFrame struct {
					raw   string
					isDep bool
					key   string
					loc   string
				}
				frames := make([]jsFrame, j-i)
				for k := i; k < j; k++ {
					isDep, key, loc := parseJSStackFrame(lines[k])
					frames[k-i] = jsFrame{raw: lines[k], isDep: isDep, key: key, loc: loc}
				}
				for k := 0; k < len(frames); {
					if frames[k].isDep {
						m := k + 1
						for m < len(frames) && frames[m].isDep {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].raw, fmt.Sprintf("    ... [folded %d node_modules/runtime frames] ...", m-k-1))
							folded += m - k - 1
							k = m
							continue
						}
					}
					m := k + 1
					for m < len(frames) && !frames[m].isDep && frames[m].key == frames[k].key {
						m++
					}
					if m-k >= 3 {
						locs := make([]string, 0, m-k-2)
						for x := k + 1; x < m-1; x++ {
							if frames[x].loc != "" {
								locs = append(locs, frames[x].loc)
							}
						}
						out = append(out, frames[k].raw)
						if len(locs) > 0 {
							out = append(out, fmt.Sprintf("    ... [folded %d similar frames (%s) at %s (%d total)] ...", m-k-2, frames[k].key, formatLocSampleList(locs), m-k))
						} else {
							out = append(out, fmt.Sprintf("    ... [folded %d repeated frames (%s)] ...", m-k-2, frames[k].key))
						}
						out = append(out, frames[m-1].raw)
						folded += m - k - 2
						k = m
						continue
					}
					for x := k; x < m; x++ {
						out = append(out, frames[x].raw)
					}
					k = m
				}
				i = j
				continue
			}
		}

		// 2) Go panic/goroutine stack frame pairs (>= 4 consecutive pairs)
		if isGoStackFramePair(lines, i) {
			j := i + 2
			for isGoStackFramePair(lines, j) {
				j += 2
			}
			pairCount := (j - i) / 2
			if pairCount >= 4 {
				type goFrame struct {
					call     string
					fileLine string
					isStdlib bool
					normCall string
					filePath string
					lineNo   string
				}
				frames := make([]goFrame, 0, pairCount)
				for k := i; k < j; k += 2 {
					isStd, norm, fp, ln := parseGoStackFramePair(lines[k], lines[k+1])
					frames = append(frames, goFrame{
						call: lines[k], fileLine: lines[k+1],
						isStdlib: isStd, normCall: norm, filePath: fp, lineNo: ln,
					})
				}
				for k := 0; k < len(frames); {
					if frames[k].isStdlib {
						m := k + 1
						for m < len(frames) && frames[m].isStdlib {
							m++
						}
						if m-k >= 3 {
							out = append(out, frames[k].call, frames[k].fileLine, fmt.Sprintf("... [folded %d runtime/stdlib frames] ...", m-k-1))
							folded += m - k - 1
							k = m
							continue
						}
					}
					m := k + 1
					for m < len(frames) && !frames[m].isStdlib && frames[m].normCall == frames[k].normCall && frames[m].filePath == frames[k].filePath {
						m++
					}
					if m-k >= 4 {
						locs := make([]string, 0, m-k-3)
						for x := k + 2; x < m-1; x++ {
							if frames[x].lineNo != "" {
								locs = append(locs, frames[x].lineNo)
							}
						}
						out = append(out,
							frames[k].call, frames[k].fileLine,
							frames[k+1].call, frames[k+1].fileLine,
						)
						if len(locs) > 0 {
							out = append(out, fmt.Sprintf("... [folded %d similar %s frames in %s at lines %s (%d total)] ...", m-k-3, frames[k].normCall, frames[k].filePath, formatLocSampleList(locs), m-k))
						} else {
							out = append(out, fmt.Sprintf("... [folded %d similar %s frames in %s] ...", m-k-3, frames[k].normCall, frames[k].filePath))
						}
						out = append(out, frames[m-1].call, frames[m-1].fileLine)
						folded += m - k - 3
						k = m
						continue
					}
					for x := k; x < m; x++ {
						out = append(out, frames[x].call, frames[x].fileLine)
					}
					k = m
				}
				i = j
				continue
			}
		}

		out = append(out, lines[i])
		i++
	}
	return out, folded
}

func isPipProgressBarLine(t string) bool {
	if !strings.HasPrefix(t, "━━") {
		return false
	}
	for _, r := range t {
		switch {
		case r == '━' || r == ' ' || r == '.' || r == '/' || r == ':' || r == '-' || r == '%':
		case r >= '0' && r <= '9':
		case r == 'k' || r == 'M' || r == 'G' || r == 'B' || r == 's' || r == 'e' || r == 't' || r == 'a' || r == 'i' || r == 'n' || r == 'f':
		default:
			return false
		}
	}
	return true
}

func isPnpmPlusBarLine(t string) bool {
	if len(t) < 8 || t[0] != '+' {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '+' && t[i] != '-' {
			return false
		}
	}
	return true
}

func hasFoldStopPrefixCI(t string) bool {
	// Reject error/warning lines without allocating strings.ToLower(t).
	if (len(t) >= 5 && strings.EqualFold(t[:5], "error")) ||
		(len(t) >= 4 && strings.EqualFold(t[:4], "warn")) ||
		(len(t) >= 7 && strings.EqualFold(t[:7], "npm err")) ||
		(len(t) >= 8 && strings.EqualFold(t[:8], "npm warn")) ||
		strings.HasPrefix(t, "ERR_PNPM_") {
		return true
	}
	for i := 0; i+8 <= len(t); i++ {
		if t[i] == ':' && t[i+1] == ' ' {
			if i+8 <= len(t) && strings.EqualFold(t[i:i+8], ": error:") {
				return true
			}
			if i+10 <= len(t) && strings.EqualFold(t[i:i+10], ": warning:") {
				return true
			}
		}
	}
	return false
}

func isValidPkgIdentChars(s string, allowAtSlash bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		if allowAtSlash && (c == '@' || c == '/') {
			continue
		}
		return false
	}
	return true
}

func isUVSummaryLine(t string) bool {
	lower := strings.ToLower(t)
	return (strings.Contains(lower, " package in ") || strings.Contains(lower, " packages in "))
}

func isUVPkgDiffLine(t string) bool {
	if len(t) < 6 || (t[0] != '+' && t[0] != '-' && t[0] != '~') || t[1] != ' ' {
		return false
	}
	rest := strings.TrimSpace(t[2:])
	if rest == "" {
		return false
	}
	tok := rest
	if sp := strings.IndexAny(tok, " \t"); sp > 0 {
		tok = tok[:sp]
	}
	eq := strings.Index(tok, "==")
	if eq <= 0 || eq+2 >= len(tok) {
		return false
	}
	pkg := tok[:eq]
	ver := tok[eq+2:]
	if !isValidPkgIdentChars(pkg, false) {
		return false
	}
	return (ver[0] >= '0' && ver[0] <= '9') || (len(ver) >= 2 && (ver[0] == 'v' || ver[0] == 'V') && ver[1] >= '0' && ver[1] <= '9')
}

func isUVProgressActionLine(t string) bool {
	if isUVSummaryLine(t) {
		return false
	}
	for _, pfx := range [...]string{"Prepared ", "Installed ", "Resolved ", "Built ", "Building ", "Uninstalled ", "Audited "} {
		if strings.HasPrefix(t, pfx) {
			rest := strings.TrimSpace(t[len(pfx):])
			if rest == "" {
				return false
			}
			lower := strings.ToLower(rest)
			if strings.Contains(lower, "error") || strings.Contains(lower, "warn") || strings.Contains(lower, "fail") {
				return false
			}
			return true
		}
	}
	return false
}

func isYarnBerryProgressLine(t string) bool {
	if !strings.HasPrefix(t, "➤ YN0000:") && !strings.HasPrefix(t, "➤ YN0013:") {
		return false
	}
	lower := strings.ToLower(t)
	for _, stop := range [...]string{"done in ", "done with ", "failed", "error", "warn", "exception", "fatal"} {
		if strings.Contains(lower, stop) {
			return false
		}
	}
	return true
}

func isBunInstallLine(t string) bool {
	if strings.HasPrefix(t, "+ ") {
		rest := strings.TrimSpace(t[2:])
		if rest == "" {
			return false
		}
		tok := rest
		if sp := strings.IndexAny(tok, " \t"); sp > 0 {
			tok = tok[:sp]
		}
		at := strings.LastIndexByte(tok, '@')
		if at <= 0 || at+1 >= len(tok) {
			return false
		}
		if tok[0] == '@' {
			slash := strings.IndexByte(tok, '/')
			if slash <= 1 || at <= slash+1 {
				return false
			}
		}
		pkg := tok[:at]
		ver := tok[at+1:]
		if !isValidPkgIdentChars(pkg, true) {
			return false
		}
		c := ver[0]
		if (c >= '0' && c <= '9') || c == '^' || c == '~' {
			return true
		}
		if (c == 'v' || c == 'V') && len(ver) >= 2 && ver[1] >= '0' && ver[1] <= '9' {
			return true
		}
		return strings.HasPrefix(ver, "workspace:") || strings.HasPrefix(ver, "npm:") || strings.HasPrefix(ver, "github:") || strings.HasPrefix(ver, "file:") || strings.HasPrefix(ver, "link:")
	}
	if strings.HasPrefix(t, "installed ") {
		lower := strings.ToLower(t)
		if strings.Contains(lower, "error") || strings.Contains(lower, "warn") || strings.Contains(lower, "fail") {
			return false
		}
		return len(strings.TrimSpace(t[len("installed "):])) > 0
	}
	return false
}

func packageManagerProgressKind(line string) (kind string, ok bool) {
	t := strings.TrimSpace(line)
	if t == "" || hasFoldStopPrefixCI(t) {
		return "", false
	}
	switch {
	case strings.HasPrefix(t, "npm http ") ||
		strings.HasPrefix(t, "npm timing ") ||
		strings.HasPrefix(t, "npm info ") ||
		strings.HasPrefix(t, "npm verbose ") ||
		strings.HasPrefix(t, "npm verb ") ||
		strings.HasPrefix(t, "npm sill ") ||
		strings.HasPrefix(t, "npm silly ") ||
		strings.HasPrefix(t, "reify:") ||
		strings.HasPrefix(t, "idealTree:"):
		return "npm", true
	case strings.HasPrefix(t, "Progress: resolved ") ||
		strings.HasPrefix(t, "Packages are hard linked") ||
		isPnpmPlusBarLine(t) ||
		(strings.Contains(t, "node_modules/") && (strings.HasSuffix(t, "postinstall: Done") || strings.HasSuffix(t, "prepare: Done") || strings.Contains(t, " postinstall$ ") || strings.Contains(t, " prepare$ "))):
		return "pnpm", true
	case isYarnBerryProgressLine(t):
		return "yarn", true
	case isBunInstallLine(t):
		return "bun", true
	case isUVPkgDiffLine(t) || isUVProgressActionLine(t):
		return "uv", true
	case strings.HasPrefix(t, "Collecting ") ||
		strings.HasPrefix(t, "Using cached ") ||
		strings.HasPrefix(t, "Requirement already satisfied: ") ||
		(strings.HasPrefix(t, "Preparing metadata ") && strings.HasSuffix(t, " done")) ||
		(strings.HasPrefix(t, "Getting requirements to build wheel ") && strings.HasSuffix(t, " done")) ||
		(strings.HasPrefix(t, "Building wheel for ") && strings.HasSuffix(t, " done")) ||
		strings.HasPrefix(t, "Created wheel for ") ||
		strings.HasPrefix(t, "Stored in directory: ") ||
		isPipProgressBarLine(t):
		return "pip", true
	case strings.HasPrefix(t, "Compiling ") ||
		strings.HasPrefix(t, "Checking ") ||
		strings.HasPrefix(t, "Downloaded ") ||
		strings.HasPrefix(t, "Fresh ") ||
		strings.HasPrefix(t, "Locking ") ||
		strings.HasPrefix(t, "Updating "):
		return "cargo", true
	case strings.HasPrefix(t, "Downloading ") || strings.HasPrefix(t, "Fetching ") || strings.HasPrefix(t, "Resolving "):
		return "pkg", true
	default:
		return "", false
	}
}

func samePkgProgressGroup(a, b string) (merged string, ok bool) {
	if a == b {
		return a, true
	}
	if a == "pkg" {
		return b, true
	}
	if b == "pkg" {
		return a, true
	}
	return "", false
}

func isValidGolangciLinterName(s string) bool {
	if len(s) < 2 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func parseGolangciLintLine(line string) (file, lineCol, linter, rulePrefix, msg string, ok bool) {
	t := strings.TrimSuffix(line, "\r")
	if !strings.HasSuffix(t, ")") {
		return "", "", "", "", "", false
	}
	f, lc, code, rawMsg, okDiag := parseCompilerDiagLine(t)
	if !okDiag || code != "" || !strings.HasSuffix(f, ".go") {
		return "", "", "", "", "", false
	}
	openParen := strings.LastIndex(rawMsg, " (")
	if openParen <= 0 || openParen+2 >= len(rawMsg)-1 {
		return "", "", "", "", "", false
	}
	lName := rawMsg[openParen+2 : len(rawMsg)-1]
	if !isValidGolangciLinterName(lName) {
		return "", "", "", "", "", false
	}
	body := strings.TrimSpace(rawMsg[:openParen])
	if body == "" {
		return "", "", "", "", "", false
	}
	if colon := strings.Index(body, ": "); colon > 1 && colon <= 24 {
		cand := body[:colon]
		if isGolangciRulePrefix(cand) {
			rulePrefix = cand
		}
	}
	return f, lc, lName, rulePrefix, body, true
}

func isGolangciRulePrefix(s string) bool {
	if len(s) < 2 || len(s) > 24 {
		return false
	}
	if !((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func normalizeGolangciMsg(msg string) string {
	var b strings.Builder
	b.Grow(len(msg))
	inDigits := false
	for i := 0; i < len(msg); {
		c := msg[i]
		if c == '`' || c == '"' || c == '\'' {
			inDigits = false
			end := strings.IndexByte(msg[i+1:], c)
			if end >= 0 && end <= 96 {
				b.WriteByte(c)
				b.WriteByte('*')
				b.WriteByte(c)
				i += end + 2
				continue
			}
		}
		if c >= '0' && c <= '9' {
			if !inDigits {
				b.WriteByte('#')
				inDigits = true
			}
			i++
			continue
		}
		inDigits = false
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func foldGolangciLintDiags(lines []string) ([]string, int) {
	type glEntry struct {
		startIdx int
		endIdx   int
		fileLoc  string
		label    string
		groupID  int
	}
	var entries []glEntry
	var sigToGroup map[string]int
	var groups [][]int

	for i := 0; i < len(lines); {
		f, lc, linter, rulePrefix, body, ok := parseGolangciLintLine(lines[i])
		if !ok {
			i++
			continue
		}
		if sigToGroup == nil {
			sigToGroup = make(map[string]int, 8)
		}
		end := i + 1
		// Capture optional indented source snippet + caret lines immediately after the finding.
		for end < len(lines) && end < i+4 {
			nxt := strings.TrimSuffix(lines[end], "\r")
			if nxt == "" || (nxt[0] != '\t' && !strings.HasPrefix(nxt, "  ")) {
				break
			}
			if _, _, _, _, _, isNext := parseGolangciLintLine(nxt); isNext {
				break
			}
			end++
		}
		var sig, label string
		if rulePrefix != "" {
			sig = linter + "|R|" + rulePrefix
			label = linter + " " + rulePrefix
		} else {
			sig = linter + "|M|" + normalizeGolangciMsg(body)
			label = linter
		}
		gid, exists := sigToGroup[sig]
		if !exists {
			gid = len(groups)
			sigToGroup[sig] = gid
			groups = append(groups, nil)
		}
		idx := len(entries)
		entries = append(entries, glEntry{
			startIdx: i,
			endIdx:   end,
			fileLoc:  f + ":" + lc,
			label:    label,
			groupID:  gid,
		})
		groups[gid] = append(groups[gid], idx)
		i = end
	}
	if len(entries) < 3 {
		return lines, 0
	}
	hasFoldable := false
	for _, grp := range groups {
		if len(grp) >= 3 {
			hasFoldable = true
			break
		}
	}
	if !hasFoldable {
		return lines, 0
	}
	out := make([]string, 0, len(lines))
	folded := 0
	cursor := 0
	for i := 0; i < len(lines); {
		for cursor < len(entries) && entries[cursor].startIdx < i {
			cursor++
		}
		if cursor < len(entries) && entries[cursor].startIdx == i {
			ent := entries[cursor]
			grp := groups[ent.groupID]
			if len(grp) >= 3 {
				if grp[0] == cursor {
					out = append(out, lines[ent.startIdx:ent.endIdx]...)
					locs := make([]string, 0, len(grp)-1)
					for _, gIdx := range grp[1:] {
						locs = append(locs, entries[gIdx].fileLoc)
					}
					out = append(out, fmt.Sprintf("[... +%d more (%s) findings at %s (%d total)]", len(grp)-1, ent.label, formatRustLocList(locs), len(grp)))
					folded += len(grp) - 1
				}
				cursor++
				i = ent.endIdx
				continue
			}
			out = append(out, lines[ent.startIdx:ent.endIdx]...)
			cursor++
			i = ent.endIdx
			continue
		}
		out = append(out, lines[i])
		i++
	}
	return out, folded
}

func foldCompilerDiagsAndRepeats(lines []string) ([]string, int) {
	lines, glFolded := foldGolangciLintDiags(lines)

	type diagEntry struct {
		startIdx int
		endIdx   int
		file     string
		lineCol  string
		code     string
		groupID  int
	}
	var diags []diagEntry
	var sigToGroup map[string]int
	var groups [][]int
	var sigBuf []byte

	for i := 0; i < len(lines); {
		f, lc, code, msg, ok := parseCompilerDiagLine(lines[i])
		if !ok {
			i++
			continue
		}
		if sigToGroup == nil {
			sigToGroup = make(map[string]int, 8)
		}
		sigBuf = append(sigBuf[:0], f...)
		sigBuf = append(sigBuf, '|')
		sigBuf = append(sigBuf, code...)
		sigBuf = append(sigBuf, '|')
		sigBuf = append(sigBuf, msg...)
		end := i + 1
		for end < len(lines) && end < i+32 {
			nxt := lines[end]
			if !strings.HasPrefix(nxt, "  ") || isJSStackFrameLine(nxt) {
				break
			}
			if _, _, _, _, isNextDiag := parseCompilerDiagLine(nxt); isNextDiag {
				break
			}
			sigBuf = append(sigBuf, '\n')
			sigBuf = append(sigBuf, nxt...)
			end++
		}
		gid, exists := sigToGroup[string(sigBuf)]
		if !exists {
			gid = len(groups)
			sigToGroup[string(sigBuf)] = gid
			groups = append(groups, nil)
		}
		diagIdx := len(diags)
		diags = append(diags, diagEntry{
			startIdx: i,
			endIdx:   end,
			file:     f,
			lineCol:  lc,
			code:     code,
			groupID:  gid,
		})
		groups[gid] = append(groups[gid], diagIdx)
		i = end
	}

	out := make([]string, 0, len(lines))
	folded := glFolded
	diagCursor := 0
	for i := 0; i < len(lines); {
		for diagCursor < len(diags) && diags[diagCursor].startIdx < i {
			diagCursor++
		}
		if diagCursor < len(diags) && diags[diagCursor].startIdx == i {
			ent := diags[diagCursor]
			grp := groups[ent.groupID]
			if len(grp) >= 3 {
				if grp[0] == diagCursor {
					var treeFolded int
					out, treeFolded = appendDiagLinesFoldingDeepTree(out, lines, ent.code, ent.startIdx, ent.endIdx)
					folded += treeFolded
					locs := make([]string, 0, len(grp)-1)
					for _, gIdx := range grp[1:] {
						locs = append(locs, diags[gIdx].lineCol)
					}
					label := ent.code
					if label == "" {
						label = "similar diagnostics"
					}
					out = append(out, fmt.Sprintf("[... +%d more %s in %s at %s (%d total)]", len(grp)-1, label, ent.file, formatLocSampleList(locs), len(grp)))
					folded += len(grp) - 1
				}
				diagCursor++
				i = ent.endIdx
				continue
			}
			var treeFolded int
			out, treeFolded = appendDiagLinesFoldingDeepTree(out, lines, ent.code, ent.startIdx, ent.endIdx)
			folded += treeFolded
			diagCursor++
			i = ent.endIdx
			continue
		}

		// Fold alternating Go test RUN/PASS pairs (>= 4 pairs = 8 lines)
		if strings.HasPrefix(lines[i], "=== RUN ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "--- PASS: ") {
			j := i + 2
			for j+1 < len(lines) && strings.HasPrefix(lines[j], "=== RUN ") && strings.HasPrefix(lines[j+1], "--- PASS: ") {
				j += 2
			}
			pairs := (j - i) / 2
			if pairs >= 4 {
				out = append(out,
					lines[i], lines[i+1],
					fmt.Sprintf("... [folded %d passing test cases (%d total)] ...", pairs-2, pairs),
					lines[j-2], lines[j-1],
				)
				folded += (pairs - 2) * 2
				i = j
				continue
			}
		}

		// Fold consecutive exact identical non-empty lines (>= 2 in distill mode)
		if strings.TrimSpace(lines[i]) != "" {
			j := i + 1
			for j < len(lines) && lines[j] == lines[i] {
				j++
			}
			if j-i >= 2 {
				out = append(out, lines[i], fmt.Sprintf("[... repeated %d more times]", j-i-1))
				folded += j - i - 1
				i = j
				continue
			}
		}

		// Fold consecutive package-manager / build progress lines (cargo, pip, uv, npm, pnpm, yarn, bun; >= 4 lines)
		if kind, ok := packageManagerProgressKind(lines[i]); ok {
			mergedKind := kind
			j := i + 1
			for j < len(lines) {
				nextKind, nextOK := packageManagerProgressKind(lines[j])
				if !nextOK {
					break
				}
				nextMerged, same := samePkgProgressGroup(mergedKind, nextKind)
				if !same {
					break
				}
				mergedKind = nextMerged
				j++
			}
			if j-i >= 4 {
				label := "build/install steps"
				switch mergedKind {
				case "cargo":
					label = "cargo build steps"
				case "pip":
					label = "pip install steps"
				case "uv":
					label = "uv install steps"
				case "npm":
					label = "npm install steps"
				case "pnpm":
					label = "pnpm install steps"
				case "yarn":
					label = "yarn install steps"
				case "bun":
					label = "bun install steps"
				}
				out = append(out, lines[i], fmt.Sprintf("... [folded %d %s (%d total)] ...", j-i-2, label, j-i), lines[j-1])
				folded += j - i - 2
				i = j
				continue
			}
		}

		// Fold consecutive parameterized passing/info lines (>= 4 consecutive lines sharing normalized template)
		t := strings.TrimSpace(lines[i])
		isGenericPass := strings.HasPrefix(t, "PASS ") && !hasFoldStopPrefixCI(t) && !strings.Contains(t, "FAIL") && !strings.Contains(t, "ERROR")
		if t != "" && (strings.HasPrefix(t, "✓ ") || strings.HasPrefix(t, "--- PASS: ") || isGenericPass || strings.HasPrefix(t, "⚠ ") || strings.HasPrefix(t, "(!) ") || isFoldableRepeatedLogLine(t)) {
			tmpl := normalizeLogSignatureText(t)
			j := i + 1
			for j < len(lines) {
				nt := strings.TrimSpace(lines[j])
				if nt == "" || normalizeLogSignatureText(nt) != tmpl {
					break
				}
				j++
			}
			if j-i >= 4 {
				out = append(out, lines[i], fmt.Sprintf("... [folded %d similar lines (%d total)] ...", j-i-2, j-i), lines[j-1])
				folded += j - i - 2
				i = j
				continue
			}
		}

		out = append(out, lines[i])
		i++
	}
	return out, folded
}

func hasTSErrorCode(code, header string) bool {
	if len(code) >= 6 && strings.HasPrefix(code, "TS") && isAllASCIIDigits(code[2:]) {
		return true
	}
	pos := 0
	for pos < len(header) {
		rel := strings.Index(header[pos:], "TS")
		if rel < 0 {
			break
		}
		idx := pos + rel
		if idx > 0 {
			prev := header[idx-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' {
				pos = idx + 2
				continue
			}
		}
		d := idx + 2
		for d < len(header) && header[d] >= '0' && header[d] <= '9' {
			d++
		}
		if d-idx >= 6 && (d == len(header) || header[d] == ':' || header[d] == ' ' || header[d] == ')') {
			return true
		}
		pos = idx + 2
	}
	return false
}

func hasTSAssignabilityMarker(line string) bool {
	return strings.Contains(line, "is not assignable to") ||
		strings.Contains(line, "Types of property ") ||
		strings.Contains(line, "Types of parameters ") ||
		strings.Contains(line, "are incompatible") ||
		strings.Contains(line, "is not comparable to") ||
		strings.Contains(line, "has no properties in common with type")
}

func isNonTSCompilerContinuationLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	return strings.HasPrefix(t, "error:") ||
		strings.HasPrefix(t, "error[") ||
		strings.HasPrefix(t, "warning:") ||
		strings.HasPrefix(t, "warning[") ||
		strings.HasPrefix(t, "note:") ||
		strings.HasPrefix(t, "help:") ||
		strings.HasPrefix(t, "--> ") ||
		strings.HasPrefix(t, "| ") ||
		t == "|"
}

func isTSAssignabilityDiagTree(code string, lines []string, start, end int) bool {
	if end-start <= 4 {
		return false
	}
	hasTSCode := hasTSErrorCode(code, lines[start])
	markerCount := 0
	if hasTSAssignabilityMarker(lines[start]) {
		markerCount++
	}
	for k := start + 1; k < end; k++ {
		if isNonTSCompilerContinuationLine(lines[k]) {
			return false
		}
		if hasTSAssignabilityMarker(lines[k]) {
			markerCount++
		}
	}
	if hasTSCode {
		return markerCount >= 1
	}
	return markerCount >= 2
}

func appendDiagLinesFoldingDeepTree(out, lines []string, code string, start, end int) ([]string, int) {
	if !isTSAssignabilityDiagTree(code, lines, start, end) {
		return append(out, lines[start:end]...), 0
	}
	folded := end - start - 3
	out = append(out,
		lines[start],
		lines[start+1],
		fmt.Sprintf("    ... [Babel folded %d nested type-assignability lines] ...", folded),
		lines[end-1],
	)
	return out, folded
}

func distillLogOutputDeterministic(cleaned string, origRunes int) string {
	lines := strings.Split(cleaned, "\n")
	if len(lines) < 10 {
		if strings.Contains(cleaned, "... [Babel 已折叠中间 ") {
			return ""
		}
		runes := []rune(cleaned)
		if len(runes) <= 1300 {
			return ""
		}
		if len(lines) >= 2 {
			hasDiagLine := false
			for _, ln := range lines {
				if isPass4DiagnosticLine(ln) {
					hasDiagLine = true
					break
				}
			}
			if hasDiagLine {
				outLines := make([]string, len(lines))
				foldedAny := false
				for i, ln := range lines {
					lr := []rune(ln)
					if len(lr) > 600 && !isPass4DiagnosticLine(ln) {
						omitted := len(lr) - 400
						outLines[i] = fmt.Sprintf("%s... [Babel 已折叠中间 %d 字] ...%s", string(lr[:240]), omitted, string(lr[len(lr)-160:]))
						foldedAny = true
					} else {
						outLines[i] = ln
					}
				}
				if foldedAny {
					return strings.Join(outLines, "\n")
				}
				// Never fall through to blind raw-rune mid-slicing when diagnostic lines exist:
				// keep first line, last line, and every diagnostic line verbatim, folding contiguous
				// non-diagnostic middle runs (>= 2 lines) or long non-diagnostic lines (> 300 runes);
				// if nothing safe can be folded, fail closed and return intact.
				keepLine := make([]bool, len(lines))
				keepLine[0] = true
				keepLine[len(lines)-1] = true
				for i, ln := range lines {
					if isPass4DiagnosticLine(ln) {
						keepLine[i] = true
					}
				}
				var keptOut []string
				omittedMid := 0
				for i := 0; i < len(lines); {
					if keepLine[i] {
						keptOut = append(keptOut, lines[i])
						i++
						continue
					}
					j := i
					for j < len(lines) && !keepLine[j] {
						j++
					}
					if j-i >= 2 {
						keptOut = append(keptOut, fmt.Sprintf("... [Babel 已折叠中间 %d 行] ...", j-i))
						omittedMid += j - i
					} else {
						keptOut = append(keptOut, lines[i:j]...)
					}
					i = j
				}
				if omittedMid > 0 {
					return strings.Join(keptOut, "\n")
				}
				for i, ln := range lines {
					lr := []rune(ln)
					if len(lr) > 300 && !isPass4DiagnosticLine(ln) {
						omitted := len(lr) - 200
						outLines[i] = fmt.Sprintf("%s... [Babel 已折叠中间 %d 字] ...%s", string(lr[:120]), omitted, string(lr[len(lr)-80:]))
						foldedAny = true
					}
				}
				if foldedAny {
					return strings.Join(outLines, "\n")
				}
				return ""
			}
		}
		omitted := len(runes) - 1200
		return fmt.Sprintf("%s\n... [Babel 已折叠中间 %d 字] ...\n%s", string(runes[:800]), omitted, string(runes[len(runes)-400:]))
	}

	// Pass 1: Line-wise NDJSON/JSONL folding (both pure NDJSON streams and embedded NDJSON runs).
	cur := make([]string, 0, len(lines))
	totalFolded := 0
	pureNDJSON := false
	for i := 0; i < len(lines); {
		if isNDJSONLineCandidate(strings.TrimSpace(lines[i])) {
			j := i
			for j < len(lines) && isNDJSONLineCandidate(strings.TrimSpace(lines[j])) {
				j++
			}
			if j-i >= 6 {
				if foldedRun, count := distillNDJSONRun(lines[i:j]); count > 0 {
					cur = append(cur, foldedRun...)
					totalFolded += count
					if i == 0 && j == len(lines) {
						pureNDJSON = true
					}
					i = j
					continue
				}
			}
		}
		cur = append(cur, lines[i])
		i++
	}
	if pureNDJSON && totalFolded > 0 {
		header := fmt.Sprintf("[Babel NDJSON 蒸馏：原 %d 条记录 / %d 字，保留首尾、唯一结构与异常记录，已折叠 %d 条重复记录]", len(lines), origRunes, totalFolded)
		return header + "\n" + strings.Join(cur, "\n")
	}

	// Pass 2: Stack-trace folding (JS/TS node_modules/runtime/recursive & Go stdlib/repeated frames).
	var stackFolded int
	cur, stackFolded = foldStackTracesInLines(cur)
	totalFolded += stackFolded

	// Pass 2b: Large Markdown table (>2KB) folding outside code fences.
	if len(cleaned) >= 2048 && strings.Contains(cleaned, "|") {
		var tableFolded int
		cur, tableFolded = distillLargeMarkdownTablesLines(cur)
		totalFolded += tableFolded
	}

	// Pass 2c: Test-runner passing-run folding (parallel go test, pytest, cargo test, jest/vitest).
	if strings.Contains(cleaned, "--- PASS:") || strings.Contains(cleaned, "PASSED") || strings.Contains(cleaned, " ... ok") || strings.Contains(cleaned, "✓ ") || strings.Contains(cleaned, "√ ") || strings.Contains(cleaned, "PASS ") || strings.Contains(cleaned, "ok\t") {
		var testFolded int
		cur, testFolded = distillTestRunnerLines(cur)
		totalFolded += testFolded
	}

	// Pass 2d: Anomaly-preserving columnar table folding (kubectl, docker ps, psql/mysql).
	if len(cur) >= 10 && (strings.Contains(cleaned, "  ") || strings.Contains(cleaned, "|")) {
		var colFolded int
		cur, colFolded = distillColumnarTablesLines(cur)
		totalFolded += colFolded
	}

	// Pass 2e: Multi-line Rust/Clippy, ESLint stylish, Ruff, and Biome diagnostic blocks.
	specializedFolded := 0
	blockFolded := 0
	if len(cur) >= 6 && (strings.Contains(cleaned, "--> ") || strings.Contains(cleaned, " error ") || strings.Contains(cleaned, " warning ") ||
		strings.Contains(cleaned, " | ") || strings.Contains(cleaned, " │ ") || strings.Contains(cleaned, "lint/") || strings.Contains(cleaned, "= help:") || strings.Contains(cleaned, "━")) {
		cur, blockFolded = distillCompilerBlocksLines(cur)
		totalFolded += blockFolded
		specializedFolded += blockFolded
	}

	// Pass 2f: kubectl describe / K8s YAML folding (managedFields, last-applied-configuration, Normal events).
	if looksLikeK8sOutput(cleaned) {
		var k8sFolded int
		cur, k8sFolded = distillK8sLines(cur)
		totalFolded += k8sFolded
		specializedFolded += k8sFolded
	}

	// Pass 2g: gh / curl -i / curl -v HTTP dump verbose header folding.
	if looksLikeHTTPDumpLines(cur) {
		var httpFolded int
		cur, httpFolded = distillHTTPDumpLines(cur)
		totalFolded += httpFolded
		specializedFolded += httpFolded
	}

	// Pass 2h: Vite/Next/Rollup asset & route build table folding.
	if looksLikeBundlerTableLines(cur) {
		var bundlerFolded int
		cur, bundlerFolded = distillBundlerTableLines(cur)
		totalFolded += bundlerFolded
		specializedFolded += bundlerFolded
	}

	// Pass 3: Compiler diagnostic deduplication & repeated warning/retry/test folding.
	var diagFolded int
	cur, diagFolded = foldCompilerDiagsAndRepeats(cur)
	totalFolded += diagFolded

	if totalFolded > 0 && (len(cur) < 55 || blockFolded > 0 || (specializedFolded > 0 && len(cur) < 120)) {
		header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
		return header + "\n" + strings.Join(cur, "\n")
	}

	// Pass 3b: Smart long build/test/CI log folding (Head 8 + Tail 12 + ALL diagnostic anchors ±2 context).
	if len(cur) >= logFoldMinLines || len(cleaned) >= logFoldMinBytes {
		curJoined := strings.Join(cur, "\n")
		if foldedLog, okLog, lf := FoldLongBuildOrTestLog(curJoined); okLog && lf >= logFoldMinFoldedLines {
			header := fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与关键诊断行，原 %d 行 / %d 字，已折叠 %d 行]", len(lines), origRunes, lf+totalFolded)
			return header + "\n" + foldedLog
		}
	}

	// Pass 4: Long unstructured log fallback (preserve head, tail, and diagnostic lines).
	total := len(cur)
	if total < 10 {
		if totalFolded > 0 {
			header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
			return header + "\n" + strings.Join(cur, "\n")
		}
		return ""
	}
	keep := make([]bool, total)
	headEnd := distillLogHeadLines
	if headEnd > total {
		headEnd = total
	}
	for i := 0; i < headEnd; i++ {
		keep[i] = true
	}
	tailStart := total - distillLogTailLines
	if tailStart < headEnd {
		tailStart = headEnd
	}
	for i := tailStart; i < total; i++ {
		keep[i] = true
	}
	diagCount := 0
	diagCtxCount := 0
	const distillLogMaxDiagCtxLines = 48
	for i := headEnd; i < tailStart && diagCount < distillLogMaxDiagLines; i++ {
		if !isPass4DiagnosticLine(cur[i]) {
			continue
		}
		if !keep[i] {
			keep[i] = true
			diagCount++
		}
		trimmed := strings.TrimSpace(cur[i])
		// Preserve Go test failure assertions emitted right before "--- FAIL:".
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			for back := i - 1; back >= headEnd && i-back <= 8 && diagCtxCount < distillLogMaxDiagCtxLines; back-- {
				prev := cur[back]
				if len(prev) == 0 || (prev[0] != ' ' && prev[0] != '\t') {
					break
				}
				pt := strings.TrimSpace(prev)
				if pt == "" || strings.HasPrefix(pt, "=== ") || strings.HasPrefix(pt, "--- ") {
					break
				}
				if !keep[back] {
					keep[back] = true
					diagCtxCount++
				}
			}
		}
		// Preserve immediate assertion diffs / compiler continuation lines following failures
		// (e.g. cargo test left:/right:, vitest - Expected/+ Received/❯, tsc indented type reasons).
		if isPass4FailureAnchorLine(cur[i], trimmed) {
			anchorIndent := leadingIndentWidth(cur[i])
			for fwd := i + 1; fwd < tailStart && fwd-i <= 4 && diagCtxCount < distillLogMaxDiagCtxLines; fwd++ {
				nxt := cur[fwd]
				nt := strings.TrimSpace(nxt)
				if nt == "" {
					break
				}
				if isPass4DiagnosticLine(nxt) {
					break
				}
				if isPass4FailureContinuationLine(nxt, nt, anchorIndent) {
					if !keep[fwd] {
						keep[fwd] = true
						diagCtxCount++
					}
					continue
				}
				break
			}
		}
	}
	for i := 0; i < total; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		if j-i < 3 {
			for k := i; k < j; k++ {
				keep[k] = true
			}
		}
		i = j
	}
	omittedTotal := 0
	for i := 0; i < total; i++ {
		if !keep[i] {
			omittedTotal++
		}
	}
	if omittedTotal == 0 {
		if totalFolded > 0 {
			header := fmt.Sprintf("[Babel 历史工具输出蒸馏：原 %d 行 / %d 字，已结构化折叠 %d 处重复诊断与栈帧]", len(lines), origRunes, totalFolded)
			return header + "\n" + strings.Join(cur, "\n")
		}
		return ""
	}
	var out []string
	out = append(out, fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与关键诊断行，原 %d 行 / %d 字，已折叠 %d 行]", len(lines), origRunes, omittedTotal+totalFolded))
	for i := 0; i < total; {
		if keep[i] {
			out = append(out, cur[i])
			i++
			continue
		}
		j := i
		for j < total && !keep[j] {
			j++
		}
		out = append(out, fmt.Sprintf("... [omitted %d lines] ...", j-i))
		i = j
	}
	return strings.Join(out, "\n")
}

func isPass4DiagnosticLine(line string) bool {
	if distillDiagMarkerRE.MatchString(line) {
		return true
	}
	if strings.HasPrefix(line, "E   ") || strings.HasPrefix(line, ">   ") {
		return true
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "● ") || strings.HasPrefix(trimmed, "❯ ") ||
		strings.HasPrefix(trimmed, "× ") || strings.HasPrefix(trimmed, "✖ ") || strings.HasPrefix(trimmed, "! ") ||
		strings.HasPrefix(trimmed, "Expected:") || strings.HasPrefix(trimmed, "Received:") ||
		trimmed == "- Expected" || trimmed == "+ Received" {
		return true
	}
	if _, isFmtB, ok := parseRuffHeaderLine(line); ok && !isFmtB {
		return true
	}
	if _, _, _, ok := parseBiomeHeaderLine(line); ok {
		return true
	}
	if len(trimmed) >= 12 && strings.HasPrefix(trimmed, "____") && strings.HasSuffix(trimmed, "____") {
		return true
	}
	if strings.HasPrefix(trimmed, "---- ") && strings.HasSuffix(trimmed, " stdout ----") {
		return true
	}
	return false
}

func leadingIndentWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			w++
		case '\t':
			w += 4
		default:
			return w
		}
	}
	return w
}

func isPass4FailureAnchorLine(raw, trimmed string) bool {
	if strings.HasPrefix(raw, "E   ") || strings.HasPrefix(trimmed, "● ") ||
		strings.HasPrefix(trimmed, "FAIL ") || strings.HasPrefix(trimmed, "--- FAIL:") ||
		strings.HasPrefix(trimmed, "Expected:") || strings.HasPrefix(trimmed, "Received:") ||
		trimmed == "- Expected" || trimmed == "+ Received" ||
		strings.HasPrefix(trimmed, "Traceback (") ||
		(strings.HasPrefix(trimmed, "---- ") && strings.HasSuffix(trimmed, " stdout ----")) {
		return true
	}
	if _, _, _, _, ok := parseCompilerDiagLine(raw); ok {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, "error:") || strings.Contains(lower, "error[") ||
		strings.Contains(lower, "panic:") || strings.Contains(lower, "panicked at ") ||
		strings.Contains(lower, "assertionerror") || strings.Contains(lower, "assertion ") ||
		strings.Contains(lower, "failed") || strings.Contains(lower, "exception:")
}

func isPass4FailureContinuationLine(raw, trimmed string, anchorIndent int) bool {
	if strings.HasPrefix(trimmed, "❯ ") ||
		strings.HasPrefix(trimmed, "left:") || strings.HasPrefix(trimmed, "right:") ||
		strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "+ ") {
		return true
	}
	return leadingIndentWidth(raw) > anchorIndent
}

func distillToolResultLogOrText(cleaned string, origRunes int) string {
	return distillLogOutputDeterministic(cleaned, origRunes)
}

// DistillOptions controls structural tool-output distillation thresholds.
type DistillOptions struct {
	// Mode controls the minimum savings ratio gate:
	//   - "epoch": require <= 60% of original tokens (>= 40% reduction)
	//   - "aggressive": require <= 75% of original tokens (>= 25% reduction)
	//   - "any": adopt whenever distilled tokens are strictly smaller (< origTok)
	Mode string
	// MinRunes sets the minimum trimmed rune count before distillation runs.
	// Zero defaults to MinToolResultDistillRunes (2000); a negative value disables the floor.
	MinRunes int
	// MaxRatioPct optionally overrides the maximum allowed compTok*100/origTok ratio (1..99).
	MaxRatioPct int
}

// distillToolResultDeterministic performs <1ms structural distillation of oversized
// historical tool_result payloads (large source files, JSON arrays/objects, or long
// build/test logs). It runs strictly after turn/prefix guards and enforces minimum
// token savings gates (>=40% in epoch mode so cache rewrites pay off rapidly; >=25%
// in aggressive mode).
func distillToolResultDeterministic(original, mode string, countTokens TokenCounterFunc) (string, int, int, bool) {
	if mode != "epoch" && mode != "aggressive" {
		return original, 0, 0, false
	}
	return distillToolResultWithOptions(original, countTokens, DistillOptions{
		Mode:     mode,
		MinRunes: minToolResultDistillRunes,
	})
}

func distillToolResultWithOptions(original string, countTokens TokenCounterFunc, opts DistillOptions) (string, int, int, bool) {
	mode := opts.Mode
	if mode != "epoch" && mode != "aggressive" && mode != "any" {
		return original, 0, 0, false
	}
	trimmedOrig := strings.TrimSpace(original)
	if trimmedOrig == "" || strings.HasPrefix(trimmedOrig, "[Babel ") {
		return original, 0, 0, false
	}
	origRunes := utf8.RuneCountInString(trimmedOrig)
	minRunes := opts.MinRunes
	if minRunes == 0 {
		minRunes = minToolResultDistillRunes
	}
	if minRunes > 0 && origRunes < minRunes {
		return original, 0, 0, false
	}
	counter := resolveTokenCounter(countTokens)
	origTok, err := counter(original)
	if err != nil || origTok <= 0 {
		return original, 0, 0, false
	}
	cleaned := cleanToolResultANSIAndCR(original)
	trimmed := strings.TrimSpace(cleaned)

	var distilled string
	if parsed, isValidJSON := parseSingleJSONDocument(trimmed); isValidJSON {
		// Structure-preserving JSON-aware distillation; fail closed to intact valid JSON
		// (NEVER fall through to raw-string head/tail mid-slicing that breaks JSON syntax).
		// Check JSON Schema / OpenAPI structural compaction first so schema arrays like
		// `required` or `enum` stay intact while verbose prose/examples compact cleanly.
		if out, _, ok := distillJSONSchemaOrOpenAPIDoc(parsed, len(trimmed)); ok {
			distilled = out
		} else if out, ok := distillParsedJSONToolResult(parsed, 0); ok {
			distilled = out
		}
	} else {
		distilled = distillTextPayloadDeterministic(cleaned, origRunes)
	}
	if strings.TrimSpace(distilled) == "" || distilled == original {
		return original, origTok, origTok, false
	}
	compTok, err := counter(distilled)
	if err != nil || compTok <= 0 || compTok >= origTok {
		return original, origTok, origTok, false
	}
	maxPct := opts.MaxRatioPct
	if maxPct <= 0 {
		switch mode {
		case "epoch":
			maxPct = 60
		case "aggressive":
			maxPct = 75
		}
	}
	if maxPct > 0 && maxPct < 100 && compTok*100 > origTok*maxPct {
		return original, origTok, origTok, false
	}
	return distilled, origTok, compTok, true
}

func distillTextPayloadDeterministic(cleaned string, origRunes int) string {
	var pooledLinesPtr *[]string
	var lines []string
	defer func() {
		if lines == nil {
			return
		}
		clear(lines)
		if cap(lines) <= maxPooledDistillLines {
			if pooledLinesPtr == nil {
				pooledLinesPtr = new([]string)
			}
			*pooledLinesPtr = lines[:0]
			distillLinesPool.Put(pooledLinesPtr)
		} else if pooledLinesPtr != nil {
			distillLinesPool.Put(pooledLinesPtr)
		}
	}()
	getLines := func() []string {
		if lines == nil {
			var buf []string
			if v := distillLinesPool.Get(); v != nil {
				pooledLinesPtr = v.(*[]string)
				buf = *pooledLinesPtr
			}
			lines = splitLinesInto(cleaned, buf)
		}
		return lines
	}
	if looksLikeGitDiff(cleaned) {
		return distillGitDiffLines(getLines())
	}
	if looksLikeGitStatus(cleaned) {
		if out := distillGitStatusLines(getLines(), origRunes); out != "" {
			return out
		}
	}
	if looksLikeGitLog(cleaned) {
		if out := distillGitLogLines(getLines(), origRunes); out != "" {
			return out
		}
	}
	var isGrep, checkedGrep bool
	var isCode, checkedCode bool
	checkGrep := func() bool {
		if !checkedGrep {
			isGrep = looksLikeGrepOutput(cleaned)
			checkedGrep = true
		}
		return isGrep
	}
	checkCode := func() bool {
		if !checkedCode {
			isCode = looksLikeCodeToolOutput(cleaned)
			checkedCode = true
		}
		return isCode
	}
	var distilled string
	if looksLikeDirListingOnly(cleaned) {
		distilled = distillDirListingOnlyLinesCore(getLines(), origRunes)
	}
	if distilled == "" && hasFoldableBase64DataURI(cleaned) {
		distilled = distillBase64DataURIText(cleaned, origRunes)
	}
	if distilled == "" && !checkGrep() && !checkCode() {
		isTest := looksLikeMultiPkgTestSummary(cleaned)
		isInfra := looksLikeBuildKitOrInfraPlan(cleaned)
		if isTest || isInfra {
			distilled = distillSpecializedTestOrInfraLinesCore(getLines(), origRunes, isTest, isInfra)
		}
	}
	if distilled == "" {
		if checkGrep() {
			distilled = distillGrepSearchLines(getLines(), origRunes)
		}
		if distilled == "" && !checkGrep() {
			if checkCode() {
				distilled = distillToolResultCode(getLines(), origRunes)
			} else {
				if !looksLikeK8sOutput(cleaned) && len(getLines()) >= 45 {
					if skel, lang, omitted, ok := distillCodeToSkeletonMeta(cleaned, ""); ok && omitted > 0 && len(skel)*100 <= len(cleaned)*75 {
						hdr := fmt.Sprintf("[Babel 历史工具输出蒸馏：保留首尾与结构签名（AST骨架/%s），原 %d 行 / %d 字，已折叠 %d 行细节；如需细节可按行号重读]",
							lang, len(getLines()), origRunes, omitted)
						cand := hdr + "\n" + skel
						if len(cand) < len(cleaned) {
							distilled = cand
						}
					}
				}
				if distilled == "" {
					distilled = distillToolResultLogOrText(cleaned, origRunes)
				}
			}
		}
	}
	return distilled
}

func distillToolOutput(original string, countTokens TokenCounterFunc, requiredKeywords []string) (out string, origTok, compTok int, changed, distilled bool) {
	counter := resolveTokenCounter(countTokens)
	if cand, oTok, cTok, ok := distillToolResultWithOptions(original, counter, DistillOptions{
		Mode:     "any",
		MinRunes: -1,
	}); ok {
		if len(requiredKeywords) == 0 || hasRequiredKeywordsFold(cand, requiredKeywords) {
			return cand, oTok, cTok, true, true
		}
	}
	cand, oTok, cTok, ok := localCompressToolResult(original, counter, requiredKeywords)
	return cand, oTok, cTok, ok, false
}
