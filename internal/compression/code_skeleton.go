package compression

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCodeSkeletonBytes        = 512 * 1024
	maxCodeSkeletonLines        = 6000
	codeSkeletonTinyFuncLines   = 6
	codeSkeletonMinFoldBody     = 3
	codeSkeletonMaxStructLines  = 40
	codeSkeletonMaxExportConsts = 24
	codeSkeletonMaxFileDiags    = 10
	codeSkeletonMaxFuncDiags    = 2
	codeSkeletonMaxDiagLineLen  = 120
)

type codeSkeletonLang uint8

const (
	skelLangUnknown codeSkeletonLang = iota
	skelLangGo
	skelLangTSJS
	skelLangPython
	skelLangRust
	skelLangJava
	skelLangCCPP
	skelLangCSharp
	skelLangSQL
	skelLangYAML
	skelLangJSONSchema
)

func (l codeSkeletonLang) label() string {
	switch l {
	case skelLangGo:
		return "Go"
	case skelLangTSJS:
		return "TS/JS"
	case skelLangPython:
		return "Python"
	case skelLangRust:
		return "Rust"
	case skelLangJava:
		return "Java"
	case skelLangCCPP:
		return "C/C++"
	case skelLangCSharp:
		return "C#"
	case skelLangSQL:
		return "SQL"
	case skelLangYAML:
		return "YAML"
	case skelLangJSONSchema:
		return "JSON Schema"
	default:
		return ""
	}
}

// DistillCodeToSkeleton extracts a compact structural AST/signature skeleton for
// Go (via stdlib go/parser), TypeScript/JavaScript, Python, Rust, Java, C/C++,
// C#, SQL, YAML, and JSON Schema/OpenAPI with zero external dependencies.
// Consistent leading line-number gutters ("  123→", "123: ", "123\t", "123 | ",
// "L123: ") are stripped before parsing while exact 1-based original line numbers
// are preserved in omission markers. Returns ("", false) on unsupported languages,
// syntax/balance errors, or when folding does not meaningfully reduce size.
func DistillCodeToSkeleton(text string, hintPath string) (string, bool) {
	skel, _, _, ok := distillCodeToSkeletonMeta(text, hintPath)
	return skel, ok
}

func distillCodeToSkeletonMeta(text string, hintPath string) (skeleton string, langLabel string, omittedLines int, ok bool) {
	if len(text) == 0 || len(text) > maxCodeSkeletonBytes {
		return "", "", 0, false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.HasPrefix(trimmed, "[Babel ") {
		return "", "", 0, false
	}

	rawLines := splitSkeletonLines(text)
	if len(rawLines) == 0 || len(rawLines) > maxCodeSkeletonLines {
		return "", "", 0, false
	}
	isPossibleCompactJSON := strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") && len(trimmed) >= 256
	if len(rawLines) < 8 && !isPossibleCompactJSON {
		return "", "", 0, false
	}

	headerLine, bodyLines, xmlTrailer, detectedHint := splitSkeletonHeaderAndTrailer(rawLines, text)
	if hintPath == "" && detectedHint != "" {
		hintPath = detectedHint
	}
	if len(bodyLines) < 8 && !isPossibleCompactJSON {
		return "", "", 0, false
	}

	stripped, origLineNums := stripConsistentCodeGutter(bodyLines)
	lang, fromHint := detectCodeSkeletonLang(stripped, hintPath)
	if lang == skelLangUnknown {
		return "", "", 0, false
	}

	var bodyOut string
	var omitted int
	var parsedOK bool
	switch lang {
	case skelLangGo:
		bodyOut, omitted, parsedOK = skeletonizeGo(stripped, origLineNums, fromHint)
	case skelLangTSJS:
		bodyOut, omitted, parsedOK = skeletonizeTSJS(stripped, origLineNums)
	case skelLangPython:
		bodyOut, omitted, parsedOK = skeletonizePython(stripped, origLineNums)
	case skelLangRust:
		bodyOut, omitted, parsedOK = skeletonizeRust(stripped, origLineNums)
	case skelLangJava:
		bodyOut, omitted, parsedOK = skeletonizeJava(stripped, origLineNums)
	case skelLangCCPP:
		bodyOut, omitted, parsedOK = skeletonizeCCPP(stripped, origLineNums)
	case skelLangCSharp:
		bodyOut, omitted, parsedOK = skeletonizeCSharp(stripped, origLineNums)
	case skelLangSQL:
		bodyOut, omitted, parsedOK = skeletonizeSQL(stripped, origLineNums)
	case skelLangYAML:
		bodyOut, omitted, parsedOK = skeletonizeYAML(stripped, origLineNums)
	case skelLangJSONSchema:
		bodyOut, omitted, parsedOK = skeletonizeJSONSchema(stripped)
	}
	if !parsedOK || omitted <= 0 || strings.TrimSpace(bodyOut) == "" {
		return "", "", 0, false
	}

	// Preserve up to 3 concise leading file/slice header comment lines (e.g. //go:build,
	// file banner, section markers, pragmas) when the skeletonizer didn't already include them.
	leadingComments := collectLeadingHeaderComments(stripped, lang, bodyOut)
	if len(leadingComments) > 0 {
		if omitted > len(leadingComments) {
			omitted -= len(leadingComments)
		} else {
			omitted = 1
		}
	}

	var out strings.Builder
	out.Grow(len(bodyOut) + len(headerLine) + len(xmlTrailer) + 128)
	if headerLine != "" {
		out.WriteString(headerLine)
		out.WriteByte('\n')
	}
	for _, c := range leadingComments {
		out.WriteString(c)
		out.WriteByte('\n')
	}
	out.WriteString(bodyOut)
	if xmlTrailer != "" {
		out.WriteByte('\n')
		out.WriteString(xmlTrailer)
	}
	res := out.String()
	if len(res) >= len(text) || !utf8.ValidString(res) {
		return "", "", 0, false
	}
	// Extended v4.1 languages strictly enforce >= 25% net byte reduction guardrail.
	if lang >= skelLangJava && len(res)*100 > len(text)*75 {
		return "", "", 0, false
	}
	return res, lang.label(), omitted, true
}

func collectLeadingHeaderComments(lines []string, lang codeSkeletonLang, bodyOut string) []string {
	if lang == skelLangJSONSchema {
		return nil
	}
	prefix := "//"
	allowBlock := false
	switch lang {
	case skelLangPython, skelLangYAML:
		prefix = "#"
	case skelLangSQL:
		prefix = "--"
		allowBlock = true
	case skelLangJava, skelLangCCPP, skelLangCSharp:
		prefix = "//"
		allowBlock = true
	}
	var kept []string
	inBlock := false
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			if len(kept) > 0 && !inBlock {
				break
			}
			continue
		}
		if lang == skelLangYAML && t == "---" && len(kept) == 0 {
			continue
		}
		if inBlock {
			if len(t) <= 160 && !strings.Contains(bodyOut, t) && len(kept) < 3 {
				kept = append(kept, strings.TrimRight(raw, " \t\r"))
			}
			if strings.Contains(t, "*/") {
				inBlock = false
			}
			if len(kept) >= 3 && !inBlock {
				break
			}
			continue
		}
		if strings.HasPrefix(t, prefix) {
			if len(t) <= 160 && !strings.Contains(bodyOut, t) {
				kept = append(kept, strings.TrimRight(raw, " \t\r"))
				if len(kept) >= 3 {
					break
				}
			}
			continue
		}
		if allowBlock && strings.HasPrefix(t, "/*") {
			if len(t) <= 160 && !strings.Contains(bodyOut, t) && len(kept) < 3 {
				kept = append(kept, strings.TrimRight(raw, " \t\r"))
			}
			if !strings.Contains(t[2:], "*/") {
				inBlock = true
			}
			if len(kept) >= 3 && !inBlock {
				break
			}
			continue
		}
		break
	}
	return kept
}

func splitSkeletonLines(text string) []string {
	raw := strings.Split(text, "\n")
	for i := range raw {
		raw[i] = strings.TrimSuffix(raw[i], "\r")
	}
	for len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	return raw
}

func splitSkeletonHeaderAndTrailer(rawLines []string, fullText string) (headerLine string, bodyLines []string, xmlTrailer string, hintPath string) {
	start := 0
	if len(rawLines) >= 2 {
		if _, ok := parseFileNumberedLine(rawLines[0]); !ok {
			if _, hdrNorm, okHdr := extractCodeHeaderFilePath(rawLines[0]); okHdr {
				next := 1
				if next < len(rawLines) && strings.TrimSpace(rawLines[next]) == "" {
					next++
				}
				if next < len(rawLines) {
					headerLine = rawLines[0]
					hintPath = hdrNorm
					start = next
				}
			}
		}
	}

	end := len(rawLines)
	// Strip recognized XML trailers (<system-reminder>, <environment_context>, [Babel ... XML ref])
	// from the bottom in O(N) time / O(1) allocs so source parsers see clean code while preserving trailers verbatim.
	minOffset := 0
	for nlCount := 0; nlCount <= start; nlCount++ {
		idx := strings.IndexByte(fullText[minOffset:], '\n')
		if idx < 0 {
			minOffset = len(fullText)
			break
		}
		minOffset += idx + 1
	}
	if minOffset < len(fullText) {
		if cut, ok := findRecognizedXMLTrailerOffset(fullText, minOffset); ok {
			cutLine := strings.Count(fullText[:cut], "\n")
			if cutLine > start && cutLine < len(rawLines) {
				end = cutLine
				xmlTrailer = strings.ReplaceAll(strings.TrimSpace(fullText[cut:]), "\r\n", "\n")
				for end > start && strings.TrimSpace(rawLines[end-1]) == "" {
					end--
				}
			}
		}
	}

	return headerLine, rawLines[start:end], xmlTrailer, hintPath
}

// stripConsistentCodeGutter detects and strips a consistent leading line-number
// gutter ("  123→", "123: ", "123\t", "123 | ", "L123: ") across lines, returning
// the stripped source lines along with exact 1-based original line numbers.
func stripConsistentCodeGutter(lines []string) ([]string, []int) {
	n := len(lines)
	origNums := make([]int, n)
	for i := 0; i < n; i++ {
		origNums[i] = i + 1
	}
	if n == 0 {
		return lines, origNums
	}

	// Find first non-empty line to detect gutter style.
	firstIdx := -1
	var firstParsed parsedNumberedLine
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		p, ok := parseFileNumberedLine(l)
		if !ok {
			return lines, origNums
		}
		firstIdx = i
		firstParsed = p
		break
	}
	if firstIdx < 0 {
		return lines, origNums
	}

	style := firstParsed.style
	parsed := make([]parsedNumberedLine, 0, n)
	parsedIdx := make([]int, 0, n)
	prevLineNo := 0
	nonEmptyCount := 0
	matchedNonEmpty := 0
	for i, l := range lines {
		if p, ok := parseFileNumberedLine(l); ok && p.style == style && p.lineNo > prevLineNo {
			parsed = append(parsed, p)
			parsedIdx = append(parsedIdx, i)
			prevLineNo = p.lineNo
			if strings.TrimSpace(l) != "" {
				nonEmptyCount++
				matchedNonEmpty++
			}
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		// Non-empty line does not match consistent monotonic gutter -> abort stripping.
		return lines, origNums
	}
	if matchedNonEmpty < 4 || nonEmptyCount == 0 || len(parsed)*5 < n*3 {
		return lines, origNums
	}

	finalized := finalizeFileNumberedLines(parsed)
	stripped := make([]string, n)
	matchedMap := make([]bool, n)
	for k, idx := range parsedIdx {
		stripped[idx] = finalized[k]
		origNums[idx] = parsed[k].lineNo
		matchedMap[idx] = true
	}
	// Interpolate line numbers for any unnumbered blank lines between numbered lines.
	for i := 0; i < n; i++ {
		if !matchedMap[i] {
			if i > 0 {
				origNums[i] = origNums[i-1] + 1
			} else if firstIdx > 0 {
				ln := parsed[0].lineNo - (firstIdx - i)
				if ln < 1 {
					ln = 1
				}
				origNums[i] = ln
			}
		}
	}
	return stripped, origNums
}

func detectCodeSkeletonLang(lines []string, hintPath string) (codeSkeletonLang, bool) {
	if hintPath != "" {
		ext := strings.ToLower(path.Ext(strings.TrimSpace(hintPath)))
		switch ext {
		case ".go":
			return skelLangGo, true
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			return skelLangTSJS, true
		case ".py", ".pyi":
			return skelLangPython, true
		case ".rs":
			return skelLangRust, true
		case ".java":
			return skelLangJava, true
		case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh":
			return skelLangCCPP, true
		case ".cs":
			return skelLangCSharp, true
		case ".sql":
			return skelLangSQL, true
		case ".yml", ".yaml":
			return skelLangYAML, true
		case ".json":
			if looksLikeJSONSchemaOrOpenAPILines(lines) {
				return skelLangJSONSchema, true
			}
			return skelLangUnknown, false
		case ".toml", ".md", ".txt", ".html", ".htm", ".css", ".scss", ".xml", ".sh", ".bash", ".zsh", ".kt", ".rb", ".php", ".swift":
			return skelLangUnknown, false
		}
	}

	// Fast check for JSON Schema / OpenAPI documents before scanning line-by-line code signals.
	if looksLikeJSONSchemaOrOpenAPILines(lines) {
		return skelLangJSONSchema, false
	}

	// Content-based detection over the first ~80 non-empty lines.
	goPkg := false
	goFunc := 0
	goType := 0
	tsImport := 0
	tsDecl := 0
	pyScore := 0
	pyDefClass := 0
	rsScore := 0
	rsDecl := 0
	javaScore := 0
	javaDecl := 0
	cppScore := 0
	cppPreproc := 0
	cppDecl := 0
	csScore := 0
	csDecl := 0
	sqlScore := 0
	sqlStmt := 0
	hasBraces := false

	seen := 0
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if i == 0 && strings.HasPrefix(t, "#!") {
			if strings.Contains(t, "python") {
				return skelLangPython, false
			}
			if strings.Contains(t, "node") || strings.Contains(t, "deno") || strings.Contains(t, "bun") || strings.Contains(t, "ts-node") {
				return skelLangTSJS, false
			}
			continue
		}
		// Check C/C++ preprocessor directives before skipping '#' comments!
		if strings.HasPrefix(t, "#include ") || strings.HasPrefix(t, "#include<") || strings.HasPrefix(t, "#include\"") {
			cppPreproc++
			cppScore += 3
			seen++
			if seen > 80 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#pragma ") || strings.HasPrefix(t, "#ifndef ") || strings.HasPrefix(t, "#ifdef ") || strings.HasPrefix(t, "#define ") {
			cppPreproc++
			cppScore += 2
			seen++
			if seen > 80 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "--") {
			continue
		}
		seen++
		if seen > 80 {
			break
		}
		if strings.ContainsAny(t, "{}") {
			hasBraces = true
		}

		// Go signals
		if !goPkg && isGoPackageDeclLine(t) {
			goPkg = true
		}
		if strings.HasPrefix(t, "func ") {
			goFunc++
		}
		if strings.HasPrefix(t, "type ") && (strings.Contains(t, " struct") || strings.Contains(t, " interface")) {
			goType++
		}

		// Rust signals
		if strings.HasPrefix(t, "pub fn ") || strings.HasPrefix(t, "pub async fn ") ||
			strings.HasPrefix(t, "pub(crate) fn ") || strings.HasPrefix(t, "pub(super) fn ") ||
			strings.HasPrefix(t, "async fn ") || strings.HasPrefix(t, "unsafe fn ") ||
			(strings.HasPrefix(t, "fn ") && strings.Contains(t, "(")) {
			rsDecl++
			rsScore += 2
		}
		if strings.HasPrefix(t, "pub struct ") || strings.HasPrefix(t, "struct ") ||
			strings.HasPrefix(t, "pub enum ") || strings.HasPrefix(t, "enum ") && !strings.Contains(t, "=") && strings.Contains(t, "{") ||
			strings.HasPrefix(t, "pub trait ") || strings.HasPrefix(t, "trait ") ||
			strings.HasPrefix(t, "impl ") || strings.HasPrefix(t, "impl<") || strings.HasPrefix(t, "unsafe impl") {
			rsDecl++
			rsScore += 2
		}
		if strings.HasPrefix(t, "use ") && strings.Contains(t, "::") {
			rsScore += 2
		}
		if strings.HasPrefix(t, "#[derive(") || strings.HasPrefix(t, "#[cfg(") || strings.HasPrefix(t, "#[allow(") {
			rsScore += 2
		}

		// TS/JS signals
		if (strings.HasPrefix(t, "import ") && (strings.Contains(t, " from ") || strings.HasPrefix(t, "import {") || strings.HasPrefix(t, "import *") || strings.HasPrefix(t, "import type "))) ||
			strings.HasPrefix(t, "module.exports") || strings.Contains(t, "= require(") {
			tsImport++
		}
		if strings.HasPrefix(t, "export function ") || strings.HasPrefix(t, "export async function ") ||
			strings.HasPrefix(t, "export default ") || strings.HasPrefix(t, "export class ") ||
			strings.HasPrefix(t, "export interface ") || strings.HasPrefix(t, "export type ") ||
			strings.HasPrefix(t, "export enum ") || strings.HasPrefix(t, "export const ") ||
			strings.HasPrefix(t, "export abstract class ") ||
			strings.HasPrefix(t, "function ") || strings.HasPrefix(t, "async function ") ||
			strings.HasPrefix(t, "interface ") ||
			(strings.HasPrefix(t, "const ") && strings.Contains(t, "=>")) {
			tsDecl++
		}

		// Python signals
		if (strings.HasPrefix(t, "def ") || strings.HasPrefix(t, "async def ")) && strings.Contains(t, "(") && !strings.HasSuffix(t, "{") {
			pyDefClass++
			pyScore += 3
		}
		if strings.HasPrefix(t, "class ") && strings.HasSuffix(t, ":") && !strings.Contains(t, "{") {
			pyDefClass++
			pyScore += 3
		}
		if strings.HasPrefix(t, "from ") && strings.Contains(t, " import ") && !strings.HasSuffix(t, ";") {
			pyScore += 2
		}
		if strings.HasPrefix(t, "import ") && !strings.Contains(t, " from ") && !strings.Contains(t, "\"") && !strings.Contains(t, "'") && !strings.HasSuffix(t, ";") && !strings.Contains(t, "(") {
			pyScore++
		}

		// Java signals
		if isJavaPackageDeclLine(t) {
			javaScore += 4
		}
		if (strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "import static ")) && strings.HasSuffix(t, ";") && !strings.Contains(t, " from ") && !strings.Contains(t, "'") && !strings.Contains(t, "\"") {
			javaScore += 2
		}
		if strings.HasPrefix(t, "@Override") || strings.HasPrefix(t, "@Service") ||
			strings.HasPrefix(t, "@RestController") || strings.HasPrefix(t, "@Controller") ||
			strings.HasPrefix(t, "@Repository") || strings.HasPrefix(t, "@Component") ||
			strings.HasPrefix(t, "@Entity") || strings.HasPrefix(t, "@Autowired") ||
			strings.HasPrefix(t, "@Transactional") || strings.HasPrefix(t, "@SuppressWarnings") {
			javaScore += 2
		}
		if hasJavaTypeDeclSignal(t) {
			javaDecl++
			javaScore += 2
		}
		if strings.Contains(t, " throws ") || strings.Contains(t, "System.out.") || strings.Contains(t, " implements ") || strings.Contains(t, " extends ") {
			javaScore += 2
		}

		// C# signals
		if (strings.HasPrefix(t, "using ") || strings.HasPrefix(t, "global using ")) && strings.HasSuffix(t, ";") && !strings.HasPrefix(t, "using namespace ") && !strings.Contains(t, "=") {
			csScore += 2
		}
		if isCSharpNamespaceLine(t) {
			csScore += 3
			csDecl++
		}
		if isCSharpAttributeLine(t) {
			csScore += 2
		}
		if hasCSharpTypeOrMemberSignal(t) {
			csDecl++
			csScore += 2
		}

		// C / C++ signals
		if strings.HasPrefix(t, "template<") || strings.HasPrefix(t, "template <") ||
			strings.HasPrefix(t, "using namespace ") || strings.HasPrefix(t, "extern \"C\"") ||
			strings.HasPrefix(t, "typedef struct") || strings.HasPrefix(t, "enum class ") {
			cppDecl++
			cppScore += 3
		}
		if strings.Contains(t, "std::") || strings.Contains(t, "nullptr") || strings.Contains(t, "size_t ") || strings.Contains(t, "uint64_t") || strings.Contains(t, "int64_t") {
			cppScore += 2
		}
		if isCCPPDeclSignal(t) {
			cppDecl++
			cppScore += 2
		}

		// SQL signals
		if isSQLStatementStartLine(t) {
			sqlStmt++
			sqlScore += 3
		} else if hasSQLSchemaKeyword(t) {
			sqlScore++
		}
	}

	if goPkg {
		return skelLangGo, false
	}
	if goFunc >= 2 && (goType >= 1 || hasBraces) && rsScore == 0 && tsDecl == 0 && pyDefClass == 0 {
		return skelLangGo, false
	}
	if rsScore >= 3 && rsDecl >= 1 && goFunc == 0 && cppPreproc == 0 && javaScore == 0 && csScore == 0 {
		return skelLangRust, false
	}
	if pyDefClass >= 1 && pyScore >= 3 && goFunc == 0 && tsDecl == 0 && rsDecl == 0 {
		return skelLangPython, false
	}
	if (tsDecl >= 2 || (tsImport >= 1 && tsDecl >= 1)) && goFunc == 0 && rsDecl == 0 && javaScore == 0 && csScore == 0 {
		return skelLangTSJS, false
	}
	if javaScore >= 4 && javaDecl >= 1 && csScore < javaScore && goFunc == 0 && rsScore == 0 && pyDefClass == 0 {
		return skelLangJava, false
	}
	if csScore >= 4 && csDecl >= 1 && goFunc == 0 && pyDefClass == 0 && cppPreproc == 0 {
		return skelLangCSharp, false
	}
	if (cppPreproc >= 1 && (cppDecl >= 1 || hasBraces)) || (cppScore >= 4 && cppDecl >= 1 && hasBraces && goFunc == 0 && javaScore == 0 && csScore == 0 && rsScore == 0) {
		return skelLangCCPP, false
	}
	if sqlStmt >= 1 && sqlScore >= 4 && goFunc == 0 && tsDecl == 0 && pyDefClass == 0 && rsDecl == 0 && !hasBraces {
		return skelLangSQL, false
	}
	if !hasBraces && goFunc == 0 && tsDecl == 0 && pyDefClass == 0 && rsDecl == 0 && javaScore == 0 && csScore == 0 && cppScore == 0 && sqlStmt == 0 && looksLikeYAMLDocument(lines) {
		return skelLangYAML, false
	}
	return skelLangUnknown, false
}

func isGoPackageDeclLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "package ") {
		return false
	}
	rest := strings.TrimSpace(trimmed[len("package "):])
	if idx := strings.Index(rest, "//"); idx >= 0 {
		rest = strings.TrimSpace(rest[:idx])
	}
	if idx := strings.Index(rest, "/*"); idx >= 0 {
		rest = strings.TrimSpace(rest[:idx])
	}
	if rest == "" || len(rest) > 64 {
		return false
	}
	// Go package identifiers are single valid identifiers (no dots, no semicolons).
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

func clampLineIdx(idx, n int) int {
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	runes := 0
	for i := range s {
		if runes == maxRunes {
			return s[:i] + "..."
		}
		runes++
	}
	return s
}

func isCodeSkeletonDiagLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || (len(t) > 180 && utf8.RuneCountInString(t) > 180) {
		return false
	}
	if strings.Contains(t, "TODO") || strings.Contains(t, "FIXME") ||
		strings.Contains(t, "SECURITY") ||
		strings.Contains(t, "BUG:") || strings.Contains(t, "HACK:") || strings.Contains(t, "XXX:") ||
		strings.Contains(t, "ERROR:") || strings.Contains(t, "CRITICAL:") || strings.Contains(t, "FATAL:") {
		return true
	}
	if strings.Contains(t, "panic(") || strings.Contains(t, "panic!(") ||
		strings.Contains(t, "unreachable!(") || strings.Contains(t, "errors.New(") {
		return true
	}
	return false
}

func collectSkeletonDiagLines(lines []string, origLineNums []int, startIdx, endIdx int, maxKeep int, fileBudget *int, commentPrefix string) []string {
	if startIdx < 0 {
		startIdx = 0
	}
	if endIdx > len(lines) {
		endIdx = len(lines)
	}
	if startIdx >= endIdx || *fileBudget <= 0 || maxKeep <= 0 {
		return nil
	}
	var out []string
	for i := startIdx; i < endIdx && len(out) < maxKeep && *fileBudget > 0; i++ {
		if !isCodeSkeletonDiagLine(lines[i]) {
			continue
		}
		t := truncateUTF8Runes(strings.TrimSpace(lines[i]), codeSkeletonMaxDiagLineLen)
		out = append(out, fmt.Sprintf("%s L%d: %s", commentPrefix, origLineNums[i], t))
		*fileBudget--
	}
	return out
}

// ---- Go AST Skeleton (stdlib go/parser + go/token) ----

func skeletonizeGo(lines []string, origLineNums []int, allowSyntheticPkg bool) (string, int, bool) {
	hasPkg := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
			continue
		}
		if isGoPackageDeclLine(t) {
			hasPkg = true
		}
		break
	}
	synthOffset := 0
	src := strings.Join(lines, "\n")
	if !hasPkg {
		if !allowSyntheticPkg {
			return "", 0, false
		}
		src = "package _babel_synth\n" + src
		synthOffset = 1
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "file.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || file == nil {
		return "", 0, false
	}

	sliceSrc := func(startPos, endPos token.Pos) string {
		so := fset.Position(startPos).Offset
		eo := fset.Position(endPos).Offset
		if so < 0 || eo < so || eo > len(src) {
			return ""
		}
		return src[so:eo]
	}

	astLineIdx := func(pos token.Pos) int {
		// Returns 0-based index into lines.
		l := fset.Position(pos).Line - synthOffset - 1
		return clampLineIdx(l, len(lines))
	}

	var out []string
	if !hasPkg {
		// Synthetic package header is omitted from output.
	} else {
		out = append(out, "package "+file.Name.Name)
	}

	// Count all imports and span lines up front to emit one compact import summary.
	totalImports := 0
	totalImportSpanLines := 0
	firstImportDeclIdx := -1
	var singleImportText string
	for idx, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}
		if firstImportDeclIdx < 0 {
			firstImportDeclIdx = idx
		}
		totalImports += len(gd.Specs)
		sLine := astLineIdx(gd.Pos())
		eLine := astLineIdx(gd.End())
		totalImportSpanLines += eLine - sLine + 1
		if totalImports == 1 && eLine == sLine {
			singleImportText = strings.TrimSpace(sliceSrc(gd.Pos(), gd.End()))
		}
	}

	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags
	constVarKept := 0

	for idx, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.IMPORT:
				if idx == firstImportDeclIdx && totalImports > 0 {
					if totalImports == 1 && totalImportSpanLines == 1 && singleImportText != "" {
						out = append(out, singleImportText)
					} else {
						out = append(out, fmt.Sprintf("import (...) // %d imports", totalImports))
						if totalImportSpanLines > 1 {
							omittedTotal += totalImportSpanLines - 1
						}
					}
				}
			case token.TYPE:
				declCount++
				compact, omitted := formatGoTypeDeclCompact(d, fset, src, origLineNums, synthOffset)
				if compact != "" {
					out = append(out, compact)
				}
				omittedTotal += omitted
			case token.CONST, token.VAR:
				kept, omitted := formatGoValueDeclCompact(d, fset, src, lines, origLineNums, synthOffset, &constVarKept, &diagBudget)
				if kept != "" {
					declCount++
					out = append(out, kept)
				}
				omittedTotal += omitted
			}

		case *ast.FuncDecl:
			declCount++
			if d.Body == nil {
				if sig := strings.TrimSpace(sliceSrc(d.Pos(), d.End())); sig != "" {
					out = append(out, sig)
				}
				continue
			}
			fnStartIdx := astLineIdx(d.Pos())
			lbraceIdx := astLineIdx(d.Body.Lbrace)
			rbraceIdx := astLineIdx(d.Body.Rbrace)
			totalFnLines := rbraceIdx - fnStartIdx + 1
			innerBodyLines := rbraceIdx - lbraceIdx - 1

			if totalFnLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
				rawFn := strings.TrimRight(sliceSrc(d.Pos(), d.End()), " \t\r\n")
				if rawFn != "" {
					out = append(out, rawFn)
				}
				continue
			}

			sig := strings.TrimRight(sliceSrc(d.Pos(), d.Body.Lbrace), " \t\r\n")
			if sig == "" {
				continue
			}
			omitStartOrig := origLineNums[clampLineIdx(lbraceIdx+1, len(origLineNums))]
			omitEndOrig := origLineNums[clampLineIdx(rbraceIdx-1, len(origLineNums))]
			diags := collectSkeletonDiagLines(lines, origLineNums, lbraceIdx+1, rbraceIdx, codeSkeletonMaxFuncDiags, &diagBudget, "\t//")
			if len(diags) == 0 {
				out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, omitStartOrig, omitEndOrig, innerBodyLines))
			} else {
				var fb strings.Builder
				fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStartOrig, omitEndOrig, innerBodyLines)
				for _, dl := range diags {
					fb.WriteByte('\n')
					fb.WriteString(dl)
				}
				fb.WriteString("\n}")
				out = append(out, fb.String())
			}
			omittedTotal += innerBodyLines
		}
	}

	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}

	// Preserve any brief top-level diagnostic comments (TODO/FIXME/BUG) not already emitted.
	if diagBudget > 0 && len(file.Comments) > 0 {
		emittedText := strings.Join(out, "\n")
		var topDiags []string
		for _, cg := range file.Comments {
			if diagBudget <= 0 {
				break
			}
			for _, c := range cg.List {
				if diagBudget <= 0 {
					break
				}
				if !isCodeSkeletonDiagLine(c.Text) {
					continue
				}
				t := truncateUTF8Runes(strings.TrimSpace(c.Text), codeSkeletonMaxDiagLineLen)
				if strings.Contains(emittedText, t) {
					continue
				}
				ln := origLineNums[astLineIdx(c.Pos())]
				topDiags = append(topDiags, fmt.Sprintf("// L%d: %s", ln, t))
				diagBudget--
			}
		}
		if len(topDiags) > 0 {
			out = append(out, topDiags...)
		}
	}

	return strings.Join(out, "\n"), omittedTotal, true
}

func formatGoTypeDeclCompact(gd *ast.GenDecl, fset *token.FileSet, src string, origLineNums []int, synthOffset int) (string, int) {
	so := fset.Position(gd.Pos()).Offset
	eo := fset.Position(gd.End()).Offset
	if so < 0 || eo < so || eo > len(src) {
		return "", 0
	}
	raw := src[so:eo]
	declStartIdx := clampLineIdx(fset.Position(gd.Pos()).Line-synthOffset-1, len(origLineNums))
	rawLines := strings.Split(raw, "\n")
	if len(rawLines) == 1 {
		return strings.TrimSpace(raw), 0
	}

	// Keep compact lines (strip blank lines and pure full-line non-diagnostic comments).
	kept := make([]string, 0, len(rawLines))
	keptOrigIdx := make([]int, 0, len(rawLines))
	omitted := 0
	for i, l := range rawLines {
		t := strings.TrimSpace(l)
		if t == "" {
			omitted++
			continue
		}
		if (strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*")) && !isCodeSkeletonDiagLine(t) {
			omitted++
			continue
		}
		kept = append(kept, strings.TrimRight(l, " \t\r"))
		keptOrigIdx = append(keptOrigIdx, clampLineIdx(declStartIdx+i, len(origLineNums)))
	}
	if len(kept) <= codeSkeletonMaxStructLines {
		return strings.Join(kept, "\n"), omitted
	}
	// Bound gigantic structs/interfaces while preserving head + closing tail.
	headKeep := 25
	tailKeep := 3
	midStartIdx := keptOrigIdx[headKeep]
	midEndIdx := keptOrigIdx[len(kept)-tailKeep-1]
	midOmitted := len(kept) - headKeep - tailKeep
	var b strings.Builder
	for i := 0; i < headKeep; i++ {
		b.WriteString(kept[i])
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "\t/* [L%d-L%d, %d lines omitted] */\n", origLineNums[midStartIdx], origLineNums[midEndIdx], midOmitted)
	for i := len(kept) - tailKeep; i < len(kept); i++ {
		if i > len(kept)-tailKeep {
			b.WriteByte('\n')
		}
		b.WriteString(kept[i])
	}
	return b.String(), omitted + midOmitted
}

func isGoValueSpecImportant(vs *ast.ValueSpec, rawSpec string) bool {
	for _, ident := range vs.Names {
		if ast.IsExported(ident.Name) {
			return true
		}
		if strings.HasPrefix(ident.Name, "err") && len(ident.Name) > 3 && ident.Name[3] >= 'A' && ident.Name[3] <= 'Z' {
			return true
		}
	}
	if strings.Contains(rawSpec, "errors.New(") || strings.Contains(rawSpec, "fmt.Errorf(") {
		return true
	}
	return false
}

func formatGoValueDeclCompact(gd *ast.GenDecl, fset *token.FileSet, src string, lines []string, origLineNums []int, synthOffset int, keptCount *int, diagBudget *int) (string, int) {
	declStartIdx := clampLineIdx(fset.Position(gd.Pos()).Line-synthOffset-1, len(origLineNums))
	declEndIdx := clampLineIdx(fset.Position(gd.End()).Line-synthOffset-1, len(origLineNums))
	declSpan := declEndIdx - declStartIdx + 1

	var keptSpecs []string
	skippedExtra := 0
	for _, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		so := fset.Position(vs.Pos()).Offset
		eo := fset.Position(vs.End()).Offset
		if so < 0 || eo < so || eo > len(src) {
			continue
		}
		rawSpec := strings.TrimSpace(src[so:eo])
		if !isGoValueSpecImportant(vs, rawSpec) {
			continue
		}
		if *keptCount >= codeSkeletonMaxExportConsts {
			skippedExtra++
			continue
		}
		*keptCount++
		spStartIdx := clampLineIdx(fset.Position(vs.Pos()).Line-synthOffset-1, len(origLineNums))
		spEndIdx := clampLineIdx(fset.Position(vs.End()).Line-synthOffset-1, len(origLineNums))
		spLines := spEndIdx - spStartIdx + 1
		if spLines <= codeSkeletonTinyFuncLines {
			keptSpecs = append(keptSpecs, rawSpec)
		} else {
			firstLine := rawSpec
			if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
				firstLine = strings.TrimRight(firstLine[:nl], " \t\r")
			}
			omitStart := origLineNums[clampLineIdx(spStartIdx+1, len(origLineNums))]
			omitEnd := origLineNums[spEndIdx]
			keptSpecs = append(keptSpecs, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", firstLine, omitStart, omitEnd, spLines-1))
		}
	}

	if len(keptSpecs) == 0 {
		diags := collectSkeletonDiagLines(lines, origLineNums, declStartIdx, declEndIdx+1, 2, diagBudget, "//")
		if len(diags) > 0 {
			return strings.Join(diags, "\n"), max(0, declSpan-len(diags))
		}
		return "", declSpan
	}

	kw := "var"
	if gd.Tok == token.CONST {
		kw = "const"
	}
	if len(keptSpecs) == 1 && skippedExtra == 0 && !strings.Contains(keptSpecs[0], "\n") {
		out := kw + " " + keptSpecs[0]
		return out, max(0, declSpan-1)
	}
	var b strings.Builder
	b.WriteString(kw)
	b.WriteString(" (\n")
	emittedLines := 2
	for _, ks := range keptSpecs {
		b.WriteByte('\t')
		b.WriteString(strings.ReplaceAll(ks, "\n", "\n\t"))
		b.WriteByte('\n')
		emittedLines += strings.Count(ks, "\n") + 1
	}
	if skippedExtra > 0 {
		fmt.Fprintf(&b, "\t// ... +%d more %ss omitted\n", skippedExtra, kw)
		emittedLines++
	}
	b.WriteByte(')')
	return b.String(), max(0, declSpan-emittedLines)
}

// ---- Single-Pass Lexical Brace/String/Comment Scanner (TS/JS, Rust, Java, C/C++, C#) ----

type cStyleScanMode uint8

const (
	cStyleTSJS cStyleScanMode = iota
	cStyleRust
	cStyleJava
	cStyleCCPP
	cStyleCSharp
)

type cStyleLineMeta struct {
	braceStart     int
	braceEnd       int
	parenStart     int
	parenEnd       int
	inCommentStart bool
	isPreprocessor bool
	// bodyOpenCol is the byte column on this line of the last unclosed '{' opened
	// at parenDepth == 0 whose matching '}' closes on a later line (or -1 if none).
	bodyOpenCol   int
	bodyCloseLine int
}

type braceStackEntry struct {
	line       int
	col        int
	parenDepth int
}

func isASCIIHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isCPPRawStringStart(line string, rPos int) bool {
	if rPos+2 >= len(line) || line[rPos] != 'R' || line[rPos+1] != '"' {
		return false
	}
	if rPos == 0 || !isRE2WordByte(line[rPos-1]) {
		return true
	}
	// Permit C++11/20 encoding prefixes before R": L, u, U, or u8.
	prev := line[rPos-1]
	if (prev == 'L' || prev == 'u' || prev == 'U') && (rPos-1 == 0 || !isRE2WordByte(line[rPos-2])) {
		return true
	}
	if rPos >= 2 && line[rPos-2] == 'u' && line[rPos-1] == '8' && (rPos-2 == 0 || !isRE2WordByte(line[rPos-3])) {
		return true
	}
	return false
}

func scanCStyleStructure(lines []string, mode cStyleScanMode) ([]cStyleLineMeta, bool) {
	n := len(lines)
	meta := make([]cStyleLineMeta, n)
	braceDepth := 0
	parenDepth := 0
	blockCommentDepth := 0
	inTemplate := false
	inRustRawStr := false
	rustRawHashes := 0
	tripleQuoteCount := 0
	inCSharpVerbatim := false
	inCPPRawStr := false
	cppRawEnd := ""
	inPreprocessor := false

	stack := make([]braceStackEntry, 0, 32)
	for i := 0; i < n; i++ {
		line := lines[i]
		L := len(line)
		isPreprocLine := false
		if mode == cStyleCCPP && blockCommentDepth == 0 && !inCPPRawStr {
			if inPreprocessor {
				isPreprocLine = true
			} else {
				trimmedLeft := strings.TrimLeft(line, " \t")
				if strings.HasPrefix(trimmedLeft, "#") {
					isPreprocLine = true
				}
			}
		}
		meta[i] = cStyleLineMeta{
			braceStart:     braceDepth,
			parenStart:     parenDepth,
			inCommentStart: blockCommentDepth > 0 || inTemplate || inRustRawStr || tripleQuoteCount > 0 || inCSharpVerbatim || inCPPRawStr,
			isPreprocessor: isPreprocLine,
			bodyOpenCol:    -1,
			bodyCloseLine:  -1,
		}
		if isPreprocLine {
			trimmedRight := strings.TrimRight(line, " \t\r")
			inPreprocessor = strings.HasSuffix(trimmedRight, `\`)
			meta[i].braceEnd = braceDepth
			meta[i].parenEnd = parenDepth
			continue
		}

		inSingle := false
		inDouble := false
		var prevNonSpace byte

		for j := 0; j < L; j++ {
			c := line[j]

			// Inside block comment
			if blockCommentDepth > 0 {
				if mode == cStyleRust && c == '/' && j+1 < L && line[j+1] == '*' {
					blockCommentDepth++
					j++
					continue
				}
				if c == '*' && j+1 < L && line[j+1] == '/' {
					blockCommentDepth--
					j++
				}
				continue
			}

			// Inside Rust multi-line raw string r#"..."#
			if inRustRawStr {
				if c == '"' {
					matched := true
					for h := 0; h < rustRawHashes; h++ {
						if j+1+h >= L || line[j+1+h] != '#' {
							matched = false
							break
						}
					}
					if matched {
						inRustRawStr = false
						j += rustRawHashes
					}
				}
				continue
			}

			// Inside Java triple-quoted text block """...""" or C# raw string literal """+ ... """+
			if tripleQuoteCount > 0 {
				if mode == cStyleJava {
					if c == '\\' {
						j++
						continue
					}
					if c == '"' && j+2 < L && line[j+1] == '"' && line[j+2] == '"' {
						tripleQuoteCount = 0
						j += 2
					}
					continue
				}
				// C# raw string literal closes only on a run of >= tripleQuoteCount quotes.
				if c == '"' {
					qEnd := j
					for qEnd < L && line[qEnd] == '"' {
						qEnd++
					}
					if qEnd-j >= tripleQuoteCount {
						tripleQuoteCount = 0
					}
					j = qEnd - 1
				}
				continue
			}

			// Inside C# verbatim string @"..." / $@"..." / @$"..." ("" escapes a quote)
			if inCSharpVerbatim {
				if c == '"' {
					if j+1 < L && line[j+1] == '"' {
						j++
						continue
					}
					inCSharpVerbatim = false
				}
				continue
			}

			// Inside C++ raw string R"delim(...)delim" (including u8R, LR, uR, UR)
			if inCPPRawStr {
				if c == ')' && j+len(cppRawEnd) <= L && line[j:j+len(cppRawEnd)] == cppRawEnd {
					inCPPRawStr = false
					j += len(cppRawEnd) - 1
				}
				continue
			}

			// Inside TS/JS template literal `...`
			if inTemplate {
				if c == '\\' {
					j++
					continue
				}
				if c == '`' {
					inTemplate = false
				}
				continue
			}

			// Inside single-line string
			if inDouble {
				if c == '\\' {
					j++
					continue
				}
				if c == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				if c == '\\' {
					j++
					continue
				}
				if c == '\'' {
					inSingle = false
				}
				continue
			}

			// Comments
			if c == '/' && j+1 < L {
				if line[j+1] == '/' {
					break // rest of line is comment
				}
				if line[j+1] == '*' {
					blockCommentDepth++
					j++
					continue
				}
			}

			// Rust raw strings: r"...", r#"..."#, br#"..."#
			if mode == cStyleRust && (c == 'r' || (c == 'b' && j+1 < L && line[j+1] == 'r')) {
				rPos := j
				if c == 'b' {
					rPos++
				}
				// Ensure 'r' is not part of a longer identifier.
				if j == 0 || !isRE2WordByte(line[j-1]) {
					k := rPos + 1
					hashes := 0
					for k < L && line[k] == '#' {
						hashes++
						k++
					}
					if k < L && line[k] == '"' {
						inRustRawStr = true
						rustRawHashes = hashes
						j = k
						continue
					}
				}
			}

			// C++ raw strings: R"delim(...)delim", u8R"...", LR"...", uR"...", UR"..."
			if mode == cStyleCCPP && c == 'R' && isCPPRawStringStart(line, j) {
				openP := strings.IndexByte(line[j+2:], '(')
				if openP >= 0 && openP <= 16 {
					delim := line[j+2 : j+2+openP]
					if !strings.ContainsAny(delim, " \t\r\n()\\") {
						inCPPRawStr = true
						cppRawEnd = ")" + delim + "\""
						j = j + 2 + openP
						prevNonSpace = '"'
						continue
					}
				}
			}

			// C# verbatim strings: @"...", $@"...", or @$"..."
			if mode == cStyleCSharp && c == '@' {
				if j+1 < L && line[j+1] == '"' {
					inCSharpVerbatim = true
					j++
					prevNonSpace = '"'
					continue
				}
				if j+2 < L && line[j+1] == '$' && line[j+2] == '"' {
					inCSharpVerbatim = true
					j += 2
					prevNonSpace = '"'
					continue
				}
			}

			// Java triple-quoted text block """...""" / C# raw string literal with >= 3 quotes
			if (mode == cStyleJava || mode == cStyleCSharp) && c == '"' && j+2 < L && line[j+1] == '"' && line[j+2] == '"' {
				if mode == cStyleJava {
					tripleQuoteCount = 3
					j += 2
				} else {
					qEnd := j
					for qEnd < L && line[qEnd] == '"' {
						qEnd++
					}
					tripleQuoteCount = qEnd - j
					j = qEnd - 1
				}
				prevNonSpace = '"'
				continue
			}

			// Strings & char literals
			if c == '"' {
				inDouble = true
				prevNonSpace = '"'
				continue
			}
			if c == '`' && mode == cStyleTSJS {
				inTemplate = true
				prevNonSpace = '`'
				continue
			}
			if c == '\'' {
				if mode == cStyleTSJS {
					inSingle = true
					prevNonSpace = '\''
					continue
				}
				if mode == cStyleCCPP {
					// Skip C++14 numeric digit separators like 1'000'000 or 0xFF'FF.
					if j > 0 && isASCIIHexDigit(line[j-1]) && j+1 < L && isASCIIHexDigit(line[j+1]) {
						continue
					}
					inSingle = true
					prevNonSpace = '\''
					continue
				}
				if mode == cStyleJava || mode == cStyleCSharp {
					inSingle = true
					prevNonSpace = '\''
					continue
				}
				// Rust: distinguish char literal ('a', '\n', '\x7f', '\u{1234}') from lifetime ('a, 'static).
				if endIdx, isChar := scanRustCharLiteralEnd(line, j); isChar {
					j = endIdx
					prevNonSpace = '\''
					continue
				}
				prevNonSpace = '\''
				continue
			}

			// TS/JS regex literal heuristic so /\{foo\}/g does not corrupt brace depth.
			if mode == cStyleTSJS && c == '/' && canPrecedeJSRegex(prevNonSpace) {
				if endIdx, isRegex := scanJSRegexLiteralEnd(line, j); isRegex {
					j = endIdx
					prevNonSpace = '/'
					continue
				}
			}

			switch c {
			case '(':
				parenDepth++
			case ')':
				if parenDepth > 0 {
					parenDepth--
				}
			case '{':
				braceDepth++
				stack = append(stack, braceStackEntry{line: i, col: j, parenDepth: parenDepth})
			case '}':
				if braceDepth == 0 {
					return nil, false
				}
				braceDepth--
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if top.parenDepth == 0 && top.line < i {
					// Record outermost body opening on top.line (prefer the first body open on that line
					// if not yet set, or overwrite if this one spans further).
					if meta[top.line].bodyCloseLine < i {
						meta[top.line].bodyOpenCol = top.col
						meta[top.line].bodyCloseLine = i
					}
				}
			}
			if c != ' ' && c != '\t' {
				prevNonSpace = c
			}
		}

		meta[i].braceEnd = braceDepth
		meta[i].parenEnd = parenDepth
	}

	if braceDepth != 0 || blockCommentDepth != 0 || inTemplate || inRustRawStr || tripleQuoteCount > 0 || inCSharpVerbatim || inCPPRawStr {
		return nil, false
	}
	return meta, true
}

