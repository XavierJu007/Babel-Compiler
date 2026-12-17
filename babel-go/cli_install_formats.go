package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxInstallConfigFileBytes = 4 * 1024 * 1024
	utf8BOM                   = "\xef\xbb\xbf"
)

func stripUTF8BOMBytes(b []byte) ([]byte, bool) {
	if bytes.HasPrefix(b, []byte(utf8BOM)) {
		return b[len(utf8BOM):], true
	}
	return b, false
}

func stripUTF8BOMString(s string) (string, bool) {
	if strings.HasPrefix(s, utf8BOM) {
		return s[len(utf8BOM):], true
	}
	return s, false
}

// writeFileAtomicWithPerm atomically writes data to targetPath without following symlinks.
// If targetPath already exists as a regular file, its permissions are preserved; otherwise perm is used.
func writeFileAtomicWithPerm(targetPath string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0644
	}
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink: %s", targetPath)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite non-regular file: %s", targetPath)
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	dir := filepath.Dir(targetPath)
	dirPerm := os.FileMode(0755)
	if perm&0077 == 0 {
		dirPerm = 0700
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".babel-install-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, targetPath)
}

func readJSONObjectFile(path string) (map[string]any, bool, error) {
	data, err := readBoundedRegularFile(path, maxInstallConfigFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make(map[string]any), false, nil
		}
		return nil, false, err
	}
	clean, _ := stripUTF8BOMBytes(data)
	trimmed := bytes.TrimSpace(clean)
	if len(trimmed) == 0 {
		return make(map[string]any), true, nil
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", path, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, true, fmt.Errorf("parse %s: unexpected trailing JSON data", path)
	}
	if obj == nil {
		obj = make(map[string]any)
	}
	return obj, true, nil
}

func writeJSONObjectFileAtomic(path string, obj map[string]any, perm os.FileMode) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return err
	}
	return writeFileAtomicWithPerm(path, buf.Bytes(), perm)
}

// ==================== Marker-Fenced Block Editor ====================

// findSingleMarkerBlock validates marker pairing strictly, rejecting nested,
// duplicate, stray-closing, or unterminated marker blocks so surrounding user
// lines can never be deleted accidentally.
func findSingleMarkerBlock(lines []string, startMarker, endMarker string) (startIdx, endIdx int, err error) {
	startIdx, endIdx = -1, -1
	inBlock := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case startMarker:
			if inBlock {
				return -1, -1, fmt.Errorf("nested marker block %q at line %d", startMarker, i+1)
			}
			if startIdx != -1 {
				return -1, -1, fmt.Errorf("duplicate marker block %q at line %d", startMarker, i+1)
			}
			startIdx = i
			inBlock = true
		case endMarker:
			if !inBlock {
				return -1, -1, fmt.Errorf("stray closing marker %q without matching opener at line %d", endMarker, i+1)
			}
			endIdx = i
			inBlock = false
		}
	}
	if inBlock {
		return -1, -1, fmt.Errorf("unterminated marker block %q (missing %q)", startMarker, endMarker)
	}
	return startIdx, endIdx, nil
}

// upsertMarkerBlock inserts or replaces a marker-fenced block while preserving
// all surrounding content verbatim.
func upsertMarkerBlock(src, startMarker, endMarker, body string) (string, error) {
	bodySrc, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(bodySrc)
	normSrc := strings.ReplaceAll(bodySrc, "\r\n", "\n")
	normBody := strings.TrimRight(strings.ReplaceAll(body, "\r\n", "\n"), "\n")

	var block strings.Builder
	block.WriteString(startMarker)
	block.WriteByte('\n')
	if normBody != "" {
		block.WriteString(normBody)
		block.WriteByte('\n')
	}
	block.WriteString(endMarker)
	blockStr := block.String()

	lines := splitLinesPreserveEmpty(normSrc)
	startIdx, endIdx, err := findSingleMarkerBlock(lines, startMarker, endMarker)
	if err != nil {
		return "", err
	}

	var out string
	if startIdx != -1 {
		prefix := strings.Join(lines[:startIdx], "\n")
		suffix := strings.Join(lines[endIdx+1:], "\n")
		var b strings.Builder
		if startIdx > 0 {
			b.WriteString(prefix)
			b.WriteByte('\n')
		}
		b.WriteString(blockStr)
		if endIdx+1 < len(lines) {
			b.WriteByte('\n')
			b.WriteString(suffix)
		} else if strings.HasSuffix(normSrc, "\n") || normSrc == "" {
			b.WriteByte('\n')
		}
		out = b.String()
	} else {
		trimmed := strings.TrimRight(normSrc, "\n")
		if trimmed == "" {
			out = blockStr + "\n"
		} else {
			out = trimmed + "\n\n" + blockStr + "\n"
		}
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = utf8BOM + out
	}
	return out, nil
}

// removeMarkerBlock removes a marker-fenced block and any single separator blank
// line introduced alongside it, preserving all surrounding lines verbatim.
func removeMarkerBlock(src, startMarker, endMarker string) (string, bool, error) {
	bodySrc, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(bodySrc)
	normSrc := strings.ReplaceAll(bodySrc, "\r\n", "\n")
	if normSrc == "" {
		return src, false, nil
	}
	hadTrailingNL := strings.HasSuffix(normSrc, "\n")
	lines := splitLinesPreserveEmpty(normSrc)
	startIdx, endIdx, err := findSingleMarkerBlock(lines, startMarker, endMarker)
	if err != nil {
		return src, false, err
	}
	if startIdx == -1 || endIdx == -1 {
		return src, false, nil
	}

	before := append([]string(nil), lines[:startIdx]...)
	after := append([]string(nil), lines[endIdx+1:]...)

	// Clean up a single blank separator line between before/after introduced on append.
	if len(before) > 0 && strings.TrimSpace(before[len(before)-1]) == "" {
		if len(after) == 0 || (len(after) == 1 && after[0] == "") {
			before = before[:len(before)-1]
		} else if strings.TrimSpace(after[0]) != "" {
			before = before[:len(before)-1]
		}
	} else if len(before) == 0 && len(after) > 0 && strings.TrimSpace(after[0]) == "" {
		after = after[1:]
	}

	combined := append(before, after...)
	if len(combined) == 0 || (len(combined) == 1 && combined[0] == "") {
		return "", true, nil
	}
	out := strings.Join(combined, "\n")
	if hadTrailingNL && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = utf8BOM + out
	}
	return out, true, nil
}

