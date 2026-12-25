package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"sort"
	"unicode/utf8"
)

const (
	maxJSONPatchDepth = 64
	maxJSONSkipDepth  = 1024
)

type jsonPathStep struct {
	key     string
	index   int
	isIndex bool
}

type jsonStringPatch struct {
	path     []jsonPathStep
	oldValue string
	newValue string
}

func jsonKeyStep(key string) jsonPathStep {
	return jsonPathStep{key: key}
}

func jsonIdxStep(index int) jsonPathStep {
	return jsonPathStep{index: index, isIndex: true}
}

func appendJSONPath(base []jsonPathStep, extra ...jsonPathStep) []jsonPathStep {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make([]jsonPathStep, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

type indexedJSONPatch struct {
	patch jsonStringPatch
}

type jsonReplacementSpan struct {
	start   int
	end     int
	encoded []byte
}

// jsonRawSpanPatch replaces a pre-located top-level JSON value byte span [start:end]
// with pre-encoded raw JSON bytes during raw-body splicing.
type jsonRawSpanPatch struct {
	start   int
	end     int
	encoded []byte
}

// locateTopLevelJSONFieldSpan finds the value byte range [start:end] of a unique
// top-level object key inside raw JSON without unmarshaling or mutating raw.
func locateTopLevelJSONFieldSpan(raw []byte, key string) (start, end int, ok bool) {
	if len(raw) == 0 || key == "" {
		return 0, 0, false
	}
	pos := skipJSONWhitespace(raw, 0)
	if pos >= len(raw) || raw[pos] != '{' {
		return 0, 0, false
	}
	pos = skipJSONWhitespace(raw, pos+1)
	if pos >= len(raw) || raw[pos] == '}' {
		return 0, 0, false
	}

	found := false
	for {
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) || raw[pos] != '"' {
			return 0, 0, false
		}
		kEnd, kOK := scanJSONStringEndValidUTF8(raw, pos)
		if !kOK {
			return 0, 0, false
		}
		fieldKey, dOK := decodeJSONStringToken(raw[pos:kEnd])
		if !dOK {
			return 0, 0, false
		}
		pos = skipJSONWhitespace(raw, kEnd)
		if pos >= len(raw) || raw[pos] != ':' {
			return 0, 0, false
		}
		valStart := skipJSONWhitespace(raw, pos+1)
		if valStart >= len(raw) {
			return 0, 0, false
		}
		valEnd, vOK := skipJSONValueValidUTF8(raw, valStart)
		if !vOK {
			return 0, 0, false
		}
		if fieldKey == key {
			if found {
				// Duplicate top-level key: abort so caller uses canonical map value.
				return 0, 0, false
			}
			found = true
			start = valStart
			end = valEnd
		}
		pos = skipJSONWhitespace(raw, valEnd)
		if pos >= len(raw) {
			return 0, 0, false
		}
		if raw[pos] == ',' {
			pos++
			continue
		}
		if raw[pos] == '}' {
			if rest := skipJSONWhitespace(raw, pos+1); rest != len(raw) {
				return 0, 0, false
			}
			return start, end, found
		}
		return 0, 0, false
	}
}

// patchJSONRawBody splices modified JSON string values directly into raw JSON bytes
// by byte offset, avoiding a full map[string]any re-marshal on large payloads.
// Any duplicate key in a traversed object, missing path, type mismatch, or
// oldValue mismatch aborts cleanly and returns (nil, false) for full-marshal fallback.
func patchJSONRawBody(raw []byte, patches []jsonStringPatch) ([]byte, bool) {
	return patchJSONRawBodyWithSpans(raw, patches, nil)
}

// patchJSONRawBodyWithSpans splices both string leaf patches and pre-encoded raw JSON
// value spans into raw in one pass, aborting on invalid/overlapping/duplicate spans.
func patchJSONRawBodyWithSpans(raw []byte, patches []jsonStringPatch, extra []jsonRawSpanPatch) ([]byte, bool) {
	out, _, ok := patchJSONRawBodyWithSpansAlloc(raw, patches, extra, nil)
	return out, ok
}

// patchJSONRawBodyWithSpansAlloc is like patchJSONRawBodyWithSpans, except when alloc
// is non-nil it requests the output buffer from alloc(outLen) only after all spans are
// validated so callers can reuse lifetime-safe pooled body buffers with zero leak on failure.
func patchJSONRawBodyWithSpansAlloc(raw []byte, patches []jsonStringPatch, extra []jsonRawSpanPatch, alloc func(int) (*[]byte, []byte)) ([]byte, *[]byte, bool) {
	if len(raw) == 0 || (len(patches) == 0 && len(extra) == 0) {
		return nil, nil, false
	}
	totalSpans := len(patches) + len(extra)
	var spanBacking [8]jsonReplacementSpan
	var spans []jsonReplacementSpan
	if totalSpans <= len(spanBacking) {
		spans = spanBacking[:0]
	} else {
		spans = make([]jsonReplacementSpan, 0, totalSpans)
	}
	if len(patches) > 0 {
		var pendingBacking [8]indexedJSONPatch
		var pending []indexedJSONPatch
		if len(patches) <= len(pendingBacking) {
			pending = pendingBacking[:0]
		} else {
			pending = make([]indexedJSONPatch, 0, len(patches))
		}
		for _, p := range patches {
			if len(p.path) == 0 || len(p.path) > maxJSONPatchDepth {
				return nil, nil, false
			}
			pending = append(pending, indexedJSONPatch{patch: p})
		}
		pos := skipJSONWhitespace(raw, 0)
		if pos >= len(raw) {
			return nil, nil, false
		}
		nextPos, ok := collectJSONPatchSpans(raw, pos, pending, 0, 0, &spans)
		if !ok || len(spans) != len(patches) {
			return nil, nil, false
		}
		if rest := skipJSONWhitespace(raw, nextPos); rest != len(raw) {
			return nil, nil, false
		}
	}
	for _, ex := range extra {
		if ex.start < 0 || ex.end <= ex.start || ex.end > len(raw) || len(ex.encoded) == 0 {
			return nil, nil, false
		}
		spans = append(spans, jsonReplacementSpan{
			start:   ex.start,
			end:     ex.end,
			encoded: ex.encoded,
		})
	}
	if len(spans) == 0 {
		return nil, nil, false
	}
	if len(spans) > 1 {
		sort.Slice(spans, func(i, j int) bool {
			return spans[i].start < spans[j].start
		})
	}
	delta := 0
	prevEnd := 0
	for i := range spans {
		sp := spans[i]
		if sp.start < prevEnd || sp.end < sp.start || sp.end > len(raw) {
			return nil, nil, false
		}
		prevEnd = sp.end
		delta += len(sp.encoded) - (sp.end - sp.start)
	}
	outLen := len(raw) + delta
	if outLen < 0 {
		return nil, nil, false
	}
	var (
		poolBuf *[]byte
		out     []byte
	)
	if alloc != nil {
		poolBuf, out = alloc(outLen)
	} else {
		out = make([]byte, 0, outLen)
	}
	cursor := 0
	for _, sp := range spans {
		out = append(out, raw[cursor:sp.start]...)
		out = append(out, sp.encoded...)
		cursor = sp.end
	}
	out = append(out, raw[cursor:]...)
	return out, poolBuf, true
}

func skipJSONWhitespace(b []byte, pos int) int {
	for pos < len(b) {
		switch b[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func isJSONHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func scanJSONStringEnd(b []byte, start int) (int, bool) {
	n := len(b)
	if start >= n || b[start] != '"' {
		return 0, false
	}
	const (
		swarLo        = 0x0101010101010101
		swarHi        = 0x8080808080808080
		swarQuote     = 0x2222222222222222
		swarBackslash = 0x5c5c5c5c5c5c5c5c
		swarCtrl      = 0x2020202020202020
	)
	pos := start + 1
	for pos < n {
		// 8-byte SWAR fast skip over bytes that are neither '"', '\\', nor < 0x20.
		// High-bit UTF-8 bytes (>= 0x80) never borrow from subtracting 0x20 and are
		// cleared by &^ w, so multibyte UTF-8 runs skip at full 8 bytes/iter.
		for pos+8 <= n {
			w := binary.LittleEndian.Uint64(b[pos:])
			q := w ^ swarQuote
			bs := w ^ swarBackslash
			mask := (((w - swarCtrl) &^ w) | ((q - swarLo) &^ q) | ((bs - swarLo) &^ bs)) & swarHi
			if mask != 0 {
				pos += bits.TrailingZeros64(mask) >> 3
				break
			}
			pos += 8
		}
		if pos >= n {
			return 0, false
		}
		c := b[pos]
		if c == '"' {
			return pos + 1, true
		}
		if c == '\\' {
			if pos+1 >= n {
				return 0, false
			}
			switch b[pos+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				pos += 2
			case 'u':
				if pos+5 >= n ||
					!isJSONHexDigit(b[pos+2]) || !isJSONHexDigit(b[pos+3]) ||
					!isJSONHexDigit(b[pos+4]) || !isJSONHexDigit(b[pos+5]) {
					return 0, false
				}
				pos += 6
			default:
				return 0, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false
		}
		pos++
	}
	return 0, false
}

// scanJSONStringEndValidUTF8 scans a JSON string using the same 8-byte SWAR fast
// path as scanJSONStringEnd, while validating UTF-8 whenever any byte >= 0x80 is
// encountered so raw invalid UTF-8 never slips into skipped json.RawMessage spans.
func scanJSONStringEndValidUTF8(b []byte, start int) (int, bool) {
	n := len(b)
	if start >= n || b[start] != '"' {
		return 0, false
	}
	const (
		swarLo        = 0x0101010101010101
		swarHi        = 0x8080808080808080
		swarQuote     = 0x2222222222222222
		swarBackslash = 0x5c5c5c5c5c5c5c5c
		swarCtrl      = 0x2020202020202020
	)
	pos := start + 1
	hasHigh := false
	for pos < n {
		var hiAcc uint64
		for pos+8 <= n {
			w := binary.LittleEndian.Uint64(b[pos:])
			q := w ^ swarQuote
			bs := w ^ swarBackslash
			mask := (((w - swarCtrl) &^ w) | ((q - swarLo) &^ q) | ((bs - swarLo) &^ bs)) & swarHi
			if mask != 0 {
				off := bits.TrailingZeros64(mask) >> 3
				if off > 0 {
					hiAcc |= w & ((uint64(1) << (off * 8)) - 1)
				}
				pos += off
				break
			}
			hiAcc |= w
			pos += 8
		}
		if hiAcc&swarHi != 0 {
			hasHigh = true
		}
		if pos >= n {
			return 0, false
		}
		c := b[pos]
		if c == '"' {
			if hasHigh && !utf8.Valid(b[start+1:pos]) {
				return 0, false
			}
			return pos + 1, true
		}
		if c == '\\' {
			if pos+1 >= n {
				return 0, false
			}
			switch b[pos+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				pos += 2
			case 'u':
				if pos+5 >= n ||
					!isJSONHexDigit(b[pos+2]) || !isJSONHexDigit(b[pos+3]) ||
					!isJSONHexDigit(b[pos+4]) || !isJSONHexDigit(b[pos+5]) {
					return 0, false
				}
				pos += 6
			default:
				return 0, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false
		}
		if c >= 0x80 {
			hasHigh = true
		}
		pos++
	}
	return 0, false
}

func decodeJSONStringToken(tok []byte) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return "", false
	}
	inner := tok[1 : len(tok)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner), true
	}
	var s string
	if err := json.Unmarshal(tok, &s); err != nil {
		return "", false
	}
	return s, true
}

func skipJSONNumber(b []byte, pos int) (int, bool) {
	if pos >= len(b) {
		return 0, false
	}
	if b[pos] == '-' {
		pos++
		if pos >= len(b) {
			return 0, false
		}
	}
	if b[pos] == '0' {
		pos++
	} else if b[pos] >= '1' && b[pos] <= '9' {
		pos++
		for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
			pos++
		}
	} else {
		return 0, false
	}
	if pos < len(b) && b[pos] == '.' {
		pos++
		if pos >= len(b) || b[pos] < '0' || b[pos] > '9' {
			return 0, false
		}
		for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
			pos++
		}
	}
	if pos < len(b) && (b[pos] == 'e' || b[pos] == 'E') {
		pos++
		if pos < len(b) && (b[pos] == '+' || b[pos] == '-') {
			pos++
		}
		if pos >= len(b) || b[pos] < '0' || b[pos] > '9' {
			return 0, false
		}
		for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
			pos++
		}
	}
	return pos, true
}