func scanRustCharLiteralEnd(line string, start int) (int, bool) {
	L := len(line)
	if start+2 >= L || line[start] != '\'' {
		return start, false
	}
	if line[start+1] == '\\' {
		for k := start + 2; k < L && k <= start+14; k++ {
			if line[k] == '\'' {
				return k, true
			}
		}
		return start, false
	}
	// Single ASCII or UTF-8 char followed immediately by '\''.
	if line[start+1] != '\'' && line[start+2] == '\'' {
		return start + 2, true
	}
	return start, false
}

func canPrecedeJSRegex(prev byte) bool {
	switch prev {
	case 0, '(', '[', '{', ',', ';', '=', ':', '!', '?', '&', '|', '~', '^', '+', '-', '*', '%', '<', '>', '\n':
		return true
	default:
		return false
	}
}

func scanJSRegexLiteralEnd(line string, start int) (int, bool) {
	L := len(line)
	if start+1 >= L || line[start] != '/' {
		return start, false
	}
	if line[start+1] == '/' || line[start+1] == '*' || line[start+1] == ' ' {
		return start, false
	}
	inClass := false
	for k := start + 1; k < L; k++ {
		c := line[k]
		if c == '\\' {
			k++
			continue
		}
		if c == '[' {
			inClass = true
			continue
		}
		if c == ']' {
			inClass = false
			continue
		}
		if c == '/' && !inClass {
			for k+1 < L && ((line[k+1] >= 'a' && line[k+1] <= 'z') || (line[k+1] >= 'A' && line[k+1] <= 'Z')) {
				k++
			}
			return k, true
		}
	}
	return start, false
}

// ---- TypeScript / JavaScript Structural Skeleton ----

func skeletonizeTSJS(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanCStyleStructure(lines, cStyleTSJS)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Collapse top-level import statements into a compact summary at first import site.
	importCount := 0
	importSpanLines := 0
	firstImportLine := -1
	var singleImportLine string
	importSkip := make([]bool, n)
	for i := 0; i < n; {
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			i++
			continue
		}
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "import{") {
			if strings.HasPrefix(t, "import ... //") {
				// Already a skeleton import summary line; leave untouched.
				i++
				continue
			}
			if firstImportLine < 0 {
				firstImportLine = i
			}
			importCount++
			j := i
			importSkip[j] = true
			if meta[i].braceEnd > 0 || strings.HasSuffix(t, "{") || strings.HasSuffix(t, ",") {
				for j+1 < n && j-i < 40 {
					j++
					importSkip[j] = true
					jt := strings.TrimSpace(lines[j])
					if meta[j].braceEnd == 0 && (strings.HasSuffix(jt, ";") || strings.Contains(jt, " from ") || strings.Contains(jt, "'") || strings.Contains(jt, "\"")) {
						break
					}
				}
			}
			span := j - i + 1
			importSpanLines += span
			if importCount == 1 && span == 1 {
				singleImportLine = strings.TrimRight(lines[i], " \t\r")
			}
			i = j + 1
			continue
		}
		i++
	}

	emitImports := func() {
		if importCount == 0 {
			return
		}
		if importCount == 1 && importSpanLines == 1 && singleImportLine != "" {
			out = append(out, singleImportLine)
		} else {
			out = append(out, fmt.Sprintf("import ... // %d imports", importCount))
			if importSpanLines > 1 {
				omittedTotal += importSpanLines - 1
			}
		}
		importCount = 0
	}

	findBlockOpen := func(start, baseDepth int, isDefaultStmt bool) (openLine, openCol, closeLine int, ok bool) {
		limit := start + 14
		if limit > n {
			limit = n
		}
		prevCode := ""
		for k := start; k < limit; k++ {
			t := strings.TrimSpace(lines[k])
			code := trimTrailingCStyleLineComment(t)
			if k > start && meta[k].braceStart == baseDepth && meta[k].parenStart == 0 && !meta[k].inCommentStart {
				if baseDepth == 0 && isTSTopLevelDeclBoundary(t, isDefaultStmt, prevCode) {
					return -1, -1, -1, false
				}
			}
			if meta[k].bodyOpenCol >= 0 && meta[k].bodyCloseLine > k && meta[k].braceEnd >= baseDepth+1 {
				return k, meta[k].bodyOpenCol, meta[k].bodyCloseLine, true
			}
			if meta[k].braceStart == baseDepth && meta[k].braceEnd == baseDepth && meta[k].parenEnd == 0 && !meta[k].inCommentStart {
				if strings.HasSuffix(code, ";") {
					return -1, -1, -1, false
				}
				if isDefaultStmt && code != "" && !isTSDefaultStatementContinues(code, lines, k+1, limit) {
					return -1, -1, -1, false
				}
			}
			if code != "" && !strings.HasPrefix(code, "//") && !strings.HasPrefix(code, "/*") && !strings.HasPrefix(code, "*") {
				prevCode = code
			}
		}
		return -1, -1, -1, false
	}

	formatSigPrefix := func(start, openLine, openCol int) string {
		if start == openLine {
			return strings.TrimRight(lines[openLine][:openCol], " \t\r")
		}
		var sb strings.Builder
		for k := start; k < openLine; k++ {
			sb.WriteString(strings.TrimRight(lines[k], " \t\r"))
			sb.WriteByte('\n')
		}
		sb.WriteString(strings.TrimRight(lines[openLine][:openCol], " \t\r"))
		return sb.String()
	}

	var walkTSClassBody func(bodyStart, bodyEnd, classDepth int)
	walkTSClassBody = func(bodyStart, bodyEnd, classDepth int) {
		fieldKept := 0
		for i := bodyStart; i < bodyEnd; {
			if meta[i].braceStart != classDepth || meta[i].inCommentStart {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
				if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				} else if t != "" {
					omittedTotal++
				}
				i++
				continue
			}
			// Decorators inside class
			if strings.HasPrefix(t, "@") {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Method / constructor / arrow property opening a block
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, classDepth, false); hasBlk && closeLine < bodyEnd {
				declCount++
				totalFnLines := closeLine - i + 1
				innerBodyLines := closeLine - openLine - 1
				if totalFnLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
					for k := i; k <= closeLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					sig := formatSigPrefix(i, openLine, openCol)
					omitStart := origLineNums[clampLineIdx(openLine+1, n)]
					omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
					diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, &diagBudget, "    //")
					if len(diags) == 0 {
						out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, omitStart, omitEnd, innerBodyLines))
					} else {
						var fb strings.Builder
						fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStart, omitEnd, innerBodyLines)
						for _, dl := range diags {
							fb.WriteByte('\n')
							fb.WriteString(dl)
						}
						fb.WriteString("\n  }")
						out = append(out, fb.String())
					}
					omittedTotal += innerBodyLines
				}
				i = closeLine + 1
				continue
			}
			// Single-line or multi-line compact field/method signature (e.g. 1-line body or abstract signature)
			if meta[i].parenEnd > 0 {
				endLine := i
				for endLine+1 < bodyEnd && (meta[endLine].parenEnd > 0 || meta[endLine].braceEnd > classDepth) {
					endLine++
				}
				for k := i; k <= endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				i = endLine + 1
				continue
			}
			if fieldKept < 16 && meta[i].braceEnd == classDepth && meta[i].parenEnd == 0 {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				fieldKept++
			} else {
				omittedTotal++
			}
			i++
		}
	}

	for i := 0; i < n; {
		if importSkip[i] {
			if i == firstImportLine {
				emitImports()
			}
			i++
			continue
		}
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			i++
			continue
		}
		t := strings.TrimSpace(lines[i])
		if t == "" {
			i++
			continue
		}
		if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
			if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				diagBudget--
			}
			i++
			continue
		}
		if strings.HasPrefix(t, "import ... //") {
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++
			continue
		}
		if strings.HasPrefix(t, "@") {
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++
			continue
		}

		// Strip optional leading export / default / declare / abstract / async modifiers to classify.
		core := stripTSModifiers(t)

		switch {
		case strings.HasPrefix(core, "interface ") || strings.HasPrefix(core, "enum "):
			declCount++
			if openLine, _, closeLine, hasBlk := findBlockOpen(i, 0, false); hasBlk {
				span := closeLine - i + 1
				if span <= codeSkeletonMaxStructLines {
					for k := i; k <= closeLine; k++ {
						if strings.TrimSpace(lines[k]) != "" {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						} else {
							omittedTotal++
						}
					}
				} else {
					headEnd := i + 20
					if headEnd < openLine+1 {
						headEnd = openLine + 1
					}
					for k := i; k < headEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					midOmitted := closeLine - headEnd
					out = append(out, fmt.Sprintf("  /* [L%d-L%d, %d lines omitted] */", origLineNums[headEnd], origLineNums[closeLine-1], midOmitted))
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					omittedTotal += midOmitted
				}
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(core, "type "):
			declCount++
			if openLine, _, closeLine, hasBlk := findBlockOpen(i, 0, false); hasBlk {
				span := closeLine - i + 1
				if span <= codeSkeletonMaxStructLines {
					for k := i; k <= closeLine; k++ {
						if strings.TrimSpace(lines[k]) != "" {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						} else {
							omittedTotal++
						}
					}
				} else {
					headEnd := i + 15
					if headEnd < openLine+1 {
						headEnd = openLine + 1
					}
					for k := i; k < headEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					midOmitted := closeLine - headEnd
					out = append(out, fmt.Sprintf("  /* [L%d-L%d, %d lines omitted] */", origLineNums[headEnd], origLineNums[closeLine-1], midOmitted))
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					omittedTotal += midOmitted
				}
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(core, "class "):
			declCount++
			if openLine, _, closeLine, hasBlk := findBlockOpen(i, 0, false); hasBlk {
				for k := i; k <= openLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				walkTSClassBody(openLine+1, closeLine, 1)
				out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(core, "function ") || strings.HasPrefix(core, "function*"):
			declCount++
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0, false); hasBlk {
				totalFnLines := closeLine - i + 1
				innerBodyLines := closeLine - openLine - 1
				if totalFnLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
					for k := i; k <= closeLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					sig := formatSigPrefix(i, openLine, openCol)
					omitStart := origLineNums[clampLineIdx(openLine+1, n)]
					omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
					diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, &diagBudget, "  //")
					if len(diags) == 0 {
						out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, omitStart, omitEnd, innerBodyLines))
					} else {
						var fb strings.Builder
						fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStart, omitEnd, innerBodyLines)
						for _, dl := range diags {
							fb.WriteByte('\n')
							fb.WriteString(dl)
						}
						fb.WriteString("\n}")
						out = append(out, fb.String())
					}
					omittedTotal += innerBodyLines
				}
				i = closeLine + 1
				continue
			}
			endLine := i
			for endLine+1 < n && (meta[endLine].parenEnd > 0 || meta[endLine].braceEnd > 0) {
				endLine++
			}
			for k := i; k <= endLine; k++ {
				out = append(out, strings.TrimRight(lines[k], " \t\r"))
			}
			i = endLine + 1

		case strings.HasPrefix(t, "export ") || strings.HasPrefix(core, "const ") || strings.HasPrefix(core, "let ") || strings.HasPrefix(core, "var "):
			isExport := strings.HasPrefix(t, "export ")
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0, false); hasBlk {
				declCount++
				totalLines := closeLine - i + 1
				innerBodyLines := closeLine - openLine - 1
				if totalLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
					for k := i; k <= closeLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					sig := formatSigPrefix(i, openLine, openCol)
					omitStart := origLineNums[clampLineIdx(openLine+1, n)]
					omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
					diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, &diagBudget, "  //")
					if len(diags) == 0 {
						out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, omitStart, omitEnd, innerBodyLines))
					} else {
						var fb strings.Builder
						fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStart, omitEnd, innerBodyLines)
						for _, dl := range diags {
							fb.WriteByte('\n')
							fb.WriteString(dl)
						}
						fb.WriteString("\n}")
						out = append(out, fb.String())
					}
					omittedTotal += innerBodyLines
				}
				i = closeLine + 1
				continue
			}
			if isExport && meta[i].braceEnd == 0 && meta[i].parenEnd == 0 {
				declCount++
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
			} else if isExport {
				// Multi-line non-brace export (e.g. export const X = [\n...\n];)
				endLine := i
				for endLine+1 < n && (meta[endLine].parenEnd > 0 || meta[endLine].braceEnd > 0) {
					endLine++
				}
				span := endLine - i + 1
				if span <= codeSkeletonTinyFuncLines {
					for k := i; k <= endLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					declCount++
					out = append(out, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[endLine], span-1))
					omittedTotal += span - 1
				}
				i = endLine + 1
				continue
			} else {
				omittedTotal++
			}
			i++

		default:
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0, true); hasBlk {
				// Top-level statement block (e.g. IIFE, namespace, describe/it test block)
				span := closeLine - i + 1
				innerBodyLines := closeLine - openLine - 1
				if span > codeSkeletonTinyFuncLines && innerBodyLines >= codeSkeletonMinFoldBody {
					sig := formatSigPrefix(i, openLine, openCol)
					omitStart := origLineNums[clampLineIdx(openLine+1, n)]
					omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
					diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, &diagBudget, "  //")
					if len(diags) == 0 {
						out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, omitStart, omitEnd, innerBodyLines))
					} else {
						var fb strings.Builder
						fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStart, omitEnd, innerBodyLines)
						for _, dl := range diags {
							fb.WriteByte('\n')
							fb.WriteString(dl)
						}
						fb.WriteString("\n}")
						out = append(out, fb.String())
					}
					omittedTotal += innerBodyLines
					i = closeLine + 1
					continue
				}
			}
			omittedTotal++
			i++
		}
	}

	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

func trimTrailingCStyleLineComment(t string) string {
	inSingle := false
	inDouble := false
	inTemplate := false
	for i := 0; i < len(t); i++ {
		c := t[i]
		if inSingle {
			if c == '\\' {
				i++
				continue
			}
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inTemplate {
			if c == '\\' {
				i++
				continue
			}
			if c == '`' {
				inTemplate = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inTemplate = true
		case '/':
			if i+1 < len(t) && t[i+1] == '/' {
				return strings.TrimSpace(t[:i])
			}
		}
	}
	return strings.TrimSpace(t)
}

func isTSTopLevelDeclBoundary(trimmed string, fromDefault bool, prevCode string) bool {
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "@") ||
		strings.HasPrefix(trimmed, "export ") ||
		strings.HasPrefix(trimmed, "import ") ||
		strings.HasPrefix(trimmed, "import{") ||
		strings.HasPrefix(trimmed, "declare ") ||
		strings.HasPrefix(trimmed, "abstract ") {
		return true
	}
	core := stripTSModifiers(trimmed)
	if strings.HasPrefix(core, "interface ") ||
		strings.HasPrefix(core, "type ") ||
		strings.HasPrefix(core, "enum ") ||
		strings.HasPrefix(core, "const ") ||
		strings.HasPrefix(core, "let ") ||
		strings.HasPrefix(core, "var ") {
		return true
	}
	if strings.HasPrefix(core, "function ") ||
		strings.HasPrefix(core, "function*") ||
		strings.HasPrefix(core, "class ") {
		if fromDefault {
			return true
		}
		if prevCode == "export default" || strings.HasSuffix(prevCode, "=") {
			return false
		}
		return true
	}
	return false
}

func isTSDefaultStatementContinues(code string, lines []string, nextStart, limit int) bool {
	if strings.HasSuffix(code, "=>") || strings.HasSuffix(code, "=") ||
		strings.HasSuffix(code, ",") || strings.HasSuffix(code, "(") ||
		strings.HasSuffix(code, "[") || strings.HasSuffix(code, "?") ||
		strings.HasSuffix(code, ":") || strings.HasSuffix(code, "&&") ||
		strings.HasSuffix(code, "||") || strings.HasSuffix(code, ".") {
		return true
	}
	for _, kw := range []string{"namespace ", "if ", "if(", "for ", "for(", "while ", "while(", "switch ", "switch(", "try", "else", "catch", "finally", "do"} {
		if code == kw || strings.HasPrefix(code, kw) {
			return true
		}
	}
	for k := nextStart; k < limit; k++ {
		nt := strings.TrimSpace(lines[k])
		if nt == "" || strings.HasPrefix(nt, "//") || strings.HasPrefix(nt, "/*") || strings.HasPrefix(nt, "*") {
			continue
		}
		return strings.HasPrefix(nt, "{")
	}
	return false
}

func stripTSModifiers(t string) string {
	s := t
	for {
		switch {
		case strings.HasPrefix(s, "export "):
			s = strings.TrimSpace(s[len("export "):])
		case strings.HasPrefix(s, "default "):
			s = strings.TrimSpace(s[len("default "):])
		case strings.HasPrefix(s, "declare "):
			s = strings.TrimSpace(s[len("declare "):])
		case strings.HasPrefix(s, "abstract "):
			s = strings.TrimSpace(s[len("abstract "):])
		case strings.HasPrefix(s, "async "):
			s = strings.TrimSpace(s[len("async "):])
		default:
			return s
		}
	}
}
// ---- Python Indentation-Based Structural Skeleton ----

type pyLineMeta struct {
	indent         int
	inTripleStart  bool
	parenStart     int
	parenEnd       int
	isBlankComment bool
}

func scanPythonStructure(lines []string) ([]pyLineMeta, bool) {
	n := len(lines)
	meta := make([]pyLineMeta, n)
	inTriple := byte(0) // '"' or '\'' when inside triple-quoted string
	parenDepth := 0

	for i := 0; i < n; i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		meta[i] = pyLineMeta{
			indent:         leadingIndentWidth(line),
			inTripleStart:  inTriple != 0,
			parenStart:     parenDepth,
			isBlankComment: trimmed == "" || strings.HasPrefix(trimmed, "#"),
		}
		L := len(line)
		inSingle := false
		inDouble := false
		for j := 0; j < L; j++ {
			c := line[j]
			if inTriple != 0 {
				if c == '\\' {
					j++
					continue
				}
				if c == inTriple && j+2 < L && line[j+1] == inTriple && line[j+2] == inTriple {
					inTriple = 0
					j += 2
				}
				continue
			}
			if inDouble {
				if c == '\\' {
					j++
					continue
				}
				if c == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				if c == '\\' {
					j++
					continue
				}
				if c == '\'' {
					inSingle = false
				}
				continue
			}
			if c == '#' {
				break
			}
			if (c == '"' || c == '\'') && j+2 < L && line[j+1] == c && line[j+2] == c {
				inTriple = c
				j += 2
				continue
			}
			if c == '"' {
				inDouble = true
				continue
			}
			if c == '\'' {
				inSingle = true
				continue
			}
			switch c {
			case '(', '[', '{':
				parenDepth++
			case ')', ']', '}':
				if parenDepth > 0 {
					parenDepth--
				}
			}
		}
		meta[i].parenEnd = parenDepth
	}
	if inTriple != 0 || parenDepth != 0 {
		return nil, false
	}
	return meta, true
}