func detectLineEnding(s string) string {
	if strings.Contains(s, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func splitLinesPreserveEmpty(norm string) []string {
	if norm == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(norm, "\n")
	if trimmed == "" {
		return []string{""}
	}
	return strings.Split(trimmed, "\n")
}

// ==================== Dotenv Surgical Editor ====================

func dotenvGet(src, key string) (string, bool) {
	body, _ := stripUTF8BOMString(src)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	var lastVal string
	found := false
	for _, line := range strings.Split(norm, "\n") {
		k, v, ok := parseDotenvLine(line)
		if ok && k == key {
			lastVal = v
			found = true
		}
	}
	return lastVal, found
}

func dotenvSet(src, key, value string) (string, string, bool) {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	hadTrailingNL := strings.HasSuffix(norm, "\n")
	lines := splitLinesPreserveEmpty(norm)

	formattedVal := formatDotenvValue(value)
	var prevVal string
	lastIdx := -1
	for i, line := range lines {
		k, v, ok := parseDotenvLine(line)
		if ok && k == key {
			prevVal = v
			lastIdx = i
		}
	}
	found := lastIdx >= 0
	if found {
		line := lines[lastIdx]
		prefix := ""
		trimmedLeft := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmedLeft, "export ") || strings.HasPrefix(trimmedLeft, "export\t") {
			prefix = "export "
		}
		leading := line[:len(line)-len(trimmedLeft)]
		lines[lastIdx] = leading + prefix + key + "=" + formattedVal
	} else {
		if len(lines) == 1 && lines[0] == "" {
			lines = []string{key + "=" + formattedVal}
		} else {
			lines = append(lines, key+"="+formattedVal)
		}
		hadTrailingNL = true
	}
	out := strings.Join(lines, "\n")
	if hadTrailingNL {
		out += "\n"
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = utf8BOM + out
	}
	return out, prevVal, found
}

func dotenvDelete(src, key string) (string, bool) {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	if norm == "" {
		return src, false
	}
	hadTrailingNL := strings.HasSuffix(norm, "\n")
	lines := splitLinesPreserveEmpty(norm)
	outLines := make([]string, 0, len(lines))
	deleted := false
	for _, line := range lines {
		if k, _, ok := parseDotenvLine(line); ok && k == key {
			deleted = true
			continue
		}
		outLines = append(outLines, line)
	}
	if !deleted {
		return src, false
	}
	if len(outLines) == 0 {
		return "", true
	}
	out := strings.Join(outLines, "\n")
	if hadTrailingNL {
		out += "\n"
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if hasBOM {
		out = utf8BOM + out
	}
	return out, true
}

func parseDotenvLine(line string) (string, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	if strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "export\t") {
		trimmed = strings.TrimSpace(trimmed[len("export"):])
	}
	eq := strings.IndexByte(trimmed, '=')
	if eq <= 0 {
		return "", "", false
	}
	key := strings.TrimSpace(trimmed[:eq])
	if key == "" || !envSecretRefPattern.MatchString(key) {
		return "", "", false
	}
	rawVal := strings.TrimSpace(trimmed[eq+1:])
	if len(rawVal) >= 2 && rawVal[0] == '"' {
		if end := findClosingDoubleQuote(rawVal); end > 0 {
			if unq, err := strconv.Unquote(rawVal[:end+1]); err == nil {
				return key, unq, true
			}
			return key, rawVal[1:end], true
		}
	}
	if len(rawVal) >= 2 && rawVal[0] == '\'' {
		if end := strings.IndexByte(rawVal[1:], '\''); end >= 0 {
			return key, rawVal[1 : 1+end], true
		}
	}
	// Strip inline comment preceded by whitespace for unquoted values.
	for i := 0; i < len(rawVal); i++ {
		if rawVal[i] == '#' && i > 0 && (rawVal[i-1] == ' ' || rawVal[i-1] == '\t') {
			rawVal = strings.TrimSpace(rawVal[:i])
			break
		}
	}
	return key, rawVal, true
}

func findClosingDoubleQuote(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '"' {
			return i
		}
	}
	return -1
}

func formatDotenvValue(val string) string {
	if val == "" {
		return strconv.Quote(val)
	}
	for _, r := range val {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '#' || r == '"' || r == '\'' {
			return strconv.Quote(val)
		}
	}
	return val
}

// ==================== Surgical TOML Editor ====================

// tomlQuoteString encodes a Go string as a valid TOML basic string.
func tomlQuoteString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

type tomlLineSpan struct {
	section      string // canonical table name; "" for root
	isHdr        bool
	isArray      bool
	inMulti      bool
	bracketDepth int
}

// scanTOMLSections maps each line of a normalized ("\n") TOML document to its owning table,
// tracking both multiline string delimiters and array bracket nesting depth so nested arrays
// like `[\n  [1]\n]` are never mistaken for `[table]` headers.
func scanTOMLSections(lines []string) []tomlLineSpan {
	spans := make([]tomlLineSpan, len(lines))
	curSection := ""
	curIsArray := false
	multiDelim := "" // `"""` or `'''` when inside a multiline string
	bracketDepth := 0

	for i, line := range lines {
		if multiDelim != "" {
			spans[i] = tomlLineSpan{section: curSection, isArray: curIsArray, inMulti: true, bracketDepth: bracketDepth}
			multiDelim, bracketDepth = advanceTOMLLineState(line, multiDelim, bracketDepth)
			continue
		}
		if bracketDepth == 0 {
			if hdr, isArr, ok := parseTOMLTableHeader(line); ok {
				curSection = hdr
				curIsArray = isArr
				spans[i] = tomlLineSpan{section: curSection, isHdr: true, isArray: isArr}
				continue
			}
		}
		spans[i] = tomlLineSpan{section: curSection, isArray: curIsArray, bracketDepth: bracketDepth}
		multiDelim, bracketDepth = advanceTOMLLineState(line, "", bracketDepth)
	}
	return spans
}

// findTOMLTripleClose finds the closing delimiter of a triple-quoted TOML string in s,
// allowing up to two extra consecutive quotes immediately before the closing triple per TOML spec.
func findTOMLTripleClose(s, delim string) (closeStart, closeEnd int, ok bool) {
	q := delim[0]
	for i := 0; i < len(s); {
		if delim == `"""` && s[i] == '\\' {
			i += 2
			continue
		}
		if strings.HasPrefix(s[i:], delim) {
			runEnd := i + 3
			for runEnd < len(s) && s[runEnd] == q && runEnd < i+5 {
				runEnd++
			}
			return runEnd - 3, runEnd, true
		}
		i++
	}
	return 0, 0, false
}

// advanceTOMLLineState updates multiline string delimiter and `[` / `]` bracket depth across one line.
func advanceTOMLLineState(line, multiDelim string, bracketDepth int) (string, int) {
	i := 0
	if multiDelim != "" {
		_, ce, ok := findTOMLTripleClose(line, multiDelim)
		if !ok {
			return multiDelim, bracketDepth
		}
		i = ce
		multiDelim = ""
	}
	inSingle := false
	inDouble := false
	for i < len(line) {
		if !inSingle && !inDouble {
			ch := line[i]
			if ch == '#' {
				return "", bracketDepth
			}
			if strings.HasPrefix(line[i:], `"""`) {
				_, ce, ok := findTOMLTripleClose(line[i+3:], `"""`)
				if !ok {
					return `"""`, bracketDepth
				}
				i = i + 3 + ce
				continue
			}
			if strings.HasPrefix(line[i:], `'''`) {
				_, ce, ok := findTOMLTripleClose(line[i+3:], `'''`)
				if !ok {
					return `'''`, bracketDepth
				}
				i = i + 3 + ce
				continue
			}
			switch ch {
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '[':
				bracketDepth++
			case ']':
				if bracketDepth > 0 {
					bracketDepth--
				}
			}
			i++
		} else if inDouble {
			if line[i] == '\\' {
				i += 2
				continue
			}
			if line[i] == '"' {
				inDouble = false
			}
			i++
		} else {
			if line[i] == '\'' {
				inSingle = false
			}
			i++
		}
	}
	return "", bracketDepth
}