func skipJSONValue(b []byte, pos int) (int, bool) {
	return skipJSONValueDepth(b, pos, 0, false)
}

func skipJSONValueValidUTF8(b []byte, pos int) (int, bool) {
	return skipJSONValueDepth(b, pos, 0, true)
}

func skipJSONValueDepth(b []byte, pos, depth int, strictUTF8 bool) (int, bool) {
	if depth > maxJSONSkipDepth {
		return 0, false
	}
	pos = skipJSONWhitespace(b, pos)
	if pos >= len(b) {
		return 0, false
	}
	switch b[pos] {
	case '"':
		if strictUTF8 {
			return scanJSONStringEndValidUTF8(b, pos)
		}
		return scanJSONStringEnd(b, pos)
	case '{':
		pos = skipJSONWhitespace(b, pos+1)
		if pos >= len(b) {
			return 0, false
		}
		if b[pos] == '}' {
			return pos + 1, true
		}
		for {
			pos = skipJSONWhitespace(b, pos)
			if pos >= len(b) || b[pos] != '"' {
				return 0, false
			}
			var kEnd int
			var ok bool
			if strictUTF8 {
				kEnd, ok = scanJSONStringEndValidUTF8(b, pos)
			} else {
				kEnd, ok = scanJSONStringEnd(b, pos)
			}
			if !ok {
				return 0, false
			}
			pos = skipJSONWhitespace(b, kEnd)
			if pos >= len(b) || b[pos] != ':' {
				return 0, false
			}
			vEnd, ok := skipJSONValueDepth(b, pos+1, depth+1, strictUTF8)
			if !ok {
				return 0, false
			}
			pos = skipJSONWhitespace(b, vEnd)
			if pos >= len(b) {
				return 0, false
			}
			if b[pos] == ',' {
				pos++
				continue
			}
			if b[pos] == '}' {
				return pos + 1, true
			}
			return 0, false
		}
	case '[':
		pos = skipJSONWhitespace(b, pos+1)
		if pos >= len(b) {
			return 0, false
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		for {
			vEnd, ok := skipJSONValueDepth(b, pos, depth+1, strictUTF8)
			if !ok {
				return 0, false
			}
			pos = skipJSONWhitespace(b, vEnd)
			if pos >= len(b) {
				return 0, false
			}
			if b[pos] == ',' {
				pos++
				continue
			}
			if b[pos] == ']' {
				return pos + 1, true
			}
			return 0, false
		}
	case 't':
		if pos+4 <= len(b) && string(b[pos:pos+4]) == "true" {
			return pos + 4, true
		}
		return 0, false
	case 'f':
		if pos+5 <= len(b) && string(b[pos:pos+5]) == "false" {
			return pos + 5, true
		}
		return 0, false
	case 'n':
		if pos+4 <= len(b) && string(b[pos:pos+4]) == "null" {
			return pos + 4, true
		}
		return 0, false
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return skipJSONNumber(b, pos)
	default:
		return 0, false
	}
}

func collectJSONPatchSpans(raw []byte, pos int, pending []indexedJSONPatch, stepIdx, depth int, out *[]jsonReplacementSpan) (int, bool) {
	if depth > maxJSONPatchDepth {
		return 0, false
	}
	pos = skipJSONWhitespace(raw, pos)
	if pos >= len(raw) {
		return 0, false
	}
	// Check whether all pending patches terminate here.
	var leafPatches []indexedJSONPatch
	for _, p := range pending {
		if stepIdx == len(p.patch.path) {
			leafPatches = append(leafPatches, p)
		}
	}
	if len(leafPatches) > 0 {
		// Cannot apply multiple or nested patches onto the same scalar leaf.
		if len(leafPatches) != 1 || len(pending) != 1 {
			return 0, false
		}
		if raw[pos] != '"' {
			return 0, false
		}
		end, ok := scanJSONStringEnd(raw, pos)
		if !ok {
			return 0, false
		}
		actual, ok := decodeJSONStringToken(raw[pos:end])
		if !ok || actual != leafPatches[0].patch.oldValue {
			return 0, false
		}
		encoded, err := marshalProxyValue(leafPatches[0].patch.newValue)
		if err != nil {
			return 0, false
		}
		*out = append(*out, jsonReplacementSpan{
			start:   pos,
			end:     end,
			encoded: encoded,
		})
		return end, true
	}

	// Non-leaf step: either traverse an object or an array.
	wantArray := false
	wantObject := false
	for _, p := range pending {
		if p.patch.path[stepIdx].isIndex {
			wantArray = true
		} else {
			wantObject = true
		}
	}
	if wantArray && wantObject {
		return 0, false
	}
	if wantObject {
		return collectObjectPatchSpans(raw, pos, pending, stepIdx, depth, out)
	}
	return collectArrayPatchSpans(raw, pos, pending, stepIdx, depth, out)
}

func collectObjectPatchSpans(raw []byte, pos int, pending []indexedJSONPatch, stepIdx, depth int, out *[]jsonReplacementSpan) (int, bool) {
	if raw[pos] != '{' {
		return 0, false
	}
	pos = skipJSONWhitespace(raw, pos+1)
	if pos >= len(raw) {
		return 0, false
	}
	if raw[pos] == '}' {
		return pos + 1, false
	}

	var smallSeen [8]string
	seenCount := 0
	var seenMap map[string]struct{}
	addSeenKey := func(k string) bool {
		if seenMap != nil {
			if _, dup := seenMap[k]; dup {
				return false
			}
			seenMap[k] = struct{}{}
			return true
		}
		for i := 0; i < seenCount; i++ {
			if smallSeen[i] == k {
				return false
			}
		}
		if seenCount < len(smallSeen) {
			smallSeen[seenCount] = k
			seenCount++
			return true
		}
		seenMap = make(map[string]struct{}, 16)
		for i := 0; i < seenCount; i++ {
			seenMap[smallSeen[i]] = struct{}{}
		}
		seenMap[k] = struct{}{}
		return true
	}

	matchedPatches := 0
	for {
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) || raw[pos] != '"' {
			return 0, false
		}
		kEnd, ok := scanJSONStringEnd(raw, pos)
		if !ok {
			return 0, false
		}
		key, ok := decodeJSONStringToken(raw[pos:kEnd])
		if !ok || !addSeenKey(key) {
			return 0, false
		}
		pos = skipJSONWhitespace(raw, kEnd)
		if pos >= len(raw) || raw[pos] != ':' {
			return 0, false
		}
		pos = skipJSONWhitespace(raw, pos+1)
		if pos >= len(raw) {
			return 0, false
		}

		var subPending []indexedJSONPatch
		for _, p := range pending {
			if !p.patch.path[stepIdx].isIndex && p.patch.path[stepIdx].key == key {
				subPending = append(subPending, p)
			}
		}
		if len(subPending) > 0 {
			nextPos, ok := collectJSONPatchSpans(raw, pos, subPending, stepIdx+1, depth+1, out)
			if !ok {
				return 0, false
			}
			matchedPatches += len(subPending)
			pos = nextPos
		} else {
			nextPos, ok := skipJSONValue(raw, pos)
			if !ok {
				return 0, false
			}
			pos = nextPos
		}
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) {
			return 0, false
		}
		if raw[pos] == ',' {
			pos++
			continue
		}
		if raw[pos] == '}' {
			return pos + 1, matchedPatches == len(pending)
		}
		return 0, false
	}
}