func extractPyDocstringFirstLine(lines []string, meta []pyLineMeta, bodyStart, bodyEnd int) (docSummary string, afterDoc int, ok bool) {
	if bodyStart > bodyEnd || bodyStart >= len(lines) {
		return "", bodyStart, false
	}
	line := lines[bodyStart]
	t := strings.TrimSpace(line)
	prefixLen := 0
	for prefixLen < len(t) && prefixLen < 2 {
		c := t[prefixLen] | 0x20
		if c == 'r' || c == 'u' || c == 'f' || c == 'b' {
			prefixLen++
			continue
		}
		break
	}
	rest := t[prefixLen:]
	var delim string
	switch {
	case strings.HasPrefix(rest, `"""`):
		delim = `"""`
	case strings.HasPrefix(rest, `'''`):
		delim = `'''`
	default:
		return "", bodyStart, false
	}

	indentStr := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	afterOpen := rest[3:]
	// Single-line docstring
	if closePos := strings.Index(afterOpen, delim); closePos >= 0 {
		first := truncateUTF8Runes(strings.TrimSpace(afterOpen[:closePos]), 100)
		return indentStr + delim + first + delim, bodyStart + 1, true
	}

	// Multi-line docstring: find closing delimiter line.
	docEnd := bodyStart + 1
	firstContent := strings.TrimSpace(afterOpen)
	for docEnd <= bodyEnd {
		lt := strings.TrimSpace(lines[docEnd])
		if closePos := strings.Index(lt, delim); closePos >= 0 {
			if firstContent == "" {
				firstContent = strings.TrimSpace(lt[:closePos])
			}
			break
		}
		if firstContent == "" && lt != "" {
			firstContent = lt
		}
		docEnd++
	}
	if docEnd > bodyEnd {
		return "", bodyStart, false
	}
	firstContent = truncateUTF8Runes(firstContent, 100)
	return indentStr + delim + firstContent + delim, docEnd + 1, true
}

func skeletonizePython(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanPythonStructure(lines)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	findSigEnd := func(start int) (int, bool) {
		limit := start + 16
		if limit > n {
			limit = n
		}
		for k := start; k < limit; k++ {
			if meta[k].parenEnd == 0 {
				t := stripPyInlineComment(lines[k])
				if strings.HasSuffix(t, ":") {
					return k, true
				}
				if k > start {
					return -1, false
				}
			}
		}
		return -1, false
	}

	findBlockEnd := func(sigEnd, headerIndent int) int {
		end := sigEnd
		for k := sigEnd + 1; k < n; k++ {
			if meta[k].inTripleStart || meta[k].parenStart > 0 {
				end = k
				continue
			}
			if meta[k].isBlankComment {
				continue
			}
			if meta[k].indent <= headerIndent {
				break
			}
			end = k
		}
		return end
	}

	// Summarize top-level import / from ... import statements.
	importCount := 0
	importSpanLines := 0
	firstImportLine := -1
	var singleImportLine string
	importSkip := make([]bool, n)
	for i := 0; i < n; {
		if meta[i].indent != 0 || meta[i].inTripleStart || meta[i].parenStart > 0 {
			i++
			continue
		}
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "from ") {
			if firstImportLine < 0 {
				firstImportLine = i
			}
			importCount++
			j := i
			importSkip[j] = true
			for j+1 < n && (meta[j].parenEnd > 0 || strings.HasSuffix(strings.TrimRight(lines[j], " \t"), `\`)) {
				j++
				importSkip[j] = true
			}
			span := j - i + 1
			importSpanLines += span
			if importCount == 1 && span == 1 {
				singleImportLine = strings.TrimRight(lines[i], " \t\r")
			}
			i = j + 1
			continue
		}
		i++
	}

	emitImports := func() {
		if importCount == 0 {
			return
		}
		if importCount == 1 && importSpanLines == 1 && singleImportLine != "" {
			out = append(out, singleImportLine)
		} else {
			out = append(out, fmt.Sprintf("import ...  # %d imports", importCount))
			if importSpanLines > 1 {
				omittedTotal += importSpanLines - 1
			}
		}
		importCount = 0
	}

	var walkPyBlock func(start, end, expectedIndent int, inClass bool)
	walkPyBlock = func(start, end, expectedIndent int, inClass bool) {
		var pendingDecorators []string
		attrKept := 0
		for i := start; i <= end && i < n; {
			if !inClass && importSkip[i] {
				if i == firstImportLine {
					emitImports()
				}
				pendingDecorators = nil
				i++
				continue
			}
			if meta[i].inTripleStart || meta[i].parenStart > 0 {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if strings.HasPrefix(t, "#") {
				if i == 0 && strings.HasPrefix(t, "#!") {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
				} else if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				}
				i++
				continue
			}
			if meta[i].indent != expectedIndent {
				i++
				continue
			}
			if strings.HasPrefix(t, "@") {
				j := i
				for j+1 <= end && meta[j].parenEnd > 0 {
					j++
				}
				for k := i; k <= j; k++ {
					pendingDecorators = append(pendingDecorators, strings.TrimRight(lines[k], " \t\r"))
				}
				i = j + 1
				continue
			}

			if strings.HasPrefix(t, "class ") {
				if sigEnd, okSig := findSigEnd(i); okSig {
					declCount++
					blkEnd := findBlockEnd(sigEnd, expectedIndent)
					if blkEnd > end {
						blkEnd = end
					}
					out = append(out, pendingDecorators...)
					pendingDecorators = nil
					for k := i; k <= sigEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					bodyStart := sigEnd + 1
					for bodyStart <= blkEnd && meta[bodyStart].isBlankComment {
						bodyStart++
					}
					if bodyStart <= blkEnd {
						classBodyIndent := meta[bodyStart].indent
						if docLine, afterDoc, hasDoc := extractPyDocstringFirstLine(lines, meta, bodyStart, blkEnd); hasDoc {
							out = append(out, docLine)
							if docSpan := afterDoc - bodyStart; docSpan > 1 {
								omittedTotal += docSpan - 1
							}
							bodyStart = afterDoc
						}
						if bodyStart <= blkEnd {
							walkPyBlock(bodyStart, blkEnd, classBodyIndent, true)
						}
					}
					i = blkEnd + 1
					continue
				}
			}

			if strings.HasPrefix(t, "def ") || strings.HasPrefix(t, "async def ") {
				if sigEnd, okSig := findSigEnd(i); okSig {
					declCount++
					blkEnd := findBlockEnd(sigEnd, expectedIndent)
					if blkEnd > end {
						blkEnd = end
					}
					out = append(out, pendingDecorators...)
					pendingDecorators = nil
					totalFnLines := blkEnd - i + 1
					bodyStart := sigEnd + 1
					for bodyStart <= blkEnd && strings.TrimSpace(lines[bodyStart]) == "" {
						bodyStart++
					}
					bodyLines := blkEnd - bodyStart + 1
					if bodyStart > blkEnd || totalFnLines <= codeSkeletonTinyFuncLines || bodyLines < codeSkeletonMinFoldBody {
						for k := i; k <= blkEnd; k++ {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						}
					} else {
						for k := i; k <= sigEnd; k++ {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						}
						indentStr := lines[bodyStart][:len(lines[bodyStart])-len(strings.TrimLeft(lines[bodyStart], " \t"))]
						if docLine, afterDoc, hasDoc := extractPyDocstringFirstLine(lines, meta, bodyStart, blkEnd); hasDoc {
							out = append(out, docLine)
							if docSpan := afterDoc - bodyStart; docSpan > 1 {
								omittedTotal += docSpan - 1
							}
							bodyStart = afterDoc
							for bodyStart <= blkEnd && strings.TrimSpace(lines[bodyStart]) == "" {
								bodyStart++
							}
						}
						if bodyStart <= blkEnd {
							remLines := blkEnd - bodyStart + 1
							if remLines < codeSkeletonMinFoldBody {
								for k := bodyStart; k <= blkEnd; k++ {
									out = append(out, strings.TrimRight(lines[k], " \t\r"))
								}
							} else {
								out = append(out, fmt.Sprintf("%s# [L%d-L%d, %d lines omitted]", indentStr, origLineNums[bodyStart], origLineNums[blkEnd], remLines))
								diags := collectSkeletonDiagLines(lines, origLineNums, bodyStart, blkEnd+1, codeSkeletonMaxFuncDiags, &diagBudget, indentStr+"#")
								out = append(out, diags...)
								omittedTotal += remLines
							}
						}
					}
					i = blkEnd + 1
					continue
				}
			}

			pendingDecorators = nil
			// Keep brief class attributes / top-level UPPER_CASE constants.
			endStmt := i
			for endStmt+1 <= end && meta[endStmt].parenEnd > 0 {
				endStmt++
			}
			span := endStmt - i + 1
			if inClass && attrKept < 16 && span == 1 && (strings.Contains(t, ":") || strings.Contains(t, "=")) && !strings.HasPrefix(t, "if ") {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				attrKept++
			} else if !inClass && attrKept < 12 && span == 1 && isPyConstantLine(t) {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				attrKept++
			} else if !inClass && strings.HasPrefix(t, "if __name__") {
				blkEnd := findBlockEnd(i, expectedIndent)
				if blkEnd > end {
					blkEnd = end
				}
				if blkEnd-i+1 <= codeSkeletonTinyFuncLines {
					for k := i; k <= blkEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					out = append(out, fmt.Sprintf("    # [L%d-L%d, %d lines omitted]", origLineNums[i+1], origLineNums[blkEnd], blkEnd-i))
					omittedTotal += blkEnd - i
				}
				i = blkEnd + 1
				continue
			} else {
				omittedTotal += span
			}
			i = endStmt + 1
		}
	}

	walkPyBlock(0, n-1, 0, false)
	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

func stripPyInlineComment(line string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\\' {
				i++
				continue
			}
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if c == '\'' {
			inSingle = true
		} else if c == '"' {
			inDouble = true
		} else if c == '#' {
			return strings.TrimSpace(line[:i])
		}
	}
	return strings.TrimSpace(line)
}

func isPyConstantLine(t string) bool {
	eq := strings.IndexAny(t, "=:")
	if eq <= 0 {
		return false
	}
	lhs := strings.TrimSpace(t[:eq])
	if lhs == "" || len(lhs) > 48 {
		return false
	}
	hasUpper := false
	for i := 0; i < len(lhs); i++ {
		c := lhs[i]
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		} else if !((c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return hasUpper
}

// ---- Rust Structural Skeleton ----

func skeletonizeRust(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanCStyleStructure(lines, cStyleRust)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Summarize top-level `use` statements.
	useCount := 0
	useSpanLines := 0
	firstUseLine := -1
	var singleUseLine string
	useSkip := make([]bool, n)
	for i := 0; i < n; {
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			i++
			continue
		}
		t := strings.TrimSpace(lines[i])
		core := stripRustVisibility(t)
		if strings.HasPrefix(core, "use ") {
			if strings.HasPrefix(t, "use ...; //") {
				i++
				continue
			}
			if firstUseLine < 0 {
				firstUseLine = i
			}
			useCount++
			j := i
			for j < n {
				useSkip[j] = true
				if strings.Contains(lines[j], ";") && meta[j].braceEnd == 0 {
					break
				}
				j++
				if j-i > 40 {
					break
				}
			}
			if j >= n {
				j = n - 1
			}
			span := j - i + 1
			useSpanLines += span
			if useCount == 1 && span == 1 {
				singleUseLine = strings.TrimRight(lines[i], " \t\r")
			}
			i = j + 1
			continue
		}
		i++
	}

	emitUses := func() {
		if useCount == 0 {
			return
		}
		if useCount == 1 && useSpanLines == 1 && singleUseLine != "" {
			out = append(out, singleUseLine)
		} else {
			out = append(out, fmt.Sprintf("use ...; // %d use imports", useCount))
			if useSpanLines > 1 {
				omittedTotal += useSpanLines - 1
			}
		}
		useCount = 0
	}

	findBlockOpen := func(start, baseDepth int) (openLine, openCol, closeLine int, ok bool) {
		limit := start + 14
		if limit > n {
			limit = n
		}
		for k := start; k < limit; k++ {
			if meta[k].bodyOpenCol >= 0 && meta[k].bodyCloseLine > k && meta[k].braceEnd >= baseDepth+1 {
				return k, meta[k].bodyOpenCol, meta[k].bodyCloseLine, true
			}
			if meta[k].braceEnd == baseDepth && meta[k].parenEnd == 0 && strings.HasSuffix(strings.TrimSpace(lines[k]), ";") {
				return -1, -1, -1, false
			}
		}
		return -1, -1, -1, false
	}

	formatSigPrefix := func(start, openLine, openCol int) string {
		if start == openLine {
			return strings.TrimRight(lines[openLine][:openCol], " \t\r")
		}
		var sb strings.Builder
		for k := start; k < openLine; k++ {
			sb.WriteString(strings.TrimRight(lines[k], " \t\r"))
			sb.WriteByte('\n')
		}
		sb.WriteString(strings.TrimRight(lines[openLine][:openCol], " \t\r"))
		return sb.String()
	}

	emitFnBlock := func(start, openLine, openCol, closeLine int, diagPrefix, closeIndent string) {
		totalFnLines := closeLine - start + 1
		innerBodyLines := closeLine - openLine - 1
		if totalFnLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
			for k := start; k <= closeLine; k++ {
				out = append(out, strings.TrimRight(lines[k], " \t\r"))
			}
			return
		}
		sig := formatSigPrefix(start, openLine, openCol)
		sep := " "
		if strings.HasSuffix(sig, "\n") || sig == "" {
			sep = ""
		}
		omitStart := origLineNums[clampLineIdx(openLine+1, n)]
		omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
		diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, &diagBudget, diagPrefix)
		if len(diags) == 0 {
			out = append(out, fmt.Sprintf("%s%s{ /* [L%d-L%d, %d lines omitted] */ }", sig, sep, omitStart, omitEnd, innerBodyLines))
		} else {
			var fb strings.Builder
			fmt.Fprintf(&fb, "%s%s{ /* [L%d-L%d, %d lines omitted] */", sig, sep, omitStart, omitEnd, innerBodyLines)
			for _, dl := range diags {
				fb.WriteByte('\n')
				fb.WriteString(dl)
			}
			fb.WriteByte('\n')
			fb.WriteString(closeIndent)
			fb.WriteByte('}')
			out = append(out, fb.String())
		}
		omittedTotal += innerBodyLines
	}

	var walkRustContainer func(bodyStart, bodyEnd, depth int)
	walkRustContainer = func(bodyStart, bodyEnd, depth int) {
		var pendingAttrs []string
		for i := bodyStart; i < bodyEnd; {
			if meta[i].braceStart != depth || meta[i].inCommentStart {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
				if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				} else {
					omittedTotal++
				}
				i++
				continue
			}
			if strings.HasPrefix(t, "#[") {
				pendingAttrs = append(pendingAttrs, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			core := stripRustFnQualifiers(stripRustVisibility(t))
			if strings.HasPrefix(core, "fn ") {
				declCount++
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, depth); hasBlk && closeLine < bodyEnd {
					emitFnBlock(i, openLine, openCol, closeLine, "        //", "    ")
					i = closeLine + 1
					continue
				}
				// Trait method signature ending with ';' or multi-line signature with single-line '{ ... }'
				j := i
				for j+1 < bodyEnd && j-i < 14 {
					lt := strings.TrimSpace(lines[j])
					if meta[j].parenEnd == 0 && meta[j].braceEnd == depth &&
						(strings.HasSuffix(lt, ";") || strings.Contains(lt, "{")) {
						break
					}
					j++
				}
				for k := i; k <= j && k < bodyEnd; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				i = j + 1
				continue
			}
			if strings.HasPrefix(core, "type ") || strings.HasPrefix(core, "const ") {
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			pendingAttrs = nil
			omittedTotal++
			i++
		}
	}

	var pendingAttrs []string
	for i := 0; i < n; {
		if useSkip[i] {
			if i == firstUseLine {
				emitUses()
			}
			pendingAttrs = nil
			i++
			continue
		}
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			i++
			continue
		}
		t := strings.TrimSpace(lines[i])
		if t == "" {
			i++
			continue
		}
		if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
			if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				diagBudget--
			}
			i++
			continue
		}
		if strings.HasPrefix(t, "use ...; //") {
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++
			continue
		}
		if strings.HasPrefix(t, "#[") || strings.HasPrefix(t, "#![") {
			pendingAttrs = append(pendingAttrs, strings.TrimRight(lines[i], " \t\r"))
			i++
			continue
		}

		visStripped := stripRustVisibility(t)
		core := stripRustFnQualifiers(visStripped)

		switch {
		case strings.HasPrefix(visStripped, "struct ") || strings.HasPrefix(visStripped, "enum "):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if openLine, _, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				span := closeLine - i + 1
				if span <= codeSkeletonMaxStructLines {
					for k := i; k <= closeLine; k++ {
						if strings.TrimSpace(lines[k]) != "" {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						} else {
							omittedTotal++
						}
					}
				} else {
					headEnd := i + 20
					if headEnd < openLine+1 {
						headEnd = openLine + 1
					}
					for k := i; k < headEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					midOmitted := closeLine - headEnd
					out = append(out, fmt.Sprintf("    /* [L%d-L%d, %d lines omitted] */", origLineNums[headEnd], origLineNums[closeLine-1], midOmitted))
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					omittedTotal += midOmitted
				}
				i = closeLine + 1
				continue
			}
			// Tuple struct or unit struct (`struct Foo(i32);`)
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(visStripped, "trait ") || strings.HasPrefix(visStripped, "unsafe trait ") ||
			strings.HasPrefix(visStripped, "impl ") || strings.HasPrefix(visStripped, "impl<") ||
			strings.HasPrefix(visStripped, "unsafe impl"):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if openLine, _, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				for k := i; k <= openLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				walkRustContainer(openLine+1, closeLine, 1)
				out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(core, "fn "):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				emitFnBlock(i, openLine, openCol, closeLine, "    //", "")
				i = closeLine + 1
				continue
			}
			// Multi-line fn signature (e.g. `where` clause) whose body is single-line `{ ... }` or `;`.
			endLine := i
			for endLine+1 < n && endLine-i < 14 {
				lt := strings.TrimSpace(lines[endLine])
				if meta[endLine].parenEnd == 0 && meta[endLine].braceEnd == 0 &&
					(strings.HasSuffix(lt, ";") || strings.Contains(lt, "{")) {
					break
				}
				endLine++
			}
			for k := i; k <= endLine; k++ {
				out = append(out, strings.TrimRight(lines[k], " \t\r"))
			}
			i = endLine + 1

		case strings.HasPrefix(visStripped, "mod "):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				// Fold inline test/helper modules cleanly while preserving diagnostic lines.
				emitFnBlock(i, openLine, openCol, closeLine, "    //", "")
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(visStripped, "type ") || strings.HasPrefix(visStripped, "const ") || strings.HasPrefix(visStripped, "static "):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if meta[i].braceEnd == 0 && meta[i].parenEnd == 0 {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				innerBodyLines := closeLine - openLine - 1
				if closeLine-i+1 <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
					for k := i; k <= closeLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					sig := formatSigPrefix(i, openLine, openCol)
					out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, origLineNums[openLine+1], origLineNums[closeLine-1], innerBodyLines))
					omittedTotal += innerBodyLines
				}
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		case strings.HasPrefix(t, "macro_rules!"):
			declCount++
			out = append(out, pendingAttrs...)
			pendingAttrs = nil
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, 0); hasBlk {
				innerBodyLines := closeLine - openLine - 1
				if closeLine-i+1 <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
					for k := i; k <= closeLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					sig := formatSigPrefix(i, openLine, openCol)
					out = append(out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ }", sig, origLineNums[openLine+1], origLineNums[closeLine-1], innerBodyLines))
					omittedTotal += innerBodyLines
				}
				i = closeLine + 1
				continue
			}
			out = append(out, strings.TrimRight(lines[i], " \t\r"))
			i++

		default:
			pendingAttrs = nil
			omittedTotal++
			i++
		}
	}

	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

func stripRustVisibility(t string) string {
	if !strings.HasPrefix(t, "pub") {
		return t
	}
	if len(t) == 3 {
		return t
	}
	if t[3] == ' ' || t[3] == '\t' {
		return strings.TrimSpace(t[4:])
	}
	if t[3] == '(' {
		if closeParen := strings.IndexByte(t[3:], ')'); closeParen >= 0 {
			return strings.TrimSpace(t[3+closeParen+1:])
		}
	}
	return t
}

func stripRustFnQualifiers(t string) string {
	s := t
	for {
		switch {
		case strings.HasPrefix(s, "default "):
			s = strings.TrimSpace(s[len("default "):])
		case strings.HasPrefix(s, "const "):
			s = strings.TrimSpace(s[len("const "):])
		case strings.HasPrefix(s, "async "):
			s = strings.TrimSpace(s[len("async "):])
		case strings.HasPrefix(s, "unsafe "):
			s = strings.TrimSpace(s[len("unsafe "):])
		case strings.HasPrefix(s, "extern "):
			rest := strings.TrimSpace(s[len("extern "):])
			if strings.HasPrefix(rest, `"`) {
				if endQ := strings.IndexByte(rest[1:], '"'); endQ >= 0 {
					s = strings.TrimSpace(rest[endQ+2:])
					continue
				}
			}
			s = rest
		default:
			return s
		}
	}
}