func parseTOMLTableHeader(line string) (canonical string, isArray bool, ok bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") {
		return "", false, false
	}
	isArr := strings.HasPrefix(trimmed, "[[")
	openLen := 1
	closeSeq := "]"
	if isArr {
		openLen = 2
		closeSeq = "]]"
	}
	rest := trimmed[openLen:]
	// Find matching closing bracket outside quotes.
	inSingle, inDouble := false, false
	closeIdx := -1
	for i := 0; i < len(rest); i++ {
		if !inSingle && !inDouble {
			if rest[i] == '"' {
				inDouble = true
				continue
			}
			if rest[i] == '\'' {
				inSingle = true
				continue
			}
			if strings.HasPrefix(rest[i:], closeSeq) {
				closeIdx = i
				break
			}
		} else if inDouble {
			if rest[i] == '\\' {
				i++
				continue
			}
			if rest[i] == '"' {
				inDouble = false
			}
		} else if inSingle {
			if rest[i] == '\'' {
				inSingle = false
			}
		}
	}
	if closeIdx < 0 {
		return "", false, false
	}
	tail := strings.TrimSpace(rest[closeIdx+len(closeSeq):])
	if tail != "" && !strings.HasPrefix(tail, "#") {
		return "", false, false
	}
	rawName := strings.TrimSpace(rest[:closeIdx])
	segs, err := parseTOMLDottedKey(rawName)
	if err != nil || len(segs) == 0 {
		return "", false, false
	}
	return strings.Join(segs, "."), isArr, true
}

func parseTOMLDottedKey(raw string) ([]string, error) {
	var segs []string
	i := 0
	for i < len(raw) {
		for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= len(raw) {
			break
		}
		if raw[i] == '"' {
			end := findClosingDoubleQuote(raw[i:])
			if end < 0 {
				return nil, fmt.Errorf("unterminated quoted key")
			}
			unq, err := strconv.Unquote(raw[i : i+end+1])
			if err != nil {
				return nil, err
			}
			segs = append(segs, unq)
			i += end + 1
		} else if raw[i] == '\'' {
			end := strings.IndexByte(raw[i+1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("unterminated literal key")
			}
			segs = append(segs, raw[i+1:i+1+end])
			i += end + 2
		} else {
			start := i
			for i < len(raw) && raw[i] != '.' && raw[i] != ' ' && raw[i] != '\t' {
				i++
			}
			seg := raw[start:i]
			if seg == "" {
				return nil, fmt.Errorf("empty key segment")
			}
			segs = append(segs, seg)
		}
		for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i < len(raw) {
			if raw[i] != '.' {
				return nil, fmt.Errorf("expected '.' in dotted key")
			}
			i++
			for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
				i++
			}
			if i >= len(raw) {
				return nil, fmt.Errorf("trailing '.' in dotted key")
			}
		}
	}
	return segs, nil
}

// parseTOMLKeyLine checks whether line assigns targetKey and returns the value span [valStart:valEnd]
// and decoded string value if it is a single-line string.
func parseTOMLKeyLine(line, targetKey string) (val string, valStart, valEnd int, ok bool) {
	trimmedLeft := strings.TrimLeft(line, " \t")
	if trimmedLeft == "" || strings.HasPrefix(trimmedLeft, "#") || strings.HasPrefix(trimmedLeft, "[") {
		return "", 0, 0, false
	}
	// Find '=' outside quotes.
	inSingle, inDouble := false, false
	eqIdx := -1
	for i := 0; i < len(line); i++ {
		if !inSingle && !inDouble {
			if line[i] == '#' {
				return "", 0, 0, false
			}
			if line[i] == '"' {
				inDouble = true
			} else if line[i] == '\'' {
				inSingle = true
			} else if line[i] == '=' {
				eqIdx = i
				break
			}
		} else if inDouble {
			if line[i] == '\\' {
				i++
				continue
			}
			if line[i] == '"' {
				inDouble = false
			}
		} else if inSingle {
			if line[i] == '\'' {
				inSingle = false
			}
		}
	}
	if eqIdx <= 0 {
		return "", 0, 0, false
	}
	segs, err := parseTOMLDottedKey(strings.TrimSpace(line[:eqIdx]))
	if err != nil || strings.Join(segs, ".") != targetKey {
		return "", 0, 0, false
	}
	// Find value start after '='.
	vs := eqIdx + 1
	for vs < len(line) && (line[vs] == ' ' || line[vs] == '\t') {
		vs++
	}
	if vs >= len(line) {
		return "", vs, vs, true
	}
	// Find value end (stop before inline comment outside quotes).
	ve := vs
	if line[vs] == '"' && !strings.HasPrefix(line[vs:], `"""`) {
		end := findClosingDoubleQuote(line[vs:])
		if end >= 0 {
			ve = vs + end + 1
			if unq, err := strconv.Unquote(line[vs:ve]); err == nil {
				return unq, vs, ve, true
			}
			return line[vs+1 : ve-1], vs, ve, true
		}
	} else if line[vs] == '\'' && !strings.HasPrefix(line[vs:], `'''`) {
		if end := strings.IndexByte(line[vs+1:], '\''); end >= 0 {
			ve = vs + 1 + end + 1
			return line[vs+1 : ve-1], vs, ve, true
		}
	}
	// Fallback: non-string or unquoted span up to '#' comment outside quotes.
	ve = len(line)
	valSingle, valDouble := false, false
	for i := vs; i < len(line); i++ {
		if !valSingle && !valDouble {
			if line[i] == '#' {
				ve = i
				break
			}
			if line[i] == '"' {
				valDouble = true
			} else if line[i] == '\'' {
				valSingle = true
			}
		} else if valDouble {
			if line[i] == '\\' {
				i++
				continue
			}
			if line[i] == '"' {
				valDouble = false
			}
		} else if valSingle {
			if line[i] == '\'' {
				valSingle = false
			}
		}
	}
	for ve > vs && (line[ve-1] == ' ' || line[ve-1] == '\t') {
		ve--
	}
	return strings.TrimSpace(line[vs:ve]), vs, ve, true
}

type tomlKeyMatch struct {
	startLine int
	endLine   int
	valStart  int
	valEnd    int    // valid on lines[endLine]
	trailing  string // suffix after value on lines[endLine] (e.g. inline # comment)
	val       string
}