func collectArrayPatchSpans(raw []byte, pos int, pending []indexedJSONPatch, stepIdx, depth int, out *[]jsonReplacementSpan) (int, bool) {
	if raw[pos] != '[' {
		return 0, false
	}
	pos = skipJSONWhitespace(raw, pos+1)
	if pos >= len(raw) {
		return 0, false
	}
	if raw[pos] == ']' {
		return pos + 1, false
	}

	maxTargetIdx := -1
	for _, p := range pending {
		if p.patch.path[stepIdx].index < 0 {
			return 0, false
		}
		if p.patch.path[stepIdx].index > maxTargetIdx {
			maxTargetIdx = p.patch.path[stepIdx].index
		}
	}

	idx := 0
	matchedPatches := 0
	for {
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) {
			return 0, false
		}
		var subPending []indexedJSONPatch
		if idx <= maxTargetIdx {
			for _, p := range pending {
				if p.patch.path[stepIdx].isIndex && p.patch.path[stepIdx].index == idx {
					subPending = append(subPending, p)
				}
			}
		}
		if len(subPending) > 0 {
			nextPos, ok := collectJSONPatchSpans(raw, pos, subPending, stepIdx+1, depth+1, out)
			if !ok {
				return 0, false
			}
			matchedPatches += len(subPending)
			pos = nextPos
		} else {
			nextPos, ok := skipJSONValue(raw, pos)
			if !ok {
				return 0, false
			}
			pos = nextPos
		}
		idx++
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) {
			return 0, false
		}
		if raw[pos] == ',' {
			pos++
			continue
		}
		if raw[pos] == ']' {
			return pos + 1, matchedPatches == len(pending)
		}
		return 0, false
	}
}