// ---- Extended Language Content-Detection Helpers (Java, C/C++, C#, SQL, YAML, JSON Schema) ----

func isJavaPackageDeclLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "package ") || !strings.HasSuffix(trimmed, ";") {
		return false
	}
	rest := strings.TrimSpace(trimmed[len("package ") : len(trimmed)-1])
	if rest == "" || len(rest) > 128 {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func hasJavaTypeDeclSignal(t string) bool {
	core := stripJavaModifiers(t)
	return strings.HasPrefix(core, "class ") ||
		strings.HasPrefix(core, "interface ") ||
		strings.HasPrefix(core, "enum ") ||
		strings.HasPrefix(core, "record ")
}

func isCSharpNamespaceLine(t string) bool {
	if !strings.HasPrefix(t, "namespace ") {
		return false
	}
	rest := strings.TrimSpace(t[len("namespace "):])
	if rest == "" {
		return false
	}
	// File-scoped `namespace Foo.Bar;` or dotted `namespace Foo.Bar {`
	if strings.HasSuffix(rest, ";") {
		return true
	}
	ident := strings.TrimSpace(strings.TrimSuffix(rest, "{"))
	return strings.Contains(ident, ".") && !strings.ContainsAny(ident, " \t()")
}

func isCSharpAttributeLine(t string) bool {
	if !strings.HasPrefix(t, "[") || !strings.HasSuffix(t, "]") || len(t) < 4 {
		return false
	}
	// Distinguish C# `[Attribute]` from Rust `#[...]` and JSON arrays `["a"]`.
	inner := strings.TrimSpace(t[1 : len(t)-1])
	if inner == "" || inner[0] == '"' || inner[0] == '\'' || inner[0] == '{' || inner[0] == '[' || (inner[0] >= '0' && inner[0] <= '9') {
		return false
	}
	return (inner[0] >= 'A' && inner[0] <= 'Z') || strings.HasPrefix(inner, "assembly:") || strings.HasPrefix(inner, "return:")
}

func hasCSharpTypeOrMemberSignal(t string) bool {
	if strings.Contains(t, "{ get; set; }") || strings.Contains(t, "{ get; init; }") ||
		strings.Contains(t, "{ get; private set; }") || strings.Contains(t, "async Task<") ||
		strings.Contains(t, "async Task ") || strings.Contains(t, "IReadOnlyList<") ||
		strings.Contains(t, "IEnumerable<") || strings.Contains(t, "CancellationToken") {
		return true
	}
	if strings.HasPrefix(t, "internal ") || strings.HasPrefix(t, "public sealed ") ||
		strings.HasPrefix(t, "public partial ") || strings.HasPrefix(t, "public record ") ||
		strings.HasPrefix(t, "public struct ") {
		return true
	}
	return false
}

func isCCPPDeclSignal(t string) bool {
	if strings.HasPrefix(t, "namespace ") && !strings.HasSuffix(t, ";") {
		return true
	}
	if strings.HasPrefix(t, "struct ") && strings.Contains(t, "{") && !strings.Contains(t, ":") {
		return true
	}
	if strings.HasPrefix(t, "class ") && (strings.Contains(t, " : public ") || strings.Contains(t, " : private ") || strings.Contains(t, " : protected ")) {
		return true
	}
	if strings.HasPrefix(t, "int main(") || strings.HasPrefix(t, "static inline ") ||
		strings.HasPrefix(t, "inline ") || strings.HasPrefix(t, "virtual ") ||
		strings.HasPrefix(t, "constexpr ") || strings.HasPrefix(t, "void ") {
		return strings.Contains(t, "(")
	}
	if strings.Contains(t, "::") && strings.Contains(t, "(") && !strings.HasPrefix(t, "use ") {
		return true
	}
	return false
}

func isSQLStatementStartLine(t string) bool {
	upper := strings.ToUpper(t)
	for _, pfx := range []string{
		"CREATE TABLE ", "CREATE TABLE(", "CREATE OR REPLACE ", "CREATE TEMP TABLE ",
		"CREATE TEMPORARY TABLE ", "CREATE UNLOGGED TABLE ", "CREATE IF NOT EXISTS ",
		"CREATE INDEX ", "CREATE UNIQUE INDEX ", "CREATE VIEW ", "CREATE MATERIALIZED VIEW ",
		"CREATE FUNCTION ", "CREATE PROCEDURE ", "CREATE TRIGGER ", "CREATE TYPE ",
		"CREATE SCHEMA ", "CREATE EXTENSION ", "INSERT INTO ", "INSERT OR ",
		"ALTER TABLE ", "DROP TABLE ",
	} {
		if strings.HasPrefix(upper, pfx) {
			return true
		}
	}
	return false
}

func hasSQLSchemaKeyword(t string) bool {
	upper := strings.ToUpper(t)
	for _, kw := range []string{
		"PRIMARY KEY", "FOREIGN KEY", "NOT NULL", "REFERENCES ",
		"VARCHAR(", "TIMESTAMP", "BIGSERIAL", "AUTOINCREMENT",
		"VALUES", "LANGUAGE PLPGSQL", "LANGUAGE SQL", "RETURNS TABLE",
	} {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	return false
}

func looksLikeJSONSchemaOrOpenAPILines(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	first := ""
	last := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" {
			if first == "" {
				first = t
			}
			last = t
		}
	}
	if !strings.HasPrefix(first, "{") || !strings.HasSuffix(last, "}") {
		return false
	}
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(joined) < 64 {
		return false
	}
	// Fast substring pre-filter before full JSON parse.
	if !strings.Contains(joined, `"properties"`) &&
		!strings.Contains(joined, `"$schema"`) &&
		!strings.Contains(joined, `"openapi"`) &&
		!strings.Contains(joined, `"swagger"`) &&
		!strings.Contains(joined, `"paths"`) &&
		!strings.Contains(joined, `"$defs"`) &&
		!strings.Contains(joined, `"definitions"`) {
		return false
	}
	parsed, ok := parseSingleJSONDocument(joined)
	if !ok {
		return false
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return false
	}
	return looksLikeJSONSchemaOrOpenAPI(root)
}

func isJSONSchemaPrimitiveTypeName(s string) bool {
	switch s {
	case "string", "number", "integer", "boolean", "array", "object", "null":
		return true
	default:
		return false
	}
}

func isJSONSchemaTypeValue(v any) bool {
	if s, ok := v.(string); ok {
		return isJSONSchemaPrimitiveTypeName(s)
	}
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return false
	}
	for _, elem := range arr {
		s, ok := elem.(string)
		if !ok || !isJSONSchemaPrimitiveTypeName(s) {
			return false
		}
	}
	return true
}

func isJSONSchemaObjectNode(m map[string]any) bool {
	if tVal, hasT := m["type"]; hasT && isJSONSchemaTypeValue(tVal) {
		return true
	}
	if ref, ok := m["$ref"].(string); ok && strings.TrimSpace(ref) != "" {
		return true
	}
	if _, ok := m["properties"].(map[string]any); ok {
		return true
	}
	if _, ok := m["items"].(map[string]any); ok {
		return true
	}
	if _, ok := m["items"].([]any); ok {
		return true
	}
	if _, ok := m["enum"].([]any); ok {
		return true
	}
	if _, ok := m["anyOf"].([]any); ok {
		return true
	}
	if _, ok := m["oneOf"].([]any); ok {
		return true
	}
	if _, ok := m["allOf"].([]any); ok {
		return true
	}
	return false
}

func looksLikeJSONSchemaOrOpenAPI(root map[string]any) bool {
	if len(root) == 0 {
		return false
	}
	if oa, ok := root["openapi"].(string); ok && strings.TrimSpace(oa) != "" {
		if _, hasPaths := root["paths"].(map[string]any); hasPaths {
			return true
		}
		if _, hasComp := root["components"].(map[string]any); hasComp {
			return true
		}
		if _, hasInfo := root["info"].(map[string]any); hasInfo {
			return true
		}
	}
	if sw, ok := root["swagger"].(string); ok && strings.TrimSpace(sw) != "" {
		if _, hasPaths := root["paths"].(map[string]any); hasPaths {
			return true
		}
		if _, hasDefs := root["definitions"].(map[string]any); hasDefs {
			return true
		}
	}
	if sc, ok := root["$schema"].(string); ok && strings.Contains(strings.ToLower(sc), "schema") {
		return true
	}
	if paths, ok := root["paths"].(map[string]any); ok && len(paths) > 0 {
		if _, hasComp := root["components"].(map[string]any); hasComp {
			for _, pv := range paths {
				pm, ok := pv.(map[string]any)
				if !ok {
					continue
				}
				for _, m := range []string{"get", "post", "put", "patch", "delete", "head", "options"} {
					if _, hasM := pm[m].(map[string]any); hasM {
						return true
					}
				}
			}
		}
	}
	hasDefsRoot := false
	for _, defsKey := range []string{"$defs", "definitions"} {
		if defs, ok := root[defsKey].(map[string]any); ok && len(defs) > 0 {
			hasDefsRoot = true
			for _, dv := range defs {
				if dm, ok := dv.(map[string]any); ok && isJSONSchemaObjectNode(dm) {
					return true
				}
			}
		}
	}
	if props, ok := root["properties"].(map[string]any); ok && len(props) > 0 {
		hasSchemaRootHint := hasDefsRoot
		if tp, ok := root["type"].(string); ok && tp == "object" {
			hasSchemaRootHint = true
		}
		if !hasSchemaRootHint {
			return false
		}
		schemaProps := 0
		for _, pv := range props {
			pm, ok := pv.(map[string]any)
			if !ok {
				continue
			}
			if isJSONSchemaObjectNode(pm) {
				schemaProps++
			}
		}
		if schemaProps > 0 {
			return true
		}
	}
	return false
}

func isValidYAMLKeyToken(key string) bool {
	if key == "" || len(key) > 96 {
		return false
	}
	if strings.HasPrefix(key, `"`) && strings.HasSuffix(key, `"`) && len(key) >= 2 {
		return true
	}
	if strings.HasPrefix(key, `'`) && strings.HasSuffix(key, `'`) && len(key) >= 2 {
		return true
	}
	if key == "<<" {
		return true
	}
	if strings.ContainsAny(key, " \t{}[]()<>|&*!@`") {
		return false
	}
	// Reject URLs/timestamps/line numbers/logs like "http", "12", "2026-01-01T00"
	if key == "http" || key == "https" || isAllASCIIDigits(key) {
		return false
	}
	c0 := key[0]
	return (c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z') || c0 == '_' || c0 == '.' || c0 == '/'
}

func parseYAMLKeyValueLine(trimmed string) (key, val string, isList bool, ok bool) {
	s := trimmed
	if strings.HasPrefix(s, "- ") {
		isList = true
		s = strings.TrimSpace(s[2:])
		if s == "" {
			return "", "", true, false
		}
	} else if s == "-" {
		return "", "", true, false
	}
	// Find unquoted ':' followed by EOL or space.
	inSingle := false
	inDouble := false
	colonIdx := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case ':':
			if i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' {
				colonIdx = i
			}
		}
		if colonIdx >= 0 {
			break
		}
	}
	if colonIdx <= 0 {
		return "", "", isList, false
	}
	k := strings.TrimSpace(s[:colonIdx])
	if !isValidYAMLKeyToken(k) {
		return "", "", isList, false
	}
	return k, strings.TrimSpace(s[colonIdx+1:]), isList, true
}

func looksLikeYAMLDocument(lines []string) bool {
	if len(lines) < 8 {
		return false
	}
	topKeys := 0
	nestedLines := 0
	yamlLines := 0
	nonEmpty := 0
	inBlockScalar := false
	blockScalarIndent := -1

	limit := len(lines)
	if limit > 120 {
		limit = 120
	}
	for i := 0; i < limit; i++ {
		raw := lines[i]
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		// Hard reject non-YAML structured formats (diffs, HTTP dumps, tests, compiler errors).
		if strings.HasPrefix(t, "diff --git ") || strings.HasPrefix(t, "@@ ") ||
			strings.HasPrefix(t, "HTTP/1.") || strings.HasPrefix(t, "HTTP/2") ||
			strings.HasPrefix(t, "=== RUN") || strings.HasPrefix(t, "--- PASS:") ||
			strings.HasPrefix(t, "--- FAIL:") || strings.HasPrefix(t, "Traceback (") {
			return false
		}
		ind := leadingIndentWidth(raw)
		if inBlockScalar {
			if ind > blockScalarIndent {
				yamlLines++
				nonEmpty++
				continue
			}
			inBlockScalar = false
			blockScalarIndent = -1
		}
		if strings.HasPrefix(t, "#") {
			continue
		}
		if t == "---" || t == "..." {
			yamlLines++
			nonEmpty++
			continue
		}
		nonEmpty++
		if k, v, isList, ok := parseYAMLKeyValueLine(t); ok {
			yamlLines++
			if ind == 0 && !isList {
				topKeys++
			} else {
				nestedLines++
			}
			_ = k
			if isYAMLBlockScalarHeader(v) {
				inBlockScalar = true
				blockScalarIndent = ind
			}
			continue
		}
		if strings.HasPrefix(t, "- ") || t == "-" {
			yamlLines++
			if ind > 0 {
				nestedLines++
			}
			if strings.HasPrefix(t, "- ") && isYAMLBlockScalarHeader(strings.TrimSpace(t[2:])) {
				inBlockScalar = true
				blockScalarIndent = ind
			}
			continue
		}
	}
	if nonEmpty < 6 || nestedLines < 3 || topKeys < 1 {
		return false
	}
	if topKeys == 1 && nestedLines < 5 {
		return false
	}
	return yamlLines*4 >= nonEmpty*3
}

// ---- Shared C-Style Block Helper for Java / C++ / C# ----

func formatCStyleSigPrefix(lines []string, start, openLine, openCol int) string {
	if start == openLine {
		return strings.TrimRight(lines[openLine][:openCol], " \t\r")
	}
	var sb strings.Builder
	for k := start; k < openLine; k++ {
		sb.WriteString(strings.TrimRight(lines[k], " \t\r"))
		sb.WriteByte('\n')
	}
	beforeBrace := strings.TrimRight(lines[openLine][:openCol], " \t\r")
	if strings.TrimSpace(beforeBrace) != "" {
		sb.WriteString(beforeBrace)
	} else {
		return strings.TrimRight(sb.String(), "\n")
	}
	return sb.String()
}

func emitCStyleFoldedBlock(out *[]string, lines []string, origLineNums []int, start, openLine, openCol, closeLine int, diagBudget *int, omittedTotal *int) {
	n := len(lines)
	totalLines := closeLine - start + 1
	innerBodyLines := closeLine - openLine - 1
	if totalLines <= codeSkeletonTinyFuncLines || innerBodyLines < codeSkeletonMinFoldBody {
		for k := start; k <= closeLine; k++ {
			*out = append(*out, strings.TrimRight(lines[k], " \t\r"))
		}
		return
	}
	sig := formatCStyleSigPrefix(lines, start, openLine, openCol)
	indent := lines[start][:len(lines[start])-len(strings.TrimLeft(lines[start], " \t"))]
	diagPrefix := indent + "    //"
	omitStart := origLineNums[clampLineIdx(openLine+1, n)]
	omitEnd := origLineNums[clampLineIdx(closeLine-1, n)]
	diags := collectSkeletonDiagLines(lines, origLineNums, openLine+1, closeLine, codeSkeletonMaxFuncDiags, diagBudget, diagPrefix)
	closeTrail := strings.TrimSpace(lines[closeLine])
	closeSuffix := "}"
	if strings.HasPrefix(closeTrail, "}") && len(closeTrail) > 1 {
		// Preserve trailing `;` on C++ struct/class or anonymous class initializers like `};`.
		rest := strings.TrimSpace(closeTrail[1:])
		if rest == ";" {
			closeSuffix = "};"
		}
	}
	if len(diags) == 0 {
		*out = append(*out, fmt.Sprintf("%s { /* [L%d-L%d, %d lines omitted] */ %s", sig, omitStart, omitEnd, innerBodyLines, closeSuffix))
	} else {
		var fb strings.Builder
		fmt.Fprintf(&fb, "%s { /* [L%d-L%d, %d lines omitted] */", sig, omitStart, omitEnd, innerBodyLines)
		for _, dl := range diags {
			fb.WriteByte('\n')
			fb.WriteString(dl)
		}
		fb.WriteByte('\n')
		fb.WriteString(indent)
		fb.WriteString(closeSuffix)
		*out = append(*out, fb.String())
	}
	*omittedTotal += innerBodyLines
}

// ---- Java Structural Skeleton ----

func stripJavaModifiers(t string) string {
	s := t
	for {
		matched := false
		for _, mod := range []string{
			"public ", "protected ", "private ", "abstract ", "final ",
			"static ", "sealed ", "non-sealed ", "strictfp ", "synchronized ",
			"native ", "default ", "transient ", "volatile ",
		} {
			if strings.HasPrefix(s, mod) {
				s = strings.TrimSpace(s[len(mod):])
				matched = true
				break
			}
		}
		if !matched {
			return s
		}
	}
}

func isJavaTypeDecl(t string) bool {
	core := stripJavaModifiers(t)
	return strings.HasPrefix(core, "class ") ||
		strings.HasPrefix(core, "interface ") ||
		strings.HasPrefix(core, "@interface ") ||
		strings.HasPrefix(core, "enum ") ||
		strings.HasPrefix(core, "record ")
}