func unescapeTOMLBasicMultiline(raw string) string {
	raw = strings.TrimPrefix(raw, "\n")
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			next := raw[i+1]
			// Line-ending backslash trims newline and following whitespace.
			if next == ' ' || next == '\t' || next == '\n' {
				j := i + 1
				for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t') {
					j++
				}
				if j < len(raw) && raw[j] == '\n' {
					j++
					for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\n') {
						j++
					}
					i = j - 1
					continue
				}
			}
			switch next {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 'r':
				b.WriteByte('\r')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case '"':
				b.WriteByte('"')
				i++
				continue
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case 'b':
				b.WriteByte('\b')
				i++
				continue
			case 'f':
				b.WriteByte('\f')
				i++
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

// validateTOMLMultilineClosed returns an error if src contains an unterminated
// triple-quoted TOML multiline string (`"""` or `”'`).
func validateTOMLMultilineClosed(src string) error {
	body, _ := stripUTF8BOMString(src)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	lines := splitLinesPreserveEmpty(norm)
	multiDelim := ""
	bracketDepth := 0
	for _, line := range lines {
		if multiDelim == "" && bracketDepth == 0 {
			if _, _, ok := parseTOMLTableHeader(line); ok {
				continue
			}
		}
		multiDelim, bracketDepth = advanceTOMLLineState(line, multiDelim, bracketDepth)
	}
	if multiDelim != "" {
		return fmt.Errorf("unterminated TOML multiline string (%s)", multiDelim)
	}
	return nil
}

// findTOMLKeyMatch finds a single-line or multiline assignment to targetKey within section.
func findTOMLKeyMatch(lines []string, spans []tomlLineSpan, section, key string) (tomlKeyMatch, bool) {
	for i, line := range lines {
		if spans[i].inMulti || spans[i].bracketDepth > 0 || spans[i].isHdr || spans[i].isArray || spans[i].section != section {
			continue
		}
		val, vs, ve, ok := parseTOMLKeyLine(line, key)
		if !ok {
			continue
		}
		if vs < len(line) && (strings.HasPrefix(line[vs:], `"""`) || strings.HasPrefix(line[vs:], `'''`)) {
			delim := line[vs : vs+3]
			if cs, ce, closed := findTOMLTripleClose(line[vs+3:], delim); closed {
				inner := line[vs+3 : vs+3+cs]
				if delim == `"""` {
					val = unescapeTOMLBasicMultiline(inner)
				} else {
					val = strings.TrimPrefix(inner, "\n")
				}
				endPos := vs + 3 + ce
				return tomlKeyMatch{
					startLine: i,
					endLine:   i,
					valStart:  vs,
					valEnd:    endPos,
					trailing:  line[endPos:],
					val:       val,
				}, true
			}
			// Multiline string spanning subsequent lines.
			var rawBuf strings.Builder
			rawBuf.WriteString(line[vs+3:])
			for k := i + 1; k < len(lines); k++ {
				rawBuf.WriteByte('\n')
				if cs, ce, closed := findTOMLTripleClose(lines[k], delim); closed {
					rawBuf.WriteString(lines[k][:cs])
					inner := rawBuf.String()
					if delim == `"""` {
						val = unescapeTOMLBasicMultiline(inner)
					} else {
						val = strings.TrimPrefix(inner, "\n")
					}
					return tomlKeyMatch{
						startLine: i,
						endLine:   k,
						valStart:  vs,
						valEnd:    ce,
						trailing:  lines[k][ce:],
						val:       val,
					}, true
				}
				rawBuf.WriteString(lines[k])
			}
			// Unterminated multiline string must never be matched or truncated.
			return tomlKeyMatch{}, false
		}
		// Handle multiline array values spanning subsequent lines so replacement/deletion
		// never leaves orphaned array elements or dangling closing brackets behind.
		if vs < len(line) {
			nextMulti, nextDepth := advanceTOMLLineState(line[vs:], "", 0)
			if nextMulti != "" || nextDepth > 0 {
				mState, dState := nextMulti, nextDepth
				for k := i + 1; k < len(lines); k++ {
					mState, dState = advanceTOMLLineState(lines[k], mState, dState)
					if mState == "" && dState == 0 {
						endPos := len(lines[k])
						inSingle, inDouble := false, false
						for p := 0; p < len(lines[k]); p++ {
							if !inSingle && !inDouble {
								if lines[k][p] == '#' {
									endPos = p
									break
								}
								if lines[k][p] == '"' {
									inDouble = true
								} else if lines[k][p] == '\'' {
									inSingle = true
								}
							} else if inDouble {
								if lines[k][p] == '\\' {
									p++
									continue
								}
								if lines[k][p] == '"' {
									inDouble = false
								}
							} else if inSingle && lines[k][p] == '\'' {
								inSingle = false
							}
						}
						for endPos > 0 && (lines[k][endPos-1] == ' ' || lines[k][endPos-1] == '\t') {
							endPos--
						}
						return tomlKeyMatch{
							startLine: i,
							endLine:   k,
							valStart:  vs,
							valEnd:    endPos,
							trailing:  lines[k][endPos:],
							val:       val,
						}, true
					}
				}
				// Unterminated multiline array/value must never be truncated.
				return tomlKeyMatch{}, false
			}
		}
		return tomlKeyMatch{
			startLine: i,
			endLine:   i,
			valStart:  vs,
			valEnd:    ve,
			trailing:  line[ve:],
			val:       val,
		}, true
	}
	return tomlKeyMatch{}, false
}

func tomlGetString(src, section, key string) (string, bool) {
	body, _ := stripUTF8BOMString(src)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)
	m, ok := findTOMLKeyMatch(lines, spans, section, key)
	if !ok {
		return "", false
	}
	return m.val, true
}

func tomlHasSection(src, section string) bool {
	body, _ := stripUTF8BOMString(src)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)
	for _, sp := range spans {
		if sp.isHdr && !sp.isArray && sp.section == section {
			return true
		}
	}
	return false
}

// tomlGetTableBody returns the body lines (excluding the header line and trailing
// blank lines/comments attached to the next table) of a TOML section if present.
func tomlGetTableBody(src, section string) ([]string, bool) {
	bodySrc, _ := stripUTF8BOMString(src)
	norm := strings.ReplaceAll(bodySrc, "\r\n", "\n")
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)
	secStart, secEnd := findTOMLSectionRange(lines, spans, section)
	if secStart == -1 {
		return nil, false
	}
	contentEnd := findSectionContentEnd(lines, secStart, secEnd)
	body := append([]string(nil), lines[secStart+1:contentEnd]...)
	return body, true
}

// tomlSetString surgically updates or inserts a string key in the given TOML section
// ("" for top-level root), preserving all comments, inline comments, and sibling tables.
func tomlSetString(src, section, key, value string) (string, string, bool) {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	hadTrailingNL := strings.HasSuffix(norm, "\n") || norm == ""
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)
	quoted := tomlQuoteString(value)
	withBOM := func(s string) string {
		if hasBOM {
			return utf8BOM + s
		}
		return s
	}

	// 1. Update in place if key already exists in target section (collapsing multiline value spans cleanly).
	if m, ok := findTOMLKeyMatch(lines, spans, section, key); ok {
		replaced := lines[m.startLine][:m.valStart] + quoted + m.trailing
		outLines := make([]string, 0, len(lines)-(m.endLine-m.startLine))
		outLines = append(outLines, lines[:m.startLine]...)
		outLines = append(outLines, replaced)
		outLines = append(outLines, lines[m.endLine+1:]...)
		return withBOM(finishTOMLLines(outLines, hadTrailingNL, eol)), m.val, true
	}

	assignLine := fmt.Sprintf("%s = %s", formatTOMLSectionHeader(key), quoted)

	// 2. Insert into root section (before first [table] header).
	if section == "" {
		firstHdr := len(lines)
		for i, sp := range spans {
			if sp.isHdr {
				firstHdr = i
				break
			}
		}
		if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
			return withBOM(finishTOMLLines([]string{assignLine}, true, eol)), "", false
		}
		// Insert before trailing blank lines and comments attached to the first table header.
		insertAt := firstHdr
		if firstHdr < len(lines) {
			insertAt = findInsertionBeforeNextHeader(lines, 0, firstHdr)
		} else {
			for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
				insertAt--
			}
		}
		outLines := make([]string, 0, len(lines)+2)
		outLines = append(outLines, lines[:insertAt]...)
		outLines = append(outLines, assignLine)
		// Ensure a blank line separates root keys from the first [table] header if none exists.
		if firstHdr < len(lines) && insertAt == firstHdr {
			outLines = append(outLines, "")
		}
		outLines = append(outLines, lines[insertAt:]...)
		return withBOM(finishTOMLLines(outLines, hadTrailingNL, eol)), "", false
	}

	// 3. Insert into existing named section.
	secStart, secEnd := findTOMLSectionRange(lines, spans, section)
	if secStart != -1 {
		insertAt := findInsertionBeforeNextHeader(lines, secStart+1, secEnd)
		outLines := make([]string, 0, len(lines)+1)
		outLines = append(outLines, lines[:insertAt]...)
		outLines = append(outLines, assignLine)
		outLines = append(outLines, lines[insertAt:]...)
		return withBOM(finishTOMLLines(outLines, hadTrailingNL, eol)), "", false
	}

	// 4. Append new section at EOF.
	hdrLine := "[" + formatTOMLSectionHeader(section) + "]"
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		lines = []string{hdrLine, assignLine}
	} else {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, "", hdrLine, assignLine)
	}
	return withBOM(finishTOMLLines(lines, true, eol)), "", false
}

