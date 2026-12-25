package compression

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strings"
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
	default:
		return ""
	}
}

// DistillCodeToSkeleton extracts a compact structural AST/signature skeleton for
// Go (via stdlib go/parser), TypeScript/JavaScript, Python, and Rust source code
// with zero external dependencies. Consistent leading line-number gutters
// ("  123→", "123: ", "123\t", "123 | ", "L123: ") are stripped before parsing
// while exact 1-based original line numbers are preserved in omission markers.
// Returns ("", false) on unsupported languages, syntax/balance errors, or when
// folding does not meaningfully reduce size.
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
	if len(rawLines) < 8 || len(rawLines) > maxCodeSkeletonLines {
		return "", "", 0, false
	}

	headerLine, bodyLines, xmlTrailer, detectedHint := splitSkeletonHeaderAndTrailer(rawLines, text)
	if hintPath == "" && detectedHint != "" {
		hintPath = detectedHint
	}
	if len(bodyLines) < 8 {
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
	if len(res) >= len(text) {
		return "", "", 0, false
	}
	return res, lang.label(), omitted, true
}

func collectLeadingHeaderComments(lines []string, lang codeSkeletonLang, bodyOut string) []string {
	prefix := "//"
	if lang == skelLangPython {
		prefix = "#"
	}
	var kept []string
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			if len(kept) > 0 {
				break
			}
			continue
		}
		if !strings.HasPrefix(t, prefix) {
			break
		}
		if len(t) <= 160 && !strings.Contains(bodyOut, t) {
			kept = append(kept, strings.TrimRight(raw, " \t\r"))
			if len(kept) >= 3 {
				break
			}
		}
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
	// from the bottom so source parsers see clean code while preserving trailers verbatim.
	if strings.Contains(fullText, "<system-reminder>") ||
		strings.Contains(fullText, "<environment_context>") ||
		strings.Contains(fullText, contextXMLBackrefPrefix) {
		for cut := len(rawLines) - 1; cut > start; cut-- {
			t := strings.TrimSpace(rawLines[cut])
			if strings.HasPrefix(t, "<system-reminder>") ||
				strings.HasPrefix(t, "<environment_context>") ||
				strings.HasPrefix(t, contextXMLBackrefPrefix) {
				cand := strings.Join(rawLines[cut:], "\n")
				if isRecognizedXMLTrailer(cand) {
					end = cut
					xmlTrailer = strings.TrimSpace(cand)
					for end > start && strings.TrimSpace(rawLines[end-1]) == "" {
						end--
					}
					break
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
		case ".json", ".yaml", ".yml", ".toml", ".md", ".txt", ".sql", ".html", ".htm", ".css", ".scss", ".xml", ".sh", ".bash", ".zsh", ".c", ".cc", ".cpp", ".h", ".hpp", ".java", ".kt", ".rb", ".php", ".swift", ".cs":
			return skelLangUnknown, false
		}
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
		if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "#") {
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
	}

	if goPkg {
		return skelLangGo, false
	}
	if goFunc >= 2 && (goType >= 1 || hasBraces) && rsScore == 0 && tsDecl == 0 && pyDefClass == 0 {
		return skelLangGo, false
	}
	if rsScore >= 3 && rsDecl >= 1 && goFunc == 0 {
		return skelLangRust, false
	}
	if pyDefClass >= 1 && pyScore >= 3 && goFunc == 0 && tsDecl == 0 && rsDecl == 0 {
		return skelLangPython, false
	}
	if (tsDecl >= 2 || (tsImport >= 1 && tsDecl >= 1)) && goFunc == 0 && rsDecl == 0 {
		return skelLangTSJS, false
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
		strings.Contains(t, "BUG:") || strings.Contains(t, "HACK:") || strings.Contains(t, "XXX:") {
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

// ---- Single-Pass Lexical Brace/String/Comment Scanner (TS/JS & Rust) ----

type cStyleScanMode uint8

const (
	cStyleTSJS cStyleScanMode = iota
	cStyleRust
)

type cStyleLineMeta struct {
	braceStart     int
	braceEnd       int
	parenStart     int
	parenEnd       int
	inCommentStart bool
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

func scanCStyleStructure(lines []string, mode cStyleScanMode) ([]cStyleLineMeta, bool) {
	n := len(lines)
	meta := make([]cStyleLineMeta, n)
	braceDepth := 0
	parenDepth := 0
	blockCommentDepth := 0
	inTemplate := false
	inRustRawStr := false
	rustRawHashes := 0

	stack := make([]braceStackEntry, 0, 32)
	for i := 0; i < n; i++ {
		meta[i] = cStyleLineMeta{
			braceStart:     braceDepth,
			parenStart:     parenDepth,
			inCommentStart: blockCommentDepth > 0 || inTemplate || inRustRawStr,
			bodyOpenCol:    -1,
			bodyCloseLine:  -1,
		}
		line := lines[i]
		L := len(line)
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

	if braceDepth != 0 || blockCommentDepth != 0 || inTemplate || inRustRawStr {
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