func skeletonizeJava(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanCStyleStructure(lines, cStyleJava)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Collapse top-level import statements.
	importCount := 0
	importSpanLines := 0
	firstImportLine := -1
	var singleImportLine string
	importSkip := make([]bool, n)
	for i := 0; i < n; i++ {
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			continue
		}
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "import ") {
			if strings.HasPrefix(t, "import ...; //") {
				continue
			}
			if firstImportLine < 0 {
				firstImportLine = i
			}
			importCount++
			importSkip[i] = true
			importSpanLines++
			if importCount == 1 {
				singleImportLine = strings.TrimRight(lines[i], " \t\r")
			}
		}
	}

	emitImports := func() {
		if importCount == 0 {
			return
		}
		if importCount == 1 && importSpanLines == 1 && singleImportLine != "" {
			out = append(out, singleImportLine)
		} else {
			out = append(out, fmt.Sprintf("import ...; // %d imports", importCount))
			if importSpanLines > 1 {
				omittedTotal += importSpanLines - 1
			}
		}
		importCount = 0
	}

	findBlockOpen := func(start, endLimit, baseDepth int) (openLine, openCol, closeLine int, ok bool) {
		limit := start + 14
		if limit > endLimit {
			limit = endLimit
		}
		for k := start; k < limit; k++ {
			if meta[k].inCommentStart {
				continue
			}
			if meta[k].bodyOpenCol >= 0 && meta[k].bodyCloseLine > k && meta[k].bodyCloseLine <= endLimit && meta[k].braceEnd >= baseDepth+1 {
				return k, meta[k].bodyOpenCol, meta[k].bodyCloseLine, true
			}
			if meta[k].braceEnd == baseDepth && meta[k].parenEnd == 0 {
				code := trimTrailingCStyleLineComment(strings.TrimSpace(lines[k]))
				if strings.HasSuffix(code, ";") {
					return -1, -1, -1, false
				}
			}
		}
		return -1, -1, -1, false
	}

	var walkJavaScope func(start, end, depth int)
	walkJavaScope = func(start, end, depth int) {
		var pendingAnns []string
		fieldKept := 0
		omittedMembers := 0
		omittedMemberIndent := ""
		var omittedMemberDiags []string
		for i := start; i < end; {
			if depth == 0 && importSkip[i] {
				if i == firstImportLine {
					emitImports()
				}
				pendingAnns = nil
				i++
				continue
			}
			if meta[i].braceStart != depth || meta[i].inCommentStart {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
				if strings.HasPrefix(t, "// ... ") && strings.HasSuffix(t, " more members omitted") {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
				} else if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				} else {
					omittedTotal++
				}
				i++
				continue
			}
			if depth == 0 && (strings.HasPrefix(t, "package ") || strings.HasPrefix(t, "import ...; //")) {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Annotations: `@Override`, `@Service`, `@RequestMapping(...)`
			if strings.HasPrefix(t, "@") && !strings.HasPrefix(t, "@interface ") {
				j := i
				for j+1 < end && (meta[j].parenEnd > 0 || meta[j].braceEnd > depth) {
					j++
				}
				if j-i+1 <= 4 {
					for k := i; k <= j; k++ {
						pendingAnns = append(pendingAnns, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					pendingAnns = append(pendingAnns, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[j], j-i))
					omittedTotal += j - i
				}
				i = j + 1
				continue
			}

			// Nested or top-level class / interface / enum / record container.
			if isJavaTypeDecl(t) {
				declCount++
				out = append(out, pendingAnns...)
				pendingAnns = nil
				if openLine, _, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk && closeLine < end {
					for k := i; k <= openLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					walkJavaScope(openLine+1, closeLine, depth+1)
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					i = closeLine + 1
					continue
				}
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}

			// Methods, constructors, static initializer blocks, or multi-line brace fields.
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk && closeLine < end {
				declCount++
				out = append(out, pendingAnns...)
				pendingAnns = nil
				emitCStyleFoldedBlock(&out, lines, origLineNums, i, openLine, openCol, closeLine, &diagBudget, &omittedTotal)
				i = closeLine + 1
				continue
			}

			// Fields, enum constants, abstract/interface method declarations.
			j := i
			for j+1 < end && (meta[j].parenEnd > 0 || meta[j].braceEnd > depth) {
				j++
			}
			span := j - i + 1
			if depth > 0 && fieldKept < 24 {
				out = append(out, pendingAnns...)
				pendingAnns = nil
				if span <= codeSkeletonTinyFuncLines {
					for k := i; k <= j; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					out = append(out, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[j], span-1))
					omittedTotal += span - 1
				}
				fieldKept++
			} else {
				pendingAnns = nil
				omittedTotal += span
				indent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
				if depth > 0 {
					if omittedMemberIndent == "" {
						omittedMemberIndent = indent
					}
					omittedMembers++
				}
				diags := collectSkeletonDiagLines(lines, origLineNums, i, j+1, codeSkeletonMaxFuncDiags, &diagBudget, indent+"//")
				if depth > 0 {
					omittedMemberDiags = append(omittedMemberDiags, diags...)
				} else {
					out = append(out, diags...)
				}
			}
			i = j + 1
		}
		if omittedMembers > 0 {
			out = append(out, fmt.Sprintf("%s// ... %d more members omitted", omittedMemberIndent, omittedMembers))
			out = append(out, omittedMemberDiags...)
		}
	}

	walkJavaScope(0, n, 0)
	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

// ---- C / C++ Structural Skeleton ----

func isCCPPContainerDecl(t string) bool {
	s := t
	for _, pfx := range []string{"typedef ", "static ", "inline ", "extern "} {
		if strings.HasPrefix(s, pfx) {
			s = strings.TrimSpace(s[len(pfx):])
		}
	}
	return strings.HasPrefix(s, "namespace ") ||
		s == "namespace {" ||
		strings.HasPrefix(s, "extern \"C\"") ||
		strings.HasPrefix(s, "class ") ||
		strings.HasPrefix(s, "struct ") ||
		strings.HasPrefix(s, "union ")
}

func isCCPPAccessLabel(t string) bool {
	return t == "public:" || t == "protected:" || t == "private:" ||
		strings.HasPrefix(t, "public:") || strings.HasPrefix(t, "protected:") || strings.HasPrefix(t, "private:")
}

func skeletonizeCCPP(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanCStyleStructure(lines, cStyleCCPP)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Collect top-level #include lines so huge include lists (> 6) compact cleanly while keeping key includes.
	var includeLines []int
	for i := 0; i < n; i++ {
		if meta[i].braceStart == 0 && meta[i].isPreprocessor {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "#include ") || strings.HasPrefix(t, "#include<") || strings.HasPrefix(t, "#include\"") {
				includeLines = append(includeLines, i)
			}
		}
	}
	compactIncludes := len(includeLines) > 6
	includeKeep := make(map[int]bool, 4)
	includeSummaryAt := -1
	if compactIncludes {
		includeKeep[includeLines[0]] = true
		includeKeep[includeLines[1]] = true
		includeKeep[includeLines[2]] = true
		includeSummaryAt = includeLines[3]
		includeKeep[includeLines[len(includeLines)-1]] = true
	}

	findBlockOpen := func(start, endLimit, baseDepth int) (openLine, openCol, closeLine int, ok bool) {
		limit := start + 14
		if limit > endLimit {
			limit = endLimit
		}
		for k := start; k < limit; k++ {
			if meta[k].inCommentStart || meta[k].isPreprocessor {
				continue
			}
			if meta[k].bodyOpenCol >= 0 && meta[k].bodyCloseLine > k && meta[k].bodyCloseLine < endLimit && meta[k].braceEnd >= baseDepth+1 {
				return k, meta[k].bodyOpenCol, meta[k].bodyCloseLine, true
			}
			if meta[k].braceEnd == baseDepth && meta[k].parenEnd == 0 {
				code := trimTrailingCStyleLineComment(strings.TrimSpace(lines[k]))
				if strings.HasSuffix(code, ";") {
					return -1, -1, -1, false
				}
			}
		}
		return -1, -1, -1, false
	}

	defineKept := 0
	var walkCCPPScope func(start, end, depth int)
	walkCCPPScope = func(start, end, depth int) {
		var pendingTemplates []string
		memberKept := 0
		omittedMembers := 0
		omittedMemberIndent := ""
		var omittedMemberDiags []string
		for i := start; i < end; {
			if meta[i].isPreprocessor {
				// Consume full multi-line macro continuation.
				j := i
				for j+1 < end && meta[j+1].isPreprocessor && strings.HasSuffix(strings.TrimRight(lines[j], " \t\r"), `\`) {
					j++
				}
				t := strings.TrimSpace(lines[i])
				if depth == 0 && compactIncludes && (strings.HasPrefix(t, "#include ") || strings.HasPrefix(t, "#include<") || strings.HasPrefix(t, "#include\"")) {
					if includeKeep[i] {
						out = append(out, strings.TrimRight(lines[i], " \t\r"))
					} else if i == includeSummaryAt {
						foldedInc := len(includeLines) - 4
						out = append(out, fmt.Sprintf("// ... +%d more #include directives", foldedInc))
						omittedTotal += foldedInc
					}
					i = j + 1
					continue
				}
				if strings.HasPrefix(t, "#define ") {
					span := j - i + 1
					if span <= codeSkeletonTinyFuncLines && defineKept < 24 {
						for k := i; k <= j; k++ {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						}
						defineKept++
					} else if span > codeSkeletonTinyFuncLines {
						out = append(out, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[j], span-1))
						omittedTotal += span - 1
						defineKept++
					} else {
						omittedTotal += span
					}
					i = j + 1
					continue
				}
				// Keep #include (when <= 6), #pragma, #ifndef/#ifdef/#endif header guards.
				if strings.HasPrefix(t, "#include") || strings.HasPrefix(t, "#pragma") ||
					strings.HasPrefix(t, "#ifndef") || strings.HasPrefix(t, "#ifdef") ||
					strings.HasPrefix(t, "#endif") || strings.HasPrefix(t, "#if ") || strings.HasPrefix(t, "#else") || strings.HasPrefix(t, "#elif") {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					if j > i {
						omittedTotal += j - i
					}
				} else {
					omittedTotal += j - i + 1
				}
				i = j + 1
				continue
			}

			if meta[i].braceStart != depth || meta[i].inCommentStart {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
				if (strings.HasPrefix(t, "// ... +") && strings.Contains(t, "#include")) ||
					(strings.HasPrefix(t, "// ... ") && strings.HasSuffix(t, " more members omitted")) {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
				} else if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				} else {
					omittedTotal++
				}
				i++
				continue
			}

			// Buffer template<...> headers.
			if strings.HasPrefix(t, "template<") || strings.HasPrefix(t, "template <") {
				j := i
				for j+1 < end && j-i < 6 && !strings.Contains(lines[j], ">") {
					j++
				}
				for k := i; k <= j; k++ {
					pendingTemplates = append(pendingTemplates, strings.TrimRight(lines[k], " \t\r"))
				}
				i = j + 1
				continue
			}

			if depth > 0 && isCCPPAccessLabel(t) {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}

			// Enum / enum class blocks.
			if strings.HasPrefix(t, "enum ") || strings.HasPrefix(t, "typedef enum ") {
				declCount++
				out = append(out, pendingTemplates...)
				pendingTemplates = nil
				if openLine, _, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
					span := closeLine - i + 1
					if span <= codeSkeletonMaxStructLines {
						for k := i; k <= closeLine; k++ {
							if strings.TrimSpace(lines[k]) != "" {
								out = append(out, strings.TrimRight(lines[k], " \t\r"))
							} else {
								omittedTotal++
							}
						}
					} else {
						headEnd := i + 18
						if headEnd < openLine+1 {
							headEnd = openLine + 1
						}
						for k := i; k < headEnd; k++ {
							out = append(out, strings.TrimRight(lines[k], " \t\r"))
						}
						midOmitted := closeLine - headEnd
						out = append(out, fmt.Sprintf("  /* [L%d-L%d, %d lines omitted] */", origLineNums[headEnd], origLineNums[closeLine-1], midOmitted))
						out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
						omittedTotal += midOmitted
					}
					i = closeLine + 1
					continue
				}
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}

			// Namespace, extern "C", class, struct, union containers.
			if isCCPPContainerDecl(t) {
				if openLine, _, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
					// If it's a pure C struct without nested functions and small, keep compact; otherwise walk members.
					declCount++
					out = append(out, pendingTemplates...)
					pendingTemplates = nil
					for k := i; k <= openLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					walkCCPPScope(openLine+1, closeLine, depth+1)
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					i = closeLine + 1
					continue
				}
			}

			// Function / method definition with { ... } body.
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
				declCount++
				out = append(out, pendingTemplates...)
				pendingTemplates = nil
				emitCStyleFoldedBlock(&out, lines, origLineNums, i, openLine, openCol, closeLine, &diagBudget, &omittedTotal)
				i = closeLine + 1
				continue
			}

			// Prototypes, member fields, typedefs, using aliases.
			j := i
			for j+1 < end && (meta[j].parenEnd > 0 || meta[j].braceEnd > depth) {
				j++
			}
			span := j - i + 1
			isMemberDecl := strings.HasSuffix(trimTrailingCStyleLineComment(strings.TrimSpace(lines[j])), ";") ||
				strings.HasPrefix(t, "using ") || strings.HasPrefix(t, "typedef ")
			if memberKept < 28 && isMemberDecl {
				out = append(out, pendingTemplates...)
				pendingTemplates = nil
				if span <= codeSkeletonTinyFuncLines {
					for k := i; k <= j; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					out = append(out, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[j], span-1))
					omittedTotal += span - 1
				}
				memberKept++
				declCount++
			} else {
				pendingTemplates = nil
				omittedTotal += span
				indent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
				diags := collectSkeletonDiagLines(lines, origLineNums, i, j+1, codeSkeletonMaxFuncDiags, &diagBudget, indent+"//")
				if isMemberDecl {
					if omittedMemberIndent == "" {
						omittedMemberIndent = indent
					}
					omittedMembers++
					omittedMemberDiags = append(omittedMemberDiags, diags...)
				} else {
					out = append(out, diags...)
				}
			}
			i = j + 1
		}
		if omittedMembers > 0 {
			out = append(out, fmt.Sprintf("%s// ... %d more members omitted", omittedMemberIndent, omittedMembers))
			out = append(out, omittedMemberDiags...)
		}
	}

	walkCCPPScope(0, n, 0)
	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

// ---- C# Structural Skeleton ----

func stripCSharpModifiers(t string) string {
	s := t
	for {
		matched := false
		for _, mod := range []string{
			"public ", "private ", "protected ", "internal ", "static ",
			"abstract ", "sealed ", "partial ", "readonly ", "ref ",
			"file ", "new ", "unsafe ", "virtual ", "override ", "extern ", "async ",
		} {
			if strings.HasPrefix(s, mod) {
				s = strings.TrimSpace(s[len(mod):])
				matched = true
				break
			}
		}
		if !matched {
			return s
		}
	}
}

func isCSharpTypeDecl(t string) bool {
	core := stripCSharpModifiers(t)
	return strings.HasPrefix(core, "class ") ||
		strings.HasPrefix(core, "struct ") ||
		strings.HasPrefix(core, "interface ") ||
		strings.HasPrefix(core, "record ") ||
		strings.HasPrefix(core, "enum ")
}

func skeletonizeCSharp(lines []string, origLineNums []int) (string, int, bool) {
	meta, ok := scanCStyleStructure(lines, cStyleCSharp)
	if !ok {
		return "", 0, false
	}
	n := len(lines)
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Summarize top-level `using ...;` / `global using ...;` directives.
	usingCount := 0
	usingSpanLines := 0
	firstUsingLine := -1
	var singleUsingLine string
	usingSkip := make([]bool, n)
	for i := 0; i < n; i++ {
		if meta[i].braceStart != 0 || meta[i].inCommentStart {
			continue
		}
		t := strings.TrimSpace(lines[i])
		if (strings.HasPrefix(t, "using ") || strings.HasPrefix(t, "global using ")) && strings.HasSuffix(t, ";") {
			if strings.HasPrefix(t, "using ...; //") {
				continue
			}
			if firstUsingLine < 0 {
				firstUsingLine = i
			}
			usingCount++
			usingSkip[i] = true
			usingSpanLines++
			if usingCount == 1 {
				singleUsingLine = strings.TrimRight(lines[i], " \t\r")
			}
		}
	}

	emitUsings := func() {
		if usingCount == 0 {
			return
		}
		if usingCount == 1 && usingSpanLines == 1 && singleUsingLine != "" {
			out = append(out, singleUsingLine)
		} else {
			out = append(out, fmt.Sprintf("using ...; // %d usings", usingCount))
			if usingSpanLines > 1 {
				omittedTotal += usingSpanLines - 1
			}
		}
		usingCount = 0
	}

	findBlockOpen := func(start, endLimit, baseDepth int) (openLine, openCol, closeLine int, ok bool) {
		limit := start + 14
		if limit > endLimit {
			limit = endLimit
		}
		for k := start; k < limit; k++ {
			if meta[k].inCommentStart {
				continue
			}
			if meta[k].bodyOpenCol >= 0 && meta[k].bodyCloseLine > k && meta[k].bodyCloseLine < endLimit && meta[k].braceEnd >= baseDepth+1 {
				return k, meta[k].bodyOpenCol, meta[k].bodyCloseLine, true
			}
			if meta[k].braceEnd == baseDepth && meta[k].parenEnd == 0 {
				code := trimTrailingCStyleLineComment(strings.TrimSpace(lines[k]))
				if strings.HasSuffix(code, ";") {
					return -1, -1, -1, false
				}
			}
		}
		return -1, -1, -1, false
	}

	var walkCSharpScope func(start, end, depth int)
	walkCSharpScope = func(start, end, depth int) {
		var pendingAttrs []string
		memberKept := 0
		omittedMembers := 0
		omittedMemberIndent := ""
		var omittedMemberDiags []string
		for i := start; i < end; {
			if depth == 0 && usingSkip[i] {
				if i == firstUsingLine {
					emitUsings()
				}
				pendingAttrs = nil
				i++
				continue
			}
			if meta[i].braceStart != depth || meta[i].inCommentStart {
				i++
				continue
			}
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
				if strings.HasPrefix(t, "// ... ") && strings.HasSuffix(t, " more members omitted") {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
				} else if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
					out = append(out, strings.TrimRight(lines[i], " \t\r"))
					diagBudget--
				} else {
					omittedTotal++
				}
				i++
				continue
			}
			if depth == 0 && strings.HasPrefix(t, "using ...; //") {
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Attributes `[ApiController]`, `[HttpGet("...")]`
			if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
				pendingAttrs = append(pendingAttrs, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Namespace: file-scoped `namespace Foo.Bar;` or block-scoped `namespace Foo.Bar { ... }`
			if strings.HasPrefix(t, "namespace ") {
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				if openLine, _, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
					for k := i; k <= openLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					walkCSharpScope(openLine+1, closeLine, depth+1)
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					i = closeLine + 1
					continue
				}
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Type declarations: class / struct / interface / record / enum
			if isCSharpTypeDecl(t) {
				declCount++
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				if openLine, _, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
					for k := i; k <= openLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					walkCSharpScope(openLine+1, closeLine, depth+1)
					out = append(out, strings.TrimRight(lines[closeLine], " \t\r"))
					i = closeLine + 1
					continue
				}
				// Positional record (`public record User(string Id, string Name);`)
				out = append(out, strings.TrimRight(lines[i], " \t\r"))
				i++
				continue
			}
			// Methods, constructors, multi-line properties/indexers with { ... } body.
			if openLine, openCol, closeLine, hasBlk := findBlockOpen(i, end, depth); hasBlk {
				declCount++
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				emitCStyleFoldedBlock(&out, lines, origLineNums, i, openLine, openCol, closeLine, &diagBudget, &omittedTotal)
				i = closeLine + 1
				continue
			}
			// Fields, auto-properties (`{ get; set; }`), expression-bodied members, interface methods.
			j := i
			for j+1 < end && (meta[j].parenEnd > 0 || meta[j].braceEnd > depth) {
				j++
			}
			span := j - i + 1
			if memberKept < 24 {
				out = append(out, pendingAttrs...)
				pendingAttrs = nil
				if span <= codeSkeletonTinyFuncLines {
					for k := i; k <= j; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				} else {
					out = append(out, fmt.Sprintf("%s /* [L%d-L%d, %d lines omitted] */", strings.TrimRight(lines[i], " \t\r"), origLineNums[i+1], origLineNums[j], span-1))
					omittedTotal += span - 1
				}
				memberKept++
				declCount++
			} else {
				pendingAttrs = nil
				omittedTotal += span
				indent := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], " \t"))]
				if omittedMemberIndent == "" {
					omittedMemberIndent = indent
				}
				omittedMembers++
				diags := collectSkeletonDiagLines(lines, origLineNums, i, j+1, codeSkeletonMaxFuncDiags, &diagBudget, indent+"//")
				omittedMemberDiags = append(omittedMemberDiags, diags...)
			}
			i = j + 1
		}
		if omittedMembers > 0 {
			out = append(out, fmt.Sprintf("%s// ... %d more members omitted", omittedMemberIndent, omittedMembers))
			out = append(out, omittedMemberDiags...)
		}
	}

	walkCSharpScope(0, n, 0)
	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

// ---- SQL Structural Skeleton ----

type sqlStmtSpan struct {
	startLine int
	endLine   int
	kind      string // "table", "index", "view", "routine", "type", "insert", "other"
	tableKey  string // normalized table name for consecutive single-row INSERT folding
}

func scanSQLDollarTag(s string, pos int) (string, bool) {
	if pos >= len(s) || s[pos] != '$' {
		return "", false
	}
	if pos+1 < len(s) && s[pos+1] == '$' {
		return "$$", true
	}
	j := pos + 1
	if j >= len(s) || !((s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || s[j] == '_') {
		return "", false
	}
	for j < len(s) && j-pos <= 24 {
		c := s[j]
		if c == '$' {
			return s[pos : j+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
		j++
	}
	return "", false
}

func classifySQLStatement(lines []string, start, end int) (kind, tableKey string) {
	var head strings.Builder
	for i := start; i <= end && i < start+4; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "--") {
			continue
		}
		if head.Len() > 0 {
			head.WriteByte(' ')
		}
		head.WriteString(t)
		if head.Len() >= 180 {
			break
		}
	}
	upper := strings.ToUpper(head.String())
	if strings.HasPrefix(upper, "INSERT ") {
		if idx := strings.Index(upper, "INTO "); idx >= 0 {
			rest := strings.TrimSpace(upper[idx+5:])
			tbl := rest
			if cut := strings.IndexAny(tbl, " \t("); cut > 0 {
				tbl = tbl[:cut]
			}
			return "insert", tbl
		}
		return "insert", ""
	}
	if strings.HasPrefix(upper, "CREATE ") {
		words := strings.Fields(upper)
		for _, w := range words[1:] {
			switch w {
			case "OR", "REPLACE", "TEMP", "TEMPORARY", "UNLOGGED", "UNIQUE", "MATERIALIZED", "CONCURRENTLY", "GLOBAL", "LOCAL", "DEFINER":
				continue
			case "TABLE":
				return "table", ""
			case "INDEX":
				return "index", ""
			case "VIEW":
				return "view", ""
			case "FUNCTION", "PROCEDURE", "TRIGGER":
				return "routine", ""
			case "TYPE", "DOMAIN", "ENUM":
				return "type", ""
			default:
				return "other", ""
			}
		}
	}
	return "other", ""
}

func parseSQLStatements(lines []string) ([]sqlStmtSpan, bool) {
	n := len(lines)
	var stmts []sqlStmtSpan
	inSingle := false
	inDouble := false
	inBacktick := false
	inBlockComment := false
	dollarTag := ""
	stmtStart := -1

	for i := 0; i < n; i++ {
		line := lines[i]
		L := len(line)
		for j := 0; j < L; j++ {
			c := line[j]
			if inBlockComment {
				if c == '*' && j+1 < L && line[j+1] == '/' {
					inBlockComment = false
					j++
				}
				continue
			}
			if dollarTag != "" {
				if c == '$' && j+len(dollarTag) <= L && line[j:j+len(dollarTag)] == dollarTag {
					tagLen := len(dollarTag)
					dollarTag = ""
					j += tagLen - 1
				}
				continue
			}
			if inSingle {
				if c == '\\' && j+1 < L && (line[j+1] == '\'' || line[j+1] == '\\') {
					j++
					continue
				}
				if c == '\'' {
					if j+1 < L && line[j+1] == '\'' {
						j++
						continue
					}
					inSingle = false
				}
				continue
			}
			if inDouble {
				if c == '"' {
					if j+1 < L && line[j+1] == '"' {
						j++
						continue
					}
					inDouble = false
				}
				continue
			}
			if inBacktick {
				if c == '`' {
					if j+1 < L && line[j+1] == '`' {
						j++
						continue
					}
					inBacktick = false
				}
				continue
			}
			if c == '-' && j+1 < L && line[j+1] == '-' {
				break
			}
			if c == '/' && j+1 < L && line[j+1] == '*' {
				inBlockComment = true
				j++
				continue
			}
			if c == ' ' || c == '\t' || c == '\r' {
				continue
			}
			if stmtStart < 0 {
				stmtStart = i
			}
			if c == '\'' {
				inSingle = true
				continue
			}
			if c == '"' {
				inDouble = true
				continue
			}
			if c == '`' {
				inBacktick = true
				continue
			}
			if c == '$' {
				if tag, ok := scanSQLDollarTag(line, j); ok {
					dollarTag = tag
					j += len(tag) - 1
					continue
				}
			}
			if c == ';' {
				kind, tbl := classifySQLStatement(lines, stmtStart, i)
				stmts = append(stmts, sqlStmtSpan{startLine: stmtStart, endLine: i, kind: kind, tableKey: tbl})
				stmtStart = -1
			}
		}
	}
	if inSingle || inDouble || inBacktick || inBlockComment || dollarTag != "" {
		return nil, false
	}
	if stmtStart >= 0 {
		kind, tbl := classifySQLStatement(lines, stmtStart, n-1)
		stmts = append(stmts, sqlStmtSpan{startLine: stmtStart, endLine: n - 1, kind: kind, tableKey: tbl})
	}
	return stmts, true
}