func tomlDeleteKey(src, section, key string) (string, bool) {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	if norm == "" {
		return src, false
	}
	hadTrailingNL := strings.HasSuffix(norm, "\n")
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)

	m, ok := findTOMLKeyMatch(lines, spans, section, key)
	if !ok {
		return src, false
	}
	outLines := append(append([]string(nil), lines[:m.startLine]...), lines[m.endLine+1:]...)
	// If we removed the only root line before a leading blank line + table header, clean up the leading blank line.
	if section == "" && m.startLine == 0 && len(outLines) > 0 && strings.TrimSpace(outLines[0]) == "" {
		outLines = outLines[1:]
	}
	if len(outLines) == 0 {
		return "", true
	}
	out := finishTOMLLines(outLines, hadTrailingNL, eol)
	if hasBOM {
		out = utf8BOM + out
	}
	return out, true
}

func tomlUpsertTable(src, section string, bodyLines []string) string {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	hadTrailingNL := strings.HasSuffix(norm, "\n") || norm == ""
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)
	hdrLine := "[" + formatTOMLSectionHeader(section) + "]"
	withBOM := func(s string) string {
		if hasBOM {
			return utf8BOM + s
		}
		return s
	}

	block := make([]string, 0, 1+len(bodyLines))
	block = append(block, hdrLine)
	block = append(block, bodyLines...)

	secStart, secEnd := findTOMLSectionRange(lines, spans, section)
	if secStart != -1 {
		contentEnd := findSectionContentEnd(lines, secStart, secEnd)
		outLines := make([]string, 0, len(lines)+len(block))
		outLines = append(outLines, lines[:secStart]...)
		outLines = append(outLines, block...)
		outLines = append(outLines, lines[contentEnd:]...)
		return withBOM(finishTOMLLines(outLines, hadTrailingNL, eol))
	}

	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return withBOM(finishTOMLLines(block, true, eol))
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, "")
	lines = append(lines, block...)
	return withBOM(finishTOMLLines(lines, true, eol))
}

func tomlDeleteTable(src, section string) (string, bool) {
	body, hasBOM := stripUTF8BOMString(src)
	eol := detectLineEnding(body)
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	if norm == "" {
		return src, false
	}
	hadTrailingNL := strings.HasSuffix(norm, "\n")
	lines := splitLinesPreserveEmpty(norm)
	spans := scanTOMLSections(lines)

	secStart, secEnd := findTOMLSectionRange(lines, spans, section)
	if secStart == -1 {
		return src, false
	}
	contentEnd := findSectionContentEnd(lines, secStart, secEnd)

	before := append([]string(nil), lines[:secStart]...)
	after := append([]string(nil), lines[contentEnd:]...)

	// Trim one separator blank line so deleting an appended table restores original spacing.
	if len(before) > 0 && strings.TrimSpace(before[len(before)-1]) == "" {
		if len(after) == 0 {
			for len(before) > 0 && strings.TrimSpace(before[len(before)-1]) == "" {
				before = before[:len(before)-1]
			}
		} else if strings.TrimSpace(after[0]) == "" {
			before = before[:len(before)-1]
		}
	} else if len(before) == 0 {
		for len(after) > 0 && strings.TrimSpace(after[0]) == "" {
			after = after[1:]
		}
	}

	outLines := append(before, after...)
	if len(outLines) == 0 {
		return "", true
	}
	out := finishTOMLLines(outLines, hadTrailingNL, eol)
	if hasBOM {
		out = utf8BOM + out
	}
	return out, true
}

func findTOMLSectionRange(lines []string, spans []tomlLineSpan, section string) (start, end int) {
	start = -1
	for i, sp := range spans {
		if sp.isHdr && !sp.isArray && sp.section == section {
			start = i
			break
		}
	}
	if start == -1 {
		return -1, -1
	}
	end = len(lines)
	for i := start + 1; i < len(lines); i++ {
		if spans[i].isHdr {
			end = i
			break
		}
	}
	return start, end
}

// findSectionContentEnd returns the exclusive end line of a section's own content,
// stopping BEFORE trailing blank lines and any comment block attached to the next table header.
func findSectionContentEnd(lines []string, secStart, secEnd int) int {
	if secEnd >= len(lines) {
		end := secEnd
		for end > secStart+1 && strings.TrimSpace(lines[end-1]) == "" {
			end--
		}
		return end
	}
	return findInsertionBeforeNextHeader(lines, secStart+1, secEnd)
}

func findInsertionBeforeNextHeader(lines []string, minIdx, nextHdr int) int {
	idx := nextHdr
	// Walk back over comment lines immediately attached to nextHdr (with no blank line between them and nextHdr),
	// ONLY if there is a blank line separating those comments from the previous section's content (or minIdx == 0).
	commentStart := idx
	for commentStart > minIdx && strings.HasPrefix(strings.TrimSpace(lines[commentStart-1]), "#") {
		commentStart--
	}
	if commentStart < idx && (commentStart == minIdx || strings.TrimSpace(lines[commentStart-1]) == "") {
		idx = commentStart
	}
	for idx > minIdx && strings.TrimSpace(lines[idx-1]) == "" {
		idx--
	}
	return idx
}

func formatTOMLSectionHeader(section string) string {
	parts := strings.Split(section, ".")
	for i, p := range parts {
		if !isTOMLBareKey(p) {
			parts[i] = tomlQuoteString(p)
		}
	}
	return strings.Join(parts, ".")
}

func isTOMLBareKey(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func finishTOMLLines(lines []string, trailingNL bool, eol string) string {
	out := strings.Join(lines, "\n")
	if trailingNL && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

// ==================== Comment-Preserving JSONC Surgical Editor ====================

type jsoncMember struct {
	key      string
	keyStart int
	keyEnd   int
	colonPos int
	valStart int
	valEnd   int
	commaPos int // -1 if no trailing comma
	childObj *jsoncObject
}

type jsoncObject struct {
	start   int // index of '{'
	end     int // exclusive index right after '}'
	members []jsoncMember
}

const maxJSONCParseDepth = 256

type jsoncParser struct {
	src   string
	pos   int
	depth int
}

func (p *jsoncParser) skipWSAndComments() error {
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			p.pos++
			continue
		}
		if ch == '/' && p.pos+1 < len(p.src) {
			next := p.src[p.pos+1]
			if next == '/' {
				p.pos += 2
				for p.pos < len(p.src) && p.src[p.pos] != '\n' {
					p.pos++
				}
				continue
			}
			if next == '*' {
				p.pos += 2
				closed := false
				for p.pos+1 < len(p.src) {
					if p.src[p.pos] == '*' && p.src[p.pos+1] == '/' {
						p.pos += 2
						closed = true
						break
					}
					p.pos++
				}
				if !closed {
					return fmt.Errorf("unterminated JSONC block comment")
				}
				continue
			}
		}
		break
	}
	return nil
}