func findSQLValuesKeyword(lines []string, start, end int) (valuesLine, valuesByteEnd int, ok bool) {
	inSingle := false
	inDouble := false
	inBacktick := false
	inBlockComment := false
	dollarTag := ""
	parenDepth := 0

	for i := start; i <= end; i++ {
		line := lines[i]
		L := len(line)
		for j := 0; j < L; j++ {
			c := line[j]
			if inBlockComment {
				if c == '*' && j+1 < L && line[j+1] == '/' {
					inBlockComment = false
					j++
				}
				continue
			}
			if dollarTag != "" {
				if c == '$' && j+len(dollarTag) <= L && line[j:j+len(dollarTag)] == dollarTag {
					tagLen := len(dollarTag)
					dollarTag = ""
					j += tagLen - 1
				}
				continue
			}
			if inSingle {
				if c == '\\' && j+1 < L && (line[j+1] == '\'' || line[j+1] == '\\') {
					j++
					continue
				}
				if c == '\'' {
					if j+1 < L && line[j+1] == '\'' {
						j++
						continue
					}
					inSingle = false
				}
				continue
			}
			if inDouble {
				if c == '"' {
					if j+1 < L && line[j+1] == '"' {
						j++
						continue
					}
					inDouble = false
				}
				continue
			}
			if inBacktick {
				if c == '`' {
					if j+1 < L && line[j+1] == '`' {
						j++
						continue
					}
					inBacktick = false
				}
				continue
			}
			if c == '-' && j+1 < L && line[j+1] == '-' {
				break
			}
			if c == '/' && j+1 < L && line[j+1] == '*' {
				inBlockComment = true
				j++
				continue
			}
			if c == '\'' {
				inSingle = true
				continue
			}
			if c == '"' {
				inDouble = true
				continue
			}
			if c == '`' {
				inBacktick = true
				continue
			}
			if c == '$' {
				if tag, okTag := scanSQLDollarTag(line, j); okTag {
					dollarTag = tag
					j += len(tag) - 1
					continue
				}
			}
			if c == '(' {
				parenDepth++
				continue
			}
			if c == ')' {
				if parenDepth > 0 {
					parenDepth--
				}
				continue
			}
			if parenDepth == 0 && (c == 'v' || c == 'V') && j+6 <= L && strings.EqualFold(line[j:j+6], "VALUES") {
				okPre := j == 0 || !isRE2WordByte(line[j-1])
				okPost := j+6 == L || !isRE2WordByte(line[j+6])
				if okPre && okPost {
					return i, j + 6, true
				}
			}
		}
	}
	return -1, -1, false
}

func foldSQLBulkInsertStmt(lines []string, origLineNums []int, start, end int, diagBudget *int) (folded []string, omitted int, didFold bool) {
	// Locate VALUES keyword outside comments, strings, quoted identifiers, dollar-quotes, and column lists.
	valuesLine, valuesByteEnd, okVal := findSQLValuesKeyword(lines, start, end)
	if !okVal {
		return nil, 0, false
	}

	// Scan comma-separated row tuples `( ... )` after VALUES across lines[valuesLine..end],
	// stopping as soon as the next non-whitespace/non-comment token after a tuple is NOT `,`
	// so trailing clauses like `ON CONFLICT (...) DO UPDATE ... RETURNING ...;` are preserved verbatim.
	type tupleSpan struct {
		startLine int
		endLine   int
		endCol    int
		text      string
	}
	var rows []tupleSpan
	inSingle := false
	inDouble := false
	inBacktick := false
	inBlockComment := false
	dollarTag := ""
	parenDepth := 0
	curStartLine := -1
	var curBuf strings.Builder
	hasSameLineFirstTuple := false
	expectTuple := true
	afterTuple := false
	stoppedAtSuffix := false

scanLoop:
	for i := valuesLine; i <= end; i++ {
		line := lines[i]
		L := len(line)
		startCol := 0
		if i == valuesLine {
			startCol = valuesByteEnd
		}
		for j := startCol; j < L; j++ {
			c := line[j]
			if inBlockComment {
				if parenDepth > 0 {
					curBuf.WriteByte(c)
				}
				if c == '*' && j+1 < L && line[j+1] == '/' {
					if parenDepth > 0 {
						curBuf.WriteByte('/')
					}
					inBlockComment = false
					j++
				}
				continue
			}
			if dollarTag != "" {
				if c == '$' && j+len(dollarTag) <= L && line[j:j+len(dollarTag)] == dollarTag {
					if parenDepth > 0 {
						curBuf.WriteString(dollarTag)
					}
					tagLen := len(dollarTag)
					dollarTag = ""
					j += tagLen - 1
					continue
				}
				if parenDepth > 0 {
					curBuf.WriteByte(c)
				}
				continue
			}
			if inSingle {
				if parenDepth > 0 {
					curBuf.WriteByte(c)
				}
				if c == '\\' && j+1 < L && (line[j+1] == '\'' || line[j+1] == '\\') {
					if parenDepth > 0 {
						curBuf.WriteByte(line[j+1])
					}
					j++
					continue
				}
				if c == '\'' {
					if j+1 < L && line[j+1] == '\'' {
						if parenDepth > 0 {
							curBuf.WriteByte(line[j+1])
						}
						j++
						continue
					}
					inSingle = false
				}
				continue
			}
			if inDouble {
				if parenDepth > 0 {
					curBuf.WriteByte(c)
				}
				if c == '"' {
					if j+1 < L && line[j+1] == '"' {
						if parenDepth > 0 {
							curBuf.WriteByte(line[j+1])
						}
						j++
						continue
					}
					inDouble = false
				}
				continue
			}
			if inBacktick {
				if parenDepth > 0 {
					curBuf.WriteByte(c)
				}
				if c == '`' {
					if j+1 < L && line[j+1] == '`' {
						if parenDepth > 0 {
							curBuf.WriteByte(line[j+1])
						}
						j++
						continue
					}
					inBacktick = false
				}
				continue
			}

			// Outside quotes/comments/dollar-quotes:
			if c == '-' && j+1 < L && line[j+1] == '-' {
				if parenDepth > 0 {
					curBuf.WriteString(line[j:])
				}
				break
			}
			if c == '/' && j+1 < L && line[j+1] == '*' {
				inBlockComment = true
				if parenDepth > 0 {
					curBuf.WriteString("/*")
				}
				j++
				continue
			}

			if parenDepth > 0 {
				if c == '\'' {
					inSingle = true
					curBuf.WriteByte(c)
					continue
				}
				if c == '"' {
					inDouble = true
					curBuf.WriteByte(c)
					continue
				}
				if c == '`' {
					inBacktick = true
					curBuf.WriteByte(c)
					continue
				}
				if c == '$' {
					if tag, okTag := scanSQLDollarTag(line, j); okTag {
						dollarTag = tag
						curBuf.WriteString(tag)
						j += len(tag) - 1
						continue
					}
				}
				if c == '(' {
					parenDepth++
					curBuf.WriteByte(c)
					continue
				}
				if c == ')' {
					parenDepth--
					curBuf.WriteByte(c)
					if parenDepth == 0 {
						rows = append(rows, tupleSpan{
							startLine: curStartLine,
							endLine:   i,
							endCol:    j + 1,
							text:      curBuf.String(),
						})
						curStartLine = -1
						afterTuple = true
					}
					continue
				}
				curBuf.WriteByte(c)
				continue
			}

			// At parenDepth == 0 between tuples:
			if c == ' ' || c == '\t' || c == '\r' {
				continue
			}
			if c == '(' {
				if !expectTuple {
					if afterTuple {
						stoppedAtSuffix = true
						break scanLoop
					}
					return nil, 0, false
				}
				curStartLine = i
				if i == valuesLine && len(rows) == 0 {
					hasSameLineFirstTuple = true
				}
				curBuf.Reset()
				parenDepth = 1
				curBuf.WriteByte('(')
				expectTuple = false
				continue
			}
			if c == ',' {
				if !afterTuple {
					return nil, 0, false
				}
				afterTuple = false
				expectTuple = true
				continue
			}
			// Next non-whitespace/non-comment token after a tuple is NOT `,` -> preserve entire trailing suffix verbatim!
			if afterTuple {
				stoppedAtSuffix = true
				break scanLoop
			}
			return nil, 0, false
		}
		if parenDepth > 0 {
			curBuf.WriteByte('\n')
		}
	}
	if parenDepth != 0 || inSingle || inDouble || inBacktick || inBlockComment || dollarTag != "" {
		return nil, 0, false
	}
	if !stoppedAtSuffix && expectTuple {
		return nil, 0, false
	}
	if len(rows) <= 8 {
		return nil, 0, false
	}

	var out []string
	if hasSameLineFirstTuple {
		for k := start; k < valuesLine; k++ {
			out = append(out, strings.TrimRight(lines[k], " \t\r"))
		}
		out = append(out, strings.TrimRight(lines[valuesLine][:valuesByteEnd], " \t\r"))
	} else {
		for k := start; k <= valuesLine; k++ {
			out = append(out, strings.TrimRight(lines[k], " \t\r"))
		}
	}
	out = append(out, "  "+rows[0].text+",")
	out = append(out, "  "+rows[1].text+",")
	foldedRows := len(rows) - 3
	out = append(out, fmt.Sprintf("  -- [... %d rows folded ...]", foldedRows))
	// Preserve any diagnostic lines inside folded middle rows.
	midStart := rows[2].startLine
	midEnd := rows[len(rows)-1].startLine
	if midEnd > midStart {
		diags := collectSkeletonDiagLines(lines, origLineNums, midStart, midEnd, codeSkeletonMaxFuncDiags, diagBudget, "  --")
		out = append(out, diags...)
	}
	lastRow := rows[len(rows)-1]
	sameLineSuffix := strings.TrimRight(lines[lastRow.endLine][lastRow.endCol:], " \t\r")
	out = append(out, "  "+lastRow.text+sameLineSuffix)
	for k := lastRow.endLine + 1; k <= end; k++ {
		out = append(out, strings.TrimRight(lines[k], " \t\r"))
	}

	origSpan := end - start + 1
	omittedLines := origSpan - len(out)
	if omittedLines <= 0 {
		omittedLines = foldedRows
	}
	return out, omittedLines, true
}