func (p *jsoncParser) parseString() (string, int, int, error) {
	if p.pos >= len(p.src) || p.src[p.pos] != '"' {
		return "", 0, 0, fmt.Errorf("expected string at offset %d", p.pos)
	}
	start := p.pos
	p.pos++
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '\\' {
			p.pos += 2
			continue
		}
		if ch == '"' {
			p.pos++
			raw := p.src[start:p.pos]
			var decoded string
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				return "", 0, 0, err
			}
			return decoded, start, p.pos, nil
		}
		p.pos++
	}
	return "", 0, 0, fmt.Errorf("unterminated JSONC string at offset %d", start)
}

func (p *jsoncParser) parseObject() (*jsoncObject, error) {
	if p.depth >= maxJSONCParseDepth {
		return nil, fmt.Errorf("JSONC nesting depth exceeded")
	}
	p.depth++
	defer func() { p.depth-- }()
	if err := p.skipWSAndComments(); err != nil {
		return nil, err
	}
	if p.pos >= len(p.src) || p.src[p.pos] != '{' {
		return nil, fmt.Errorf("expected '{' at offset %d", p.pos)
	}
	obj := &jsoncObject{start: p.pos}
	p.pos++
	for {
		if err := p.skipWSAndComments(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.src) {
			return nil, fmt.Errorf("unterminated JSONC object")
		}
		if p.src[p.pos] == '}' {
			p.pos++
			obj.end = p.pos
			return obj, nil
		}
		key, ks, ke, err := p.parseString()
		if err != nil {
			return nil, err
		}
		if err := p.skipWSAndComments(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return nil, fmt.Errorf("expected ':' after key %q at offset %d", key, p.pos)
		}
		colonPos := p.pos
		p.pos++
		if err := p.skipWSAndComments(); err != nil {
			return nil, err
		}
		vs, ve, childObj, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := p.skipWSAndComments(); err != nil {
			return nil, err
		}
		commaPos := -1
		if p.pos < len(p.src) && p.src[p.pos] == ',' {
			commaPos = p.pos
			p.pos++
		}
		obj.members = append(obj.members, jsoncMember{
			key:      key,
			keyStart: ks,
			keyEnd:   ke,
			colonPos: colonPos,
			valStart: vs,
			valEnd:   ve,
			commaPos: commaPos,
			childObj: childObj,
		})
		if commaPos == -1 {
			if err := p.skipWSAndComments(); err != nil {
				return nil, err
			}
			if p.pos < len(p.src) && p.src[p.pos] == '}' {
				p.pos++
				obj.end = p.pos
				return obj, nil
			}
			return nil, fmt.Errorf("expected ',' or '}' at offset %d", p.pos)
		}
	}
}

func (p *jsoncParser) parseValue() (int, int, *jsoncObject, error) {
	if err := p.skipWSAndComments(); err != nil {
		return 0, 0, nil, err
	}
	if p.pos >= len(p.src) {
		return 0, 0, nil, fmt.Errorf("unexpected EOF while parsing JSONC value")
	}
	start := p.pos
	switch p.src[p.pos] {
	case '{':
		obj, err := p.parseObject()
		if err != nil {
			return 0, 0, nil, err
		}
		return obj.start, obj.end, obj, nil
	case '[':
		if p.depth >= maxJSONCParseDepth {
			return 0, 0, nil, fmt.Errorf("JSONC nesting depth exceeded")
		}
		p.depth++
		defer func() { p.depth-- }()
		p.pos++
		for {
			if err := p.skipWSAndComments(); err != nil {
				return 0, 0, nil, err
			}
			if p.pos >= len(p.src) {
				return 0, 0, nil, fmt.Errorf("unterminated JSONC array")
			}
			if p.src[p.pos] == ']' {
				p.pos++
				return start, p.pos, nil, nil
			}
			if _, _, _, err := p.parseValue(); err != nil {
				return 0, 0, nil, err
			}
			if err := p.skipWSAndComments(); err != nil {
				return 0, 0, nil, err
			}
			if p.pos < len(p.src) && p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.src) && p.src[p.pos] == ']' {
				p.pos++
				return start, p.pos, nil, nil
			}
			return 0, 0, nil, fmt.Errorf("expected ',' or ']' at offset %d", p.pos)
		}
	case '"':
		_, s, e, err := p.parseString()
		return s, e, nil, err
	default:
		// Number, true, false, null.
		for p.pos < len(p.src) {
			ch := p.src[p.pos]
			if ch == ',' || ch == '}' || ch == ']' || ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '/' {
				break
			}
			p.pos++
		}
		if p.pos == start {
			return 0, 0, nil, fmt.Errorf("invalid JSONC token at offset %d", start)
		}
		if !json.Valid([]byte(p.src[start:p.pos])) {
			return 0, 0, nil, fmt.Errorf("invalid JSONC token %q at offset %d", p.src[start:p.pos], start)
		}
		return start, p.pos, nil, nil
	}
}

func parseJSONCRoot(src string) (*jsoncObject, error) {
	p := &jsoncParser{src: src}
	if strings.HasPrefix(src, utf8BOM) {
		p.pos = len(utf8BOM)
	}
	obj, err := p.parseObject()
	if err != nil {
		return nil, err
	}
	if err := p.skipWSAndComments(); err != nil {
		return nil, err
	}
	if p.pos != len(src) {
		return nil, fmt.Errorf("trailing tokens in JSONC at offset %d", p.pos)
	}
	return obj, nil
}

// stripJSONC strips // comments, /* */ comments, and trailing commas so standard json.Unmarshal can parse JSONC.
func stripJSONC(src string) ([]byte, error) {
	src, _ = stripUTF8BOMString(src)
	var out bytes.Buffer
	out.Grow(len(src))
	inStr := false
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if inStr {
			out.WriteByte(ch)
			if ch == '\\' && i+1 < len(src) {
				i++
				out.WriteByte(src[i])
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			out.WriteByte(ch)
			continue
		}
		if ch == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					out.WriteByte('\n')
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				closed := false
				for i+1 < len(src) {
					if src[i] == '*' && src[i+1] == '/' {
						i++
						closed = true
						break
					}
					if src[i] == '\n' {
						out.WriteByte('\n')
					}
					i++
				}
				if !closed {
					return nil, fmt.Errorf("unterminated JSONC block comment")
				}
				continue
			}
		}
		out.WriteByte(ch)
	}
	// Remove trailing commas before '}' or ']' outside strings.
	raw := out.Bytes()
	var cleaned bytes.Buffer
	cleaned.Grow(len(raw))
	inStr = false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inStr {
			cleaned.WriteByte(ch)
			if ch == '\\' && i+1 < len(raw) {
				i++
				cleaned.WriteByte(raw[i])
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			cleaned.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\n' || raw[j] == '\r') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		cleaned.WriteByte(ch)
	}
	return cleaned.Bytes(), nil
}

func jsoncFindMember(obj *jsoncObject, key string) (int, *jsoncMember) {
	if obj == nil {
		return -1, nil
	}
	for i := range obj.members {
		if obj.members[i].key == key {
			return i, &obj.members[i]
		}
	}
	return -1, nil
}

func jsoncHasPath(src string, path []string) (bool, error) {
	if strings.TrimSpace(strings.TrimPrefix(src, utf8BOM)) == "" {
		return false, nil
	}
	root, err := parseJSONCRoot(src)
	if err != nil {
		return false, err
	}
	cur := root
	for i, seg := range path {
		_, m := jsoncFindMember(cur, seg)
		if m == nil {
			return false, nil
		}
		if i == len(path)-1 {
			return true, nil
		}
		if m.childObj == nil {
			return false, nil
		}
		cur = m.childObj
	}
	return false, nil
}

func jsoncGetRawValue(src string, path []string) (string, bool, error) {
	if strings.TrimSpace(strings.TrimPrefix(src, utf8BOM)) == "" || len(path) == 0 {
		return "", false, nil
	}
	root, err := parseJSONCRoot(src)
	if err != nil {
		return "", false, err
	}
	cur := root
	for i, seg := range path {
		_, m := jsoncFindMember(cur, seg)
		if m == nil {
			return "", false, nil
		}
		if i == len(path)-1 {
			return src[m.valStart:m.valEnd], true, nil
		}
		if m.childObj == nil {
			return "", false, nil
		}
		cur = m.childObj
	}
	return "", false, nil
}

func jsoncSetRawValue(src string, path []string, rawValue string) (string, error) {
	if len(path) == 0 {
		return src, fmt.Errorf("empty JSONC path")
	}
	eol := detectLineEnding(src)
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	rawClean, _ := stripUTF8BOMString(rawValue)
	normRaw := strings.ReplaceAll(rawClean, "\r\n", "\n")
	valParser := &jsoncParser{src: normRaw}
	if _, _, _, err := valParser.parseValue(); err != nil {
		return "", fmt.Errorf("invalid JSONC raw value: %w", err)
	}
	if err := valParser.skipWSAndComments(); err != nil {
		return "", fmt.Errorf("invalid JSONC raw value: %w", err)
	}
	if valParser.pos != len(normRaw) {
		return "", fmt.Errorf("trailing tokens in JSONC raw value at offset %d", valParser.pos)
	}
	if strings.TrimSpace(strings.TrimPrefix(norm, utf8BOM)) == "" {
		if strings.HasPrefix(norm, utf8BOM) {
			norm = utf8BOM + "{}\n"
		} else {
			norm = "{}\n"
		}
	}
	root, err := parseJSONCRoot(norm)
	if err != nil {
		return "", err
	}
	parent := jsoncWalkObject(root, path[:len(path)-1])
	if parent != nil {
		if _, m := jsoncFindMember(parent, path[len(path)-1]); m != nil {
			out := norm[:m.valStart] + normRaw + norm[m.valEnd:]
			if _, err := parseJSONCRoot(out); err != nil {
				return "", fmt.Errorf("spliced JSONC raw value produced invalid document: %w", err)
			}
			return restoreEOL(out, eol), nil
		}
	}
	// Fallback: strip JSONC from rawValue and set as json.RawMessage so indentation/nesting is valid.
	stripped, err := stripJSONC(normRaw)
	if err != nil {
		return "", err
	}
	return jsoncSetValue(src, path, json.RawMessage(bytes.TrimSpace(stripped)))
}

func jsoncGetString(src string, path []string) (string, bool, error) {
	if strings.TrimSpace(strings.TrimPrefix(src, utf8BOM)) == "" || len(path) == 0 {
		return "", false, nil
	}
	root, err := parseJSONCRoot(src)
	if err != nil {
		return "", false, err
	}
	cur := root
	for i, seg := range path {
		_, m := jsoncFindMember(cur, seg)
		if m == nil {
			return "", false, nil
		}
		if i == len(path)-1 {
			raw := src[m.valStart:m.valEnd]
			var s string
			if err := json.Unmarshal([]byte(raw), &s); err != nil {
				return "", true, nil
			}
			return s, true, nil
		}
		if m.childObj == nil {
			return "", false, nil
		}
		cur = m.childObj
	}
	return "", false, nil
}

// jsoncSetValue surgically sets a nested key path in a JSONC document while preserving
// all comments, formatting, and sibling keys verbatim.
func jsoncSetValue(src string, path []string, value any) (string, error) {
	if len(path) == 0 {
		return src, fmt.Errorf("empty JSONC path")
	}
	eol := detectLineEnding(src)
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	if strings.TrimSpace(strings.TrimPrefix(norm, utf8BOM)) == "" {
		if strings.HasPrefix(norm, utf8BOM) {
			norm = utf8BOM + "{}\n"
		} else {
			norm = "{}\n"
		}
	}
	root, err := parseJSONCRoot(norm)
	if err != nil {
		return "", err
	}

	cur := root
	depth := 0
	for depth < len(path)-1 {
		_, m := jsoncFindMember(cur, path[depth])
		if m == nil {
			break
		}
		if m.childObj == nil {
			// Replace non-object intermediate value with nested object containing remaining path.
			nested := buildNestedJSONValue(path[depth+1:], value)
			indent := detectLineIndent(norm, m.keyStart)
			rendered, err := formatJSONValueWithIndent(nested, indent)
			if err != nil {
				return "", err
			}
			out := norm[:m.valStart] + rendered + norm[m.valEnd:]
			return restoreEOL(out, eol), nil
		}
		cur = m.childObj
		depth++
	}

	// If we reached the leaf's parent object and leaf exists, replace value span in place!
	if depth == len(path)-1 {
		if _, m := jsoncFindMember(cur, path[depth]); m != nil {
			indent := detectLineIndent(norm, m.keyStart)
			rendered, err := formatJSONValueWithIndent(value, indent)
			if err != nil {
				return "", err
			}
			out := norm[:m.valStart] + rendered + norm[m.valEnd:]
			return restoreEOL(out, eol), nil
		}
	}

	// Otherwise insert path[depth] -> nested(path[depth+1:], value) into `cur`.
	insertKey := path[depth]
	insertVal := value
	if depth < len(path)-1 {
		insertVal = buildNestedJSONValue(path[depth+1:], value)
	}
	out, err := jsoncInsertMember(norm, cur, insertKey, insertVal)
	if err != nil {
		return "", err
	}
	return restoreEOL(out, eol), nil
}