func skeletonizeSQL(lines []string, origLineNums []int) (string, int, bool) {
	n := len(lines)
	stmts, okParse := parseSQLStatements(lines)
	if !okParse || len(stmts) == 0 {
		return "", 0, false
	}
	var out []string
	omittedTotal := 0
	declCount := 0
	diagBudget := codeSkeletonMaxFileDiags

	// Preserve diagnostic comment lines occurring outside statements.
	emitInterStmtDiags := func(from, to int) {
		for k := from; k < to; k++ {
			t := strings.TrimSpace(lines[k])
			if (strings.HasPrefix(t, "--") || strings.HasPrefix(t, "/*")) && isCodeSkeletonDiagLine(t) && diagBudget > 0 {
				out = append(out, strings.TrimRight(lines[k], " \t\r"))
				diagBudget--
			}
		}
	}

	prevEnd := 0
	for idx := 0; idx < len(stmts); {
		st := stmts[idx]
		emitInterStmtDiags(prevEnd, st.startLine)

		// Consecutive single-row INSERT statements into the same table (> 8 statements).
		if st.kind == "insert" && st.tableKey != "" && st.endLine-st.startLine <= 2 {
			j := idx + 1
			for j < len(stmts) && stmts[j].kind == "insert" && stmts[j].tableKey == st.tableKey && stmts[j].endLine-stmts[j].startLine <= 2 {
				j++
			}
			runCount := j - idx
			if runCount > 8 {
				declCount++
				for r := idx; r < idx+2; r++ {
					for k := stmts[r].startLine; k <= stmts[r].endLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				}
				foldedRows := runCount - 3
				out = append(out, fmt.Sprintf("-- [... %d rows folded ...]", foldedRows))
				midDiags := collectSkeletonDiagLines(lines, origLineNums, stmts[idx+2].startLine, stmts[j-1].startLine, codeSkeletonMaxFuncDiags, &diagBudget, "--")
				out = append(out, midDiags...)
				for k := stmts[j-1].startLine; k <= stmts[j-1].endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				omittedTotal += foldedRows
				prevEnd = stmts[j-1].endLine + 1
				idx = j
				continue
			}
		}

		span := st.endLine - st.startLine + 1
		switch st.kind {
		case "insert":
			declCount++
			if folded, om, okFold := foldSQLBulkInsertStmt(lines, origLineNums, st.startLine, st.endLine, &diagBudget); okFold {
				out = append(out, folded...)
				omittedTotal += om
			} else {
				for k := st.startLine; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			}

		case "table", "type", "index":
			declCount++
			if span <= codeSkeletonMaxStructLines {
				for k := st.startLine; k <= st.endLine; k++ {
					t := strings.TrimSpace(lines[k])
					if t == "" {
						omittedTotal++
						continue
					}
					if strings.HasPrefix(t, "--") && !isCodeSkeletonDiagLine(t) && span > 15 {
						omittedTotal++
						continue
					}
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			} else {
				headEnd := st.startLine + 25
				tailStart := st.endLine - 2
				for k := st.startLine; k < headEnd; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				midOmitted := tailStart - headEnd
				out = append(out, fmt.Sprintf("  -- [L%d-L%d, %d lines omitted]", origLineNums[headEnd], origLineNums[tailStart-1], midOmitted))
				diags := collectSkeletonDiagLines(lines, origLineNums, headEnd, tailStart, codeSkeletonMaxFuncDiags, &diagBudget, "  --")
				out = append(out, diags...)
				for k := tailStart; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				omittedTotal += midOmitted
			}

		case "routine":
			declCount++
			if span <= codeSkeletonTinyFuncLines+2 {
				for k := st.startLine; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			} else {
				// Keep signature lines up through AS / BEGIN / $$ opener.
				hdrEnd := st.startLine
				for k := st.startLine; k <= st.endLine && k-st.startLine < 10; k++ {
					hdrEnd = k
					up := strings.ToUpper(strings.TrimSpace(lines[k]))
					if strings.Contains(up, "$$") || strings.HasSuffix(up, "BEGIN") || strings.HasSuffix(up, " AS") || up == "BEGIN" {
						break
					}
				}
				if st.endLine-hdrEnd >= codeSkeletonMinFoldBody+1 {
					for k := st.startLine; k <= hdrEnd; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
					midOmitted := st.endLine - hdrEnd - 1
					out = append(out, fmt.Sprintf("  -- [L%d-L%d, %d lines omitted]", origLineNums[hdrEnd+1], origLineNums[st.endLine-1], midOmitted))
					diags := collectSkeletonDiagLines(lines, origLineNums, hdrEnd+1, st.endLine, codeSkeletonMaxFuncDiags, &diagBudget, "  --")
					out = append(out, diags...)
					out = append(out, strings.TrimRight(lines[st.endLine], " \t\r"))
					omittedTotal += midOmitted
				} else {
					for k := st.startLine; k <= st.endLine; k++ {
						out = append(out, strings.TrimRight(lines[k], " \t\r"))
					}
				}
			}

		case "view":
			declCount++
			if span <= 12 {
				for k := st.startLine; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			} else {
				headEnd := st.startLine + 4
				tailStart := st.endLine - 1
				for k := st.startLine; k < headEnd; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				midOmitted := tailStart - headEnd
				out = append(out, fmt.Sprintf("  -- [L%d-L%d, %d lines omitted]", origLineNums[headEnd], origLineNums[tailStart-1], midOmitted))
				diags := collectSkeletonDiagLines(lines, origLineNums, headEnd, tailStart, codeSkeletonMaxFuncDiags, &diagBudget, "  --")
				out = append(out, diags...)
				for k := tailStart; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
				omittedTotal += midOmitted
			}

		default:
			if span <= 8 {
				for k := st.startLine; k <= st.endLine; k++ {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			} else {
				out = append(out, strings.TrimRight(lines[st.startLine], " \t\r"))
				out = append(out, fmt.Sprintf("  -- [L%d-L%d, %d lines omitted]", origLineNums[st.startLine+1], origLineNums[st.endLine-1], span-2))
				diags := collectSkeletonDiagLines(lines, origLineNums, st.startLine+1, st.endLine, codeSkeletonMaxFuncDiags, &diagBudget, "  --")
				out = append(out, diags...)
				out = append(out, strings.TrimRight(lines[st.endLine], " \t\r"))
				omittedTotal += span - 2
			}
		}

		prevEnd = st.endLine + 1
		idx++
	}
	emitInterStmtDiags(prevEnd, n)

	if declCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

// ---- YAML Structural Skeleton ----

func isImportantYAMLKey(key string) bool {
	k := strings.ToLower(strings.Trim(strings.TrimSpace(key), `"'`))
	switch k {
	case "image", "ports", "port", "targetport", "containerport", "hostport", "protocol",
		"env", "url", "host", "version", "name", "type", "required",
		"error", "errors", "status", "command", "args", "entrypoint",
		"path", "endpoint", "apiversion", "kind", "metadata", "namespace", "replicas", "service",
		"<<":
		return true
	default:
		return false
	}
}

func hasYAMLAnchorOrAlias(trimmed string) bool {
	for i := 0; i < len(trimmed); i++ {
		if (trimmed[i] == '&' || trimmed[i] == '*') && i+1 < len(trimmed) {
			next := trimmed[i+1]
			if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || next == '_' {
				if i == 0 || trimmed[i-1] == ' ' || trimmed[i-1] == '\t' || trimmed[i-1] == ':' || trimmed[i-1] == '[' || trimmed[i-1] == ',' {
					return true
				}
			}
		}
	}
	return false
}

func isImportantYAMLLine(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	if hasYAMLAnchorOrAlias(trimmed) || isCodeSkeletonDiagLine(trimmed) {
		return true
	}
	if k, _, _, ok := parseYAMLKeyValueLine(trimmed); ok && isImportantYAMLKey(k) {
		return true
	}
	return false
}

func skeletonizeYAML(lines []string, origLineNums []int) (string, int, bool) {
	n := len(lines)
	if n < 8 {
		return "", 0, false
	}
	var out []string
	omittedTotal := 0
	diagBudget := codeSkeletonMaxFileDiags
	topKeyCount := 0
	level2Indent := -1

	// Helper to fold a list of sibling `- ` items starting at index `start` with indent `listIndent`.
	collectListItems := func(start, listIndent int) (items [][2]int, nextIdx int) {
		i := start
		for i < n {
			raw := lines[i]
			t := strings.TrimSpace(raw)
			if t == "" {
				i++
				continue
			}
			ind := leadingIndentWidth(raw)
			if ind < listIndent {
				break
			}
			if ind == listIndent && (strings.HasPrefix(t, "- ") || t == "-") {
				itemStart := i
				i++
				for i < n {
					nt := strings.TrimSpace(lines[i])
					if nt == "" {
						i++
						continue
					}
					nind := leadingIndentWidth(lines[i])
					if nind <= listIndent {
						break
					}
					i++
				}
				// Trim trailing blank lines from item span.
				itemEnd := i - 1
				for itemEnd > itemStart && strings.TrimSpace(lines[itemEnd]) == "" {
					itemEnd--
				}
				items = append(items, [2]int{itemStart, itemEnd})
				continue
			}
			break
		}
		return items, i
	}

	emitYAMLItemCompact := func(itemStart, itemEnd, listIndent int) {
		span := itemEnd - itemStart + 1
		if span <= 6 {
			for k := itemStart; k <= itemEnd; k++ {
				if strings.TrimSpace(lines[k]) != "" {
					out = append(out, strings.TrimRight(lines[k], " \t\r"))
				}
			}
			return
		}
		// Keep first line + important lines inside a huge single list item.
		out = append(out, strings.TrimRight(lines[itemStart], " \t\r"))
		itemIndentStr := lines[itemStart][:len(lines[itemStart])-len(strings.TrimLeft(lines[itemStart], " \t"))] + "  "
		var skippedIdx []int
		flushSkipped := func() {
			if len(skippedIdx) >= 3 {
				out = append(out, fmt.Sprintf("%s# [... %d lines folded ...]", itemIndentStr, len(skippedIdx)))
				omittedTotal += len(skippedIdx)
			} else {
				for _, idx := range skippedIdx {
					out = append(out, strings.TrimRight(lines[idx], " \t\r"))
				}
			}
			skippedIdx = skippedIdx[:0]
		}
		for k := itemStart + 1; k <= itemEnd; k++ {
			kt := strings.TrimSpace(lines[k])
			if kt == "" {
				continue
			}
			if isImportantYAMLLine(kt) || leadingIndentWidth(lines[k]) <= listIndent+2 {
				flushSkipped()
				out = append(out, strings.TrimRight(lines[k], " \t\r"))
			} else {
				skippedIdx = append(skippedIdx, k)
			}
		}
		flushSkipped()
	}

	emitYAMLBlockScalar := func(bStart, bEnd int, markerIndent string) {
		bSpan := bEnd - bStart
		if bSpan > 6 {
			keptHead := 0
			lastKeptIdx := bStart - 1
			for p := bStart; p < bEnd && keptHead < 2; p++ {
				if strings.TrimSpace(lines[p]) != "" {
					out = append(out, strings.TrimRight(lines[p], " \t\r"))
					keptHead++
					lastKeptIdx = p
				}
			}
			foldStart := lastKeptIdx + 1
			foldedLines := bEnd - foldStart
			if foldedLines > 0 {
				out = append(out, fmt.Sprintf("%s# [... %d lines folded ...]", markerIndent, foldedLines))
				diags := collectSkeletonDiagLines(lines, origLineNums, foldStart, bEnd, codeSkeletonMaxFuncDiags, &diagBudget, markerIndent+"#")
				out = append(out, diags...)
				omittedTotal += foldedLines
			}
		} else {
			for p := bStart; p < bEnd; p++ {
				out = append(out, strings.TrimRight(lines[p], " \t\r"))
			}
		}
	}

	for i := 0; i < n; {
		raw := lines[i]
		t := strings.TrimSpace(raw)
		if t == "" {
			i++
			continue
		}
		if t == "---" || t == "..." {
			out = append(out, t)
			level2Indent = -1
			i++
			continue
		}
		if strings.HasPrefix(t, "#") {
			if strings.HasPrefix(t, "# [...") {
				out = append(out, strings.TrimRight(raw, " \t\r"))
			} else if isCodeSkeletonDiagLine(t) && diagBudget > 0 {
				out = append(out, strings.TrimRight(raw, " \t\r"))
				diagBudget--
			}
			i++
			continue
		}

		ind := leadingIndentWidth(raw)
		indentStr := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]

		// Check list block (`- ...`) at any indent.
		if strings.HasPrefix(t, "- ") || t == "-" {
			items, nextI := collectListItems(i, ind)
			if len(items) > 6 {
				// Keep first 2 items, any middle item with anchor/alias/error/fail/fatal/panic/critical/diag, and last 1 item.
				keepItem := make([]bool, len(items))
				keepItem[0] = true
				keepItem[1] = true
				keepItem[len(items)-1] = true
				for idx := 2; idx < len(items)-1; idx++ {
					for k := items[idx][0]; k <= items[idx][1]; k++ {
						kt := strings.TrimSpace(lines[k])
						low := strings.ToLower(kt)
						if hasYAMLAnchorOrAlias(kt) || isCodeSkeletonDiagLine(kt) ||
							strings.Contains(low, "error") || strings.Contains(low, "fail") ||
							strings.Contains(low, "fatal") || strings.Contains(low, "panic") ||
							strings.Contains(low, "critical") {
							keepItem[idx] = true
							break
						}
					}
				}
				for idx := 0; idx < len(items); {
					if keepItem[idx] {
						emitYAMLItemCompact(items[idx][0], items[idx][1], ind)
						idx++
						continue
					}
					j := idx
					linesInFolded := 0
					for j < len(items) && !keepItem[j] {
						linesInFolded += items[j][1] - items[j][0] + 1
						j++
					}
					foldedItems := j - idx
					out = append(out, fmt.Sprintf("%s# [... %d items folded (%d total) ...]", indentStr, foldedItems, len(items)))
					omittedTotal += linesInFolded
					idx = j
				}
				i = nextI
				continue
			}
			// Small list (<= 6 items): if inside a deep block (> level2Indent) and no important lines, let normal logic or emit compactly.
			for _, it := range items {
				emitYAMLItemCompact(it[0], it[1], ind)
			}
			i = nextI
			continue
		}

		k, v, _, isKV := parseYAMLKeyValueLine(t)
		if isKV {
			if ind == 0 {
				topKeyCount++
				level2Indent = -1
				out = append(out, strings.TrimRight(raw, " \t\r"))
			} else {
				if level2Indent < 0 {
					level2Indent = ind
				}
				// Check for huge multi-line block scalar (`key: |` / `key: >-`).
				if isYAMLBlockScalarHeader(v) {
					out = append(out, strings.TrimRight(raw, " \t\r"))
					bStart := i + 1
					bEnd := bStart
					for bEnd < n {
						bt := strings.TrimSpace(lines[bEnd])
						if bt != "" && leadingIndentWidth(lines[bEnd]) <= ind {
							break
						}
						bEnd++
					}
					for bEnd > bStart && strings.TrimSpace(lines[bEnd-1]) == "" {
						bEnd--
					}
					emitYAMLBlockScalar(bStart, bEnd, indentStr+"  ")
					i = bEnd
					continue
				}

				if ind <= level2Indent || isImportantYAMLKey(k) || isImportantYAMLLine(t) {
					// Check for huge flat run of > 12 plain scalar sibling key:val lines at level2Indent (none important, no children).
					if ind == level2Indent && v != "" && !isImportantYAMLKey(k) && !isImportantYAMLLine(t) {
						j := i + 1
						for j < n {
							jt := strings.TrimSpace(lines[j])
							if jt == "" {
								break
							}
							if leadingIndentWidth(lines[j]) != level2Indent {
								break
							}
							jk, jv, jList, jOK := parseYAMLKeyValueLine(jt)
							if !jOK || jList || jv == "" || isYAMLBlockScalarHeader(jv) || isImportantYAMLKey(jk) || isImportantYAMLLine(jt) {
								break
							}
							j++
						}
						runLen := j - i
						if runLen > 12 {
							for p := i; p < i+4; p++ {
								out = append(out, strings.TrimRight(lines[p], " \t\r"))
							}
							foldedEntries := runLen - 6
							out = append(out, fmt.Sprintf("%s# [... %d entries folded (%d total) ...]", indentStr, foldedEntries, runLen))
							for p := j - 2; p < j; p++ {
								out = append(out, strings.TrimRight(lines[p], " \t\r"))
							}
							omittedTotal += foldedEntries
							i = j
							continue
						}
					}
					out = append(out, strings.TrimRight(raw, " \t\r"))
				} else {
					// Deep (depth >= 3) non-important mapping lines: collapse runs >= 4 while respecting block scalars.
					inDeepBlock := false
					deepBlockIndent := -1
					j := i + 1
					for j < n {
						jt := strings.TrimSpace(lines[j])
						if jt == "" {
							j++
							continue
						}
						jind := leadingIndentWidth(lines[j])
						if inDeepBlock {
							if jind > deepBlockIndent {
								j++
								continue
							}
							inDeepBlock = false
							deepBlockIndent = -1
						}
						if jind <= level2Indent || strings.HasPrefix(jt, "- ") || jt == "-" || isImportantYAMLLine(jt) {
							break
						}
						if _, jv, _, jOK := parseYAMLKeyValueLine(jt); jOK && isYAMLBlockScalarHeader(jv) {
							inDeepBlock = true
							deepBlockIndent = jind
						}
						j++
					}
					// Trim trailing blanks.
					runEnd := j
					for runEnd > i && strings.TrimSpace(lines[runEnd-1]) == "" {
						runEnd--
					}
					runLines := runEnd - i
					if runLines >= 4 {
						out = append(out, fmt.Sprintf("%s# [... %d lines folded ...]", indentStr, runLines))
						diags := collectSkeletonDiagLines(lines, origLineNums, i, runEnd, codeSkeletonMaxFuncDiags, &diagBudget, indentStr+"#")
						out = append(out, diags...)
						omittedTotal += runLines
					} else {
						for p := i; p < runEnd; p++ {
							out = append(out, strings.TrimRight(lines[p], " \t\r"))
						}
					}
					i = j
					continue
				}
			}

			// Handle block scalar on top-level key (`key: |`).
			if ind == 0 && isYAMLBlockScalarHeader(v) {
				bStart := i + 1
				bEnd := bStart
				for bEnd < n {
					bt := strings.TrimSpace(lines[bEnd])
					if bt != "" && leadingIndentWidth(lines[bEnd]) == 0 {
						break
					}
					bEnd++
				}
				for bEnd > bStart && strings.TrimSpace(lines[bEnd-1]) == "" {
					bEnd--
				}
				emitYAMLBlockScalar(bStart, bEnd, "  ")
				i = bEnd
				continue
			}

			i++
			continue
		}

		// Non-key continuation line (e.g. wrapped string value): keep if at shallow indent or important, else omit in deep fold.
		if level2Indent < 0 || ind <= level2Indent || isImportantYAMLLine(t) {
			out = append(out, strings.TrimRight(raw, " \t\r"))
		} else {
			omittedTotal++
		}
		i++
	}

	if topKeyCount == 0 || omittedTotal <= 0 {
		return "", 0, false
	}
	return strings.Join(out, "\n"), omittedTotal, true
}

// ---- JSON Schema / OpenAPI Structural Skeleton ----

func tokenizeSchemaKeyIdent(s string) ([]string, bool) {
	runes := []rune(s)
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, string(cur))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if r == '_' || r == '-' || unicode.IsSpace(r) {
			flush()
			continue
		}
		isL := unicode.IsLetter(r)
		isD := unicode.IsDigit(r)
		if !isL && !isD {
			return nil, false
		}
		if len(cur) > 0 {
			prev := runes[i-1]
			if (unicode.IsLower(prev) && unicode.IsUpper(r)) ||
				(unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) ||
				(unicode.IsDigit(prev) && isL) ||
				(!unicode.IsDigit(prev) && isD) {
				flush()
			}
		}
		cur = append(cur, unicode.ToLower(r))
	}
	flush()
	return tokens, len(tokens) > 0
}

func isRedundantSchemaPropTitle(propKey, title string) bool {
	k := strings.TrimSpace(propKey)
	t := strings.TrimSpace(title)
	if t == "" {
		return true
	}
	if k == "" {
		return false
	}
	if strings.EqualFold(k, t) {
		return true
	}
	kt, okK := tokenizeSchemaKeyIdent(k)
	tt, okT := tokenizeSchemaKeyIdent(t)
	if !okK || !okT || len(kt) != len(tt) {
		return false
	}
	for i := range kt {
		if kt[i] != tt[i] {
			return false
		}
	}
	return true
}

var schemaCriticalMarkers = []string{
	"SECURITY", "MUST NOT", "CRITICAL", "WARNING", "ERROR", "TODO", "FIXME", "DEPRECATED",
}

func indexASCIIFold(s, upperNeedle string, from int) int {
	nLen := len(upperNeedle)
	if nLen == 0 || from < 0 || from+nLen > len(s) {
		return -1
	}
	limit := len(s) - nLen
	for i := from; i <= limit; i++ {
		matched := true
		for k := 0; k < nLen; k++ {
			c := s[i+k]
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			if c != upperNeedle[k] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func truncateSchemaSentencePreservingMarkers(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	cutByte := len(s)
	runes := 0
	for i := range s {
		if runes == maxRunes {
			cutByte = i
			break
		}
		runes++
	}
	head := strings.TrimRight(s[:cutByte], " \t")
	findNextUncoveredMarker := func(afterByte int) int {
		earliest := -1
		for _, m := range schemaCriticalMarkers {
			pos := 0
			for pos < len(s) {
				idx := indexASCIIFold(s, m, pos)
				if idx < 0 {
					break
				}
				if idx+len(m) > afterByte {
					if earliest < 0 || idx < earliest {
						earliest = idx
					}
					break
				}
				pos = idx + len(m)
			}
		}
		return earliest
	}

	firstMarker := findNextUncoveredMarker(cutByte)
	if firstMarker < 0 {
		return head + "..."
	}
	var b strings.Builder
	covered := cutByte
	if firstMarker <= cutByte {
		prefix := strings.TrimRight(s[:firstMarker], " \t")
		if prefix != "" {
			b.WriteString(prefix)
			b.WriteByte(' ')
		}
	} else {
		b.WriteString(head)
		b.WriteString("... ")
	}
	for keptSnippets := 0; keptSnippets < 2 && firstMarker >= 0; keptSnippets++ {
		if keptSnippets > 0 {
			b.WriteByte(' ')
		}
		snip := truncateUTF8Runes(strings.TrimSpace(s[firstMarker:]), maxRunes)
		b.WriteString(snip)
		// Advance covered byte offset to the end of the emitted snippet's original prefix.
		snipPrefix := strings.TrimSuffix(snip, "...")
		covered = firstMarker + len(snipPrefix)
		if covered >= len(s) {
			break
		}
		firstMarker = findNextUncoveredMarker(covered)
	}
	return b.String()
}

func compactSchemaDescriptionProse(desc string) (string, bool) {
	trimmed := strings.TrimSpace(desc)
	if trimmed == "" {
		return "", true
	}
	// Normalize internal whitespace/newlines for prose comparison.
	norm := strings.Join(strings.Fields(trimmed), " ")
	if utf8.RuneCountInString(norm) <= 100 && !strings.Contains(trimmed, "\n") {
		if norm != desc && len(norm)+12 <= len(desc) {
			return norm, true
		}
		return desc, false
	}

	// Extract first sentence + any sentence containing critical/security/constraint markers.
	sentences := splitSchemaProseSentences(norm)
	if len(sentences) == 0 {
		return desc, false
	}
	kept := []string{truncateSchemaSentencePreservingMarkers(sentences[0], 100)}
	for _, s := range sentences[1:] {
		if hasSchemaCriticalMarker(s) {
			cand := truncateSchemaSentencePreservingMarkers(s, 100)
			if cand != kept[0] {
				kept = append(kept, cand)
				if len(kept) >= 2 {
					break
				}
			}
		}
	}
	compact := strings.Join(kept, " ")
	if len(compact)+8 >= len(desc) {
		return desc, false
	}
	return compact, true
}

func splitSchemaProseSentences(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		isASCIIEnd := (r == '.' || r == '!' || r == '?') && (i+sz == len(s) || s[i+sz] == ' ')
		isCJKEnd := r == '。' || r == '！' || r == '？'
		if isASCIIEnd || isCJKEnd {
			seg := strings.TrimSpace(s[start : i+sz])
			if seg != "" {
				out = append(out, seg)
			}
			start = i + sz
		}
		i += sz
	}
	if rem := strings.TrimSpace(s[start:]); rem != "" {
		out = append(out, rem)
	}
	return out
}

func hasSchemaCriticalMarker(s string) bool {
	for _, m := range schemaCriticalMarkers {
		if indexASCIIFold(s, m, 0) >= 0 {
			return true
		}
	}
	return false
}

func compactSchemaDefinitionMap(m map[string]any, depth int, passPropKey bool) (map[string]any, bool, int) {
	newM := make(map[string]any, len(m))
	mutated := false
	omitted := 0
	for k, v := range m {
		pk := ""
		if passPropKey {
			pk = k
		}
		nv, ch, om := compactJSONSchemaTree(v, pk, depth+1, false)
		newM[k] = nv
		if ch {
			mutated = true
			omitted += om
		}
	}
	return newM, mutated, omitted
}

func compactJSONSchemaTree(val any, propKey string, depth int, isOpenAPIInfo bool) (any, bool, int) {
	if depth > 24 || val == nil {
		return val, false, 0
	}
	switch v := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		mutated := false
		omitted := 0
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			item := v[k]
			switch k {
			case "description", "summary":
				if s, ok := item.(string); ok {
					if strings.TrimSpace(s) == "" {
						mutated = true
						omitted++
						continue
					}
					if compact, ch := compactSchemaDescriptionProse(s); ch {
						out[k] = compact
						mutated = true
						omitted++
						continue
					}
				}
				out[k] = item

			case "title":
				if s, ok := item.(string); ok && !isOpenAPIInfo && isRedundantSchemaPropTitle(propKey, s) {
					mutated = true
					omitted++
					continue
				}
				out[k] = item

			case "examples", "example":
				// Drop verbose documentation examples while keeping tiny scalar examples (<= 40 bytes).
				if s, ok := item.(string); ok && len(s) <= 40 && !strings.Contains(s, "\n") {
					out[k] = item
					continue
				}
				if _, isBool := item.(bool); isBool {
					out[k] = item
					continue
				}
				if _, isNum := jsonNumberFloat(item); isNum {
					out[k] = item
					continue
				}
				mutated = true
				omitted++
				continue

			case "properties":
				if pm, ok := item.(map[string]any); ok {
					newPM, ch, om := compactSchemaDefinitionMap(pm, depth, true)
					out[k] = newPM
					if ch {
						mutated = true
						omitted += om
					}
					continue
				}
				out[k] = item

			case "$defs", "definitions", "patternProperties", "dependentSchemas", "headers", "responses", "paths", "content":
				// Map-of-definitions containers: NEVER delete child keys (e.g. schema named "example" or header named "x-*").
				if dm, ok := item.(map[string]any); ok {
					newDM, ch, om := compactSchemaDefinitionMap(dm, depth, false)
					out[k] = newDM
					if ch {
						mutated = true
						omitted += om
					}
					continue
				}
				out[k] = item

			case "components":
				// OpenAPI components object: each section (schemas, headers, parameters, responses, ...) is a map-of-definitions!
				if cm, ok := item.(map[string]any); ok {
					newCM := make(map[string]any, len(cm))
					for ck, cv := range cm {
						switch ck {
						case "schemas", "headers", "parameters", "responses", "requestBodies",
							"securitySchemes", "links", "callbacks", "pathItems", "examples":
							if secMap, okSec := cv.(map[string]any); okSec {
								newSec, ch, om := compactSchemaDefinitionMap(secMap, depth+1, false)
								newCM[ck] = newSec
								if ch {
									mutated = true
									omitted += om
								}
								continue
							}
						}
						nv, ch, om := compactJSONSchemaTree(cv, "", depth+1, false)
						newCM[ck] = nv
						if ch {
							mutated = true
							omitted += om
						}
					}
					out[k] = newCM
					continue
				}
				out[k] = item

			case "info":
				nv, ch, om := compactJSONSchemaTree(item, "", depth+1, true)
				out[k] = nv
				if ch {
					mutated = true
					omitted += om
				}

			default:
				if strings.HasPrefix(k, "x-") {
					if enc, err := encodeCompactJSON(item); err == nil && len(enc) > 120 {
						mutated = true
						omitted++
						continue
					}
				}
				nv, ch, om := compactJSONSchemaTree(item, "", depth+1, false)
				out[k] = nv
				if ch {
					mutated = true
					omitted += om
				}
			}
		}
		return out, mutated, omitted

	case []any:
		out := make([]any, len(v))
		mutated := false
		omitted := 0
		for i, elem := range v {
			nv, ch, om := compactJSONSchemaTree(elem, "", depth+1, false)
			out[i] = nv
			if ch {
				mutated = true
				omitted += om
			}
		}
		return out, mutated, omitted

	default:
		return val, false, 0
	}
}

func distillJSONSchemaOrOpenAPIDoc(parsed any, rawLen int) (string, int, bool) {
	root, ok := parsed.(map[string]any)
	if !ok || !looksLikeJSONSchemaOrOpenAPI(root) {
		return "", 0, false
	}
	compacted, mutated, omitted := compactJSONSchemaTree(root, "", 0, false)
	encoded, err := encodeCompactJSON(compacted)
	if err != nil || encoded == "" {
		return "", 0, false
	}
	if !mutated && len(encoded)*100 > rawLen*75 {
		return "", 0, false
	}
	if len(encoded)*100 > rawLen*75 {
		return "", 0, false
	}
	if omitted == 0 {
		omitted = 1
	}
	return encoded, omitted, true
}

func skeletonizeJSONSchema(lines []string) (string, int, bool) {
	raw := strings.TrimSpace(strings.Join(lines, "\n"))
	parsed, ok := parseSingleJSONDocument(raw)
	if !ok {
		return "", 0, false
	}
	encoded, omitted, ok := distillJSONSchemaOrOpenAPIDoc(parsed, len(raw))
	if !ok {
		return "", 0, false
	}
	if len(lines) > 1 {
		if lineSaved := len(lines) - 1; lineSaved > omitted {
			omitted = lineSaved
		}
	}
	return encoded, omitted, true
}