func jsoncInsertMember(norm string, obj *jsoncObject, key string, value any) (string, error) {
	closeBrace := obj.end - 1
	closeIndent := detectLineIndent(norm, closeBrace)
	memberIndent := closeIndent + "  "
	if len(obj.members) > 0 {
		memberIndent = detectLineIndent(norm, obj.members[len(obj.members)-1].keyStart)
	} else if !strings.Contains(norm[obj.start:obj.end], "\n") {
		// Single-line empty object `{}` -> expand using enclosing line indent + 2 spaces.
		closeIndent = detectLineIndent(norm, obj.start)
		memberIndent = closeIndent + "  "
	}

	keyJSON, err := marshalJSONNoEscape(key)
	if err != nil {
		return "", err
	}
	valJSON, err := formatJSONValueWithIndent(value, memberIndent)
	if err != nil {
		return "", err
	}
	entry := memberIndent + keyJSON + ": " + valJSON

	if len(obj.members) == 0 {
		interior := norm[obj.start+1 : closeBrace]
		if strings.TrimSpace(interior) == "" {
			return norm[:obj.start+1] + "\n" + entry + "\n" + closeIndent + norm[closeBrace:], nil
		}
		// Empty object with comments inside `{ // comment \n }`: preserve comments and append entry before `}`.
		beforeClose := strings.TrimRight(norm[:closeBrace], " \t")
		if !strings.HasSuffix(beforeClose, "\n") {
			beforeClose += "\n"
		}
		return beforeClose + entry + "\n" + closeIndent + norm[closeBrace:], nil
	}

	last := obj.members[len(obj.members)-1]
	singleLineObj := !strings.Contains(norm[obj.start:obj.end], "\n")
	if singleLineObj {
		var b strings.Builder
		b.WriteString(norm[:last.valEnd])
		if last.commaPos == -1 {
			b.WriteByte(',')
		}
		b.WriteString(norm[last.valEnd:closeBrace])
		trimmedBeforeClose := strings.TrimRight(b.String(), " \t")
		return trimmedBeforeClose + " " + keyJSON + ": " + valJSON + " " + norm[closeBrace:], nil
	}

	// Multi-line object: if last member lacked a comma, place comma right at last.valEnd
	// (BEFORE any trailing inline comment on last's line!).
	var prefix strings.Builder
	if last.commaPos == -1 {
		prefix.WriteString(norm[:last.valEnd])
		prefix.WriteByte(',')
		prefix.WriteString(norm[last.valEnd:closeBrace])
	} else {
		prefix.WriteString(norm[:closeBrace])
	}
	preStr := strings.TrimRight(prefix.String(), " \t")
	if !strings.HasSuffix(preStr, "\n") {
		preStr += "\n"
	}
	return preStr + entry + "\n" + closeIndent + norm[closeBrace:], nil
}

// jsoncDeleteKey surgically removes a key from a JSONC document while preserving all
// comments and sibling entries. If maxPrune > 0, empty comment-free ancestor objects
// along the path (up to maxPrune levels) are also removed.
func jsoncDeleteKey(src string, path []string, maxPrune int) (string, bool, error) {
	if strings.TrimSpace(strings.TrimPrefix(src, utf8BOM)) == "" || len(path) == 0 {
		return src, false, nil
	}
	eol := detectLineEnding(src)
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	out, deleted, err := jsoncDeleteSingle(norm, path)
	if err != nil || !deleted {
		return src, false, err
	}
	curPath := path[:len(path)-1]
	pruned := 0
	for pruned < maxPrune && len(curPath) > 0 {
		root, parseErr := parseJSONCRoot(out)
		if parseErr != nil {
			break
		}
		obj := jsoncWalkObject(root, curPath)
		if obj == nil || len(obj.members) > 0 {
			break
		}
		// Only prune if interior between '{' and '}' has zero comments (pure whitespace).
		if strings.TrimSpace(out[obj.start+1:obj.end-1]) != "" {
			break
		}
		nextOut, ok, delErr := jsoncDeleteSingle(out, curPath)
		if delErr != nil || !ok {
			break
		}
		out = nextOut
		curPath = curPath[:len(curPath)-1]
		pruned++
	}
	return restoreEOL(out, eol), true, nil
}

func jsoncWalkObject(root *jsoncObject, path []string) *jsoncObject {
	cur := root
	for _, seg := range path {
		_, m := jsoncFindMember(cur, seg)
		if m == nil || m.childObj == nil {
			return nil
		}
		cur = m.childObj
	}
	return cur
}

func jsoncDeleteSingle(norm string, path []string) (string, bool, error) {
	root, err := parseJSONCRoot(norm)
	if err != nil {
		return norm, false, err
	}
	parent := jsoncWalkObject(root, path[:len(path)-1])
	if parent == nil {
		return norm, false, nil
	}
	idx, m := jsoncFindMember(parent, path[len(path)-1])
	if m == nil {
		return norm, false, nil
	}

	delStart := m.keyStart
	delEnd := m.valEnd
	if m.commaPos != -1 {
		delEnd = m.commaPos + 1
	}

	// Expand to whole line if the member starts on its own indented line and has nothing else
	// except optional whitespace (and optional trailing newline) on that line.
	lineStart := strings.LastIndexByte(norm[:delStart], '\n') + 1
	onlyIndentBefore := strings.TrimSpace(norm[lineStart:delStart]) == ""
	lineEndRel := strings.IndexByte(norm[delEnd:], '\n')
	tailOnLine := ""
	if lineEndRel >= 0 {
		tailOnLine = norm[delEnd : delEnd+lineEndRel]
	} else {
		tailOnLine = norm[delEnd:]
	}
	onlyWSOrInlineCommentAfter := strings.TrimSpace(tailOnLine) == "" || strings.HasPrefix(strings.TrimSpace(tailOnLine), "//")

	if onlyIndentBefore && onlyWSOrInlineCommentAfter {
		delStart = lineStart
		if lineEndRel >= 0 {
			delEnd = delEnd + lineEndRel + 1
		} else {
			delEnd = len(norm)
		}
	} else {
		// Inline deletion (e.g. `{ "a": 1, "b": 2 }`): consume single following space if comma was consumed.
		for delEnd < len(norm) && (norm[delEnd] == ' ' || norm[delEnd] == '\t') {
			delEnd++
		}
	}

	// If deleting the last member and the previous member has a comma, also drop that comma
	// so the resulting document remains valid strict JSON as well as JSONC.
	prevCommaPos := -1
	if idx == len(parent.members)-1 && idx > 0 {
		prev := parent.members[idx-1]
		if prev.commaPos != -1 && prev.commaPos < delStart {
			prevCommaPos = prev.commaPos
		}
	}

	var b strings.Builder
	if prevCommaPos != -1 {
		b.WriteString(norm[:prevCommaPos])
		b.WriteString(norm[prevCommaPos+1 : delStart])
	} else {
		b.WriteString(norm[:delStart])
	}
	b.WriteString(norm[delEnd:])
	out := b.String()

	// Compact `{ \n  }` into `{}` if the parent became empty and had no comments.
	if len(parent.members) == 1 {
		if refreshedRoot, pErr := parseJSONCRoot(out); pErr == nil {
			if refreshedParent := jsoncWalkObject(refreshedRoot, path[:len(path)-1]); refreshedParent != nil &&
				len(refreshedParent.members) == 0 &&
				strings.TrimSpace(out[refreshedParent.start+1:refreshedParent.end-1]) == "" {
				out = out[:refreshedParent.start] + "{}" + out[refreshedParent.end:]
			}
		}
	}

	return out, true, nil
}

func buildNestedJSONValue(path []string, leaf any) any {
	val := leaf
	for i := len(path) - 1; i >= 0; i-- {
		val = map[string]any{path[i]: val}
	}
	return val
}

func marshalJSONNoEscape(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func formatJSONValueWithIndent(v any, baseIndent string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent(baseIndent, "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	// Go's Encoder does not prefix the first line with baseIndent, which matches `key: <value>`.
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func detectLineIndent(src string, offset int) string {
	if offset < 0 {
		return ""
	}
	if offset > len(src) {
		offset = len(src)
	}
	lineStart := strings.LastIndexByte(src[:offset], '\n') + 1
	if lineStart == 0 && strings.HasPrefix(src, utf8BOM) {
		lineStart = len(utf8BOM)
	}
	end := lineStart
	for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
		end++
	}
	return src[lineStart:end]
}

func restoreEOL(norm, eol string) string {
	if eol == "\r\n" {
		return strings.ReplaceAll(norm, "\n", "\r\n")
	}
	return norm
}
