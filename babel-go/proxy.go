package main

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/XavierJu007/Babel-Compiler/internal/pipeline"
	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

const (
	maxProxyJSONDepth           = 10000
	maxPooledJSONParserBufCap   = 2 * 1024 * 1024
	maxPooledProxyMarshalBufCap = 2 * 1024 * 1024
)

var (
	standaloneDryRunSeq    atomic.Uint64
	proxyJSONParserBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 4096)
			return &b
		},
	}
	proxyJSONMarshalBufPool = sync.Pool{
		New: func() any {
			return bytes.NewBuffer(make([]byte, 0, 4096))
		},
	}
	proxyJSONKeyStackPool = sync.Pool{
		New: func() any {
			s := make([]string, 0, 64)
			return &s
		},
	}
)

const (
	historyModeNone uint8 = iota
	historyModeMessages
	historyModeGemini
)

type proxyJSONParser struct {
	raw               []byte
	pos               int
	depth             int
	buf               []byte
	skipNestedRawArgs bool
	historyMode       uint8
}

func (p *proxyJSONParser) skipWS() {
	for p.pos < len(p.raw) {
		switch p.raw[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v rune
	for i := 0; i < 4; i++ {
		c := b[i]
		var d rune
		switch {
		case c >= '0' && c <= '9':
			d = rune(c - '0')
		case c >= 'a' && c <= 'f':
			d = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = rune(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

var (
	anyEmptyJSONArray        any = []any{}
	anyStrEmpty                any = ""
	anyStrDot                  any = "."
	anyStrAny                  any = "any"
	anyStrText                 any = "text"
	anyStrTool                 any = "tool"
	anyStrUser                 any = "user"
	anyStrNull                 any = "null"
	anyStrAuto                 any = "auto"
	anyStrNone                 any = "none"
	anyStrArray                any = "array"
	anyStrModel                any = "model"
	anyStrImage                any = "image"
	anyStrUTF8                 any = "utf-8"
	anyStrString               any = "string"
	anyStrObject               any = "object"
	anyStrSystem               any = "system"
	anyStrNumber               any = "number"
	anyStrBase64               any = "base64"
	anyStrBoolean              any = "boolean"
	anyStrInteger              any = "integer"
	anyStrMessage              any = "message"
	anyStrFunction             any = "function"
	anyStrToolUse              any = "tool_use"
	anyStrThinking             any = "thinking"
	anyStrRequired             any = "required"
	anyStrMCPCall              any = "mcp_call"
	anyStrAssistant            any = "assistant"
	anyStrDeveloper            any = "developer"
	anyStrEphemeral            any = "ephemeral"
	anyStrReasoning            any = "reasoning"
	anyStrInputText            any = "input_text"
	anyStrShellCall            any = "shell_call"
	anyStrOutputText           any = "output_text"
	anyStrToolResult           any = "tool_result"
	anyStrFunctionCall         any = "function_call"
	anyStrMCPListTools         any = "mcp_list_tools"
	anyStrLocalShellCall       any = "local_shell_call"
	anyStrApplyPatchCall       any = "apply_patch_call"
	anyStrCustomToolCall       any = "custom_tool_call"
	anyStrShellCallOutput      any = "shell_call_output"
	anyStrFunctionCallOutput   any = "function_call_output"
	anyStrLocalShellCallOutput any = "local_shell_call_output"
	anyStrApplyPatchCallOutput any = "apply_patch_call_output"
	anyStrCustomToolCallOutput any = "custom_tool_call_output"
	anyStrJSONSchema202012     any = "https://json-schema.org/draft/2020-12/schema"

	anyNumNeg1 any = json.Number("-1")
	anyNum0    any = json.Number("0")
	anyNum1    any = json.Number("1")
	anyNum2    any = json.Number("2")
	anyNum3    any = json.Number("3")
	anyNum4    any = json.Number("4")
	anyNum5    any = json.Number("5")
	anyNum6    any = json.Number("6")
	anyNum7    any = json.Number("7")
	anyNum8    any = json.Number("8")
	anyNum9    any = json.Number("9")
	anyNum10   any = json.Number("10")
	anyNum16   any = json.Number("16")
	anyNum32   any = json.Number("32")
	anyNum64   any = json.Number("64")
	anyNum100  any = json.Number("100")
	anyNum128  any = json.Number("128")
	anyNum256  any = json.Number("256")
	anyNum512  any = json.Number("512")
	anyNum1000 any = json.Number("1000")
	anyNum1024 any = json.Number("1024")
	anyNum2048 any = json.Number("2048")
	anyNum4096 any = json.Number("4096")
	anyNum8192 any = json.Number("8192")
)

func internCommonJSONStringAny(b []byte) (any, bool) {
	switch len(b) {
	case 0:
		return anyStrEmpty, true
	case 1:
		if b[0] == '.' {
			return anyStrDot, true
		}
	case 3:
		if string(b) == "any" {
			return anyStrAny, true
		}
	case 4:
		switch string(b) {
		case "text":
			return anyStrText, true
		case "tool":
			return anyStrTool, true
		case "user":
			return anyStrUser, true
		case "null":
			return anyStrNull, true
		case "auto":
			return anyStrAuto, true
		case "none":
			return anyStrNone, true
		}
	case 5:
		switch string(b) {
		case "array":
			return anyStrArray, true
		case "model":
			return anyStrModel, true
		case "image":
			return anyStrImage, true
		case "utf-8":
			return anyStrUTF8, true
		}
	case 6:
		switch string(b) {
		case "string":
			return anyStrString, true
		case "object":
			return anyStrObject, true
		case "system":
			return anyStrSystem, true
		case "number":
			return anyStrNumber, true
		case "base64":
			return anyStrBase64, true
		}
	case 7:
		switch string(b) {
		case "boolean":
			return anyStrBoolean, true
		case "integer":
			return anyStrInteger, true
		case "message":
			return anyStrMessage, true
		}
	case 8:
		switch string(b) {
		case "function":
			return anyStrFunction, true
		case "tool_use":
			return anyStrToolUse, true
		case "thinking":
			return anyStrThinking, true
		case "required":
			return anyStrRequired, true
		case "mcp_call":
			return anyStrMCPCall, true
		}
	case 9:
		switch string(b) {
		case "assistant":
			return anyStrAssistant, true
		case "developer":
			return anyStrDeveloper, true
		case "ephemeral":
			return anyStrEphemeral, true
		case "reasoning":
			return anyStrReasoning, true
		}
	case 10:
		switch string(b) {
		case "input_text":
			return anyStrInputText, true
		case "shell_call":
			return anyStrShellCall, true
		}
	case 11:
		switch string(b) {
		case "tool_result":
			return anyStrToolResult, true
		case "output_text":
			return anyStrOutputText, true
		}
	case 13:
		if string(b) == "function_call" {
			return anyStrFunctionCall, true
		}
	case 14:
		if string(b) == "mcp_list_tools" {
			return anyStrMCPListTools, true
		}
	case 16:
		switch string(b) {
		case "local_shell_call":
			return anyStrLocalShellCall, true
		case "apply_patch_call":
			return anyStrApplyPatchCall, true
		case "custom_tool_call":
			return anyStrCustomToolCall, true
		}
	case 17:
		if string(b) == "shell_call_output" {
			return anyStrShellCallOutput, true
		}
	case 20:
		if string(b) == "function_call_output" {
			return anyStrFunctionCallOutput, true
		}
	case 23:
		switch string(b) {
		case "local_shell_call_output":
			return anyStrLocalShellCallOutput, true
		case "apply_patch_call_output":
			return anyStrApplyPatchCallOutput, true
		case "custom_tool_call_output":
			return anyStrCustomToolCallOutput, true
		}
	case 44:
		if string(b) == "https://json-schema.org/draft/2020-12/schema" {
			return anyStrJSONSchema202012, true
		}
	}
	return nil, false
}

func internCommonJSONNumberAny(b []byte) (any, bool) {
	switch len(b) {
	case 1:
		switch b[0] {
		case '0':
			return anyNum0, true
		case '1':
			return anyNum1, true
		case '2':
			return anyNum2, true
		case '3':
			return anyNum3, true
		case '4':
			return anyNum4, true
		case '5':
			return anyNum5, true
		case '6':
			return anyNum6, true
		case '7':
			return anyNum7, true
		case '8':
			return anyNum8, true
		case '9':
			return anyNum9, true
		}
	case 2:
		switch string(b) {
		case "-1":
			return anyNumNeg1, true
		case "10":
			return anyNum10, true
		case "16":
			return anyNum16, true
		case "32":
			return anyNum32, true
		case "64":
			return anyNum64, true
		}
	case 3:
		switch string(b) {
		case "100":
			return anyNum100, true
		case "128":
			return anyNum128, true
		case "256":
			return anyNum256, true
		case "512":
			return anyNum512, true
		}
	case 4:
		switch string(b) {
		case "1000":
			return anyNum1000, true
		case "1024":
			return anyNum1024, true
		case "2048":
			return anyNum2048, true
		case "4096":
			return anyNum4096, true
		case "8192":
			return anyNum8192, true
		}
	}
	return nil, false
}

func internCommonJSONString(b []byte) (string, bool) {
	switch len(b) {
	case 0:
		return "", true
	case 2:
		if string(b) == "id" {
			return "id", true
		}
	case 3:
		switch string(b) {
		case "any":
			return "any", true
		case "$id":
			return "$id", true
		}
	case 4:
		switch string(b) {
		case "type":
			return "type", true
		case "role":
			return "role", true
		case "text":
			return "text", true
		case "name":
			return "name", true
		case "tool":
			return "tool", true
		case "user":
			return "user", true
		case "enum":
			return "enum", true
		case "args":
			return "args", true
		case "data":
			return "data", true
		case "$ref":
			return "$ref", true
		}
	case 5:
		switch string(b) {
		case "items":
			return "items", true
		case "tools":
			return "tools", true
		case "model":
			return "model", true
		case "input":
			return "input", true
		case "parts":
			return "parts", true
		case "array":
			return "array", true
		case "title":
			return "title", true
		case "$defs":
			return "$defs", true
		case "oneOf":
			return "oneOf", true
		case "anyOf":
			return "anyOf", true
		case "allOf":
			return "allOf", true
		}
	case 6:
		switch string(b) {
		case "string":
			return "string", true
		case "object":
			return "object", true
		case "system":
			return "system", true
		case "output":
			return "output", true
		case "number":
			return "number", true
		case "format":
			return "format", true
		case "strict":
			return "strict", true
		case "source":
			return "source", true
		}
	case 7:
		switch string(b) {
		case "content":
			return "content", true
		case "boolean":
			return "boolean", true
		case "integer":
			return "integer", true
		case "default":
			return "default", true
		case "call_id":
			return "call_id", true
		case "thought":
			return "thought", true
		case "message":
			return "message", true
		case "$schema":
			return "$schema", true
		case "$anchor":
			return "$anchor", true
		case "minimum":
			return "minimum", true
		case "maximum":
			return "maximum", true
		case "pattern":
			return "pattern", true
		}
	case 8:
		switch string(b) {
		case "function":
			return "function", true
		case "messages":
			return "messages", true
		case "required":
			return "required", true
		case "response":
			return "response", true
		case "contents":
			return "contents", true
		case "tool_use":
			return "tool_use", true
		case "examples":
			return "examples", true
		case "thinking":
			return "thinking", true
		case "readOnly":
			return "readOnly", true
		case "nullable":
			return "nullable", true
		case "minItems":
			return "minItems", true
		case "maxItems":
			return "maxItems", true
		case "$comment":
			return "$comment", true
		case "mcp_call":
			return "mcp_call", true
		}
	case 9:
		switch string(b) {
		case "assistant":
			return "assistant", true
		case "arguments":
			return "arguments", true
		case "developer":
			return "developer", true
		case "signature":
			return "signature", true
		case "reasoning":
			return "reasoning", true
		case "ephemeral":
			return "ephemeral", true
		case "writeOnly":
			return "writeOnly", true
		case "minLength":
			return "minLength", true
		case "maxLength":
			return "maxLength", true
		}
	case 10:
		switch string(b) {
		case "properties":
			return "properties", true
		case "parameters":
			return "parameters", true
		case "tool_calls":
			return "tool_calls", true
		case "input_text":
			return "input_text", true
		case "deprecated":
			return "deprecated", true
		case "shell_call":
			return "shell_call", true
		}
	case 11:
		switch string(b) {
		case "description":
			return "description", true
		case "tool_result":
			return "tool_result", true
		case "tool_use_id":
			return "tool_use_id", true
		case "output_text":
			return "output_text", true
		case "definitions":
			return "definitions", true
		case "uniqueItems":
			return "uniqueItems", true
		}
	case 12:
		switch string(b) {
		case "tool_call_id":
			return "tool_call_id", true
		case "input_schema":
			return "input_schema", true
		case "instructions":
			return "instructions", true
		case "functionCall":
			return "functionCall", true
		}
	case 13:
		switch string(b) {
		case "cache_control":
			return "cache_control", true
		case "function_call":
			return "function_call", true
		}
	case 14:
		if string(b) == "mcp_list_tools" {
			return "mcp_list_tools", true
		}
	case 16:
		switch string(b) {
		case "functionResponse":
			return "functionResponse", true
		case "thoughtSignature":
			return "thoughtSignature", true
		case "local_shell_call":
			return "local_shell_call", true
		case "apply_patch_call":
			return "apply_patch_call", true
		case "custom_tool_call":
			return "custom_tool_call", true
		}
	case 17:
		switch string(b) {
		case "systemInstruction":
			return "systemInstruction", true
		case "reasoning_content":
			return "reasoning_content", true
		case "encrypted_content":
			return "encrypted_content", true
		case "thought_signature":
			return "thought_signature", true
		case "shell_call_output":
			return "shell_call_output", true
		}
	case 20:
		switch string(b) {
		case "additionalProperties":
			return "additionalProperties", true
		case "function_call_output":
			return "function_call_output", true
		case "parametersJsonSchema":
			return "parametersJsonSchema", true
		case "functionDeclarations":
			return "functionDeclarations", true
		}
	case 23:
		switch string(b) {
		case "local_shell_call_output":
			return "local_shell_call_output", true
		case "apply_patch_call_output":
			return "apply_patch_call_output", true
		case "custom_tool_call_output":
			return "custom_tool_call_output", true
		}
	}
	return "", false
}

const (
	swarJSONLo        = 0x0101010101010101
	swarJSONHi        = 0x8080808080808080
	swarJSONQuote     = 0x2222222222222222
	swarJSONBackslash = 0x5c5c5c5c5c5c5c5c
	swarJSONCtrl      = 0x2020202020202020
)

func appendSanitizedUTF8(dst, src []byte) []byte {
	segStart := 0
	for i := 0; i < len(src); {
		if src[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRune(src[i:])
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

func (p *proxyJSONParser) parseStringAny() (any, error) {
	p.pos++ // skip opening '"'
	start := p.pos
	i := start
	raw := p.raw
	n := len(raw)
	hasHigh := false
	for i < n {
		var hiAcc uint64
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(raw[i:])
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			// Triggers on any byte < 0x20, '"', or '\\'; skips multibyte UTF-8 at 8 bytes/iter.
			mask := (((w - swarJSONCtrl) &^ w) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				off := bits.TrailingZeros64(mask) >> 3
				if off > 0 {
					hiAcc |= w & ((uint64(1) << (off * 8)) - 1)
				}
				i += off
				break
			}
			hiAcc |= w
			i += 8
		}
		if hiAcc&swarJSONHi != 0 {
			hasHigh = true
		}
		if i >= n {
			break
		}
		b := raw[i]
		if b == '"' {
			seg := raw[start:i]
			if hasHigh && !utf8.Valid(seg) {
				return p.parseStringSlow(start, start)
			}
			p.pos = i + 1
			if v, ok := internCommonJSONStringAny(seg); ok {
				return v, nil
			}
			return string(seg), nil
		}
		if b == '\\' {
			if hasHigh && !utf8.Valid(raw[start:i]) {
				return p.parseStringSlow(start, start)
			}
			return p.parseStringSlow(start, i)
		}
		if b < 0x20 {
			return nil, fmt.Errorf("invalid unescaped control byte 0x%02x in JSON string", b)
		}
		if b >= 0x80 {
			hasHigh = true
		}
		i++
	}
	return nil, fmt.Errorf("unterminated JSON string")
}

func (p *proxyJSONParser) parseString() (string, error) {
	p.pos++ // skip opening '"'
	start := p.pos
	i := start
	raw := p.raw
	n := len(raw)
	hasHigh := false
	for i < n {
		var hiAcc uint64
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(raw[i:])
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			// Triggers on any byte < 0x20, '"', or '\\'; skips multibyte UTF-8 at 8 bytes/iter.
			mask := (((w - swarJSONCtrl) &^ w) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				off := bits.TrailingZeros64(mask) >> 3
				if off > 0 {
					hiAcc |= w & ((uint64(1) << (off * 8)) - 1)
				}
				i += off
				break
			}
			hiAcc |= w
			i += 8
		}
		if hiAcc&swarJSONHi != 0 {
			hasHigh = true
		}
		if i >= n {
			break
		}
		b := raw[i]
		if b == '"' {
			seg := raw[start:i]
			if hasHigh && !utf8.Valid(seg) {
				return p.parseStringSlow(start, start)
			}
			p.pos = i + 1
			if s, ok := internCommonJSONString(seg); ok {
				return s, nil
			}
			return string(seg), nil
		}
		if b == '\\' {
			if hasHigh && !utf8.Valid(raw[start:i]) {
				return p.parseStringSlow(start, start)
			}
			return p.parseStringSlow(start, i)
		}
		if b < 0x20 {
			return "", fmt.Errorf("invalid unescaped control byte 0x%02x in JSON string", b)
		}
		if b >= 0x80 {
			hasHigh = true
		}
		i++
	}
	return "", fmt.Errorf("unterminated JSON string")
}

func findApproxJSONStringEnd(raw []byte, pos int) int {
	n := len(raw)
	for pos < n {
		rel := bytes.IndexByte(raw[pos:], '"')
		if rel < 0 {
			return n
		}
		idx := pos + rel
		// Fast path: unescaped closing quote (no preceding '\\').
		if idx == pos || raw[idx-1] != '\\' {
			return idx
		}
		// Fast path: single backslash before '"' (normal escaped '\"').
		if idx-1 == pos || raw[idx-2] != '\\' {
			pos = idx + 1
			continue
		}
		// General case: count consecutive backslashes immediately before '"'.
		// Because pos starts where raw[pos-1] != '\\', scanning back to pos
		// yields the exact run length (even => closing quote, odd => escaped).
		bs := 2
		for j := idx - 3; j >= pos && raw[j] == '\\'; j-- {
			bs++
		}
		if bs&1 == 0 {
			return idx
		}
		pos = idx + 1
	}
	return n
}

func (p *proxyJSONParser) parseStringSlow(start, i int) (string, error) {
	buf, err := p.parseStringSlowBytes(start, i)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

func (p *proxyJSONParser) parseStringSlowBytes(start, i int) ([]byte, error) {
	raw := p.raw
	n := len(raw)
	buf := p.buf[:0]
	if i-start > cap(buf) {
		estEnd := findApproxJSONStringEnd(raw, i)
		wantCap := estEnd - start
		if wantCap < i-start+64 {
			wantCap = i - start + 64
		}
		buf = make([]byte, 0, wantCap)
	}
	buf = append(buf, raw[start:i]...)
	preGrown := false
	for i < n {
		segStart := i
		var hiAcc uint64
		found := false
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(raw[i:])
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			mask := (((w - swarJSONCtrl) &^ w) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				off := bits.TrailingZeros64(mask) >> 3
				if off > 0 {
					hiAcc |= w & ((uint64(1) << (off * 8)) - 1)
				}
				i += off
				found = true
				break
			}
			hiAcc |= w
			i += 8
		}
		if !found {
			for i < n {
				b := raw[i]
				if b == '"' || b == '\\' || b < 0x20 {
					break
				}
				if b >= 0x80 {
					hiAcc |= swarJSONHi
				}
				i++
			}
		}
		if i > segStart {
			if !preGrown && len(buf)+(i-segStart) > cap(buf) {
				preGrown = true
				estEnd := findApproxJSONStringEnd(raw, i)
				wantCap := estEnd - start
				if wantCap < len(buf)+(i-segStart)+64 {
					wantCap = len(buf) + (i - segStart) + 64
				}
				if wantCap > cap(buf) {
					grown := make([]byte, len(buf), wantCap)
					copy(grown, buf)
					buf = grown
				}
			}
			seg := raw[segStart:i]
			if hiAcc&swarJSONHi == 0 || utf8.Valid(seg) {
				buf = append(buf, seg...)
			} else {
				buf = appendSanitizedUTF8(buf, seg)
			}
		}
		if i >= n {
			break
		}
		b := raw[i]
		if b == '"' {
			p.pos = i + 1
			p.buf = buf
			return buf, nil
		}
		if b < 0x20 {
			return nil, fmt.Errorf("invalid unescaped control byte 0x%02x in JSON string", b)
		}
		// b == '\\'
		i++
		if i >= n {
			return nil, fmt.Errorf("unterminated escape in JSON string")
		}
		switch raw[i] {
		case '"', '\\', '/':
			buf = append(buf, raw[i])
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
				return nil, fmt.Errorf("short \\u escape in JSON string")
			}
			u1, ok := parseHex4(raw[i : i+4])
			if !ok {
				return nil, fmt.Errorf("invalid \\u escape in JSON string")
			}
			i += 4
			if utf16.IsSurrogate(u1) {
				if u1 <= 0xDBFF && i+6 <= n && raw[i] == '\\' && raw[i+1] == 'u' {
					u2, ok2 := parseHex4(raw[i+2 : i+6])
					if !ok2 {
						return nil, fmt.Errorf("invalid \\u escape in JSON string")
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
			return nil, fmt.Errorf("invalid escape \\%c in JSON string", raw[i])
		}
	}
	return nil, fmt.Errorf("unterminated JSON string")
}

// parseStringBytes parses a JSON string at p.pos into a byte slice backed either by
// p.raw (when unescaped valid UTF-8) or p.buf (zero heap allocation when capacity suffices).
func (p *proxyJSONParser) parseStringBytes() ([]byte, error) {
	p.pos++ // skip opening '"'
	start := p.pos
	i := start
	raw := p.raw
	n := len(raw)
	hasHigh := false
	for i < n {
		var hiAcc uint64
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(raw[i:])
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			mask := (((w - swarJSONCtrl) &^ w) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				off := bits.TrailingZeros64(mask) >> 3
				if off > 0 {
					hiAcc |= w & ((uint64(1) << (off * 8)) - 1)
				}
				i += off
				break
			}
			hiAcc |= w
			i += 8
		}
		if hiAcc&swarJSONHi != 0 {
			hasHigh = true
		}
		if i >= n {
			break
		}
		b := raw[i]
		if b == '"' {
			seg := raw[start:i]
			if hasHigh && !utf8.Valid(seg) {
				return p.parseStringSlowBytes(start, start)
			}
			p.pos = i + 1
			return seg, nil
		}
		if b == '\\' {
			if hasHigh && !utf8.Valid(raw[start:i]) {
				return p.parseStringSlowBytes(start, start)
			}
			return p.parseStringSlowBytes(start, i)
		}
		if b < 0x20 {
			return nil, fmt.Errorf("invalid unescaped control byte 0x%02x in JSON string", b)
		}
		if b >= 0x80 {
			hasHigh = true
		}
		i++
	}
	return nil, fmt.Errorf("unterminated JSON string")
}

func (p *proxyJSONParser) scanNumberEnd() (int, error) {
	raw := p.raw
	n := len(raw)
	start := p.pos
	i := start
	if i < n && raw[i] == '-' {
		i++
	}
	if i >= n {
		return 0, fmt.Errorf("invalid JSON number at offset %d", start)
	}
	if raw[i] == '0' {
		i++
	} else if raw[i] >= '1' && raw[i] <= '9' {
		i++
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	} else {
		return 0, fmt.Errorf("invalid JSON number at offset %d", start)
	}
	if i < n && raw[i] == '.' {
		i++
		if i >= n || raw[i] < '0' || raw[i] > '9' {
			return 0, fmt.Errorf("invalid JSON number fraction at offset %d", start)
		}
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	}
	if i < n && (raw[i] == 'e' || raw[i] == 'E') {
		i++
		if i < n && (raw[i] == '+' || raw[i] == '-') {
			i++
		}
		if i >= n || raw[i] < '0' || raw[i] > '9' {
			return 0, fmt.Errorf("invalid JSON number exponent at offset %d", start)
		}
		for i < n && raw[i] >= '0' && raw[i] <= '9' {
			i++
		}
	}
	return i, nil
}

func (p *proxyJSONParser) parseNumberAny() (any, error) {
	start := p.pos
	end, err := p.scanNumberEnd()
	if err != nil {
		return nil, err
	}
	p.pos = end
	seg := p.raw[start:end]
	if v, ok := internCommonJSONNumberAny(seg); ok {
		return v, nil
	}
	return json.Number(string(seg)), nil
}

func (p *proxyJSONParser) parseNumber() (json.Number, error) {
	start := p.pos
	end, err := p.scanNumberEnd()
	if err != nil {
		return "", err
	}
	p.pos = end
	return json.Number(string(p.raw[start:end])), nil
}

func jsonObjectFieldMapHint(key string) int {
	switch key {
	case "parameters", "input_schema", "parametersJsonSchema":
		return 12
	case "properties", "$defs", "definitions":
		return 10
	default:
		return 0
	}
}

func (p *proxyJSONParser) parseObject() (map[string]any, error) {
	return p.parseObjectWithHint(0)
}

func (p *proxyJSONParser) parseObjectWithHint(hint int) (map[string]any, error) {
	p.pos++ // skip '{'
	p.depth++
	if p.depth > maxProxyJSONDepth {
		return nil, fmt.Errorf("exceeded max JSON nesting depth")
	}
	p.skipWS()
	if p.pos < len(p.raw) && p.raw[p.pos] == '}' {
		p.pos++
		p.depth--
		return make(map[string]any), nil
	}
	var m map[string]any
	if hint > 0 {
		m = make(map[string]any, hint)
	} else {
		m = make(map[string]any)
	}
	for {
		p.skipWS()
		if p.pos >= len(p.raw) || p.raw[p.pos] != '"' {
			return nil, fmt.Errorf("expected string key in JSON object at offset %d", p.pos)
		}
		key, err := p.parseString()
		if err != nil {
			return nil, err
		}
		p.skipWS()
		if p.pos >= len(p.raw) || p.raw[p.pos] != ':' {
			return nil, fmt.Errorf("expected ':' in JSON object at offset %d", p.pos)
		}
		p.pos++
		if p.skipNestedRawArgs && p.historyMode != historyModeNone && p.depth > 1 {
			switch key {
			case "args", "input", "inlineData", "inline_data", "fileData", "file_data", "executableCode", "executable_code", "codeExecutionResult", "code_execution_result", "summary":
				p.skipWS()
				if p.pos < len(p.raw) && (p.raw[p.pos] == '{' || p.raw[p.pos] == '[') {
					valStart := p.pos
					if valEnd, ok := skipJSONValueValidUTF8(p.raw, valStart); ok {
						p.pos = valEnd
						m[key] = json.RawMessage(p.raw[valStart:valEnd])
						goto afterObjField
					}
				}
			case "cache_control":
				p.skipWS()
				if p.pos < len(p.raw) && p.raw[p.pos] == '{' {
					valStart := p.pos
					if valEnd, ok := skipJSONValueValidUTF8(p.raw, valStart); ok {
						p.pos = valEnd
						m[key] = json.RawMessage(p.raw[valStart:valEnd])
						goto afterObjField
					}
				}
			case "source":
				if p.historyMode == historyModeMessages {
					p.skipWS()
					if p.pos < len(p.raw) && p.raw[p.pos] == '{' {
						valStart := p.pos
						if valEnd, ok := skipJSONValueValidUTF8(p.raw, valStart); ok {
							p.pos = valEnd
							m[key] = json.RawMessage(p.raw[valStart:valEnd])
							goto afterObjField
						}
					}
				}
			case "signature", "encrypted_content", "reasoning_content":
				if p.historyMode == historyModeMessages {
					p.skipWS()
					if p.pos < len(p.raw) && p.raw[p.pos] == '"' {
						valStart := p.pos
						if valEnd, ok := scanJSONStringEndValidUTF8(p.raw, valStart); ok {
							p.pos = valEnd
							m[key] = json.RawMessage(p.raw[valStart:valEnd])
							goto afterObjField
						}
					}
				}
			case "reasoning":
				if p.historyMode == historyModeMessages {
					p.skipWS()
					if p.pos < len(p.raw) && (p.raw[p.pos] == '"' || p.raw[p.pos] == '{' || p.raw[p.pos] == '[') {
						valStart := p.pos
						if valEnd, ok := skipJSONValueValidUTF8(p.raw, valStart); ok {
							p.pos = valEnd
							m[key] = json.RawMessage(p.raw[valStart:valEnd])
							goto afterObjField
						}
					}
				}
			case "data":
				if p.historyMode == historyModeMessages && m["type"] == "redacted_thinking" {
					p.skipWS()
					if p.pos < len(p.raw) && p.raw[p.pos] == '"' {
						valStart := p.pos
						if valEnd, ok := scanJSONStringEndValidUTF8(p.raw, valStart); ok {
							p.pos = valEnd
							m[key] = json.RawMessage(p.raw[valStart:valEnd])
							goto afterObjField
						}
					}
				}
			}
		}
		{
			prevHistoryMode := p.historyMode
			if key == "tools" && prevHistoryMode != historyModeNone {
				// Decode nested tool lists (e.g. OpenAI Responses mcp_list_tools["tools"])
				// identically to top-level payload["tools"] so schema fields named "input",
				// "source", "args", etc. decode as full maps rather than opaque json.RawMessage.
				p.historyMode = historyModeNone
			}
			var val any
			var err error
			if hint := jsonObjectFieldMapHint(key); hint > 0 {
				p.skipWS()
				if p.pos < len(p.raw) && p.raw[p.pos] == '{' {
					val, err = p.parseObjectWithHint(hint)
				} else {
					val, err = p.parseValue()
				}
			} else {
				val, err = p.parseValue()
			}
			p.historyMode = prevHistoryMode
			if err != nil {
				return nil, err
			}
			m[key] = val
		}
	afterObjField:
		p.skipWS()
		if p.pos >= len(p.raw) {
			return nil, fmt.Errorf("unexpected end of JSON object")
		}
		switch p.raw[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			p.depth--
			return m, nil
		default:
			return nil, fmt.Errorf("expected ',' or '}' in JSON object at offset %d", p.pos)
		}
	}
}

func (p *proxyJSONParser) parseArrayAny() (any, error) {
	p.pos++ // skip '['
	p.depth++
	if p.depth > maxProxyJSONDepth {
		return nil, fmt.Errorf("exceeded max JSON nesting depth")
	}
	p.skipWS()
	if p.pos < len(p.raw) && p.raw[p.pos] == ']' {
		p.pos++
		p.depth--
		return anyEmptyJSONArray, nil
	}
	arr := make([]any, 0, 4)
	for {
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
		p.skipWS()
		if p.pos >= len(p.raw) {
			return nil, fmt.Errorf("unexpected end of JSON array")
		}
		switch p.raw[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			p.depth--
			return arr, nil
		default:
			return nil, fmt.Errorf("expected ',' or ']' in JSON array at offset %d", p.pos)
		}
	}
}

func (p *proxyJSONParser) parseValue() (any, error) {
	p.skipWS()
	if p.pos >= len(p.raw) {
		return nil, fmt.Errorf("unexpected end of JSON input")
	}
	switch p.raw[p.pos] {
	case '{':
		return p.parseObject()
	case '[':
		return p.parseArrayAny()
	case '"':
		return p.parseStringAny()
	case 't':
		if p.pos+4 <= len(p.raw) && string(p.raw[p.pos:p.pos+4]) == "true" {
			p.pos += 4
			return true, nil
		}
		return nil, fmt.Errorf("invalid JSON literal at offset %d", p.pos)
	case 'f':
		if p.pos+5 <= len(p.raw) && string(p.raw[p.pos:p.pos+5]) == "false" {
			p.pos += 5
			return false, nil
		}
		return nil, fmt.Errorf("invalid JSON literal at offset %d", p.pos)
	case 'n':
		if p.pos+4 <= len(p.raw) && string(p.raw[p.pos:p.pos+4]) == "null" {
			p.pos += 4
			return nil, nil
		}
		return nil, fmt.Errorf("invalid JSON literal at offset %d", p.pos)
	default:
		if p.raw[p.pos] == '-' || (p.raw[p.pos] >= '0' && p.raw[p.pos] <= '9') {
			return p.parseNumberAny()
		}
		return nil, fmt.Errorf("unexpected character %q at offset %d", p.raw[p.pos], p.pos)
	}
}

type toolsFastDecodeResult struct {
	hasSpan   bool
	spanStart int
	spanEnd   int
	hash      [32]byte
	skipped   bool
	meta      *toolWarmDecodeMeta
}

var errDuplicateToolsFastFallback = errors.New("duplicate top-level tools key")

func (p *proxyJSONParser) parseTopLevelObjectWithToolsFastPath(query *toolWarmDecodeKey) (map[string]any, toolsFastDecodeResult, error) {
	p.pos++ // skip '{'
	p.depth++
	if p.depth > maxProxyJSONDepth {
		return nil, toolsFastDecodeResult{}, fmt.Errorf("exceeded max JSON nesting depth")
	}
	p.skipWS()
	var res toolsFastDecodeResult
	if p.pos < len(p.raw) && p.raw[p.pos] == '}' {
		p.pos++
		p.depth--
		return make(map[string]any), res, nil
	}
	m := make(map[string]any, 8)
	seenTools := false
	for {
		p.skipWS()
		if p.pos >= len(p.raw) || p.raw[p.pos] != '"' {
			return nil, toolsFastDecodeResult{}, fmt.Errorf("expected string key in JSON object at offset %d", p.pos)
		}
		key, err := p.parseString()
		if err != nil {
			return nil, toolsFastDecodeResult{}, err
		}
		p.skipWS()
		if p.pos >= len(p.raw) || p.raw[p.pos] != ':' {
			return nil, toolsFastDecodeResult{}, fmt.Errorf("expected ':' in JSON object at offset %d", p.pos)
		}
		p.pos++
		if key == "tools" {
			if seenTools {
				return nil, toolsFastDecodeResult{}, errDuplicateToolsFastFallback
			}
			seenTools = true
			p.skipWS()
			if p.pos < len(p.raw) && p.raw[p.pos] == '[' {
				valStart := p.pos
				if valEnd, ok := skipJSONValueValidUTF8(p.raw, valStart); ok {
					res.hasSpan = true
					res.spanStart = valStart
					res.spanEnd = valEnd
					if valEnd-valStart <= maxToolSchemaArtifactRawBytes {
						res.hash = sha256.Sum256(p.raw[valStart:valEnd])
						if query != nil {
							lookupKey := *query
							lookupKey.toolsHash = res.hash
							if meta, hit := lookupWarmToolsDecodeMeta(lookupKey); hit {
								p.pos = valEnd
								res.skipped = true
								res.meta = meta
								goto afterField
							}
						}
					}
				}
			}
		}
		{
			if p.skipNestedRawArgs {
				switch key {
				case "messages", "input":
					p.historyMode = historyModeMessages
				case "contents":
					p.historyMode = historyModeGemini
				}
			}
			val, err := p.parseValue()
			p.historyMode = historyModeNone
			if err != nil {
				return nil, toolsFastDecodeResult{}, err
			}
			m[key] = val
		}
	afterField:
		p.skipWS()
		if p.pos >= len(p.raw) {
			return nil, toolsFastDecodeResult{}, fmt.Errorf("unexpected end of JSON object")
		}
		switch p.raw[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			p.depth--
			return m, res, nil
		default:
			return nil, toolsFastDecodeResult{}, fmt.Errorf("expected ',' or '}' in JSON object at offset %d", p.pos)
		}
	}
}

func decodeProxyJSONValue(raw []byte) (any, error) {
	bufPtr := proxyJSONParserBufPool.Get().(*[]byte)
	p := proxyJSONParser{raw: raw, buf: (*bufPtr)[:0]}
	defer func() {
		if cap(p.buf) <= maxPooledJSONParserBufCap {
			*bufPtr = p.buf[:0]
			proxyJSONParserBufPool.Put(bufPtr)
		}
	}()
	val, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos != len(raw) {
		return nil, fmt.Errorf("unexpected trailing JSON data")
	}
	return val, nil
}

func decodeProxyPayloadWithToolsFastPath(raw []byte, query *toolWarmDecodeKey) (map[string]any, toolsFastDecodeResult, error) {
	bufPtr := proxyJSONParserBufPool.Get().(*[]byte)
	p := proxyJSONParser{raw: raw, buf: (*bufPtr)[:0], skipNestedRawArgs: true}
	defer func() {
		if cap(p.buf) <= maxPooledJSONParserBufCap {
			*bufPtr = p.buf[:0]
			proxyJSONParserBufPool.Put(bufPtr)
		}
	}()
	p.skipWS()
	if p.pos >= len(raw) {
		return nil, toolsFastDecodeResult{}, io.EOF
	}
	if raw[p.pos] != '{' {
		return nil, toolsFastDecodeResult{}, fmt.Errorf("request must be a JSON object")
	}
	payload, res, err := p.parseTopLevelObjectWithToolsFastPath(query)
	if err != nil {
		if errors.Is(err, errDuplicateToolsFastFallback) {
			fallbackPayload, fbErr := decodeProxyPayload(raw)
			return fallbackPayload, toolsFastDecodeResult{}, fbErr
		}
		return nil, toolsFastDecodeResult{}, err
	}
	p.skipWS()
	if p.pos != len(raw) {
		return nil, toolsFastDecodeResult{}, fmt.Errorf("request must contain exactly one JSON object")
	}
	return payload, res, nil
}

// Keep every JSON number's original spelling. Passing unrelated fields such as
// tool enum values or integer IDs through float64 can silently change them.
func decodeProxyPayload(raw []byte) (map[string]any, error) {
	bufPtr := proxyJSONParserBufPool.Get().(*[]byte)
	p := proxyJSONParser{raw: raw, buf: (*bufPtr)[:0]}
	defer func() {
		if cap(p.buf) <= maxPooledJSONParserBufCap {
			*bufPtr = p.buf[:0]
			proxyJSONParserBufPool.Put(bufPtr)
		}
	}()
	p.skipWS()
	if p.pos >= len(raw) {
		return nil, io.EOF
	}
	if raw[p.pos] != '{' {
		return nil, fmt.Errorf("request must be a JSON object")
	}
	payload, err := p.parseObjectWithHint(8)
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos != len(raw) {
		return nil, fmt.Errorf("request must contain exactly one JSON object")
	}
	return payload, nil
}

const proxyJSONHexDigits = "0123456789abcdef"

type proxyJSONWriter struct {
	dst      []byte
	keyStack *[]string
}

func (w *proxyJSONWriter) release() {
	if w.keyStack != nil {
		s := *w.keyStack
		clear(s)
		if cap(s) <= 4096 {
			*w.keyStack = s[:0]
			proxyJSONKeyStackPool.Put(w.keyStack)
		}
		w.keyStack = nil
	}
}

func appendProxyJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	n := len(s)
	for i := 0; i < n; {
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(unsafe.Slice(unsafe.StringData(s[i:]), 8))
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			mask := (w | (w - swarJSONCtrl) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				i += bits.TrailingZeros64(mask) >> 3
				break
			}
			i += 8
		}
		if i >= n {
			break
		}
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', proxyJSONHexDigits[b>>4], proxyJSONHexDigits[b&0x0f])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, 0xef, 0xbf, 0xbd)
			i++
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			if r == '\u2028' {
				dst = append(dst, `\u2028`...)
			} else {
				dst = append(dst, `\u2029`...)
			}
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < n {
		dst = append(dst, s[start:]...)
	}
	dst = append(dst, '"')
	return dst
}

func appendProxyJSONFloat(dst []byte, f float64, bitSize int) ([]byte, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return dst, fmt.Errorf("json: unsupported value: %v", f)
	}
	abs := math.Abs(f)
	fmtByte := byte('f')
	if abs != 0 {
		if bitSize == 64 && (abs < 1e-6 || abs >= 1e21) || bitSize == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			fmtByte = 'e'
		}
	}
	dst = strconv.AppendFloat(dst, f, fmtByte, -1, bitSize)
	if fmtByte == 'e' {
		n := len(dst)
		if n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst, nil
}

func (w *proxyJSONWriter) writeFallback(v any) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	b := tmp.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	w.dst = append(w.dst, b...)
	return nil
}

func (w *proxyJSONWriter) writeValue(v any, depth int) error {
	if depth > maxProxyJSONDepth {
		return fmt.Errorf("exceeded max JSON nesting depth")
	}
	switch val := v.(type) {
	case nil:
		w.dst = append(w.dst, "null"...)
		return nil
	case string:
		w.dst = appendProxyJSONString(w.dst, val)
		return nil
	case bool:
		if val {
			w.dst = append(w.dst, "true"...)
		} else {
			w.dst = append(w.dst, "false"...)
		}
		return nil
	case json.Number:
		if val == "" {
			w.dst = append(w.dst, '0')
			return nil
		}
		raw := unsafe.Slice(unsafe.StringData(string(val)), len(val))
		if end, ok := skipJSONNumber(raw, 0); ok && end == len(raw) {
			w.dst = append(w.dst, val...)
			return nil
		}
		return w.writeFallback(val)
	case float64:
		var err error
		w.dst, err = appendProxyJSONFloat(w.dst, val, 64)
		return err
	case float32:
		var err error
		w.dst, err = appendProxyJSONFloat(w.dst, float64(val), 32)
		return err
	case int:
		w.dst = strconv.AppendInt(w.dst, int64(val), 10)
		return nil
	case int64:
		w.dst = strconv.AppendInt(w.dst, val, 10)
		return nil
	case int32:
		w.dst = strconv.AppendInt(w.dst, int64(val), 10)
		return nil
	case uint:
		w.dst = strconv.AppendUint(w.dst, uint64(val), 10)
		return nil
	case uint64:
		w.dst = strconv.AppendUint(w.dst, val, 10)
		return nil
	case uint32:
		w.dst = strconv.AppendUint(w.dst, uint64(val), 10)
		return nil
	case json.RawMessage:
		if val == nil {
			w.dst = append(w.dst, "null"...)
			return nil
		}
		if len(val) == 0 {
			return w.writeFallback(val)
		}
		start := skipJSONWhitespace(val, 0)
		if end, ok := skipJSONValueValidUTF8(val, start); ok && skipJSONWhitespace(val, end) == len(val) {
			w.dst = append(w.dst, val[start:end]...)
			return nil
		}
		return w.writeFallback(val)
	case []any:
		if val == nil {
			w.dst = append(w.dst, "null"...)
			return nil
		}
		if len(val) == 0 {
			w.dst = append(w.dst, '[', ']')
			return nil
		}
		w.dst = append(w.dst, '[')
		for i, elem := range val {
			if i > 0 {
				w.dst = append(w.dst, ',')
			}
			if err := w.writeValue(elem, depth+1); err != nil {
				return err
			}
		}
		w.dst = append(w.dst, ']')
		return nil
	case []string:
		if val == nil {
			w.dst = append(w.dst, "null"...)
			return nil
		}
		if len(val) == 0 {
			w.dst = append(w.dst, '[', ']')
			return nil
		}
		w.dst = append(w.dst, '[')
		for i, s := range val {
			if i > 0 {
				w.dst = append(w.dst, ',')
			}
			w.dst = appendProxyJSONString(w.dst, s)
		}
		w.dst = append(w.dst, ']')
		return nil
	case map[string]any:
		if val == nil {
			w.dst = append(w.dst, "null"...)
			return nil
		}
		n := len(val)
		if n == 0 {
			w.dst = append(w.dst, '{', '}')
			return nil
		}
		if n == 1 {
			w.dst = append(w.dst, '{')
			for k, elem := range val {
				w.dst = appendProxyJSONString(w.dst, k)
				w.dst = append(w.dst, ':')
				if err := w.writeValue(elem, depth+1); err != nil {
					return err
				}
			}
			w.dst = append(w.dst, '}')
			return nil
		}
		if n <= 8 {
			var small [8]string
			idx := 0
			for k := range val {
				small[idx] = k
				idx++
			}
			for i := 1; i < idx; i++ {
				key := small[i]
				j := i - 1
				for j >= 0 && small[j] > key {
					small[j+1] = small[j]
					j--
				}
				small[j+1] = key
			}
			w.dst = append(w.dst, '{')
			for i := 0; i < idx; i++ {
				if i > 0 {
					w.dst = append(w.dst, ',')
				}
				k := small[i]
				w.dst = appendProxyJSONString(w.dst, k)
				w.dst = append(w.dst, ':')
				if err := w.writeValue(val[k], depth+1); err != nil {
					return err
				}
			}
			w.dst = append(w.dst, '}')
			return nil
		}
		if w.keyStack == nil {
			w.keyStack = proxyJSONKeyStackPool.Get().(*[]string)
			*w.keyStack = (*w.keyStack)[:0]
		}
		keys := *w.keyStack
		base := len(keys)
		for k := range val {
			keys = append(keys, k)
		}
		*w.keyStack = keys
		end := len(keys)
		slices.Sort(keys[base:end])
		w.dst = append(w.dst, '{')
		for i := base; i < end; i++ {
			if i > base {
				w.dst = append(w.dst, ',')
			}
			k := (*w.keyStack)[i]
			w.dst = appendProxyJSONString(w.dst, k)
			w.dst = append(w.dst, ':')
			if err := w.writeValue(val[k], depth+1); err != nil {
				cur := *w.keyStack
				clear(cur[base:])
				*w.keyStack = cur[:base]
				return err
			}
		}
		w.dst = append(w.dst, '}')
		cur := *w.keyStack
		clear(cur[base:])
		*w.keyStack = cur[:base]
		return nil
	case map[string]string:
		if val == nil {
			w.dst = append(w.dst, "null"...)
			return nil
		}
		n := len(val)
		if n == 0 {
			w.dst = append(w.dst, '{', '}')
			return nil
		}
		if n == 1 {
			w.dst = append(w.dst, '{')
			for k, s := range val {
				w.dst = appendProxyJSONString(w.dst, k)
				w.dst = append(w.dst, ':')
				w.dst = appendProxyJSONString(w.dst, s)
			}
			w.dst = append(w.dst, '}')
			return nil
		}
		if w.keyStack == nil {
			w.keyStack = proxyJSONKeyStackPool.Get().(*[]string)
			*w.keyStack = (*w.keyStack)[:0]
		}
		keys := *w.keyStack
		base := len(keys)
		for k := range val {
			keys = append(keys, k)
		}
		*w.keyStack = keys
		end := len(keys)
		slices.Sort(keys[base:end])
		w.dst = append(w.dst, '{')
		for i := base; i < end; i++ {
			if i > base {
				w.dst = append(w.dst, ',')
			}
			k := (*w.keyStack)[i]
			w.dst = appendProxyJSONString(w.dst, k)
			w.dst = append(w.dst, ':')
			w.dst = appendProxyJSONString(w.dst, val[k])
		}
		w.dst = append(w.dst, '}')
		cur := *w.keyStack
		clear(cur[base:])
		*w.keyStack = cur[:base]
		return nil
	default:
		return w.writeFallback(v)
	}
}

func marshalProxyValueToPooledBuf(v any) (*bytes.Buffer, []byte, error) {
	buf := proxyJSONMarshalBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	w := proxyJSONWriter{dst: buf.AvailableBuffer()}
	err := w.writeValue(v, 0)
	w.release()
	if err != nil {
		releaseProxyMarshalBuf(buf)
		return nil, nil, err
	}
	if len(w.dst) > maxPooledProxyMarshalBufCap {
		releaseProxyMarshalBuf(buf)
		return nil, w.dst, nil
	}
	_, _ = buf.Write(w.dst)
	return buf, buf.Bytes(), nil
}

func releaseProxyMarshalBuf(buf *bytes.Buffer) {
	if buf != nil && buf.Cap() <= maxPooledProxyMarshalBufCap {
		buf.Reset()
		proxyJSONMarshalBufPool.Put(buf)
	}
}

// proxyJSONStringEncodedLen computes the exact byte length that appendProxyJSONString
// writes for s, allowing exact output sizing without intermediate slice allocations.
func proxyJSONStringEncodedLen(s string) int {
	n := len(s)
	extra := 2 // opening and closing quotes
	for i := 0; i < n; {
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(unsafe.Slice(unsafe.StringData(s[i:]), 8))
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			mask := (w | (w - swarJSONCtrl) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				i += bits.TrailingZeros64(mask) >> 3
				break
			}
			i += 8
		}
		if i >= n {
			break
		}
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				i++
				continue
			}
			switch b {
			case '\\', '"', '\b', '\f', '\n', '\r', '\t':
				extra++
			default:
				extra += 5 // \u00XX replaces 1 byte with 6 bytes
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			extra += 2 // 1 invalid byte -> 3-byte U+FFFD
			i++
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			extra += 3 // 3 UTF-8 bytes -> 6-byte \u2028 / \u2029
		}
		i += size
	}
	return n + extra
}

// marshalProxyValue disables Go's default HTML escaping so `<`, `>`, `&` in
// code blocks, tool outputs, tool schemas and prompts stay untouched in JSON.
func marshalProxyValue(v any) ([]byte, error) {
	if s, ok := v.(string); ok {
		return appendProxyJSONString(make([]byte, 0, proxyJSONStringEncodedLen(s)), s), nil
	}
	buf, b, err := marshalProxyValueToPooledBuf(v)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(b))
	copy(out, b)
	releaseProxyMarshalBuf(buf)
	return out, nil
}

// marshalProxyPayload disables Go's default HTML escaping so `<`, `>`, `&` in
// code blocks, tool outputs and user prompts stay untouched in forwarded JSON.
func marshalProxyPayload(payload map[string]any) ([]byte, error) {
	return marshalProxyValue(payload)
}

func resolveProxyDialect(r *http.Request) (Dialect, []string, error) {
	name := strings.TrimSpace(r.Header.Get("X-Babel-Dialect"))
	if name == "" {
		name = strings.TrimSpace(r.Header.Get("X-Babel-Mode"))
	}
	mode, err := normalizeDialectMode(name)
	if err != nil {
		return Dialect{}, nil, err
	}
	var domains []string
	if vals := r.Header.Values("X-Babel-Domains"); len(vals) > 0 {
		selected := strings.TrimSpace(vals[0])
		if selected != "" && !strings.EqualFold(selected, "off") && !strings.EqualFold(selected, "none") {
			domains = strings.Split(selected, ",")
		}
	} else {
		domains = snapshotProxyPolicy().DefaultDomains
	}
	filteredDomains, hasAuto := filterAndHasAutoDomainNames(domains)
	// Validate configuration before forwarding, even when every message is short.
	// Resolve legacy code-audit's default before canonicalizing to mixed. Later
	// block compilation receives explicit domain names, so the default survives.
	packs, err := resolveDomainPacks(mode, filteredDomains)
	if err != nil {
		return Dialect{}, nil, err
	}
	domains = nil
	for _, pack := range packs {
		domains = append(domains, pack.Name)
	}
	if hasAuto {
		domains = append(domains, "auto")
	}
	dialect, err := composeDialect(defaultDialectName, filteredDomains, "")
	if err != nil {
		return Dialect{}, nil, err
	}
	return dialect, domains, nil
}

func translateMessageBlock(protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string) (string, string, int, int) {
	return translateMessageBlockContext(context.Background(), protocol, role, text, p, dialect, reqKeywords, domains)
}

func translateMessageBlockContext(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string) (string, string, int, int) {
	return translateMessageBlockWithConfig(ctx, protocol, role, text, p, dialect, reqKeywords, domains, nil)
}

func translateMessageBlockWithConfig(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config) (string, string, int, int) {
	return translateMessageBlockWithOptions(ctx, protocol, role, text, p, dialect, reqKeywords, domains, preloadedCfg, false)
}

func formatLocalFastRatio(origTok, compTok int, encoding string) (string, string, string) {
	enc := normalizeTokenEncoding(encoding)
	kind := "estimated"
	label := "估算"
	if enc != "estimate" {
		kind = "exact"
		label = "所选编码精确计数: " + enc
	}
	percent := 0.0
	if origTok > 0 {
		percent = (1.0 - float64(compTok)/float64(origTok)) * 100
	}
	return fmt.Sprintf("文本 Token（%s）%d→%d (减少%.1f%%)", label, origTok, compTok, percent), kind, enc
}

func tryProxyLocalFastCompress(protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, reasonWhenWarm, reasonDryRun string, dryRun bool) (string, string, int, bool) {
	return tryProxyLocalFastCompressWithPrecomputed(
		protocol, role, text, p, dialect, domains, activeKeywords,
		reasonWhenWarm, reasonDryRun, dryRun,
		0, false, nil, 0, nil,
	)
}

func tryProxyLocalFastCompressWithArtifact(art *contextArtifact, protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, reasonWhenWarm, reasonDryRun string, dryRun bool, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (string, string, int, bool) {
	startedAt := time.Now()
	var (
		localComp string
		origTok   int
		compTok   int
		changed   bool
	)
	if art != nil && len(activeKeywords) == 0 {
		localComp, origTok, compTok, changed = art.localCompressNoKeywords(
			text, p.TokenEncoding, preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
		)
	} else {
		localComp, origTok, compTok, changed = localCompressDeterministicWithPrecomputed(
			text, p.TokenEncoding, activeKeywords,
			preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
		)
	}
	return finalizeProxyLocalFastCompress(startedAt, protocol, role, text, p, dialect, domains, reasonWhenWarm, reasonDryRun, dryRun, localComp, origTok, compTok, changed)
}

func tryProxyLocalFastCompressWithPrecomputed(protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, reasonWhenWarm, reasonDryRun string, dryRun bool, preOrigTok int, hasPrecomputed bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (string, string, int, bool) {
	startedAt := time.Now()
	localComp, origTok, compTok, changed := localCompressDeterministicWithPrecomputed(
		text, p.TokenEncoding, activeKeywords,
		preOrigTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
	)
	return finalizeProxyLocalFastCompress(startedAt, protocol, role, text, p, dialect, domains, reasonWhenWarm, reasonDryRun, dryRun, localComp, origTok, compTok, changed)
}

func finalizeProxyLocalFastCompress(startedAt time.Time, protocol, role, text string, p Profile, dialect Dialect, domains []string, reasonWhenWarm, reasonDryRun string, dryRun bool, localComp string, origTok, compTok int, changed bool) (string, string, int, bool) {
	if !changed || strings.TrimSpace(localComp) == "" || (origTok > 0 && compTok >= origTok) {
		return "", "", 0, false
	}
	ratio, kind, enc := formatLocalFastRatio(origTok, compTok, p.TokenEncoding)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "local_fast"
	reason := reasonWhenWarm
	if dryRun {
		decision = "dry_run_would_adopt"
		reason = reasonDryRun
	}
	proxyMetrics.localFastTotal.Add(1)
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: localComp,
		Decision:            decision,
		Reason:              reason,
		Ratio:               ratio,
		MeasurementKind:     kind,
		MeasurementEncoding: enc,
		ValidationMethod:    "local_fast",
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            "local_fast",
	})
	return localComp, logID, compTok, true
}

type toolResultMemoEntry struct {
	compiled  string
	origTok   int
	compTok   int
	changed   bool
	distilled bool
}

const (
	toolResultMemoCapacity         = 512
	toolResultMemoTTL              = 30 * time.Minute
	toolResultMemoMaxCompiledBytes = 64 * 1024
)

func summarizeDistillOmissions(out string) string {
	var parts []string
	if strings.Contains(out, "_babel_omitted_items") {
		parts = append(parts, "已折叠大型数组中间重复项")
	}
	if strings.Contains(out, "[omitted ") {
		parts = append(parts, "已折叠长文本/代码中间行")
	}
	if strings.Contains(out, "chars omitted]") {
		parts = append(parts, "已截断超长列表项文本")
	}
	if len(parts) == 0 {
		return "已保留首尾、诊断异常与结构签名"
	}
	return strings.Join(parts, "、")
}

type toolResultMemoKey struct {
	sum    [32]byte
	kwHash [32]byte
	enc    uint8
	mode   uint8
}

var (
	toolResultMemoMu        sync.Mutex
	toolResultMemoCache     = newTTLLRU[toolResultMemoKey, toolResultMemoEntry](toolResultMemoCapacity)
	toolResultDedupLogCache = newTTLLRU[string, struct{}](toolResultMemoCapacity)
)

func resetToolResultMemoCache() {
	toolResultMemoMu.Lock()
	toolResultMemoCache.Reset()
	toolResultDedupLogCache.Reset()
	toolResultMemoMu.Unlock()
	resetToolSchemaArtifactCache()
	resetContextArtifactCache()
	resetVerifiedAdoptionCache()
	resetMCPMonotonicSessionCache()
}

func makeToolResultMemoCacheKey(encoding, distillMode string, keywords []string, text string) toolResultMemoKey {
	normEnc := normalizeTokenEncoding(encoding)
	var encID uint8
	switch normEnc {
	case "cl100k_base":
		encID = 1
	case "o200k_base":
		encID = 2
	}
	var modeID uint8
	customMode := false
	switch distillMode {
	case "":
		modeID = 0
	case "epoch":
		modeID = 'e'
	case "aggressive":
		modeID = 'a'
	default:
		customMode = true
	}
	key := toolResultMemoKey{
		sum:  maphash128KeyBytes(text),
		enc:  encID,
		mode: modeID,
	}
	if customMode || len(keywords) > 0 || encID == 0 && normEnc != "estimate" {
		h := sha256.New()
		var sep [1]byte
		_, _ = io.WriteString(h, normEnc)
		_, _ = h.Write(sep[:])
		_, _ = io.WriteString(h, distillMode)
		_, _ = h.Write(sep[:])
		for _, kw := range keywords {
			_, _ = io.WriteString(h, kw)
			_, _ = h.Write(sep[:])
		}
		h.Sum(key.kwHash[:0])
	}
	return key
}

func makeToolResultMemoKey(encoding, distillMode string, keywords []string, text string) string {
	h := sha256.New()
	var buf [1024]byte
	writeStr := func(s string) {
		for off := 0; off < len(s); {
			n := copy(buf[:], s[off:])
			_, _ = h.Write(buf[:n])
			off += n
		}
	}
	writeSep := func() {
		buf[0] = 0
		_, _ = h.Write(buf[:1])
	}
	writeStr(normalizeTokenEncoding(encoding))
	writeSep()
	writeStr(distillMode)
	writeSep()
	for _, kw := range keywords {
		writeStr(kw)
		writeSep()
	}
	writeStr(text)
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}

func translateToolResultBlock(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, dryRun bool) (string, string, int, int, bool) {
	comp, id, oTok, cTok, compacted, _ := translateToolResultBlockWithMode(ctx, protocol, role, text, p, dialect, domains, activeKeywords, "", dryRun)
	return comp, id, oTok, cTok, compacted
}

func translateToolResultBlockWithMode(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, distillMode string, dryRun bool) (string, string, int, int, bool, bool) {
	if ctx != nil && ctx.Err() != nil {
		return text, "", 0, 0, false, false
	}
	startedAt := time.Now()
	memoKey := makeToolResultMemoCacheKey(p.TokenEncoding, distillMode, activeKeywords, text)
	toolResultMemoMu.Lock()
	memo, memoHit := toolResultMemoCache.Get(memoKey)
	toolResultMemoMu.Unlock()

	var (
		localComp string
		origTok   int
		compTok   int
		changed   bool
		distilled bool
	)
	if memoHit {
		if memo.changed {
			localComp = memo.compiled
		} else {
			localComp = text
		}
		origTok, compTok, changed, distilled = memo.origTok, memo.compTok, memo.changed, memo.distilled
	} else {
		if distillMode == "epoch" || distillMode == "aggressive" {
			localComp, origTok, compTok, distilled = distillToolResultDeterministic(text, p.TokenEncoding, distillMode)
			changed = distilled
		}
		if !changed {
			localComp, origTok, compTok, changed = localCompressToolResult(text, p.TokenEncoding, activeKeywords)
		}
		if !changed || strings.TrimSpace(localComp) == "" || compTok >= origTok {
			if origTok <= 0 {
				origTok = countProxyTokensContext(ctx, text, p.TokenEncoding)
			}
			toolResultMemoMu.Lock()
			toolResultMemoCache.Put(memoKey, toolResultMemoEntry{
				origTok: origTok,
				compTok: origTok,
				changed: false,
			}, toolResultMemoTTL)
			toolResultMemoMu.Unlock()
		} else if len(localComp) <= toolResultMemoMaxCompiledBytes {
			toolResultMemoMu.Lock()
			toolResultMemoCache.Put(memoKey, toolResultMemoEntry{
				compiled:  localComp,
				origTok:   origTok,
				compTok:   compTok,
				changed:   true,
				distilled: distilled,
			}, toolResultMemoTTL)
			toolResultMemoMu.Unlock()
		}
	}

	if !changed || strings.TrimSpace(localComp) == "" || compTok >= origTok {
		recordRequestLocalCompressObservation(ctx, time.Since(startedAt), "tool_result", 0, false, 0)
		if origTok <= 0 {
			origTok = countProxyTokensContext(ctx, text, p.TokenEncoding)
		}
		return text, "", origTok, origTok, false, false
	}
	toolMethod := "local_tool_result"
	guardMethod := "local_guards"
	if distilled {
		toolMethod = "tool_result_distill"
		guardMethod = "local_distill"
	}
	if memoHit {
		// R4-P2-07: memoized tool-result compaction reuses prior guard validation instead of claiming fresh guard execution.
		recordRequestLocalCompressObservationWithGuard(ctx, time.Since(startedAt), toolMethod, origTok-compTok, "", 0)
		recordRequestValidationReused(ctx, guardMethod)
	} else {
		recordRequestLocalCompressObservationWithGuard(ctx, time.Since(startedAt), toolMethod, origTok-compTok, guardMethod, 0)
	}
	compacted := !dryRun
	proxyMetrics.localFastTotal.Add(1)
	// Repeated historical tool outputs already compacted and logged on an earlier
	// turn reuse the memoized result in <1ms without re-flooding proxyLogs.
	if memoHit {
		return localComp, "", origTok, compTok, compacted, distilled && !dryRun
	}
	ratio, kind, enc := formatLocalFastRatio(origTok, compTok, p.TokenEncoding)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "local_fast"
	strategy := "local_tool_result"
	validationMethod := "local_fast"
	reason := "历史工具输出本地无损瘦身（<1ms），跳过模型往返"
	if distilled {
		strategy = "tool_result_distill"
		validationMethod = "local_distill"
		modeLabel := "分代固化"
		if distillMode == "aggressive" {
			modeLabel = "实时蒸馏"
		}
		omissionSummary := summarizeDistillOmissions(localComp)
		reason = fmt.Sprintf("历史工具输出结构化摘要（%s · <1ms，有损策略可能省略中间细节；%s；可设 tool_result_distill=off 严格保留原文）", modeLabel, omissionSummary)
		if dryRun {
			decision = "dry_run_would_adopt"
			reason = fmt.Sprintf("Dry-Run 观察模式：历史工具输出结构化摘要（%s · <1ms，可能省略中间细节；%s）可省 Token，实际已原样转发原文", modeLabel, omissionSummary)
		}
	} else if dryRun {
		decision = "dry_run_would_adopt"
		reason = "Dry-Run 观察模式：历史工具输出本地无损瘦身可省 Token，实际已原样转发原文"
	}
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: localComp,
		Decision:            decision,
		Reason:              reason,
		Ratio:               ratio,
		MeasurementKind:     kind,
		MeasurementEncoding: enc,
		ValidationMethod:    validationMethod,
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            strategy,
	})
	return localComp, logID, origTok, compTok, compacted, distilled && !dryRun
}

func translateMessageBlockWithOptions(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config, dryRun bool) (string, string, int, int) {
	return translateMessageBlockWithPolicy(ctx, protocol, role, text, p, dialect, reqKeywords, domains, preloadedCfg, dryRun, snapshotProxyPolicy().AutoRepairLiterals, 0)
}

type proxySyncCompileState struct {
	protocol           string
	role               string
	text               string
	p                  Profile
	dialect            Dialect
	domains            []string
	activeKeywords     []string
	cfgSnapshot        Config
	blockDialect       Dialect
	dryRun             bool
	autoRepairLiterals bool
	policy             proxyPolicySnapshot
	origTok            int
	hasPrecomputed     bool
	preSkipMask        []bool
	preFMEnd           int
	preJSONSpans       [][2]int
	ctxArt             *contextArtifact
	activeProfile      Profile
	activeKey          string
	activeCB           *CircuitBreaker
	usingFallback      bool
	hasFallback        bool
	fbProfile          Profile
	fbCacheKey         string
	fbNegKey           string
}

func translateMessageBlockWithPolicy(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config, dryRun, autoRepairLiterals bool, minRunes int) (string, string, int, int) {
	res, syncState, done := prepareAndFastTranslateMessageBlock(ctx, protocol, role, text, p, dialect, reqKeywords, domains, preloadedCfg, dryRun, autoRepairLiterals, minRunes)
	if !done {
		res = finishSyncTranslateMessageBlock(ctx, syncState)
	}
	return res.compiled, res.logID, res.origTok, res.compTok
}

func prepareAndFastTranslateMessageBlock(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config, dryRun, autoRepairLiterals bool, minRunes int) (proxyBlockResult, *proxySyncCompileState, bool) {
	if ctx != nil && ctx.Err() != nil {
		return proxyBlockResult{compiled: text}, nil, true
	}
	ctxArt, origCount, origMeasureOK := getOrInitContextArtifact(ctx, text, p.TokenEncoding)
	origTok := origCount.Tokens
	policy := snapshotProxyPolicy()
	effectiveMinRunes := policy.MinRunes
	if minRunes > 0 {
		effectiveMinRunes = minRunes
	}
	if !hasAtLeastRunes(strings.TrimSpace(text), effectiveMinRunes) {
		return proxyBlockResult{
			compiled: text, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonTooShort, strategy: "short_prompt",
			reason: fmt.Sprintf("提示词长度短于最小压缩阈值（%d 字符），已保留原文", effectiveMinRunes),
		}, nil, true
	}

	var activeKeywords []string
	if len(reqKeywords) > 0 {
		textLower := strings.ToLower(text)
		for _, kw := range reqKeywords {
			if kw != "" && strings.Contains(textLower, strings.ToLower(kw)) {
				activeKeywords = append(activeKeywords, kw)
			}
		}
	}

	// 纯 JSON 或整体代码围栏对模型没有压缩价值，本地直接跳过；开启本地快路径时可顺手无损压缩纯 JSON。
	if policy.SkipNonProse && ctxArt.checkNonProse(text) {
		if policy.LocalFastPath {
			tLocal := time.Now()
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				"非散文/JSON 载荷本地无损压缩，跳过模型往返",
				"Dry-Run 观察模式：非散文/JSON 本地无损压缩可省 Token，实际已原样转发原文",
				dryRun,
				origTok, false, nil, 0, nil,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}, nil, true
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		return proxyBlockResult{
			compiled: text, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonNonProseSkipped, strategy: "non_prose",
			reason: "检测到纯 JSON 或代码块载荷，本地跳过编译以保障结构完整性",
		}, nil, true
	}
	var (
		hasPrecomputed bool
		preSkipMask    []bool
		preFMEnd       int
		preJSONSpans   [][2]int
	)
	if policy.SkipNonProse && origMeasureOK && origTok > 0 {
		var comp LiteralComposition
		comp, preSkipMask, preFMEnd, preJSONSpans = ctxArt.literalComposition(text, p.TokenEncoding, origTok)
		hasPrecomputed = len(preSkipMask) == len(text)
		if isLiteralDominatedForAuto(comp) {
			if policy.LocalFastPath {
				tLocal := time.Now()
				if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
					ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
					"字面量/JSON 占比较高且本地无损压缩生效，跳过模型往返",
					"Dry-Run 观察模式：字面量/JSON 本地无损压缩可省 Token，实际已原样转发原文",
					dryRun,
					origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
				); ok {
					recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
					return proxyBlockResult{
						compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
						reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
					}, nil, true
				}
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
			}
			logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
			appendProxyLog(ProxyLog{
				ID: logID, Timestamp: time.Now().Format("15:04:05"),
				Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
				Original: text, Compiled: text,
				Decision:   "kept_original",
				Strategy:   "literal_skip",
				ReasonCode: telemetry.ReasonNonProseSkipped,
				Reason:     "受保护字面量/JSON 占比偏高，本地跳过 LLM 避免低收益往返",
			})
			return proxyBlockResult{
				compiled: text, logID: logID, origTok: origTok, compTok: origTok,
				reasonCode: telemetry.ReasonNonProseSkipped, strategy: "literal_skip",
				reason: "受保护字面量/JSON 占比偏高，本地跳过 LLM 避免低收益往返",
			}, nil, true
		}
	}

	// R2-P2-08 / CHAOS-1: When active runtime strategy preset == "local_only", strictly bypass
	// LLM-generated compile cache and compiler calls so local_only mode uses deterministic local transformations only.
	isLocalOnlyPreset := resolveActiveRuntimePreset(policy, p) == StrategyPresetLocalOnly
	if isLocalOnlyPreset {
		tLocal := time.Now()
		if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
			ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
			"仅本地压缩预设：本地无损压缩即时生效",
			"Dry-Run 观察模式（仅本地压缩预设）：本地无损压缩已测算可省 Token，实际已原样转发原文",
			dryRun,
			origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
		); ok {
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
			return proxyBlockResult{
				compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
				reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
			}, nil, true
		}
		recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		rs := "当前为「仅本地压缩」预设，已跳过 LLM 编译及编译缓存且本地无可进一步缩减空间，已保留原文"
		logID := ""
		if !strings.HasPrefix(role, "tool:") {
			logID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
			appendProxyLog(ProxyLog{
				ID: logID, Timestamp: time.Now().Format("15:04:05"),
				Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
				Original: text, Compiled: text,
				Decision:   "kept_original",
				Strategy:   "local_only",
				Reason:     rs,
				ReasonCode: telemetry.ReasonPassthroughPolicy,
			})
		}
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonPassthroughPolicy, strategy: "local_only", reason: rs,
		}, nil, true
	}

	var cfgSnapshot Config
	if preloadedCfg != nil {
		cfgSnapshot = *preloadedCfg
	} else {
		cfgSnapshot = loadConfigHot()
	}
	reqOverrides := proxyRequestProfileOverridesFromContext(ctx)
	fbProfile, hasFallback, _ := resolveFallbackProfile(cfgSnapshot, p)
	if hasFallback {
		fbProfile = applyProxyRequestProfileOverrides(fbProfile, reqOverrides)
	}
	fbUsable := hasFallback && isCompilerConfigured(fbProfile)

	// Fast path when no compiler (primary or fallback) is configured and diskCache is empty:
	// skip composeDialect & makeCacheKey SHA-256 completely and run memoized local fast path directly.
	if !isCompilerConfigured(p) && !fbUsable && isDiskCacheEmpty() {
		if !compilerCB.CanAdmitTarget(compilerCBTargetKey(p)) {
			if policy.LocalFastPath {
				tLocal := time.Now()
				if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
					ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
					"编译熔断中：本地无损压缩即时生效",
					"Dry-Run 观察模式：编译熔断中，本地无损压缩已测算可省 Token，实际已原样转发原文",
					dryRun,
					origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
				); ok {
					recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
					return proxyBlockResult{
						compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
						reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
					}, nil, true
				}
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
			}
			return proxyBlockResult{
				compiled: text, origTok: origTok, compTok: origTok,
				reasonCode: telemetry.ReasonCircuitOpen, strategy: "circuit_open",
				reason: "编译器熔断器处于 OPEN 状态，已跳过编译并保留原文",
			}, nil, true
		}
		if policy.LocalFastPath {
			tLocal := time.Now()
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				"未配置编译模型：本地无损压缩即时生效",
				"Dry-Run 观察模式：未配置编译模型，本地无损压缩已测算可省 Token，实际已原样转发原文",
				dryRun,
				origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}, nil, true
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		rs := "未配置编译模型凭据，当前仅启用本地确定性压缩"
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   "compiler_unconfigured",
			Reason:     rs,
			ReasonCode: telemetry.ReasonCompilerUnconfigured,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonCompilerUnconfigured, strategy: "compiler_unconfigured", reason: rs,
		}, nil, true
	}

	// 单块只组合一次 dialect 与缓存键，供快路径、预热判断和 doCompileContext 复用。
	blockDialect, dialectErr := composeDialect(dialect.Name, domains, text)
	if dialectErr != nil {
		return proxyBlockResult{
			compiled: text, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonPassthroughPolicy, strategy: "passthrough",
		}, nil, true
	}
	cacheKey := makeCacheKey(blockDialect, p, text)
	fbCacheKey := ""
	if hasFallback {
		fbCacheKey = makeCacheKey(blockDialect, fbProfile, text)
	}

	// 纯内存快路径：主方案缓存优先；主方案未命中时若配置了备用方案则检查备用方案缓存。
	var preOrigPtr *TokenCount
	if origMeasureOK {
		preOrigPtr = &origCount
	}
	tCache := time.Now()
	callMeta := modelCallMetaFromContext(ctx)
	consSnap, _ := resolveConsumerPricingSnapshot(p, protocol, callMeta.upstreamModel)
	if compiled, logID, compTok, cachedValMethod, hit := proxyCachedAdoptionWithPrecomputedDetailsContext(ctx, protocol, role, text, p, blockDialect, domains, activeKeywords, cacheKey, &cfgSnapshot, dryRun, preOrigPtr); hit {
		perfMetrics.cacheHitLatency.Record(time.Since(tCache).Milliseconds())
		recordRequestCacheLookupObservation(ctx, time.Since(tCache), true, cachedValMethod)
		return proxyBlockResult{
			compiled: compiled, logID: logID, origTok: origTok, compTok: compTok,
			reasonCode: telemetry.ReasonAdoptedCache, strategy: "cached", validationMethod: "reused_validation",
			warmupCacheKey: cacheKey, warmupRateUSDPer1M: consSnap.ConsumerInputUSDPer1M,
		}, nil, true
	}
	if hasFallback {
		var fbPreOrigPtr *TokenCount
		if origMeasureOK && normalizeTokenEncoding(fbProfile.TokenEncoding) == normalizeTokenEncoding(p.TokenEncoding) {
			fbPreOrigPtr = &origCount
		}
		if compiled, logID, compTok, cachedValMethod, hit := proxyCachedAdoptionWithPrecomputedDetailsContext(ctx, protocol, role, text, fbProfile, blockDialect, domains, activeKeywords, fbCacheKey, &cfgSnapshot, dryRun, fbPreOrigPtr); hit {
			perfMetrics.cacheHitLatency.Record(time.Since(tCache).Milliseconds())
			fbOrigTok := origTok
			if fbPreOrigPtr == nil && normalizeTokenEncoding(fbProfile.TokenEncoding) != normalizeTokenEncoding(p.TokenEncoding) {
				if fbOrigCount, fbOrigErr := measureTokensContext(ctx, text, fbProfile.TokenEncoding); fbOrigErr == nil {
					fbOrigTok = fbOrigCount.Tokens
				} else {
					fbOrigTok = countProxyTokensContext(ctx, text, fbProfile.TokenEncoding)
				}
			}
			recordRequestCacheLookupObservation(ctx, time.Since(tCache), true, cachedValMethod)
			return proxyBlockResult{
				compiled: compiled, logID: logID, origTok: fbOrigTok, compTok: compTok,
				reasonCode: telemetry.ReasonAdoptedCache, strategy: "cached", validationMethod: "reused_validation",
				warmupCacheKey: fbCacheKey, warmupRateUSDPer1M: consSnap.ConsumerInputUSDPer1M,
			}, nil, true
		}
	}
	recordRequestCacheLookupObservation(ctx, time.Since(tCache), false, "")

	primaryCBKey := compilerCBTargetKey(p)
	primaryAdmit := compilerCB.CanAdmitTarget(primaryCBKey)
	fallbackAdmit := false
	fbNegKey := ""
	if fbUsable {
		fallbackAdmit = fallbackCompilerCB.CanAdmitTarget(compilerCBTargetKey(fbProfile))
		fbNegKey = negativeCacheKeyFromCandidateKey(fbCacheKey, fbProfile.TokenEncoding)
	}

	// 负缓存命中：这段文本此前确定压不短，直接返回原文，省掉一次模型往返。
	negKey := negativeCacheKeyFromCandidateKey(cacheKey, p.TokenEncoding)
	if proxyNegativeCacheTTL > 0 && (negativeCache.Get(negKey) || (!primaryAdmit && fallbackAdmit && negativeCache.Get(fbNegKey))) {
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		rs := "负缓存命中：该文本此前未产生更短候选，已保留原文"
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   "negative_cache",
			ReasonCode: telemetry.ReasonCandidateLongerOrLowGain,
			Reason:     rs,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonCandidateLongerOrLowGain, strategy: "negative_cache", reason: rs,
		}, nil, true
	}

	// 主编译不可准入且无健康备用方案时直接短路：既不排队占槽位，也不误刷「已触发后台异步预热」；
	// 若已开启本地无损快路径，仍执行零 LLM 的确定性压缩以保持熔断期间持续省流。
	if !primaryAdmit && !fallbackAdmit {
		if policy.LocalFastPath {
			tLocal := time.Now()
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				"编译熔断中：本地无损压缩即时生效",
				"Dry-Run 观察模式：编译熔断中，本地无损压缩已测算可省 Token，实际已原样转发原文",
				dryRun,
				origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}, nil, true
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		return proxyBlockResult{
			compiled: text, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonCircuitOpen, strategy: "circuit_open",
			reason: "编译器熔断器处于 OPEN 状态，已跳过编译并保留原文",
		}, nil, true
	}

	// 未配置编译模型凭据时，直接走 prose 本地快路径（不误走工具蒸馏，不误触发熔断器）。
	if !isCompilerConfigured(p) && (!hasFallback || !isCompilerConfigured(fbProfile)) {
		if policy.LocalFastPath {
			tLocal := time.Now()
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				"未配置编译模型：本地无损压缩即时生效",
				"Dry-Run 观察模式：未配置编译模型，本地无损压缩已测算可省 Token，实际已原样转发原文",
				dryRun,
				origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}, nil, true
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		rs := "未配置编译模型凭据，当前仅启用本地确定性压缩"
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   "compiler_unconfigured",
			Reason:     rs,
			ReasonCode: telemetry.ReasonCompilerUnconfigured,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonCompilerUnconfigured, strategy: "compiler_unconfigured", reason: rs,
		}, nil, true
	}

	isInstantPreset := resolveActiveRuntimePreset(policy, p) == StrategyPresetInstant
	// 预热只覆盖「本地没有候选」的冷启动；已有缓存时走正常路径直接采用。
	// Instant 极速模式下前景绝不阻塞同步 LLM 编译：仅用缓存双命中或 <1ms 本地压缩/原文直通；
	// 若已有候选但校验缓存已失效且开启后台预热，则异步触发仅补校验恢复。
	hasPrimaryCandidate := cacheKeyHasCandidate(cacheKey)
	hasFallbackCandidate := fbUsable && cacheKeyHasCandidate(fbCacheKey)
	hasAnyCandidate := hasPrimaryCandidate || hasFallbackCandidate
	if (policy.AsyncWarmup && !hasAnyCandidate) || isInstantPreset {
		reason := "已触发后台异步预热，本次保留原文直通"
		if !primaryAdmit && fallbackAdmit {
			reason = fmt.Sprintf("主编译熔断，已触发备用方案 [%s] 后台预热，本次保留原文直通", fbProfile.Name)
		}
		strategy := "async_warmup"
		blockCode := telemetry.ReasonFirstSeenWarmup
		warmed := true
		revalProfile := p
		revalKey := cacheKey
		revalUseFallback := false
		if hasAnyCandidate && !hasPrimaryCandidate && hasFallbackCandidate {
			revalProfile = fbProfile
			revalKey = fbCacheKey
			revalUseFallback = true
		}
		if hasAnyCandidate && !policy.AsyncWarmup {
			warmed = false
			strategy = "instant_passthrough"
			blockCode = telemetry.ReasonPassthroughPolicy
			reason = "极速模式：前景不等待 LLM 校验，保留原文直通"
		} else if !policy.AsyncWarmup {
			warmed = false
			strategy = "instant_passthrough"
			blockCode = telemetry.ReasonPassthroughPolicy
			reason = "极速模式：跳过同步 LLM 编译，保留原文直通"
		} else if failReason, recentlyFailed := getWarmupFailureReasonForValidation(revalKey, &cfgSnapshot, revalProfile, activeKeywords); recentlyFailed {
			warmed = false
			strategy = "warmup_cooldown"
			blockCode = telemetry.ReasonWarmupCooldown
			reason = "该文本上次后台预热失败，冷却期暂保留原文：" + failReason
		} else if !hasAnyCandidate {
			if admitted, admitReason := shouldWarmupBlockWithEconomicsForModelOpts(role, revalKey, origTok, revalProfile, policy, protocol, callMeta.upstreamModel, !dryRun); !admitted {
				warmed = false
				if strings.Contains(admitReason, "净收益") {
					strategy = "warmup_admission_denied"
				}
				reason = admitReason
			}
		}
		if warmed {
			status := enqueueShadowWarmupWithTarget(protocol, role, text, p, fbProfile, revalUseFallback, reqOverrides, &cfgSnapshot, blockDialect, activeKeywords, domains, revalKey, autoRepairLiterals, dryRun, callMeta.dryRunExperimentID, callMeta.requestID, callMeta.clientName, callMeta.upstreamModel)
			if hasAnyCandidate {
				strategy = "async_revalidate"
				reason = "极速模式：候选缓存存在但校验缓存已失效，已触发后台异步补校验，本次保留原文直通"
			}
			switch status {
			case warmupInFlight:
				if hasAnyCandidate {
					reason = "极速模式：该候选已在后台补校验中，本次保留原文直通"
				} else {
					reason = "该文本已在后台预热，本次保留原文直通"
				}
			case warmupQueueFull:
				strategy = "warmup_queue_full"
				blockCode = telemetry.ReasonWarmupQueueFull
				reason = "预热队列已满，本次保留原文直通"
			}
		}
		if policy.LocalFastPath {
			tLocal := time.Now()
			localReason := "本地无损压缩即时生效，同时后台预热深度编译"
			if !warmed {
				localReason = "本地无损压缩即时生效"
			}
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				localReason,
				"Dry-Run 观察模式：本地无损压缩已测算可省 Token，实际已原样转发原文",
				dryRun,
				origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}, nil, true
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   strategy,
			ReasonCode: blockCode,
			Reason:     reason,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: blockCode, strategy: strategy, reason: reason,
		}, nil, true
	}

	activeProfile := p
	activeKey := cacheKey
	activeCB := compilerCB
	usingFallback := false
	if (!primaryAdmit || (warmupLimiter.IsSaturated() && !cacheKeyHasCandidate(cacheKey))) && fallbackAdmit {
		if !(proxyNegativeCacheTTL > 0 && fbNegKey != "" && negativeCache.Get(fbNegKey)) {
			activeProfile = fbProfile
			activeKey = fbCacheKey
			activeCB = fallbackCompilerCB
			usingFallback = true
			proxyMetrics.compilerFailoverTotal.Add(1)
		} else if !primaryAdmit {
			logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
			rs := "负缓存命中：该文本此前未产生更短候选，已保留原文"
			appendProxyLog(ProxyLog{
				ID: logID, Timestamp: time.Now().Format("15:04:05"),
				Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
				Original: text, Compiled: text,
				Decision:   "kept_original",
				Strategy:   "negative_cache",
				ReasonCode: telemetry.ReasonCandidateLongerOrLowGain,
				Reason:     rs,
			})
			return proxyBlockResult{
				compiled: text, logID: logID, origTok: origTok, compTok: origTok,
				reasonCode: telemetry.ReasonCandidateLongerOrLowGain, strategy: "negative_cache", reason: rs,
			}, nil, true
		}
	}

	// 若主/备缓存均已存在候选但近期在同一文本上反复出现审计响应格式错误，
	// 在服务端负缓存启用期间短路 60s，避免每轮重复打爆审计接口。
	if proxyNegativeCacheTTL > 0 {
		if failReason, recentlyFailed := getWarmupFailureReason(warmupValidationFailureKey(activeKey, &cfgSnapshot, activeProfile, activeKeywords)); recentlyFailed && strings.Contains(failReason, "审计响应格式") {
			logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
			rs := "该文本近期审计返回非标准 JSON，冷却期暂保留原文：" + failReason
			appendProxyLog(ProxyLog{
				ID: logID, Timestamp: time.Now().Format("15:04:05"),
				Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
				Original: text, Compiled: text,
				Decision:   "kept_original",
				Strategy:   "audit_format_cooldown",
				ReasonCode: telemetry.ReasonAuditFormatError,
				Reason:     rs,
			})
			return proxyBlockResult{
				compiled: text, logID: logID, origTok: origTok, compTok: origTok,
				reasonCode: telemetry.ReasonAuditFormatError, strategy: "audit_format_cooldown", reason: rs,
			}, nil, true
		}
	}

	return proxyBlockResult{}, &proxySyncCompileState{
		protocol:           protocol,
		role:               role,
		text:               text,
		p:                  p,
		dialect:            dialect,
		domains:            domains,
		activeKeywords:     activeKeywords,
		cfgSnapshot:        cfgSnapshot,
		blockDialect:       blockDialect,
		dryRun:             dryRun,
		autoRepairLiterals: autoRepairLiterals,
		policy:             policy,
		origTok:            origTok,
		hasPrecomputed:     hasPrecomputed,
		preSkipMask:        preSkipMask,
		preFMEnd:           preFMEnd,
		preJSONSpans:       preJSONSpans,
		ctxArt:             ctxArt,
		activeProfile:      activeProfile,
		activeKey:          activeKey,
		activeCB:           activeCB,
		usingFallback:      usingFallback,
		hasFallback:        hasFallback,
		fbProfile:          fbProfile,
		fbCacheKey:         fbCacheKey,
		fbNegKey:           fbNegKey,
	}, false
}

func finishSyncTranslateMessageBlock(ctx context.Context, s *proxySyncCompileState) proxyBlockResult {
	protocol := s.protocol
	role := s.role
	text := s.text
	p := s.p
	dialect := s.dialect
	domains := s.domains
	activeKeywords := s.activeKeywords
	cfgSnapshot := s.cfgSnapshot
	blockDialect := s.blockDialect
	dryRun := s.dryRun
	autoRepairLiterals := s.autoRepairLiterals
	policy := s.policy
	origTok := s.origTok
	hasPrecomputed := s.hasPrecomputed
	preSkipMask := s.preSkipMask
	preFMEnd := s.preFMEnd
	preJSONSpans := s.preJSONSpans
	activeProfile := s.activeProfile
	activeKey := s.activeKey
	activeCB := s.activeCB
	usingFallback := s.usingFallback
	hasFallback := s.hasFallback
	fbProfile := s.fbProfile
	fbCacheKey := s.fbCacheKey
	fbNegKey := s.fbNegKey

	buildCompileReq := func(target Profile, targetKey string) CompileReq {
		dt := target.DisableThinking
		re := target.ReasoningEffort
		cp := target
		return CompileReq{
			Profile:               target.Name,
			Text:                  text,
			Mode:                  dialect.Name,
			Domains:               domains,
			StrictGate:            true,
			Strategy:              "deep",
			RequiredKeywords:      activeKeywords,
			APIKey:                target.APIKey,
			BaseURL:               target.BaseURL,
			Model:                 target.Model,
			ParallelChunks:        true,
			DisableThinking:       &dt,
			ReasoningEffort:       &re,
			TokenEncoding:         target.TokenEncoding,
			ValidationMode:        target.ValidationMode,
			ReaderProfile:         &target.ReaderProfile,
			AuditProfile:          &target.AuditProfile,
			SkipAuditIfNotShorter: true,
			AutoRepairLiterals:    autoRepairLiterals,
			proxyPath:             true,
			preparedDialect:       &blockDialect,
			preparedCacheKey:      targetKey,
			preparedConfig:        &cfgSnapshot,
			preparedProfile:       &cp,
		}
	}

	runSyncCompile := func(target Profile, targetKey string, cb *CircuitBreaker, trackLimiter bool, isFallback bool) (CompileResp, error, compilerErrorKind, bool) {
		cbKey := compilerCBTargetKey(target)
		allowed, probeID := cb.AcquireTarget(cbKey)
		if !allowed {
			return CompileResp{}, nil, compilerErrNone, false
		}
		callCtx := ctx
		if isFallback {
			callCtx = withModelCallPurpose(callCtx, telemetry.PurposeFallbackCompile)
		} else {
			callCtx = withModelCallPurpose(callCtx, telemetry.PurposeProxySyncCompile)
		}
		startedAt := time.Now()
		res, err := doCompileContext(callCtx, buildCompileReq(target, targetKey))
		elapsed := time.Since(startedAt)
		if errors.Is(err, errProxyCompileQueueTimeout) {
			cb.ReleaseProbeTarget(cbKey, probeID)
			if trackLimiter {
				warmupLimiter.RecordBackpressure(compilerErrTimeout)
			}
			return res, err, compilerErrTimeout, true
		}
		if ctx != nil && ctx.Err() != nil {
			cb.ReleaseProbeTarget(cbKey, probeID)
			return res, err, compilerErrCanceled, true
		}
		kind := classifyCompilerError(err, nil)
		switch kind {
		case compilerErrNone, compilerErrMeasurement, compilerErrValidation:
			cb.RecordSuccessTarget(cbKey)
			if trackLimiter {
				warmupLimiter.RecordSuccess(elapsed)
			}
		case compilerErrModelFormat:
			// 模型可达但审计输出了非标准 JSON：释放半开探针、不收缩 AIMD、不拉闸熔断。
			cb.RecordSuccessTarget(cbKey)
		case compilerErrRateLimit:
			cb.ReleaseProbeTarget(cbKey, probeID)
			proxyMetrics.compilerRateLimitTotal.Add(1)
			if trackLimiter {
				warmupLimiter.RecordBackpressureWithError(compilerErrRateLimit, err)
			}
		default:
			if trackLimiter {
				warmupLimiter.RecordBackpressureWithError(kind, err)
			}
			errDetail := sanitizeCircuitError(err.Error())
			cb.RecordFailureWithReasonTarget(cbKey, errDetail)
		}
		return res, err, kind, true
	}

	if neededBudget := estimateDynamicStageBudget(!cacheKeyHasCandidate(activeKey), true); neededBudget > 0 && !hasSufficientRemainingBudget(ctx, neededBudget) {
		perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
		proxyMetrics.budgetTimeoutTotal.Add(1)
		if policy.LocalFastPath {
			tLocal := time.Now()
			if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithArtifact(
				s.ctxArt, protocol, role, text, p, dialect, domains, activeKeywords,
				"剩余编译预算不足以完成模型阶段：本地无损压缩即时生效",
				"Dry-Run 观察模式：剩余编译预算不足，本地无损压缩已测算可省 Token，实际已原样转发原文",
				dryRun,
				origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
			); ok {
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
				return proxyBlockResult{
					compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
					reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
				}
			}
			recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		rs := "编译剩余时间预算不足（预估耗时超出可用余量），已跳过远程调用并保留原文"
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   "budget_precheck",
			ReasonCode: telemetry.ReasonBudgetTimeout,
			Reason:     rs,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonBudgetTimeout, strategy: "budget_precheck", reason: rs,
		}
	}

	fbUsable := hasFallback && isCompilerConfigured(fbProfile)
	res, err, kind, ran := runSyncCompile(activeProfile, activeKey, activeCB, !usingFallback, usingFallback)
	if !ran {
		if !usingFallback && fbUsable && fallbackCompilerCB.CanAdmitTarget(compilerCBTargetKey(fbProfile)) &&
			!(proxyNegativeCacheTTL > 0 && fbNegKey != "" && negativeCache.Get(fbNegKey)) {
			usingFallback = true
			activeProfile = fbProfile
			activeKey = fbCacheKey
			proxyMetrics.compilerFailoverTotal.Add(1)
			res, err, kind, ran = runSyncCompile(fbProfile, fbCacheKey, fallbackCompilerCB, false, true)
		}
		if !ran {
			if policy.LocalFastPath {
				tLocal := time.Now()
				if compiled, logID, compTok, ok := tryProxyLocalFastCompressWithPrecomputed(
					protocol, role, text, p, dialect, domains, activeKeywords,
					"编译熔断探针在途：本地无损压缩即时生效",
					"Dry-Run 观察模式：编译熔断探针在途，本地无损压缩已测算可省 Token，实际已原样转发原文",
					dryRun,
					origTok, hasPrecomputed, preSkipMask, preFMEnd, preJSONSpans,
				); ok {
					recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", origTok-compTok, true, 0)
					return proxyBlockResult{
						compiled: compiled, logID: logID, origTok: origTok, compTok: compTok, localFast: true,
						reasonCode: telemetry.ReasonAdoptedLocal, strategy: "local_fast", validationMethod: "local_guards",
					}
				}
				recordRequestLocalCompressObservation(ctx, time.Since(tLocal), "local_fast", 0, false, 0)
			}
			return proxyBlockResult{
				compiled: text, origTok: origTok, compTok: origTok,
				reasonCode: telemetry.ReasonCircuitOpen, strategy: "circuit_open",
				reason: "编译熔断探针在途，已跳过编译并保留原文",
			}
		}
	}
	if !usingFallback && fbUsable && fallbackCompilerCB.CanAdmitTarget(compilerCBTargetKey(fbProfile)) && (ctx == nil || ctx.Err() == nil) &&
		!(proxyNegativeCacheTTL > 0 && fbNegKey != "" && negativeCache.Get(fbNegKey)) &&
		(kind == compilerErrRateLimit || kind == compilerErrOverloaded || kind == compilerErrTimeout || kind == compilerErrHardFailure) {
		proxyMetrics.compilerFailoverTotal.Add(1)
		fbRes, fbErr, fbKind, fbRan := runSyncCompile(fbProfile, fbCacheKey, fallbackCompilerCB, false, true)
		if fbRan {
			usingFallback = true
			activeProfile = fbProfile
			activeKey = fbCacheKey
			res, err, kind = fbRes, fbErr, fbKind
		}
	}

	if errors.Is(err, errProxyCompileQueueTimeout) {
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		rs := "编译并发队列繁忙，已保留原文"
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision:   "kept_original",
			Strategy:   "queue_timeout",
			ReasonCode: telemetry.ReasonBudgetTimeout,
			Reason:     rs,
		})
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonBudgetTimeout, strategy: "queue_timeout", reason: rs,
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return proxyBlockResult{
			compiled: text, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonBudgetTimeout, strategy: "budget_timeout",
		}
	}
	if res.CacheHit {
		proxyMetrics.cacheHitTotal.Add(1)
		recordRequestCacheHit(ctx)
	} else {
		proxyMetrics.cacheMissTotal.Add(1)
	}
	// A source-derived cache key is not a request ID: repeated requests must not
	// overwrite one another's provider usage in the log.
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	entry := ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: text, CacheHit: res.CacheHit,
		Decision:            "kept_original",
		MeasurementKind:     res.Stats.MeasurementKind,
		MeasurementEncoding: res.Stats.MeasurementEncoding,
		ValidationMethod:    res.Validation.Method,
		ElapsedMs:           res.ElapsedMs,
		Strategy:            res.Strategy,
	}
	if err != nil {
		var validationErr *ValidationError
		var measurementErr *TokenMeasurementError
		blockCode := telemetry.ReasonPassthroughPolicy
		if errors.As(err, &measurementErr) {
			entry.Reason = "目标文本计数不可用，已保留原文"
		} else if errors.As(err, &validationErr) && validationErr.Validation.Status == "failed" {
			proxyMetrics.validationRejectedTotal.Add(1)
			recordRequestValRejected(ctx)
			entry.ValidationMethod = validationErr.Validation.Method
			entry.Reason = "候选未通过编译检查，已保留原文"
			blockCode = telemetry.ReasonValidationFailedFallback
		} else if kind == compilerErrModelFormat {
			errDetail := sanitizeCircuitError(err.Error())
			if proxyNegativeCacheTTL > 0 {
				recordWarmupFailure(warmupValidationFailureKey(activeKey, &cfgSnapshot, activeProfile, activeKeywords), "审计响应格式异常: "+errDetail)
			}
			entry.Strategy = "audit_format_error"
			entry.Reason = "审计模型返回非标准 JSON（未影响熔断与并发窗口），已保留原文：" + errDetail
			blockCode = telemetry.ReasonAuditFormatError
		} else if kind == compilerErrRateLimit {
			errDetail := sanitizeCircuitError(err.Error())
			entry.Strategy = "rate_limited"
			entry.Reason = "编译触发 429 限流（AIMD 已降并发退避，未熔断），已保留原文：" + errDetail
			blockCode = telemetry.ReasonRateLimited
		} else {
			errDetail := sanitizeCircuitError(err.Error())
			entry.Strategy = "compiler_error"
			if errDetail != "" {
				entry.Reason = "编译或审计服务异常，已保留原文：" + errDetail
			} else {
				entry.Reason = "编译或审计服务异常，已保留原文"
			}
			blockCode = telemetry.ReasonCompilerError
		}
		entry.ReasonCode = blockCode
		appendProxyLog(entry)
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: blockCode, strategy: entry.Strategy, reason: entry.Reason, validationMethod: entry.ValidationMethod,
		}
	}

	if res.Stats.OriginalTokens > 0 {
		origTok = res.Stats.OriginalTokens
	}
	compTok := res.Stats.CompiledTokens
	if compTok <= 0 && res.Compiled != "" {
		compTok = countProxyTokensContext(ctx, res.Compiled, activeProfile.TokenEncoding)
	}
	countLabel := "估算 Token"
	if res.Stats.MeasurementKind == "exact" {
		countLabel = res.Stats.MeasurementEncoding + " 文本 Token"
	}
	if strings.TrimSpace(res.Compiled) == "" || res.Stats.CompiledTokens >= res.Stats.OriginalTokens {
		if proxyNegativeCacheTTL > 0 && res.Stats.OriginalTokens > 0 {
			negativeCache.Put(negativeCacheKeyFromCandidateKey(activeKey, activeProfile.TokenEncoding), proxyNegativeCacheTTL)
		}
		entry.Reason = "候选未减少" + countLabel + "，已保留原文"
		entry.ReasonCode = telemetry.ReasonCandidateLongerOrLowGain
		appendProxyLog(entry)
		return proxyBlockResult{
			compiled: text, logID: logID, origTok: origTok, compTok: origTok,
			reasonCode: telemetry.ReasonCandidateLongerOrLowGain, strategy: entry.Strategy, reason: entry.Reason, validationMethod: entry.ValidationMethod,
		}
	}
	entry.Compiled = res.Compiled
	entry.Ratio = res.Stats.CompressionRatio
	blockCode := telemetry.ReasonAdoptedLLM
	if res.CacheHit {
		blockCode = telemetry.ReasonAdoptedCache
	}
	if dryRun {
		entry.Decision = "dry_run_would_adopt"
		entry.Reason = "Dry-Run 观察模式：本次审计通过，且" + countLabel + "更少，实际已原样转发原文"
		blockCode = telemetry.ReasonDryRun
	} else {
		entry.Decision = "adopted"
		entry.Reason = "本次审计通过，且" + countLabel + "更少"
	}
	if usingFallback {
		entry.Reason += fmt.Sprintf("（备用编译方案 %s 分流）", activeProfile.Name)
	}
	if res.Reason != "" {
		entry.Reason += "；" + res.Reason
	}
	entry.ReasonCode = blockCode
	appendProxyLog(entry)
	return proxyBlockResult{
		compiled: res.Compiled, logID: logID, origTok: origTok, compTok: compTok,
		reasonCode: blockCode, strategy: entry.Strategy, reason: entry.Reason, validationMethod: entry.ValidationMethod,
	}
}

func cacheKeyHasCandidate(cacheKey string) bool {
	cacheMutex.RLock()
	entry, ok := diskCache[cacheKey]
	cacheMutex.RUnlock()
	return ok && entry.Compiled != ""
}

// proxyCachedAdoption 是纯内存快路径：生成缓存命中、且同一策略指纹下的校验
// 结论为 passed 时，直接采用候选，不占信号量、不碰熔断器，也不上报成功探针。
func proxyCachedAdoption(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string) (string, string, int, bool) {
	return proxyCachedAdoptionWithOptions(protocol, role, text, p, dialect, domains, keywords, cacheKey, nil, false)
}

func proxyCachedAdoptionWithConfig(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config) (string, string, int, bool) {
	return proxyCachedAdoptionWithOptions(protocol, role, text, p, dialect, domains, keywords, cacheKey, preloadedCfg, false)
}

func proxyCachedAdoptionWithOptions(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config, dryRun bool) (string, string, int, bool) {
	return proxyCachedAdoptionWithPrecomputed(protocol, role, text, p, dialect, domains, keywords, cacheKey, preloadedCfg, dryRun, nil)
}

func proxyCachedAdoptionWithPrecomputed(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config, dryRun bool, preOrig *TokenCount) (string, string, int, bool) {
	comp, id, tok, _, ok := proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), protocol, role, text, p, dialect, domains, keywords, cacheKey, preloadedCfg, dryRun, preOrig)
	return comp, id, tok, ok
}

func proxyCachedAdoptionWithPrecomputedDetails(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config, dryRun bool, preOrig *TokenCount) (string, string, int, string, bool) {
	return proxyCachedAdoptionWithPrecomputedDetailsContext(context.Background(), protocol, role, text, p, dialect, domains, keywords, cacheKey, preloadedCfg, dryRun, preOrig)
}

func proxyCachedAdoptionWithPrecomputedDetailsContext(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config, dryRun bool, preOrig *TokenCount) (string, string, int, string, bool) {
	startedAt := time.Now()
	if proxyValidationCacheTTL <= 0 {
		return "", "", 0, "", false
	}
	cacheMutex.RLock()
	entry, ok := diskCache[cacheKey]
	cacheMutex.RUnlock()
	if !ok || entry.Compiled == "" {
		return "", "", 0, "", false
	}

	var cfg Config
	if preloadedCfg != nil {
		cfg = *preloadedCfg
	} else {
		cfg = loadConfigHot()
	}
	reader := p
	if p.ValidationMode == "blind" {
		resolved, err := resolveReaderProfile(cfg, p)
		if err != nil {
			return "", "", 0, "", false
		}
		reader = resolved
	}
	auditor, err := resolveAuditProfile(cfg, p, "")
	if err != nil {
		return "", "", 0, "", false
	}

	var before TokenCount
	if preOrig != nil {
		before = *preOrig
	} else {
		var err error
		before, err = measureTokensContext(ctx, text, p.TokenEncoding)
		if err != nil {
			return "", "", 0, "", false
		}
	}

	vKey := makeVerifiedAdoptionKey(cacheKey, p.ValidationMode, p.TokenEncoding, auditor, reader, keywords)
	var (
		compTok   int
		valMethod string
	)
	if art, vHit := verifiedAdoptionCache.Get(vKey); vHit && art != nil && art.compiled == entry.Compiled && art.compTok > 0 && art.compTok < before.Tokens {
		perfMetrics.verifiedArtifactHits.Add(1)
		compTok = art.compTok
		valMethod = art.validationMethod
	} else {
		perfMetrics.verifiedArtifactMisses.Add(1)
		if len(babelStructureIssues(text, entry.Compiled)) > 0 {
			return "", "", 0, "", false
		}
		lookup := CompileReq{Text: text, RequiredKeywords: keywords}
		cachedVal, remaining, cached := validationCache.GetWithRemaining(makeValidationCacheKey(lookup, p.ValidationMode, auditor, reader, entry.Compiled))
		if !cached {
			return "", "", 0, "", false
		}
		after, err := measureTokensContext(ctx, entry.Compiled, p.TokenEncoding)
		if err != nil || after.Tokens >= before.Tokens {
			return "", "", 0, "", false
		}
		compTok = after.Tokens
		valMethod = cachedVal.Method
		if remaining > 0 {
			verifiedAdoptionCache.Put(vKey, &verifiedAdoptionArtifact{
				compiled:         entry.Compiled,
				compTok:          compTok,
				validationMethod: valMethod,
			}, remaining)
		}
	}

	now := time.Now().Unix()
	if now-entry.LastAccess >= 30 {
		updated := false
		cacheMutex.Lock()
		if current, exists := diskCache[cacheKey]; exists && current.Compiled != "" && now-current.LastAccess >= 30 {
			current.LastAccess = now
			diskCache[cacheKey] = current
			updated = true
		}
		cacheMutex.Unlock()
		if updated {
			scheduleDiskCacheSave()
		}
	}
	label := "估算"
	if before.Kind == "exact" {
		label = "所选编码精确计数: " + before.Encoding
	}
	percent := 0.0
	if before.Tokens > 0 {
		percent = (1.0 - float64(compTok)/float64(before.Tokens)) * 100
	}
	proxyMetrics.fastPathHitTotal.Add(1)
	proxyMetrics.cacheHitTotal.Add(1)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "adopted"
	reason := "生成缓存与校验缓存双命中，直接采用"
	if dryRun {
		decision = "dry_run_would_adopt"
		reason = "Dry-Run 观察模式：生成与校验缓存双命中，已测算可省 Token，实际已原样转发原文"
	}
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: entry.Compiled, CacheHit: true,
		Decision:            decision,
		Reason:              reason,
		Ratio:               fmt.Sprintf("文本 Token（%s）%d→%d (减少%.1f%%)", label, before.Tokens, compTok, percent),
		MeasurementKind:     before.Kind,
		MeasurementEncoding: before.Encoding,
		ValidationMethod:    "reused_validation",
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            "cached",
	})
	return entry.Compiled, logID, compTok, valMethod, true
}

// proxyTextBlock 是一个待编译文本槽位。apply 在全部并发结果就绪后才执行，
// 因此所有对请求 payload 的写入都发生在同一 goroutine，不存在并发写 map。
type proxyTextBlock struct {
	role                 string
	text                 string
	reqKeywords          []string
	apply                func(string)
	jsonPath             []jsonPathStep
	localOnly            bool
	distillMode          string
	skipLocalCompress    bool
	minRunes             int
	precompiled          string
	precompiledOrigTok   int
	precompiledCompTok   int
	precompiledDistilled bool
	precompiledStrategy  string
	fileTargetPath       string
}

func setLastBlockJSONPath(blocks *[]proxyTextBlock, prevLen int, steps ...jsonPathStep) {
	if blocks == nil || len(*blocks) <= prevLen || len(steps) == 0 {
		return
	}
	(*blocks)[len(*blocks)-1].jsonPath = appendJSONPath(nil, steps...)
}

type proxyBlockResult struct {
	compiled           string
	logID              string
	origTok            int
	compTok            int
	localFast          bool
	toolCompacted      bool
	toolDistilled      bool
	reasonCode         telemetry.ReasonCode
	strategy           string
	reason             string
	validationMethod   string
	warmupCacheKey     string
	warmupRateUSDPer1M float64
}

type proxyRoleSaving struct {
	role  string
	orig  int
	saved int
}

type pendingWarmupAdoption struct {
	cacheKey              string
	savedTokens           int
	consumerInputUSDPer1M float64
}

type proxyBlockDedupKey struct {
	localOnly         bool
	distillMode       string
	skipLocalCompress bool
	minRunes          int
	kwKey             string
	precompiled       string
	text              string
}

func translatePrecompiledToolResultBlock(protocol string, b proxyTextBlock, p Profile, dialect Dialect, domains []string, dryRun bool) proxyBlockResult {
	return translatePrecompiledToolResultBlockContext(context.Background(), protocol, b, p, dialect, domains, dryRun)
}

func translatePrecompiledToolResultBlockContext(ctx context.Context, protocol string, b proxyTextBlock, p Profile, dialect Dialect, domains []string, dryRun bool) proxyBlockResult {
	origTok := b.precompiledOrigTok
	if origTok <= 0 {
		origTok = countProxyTokensContext(ctx, b.text, p.TokenEncoding)
	}
	compTok := b.precompiledCompTok
	if compTok <= 0 {
		compTok = countProxyTokensContext(ctx, b.precompiled, p.TokenEncoding)
	}
	if strings.TrimSpace(b.precompiled) == "" || compTok >= origTok {
		return proxyBlockResult{compiled: b.text, origTok: origTok, compTok: origTok}
	}
	startedAt := time.Now()
	proxyMetrics.localFastTotal.Add(1)

	logKey := makeToolResultMemoKey(p.TokenEncoding, "dedup:"+protocol+":"+b.precompiled, nil, b.text)
	toolResultMemoMu.Lock()
	_, alreadyLogged := toolResultDedupLogCache.Get(logKey)
	if !alreadyLogged {
		toolResultDedupLogCache.Put(logKey, struct{}{}, toolResultMemoTTL)
	}
	toolResultMemoMu.Unlock()

	blockStrategy := strings.TrimSpace(b.precompiledStrategy)
	if blockStrategy == "" {
		if b.precompiledDistilled {
			blockStrategy = "tool_result_distill"
		} else {
			blockStrategy = "tool_result_dedup"
		}
	}
	blockCode := telemetry.ReasonAdoptedLocal
	validationMethod := "duplicate_backref"
	if b.precompiledDistilled && blockStrategy == "tool_result_distill" {
		blockCode = telemetry.ReasonAdoptedDistill
	} else if blockStrategy == "project_rule_skeleton" {
		blockCode = telemetry.ReasonAdoptedDistill
		validationMethod = "local_distill"
	}

	logID := ""
	if !alreadyLogged {
		ratio, kind, enc := formatLocalFastRatio(origTok, compTok, p.TokenEncoding)
		logID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		decision := "local_fast"
		reason := "历史工具输出跨轮去重（<1ms），相同重复输出折叠为较新调用引用"
		switch blockStrategy {
		case "code_block_dedup":
			reason = "代码片段跨轮无损去重（<1ms），重复代码块已折叠为较新调用引用"
		case "tool_result_distill":
			reason = "历史工具输出结构化蒸馏（<1ms），重复输出折叠为较新调用引用"
		case "project_rule_skeleton":
			reason = "项目规则结构骨架蒸馏（<1ms），按 .babelrules.json 压缩为代码骨架"
		}
		if dryRun {
			decision = "dry_run_would_adopt"
			reason = "Dry-Run 观察模式：" + reason + "，实际已原样转发原文"
		}
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: b.role,
			Original: b.text, Compiled: b.precompiled,
			Decision:            decision,
			Reason:              reason,
			Ratio:               ratio,
			MeasurementKind:     kind,
			MeasurementEncoding: enc,
			ValidationMethod:    validationMethod,
			ElapsedMs:           time.Since(startedAt).Milliseconds(),
			Strategy:            blockStrategy,
		})
	}
	return proxyBlockResult{
		compiled:         b.precompiled,
		logID:            logID,
		origTok:          origTok,
		compTok:          compTok,
		localFast:        true,
		toolCompacted:    !dryRun,
		toolDistilled:    b.precompiledDistilled && !dryRun,
		reasonCode:       blockCode,
		strategy:         blockStrategy,
		validationMethod: validationMethod,
	}
}

func runProxyBlockTranslations(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, dryRun bool) ([]proxyBlockResult, bool) {
	return runProxyBlockTranslationsWithPolicy(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, dryRun, snapshotProxyPolicy().AutoRepairLiterals)
}

func runProxyBlockTranslationsWithPolicy(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, dryRun, autoRepairLiterals bool) ([]proxyBlockResult, bool) {
	results := make([]proxyBlockResult, len(blocks))
	if ctx != nil && ctx.Err() != nil {
		return results, false
	}
	if len(blocks) == 0 {
		return results, true
	}
	if len(blocks) == 1 {
		b := blocks[0]
		if b.precompiled != "" {
			tPre := time.Now()
			results[0] = translatePrecompiledToolResultBlockContext(ctx, protocol, b, p, dialect, domains, dryRun)
			if results[0].localFast {
				recordRequestLocalCompressObservationWithGuard(ctx, time.Since(tPre), results[0].strategy, results[0].origTok-results[0].compTok, results[0].validationMethod, 0)
			}
		} else if b.localOnly {
			if b.skipLocalCompress {
				tok := countProxyTokensContext(ctx, b.text, p.TokenEncoding)
				results[0] = proxyBlockResult{compiled: b.text, origTok: tok, compTok: tok, reasonCode: telemetry.ReasonPassthroughPolicy, strategy: "tool_result_recent"}
			} else {
				comp, id, oTok, cTok, compacted, distilled := translateToolResultBlockWithMode(ctx, protocol, b.role, b.text, p, dialect, domains, b.reqKeywords, b.distillMode, dryRun)
				rc := telemetry.ReasonCandidateLongerOrLowGain
				st := "local_tool_result"
				vm := ""
				if comp != b.text && cTok < oTok {
					rc = telemetry.ReasonAdoptedLocal
					vm = "local_guards"
					if distilled {
						rc = telemetry.ReasonAdoptedDistill
						st = "tool_result_distill"
						vm = "local_distill"
					}
				}
				results[0] = proxyBlockResult{compiled: comp, logID: id, origTok: oTok, compTok: cTok, localFast: comp != b.text && cTok < oTok, toolCompacted: compacted, toolDistilled: distilled, reasonCode: rc, strategy: st, validationMethod: vm}
			}
		} else {
			res, syncState, done := prepareAndFastTranslateMessageBlock(ctx, protocol, b.role, b.text, p, dialect, b.reqKeywords, domains, preloadedCfg, dryRun, autoRepairLiterals, b.minRunes)
			if !done {
				res = finishSyncTranslateMessageBlock(ctx, syncState)
			}
			results[0] = res
		}
		return results, ctx == nil || ctx.Err() == nil
	}

	// Execute all local, precompiled, cached, and async-warmup fast-path blocks inline first
	// so worker goroutines are spawned only when 2+ blocks require synchronous LLM compilation.
	type syncTask struct {
		idx   int
		state *proxySyncCompileState
	}
	var stackSync [16]syncTask
	syncTasks := stackSync[:0]
	for i, b := range blocks {
		if ctx != nil && ctx.Err() != nil {
			return results, false
		}
		if b.precompiled != "" {
			tPre := time.Now()
			results[i] = translatePrecompiledToolResultBlockContext(ctx, protocol, b, p, dialect, domains, dryRun)
			if results[i].localFast {
				recordRequestLocalCompressObservationWithGuard(ctx, time.Since(tPre), results[i].strategy, results[i].origTok-results[i].compTok, results[i].validationMethod, 0)
			}
			continue
		}
		if b.localOnly {
			if b.skipLocalCompress {
				tok := countProxyTokensContext(ctx, b.text, p.TokenEncoding)
				results[i] = proxyBlockResult{compiled: b.text, origTok: tok, compTok: tok, reasonCode: telemetry.ReasonPassthroughPolicy, strategy: "tool_result_recent"}
			} else {
				comp, id, oTok, cTok, compacted, distilled := translateToolResultBlockWithMode(ctx, protocol, b.role, b.text, p, dialect, domains, b.reqKeywords, b.distillMode, dryRun)
				rc := telemetry.ReasonCandidateLongerOrLowGain
				st := "local_tool_result"
				vm := ""
				if comp != b.text && cTok < oTok {
					rc = telemetry.ReasonAdoptedLocal
					vm = "local_guards"
					if distilled {
						rc = telemetry.ReasonAdoptedDistill
						st = "tool_result_distill"
						vm = "local_distill"
					}
				}
				results[i] = proxyBlockResult{compiled: comp, logID: id, origTok: oTok, compTok: cTok, localFast: comp != b.text && cTok < oTok, toolCompacted: compacted, toolDistilled: distilled, reasonCode: rc, strategy: st, validationMethod: vm}
			}
			continue
		}
		res, syncState, done := prepareAndFastTranslateMessageBlock(ctx, protocol, b.role, b.text, p, dialect, b.reqKeywords, domains, preloadedCfg, dryRun, autoRepairLiterals, b.minRunes)
		if done {
			results[i] = res
		} else {
			syncTasks = append(syncTasks, syncTask{idx: i, state: syncState})
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return results, false
	}
	if len(syncTasks) == 1 {
		t := syncTasks[0]
		results[t.idx] = finishSyncTranslateMessageBlock(ctx, t.state)
		if ctx != nil && ctx.Err() != nil {
			return results, false
		}
	} else if len(syncTasks) > 1 {
		workers := proxyBlockConcurrency
		if workers <= 0 {
			workers = 1
		}
		if workers > len(syncTasks) {
			workers = len(syncTasks)
		}
		var nextIdx atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					if ctx != nil && ctx.Err() != nil {
						return
					}
					pos := int(nextIdx.Add(1) - 1)
					if pos >= len(syncTasks) {
						return
					}
					t := syncTasks[pos]
					results[t.idx] = finishSyncTranslateMessageBlock(ctx, t.state)
				}
			}()
		}
		wg.Wait()
		if ctx != nil && ctx.Err() != nil {
			return results, false
		}
	}
	// Ensure any unclaimed blocks preserve original text cleanly.
	for i := range blocks {
		if results[i].compiled == "" && blocks[i].text != "" {
			results[i].compiled = blocks[i].text
		}
	}
	return results, true
}

func compileProxyBlocks(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, logIDs *[]string, estOrig, estComp *int) bool {
	mutated, _, _ := compileProxyBlocksWithOptions(ctx, protocol, blocks, p, dialect, domains, nil, logIDs, estOrig, estComp, false, nil)
	return mutated
}

func compileProxyBlocksWithConfig(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int) bool {
	mutated, _, _ := compileProxyBlocksWithOptions(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, false, nil)
	return mutated
}

func compileProxyBlocksWithOptions(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun bool, pendingRoleSavings *[]proxyRoleSaving) (bool, int, int) {
	mutated, origTokens, savedTokens, _ := compileProxyBlocksWithDeferredStats(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, dryRun, pendingRoleSavings)
	return mutated, origTokens, savedTokens
}

// compileProxyBlocksWithDeferredStats 把一次请求里的文本块做有界并行编译，然后按原顺序写回。
// 启用代理缓存或预热时先对相同文本做请求内去重，避免重复校验与绕过预热频次阈值。
// 若编译预算在完成前耗尽，直接放弃本次暂存结果回退原文，不污染请求体。
// 当传入 pendingRoleSavings 时，角色节省与工具瘦身计数将延后至上游成功返回 2xx 后统一入账。
func compileProxyBlocksWithDeferredStats(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun bool, pendingRoleSavings *[]proxyRoleSaving) (bool, int, int, int) {
	mutated, origTokens, savedTokens, toolCompacted, _ := compileProxyBlocksWithPolicy(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, dryRun, snapshotProxyPolicy().AutoRepairLiterals, pendingRoleSavings)
	return mutated, origTokens, savedTokens, toolCompacted
}

type proxyBlocksCompileStats struct {
	mutated             bool
	origTokens          int
	savedTokens         int
	toolDescOrig        int
	toolDescSaved       int
	toolDescMutated     bool
	toolCompacted       int
	toolDistilled       int
	patches             []jsonStringPatch
	unpatchableMutation bool
	warmupAdoptions     []pendingWarmupAdoption
	fileSavedByPath     map[string]int64
}

func compileProxyBlocksWithPolicy(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun, autoRepairLiterals bool, pendingRoleSavings *[]proxyRoleSaving) (bool, int, int, int, int) {
	st := compileProxyBlocksCore(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, dryRun, autoRepairLiterals, pendingRoleSavings, false)
	return st.mutated, st.origTokens, st.savedTokens, st.toolCompacted, st.toolDistilled
}

func compileProxyBlocksCore(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun, autoRepairLiterals bool, pendingRoleSavings *[]proxyRoleSaving, excludeToolsFromTotals bool) proxyBlocksCompileStats {
	var stats proxyBlocksCompileStats
	if len(blocks) == 0 || (ctx != nil && ctx.Err() != nil) {
		return stats
	}
	policy := snapshotProxyPolicy()
	applyResult := func(b proxyTextBlock, r proxyBlockResult) {
		isToolDesc := excludeToolsFromTotals && strings.HasPrefix(b.role, "tool:")
		if !isToolDesc {
			*estOrig += r.origTok
		}
		blockSaved := 0
		if r.compiled != b.text && r.origTok > r.compTok {
			blockSaved = r.origTok - r.compTok
		}
		if r.reasonCode != "" {
			recordRequestBlockReasonWithTokens(ctx, b.role, r.strategy, r.reasonCode, r.reason, r.validationMethod, r.origTok, blockSaved)
		}
		if !isToolDesc {
			if dryRun || r.compiled == b.text || r.compTok >= r.origTok {
				*estComp += r.origTok
			} else {
				*estComp += r.compTok
			}
		}
		if r.compiled != b.text && r.origTok > r.compTok {
			saved := r.origTok - r.compTok
			if isToolDesc {
				stats.toolDescOrig += r.origTok
				stats.toolDescSaved += saved
			} else {
				stats.origTokens += r.origTok
				stats.savedTokens += saved
			}
			if r.localFast {
				recordRequestLocalFast(ctx, saved)
			}
			if !dryRun {
				if r.toolCompacted {
					stats.toolCompacted++
				}
				if r.toolDistilled {
					stats.toolDistilled++
				}
				if b.fileTargetPath != "" && saved > 0 {
					if stats.fileSavedByPath == nil {
						stats.fileSavedByPath = make(map[string]int64, 4)
					}
					stats.fileSavedByPath[b.fileTargetPath] += int64(saved)
				}
				if pendingRoleSavings != nil {
					*pendingRoleSavings = append(*pendingRoleSavings, proxyRoleSaving{role: b.role, orig: r.origTok, saved: saved})
					if r.warmupCacheKey != "" {
						stats.warmupAdoptions = append(stats.warmupAdoptions, pendingWarmupAdoption{
							cacheKey:              r.warmupCacheKey,
							savedTokens:           saved,
							consumerInputUSDPer1M: r.warmupRateUSDPer1M,
						})
					}
				} else {
					recordProxyRoleSavings(b.role, r.origTok, saved)
					if r.warmupCacheKey != "" {
						warmupEconomics.RecordAdoptionWithRate(r.warmupCacheKey, saved, r.warmupRateUSDPer1M)
					}
				}
				b.apply(r.compiled)
				stats.mutated = true
				if len(b.jsonPath) > 0 {
					stats.patches = append(stats.patches, jsonStringPatch{
						path:     b.jsonPath,
						oldValue: b.text,
						newValue: r.compiled,
					})
				} else {
					stats.unpatchableMutation = true
				}
				if isToolDesc {
					stats.toolDescMutated = true
				}
			} else if isToolDesc {
				// R6-P2-05: apply tool description candidates strictly onto the COW dry-run tools clone
				// so holistic serialized tools measurement matches live mode 1:1 without mutating payload.
				b.apply(r.compiled)
				stats.toolDescMutated = true
			}
		}
	}
	if (proxyValidationCacheTTL > 0 || policy.AsyncWarmup) && len(blocks) > 1 {
		type blockGroup struct {
			firstIdx     int
			repRole      string
			extraIndices []int
		}
		groups := make([]blockGroup, 0, len(blocks))
		groupIdxByKey := make(map[proxyBlockDedupKey]int, len(blocks))
		for i, b := range blocks {
			if ctx != nil && ctx.Err() != nil {
				return stats
			}
			var kwKey string
			if len(b.reqKeywords) == 1 {
				kwKey = b.reqKeywords[0]
			} else if len(b.reqKeywords) > 1 {
				kws := append([]string(nil), b.reqKeywords...)
				sort.Strings(kws)
				kwKey = strings.Join(kws, "\x00")
			}
			key := proxyBlockDedupKey{localOnly: b.localOnly, distillMode: b.distillMode, skipLocalCompress: b.skipLocalCompress, minRunes: b.minRunes, kwKey: kwKey, precompiled: b.precompiled, text: b.text}
			if gIdx, exists := groupIdxByKey[key]; exists {
				if groups[gIdx].repRole == "user" && b.role != "user" {
					groups[gIdx].repRole = b.role
				}
				groups[gIdx].extraIndices = append(groups[gIdx].extraIndices, i)
			} else {
				groupIdxByKey[key] = len(groups)
				groups = append(groups, blockGroup{firstIdx: i, repRole: b.role})
			}
		}
		if len(groups) > 0 && len(groups) < len(blocks) {
			reps := make([]proxyTextBlock, len(groups))
			for i := range groups {
				reps[i] = blocks[groups[i].firstIdx]
				reps[i].role = groups[i].repRole
			}
			repResults, completed := runProxyBlockTranslationsWithPolicy(ctx, protocol, reps, p, dialect, domains, preloadedCfg, dryRun, autoRepairLiterals)
			if !completed {
				for _, r := range repResults {
					if r.logID != "" {
						*logIDs = append(*logIDs, r.logID)
					}
				}
				return stats
			}
			for gIdx := range groups {
				g := &groups[gIdx]
				r := repResults[gIdx]
				applyResult(blocks[g.firstIdx], r)
				for _, idx := range g.extraIndices {
					applyResult(blocks[idx], r)
				}
				if r.logID != "" {
					*logIDs = append(*logIDs, r.logID)
				}
			}
			return stats
		}
	}
	results, completed := runProxyBlockTranslationsWithPolicy(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, dryRun, autoRepairLiterals)
	if !completed {
		for _, r := range results {
			if r.logID != "" {
				*logIDs = append(*logIDs, r.logID)
			}
		}
		return stats
	}
	for i, b := range blocks {
		r := results[i]
		applyResult(b, r)
		if r.logID != "" {
			*logIDs = append(*logIDs, r.logID)
		}
	}
	return stats
}

func extractUsageFromOpenAISSETail(tail string) int {
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		jsonStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if jsonStr == "" || jsonStr == "[DONE]" {
			continue
		}
		var chunk struct {
			Usage struct {
				PromptTokens int `json:"prompt_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(jsonStr), &chunk) == nil && chunk.Usage.PromptTokens > 0 {
			return chunk.Usage.PromptTokens
		}
	}
	return 0
}

func extractUsageFromAnthropicSSE(buf string) int {
	lines := strings.Split(buf, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		jsonStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if jsonStr == "" {
			continue
		}
		var evt struct {
			Type    string `json:"type"`
			Message struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(jsonStr), &evt) == nil && evt.Type == "message_start" {
			total := evt.Message.Usage.InputTokens + evt.Message.Usage.CacheCreationInputTokens + evt.Message.Usage.CacheReadInputTokens
			if total > 0 {
				return total
			}
		}
	}
	return 0
}

type proxyCollectOptions struct {
	ctx                      context.Context
	skipCacheControl         bool
	compressDeveloper        bool
	compressToolResults      bool
	compressToolDescriptions bool
	toolResultDistill        string
	toolResultKeepRecent     int
	toolResultKeepRecentSet  bool
	tokenEncoding            string
	excludeToolsFromTotals   bool
}

func (o proxyCollectOptions) keepRecentTurns() int {
	if !o.toolResultKeepRecentSet {
		return 2
	}
	if o.toolResultKeepRecent < 0 {
		return 0
	}
	return o.toolResultKeepRecent
}

type proxyProtocolAdapter struct {
	protocol           string
	missingAuthMessage string
	hasCallerAuth      func(r *http.Request) bool
	resolveTargetURL   func(r *http.Request, p Profile) (string, error)
	collectBlocks      func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int)
	prepareHeaders     func(dst, src http.Header)
	extractUsage       func(respBytes []byte) proxyUpstreamUsage
	checkResponseError func(respBytes []byte) (string, bool)
	newSSESampler      func() *sseUsageSampler
}

func resolveUpstreamBase(r *http.Request, protocol string, p Profile) string {
	if cap := proxyProbeCaptureFromContext(r.Context()); cap != nil && strings.TrimSpace(cap.upstreamURL) != "" {
		return strings.TrimSpace(cap.upstreamURL)
	}
	if hdr := strings.TrimSpace(r.Header.Get("X-Upstream-BaseURL")); hdr != "" {
		return hdr
	}
	switch protocol {
	case "openai":
		if u := strings.TrimSpace(p.UpstreamOpenAI); u != "" {
			return u
		}
	case "anthropic":
		if u := strings.TrimSpace(p.UpstreamAnthropic); u != "" {
			return u
		}
	case "gemini":
		if u := strings.TrimSpace(p.UpstreamGemini); u != "" {
			return u
		}
	}
	return strings.TrimSpace(p.UpstreamURL)
}

func resolveRequestCompileBudget(r *http.Request) time.Duration {
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compile-Budget")); raw != "" {
		return parseProxyDuration(raw)
	}
	return snapshotProxyPolicy().CompileBudget
}

func resolveRequestSkipCacheControl(r *http.Request) bool {
	defaultSkip := snapshotProxyPolicy().SkipCacheControl
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Skip-Cache-Control")); raw != "" {
		return parseProxyBool(raw, defaultSkip)
	}
	return defaultSkip
}

func resolveRequestCompressDeveloper(r *http.Request) bool {
	defaultCompress := snapshotProxyPolicy().CompressDeveloper
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compress-Developer")); raw != "" {
		return parseProxyBool(raw, defaultCompress)
	}
	return defaultCompress
}

func resolveRequestCompressToolResults(r *http.Request) bool {
	defaultCompress := snapshotProxyPolicy().CompressToolResults
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compress-Tool-Results")); raw != "" {
		return parseProxyBool(raw, defaultCompress)
	}
	return defaultCompress
}

func resolveRequestAutoRepairLiterals(r *http.Request) bool {
	defaultRepair := snapshotProxyPolicy().AutoRepairLiterals
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Auto-Repair-Literals")); raw != "" {
		return parseProxyBool(raw, defaultRepair)
	}
	return defaultRepair
}

func resolveRequestCompressToolDescriptions(r *http.Request) bool {
	defaultCompress := snapshotProxyPolicy().CompressToolDescriptions
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compress-Tool-Descriptions")); raw != "" {
		return parseProxyBool(raw, defaultCompress)
	}
	return defaultCompress
}

func resolveRequestToolResultDistill(r *http.Request) string {
	defaultMode := snapshotProxyPolicy().ToolResultDistill
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Tool-Result-Distill")); raw != "" {
		if mode, err := normalizeToolResultDistillMode(raw); err == nil {
			return mode
		}
	}
	return defaultMode
}

func resolveRequestProxyMode(r *http.Request) telemetry.ProxyMode {
	pol := snapshotProxyPolicy()
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Dry-Run")); raw != "" {
		if parseProxyBool(raw, pol.DryRun) {
			return telemetry.ProxyModeDryRun
		}
		return telemetry.ProxyModeActive
	}
	if pol.ProxyMode != "" {
		return pol.ProxyMode
	}
	if pol.DryRun {
		return telemetry.ProxyModeDryRun
	}
	return telemetry.ProxyModeActive
}

func resolveRequestDryRun(r *http.Request) bool {
	return resolveRequestProxyMode(r) == telemetry.ProxyModeDryRun
}

func isProxyBypassRequested(r *http.Request) bool {
	return parseProxyBool(r.Header.Get("X-Babel-Bypass"), false)
}

const (
	maxPreallocProxyBodyBytes         = 4 * 1024 * 1024
	passthroughExactTokenMaxBodyBytes = 64 * 1024
)

const (
	proxyBodyPoolTier0   = 8 * 1024
	proxyBodyPoolTier1   = 32 * 1024
	proxyBodyPoolTier2   = 128 * 1024
	proxyBodyPoolTierMid = 512 * 1024
	proxyBodyPoolTier3   = 2 * 1024 * 1024
)

var proxyBodyBufTierCaps = [5]int{
	proxyBodyPoolTier0,
	proxyBodyPoolTier1,
	proxyBodyPoolTier2,
	proxyBodyPoolTierMid,
	proxyBodyPoolTier3,
}

var proxyBodyBufPools = [5]sync.Pool{
	{New: func() any { b := make([]byte, 0, proxyBodyPoolTier0); return &b }},
	{New: func() any { b := make([]byte, 0, proxyBodyPoolTier1); return &b }},
	{New: func() any { b := make([]byte, 0, proxyBodyPoolTier2); return &b }},
	{New: func() any { b := make([]byte, 0, proxyBodyPoolTierMid); return &b }},
	{New: func() any { b := make([]byte, 0, proxyBodyPoolTier3); return &b }},
}

func proxyBodyBufTierForCap(want int) int {
	for i, c := range proxyBodyBufTierCaps {
		if want <= c {
			return i
		}
	}
	return -1
}

func proxyBodyBufTierExact(c int) int {
	for i, tc := range proxyBodyBufTierCaps {
		if c == tc {
			return i
		}
	}
	return -1
}

func acquireProxyBodyBuf(wantCap int) (*[]byte, []byte) {
	if wantCap < 0 {
		wantCap = 0
	}
	if tier := proxyBodyBufTierForCap(wantCap); tier >= 0 {
		ptr := proxyBodyBufPools[tier].Get().(*[]byte)
		*ptr = (*ptr)[:0]
		return ptr, *ptr
	}
	return nil, make([]byte, 0, wantCap)
}

func releaseProxyBodyBuf(ptr *[]byte) {
	if ptr == nil {
		return
	}
	tier := proxyBodyBufTierExact(cap(*ptr))
	if tier < 0 {
		return
	}
	*ptr = (*ptr)[:0]
	proxyBodyBufPools[tier].Put(ptr)
}

// pooledBodyHolder owns a pooled upstream request body buffer across both the
// request handler and http.Transport's concurrent writeLoop (including GetBody
// replays on stale keep-alive connections and early responses/cancellations).
// The underlying buffer returns to sync.Pool only when EVERY active reader has
// closed AND the handler has released its own reference.
type pooledBodyHolder struct {
	mu          sync.Mutex
	data        []byte
	poolBuf     *[]byte
	refs        int
	firstReader pooledBodyReader
	firstUsed   bool
}

type pooledBodyReader struct {
	mu     sync.Mutex
	holder *pooledBodyHolder
	data   []byte
	off    int
	closed bool
}

func newPooledBodyHolder(data []byte, poolBuf *[]byte) *pooledBodyHolder {
	return &pooledBodyHolder{
		data:    data,
		poolBuf: poolBuf,
		refs:    1,
	}
}

func (h *pooledBodyHolder) NewReader() (io.ReadCloser, error) {
	h.mu.Lock()
	if h.refs <= 0 {
		h.mu.Unlock()
		return nil, io.ErrClosedPipe
	}
	h.refs++
	data := h.data
	if !h.firstUsed {
		h.firstUsed = true
		h.firstReader = pooledBodyReader{holder: h, data: data}
		h.mu.Unlock()
		return &h.firstReader, nil
	}
	h.mu.Unlock()
	return &pooledBodyReader{holder: h, data: data}, nil
}

func (h *pooledBodyHolder) Release() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.refs--
	if h.refs != 0 {
		h.mu.Unlock()
		return
	}
	pb := h.poolBuf
	h.poolBuf = nil
	h.data = nil
	h.mu.Unlock()
	releaseProxyBodyBuf(pb)
}

func (r *pooledBodyReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.closed || r.off >= len(r.data) {
		r.mu.Unlock()
		return 0, io.EOF
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	r.mu.Unlock()
	return n, nil
}

func (r *pooledBodyReader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	h := r.holder
	r.holder = nil
	r.data = nil
	r.mu.Unlock()
	if h != nil {
		h.Release()
	}
	return nil
}

func readBoundedProxyBodyPooled(r io.Reader, contentLength, limit int64) ([]byte, *[]byte, error) {
	if limit <= 0 {
		return nil, nil, nil
	}
	initCap := int64(proxyBodyPoolTier0)
	if contentLength > 0 {
		initCap = contentLength + 1
		if initCap > maxPreallocProxyBodyBytes {
			initCap = maxPreallocProxyBodyBytes
		}
	}
	if initCap > limit {
		initCap = limit
	}
	poolPtr, buf := acquireProxyBodyBuf(int(initCap))
	lr := io.LimitReader(r, limit)
	for {
		if len(buf) == cap(buf) {
			if int64(len(buf)) >= limit {
				return buf, poolPtr, nil
			}
			newCap := cap(buf) * 2
			if newCap < proxyBodyPoolTier0 {
				newCap = proxyBodyPoolTier0
			}
			if int64(newCap) > limit {
				newCap = int(limit)
			}
			nextPtr, grown := acquireProxyBodyBuf(newCap)
			grown = append(grown, buf...)
			releaseProxyBodyBuf(poolPtr)
			poolPtr = nextPtr
			buf = grown
		}
		maxEnd := cap(buf)
		if rem := limit - int64(len(buf)); int64(maxEnd-len(buf)) > rem {
			maxEnd = len(buf) + int(rem)
		}
		n, err := lr.Read(buf[len(buf):maxEnd])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				return buf, poolPtr, nil
			}
			releaseProxyBodyBuf(poolPtr)
			return nil, nil, err
		}
		if int64(len(buf)) >= limit {
			return buf, poolPtr, nil
		}
	}
}

func readBoundedProxyBody(r io.Reader, contentLength, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, nil
	}
	initCap := int64(4096)
	if contentLength > 0 {
		initCap = contentLength + 1
		if initCap > maxPreallocProxyBodyBytes {
			initCap = maxPreallocProxyBodyBytes
		}
	}
	if initCap > limit {
		initCap = limit
	}
	buf := make([]byte, 0, int(initCap))
	lr := io.LimitReader(r, limit)
	for {
		if len(buf) == cap(buf) {
			if int64(len(buf)) >= limit {
				return buf, nil
			}
			newCap := cap(buf) * 2
			if newCap < 4096 {
				newCap = 4096
			}
			if int64(newCap) > limit {
				newCap = int(limit)
			}
			grown := make([]byte, len(buf), newCap)
			copy(grown, buf)
			buf = grown
		}
		n, err := lr.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				return buf, nil
			}
			return buf, err
		}
	}
}

type rawPromptSegRef struct {
	role    string
	start   int
	end     int
	rawJSON bool
}

type passthroughInspection struct {
	upstreamModel      string
	isStream           bool
	snapRole           string
	snapText           string
	reqOrigTokens      int
	heuristicEst       bool
	trailingTurnSpan   [2]int
	hasTrailingTurn    bool
	sessionCacheKey    string
	sessionSysExcerpt  string
	sessionUserExcerpt string
}

func jsonStringTokenIsBlank(tok []byte) bool {
	if len(tok) <= 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return true
	}
	inner := tok[1 : len(tok)-1]
	for i := 0; i < len(inner); i++ {
		b := inner[i]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		if b == '\\' && i+1 < len(inner) {
			switch inner[i+1] {
			case 'n', 'r', 't', 'f':
				i++
				continue
			case 'u':
				// Conservatively decode to check unicode whitespace.
				s, ok := decodeJSONStringToken(tok)
				return !ok || strings.TrimSpace(s) == ""
			}
			return false
		}
		if b >= 0x80 {
			r, sz := utf8.DecodeRune(inner[i:])
			if r != utf8.RuneError && unicode.IsSpace(r) {
				i += sz - 1
				continue
			}
			return false
		}
		return false
	}
	return true
}

func decodeJSONStringBounded(tok []byte, maxBytes int) (string, bool) {
	return decodeJSONStringBoundedCore(tok, maxBytes, true)
}

func decodeJSONStringTrimmedPrefix(tok []byte, maxBytes int) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' || maxBytes <= 0 {
		return "", false
	}
	inner := tok[1 : len(tok)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		trimmed := bytes.TrimSpace(inner)
		if len(trimmed) == 0 {
			return "", true
		}
		if !utf8.Valid(trimmed) {
			return "", false
		}
		return firstBoundedString(string(trimmed), maxBytes), true
	}
	if len(inner) <= maxBytes*4 {
		s, ok := decodeJSONStringToken(tok)
		if !ok {
			return "", false
		}
		return firstBoundedString(strings.TrimSpace(s), maxBytes), true
	}
	s, ok := decodeJSONStringBoundedCore(tok, maxBytes+64, false)
	if !ok {
		return "", false
	}
	return firstBoundedString(strings.TrimSpace(s), maxBytes), true
}

func decodeRawSegsSessionExcerpt(raw []byte, segs []rawPromptSegRef, maxBytes int) string {
	if len(segs) == 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	for _, seg := range segs {
		if b.Len() >= maxBytes {
			break
		}
		if seg.rawJSON || seg.start >= seg.end || seg.end > len(raw) {
			continue
		}
		rem := maxBytes - b.Len()
		if b.Len() > 0 {
			if rem <= 1 {
				break
			}
			rem--
		}
		txt, ok := decodeJSONStringTrimmedPrefix(raw[seg.start:seg.end], rem)
		if !ok || txt == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(txt)
	}
	return b.String()
}

func computeProxySessionFingerprint(proto, model string, payload map[string]any, passthroughFastOK bool, ptInsp passthroughInspection) [32]byte {
	if payload != nil {
		return computeGuardSessionFingerprint(proto, model, payload)
	}
	if !passthroughFastOK {
		return computeGuardSessionFingerprint(proto, model, nil)
	}
	h := sha256.New()
	_, _ = h.Write([]byte(proto))
	_, _ = h.Write([]byte{0})
	if ptInsp.sessionCacheKey != "" {
		_, _ = h.Write([]byte(ptInsp.sessionCacheKey))
		_, _ = h.Write([]byte{0})
	}
	if ptInsp.sessionSysExcerpt != "" || ptInsp.sessionUserExcerpt != "" {
		_, _ = h.Write([]byte(ptInsp.sessionSysExcerpt))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ptInsp.sessionUserExcerpt))
	} else {
		_, _ = h.Write([]byte(strings.TrimSpace(model)))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func decodeJSONStringBoundedCore(tok []byte, maxBytes int, appendSuffix bool) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' || tok[len(tok)-1] != '"' {
		return "", false
	}
	inner := tok[1 : len(tok)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if maxBytes <= 0 || len(inner) <= maxBytes {
			if utf8.Valid(inner) {
				return string(inner), true
			}
		} else {
			if !appendSuffix || maxBytes <= len(proxyLogTruncSuffix) {
				cut := maxBytes
				for cut > 0 && !utf8.RuneStart(inner[cut]) {
					cut--
				}
				prefix := inner[:cut]
				if utf8.Valid(prefix) {
					return string(prefix), true
				}
			} else {
				cut := maxBytes - len(proxyLogTruncSuffix)
				for cut > 0 && !utf8.RuneStart(inner[cut]) {
					cut--
				}
				prefix := inner[:cut]
				if utf8.Valid(prefix) {
					return string(prefix) + proxyLogTruncSuffix, true
				}
			}
		}
	}
	if maxBytes <= 0 {
		return decodeJSONStringToken(tok)
	}
	initCap := len(inner)
	if initCap > maxBytes+16 {
		initCap = maxBytes + 16
	}
	buf := make([]byte, 0, initCap)
	i := 0
	n := len(inner)
	truncated := false
	for i < n {
		if len(buf) >= maxBytes {
			truncated = true
			break
		}
		b := inner[i]
		if b == '\\' {
			i++
			if i >= n {
				return "", false
			}
			switch inner[i] {
			case '"', '\\', '/':
				buf = append(buf, inner[i])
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
				u1, ok := parseHex4(inner[i : i+4])
				if !ok {
					return "", false
				}
				i += 4
				var r rune
				if utf16.IsSurrogate(u1) {
					if u1 <= 0xDBFF && i+6 <= n && inner[i] == '\\' && inner[i+1] == 'u' {
						u2, ok2 := parseHex4(inner[i+2 : i+6])
						if ok2 && u2 >= 0xDC00 && u2 <= 0xDFFF {
							r = utf16.DecodeRune(u1, u2)
							i += 6
						} else {
							r = utf8.RuneError
						}
					} else {
						r = utf8.RuneError
					}
				} else {
					r = u1
				}
				if len(buf)+utf8.RuneLen(r) > maxBytes {
					truncated = true
					break
				}
				buf = utf8.AppendRune(buf, r)
			default:
				return "", false
			}
			if truncated {
				break
			}
			continue
		}
		if b < utf8.RuneSelf {
			segStart := i
			rem := maxBytes - len(buf)
			limit := i + rem
			if limit > n {
				limit = n
			}
			for i < limit && inner[i] != '\\' && inner[i] < utf8.RuneSelf {
				i++
			}
			buf = append(buf, inner[segStart:i]...)
			continue
		}
		r, size := utf8.DecodeRune(inner[i:])
		if r == utf8.RuneError && size == 1 {
			if len(buf)+3 > maxBytes {
				truncated = true
				break
			}
			buf = append(buf, 0xef, 0xbf, 0xbd)
			i++
		} else {
			if len(buf)+size > maxBytes {
				truncated = true
				break
			}
			buf = append(buf, inner[i:i+size]...)
			i += size
		}
	}
	if truncated && appendSuffix {
		if maxBytes > len(proxyLogTruncSuffix) {
			cut := maxBytes - len(proxyLogTruncSuffix)
			if cut > len(buf) {
				cut = len(buf)
			}
			for cut > 0 && cut < len(buf) && !utf8.RuneStart(buf[cut]) {
				cut--
			}
			buf = append(buf[:cut], proxyLogTruncSuffix...)
		}
	}
	return string(buf), true
}

// scanStrictJSONStringEnd validates and advances past a JSON string starting at
// raw[start] == '"' using SWAR 8-byte scanning (strict RFC 8259 control-char and
// escape validation matching encoding/json.Valid and decodeProxyPayload).
func scanStrictJSONStringEnd(raw []byte, start int) (int, bool) {
	n := len(raw)
	if start >= n || raw[start] != '"' {
		return 0, false
	}
	i := start + 1
	for i < n {
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(raw[i:])
			q := w ^ swarJSONQuote
			bs := w ^ swarJSONBackslash
			mask := (((w - swarJSONCtrl) &^ w) | ((q - swarJSONLo) &^ q) | ((bs - swarJSONLo) &^ bs)) & swarJSONHi
			if mask != 0 {
				i += bits.TrailingZeros64(mask) >> 3
				break
			}
			i += 8
		}
		if i >= n {
			return 0, false
		}
		b := raw[i]
		if b == '"' {
			return i + 1, true
		}
		if b == '\\' {
			i++
			if i >= n {
				return 0, false
			}
			switch raw[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+5 > n || !isJSONHexDigit(raw[i+1]) || !isJSONHexDigit(raw[i+2]) || !isJSONHexDigit(raw[i+3]) || !isJSONHexDigit(raw[i+4]) {
					return 0, false
				}
				i += 5
			default:
				return 0, false
			}
			continue
		}
		if b < 0x20 {
			return 0, false
		}
		i++
	}
	return 0, false
}

// fastSkipValidJSONString advances past a JSON string starting at raw[start] == '"'
// inside a buffer already validated as JSON, using SIMD bytes.IndexByte.
func fastSkipValidJSONString(raw []byte, start int) (int, bool) {
	n := len(raw)
	if start >= n || raw[start] != '"' {
		return 0, false
	}
	pos := start + 1
	for pos < n {
		idx := bytes.IndexByte(raw[pos:], '"')
		if idx < 0 {
			return 0, false
		}
		q := pos + idx
		if q == pos || raw[q-1] != '\\' {
			return q + 1, true
		}
		if q-1 == pos || raw[q-2] != '\\' {
			pos = q + 1
			continue
		}
		bs := 2
		for j := q - 3; j >= pos && raw[j] == '\\'; j-- {
			bs++
		}
		if bs&1 == 0 {
			return q + 1, true
		}
		pos = q + 1
	}
	return 0, false
}

// passthroughScanner walks and strictly validates a JSON payload monotonically in a
// single forward pass without allocating DOM maps/slices or re-scanning large nested arrays.
// When prevalidated is true (re-scanning a subspan already validated by a parent pass),
// strings use SIMD fastSkipValidJSONString without redundant escape re-validation.
type passthroughScanner struct {
	raw          []byte
	pos          int
	depth        int
	prevalidated bool
}

func (s *passthroughScanner) skipWS() {
	raw := s.raw
	n := len(raw)
	p := s.pos
	for p < n {
		switch raw[p] {
		case ' ', '\t', '\r', '\n':
			p++
		default:
			s.pos = p
			return
		}
	}
	s.pos = p
}

func (s *passthroughScanner) scanString() (int, int, bool) {
	start := s.pos
	var (
		end int
		ok  bool
	)
	if s.prevalidated {
		end, ok = fastSkipValidJSONString(s.raw, start)
	} else {
		end, ok = scanStrictJSONStringEnd(s.raw, start)
	}
	if !ok {
		return 0, 0, false
	}
	s.pos = end
	return start, end, true
}

func (s *passthroughScanner) skipValue() bool {
	s.skipWS()
	if s.pos >= len(s.raw) {
		return false
	}
	raw := s.raw
	switch raw[s.pos] {
	case '"':
		var (
			end int
			ok  bool
		)
		if s.prevalidated {
			end, ok = fastSkipValidJSONString(raw, s.pos)
		} else {
			end, ok = scanStrictJSONStringEnd(raw, s.pos)
		}
		if !ok {
			return false
		}
		s.pos = end
		return true
	case '{':
		return s.walkObject(func(_ []byte) bool {
			return s.skipValue()
		})
	case '[':
		return s.walkArray(func() bool {
			return s.skipValue()
		})
	case 't':
		if s.pos+4 <= len(raw) && raw[s.pos+1] == 'r' && raw[s.pos+2] == 'u' && raw[s.pos+3] == 'e' {
			s.pos += 4
			return true
		}
		return false
	case 'f':
		if s.pos+5 <= len(raw) && raw[s.pos+1] == 'a' && raw[s.pos+2] == 'l' && raw[s.pos+3] == 's' && raw[s.pos+4] == 'e' {
			s.pos += 5
			return true
		}
		return false
	case 'n':
		if s.pos+4 <= len(raw) && raw[s.pos+1] == 'u' && raw[s.pos+2] == 'l' && raw[s.pos+3] == 'l' {
			s.pos += 4
			return true
		}
		return false
	default:
		end, ok := skipJSONNumber(raw, s.pos)
		if !ok {
			return false
		}
		s.pos = end
		return true
	}
}

func (s *passthroughScanner) walkObject(fn func(keyTok []byte) bool) bool {
	s.skipWS()
	if s.pos >= len(s.raw) || s.raw[s.pos] != '{' {
		return false
	}
	s.depth++
	if s.depth > maxProxyJSONDepth {
		return false
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.raw) && s.raw[s.pos] == '}' {
		s.pos++
		s.depth--
		return true
	}
	for {
		s.skipWS()
		kStart, kEnd, ok := s.scanString()
		if !ok {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.raw) || s.raw[s.pos] != ':' {
			return false
		}
		s.pos++
		s.skipWS()
		if !fn(s.raw[kStart:kEnd]) {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.raw) {
			return false
		}
		if s.raw[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.raw[s.pos] == '}' {
			s.pos++
			s.depth--
			return true
		}
		return false
	}
}

func (s *passthroughScanner) walkArray(fn func() bool) bool {
	s.skipWS()
	if s.pos >= len(s.raw) || s.raw[s.pos] != '[' {
		return false
	}
	s.depth++
	if s.depth > maxProxyJSONDepth {
		return false
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.raw) && s.raw[s.pos] == ']' {
		s.pos++
		s.depth--
		return true
	}
	for {
		s.skipWS()
		if !fn() {
			return false
		}
		s.skipWS()
		if s.pos >= len(s.raw) {
			return false
		}
		if s.raw[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.raw[s.pos] == ']' {
			s.pos++
			s.depth--
			return true
		}
		return false
	}
}

func jsonKeyEquals(keyTok []byte, want string) bool {
	if len(keyTok) < 2 || keyTok[0] != '"' || keyTok[len(keyTok)-1] != '"' {
		return false
	}
	inner := keyTok[1 : len(keyTok)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return len(inner) == len(want) && string(inner) == want
	}
	dec, ok := decodeJSONStringToken(keyTok)
	return ok && dec == want
}

func (s *passthroughScanner) collectContentValue(role string, exact bool, primaryLen int, out *[]rawPromptSegRef, totalBytes *int64) bool {
	s.skipWS()
	if s.pos >= len(s.raw) {
		return false
	}
	switch s.raw[s.pos] {
	case '"':
		vs, ve, ok := s.scanString()
		if !ok {
			return false
		}
		if !jsonStringTokenIsBlank(s.raw[vs:ve]) {
			*totalBytes += int64(ve - vs - 2)
			if out != nil && (exact || primaryLen == 0) {
				*out = append(*out, rawPromptSegRef{role: role, start: vs, end: ve})
			}
		}
		return true
	case '[':
		return s.walkArray(func() bool {
			if s.pos >= len(s.raw) || s.raw[s.pos] != '{' {
				return s.skipValue()
			}
			var ptS, ptE, txtS, txtE, outS, outE, errS, errE int
			hasPT, hasTxt, hasOut, hasErr := false, false, false, false
			ok := s.walkObject(func(k []byte) bool {
				if jsonKeyEquals(k, "type") {
					if s.pos < len(s.raw) && s.raw[s.pos] == '"' {
						var okS bool
						ptS, ptE, okS = s.scanString()
						hasPT = okS
						return okS
					}
					hasPT = false
					return s.skipValue()
				}
				if jsonKeyEquals(k, "text") {
					if s.pos < len(s.raw) && s.raw[s.pos] == '"' {
						var okS bool
						txtS, txtE, okS = s.scanString()
						hasTxt = okS
						return okS
					}
					hasTxt = false
					return s.skipValue()
				}
				if role == "tool_result" && jsonKeyEquals(k, "stdout") {
					if s.pos < len(s.raw) && s.raw[s.pos] == '"' {
						var okS bool
						outS, outE, okS = s.scanString()
						hasOut = okS
						return okS
					}
					hasOut = false
					return s.skipValue()
				}
				if role == "tool_result" && jsonKeyEquals(k, "stderr") {
					if s.pos < len(s.raw) && s.raw[s.pos] == '"' {
						var okS bool
						errS, errE, okS = s.scanString()
						hasErr = okS
						return okS
					}
					hasErr = false
					return s.skipValue()
				}
				return s.skipValue()
			})
			if !ok {
				return false
			}
			appendSeg := func(ss, se int) {
				if !jsonStringTokenIsBlank(s.raw[ss:se]) {
					*totalBytes += int64(se - ss - 2)
					if out != nil && (exact || primaryLen == 0) {
						*out = append(*out, rawPromptSegRef{role: role, start: ss, end: se})
					}
				}
			}
			if hasPT && hasTxt && (jsonKeyEquals(s.raw[ptS:ptE], "text") || jsonKeyEquals(s.raw[ptS:ptE], "input_text")) {
				appendSeg(txtS, txtE)
			} else if !hasPT && role == "tool_result" {
				if hasOut {
					appendSeg(outS, outE)
				}
				if hasErr {
					appendSeg(errS, errE)
				}
			}
			return true
		})
	default:
		return s.skipValue()
	}
}

func collectRawContentSegsAt(raw []byte, role string, valStart int, exact bool, primaryLen int, out *[]rawPromptSegRef, totalBytes *int64) bool {
	sub := passthroughScanner{raw: raw, pos: valStart, prevalidated: true}
	return sub.collectContentValue(role, exact, primaryLen, out, totalBytes)
}

func decodeRawPromptSegBounded(raw []byte, seg rawPromptSegRef, maxBytes int) string {
	if seg.rawJSON {
		b := raw[seg.start:seg.end]
		if maxBytes > 0 && len(b) > maxBytes {
			return truncateProxyLogText(string(b), maxBytes)
		}
		return string(b)
	}
	s, ok := decodeJSONStringBounded(raw[seg.start:seg.end], maxBytes)
	if !ok {
		return ""
	}
	return s
}

func buildPassthroughSnapshotFromRefs(raw []byte, primary, fallback []rawPromptSegRef) (string, string) {
	segs := primary
	if len(segs) == 0 {
		segs = fallback
	}
	if len(segs) == 0 {
		return "request", "(本次请求不包含可展示的文本提示词，例如仅含图片或工具调用结构)"
	}
	role := segs[0].role
	for _, s := range segs[1:] {
		if s.role != role {
			role = "request"
			break
		}
	}
	if len(segs) == 1 {
		return role, decodeRawPromptSegBounded(raw, segs[0], maxProxyLogTextBytes)
	}

	const sep = "\n\n"
	totalUpper := 0
	for i, s := range segs {
		if i > 0 {
			totalUpper += len(sep)
		}
		segBytes := s.end - s.start
		if !s.rawJSON && segBytes >= 2 {
			segBytes -= 2
		}
		totalUpper += len(s.role) + 3 + segBytes
	}
	if totalUpper <= maxProxyLogTextBytes {
		var b strings.Builder
		b.Grow(totalUpper)
		for i, s := range segs {
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteByte('[')
			b.WriteString(s.role)
			b.WriteString("]\n")
			b.WriteString(decodeRawPromptSegBounded(raw, s, 0))
		}
		return role, b.String()
	}

	headBudget := maxProxyLogTextBytes / 2
	tailBudget := maxProxyLogTextBytes - headBudget - 128
	var headParts []string
	headUsed := 0
	headEnd := 0
	for headEnd < len(segs)-1 {
		s := segs[headEnd]
		prefixLen := len(s.role) + 3
		rem := headBudget - headUsed
		if len(headParts) > 0 {
			rem -= len(sep)
		}
		if rem <= prefixLen {
			if len(headParts) == 0 {
				part := "[" + s.role + "]\n" + decodeRawPromptSegBounded(raw, s, headBudget)
				headParts = append(headParts, truncateProxyLogText(part, headBudget))
				headEnd++
			}
			break
		}
		segMax := rem - prefixLen
		segBytes := s.end - s.start
		if !s.rawJSON && segBytes >= 2 {
			segBytes -= 2
		}
		if segBytes > segMax {
			if len(headParts) == 0 {
				text := decodeRawPromptSegBounded(raw, s, segMax)
				headParts = append(headParts, "["+s.role+"]\n"+text)
				headEnd++
			}
			break
		}
		part := "[" + s.role + "]\n" + decodeRawPromptSegBounded(raw, s, 0)
		extra := len(part)
		if len(headParts) > 0 {
			extra += len(sep)
		}
		if headUsed+extra > headBudget {
			if len(headParts) == 0 {
				headParts = append(headParts, truncateProxyLogText(part, headBudget))
				headEnd++
			}
			break
		}
		headParts = append(headParts, part)
		headUsed += extra
		headEnd++
	}

	var tailPartsRev []string
	tailUsed := 0
	tailStart := len(segs)
	for tailStart > headEnd {
		s := segs[tailStart-1]
		prefixLen := len(s.role) + 3
		rem := tailBudget - tailUsed
		if len(tailPartsRev) > 0 {
			rem -= len(sep)
		}
		if rem <= prefixLen {
			if len(tailPartsRev) == 0 {
				part := "[" + s.role + "]\n" + decodeRawPromptSegBounded(raw, s, tailBudget)
				tailPartsRev = append(tailPartsRev, truncateProxyLogText(part, tailBudget))
				tailStart--
			}
			break
		}
		segMax := rem - prefixLen
		segBytes := s.end - s.start
		if !s.rawJSON && segBytes >= 2 {
			segBytes -= 2
		}
		if segBytes > segMax {
			if len(tailPartsRev) == 0 {
				text := decodeRawPromptSegBounded(raw, s, segMax)
				tailPartsRev = append(tailPartsRev, "["+s.role+"]\n"+text)
				tailStart--
			}
			break
		}
		part := "[" + s.role + "]\n" + decodeRawPromptSegBounded(raw, s, 0)
		extra := len(part)
		if len(tailPartsRev) > 0 {
			extra += len(sep)
		}
		if tailUsed+extra > tailBudget {
			if len(tailPartsRev) == 0 {
				tailPartsRev = append(tailPartsRev, truncateProxyLogText(part, tailBudget))
				tailStart--
			}
			break
		}
		tailPartsRev = append(tailPartsRev, part)
		tailUsed += extra
		tailStart--
	}

	parts := make([]string, 0, len(headParts)+len(tailPartsRev)+1)
	parts = append(parts, headParts...)
	if omitted := tailStart - headEnd; omitted > 0 {
		parts = append(parts, fmt.Sprintf("...[中间省略 %d 条历史文本块]...", omitted))
	}
	for i := len(tailPartsRev) - 1; i >= 0; i-- {
		parts = append(parts, tailPartsRev[i])
	}
	return role, strings.Join(parts, sep)
}

// hasASCIICaseInsensitivePrefix checks whether b starts with lower-case ASCII needle.
func hasASCIICaseInsensitivePrefix(b []byte, lowerNeedle string) bool {
	if len(b) < len(lowerNeedle) {
		return false
	}
	for i := 0; i < len(lowerNeedle); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerNeedle[i] {
			return false
		}
	}
	return true
}

// rawBytesMayContainGuardrailFailure is a zero-allocation conservative pre-check over raw
// JSON bytes (typically only the trailing turn) that returns false ONLY when it is
// mathematically impossible for extractLatestFailureSignal / isToolOutputError /
// isStrongUserErrorTrace to detect a failure (including explicit JSON error flags).
// Any JSON \uXXXX escape conservatively returns true so escaped ASCII markers never bypass.
func rawBytesMayContainGuardrailFailure(b []byte) bool {
	n := len(b)
	for i := 0; i < n; i++ {
		c := b[i]
		if c == '\\' {
			if i+1 < n && b[i+1] == 'u' {
				return true
			}
			continue
		}
		switch c | 0x20 {
		case 'e':
			if hasASCIICaseInsensitivePrefix(b[i:], "err") ||
				hasASCIICaseInsensitivePrefix(b[i:], "exit") ||
				hasASCIICaseInsensitivePrefix(b[i:], "excep") ||
				hasASCIICaseInsensitivePrefix(b[i:], "enoent") ||
				hasASCIICaseInsensitivePrefix(b[i:], "eacces") ||
				hasASCIICaseInsensitivePrefix(b[i:], "econnrefused") ||
				hasASCIICaseInsensitivePrefix(b[i:], "etimedout") {
				return true
			}
		case 'f':
			if hasASCIICaseInsensitivePrefix(b[i:], "fail") ||
				hasASCIICaseInsensitivePrefix(b[i:], "fatal:") ||
				hasASCIICaseInsensitivePrefix(b[i:], "fault") {
				return true
			}
		case 'p':
			if hasASCIICaseInsensitivePrefix(b[i:], "panic:") ||
				hasASCIICaseInsensitivePrefix(b[i:], "permission") {
				return true
			}
		case 't':
			if hasASCIICaseInsensitivePrefix(b[i:], "traceback") {
				return true
			}
		case 'n':
			if hasASCIICaseInsensitivePrefix(b[i:], "no such file") {
				return true
			}
		case 'c':
			if hasASCIICaseInsensitivePrefix(b[i:], "cannot find") {
				return true
			}
		case 'u':
			if hasASCIICaseInsensitivePrefix(b[i:], "undefined:") {
				return true
			}
		}
	}
	return false
}

func isResponsesModelTurnTypeJSONTok(tok []byte) bool {
	return jsonKeyEquals(tok, "function_call") ||
		jsonKeyEquals(tok, "custom_tool_call") ||
		jsonKeyEquals(tok, "local_shell_call") ||
		jsonKeyEquals(tok, "shell_call") ||
		jsonKeyEquals(tok, "apply_patch_call") ||
		jsonKeyEquals(tok, "computer_call") ||
		jsonKeyEquals(tok, "mcp_call")
}

func inspectPassthroughPayload(ctx context.Context, raw []byte, proto string, protoKind protocol.Kind, reqPath, tokenEncoding string) (passthroughInspection, bool) {
	var (
		modelSpan, streamSpan, toolsSpan, cacheKeySpan [2]int
		hasModel, hasStream, hasTools, hasCacheKey     bool
		primary                                        []rawPromptSegRef
		fallback                                       []rawPromptSegRef
		totalBytes                                     int64

		// Per-section slices preserve canonical extractProxyPromptSegments ordering
		// regardless of JSON key order AND support last-key-wins on duplicate top-level keys.
		sysPrimary          []rawPromptSegRef
		sysBytes            int64
		sysSnakePrimary     []rawPromptSegRef
		sysSnakeBytes       int64
		inputPrimary        []rawPromptSegRef
		inputFallback       []rawPromptSegRef
		inputBytes          int64
		msgPrimary          []rawPromptSegRef
		msgFallback         []rawPromptSegRef
		msgBytes            int64
		firstInputSysStart  int
		firstInputSysEnd    int
		firstInputUserStart int
		firstInputUserEnd   int
		firstMsgSysStart    int
		firstMsgSysEnd      int
		firstMsgUserStart   int
		firstMsgUserEnd     int

		// Trailing turn byte spans (items after last assistant/model turn) for zero-decode
		// guardrail loop-detection pre-check on clean passthrough traffic.
		inputTrailStart, inputTrailEnd int
		hasInputTrail                  bool
		msgTrailStart, msgTrailEnd     int
		hasMsgTrail                    bool
	)
	exactCount := len(raw) <= passthroughExactTokenMaxBodyBytes
	sc := passthroughScanner{raw: raw}

	appendStringSeg := func(role string, s, e int, exact bool, primaryLen int, out *[]rawPromptSegRef, bytesOut *int64) {
		if !jsonStringTokenIsBlank(raw[s:e]) {
			*bytesOut += int64(e - s - 2)
			if out != nil && (exact || primaryLen == 0) {
				*out = append(*out, rawPromptSegRef{role: role, start: s, end: e})
			}
		}
	}

	walkAnthropicUserContent := func(sub *passthroughScanner, outPrimary, outFallback *[]rawPromptSegRef, bytesOut *int64) bool {
		if sub.pos >= len(raw) {
			return false
		}
		if raw[sub.pos] == '"' {
			return sub.collectContentValue("user", true, 0, outPrimary, bytesOut)
		}
		if raw[sub.pos] != '[' {
			return sub.skipValue()
		}
		return sub.walkArray(func() bool {
			if sub.pos >= len(raw) || raw[sub.pos] != '{' {
				return sub.skipValue()
			}
			var tS, tE, txtS, txtE, pcS, pcE int
			hasT, hasTxt, hasPC, pcIsStr := false, false, false, false
			ok := sub.walkObject(func(k []byte) bool {
				switch {
				case jsonKeyEquals(k, "type"):
					if sub.pos < len(raw) && raw[sub.pos] == '"' {
						var okS bool
						tS, tE, okS = sub.scanString()
						hasT = okS
						return okS
					}
					hasT = false
					return sub.skipValue()
				case jsonKeyEquals(k, "text"):
					if sub.pos < len(raw) && raw[sub.pos] == '"' {
						var okS bool
						txtS, txtE, okS = sub.scanString()
						hasTxt = okS
						return okS
					}
					hasTxt = false
					return sub.skipValue()
				case jsonKeyEquals(k, "content"):
					if sub.pos < len(raw) && raw[sub.pos] == '"' {
						var okS bool
						pcS, pcE, okS = sub.scanString()
						pcIsStr = okS
						hasPC = okS
						return okS
					}
					pcS = sub.pos
					pcIsStr = false
					hasPC = true
					return sub.skipValue()
				default:
					return sub.skipValue()
				}
			})
			if !ok {
				return false
			}
			if hasT {
				if hasTxt && (jsonKeyEquals(raw[tS:tE], "text") || jsonKeyEquals(raw[tS:tE], "input_text")) {
					appendStringSeg("user", txtS, txtE, true, 0, outPrimary, bytesOut)
				} else if hasPC && jsonKeyEquals(raw[tS:tE], "tool_result") {
					primaryLen := len(sysPrimary) + len(*outPrimary)
					if pcIsStr {
						appendStringSeg("tool_result", pcS, pcE, exactCount, primaryLen, outFallback, bytesOut)
						return true
					}
					return collectRawContentSegsAt(raw, "tool_result", pcS, exactCount, primaryLen, outFallback, bytesOut)
				}
			}
			return true
		})
	}

	walkGeminiPartsArray := func(partsPos int, role string, allowFnResp bool, outPrimary, outFallback *[]rawPromptSegRef, bytesOut *int64) bool {
		ps := passthroughScanner{raw: raw, pos: partsPos, prevalidated: true}
		return ps.walkArray(func() bool {
			if ps.pos >= len(raw) || raw[ps.pos] != '{' {
				return ps.skipValue()
			}
			var txtS, txtE, fnS, fnE, fnSnakeS, fnSnakeE int
			hasTxt, isThought, hasNonText, hasFn, hasFnSnake := false, false, false, false, false
			scanFnResp := func() (int, int, bool, bool) {
				if ps.pos >= len(raw) || raw[ps.pos] != '{' {
					return 0, 0, false, ps.skipValue()
				}
				var rs, re int
				hasR := false
				okObj := ps.walkObject(func(fk []byte) bool {
					if jsonKeyEquals(fk, "response") {
						if ps.pos < len(raw) && raw[ps.pos] == '{' {
							s := ps.pos
							if !ps.skipValue() {
								return false
							}
							rs, re, hasR = s, ps.pos, true
							return true
						}
						hasR = false
						return ps.skipValue()
					}
					return ps.skipValue()
				})
				return rs, re, hasR, okObj
			}
			ok := ps.walkObject(func(pk []byte) bool {
				switch {
				case jsonKeyEquals(pk, "text"):
					if ps.pos < len(raw) && raw[ps.pos] == '"' {
						var okS bool
						txtS, txtE, okS = ps.scanString()
						hasTxt = okS
						return okS
					}
					hasTxt = false
					return ps.skipValue()
				case jsonKeyEquals(pk, "thought"):
					vs := ps.pos
					if !ps.skipValue() {
						return false
					}
					isThought = ps.pos-vs == 4 && string(raw[vs:ps.pos]) == "true"
					return true
				case jsonKeyEquals(pk, "functionResponse"):
					hasNonText = true
					if allowFnResp {
						var okObj bool
						fnS, fnE, hasFn, okObj = scanFnResp()
						return okObj
					}
					return ps.skipValue()
				case jsonKeyEquals(pk, "function_response"):
					hasNonText = true
					if allowFnResp {
						var okObj bool
						fnSnakeS, fnSnakeE, hasFnSnake, okObj = scanFnResp()
						return okObj
					}
					return ps.skipValue()
				case jsonKeyEquals(pk, "inlineData"), jsonKeyEquals(pk, "inline_data"),
					jsonKeyEquals(pk, "fileData"), jsonKeyEquals(pk, "file_data"),
					jsonKeyEquals(pk, "functionCall"), jsonKeyEquals(pk, "function_call"),
					jsonKeyEquals(pk, "executableCode"), jsonKeyEquals(pk, "executable_code"),
					jsonKeyEquals(pk, "codeExecutionResult"), jsonKeyEquals(pk, "code_execution_result"),
					jsonKeyEquals(pk, "thoughtSignature"), jsonKeyEquals(pk, "thought_signature"):
					hasNonText = true
					return ps.skipValue()
				default:
					return ps.skipValue()
				}
			})
			if !ok {
				return false
			}
			if hasTxt && !isThought && !hasNonText {
				appendStringSeg(role, txtS, txtE, true, 0, outPrimary, bytesOut)
				return true
			}
			if allowFnResp && (hasFn || hasFnSnake) {
				respS, respE := fnS, fnE
				if !hasFn {
					respS, respE = fnSnakeS, fnSnakeE
				}
				*bytesOut += int64(respE - respS)
				if outFallback != nil && (exactCount || len(sysPrimary)+len(sysSnakePrimary)+len(*outPrimary) == 0) {
					*outFallback = append(*outFallback, rawPromptSegRef{role: "tool_result", start: respS, end: respE, rawJSON: true})
				}
			}
			return true
		})
	}

	walkGeminiParts := func(sub *passthroughScanner, role string, allowFnResp bool, outPrimary, outFallback *[]rawPromptSegRef, bytesOut *int64) bool {
		var partsPos int
		hasParts := false
		if !sub.walkObject(func(k []byte) bool {
			if jsonKeyEquals(k, "parts") {
				if sub.pos < len(raw) && raw[sub.pos] == '[' {
					partsPos = sub.pos
					hasParts = true
				} else {
					hasParts = false
				}
				return sub.skipValue()
			}
			return sub.skipValue()
		}) {
			return false
		}
		if hasParts {
			return walkGeminiPartsArray(partsPos, role, allowFnResp, outPrimary, outFallback, bytesOut)
		}
		return true
	}

	topOK := sc.walkObject(func(k []byte) bool {
		switch {
		case jsonKeyEquals(k, "model"):
			vs := sc.pos
			if !sc.skipValue() {
				return false
			}
			modelSpan, hasModel = [2]int{vs, sc.pos}, true
			return true
		case jsonKeyEquals(k, "stream"):
			vs := sc.pos
			if !sc.skipValue() {
				return false
			}
			streamSpan, hasStream = [2]int{vs, sc.pos}, true
			return true
		case jsonKeyEquals(k, "tools"):
			vs := sc.pos
			if !sc.skipValue() {
				return false
			}
			toolsSpan, hasTools = [2]int{vs, sc.pos}, true
			return true
		case jsonKeyEquals(k, "prompt_cache_key"):
			vs := sc.pos
			if !sc.skipValue() {
				return false
			}
			cacheKeySpan, hasCacheKey = [2]int{vs, sc.pos}, true
			return true
		case proto == "anthropic" && jsonKeyEquals(k, "system"):
			sysPrimary = sysPrimary[:0]
			sysBytes = 0
			return sc.collectContentValue("system", true, 0, &sysPrimary, &sysBytes)
		case proto == "anthropic" && jsonKeyEquals(k, "messages"):
			msgPrimary = msgPrimary[:0]
			msgFallback = msgFallback[:0]
			msgBytes = 0
			firstMsgUserStart, firstMsgUserEnd = 0, 0
			msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
			if sc.pos >= len(raw) || raw[sc.pos] != '[' {
				return sc.skipValue()
			}
			return sc.walkArray(func() bool {
				elemStart := sc.pos
				if sc.pos >= len(raw) || raw[sc.pos] != '{' {
					if !sc.skipValue() {
						return false
					}
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = sc.pos
					return true
				}
				var rS, rE, cS, cE int
				hasR, hasC, cIsStr := false, false, false
				ok := sc.walkObject(func(mk []byte) bool {
					switch {
					case jsonKeyEquals(mk, "role"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							rS, rE, okS = sc.scanString()
							hasR = okS
							return okS
						}
						hasR = false
						return sc.skipValue()
					case jsonKeyEquals(mk, "content"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							cS, cE, okS = sc.scanString()
							cIsStr = okS
							hasC = okS
							return okS
						}
						cS = sc.pos
						cIsStr = false
						hasC = true
						return sc.skipValue()
					default:
						return sc.skipValue()
					}
				})
				if !ok {
					return false
				}
				elemEnd := sc.pos
				if hasR && jsonKeyEquals(raw[rS:rE], "assistant") {
					msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
				} else {
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = elemEnd
				}
				if hasR && hasC && jsonKeyEquals(raw[rS:rE], "user") {
					prevLen := len(msgPrimary)
					if cIsStr {
						appendStringSeg("user", cS, cE, true, 0, &msgPrimary, &msgBytes)
						if firstMsgUserEnd == 0 && len(msgPrimary) > prevLen {
							firstMsgUserStart, firstMsgUserEnd = prevLen, len(msgPrimary)
						}
						return true
					}
					sub := passthroughScanner{raw: raw, pos: cS, prevalidated: true}
					if !walkAnthropicUserContent(&sub, &msgPrimary, &msgFallback, &msgBytes) {
						return false
					}
					if firstMsgUserEnd == 0 && len(msgPrimary) > prevLen {
						firstMsgUserStart, firstMsgUserEnd = prevLen, len(msgPrimary)
					}
					return true
				}
				return true
			})
		case proto == "gemini" && jsonKeyEquals(k, "systemInstruction"):
			sysPrimary = sysPrimary[:0]
			sysBytes = 0
			if sc.pos < len(raw) && raw[sc.pos] == '{' {
				return walkGeminiParts(&sc, "system", false, &sysPrimary, nil, &sysBytes)
			}
			return sc.skipValue()
		case proto == "gemini" && jsonKeyEquals(k, "system_instruction"):
			sysSnakePrimary = sysSnakePrimary[:0]
			sysSnakeBytes = 0
			if sc.pos < len(raw) && raw[sc.pos] == '{' {
				return walkGeminiParts(&sc, "system", false, &sysSnakePrimary, nil, &sysSnakeBytes)
			}
			return sc.skipValue()
		case proto == "gemini" && jsonKeyEquals(k, "contents"):
			msgPrimary = msgPrimary[:0]
			msgFallback = msgFallback[:0]
			msgBytes = 0
			firstMsgUserStart, firstMsgUserEnd = 0, 0
			msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
			if sc.pos >= len(raw) || raw[sc.pos] != '[' {
				return sc.skipValue()
			}
			return sc.walkArray(func() bool {
				elemStart := sc.pos
				if sc.pos >= len(raw) || raw[sc.pos] != '{' {
					if !sc.skipValue() {
						return false
					}
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = sc.pos
					return true
				}
				var rS, rE, partsPos int
				hasR, hasParts := false, false
				if !sc.walkObject(func(ck []byte) bool {
					switch {
					case jsonKeyEquals(ck, "role"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							rS, rE, okS = sc.scanString()
							hasR = okS
							return okS
						}
						hasR = false
						return sc.skipValue()
					case jsonKeyEquals(ck, "parts"):
						if sc.pos < len(raw) && raw[sc.pos] == '[' {
							partsPos = sc.pos
							hasParts = true
						} else {
							hasParts = false
						}
						return sc.skipValue()
					default:
						return sc.skipValue()
					}
				}) {
					return false
				}
				elemEnd := sc.pos
				if hasR && (jsonKeyEquals(raw[rS:rE], "model") || jsonKeyEquals(raw[rS:rE], "assistant")) {
					msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
				} else {
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = elemEnd
				}
				if hasR && !jsonKeyEquals(raw[rS:rE], "") && !jsonKeyEquals(raw[rS:rE], "user") {
					return true
				}
				if hasParts {
					prevLen := len(msgPrimary)
					if !walkGeminiPartsArray(partsPos, "user", true, &msgPrimary, &msgFallback, &msgBytes) {
						return false
					}
					if firstMsgUserEnd == 0 && len(msgPrimary) > prevLen {
						firstMsgUserStart, firstMsgUserEnd = prevLen, len(msgPrimary)
					}
				}
				return true
			})
		case proto != "anthropic" && proto != "gemini" && jsonKeyEquals(k, "instructions"):
			sysPrimary = sysPrimary[:0]
			sysBytes = 0
			if sc.pos < len(raw) && raw[sc.pos] == '"' {
				return sc.collectContentValue("system", true, 0, &sysPrimary, &sysBytes)
			}
			return sc.skipValue()
		case proto != "anthropic" && proto != "gemini" && jsonKeyEquals(k, "input"):
			inputPrimary = inputPrimary[:0]
			inputFallback = inputFallback[:0]
			inputBytes = 0
			firstInputSysStart, firstInputSysEnd = 0, 0
			firstInputUserStart, firstInputUserEnd = 0, 0
			inputTrailStart, inputTrailEnd, hasInputTrail = 0, 0, false
			if sc.pos < len(raw) && raw[sc.pos] == '"' {
				strStart := sc.pos
				if !sc.collectContentValue("user", true, 0, &inputPrimary, &inputBytes) {
					return false
				}
				if len(inputPrimary) > 0 {
					firstInputUserStart, firstInputUserEnd = 0, len(inputPrimary)
				}
				inputTrailStart, inputTrailEnd, hasInputTrail = strStart, sc.pos, true
				return true
			}
			if sc.pos >= len(raw) || raw[sc.pos] != '[' {
				return sc.skipValue()
			}
			return sc.walkArray(func() bool {
				elemStart := sc.pos
				if sc.pos >= len(raw) || raw[sc.pos] != '{' {
					if !sc.skipValue() {
						return false
					}
					if !hasInputTrail {
						inputTrailStart = elemStart
						hasInputTrail = true
					}
					inputTrailEnd = sc.pos
					return true
				}
				var tS, tE, rS, rE, cS, cE, oS, oE int
				hasT, hasR, hasC, cIsStr, hasO, oIsStr := false, false, false, false, false, false
				ok := sc.walkObject(func(ik []byte) bool {
					switch {
					case jsonKeyEquals(ik, "type"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							tS, tE, okS = sc.scanString()
							hasT = okS
							return okS
						}
						hasT = false
						return sc.skipValue()
					case jsonKeyEquals(ik, "role"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							rS, rE, okS = sc.scanString()
							hasR = okS
							return okS
						}
						hasR = false
						return sc.skipValue()
					case jsonKeyEquals(ik, "content"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							cS, cE, okS = sc.scanString()
							cIsStr = okS
							hasC = okS
							return okS
						}
						cS = sc.pos
						cIsStr = false
						hasC = true
						return sc.skipValue()
					case jsonKeyEquals(ik, "output"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							oS, oE, okS = sc.scanString()
							oIsStr = okS
							hasO = okS
							return okS
						}
						oS = sc.pos
						oIsStr = false
						hasO = true
						return sc.skipValue()
					default:
						return sc.skipValue()
					}
				})
				if !ok {
					return false
				}
				elemEnd := sc.pos
				if (hasT && isResponsesModelTurnTypeJSONTok(raw[tS:tE])) || (hasR && jsonKeyEquals(raw[rS:rE], "assistant")) {
					inputTrailStart, inputTrailEnd, hasInputTrail = 0, 0, false
				} else {
					if !hasInputTrail {
						inputTrailStart = elemStart
						hasInputTrail = true
					}
					inputTrailEnd = elemEnd
				}
				if hasT && (jsonKeyEquals(raw[tS:tE], "function_call_output") ||
					jsonKeyEquals(raw[tS:tE], "local_shell_call_output") ||
					jsonKeyEquals(raw[tS:tE], "shell_call_output") ||
					jsonKeyEquals(raw[tS:tE], "custom_tool_call_output") ||
					jsonKeyEquals(raw[tS:tE], "apply_patch_call_output") ||
					jsonKeyEquals(raw[tS:tE], "mcp_call")) {
					if hasO {
						primaryLen := len(sysPrimary) + len(inputPrimary) + len(msgPrimary)
						if oIsStr {
							appendStringSeg("tool_result", oS, oE, exactCount, primaryLen, &inputFallback, &inputBytes)
							return true
						}
						return collectRawContentSegsAt(raw, "tool_result", oS, exactCount, primaryLen, &inputFallback, &inputBytes)
					}
					return true
				}
				if hasT && !jsonKeyEquals(raw[tS:tE], "") && !jsonKeyEquals(raw[tS:tE], "message") {
					return true
				}
				if hasR && hasC {
					var role string
					switch {
					case jsonKeyEquals(raw[rS:rE], "system"):
						role = "system"
					case jsonKeyEquals(raw[rS:rE], "developer"):
						role = "developer"
					case jsonKeyEquals(raw[rS:rE], "user"):
						role = "user"
					}
					if role != "" {
						prevLen := len(inputPrimary)
						if cIsStr {
							appendStringSeg(role, cS, cE, true, 0, &inputPrimary, &inputBytes)
						} else if !collectRawContentSegsAt(raw, role, cS, true, 0, &inputPrimary, &inputBytes) {
							return false
						}
						if len(inputPrimary) > prevLen {
							if (role == "system" || role == "developer") && firstInputSysEnd == 0 {
								firstInputSysStart, firstInputSysEnd = prevLen, len(inputPrimary)
							} else if role == "user" && firstInputUserEnd == 0 {
								firstInputUserStart, firstInputUserEnd = prevLen, len(inputPrimary)
							}
						}
						return true
					}
				}
				return true
			})
		case proto != "anthropic" && proto != "gemini" && jsonKeyEquals(k, "messages"):
			msgPrimary = msgPrimary[:0]
			msgFallback = msgFallback[:0]
			msgBytes = 0
			firstMsgSysStart, firstMsgSysEnd = 0, 0
			firstMsgUserStart, firstMsgUserEnd = 0, 0
			msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
			if sc.pos >= len(raw) || raw[sc.pos] != '[' {
				return sc.skipValue()
			}
			return sc.walkArray(func() bool {
				elemStart := sc.pos
				if sc.pos >= len(raw) || raw[sc.pos] != '{' {
					if !sc.skipValue() {
						return false
					}
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = sc.pos
					return true
				}
				var rS, rE, cS, cE int
				hasR, hasC, cIsStr := false, false, false
				ok := sc.walkObject(func(mk []byte) bool {
					switch {
					case jsonKeyEquals(mk, "role"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							rS, rE, okS = sc.scanString()
							hasR = okS
							return okS
						}
						hasR = false
						return sc.skipValue()
					case jsonKeyEquals(mk, "content"):
						if sc.pos < len(raw) && raw[sc.pos] == '"' {
							var okS bool
							cS, cE, okS = sc.scanString()
							cIsStr = okS
							hasC = okS
							return okS
						}
						cS = sc.pos
						cIsStr = false
						hasC = true
						return sc.skipValue()
					default:
						return sc.skipValue()
					}
				})
				if !ok {
					return false
				}
				elemEnd := sc.pos
				if hasR && jsonKeyEquals(raw[rS:rE], "assistant") {
					msgTrailStart, msgTrailEnd, hasMsgTrail = 0, 0, false
				} else {
					if !hasMsgTrail {
						msgTrailStart = elemStart
						hasMsgTrail = true
					}
					msgTrailEnd = elemEnd
				}
				if hasR && hasC {
					switch {
					case jsonKeyEquals(raw[rS:rE], "system"), jsonKeyEquals(raw[rS:rE], "developer"):
						role := "system"
						if jsonKeyEquals(raw[rS:rE], "developer") {
							role = "developer"
						}
						prevLen := len(msgPrimary)
						if cIsStr {
							appendStringSeg(role, cS, cE, true, 0, &msgPrimary, &msgBytes)
						} else if !collectRawContentSegsAt(raw, role, cS, true, 0, &msgPrimary, &msgBytes) {
							return false
						}
						if firstMsgSysEnd == 0 && len(msgPrimary) > prevLen {
							firstMsgSysStart, firstMsgSysEnd = prevLen, len(msgPrimary)
						}
						return true
					case jsonKeyEquals(raw[rS:rE], "user"):
						prevLen := len(msgPrimary)
						if cIsStr {
							appendStringSeg("user", cS, cE, true, 0, &msgPrimary, &msgBytes)
						} else if !collectRawContentSegsAt(raw, "user", cS, true, 0, &msgPrimary, &msgBytes) {
							return false
						}
						if firstMsgUserEnd == 0 && len(msgPrimary) > prevLen {
							firstMsgUserStart, firstMsgUserEnd = prevLen, len(msgPrimary)
						}
						return true
					case jsonKeyEquals(raw[rS:rE], "tool"):
						primaryLen := len(sysPrimary) + len(inputPrimary) + len(msgPrimary)
						if cIsStr {
							appendStringSeg("tool_result", cS, cE, exactCount, primaryLen, &msgFallback, &msgBytes)
							return true
						}
						return collectRawContentSegsAt(raw, "tool_result", cS, exactCount, primaryLen, &msgFallback, &msgBytes)
					}
				}
				return true
			})
		default:
			return sc.skipValue()
		}
	})
	if !topOK {
		return passthroughInspection{}, false
	}
	sc.skipWS()
	if sc.pos != len(raw) {
		return passthroughInspection{}, false
	}

	// Merge section slices in canonical extractProxyPromptSegments order (zero-copy in common single-section case).
	totalBytes = sysBytes + sysSnakeBytes + inputBytes + msgBytes
	switch {
	case len(sysPrimary) == 0 && len(sysSnakePrimary) == 0 && len(inputPrimary) == 0:
		primary = msgPrimary
	case len(sysSnakePrimary) == 0 && len(inputPrimary) == 0 && len(msgPrimary) == 0:
		primary = sysPrimary
	case len(sysPrimary) == 0 && len(sysSnakePrimary) == 0 && len(msgPrimary) == 0:
		primary = inputPrimary
	default:
		primary = make([]rawPromptSegRef, 0, len(sysPrimary)+len(sysSnakePrimary)+len(inputPrimary)+len(msgPrimary))
		primary = append(primary, sysPrimary...)
		primary = append(primary, sysSnakePrimary...)
		primary = append(primary, inputPrimary...)
		primary = append(primary, msgPrimary...)
	}
	if len(inputFallback) == 0 {
		fallback = msgFallback
	} else if len(msgFallback) == 0 {
		fallback = inputFallback
	} else {
		fallback = append(inputFallback, msgFallback...)
	}

	var out passthroughInspection
	if hasCacheKey && raw[cacheKeySpan[0]] == '"' {
		if ck, ok := decodeJSONStringTrimmedPrefix(raw[cacheKeySpan[0]:cacheKeySpan[1]], 128); ok {
			out.sessionCacheKey = ck
		}
	}
	var sessionSysSegs, sessionUserSegs []rawPromptSegRef
	switch {
	case proto == "anthropic":
		sessionSysSegs = sysPrimary
		sessionUserSegs = msgPrimary[firstMsgUserStart:firstMsgUserEnd]
	case proto == "gemini":
		if len(sysPrimary) > 0 {
			sessionSysSegs = sysPrimary
		} else {
			sessionSysSegs = sysSnakePrimary
		}
		sessionUserSegs = msgPrimary[firstMsgUserStart:firstMsgUserEnd]
	case protoKind == protocol.KindResponses:
		if len(sysPrimary) > 0 {
			sessionSysSegs = sysPrimary
		} else {
			sessionSysSegs = inputPrimary[firstInputSysStart:firstInputSysEnd]
		}
		sessionUserSegs = inputPrimary[firstInputUserStart:firstInputUserEnd]
	default:
		sessionSysSegs = msgPrimary[firstMsgSysStart:firstMsgSysEnd]
		sessionUserSegs = msgPrimary[firstMsgUserStart:firstMsgUserEnd]
	}
	out.sessionSysExcerpt = decodeRawSegsSessionExcerpt(raw, sessionSysSegs, maxMCPSessionExcerptBytes)
	out.sessionUserExcerpt = decodeRawSegsSessionExcerpt(raw, sessionUserSegs, maxMCPSessionExcerptBytes)

	if protoKind == protocol.KindResponses {
		out.trailingTurnSpan = [2]int{inputTrailStart, inputTrailEnd}
		out.hasTrailingTurn = hasInputTrail
	} else {
		out.trailingTurnSpan = [2]int{msgTrailStart, msgTrailEnd}
		out.hasTrailingTurn = hasMsgTrail
	}
	if protoKind == protocol.KindGemini {
		out.upstreamModel = protocol.For(protoKind).ExtractModel(nil, reqPath)
	}
	if out.upstreamModel == "" && hasModel && raw[modelSpan[0]] == '"' {
		if m, ok := decodeJSONStringToken(raw[modelSpan[0]:modelSpan[1]]); ok {
			out.upstreamModel = strings.TrimSpace(m)
		}
	}
	if hasStream && streamSpan[1]-streamSpan[0] == 4 && string(raw[streamSpan[0]:streamSpan[1]]) == "true" {
		out.isStream = true
	}
	if !out.isStream && isGeminiStreamGeneratePath(reqPath) {
		out.isStream = true
	}

	out.snapRole, out.snapText = buildPassthroughSnapshotFromRefs(raw, primary, fallback)

	hasNonEmptyTools := false
	if hasTools && raw[toolsSpan[0]] == '[' {
		if next := skipJSONWhitespace(raw, toolsSpan[0]+1); next < toolsSpan[1] && raw[next] != ']' {
			hasNonEmptyTools = true
		}
	}

	if exactCount {
		totalTok := 0
		for _, s := range primary {
			if txt := decodeRawPromptSegBounded(raw, s, 0); txt != "" {
				totalTok += countProxyTokensContext(ctx, txt, tokenEncoding)
			}
		}
		for _, s := range fallback {
			if txt := decodeRawPromptSegBounded(raw, s, 0); txt != "" {
				totalTok += countProxyTokensContext(ctx, txt, tokenEncoding)
			}
		}
		if hasNonEmptyTools {
			toolsBytes := raw[toolsSpan[0]:toolsSpan[1]]
			toolsHash := sha256.Sum256(toolsBytes)
			key := toolRawTokenKey{
				toolsHash: toolsHash,
				encoding:  normalizeTokenEncoding(tokenEncoding),
			}
			if cached, ok := toolRawTokenCache.Get(key); ok && cached > 0 {
				totalTok += cached
			} else {
				tok := countProxyTokensContext(ctx, string(toolsBytes), tokenEncoding)
				if tok > 0 {
					toolRawTokenCache.Put(key, tok, toolSchemaArtifactTTL)
					totalTok += tok
				}
			}
		}
		out.reqOrigTokens = totalTok
		out.heuristicEst = false
	} else {
		if hasNonEmptyTools {
			totalBytes += int64(toolsSpan[1] - toolsSpan[0])
		}
		if totalBytes > 0 {
			out.reqOrigTokens = int((totalBytes + 3) / 4)
			if out.reqOrigTokens < 1 {
				out.reqOrigTokens = 1
			}
		}
		out.heuristicEst = true
	}
	return out, true
}

type fastJSONReplacementSpan struct {
	start     int
	end       int
	hasNewStr bool
	newStr    string
	encoded   []byte
}

// patchProxyRawBodyWithSpansFastAlloc splices string leaf patches and pre-encoded raw JSON
// value spans into raw in one SWAR pass, verifying oldValue against a pooled scratch buffer
// (zero encoding/json.Unmarshal calls) and streaming escaped replacement strings directly into
// the single pooled output buffer (zero per-patch []byte allocations).
// Preserves exact safety parity with patchJSONRawBodyWithSpansAlloc (duplicate key rejection,
// depth bounds, exact oldValue verification, non-overlapping spans, trailing whitespace check).
func patchProxyRawBodyWithSpansFastAlloc(raw []byte, patches []jsonStringPatch, extra []jsonRawSpanPatch, alloc func(int) (*[]byte, []byte)) ([]byte, *[]byte, bool) {
	if len(raw) == 0 || (len(patches) == 0 && len(extra) == 0) {
		return nil, nil, false
	}
	totalSpans := len(patches) + len(extra)
	var spanBacking [16]fastJSONReplacementSpan
	var spans []fastJSONReplacementSpan
	if totalSpans <= len(spanBacking) {
		spans = spanBacking[:0]
	} else {
		spans = make([]fastJSONReplacementSpan, 0, totalSpans)
	}
	if len(patches) > 0 {
		var pendingBacking [16]jsonStringPatch
		var pending []jsonStringPatch
		if len(patches) <= len(pendingBacking) {
			pending = pendingBacking[:0]
		} else {
			pending = make([]jsonStringPatch, 0, len(patches))
		}
		for _, p := range patches {
			if len(p.path) == 0 || len(p.path) > maxJSONPatchDepth {
				return nil, nil, false
			}
			pending = append(pending, p)
		}
		pos := skipJSONWhitespace(raw, 0)
		if pos >= len(raw) {
			return nil, nil, false
		}
		bufPtr := proxyJSONParserBufPool.Get().(*[]byte)
		parser := proxyJSONParser{raw: raw, buf: (*bufPtr)[:0]}
		defer func() {
			if cap(parser.buf) <= maxPooledJSONParserBufCap {
				*bufPtr = parser.buf[:0]
				proxyJSONParserBufPool.Put(bufPtr)
			}
		}()
		nextPos, ok := collectFastJSONPatchSpans(&parser, pos, pending, 0, 0, &spans)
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
		spans = append(spans, fastJSONReplacementSpan{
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
	estDelta := 0
	prevEnd := 0
	for i := range spans {
		sp := spans[i]
		if sp.start < prevEnd || sp.end < sp.start || sp.end > len(raw) {
			return nil, nil, false
		}
		prevEnd = sp.end
		var encEst int
		if sp.hasNewStr {
			encEst = len(sp.newStr) + len(sp.newStr)/8 + 16
		} else {
			encEst = len(sp.encoded)
		}
		estDelta += encEst - (sp.end - sp.start)
	}
	outCap := len(raw) + estDelta
	if outCap < len(raw) && len(patches) > 0 {
		// Keep capacity at least max(outCap, len(raw)/2) so escaping never triggers unnecessary growth.
		if outCap < 0 {
			outCap = len(raw)
		}
	}
	if outCap < 0 {
		return nil, nil, false
	}
	var (
		poolBuf *[]byte
		out     []byte
	)
	if alloc != nil {
		poolBuf, out = alloc(outCap)
	} else {
		out = make([]byte, 0, outCap)
	}
	cursor := 0
	for i := range spans {
		sp := spans[i]
		out = append(out, raw[cursor:sp.start]...)
		if sp.hasNewStr {
			out = appendProxyJSONString(out, sp.newStr)
		} else {
			out = append(out, sp.encoded...)
		}
		cursor = sp.end
	}
	out = append(out, raw[cursor:]...)
	if poolBuf != nil && len(out) > cap(*poolBuf) {
		releaseProxyBodyBuf(poolBuf)
		poolBuf = nil
	}
	return out, poolBuf, true
}

func collectFastJSONPatchSpans(p *proxyJSONParser, pos int, pending []jsonStringPatch, stepIdx, depth int, out *[]fastJSONReplacementSpan) (int, bool) {
	if depth > maxJSONPatchDepth {
		return 0, false
	}
	raw := p.raw
	pos = skipJSONWhitespace(raw, pos)
	if pos >= len(raw) {
		return 0, false
	}
	leafCount := 0
	for i := range pending {
		if stepIdx == len(pending[i].path) {
			leafCount++
		}
	}
	if leafCount > 0 {
		if leafCount != 1 || len(pending) != 1 {
			return 0, false
		}
		if raw[pos] != '"' {
			return 0, false
		}
		p.pos = pos
		actualBytes, err := p.parseStringBytes()
		if err != nil {
			return 0, false
		}
		oldVal := pending[0].oldValue
		if len(actualBytes) != len(oldVal) || string(actualBytes) != oldVal {
			return 0, false
		}
		*out = append(*out, fastJSONReplacementSpan{
			start:     pos,
			end:       p.pos,
			hasNewStr: true,
			newStr:    pending[0].newValue,
		})
		return p.pos, true
	}

	wantArray := false
	wantObject := false
	for i := range pending {
		if pending[i].path[stepIdx].isIndex {
			wantArray = true
		} else {
			wantObject = true
		}
	}
	if wantArray && wantObject {
		return 0, false
	}
	if wantObject {
		return collectFastObjectPatchSpans(p, pos, pending, stepIdx, depth, out)
	}
	return collectFastArrayPatchSpans(p, pos, pending, stepIdx, depth, out)
}

func collectFastObjectPatchSpans(p *proxyJSONParser, pos int, pending []jsonStringPatch, stepIdx, depth int, out *[]fastJSONReplacementSpan) (int, bool) {
	raw := p.raw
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

	singlePatch := len(pending) == 1
	singleKey := ""
	if singlePatch {
		singleKey = pending[0].path[stepIdx].key
	}
	matchedPatches := 0
	for {
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) || raw[pos] != '"' {
			return 0, false
		}
		p.pos = pos
		key, err := p.parseString()
		if err != nil || !addSeenKey(key) {
			return 0, false
		}
		pos = skipJSONWhitespace(raw, p.pos)
		if pos >= len(raw) || raw[pos] != ':' {
			return 0, false
		}
		pos = skipJSONWhitespace(raw, pos+1)
		if pos >= len(raw) {
			return 0, false
		}

		if singlePatch {
			if key == singleKey {
				nextPos, ok := collectFastJSONPatchSpans(p, pos, pending, stepIdx+1, depth+1, out)
				if !ok {
					return 0, false
				}
				matchedPatches++
				pos = nextPos
			} else {
				sc := passthroughScanner{raw: raw, pos: pos, prevalidated: true}
				if !sc.skipValue() {
					return 0, false
				}
				pos = sc.pos
			}
		} else {
			var subBacking [8]jsonStringPatch
			subPending := subBacking[:0]
			for i := range pending {
				if !pending[i].path[stepIdx].isIndex && pending[i].path[stepIdx].key == key {
					subPending = append(subPending, pending[i])
				}
			}
			if len(subPending) > 0 {
				nextPos, ok := collectFastJSONPatchSpans(p, pos, subPending, stepIdx+1, depth+1, out)
				if !ok {
					return 0, false
				}
				matchedPatches += len(subPending)
				pos = nextPos
			} else {
				sc := passthroughScanner{raw: raw, pos: pos, prevalidated: true}
				if !sc.skipValue() {
					return 0, false
				}
				pos = sc.pos
			}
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

func collectFastArrayPatchSpans(p *proxyJSONParser, pos int, pending []jsonStringPatch, stepIdx, depth int, out *[]fastJSONReplacementSpan) (int, bool) {
	raw := p.raw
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

	sorted := pending
	for i := range pending {
		if pending[i].path[stepIdx].index < 0 {
			return 0, false
		}
	}
	if len(pending) > 1 {
		alreadySorted := true
		for i := 1; i < len(pending); i++ {
			if pending[i].path[stepIdx].index < pending[i-1].path[stepIdx].index {
				alreadySorted = false
				break
			}
		}
		if !alreadySorted {
			slices.SortFunc(sorted, func(a, b jsonStringPatch) int {
				return a.path[stepIdx].index - b.path[stepIdx].index
			})
		}
	}

	idx := 0
	pi := 0
	matchedPatches := 0
	for {
		pos = skipJSONWhitespace(raw, pos)
		if pos >= len(raw) {
			return 0, false
		}
		if pi < len(sorted) && sorted[pi].path[stepIdx].index == idx {
			endPI := pi + 1
			for endPI < len(sorted) && sorted[endPI].path[stepIdx].index == idx {
				endPI++
			}
			nextPos, ok := collectFastJSONPatchSpans(p, pos, sorted[pi:endPI], stepIdx+1, depth+1, out)
			if !ok {
				return 0, false
			}
			matchedPatches += endPI - pi
			pi = endPI
			pos = nextPos
		} else {
			sc := passthroughScanner{raw: raw, pos: pos, prevalidated: true}
			if !sc.skipValue() {
				return 0, false
			}
			pos = sc.pos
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
			return pos + 1, matchedPatches == len(sorted)
		}
		return 0, false
	}
}

func handleStructuredProxy(w http.ResponseWriter, r *http.Request, adapter proxyProtocolAdapter) {
	reqStartedAt := time.Now()
	requestID := fmt.Sprintf("req-%d-%d", reqStartedAt.UnixNano(), proxyLogSequence.Add(1))
	protoKind := protocol.NormalizeKind(adapter.protocol)
	if strings.TrimRight(r.URL.Path, "/") == "/v1/responses" {
		protoKind = protocol.KindResponses
	}
	routeProto := adapter.protocol
	if protoKind == protocol.KindResponses {
		routeProto = "responses"
	}
	clientName := protocol.DetectClient(r, protoKind)
	proxyMetrics.requestsTotal.Add(1)
	if r.Method != http.MethodPost {
		writeProxyError(w, adapter.protocol, http.StatusMethodNotAllowed, "invalid_request_error", "Method Not Allowed")
		return
	}
	// Reject unauthenticated requests before reading or JSON-decoding the body.
	if !adapter.hasCallerAuth(r) {
		writeProxyError(w, adapter.protocol, http.StatusUnauthorized, "authentication_error", adapter.missingAuthMessage)
		return
	}
	probeCap := proxyProbeCaptureFromContext(r.Context())
	if probeCap == nil {
		if err := rejectDisallowedLANUpstreamHeader(r); err != nil {
			writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	}

	handleGuardrailHardBlock := func(guardProfile Profile, model, rLogName, reqMode string, dec GuardrailDecision, sessionFP [32]byte) {
		const (
			guardReasonCode  = telemetry.ReasonCode("guardrail_blocked")
			guardReasonLabel = "护栏拦截"
		)
		reasonDetail := strings.TrimSpace(dec.BlockMessage)
		if reasonDetail == "" {
			reasonDetail = "请求被 Babel 防失控护栏拦截（HTTP 429）"
		}
		logMode := reqMode
		if logMode == "" || logMode == string(telemetry.ProxyModeActive) {
			logMode = "live"
		}
		evtMode := logMode
		if evtMode == "dry_run" {
			evtMode = "live"
		}
		guardLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID:               guardLogID,
			Timestamp:        time.Now().Format("15:04:05"),
			Protocol:         adapter.protocol,
			Role:             "request",
			RequestID:        requestID,
			ClientName:       clientName,
			UpstreamModel:    model,
			UpstreamRoute:    rLogName,
			GuardAlert:       dec.LogAlert,
			UpstreamStatus:   http.StatusTooManyRequests,
			Mode:             logMode,
			Original:         "(请求已被防失控护栏拦截，未发往上游或编译器)",
			Compiled:         "(请求已被防失控护栏拦截，未发往上游或编译器)",
			Decision:         "guardrail_blocked",
			Reason:           reasonDetail,
			ReasonCode:       guardReasonCode,
			ReasonLabel:      guardReasonLabel,
			ReasonDetail:     reasonDetail,
			ValidationMethod: "none",
			Strategy:         "guardrail",
		})
		recordProxyProtocolStats(adapter.protocol, 0)
		consumerPricing, consumerPricingBasis := resolveConsumerPricingSnapshot(guardProfile, adapter.protocol, model)
		evt := telemetry.RequestCompleted{
			RequestID:           requestID,
			Timestamp:           time.Now(),
			Protocol:            adapter.protocol,
			ClientName:          clientName,
			Profile:             guardProfile.Name,
			UpstreamModel:       model,
			Outcome:             "guardrail_blocked",
			Mode:                evtMode,
			Strategy:            "guardrail",
			Unmetered:           true,
			ModelCallsAccounted: true,
			UpstreamStatus:      http.StatusTooManyRequests,
			UpstreamOK:          false,
			ReasonCode:          guardReasonCode,
			ReasonLabel:         guardReasonLabel,
			ReasonDetail:        reasonDetail,
			ExactMetering:       false,
			MeteringQuality: telemetry.MeteringQuality{
				Original: "unknown",
				Sent:     "unknown",
				Savings:  "estimated",
				Pricing:  consumerPricingBasis,
			},
			PricingBasis:    consumerPricingBasis,
			TokenEncoding:   normalizeTokenEncoding(guardProfile.TokenEncoding),
			PricingSnapshot: consumerPricing,
			LatencyMs:       time.Since(reqStartedAt).Milliseconds(),
		}
		evt = telemetryBus.EmitRequestCompleted(evt)
		recordProxySessionTurn(
			sessionFP,
			clientName,
			routeProto,
			model,
			0,
			0,
			0,
			0,
			0,
			false,
			true,
			"guardrail_blocked",
		)
		if probeCap != nil {
			probeCap.mu.Lock()
			probeCap.completed = true
			probeCap.event = evt
			probeCap.decision = "guardrail_blocked"
			probeCap.compilerCalled = false
			probeCap.mu.Unlock()
		}
		writeGuardrailBlockResponse(w, adapter.protocol, requestID, dec)
		emitProxyTerminalLog(adapter.protocol, "guardrail_blocked", 0, 0, 0, 0, http.StatusTooManyRequests, time.Since(reqStartedAt).Milliseconds())
	}

	forwardDirect := func(status string, body io.Reader, contentLength int64, preReadPrefix []byte) {
		cfg := loadConfigHot()
		p, err := resolveProxyProfile(r, cfg)
		if err != nil {
			writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		compileLimit := proxyMaxCompileBodyLimit()
		var replayBody []byte
		if status == "bypass" && body != nil && contentLength <= compileLimit {
			buf, readErr := io.ReadAll(io.LimitReader(body, compileLimit+1))
			if readErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(readErr, &maxErr) {
					writeProxyError(w, adapter.protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
					return
				}
				writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "读取请求失败")
				return
			}
			if int64(len(buf)) <= compileLimit {
				replayBody = buf
			} else {
				preReadPrefix = buf
				body = io.MultiReader(bytes.NewReader(buf), body)
				contentLength = -1
			}
		}
		var directModel string
		if protoKind == protocol.KindGemini {
			directModel = protocol.For(protoKind).ExtractModel(nil, r.URL.Path)
		} else if len(replayBody) > 0 {
			directModel = peekJSONModelPrefix(replayBody)
		} else if len(preReadPrefix) > 0 {
			directModel = peekJSONModelPrefix(preReadPrefix)
		} else if body != nil && isJSONProxyRequest(r) {
			const maxDirectPeekBytes = 8192
			peeked, peekErr := io.ReadAll(io.LimitReader(body, maxDirectPeekBytes))
			if peekErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(peekErr, &maxErr) {
					writeProxyError(w, adapter.protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
					return
				}
				body = io.MultiReader(bytes.NewReader(peeked), &errReader{err: peekErr})
			} else if len(peeked) > 0 {
				directModel = peekJSONModelPrefix(peeked)
				preReadPrefix = peeked
				body = io.MultiReader(bytes.NewReader(peeked), body)
			}
		}
		candidates, directRouteID, directRouteName, directNamedRoute := resolveUpstreamCandidatesDetailed(r, routeProto, directModel, p)
		if errStatus, errMsg, ok := preValidateUpstreamCandidatesWithContext(r, routeProto, directModel, isStreamingProxyRequest(r), candidates, p.Name); !ok {
			writeProxyError(w, adapter.protocol, errStatus, "invalid_request_error", errMsg)
			return
		}
		directRouteLogName := ""
		directRouteHeader := ""
		if directNamedRoute {
			directRouteLogName = sanitizeRouteLogName(directRouteName)
			directRouteHeader = formatUpstreamRouteHeaderValue(directRouteName, directRouteID)
		}
		var directPayload map[string]any
		if replayBody != nil && isGuardrailLoopDetectionEnabled() && rawBytesMayContainGuardrailFailure(replayBody) {
			if decoded, decErr := decodeProxyPayload(replayBody); decErr == nil {
				directPayload = decoded
			}
		}
		var directGuardDec GuardrailDecision
		if len(directPayload) > 0 {
			directGuardDec = evaluateRequestGuardrails(routeProto, directModel, directPayload)
		} else {
			directGuardDec = evaluateBudgetGuard(routeProto, directModel)
		}
		if directGuardDec.HardBlock {
			var directFP [32]byte
			if len(directPayload) > 0 {
				directFP = computeGuardSessionFingerprint(routeProto, directModel, directPayload)
			} else if len(replayBody) > 0 {
				if directInsp, ok := inspectPassthroughPayload(r.Context(), replayBody, adapter.protocol, protoKind, r.URL.Path, p.TokenEncoding); ok {
					directFP = computeProxySessionFingerprint(routeProto, directModel, nil, true, directInsp)
				} else {
					directFP = computeGuardSessionFingerprint(routeProto, directModel, nil)
				}
			} else {
				directFP = computeGuardSessionFingerprint(routeProto, directModel, nil)
			}
			handleGuardrailHardBlock(p, directModel, directRouteLogName, "live", directGuardDec, directFP)
			return
		}
		if status == "bypass" {
			proxyMetrics.bypassTotal.Add(1)
		} else {
			proxyMetrics.oversizeTotal.Add(1)
		}
		var extra func(http.Header)
		if adapter.protocol == "anthropic" {
			extra = func(h http.Header) {
				if h.Get("anthropic-version") == "" {
					h.Set("anthropic-version", "2023-06-01")
				}
			}
		}
		directLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		directPlaceholder := "(请求体超过编译缓冲上限，已直接流式透传至上游)"
		directReason := "请求体超过编译缓冲上限，已流式直通未解析正文"
		directReasonCode := telemetry.ReasonOversize
		if status == "bypass" {
			directPlaceholder = "(请求携带 X-Babel-Bypass，已跳过编译直接流式透传至上游)"
			directReason = "请求头开启 X-Babel-Bypass，已旁路直通上游"
			directReasonCode = telemetry.ReasonPassthroughPolicy
		}
		directLabel, _ := telemetry.ReasonMeta(directReasonCode)
		appendProxyLog(ProxyLog{
			ID: directLogID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: adapter.protocol, Role: "request",
			RequestID: requestID, ClientName: clientName,
			UpstreamModel: directModel,
			UpstreamRoute: directRouteLogName,
			GuardAlert:    directGuardDec.LogAlert,
			Mode:          "live",
			Original:      directPlaceholder, Compiled: directPlaceholder,
			Decision:         status,
			Reason:           directReason,
			ReasonCode:       directReasonCode,
			ReasonLabel:      directLabel,
			ReasonDetail:     directReason,
			ValidationMethod: "none",
			Strategy:         status,
		})
		termStatus := status
		upstreamStatus := 0
		reconciled := false
		defer func() {
			if !reconciled {
				termStatus = "upstream_error"
				upstreamStatus = http.StatusBadGateway
				markProxyLogsUpstreamOutcomeWithStatus([]string{directLogID}, "upstream_error", "直通上游响应转发中途中断", upstreamStatus)
			}
			consumerPricing, consumerPricingBasis := resolveConsumerPricingSnapshot(p, adapter.protocol, directModel)
			evt := telemetry.RequestCompleted{
				RequestID:           requestID,
				Timestamp:           time.Now(),
				Protocol:            adapter.protocol,
				ClientName:          clientName,
				Profile:             p.Name,
				UpstreamModel:       directModel,
				Outcome:             termStatus,
				Mode:                "live",
				Strategy:            status,
				Unmetered:           true,
				ModelCallsAccounted: true,
				UpstreamStatus:      upstreamStatus,
				UpstreamOK:          upstreamStatus >= 200 && upstreamStatus < 300,
				ReasonCode:          directReasonCode,
				ReasonLabel:         directLabel,
				ReasonDetail:        directReason,
				ExactMetering:       false,
				MeteringQuality: telemetry.MeteringQuality{
					Original: "unknown",
					Sent:     "unknown",
					Savings:  "estimated",
					Pricing:  consumerPricingBasis,
				},
				PricingBasis:    consumerPricingBasis,
				TokenEncoding:   normalizeTokenEncoding(p.TokenEncoding),
				PricingSnapshot: consumerPricing,
				LatencyMs:       time.Since(reqStartedAt).Milliseconds(),
			}
			if !evt.UpstreamOK {
				evt.ReasonCode = telemetry.ReasonUpstreamError
			}
			telemetryBus.EmitRequestCompleted(evt)
			emitProxyTerminalLog(adapter.protocol, termStatus, 0, 0, 0, 0, upstreamStatus, time.Since(reqStartedAt).Milliseconds())
		}()
		var clientOversizeLimit int64
		var directFailovers int
		setDiagnosticHeader(w.Header(), "X-Babel-Request-Id", requestID)
		emitGuardrailAndTierHeaders(w.Header(), directGuardDec, "")
		upstreamStatus, clientOversizeLimit, directFailovers = streamPassthroughCandidates(w, r, adapter, routeProto, candidates, directRouteHeader, status, replayBody, body, preReadPrefix, contentLength, extra)
		if directRouteLogName != "" || directFailovers > 0 || directGuardDec.LogAlert != "" {
			applyProxyLogRoutingAndGuardMeta([]string{directLogID}, directRouteLogName, directFailovers, "", "", directGuardDec.LogAlert)
		}
		if clientOversizeLimit > 0 {
			if status != "oversize" {
				proxyMetrics.oversizeTotal.Add(1)
			}
			termStatus = "oversize"
			markProxyLogsUpstreamOutcomeWithStatus([]string{directLogID}, "", "", upstreamStatus)
		} else if upstreamStatus < 200 || upstreamStatus >= 300 {
			termStatus = "upstream_error"
			markProxyLogsUpstreamOutcomeWithStatus([]string{directLogID}, "upstream_error", fmt.Sprintf("直通上游返回 HTTP %d", upstreamStatus), upstreamStatus)
		} else {
			markProxyLogsUpstreamOutcomeWithStatus([]string{directLogID}, "", "", upstreamStatus)
		}
		reconciled = true
	}

	compileLimit := proxyMaxCompileBodyLimit()
	if isProxyBypassRequested(r) {
		forwardDirect("bypass", r.Body, r.ContentLength, nil)
		return
	}
	if r.ContentLength > compileLimit {
		forwardDirect("oversize", r.Body, r.ContentLength, nil)
		return
	}

	rawBody, rawBodyPoolBuf, err := readBoundedProxyBodyPooled(r.Body, r.ContentLength, compileLimit+1)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProxyError(w, adapter.protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
			return
		}
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "读取请求失败")
		return
	}
	defer func() {
		releaseProxyBodyBuf(rawBodyPoolBuf)
	}()
	if int64(len(rawBody)) > compileLimit {
		// Chunked or unknown-length body exceeded compileLimit: stream the already-read
		// prefix plus the remaining request body directly upstream without buffering all of it.
		// Detach from sync.Pool so forwardDirect's MultiReader/Transport never aliases a reused buffer.
		rawBodyPoolBuf = nil
		forwardDirect("oversize", io.MultiReader(bytes.NewReader(rawBody), r.Body), -1, rawBody)
		return
	}

	policy := snapshotProxyPolicy()
	reqProxyMode := resolveRequestProxyMode(r)
	dryRun := reqProxyMode == telemetry.ProxyModeDryRun
	passthroughMode := reqProxyMode == telemetry.ProxyModePassthrough

	cfg := loadConfigHot()
	p, profErr := resolveProxyProfile(r, cfg)
	reqOverrides := extractProxyRequestProfileOverrides(r)
	isLocalOnly := profErr == nil && resolveActiveRuntimePreset(policy, p) == StrategyPresetLocalOnly
	bypassCacheGuard := resolveRequestBypassPrefixCacheGuard(r, policy, isLocalOnly, passthroughMode)
	skipCache := resolveRequestSkipCacheControl(r)
	if bypassCacheGuard {
		skipCache = false
	}
	compressDev := resolveRequestCompressDeveloper(r)
	autoRepairLiterals := resolveRequestAutoRepairLiterals(r)
	compressToolDescs := resolveRequestCompressToolDescriptions(r)
	slimToolDescs := resolveRequestSlimToolDescriptions(r, policy)
	toolResultDistill := resolveRequestToolResultDistill(r)
	adaptiveBudgetTokens := resolveRequestAdaptiveBudgetTokens(r, policy)
	adaptiveBudget := evaluateAdaptiveBudget(rawBody, adaptiveBudgetTokens, toolResultDistill, policy.ToolResultKeepRecent, isLocalOnly, passthroughMode)
	effectiveToolResultDistill := adaptiveBudget.EffectiveDistillMode
	effectiveKeepRecent := adaptiveBudget.EffectiveKeepRecent
	mcpFilterActive := profErr == nil && !passthroughMode && !isLocalOnly && isMCPToolPolicyActive(p.MCPToolPolicy)

	var (
		payload              map[string]any
		ptInsp               passthroughInspection
		passthroughFastOK    bool
		passthroughHeuristic bool
		toolsFast            toolsFastDecodeResult
		warmToolsQuery       toolWarmDecodeKey
		warmToolsQueryValid  bool
	)
	if passthroughMode {
		if profErr == nil {
			ptInsp, passthroughFastOK = inspectPassthroughPayload(r.Context(), rawBody, adapter.protocol, protoKind, r.URL.Path, p.TokenEncoding)
		}
		if !passthroughFastOK {
			firstNonWS := skipJSONWhitespace(rawBody, 0)
			if firstNonWS >= len(rawBody) || rawBody[firstNonWS] != '{' || !json.Valid(rawBody) {
				writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "无效的 JSON 请求体")
				return
			}
		}
	} else {
		var queryPtr *toolWarmDecodeKey
		if profErr == nil && !slimToolDescs && !mcpFilterActive {
			detOnly := isLocalOnly
			if !detOnly && !isCompilerConfigured(p) {
				fbProf, hasFB, _ := resolveFallbackProfile(cfg, p)
				if hasFB {
					fbProf = applyProxyRequestProfileOverrides(fbProf, reqOverrides)
				}
				if (!hasFB || !isCompilerConfigured(fbProf)) && isDiskCacheEmpty() {
					detOnly = true
				}
			}
			warmToolsQuery = toolWarmDecodeKey{
				protocol:          adapter.protocol,
				skipCacheControl:  skipCache,
				compressToolDescs: compressToolDescs,
				encoding:          normalizeTokenEncoding(p.TokenEncoding),
				minRunes:          policy.MinRunes,
				skipNonProse:      policy.SkipNonProse,
				localFastPath:     policy.LocalFastPath,
				deterministicOnly: detOnly,
			}
			warmToolsQueryValid = true
			queryPtr = &warmToolsQuery
		}
		payload, toolsFast, err = decodeProxyPayloadWithToolsFastPath(rawBody, queryPtr)
		if err != nil {
			writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "无效的 JSON 请求体")
			return
		}
	}

	if profErr != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", profErr.Error())
		return
	}
	dialect, domains, err := resolveProxyDialect(r)
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var upstreamModel string
	if passthroughMode {
		if passthroughFastOK {
			upstreamModel = ptInsp.upstreamModel
			passthroughHeuristic = ptInsp.heuristicEst
			if isGuardrailLoopDetectionEnabled() && ptInsp.hasTrailingTurn &&
				rawBytesMayContainGuardrailFailure(rawBody[ptInsp.trailingTurnSpan[0]:ptInsp.trailingTurnSpan[1]]) {
				if decoded, decErr := decodeProxyPayload(rawBody); decErr == nil {
					payload = decoded
				}
			}
		} else {
			payload, err = decodeProxyPayload(rawBody)
			if err != nil {
				writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "无效的 JSON 请求体")
				return
			}
			upstreamModel = protocol.For(protoKind).ExtractModel(payload, r.URL.Path)
		}
	} else {
		upstreamModel = protocol.For(protoKind).ExtractModel(payload, r.URL.Path)
	}
	// Resolve and validate upstream candidates before any generation or audit request.
	candidates, matchedRouteID, matchedRouteName, matchedNamedRoute := resolveUpstreamCandidatesDetailed(r, routeProto, upstreamModel, p)
	preStreamHint := isStreamingProxyRequest(r) || isGeminiStreamGeneratePath(r.URL.Path)
	if errStatus, errMsg, ok := preValidateUpstreamCandidatesWithContext(r, routeProto, upstreamModel, preStreamHint, candidates, p.Name); !ok {
		writeProxyError(w, adapter.protocol, errStatus, "invalid_request_error", errMsg)
		return
	}
	routeLogName := ""
	routeHeaderName := ""
	if matchedNamedRoute {
		routeLogName = sanitizeRouteLogName(matchedRouteName)
		routeHeaderName = formatUpstreamRouteHeaderValue(matchedRouteName, matchedRouteID)
	}
	guardDec := evaluateRequestGuardrails(routeProto, upstreamModel, payload)
	if guardDec.HardBlock {
		sessionFP := computeProxySessionFingerprint(routeProto, upstreamModel, payload, passthroughFastOK, ptInsp)
		handleGuardrailHardBlock(p, upstreamModel, routeLogName, string(reqProxyMode), guardDec, sessionFP)
		return
	}
	if !passthroughMode {
		// If the non-tools parts of the payload carry cache_control / prompt_cache_key /
		// cachedContent, lazily materialize payload["tools"] so every protocol adapter's
		// cache-protection accounting runs 100% identically.
		if toolsFast.skipped && skipCache && isToolSchemaCacheProtected(adapter.protocol, payload, skipCache) {
			if decodedTools, decErr := decodeProxyJSONValue(rawBody[toolsFast.spanStart:toolsFast.spanEnd]); decErr == nil {
				payload["tools"] = decodedTools
				toolsFast.skipped = false
				toolsFast.meta = nil
			}
		}
	}
	var (
		logIDs       []string
		estOrigTotal int
		estCompTotal int
		blocks       []proxyTextBlock
	)
	compileStart := time.Now()
	usageTracker := newRequestUsageTracker(compileStart)
	stageTrace := pipeline.NewStageTrace()
	compileCtx := withRequestUsageTracker(r.Context(), usageTracker)
	compileCtx = withRequestTokenCache(compileCtx)
	compileCtx = withPrimaryProfile(compileCtx, p)
	compileCtx = withProxyRequestProfileOverrides(compileCtx, reqOverrides)
	callOrigin := modelCallOriginLiveProxy
	var dryRunExperimentID string
	if dryRun {
		callOrigin = modelCallOriginDryRun
		dryRunExperimentID = dryRunLab.ActiveExperimentID()
		if dryRunExperimentID == "" {
			// R4-P2-05: assign an immutable non-empty identity to standalone Dry-Run operations
			// so late async work can never attach to a subsequently started managed experiment.
			dryRunExperimentID = fmt.Sprintf("standalone-%d", standaloneDryRunSeq.Add(1))
		}
	}
	compileCtx = withModelCallOrigin(compileCtx, callOrigin, requestID, "")
	compileCtx = withModelCallGroup(compileCtx, clientName, upstreamModel)
	if dryRunExperimentID != "" {
		compileCtx = withDryRunExperimentID(compileCtx, dryRunExperimentID)
	}
	var cancelCompile context.CancelFunc
	if budget := resolveRequestCompileBudget(r); budget > 0 {
		compileCtx, cancelCompile = context.WithTimeout(compileCtx, budget)
	}
	extractStart := time.Now()
	var (
		initialToolsOrig       int
		toolsHash              [32]byte
		toolsSpanStart         int
		toolsSpanEnd           int
		hasToolsSpan           bool
		dryRunCandidatePayload map[string]any
		toolsHasCacheControl   bool
		toolDescSlimRes        toolDescSlimResult
		toolDescSlimDur        time.Duration
		slimmedToolsRaw        []byte
		mcpFilterRes           mcpToolFilterResult
		mcpFilterDur           time.Duration
		filteredToolsRaw       []byte
	)
	if passthroughFastOK {
		estOrigTotal = ptInsp.reqOrigTokens
		estCompTotal = ptInsp.reqOrigTokens
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:       pipeline.StageExtractBlocks,
			Executed:    true,
			Status:      pipeline.StageStatusPassed,
			StartOffset: max(0, extractStart.Sub(compileStart)),
			Duration:    time.Since(extractStart),
			Detail:      "仅透传模式（passthrough），已提取元数据并跳过全文解析",
		})
	} else {
		// R5-P2-01 / R6-P2-05: Measure the full serialized tools section ONCE before any description mutation or
		// schema pruning. In Dry-Run mode, evaluate tool description & schema candidates without mutating
		// payload & rawBody (cloning payload["tools"] only when compressToolDescs can mutate descriptions).
		if toolsFast.skipped && toolsFast.meta != nil {
			initialToolsOrig = toolsFast.meta.origTokens
			toolsHash = toolsFast.hash
			toolsSpanStart = toolsFast.spanStart
			toolsSpanEnd = toolsFast.spanEnd
			hasToolsSpan = true
		} else if toolsFast.hasSpan {
			toolsSpanStart = toolsFast.spanStart
			toolsSpanEnd = toolsFast.spanEnd
			hasToolsSpan = true
			toolsHash = toolsFast.hash
			if toolsList, ok := payload["tools"].([]any); ok && len(toolsList) > 0 {
				toolsHasCacheControl = lastCachedToolIndex(toolsList) >= 0
				if toolsSpanEnd-toolsSpanStart <= maxToolSchemaArtifactRawBytes {
					rawKey := toolRawTokenKey{toolsHash: toolsHash, encoding: normalizeTokenEncoding(p.TokenEncoding)}
					if cachedOrig, okHit := toolRawTokenCache.Get(rawKey); okHit && cachedOrig > 0 {
						initialToolsOrig = cachedOrig
					} else {
						initialToolsOrig = measureRawToolsTokensContext(compileCtx, payload, p.TokenEncoding)
						if initialToolsOrig > 0 {
							toolRawTokenCache.Put(rawKey, initialToolsOrig, toolSchemaArtifactTTL)
						}
					}
				} else {
					initialToolsOrig = measureRawToolsTokensContext(compileCtx, payload, p.TokenEncoding)
				}
			}
		} else {
			initialToolsOrig, toolsHash, toolsSpanStart, toolsSpanEnd, hasToolsSpan = measureRawToolsTokensCached(compileCtx, payload, rawBody, p.TokenEncoding)
			if toolsList, ok := payload["tools"].([]any); ok && len(toolsList) > 0 {
				toolsHasCacheControl = lastCachedToolIndex(toolsList) >= 0
			}
		}
		collectPayload := payload
		if !toolsFast.skipped && dryRun && initialToolsOrig > 0 && (compressToolDescs || slimToolDescs || mcpFilterActive) {
			dryRunCandidatePayload = make(map[string]any, len(payload))
			for k, v := range payload {
				dryRunCandidatePayload[k] = v
			}
			dryRunCandidatePayload["tools"] = cloneProxyJSONValue(payload["tools"])
			collectPayload = dryRunCandidatePayload
		}
		if !passthroughMode && !isLocalOnly && mcpFilterActive && initialToolsOrig > 0 && compileCtx.Err() == nil {
			mcpFilterStart := time.Now()
			mcpFilterRes = applyMCPToolFilter(compileCtx, collectPayload, adapter.protocol, p.MCPToolPolicy, skipCache, p.TokenEncoding, dryRun, initialToolsOrig)
			mcpFilterDur = time.Since(mcpFilterStart)
		}
		if !passthroughMode && slimToolDescs && initialToolsOrig > 0 && compileCtx.Err() == nil {
			slimStart := time.Now()
			toolDescSlimRes = applyDeterministicToolDescSlimmingWithEncoding(compileCtx, collectPayload, adapter.protocol, skipCache, p.TokenEncoding)
			toolDescSlimDur = time.Since(slimStart)
		}
		collectToolResultDistill := effectiveToolResultDistill
		if passthroughMode {
			collectToolResultDistill = ""
		}
		adapter.collectBlocks(collectPayload, proxyCollectOptions{
			ctx:                      compileCtx,
			skipCacheControl:         skipCache,
			compressDeveloper:        compressDev,
			compressToolResults:      resolveRequestCompressToolResults(r),
			compressToolDescriptions: compressToolDescs,
			toolResultDistill:        collectToolResultDistill,
			toolResultKeepRecent:     effectiveKeepRecent,
			toolResultKeepRecentSet:  true,
			tokenEncoding:            p.TokenEncoding,
			excludeToolsFromTotals:   initialToolsOrig > 0,
		}, &blocks, &estOrigTotal, &estCompTotal)
		extractDetail := fmt.Sprintf("提取 %d 个候选文本块", len(blocks))
		var extractEvidence []string
		if adaptiveBudget.Active {
			extractDetail += fmt.Sprintf("；触发自适应上下文预算（估算 %d >= %d tok，蒸馏 %s→%s，保留近 %d 轮）", adaptiveBudget.EstimatedTokens, adaptiveBudget.ThresholdTokens, adaptiveBudget.OriginalDistillMode, adaptiveBudget.EffectiveDistillMode, adaptiveBudget.EffectiveKeepRecent)
			extractEvidence = append(extractEvidence, fmt.Sprintf("adaptive_budget=active (est=%d, threshold=%d, distill=%s, keep_recent=%d)", adaptiveBudget.EstimatedTokens, adaptiveBudget.ThresholdTokens, adaptiveBudget.EffectiveDistillMode, adaptiveBudget.EffectiveKeepRecent))
		}
		if bypassCacheGuard {
			extractDetail += "；已显式绕过缓存前缀保护（bypass_prefix_cache_guard）"
			extractEvidence = append(extractEvidence, "cache_guard=bypassed")
		}
		if mcpFilterRes.Changed && mcpFilterRes.FilteredCount > 0 {
			extractDetail += fmt.Sprintf("；MCP 工具过滤移除 %d 项（模式 %s）", mcpFilterRes.FilteredCount, mcpFilterRes.Mode)
			extractEvidence = append(extractEvidence, fmt.Sprintf("mcp_filter=%s (filtered=%d)", mcpFilterRes.Mode, mcpFilterRes.FilteredCount))
		}
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:       pipeline.StageExtractBlocks,
			Executed:    true,
			Status:      pipeline.StageStatusPassed,
			StartOffset: max(0, extractStart.Sub(compileStart)),
			Duration:    time.Since(extractStart),
			Detail:      extractDetail,
			Evidence:    extractEvidence,
		})
	}

	var (
		pendingRoleSavings      []proxyRoleSaving
		mutated                 bool
		origTokens              int
		savedTokens             int
		pendingToolCompacted    int
		pendingToolDistilled    int
		localFastSavedEst       int
		schemaSavedDelta        int
		mcpListToolsSchemaSaved int
		prunedToolsRaw          []byte
		prunedToolsSlice        []any
		obs                     stageObservationsSnapshot
		usedLocal               bool
		usedCache               bool
		usedLLM                 bool
		valRejected             bool
		blockStats              proxyBlocksCompileStats
	)

	if passthroughMode {
		// A-P1-02 / R5-P2-01: collectBlocks only pre-counts non-tool short/excluded blocks into estOrigTotal;
		// add every collected non-tool block and add holistic initialToolsOrig ONCE.
		for _, b := range blocks {
			if initialToolsOrig > 0 && strings.HasPrefix(b.role, "tool:") {
				continue
			}
			t := countProxyTokensContext(compileCtx, b.text, p.TokenEncoding)
			estOrigTotal += t
			estCompTotal += t
		}
		if initialToolsOrig > 0 {
			estOrigTotal += initialToolsOrig
			estCompTotal += initialToolsOrig
		}
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:    pipeline.StageLocalCompress,
			Executed: false,
			Status:   pipeline.StageStatusNotApplicable,
			Detail:   "当前处于仅透传模式（passthrough），未执行本地压缩",
		})
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:    pipeline.StageCacheLookup,
			Executed: false,
			Status:   pipeline.StageStatusNotApplicable,
			Detail:   "当前处于仅透传模式（passthrough），未查询编译缓存",
		})
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:    pipeline.StageLLMCompile,
			Executed: false,
			Status:   pipeline.StageStatusNotApplicable,
			Detail:   "当前处于仅透传模式（passthrough），未调用编译模型",
		})
		stageTrace.RecordObservation(pipeline.StageObservation{
			Stage:            pipeline.StageValidate,
			Executed:         false,
			Status:           pipeline.StageStatusNotApplicable,
			Method:           "not_applicable",
			Detail:           "当前处于仅透传模式（passthrough），原文未改动无需校验",
			FinalDisposition: "not_applicable",
		})
	} else {
		handledToolDescs := compressToolDescs && (hasCollectedToolDescriptionBlocks(blocks) || (toolsFast.skipped && toolsFast.meta != nil && toolsFast.meta.hadCollectedToolDescs))
		blockStats = compileProxyBlocksCore(compileCtx, adapter.protocol, blocks, p, dialect, domains, &cfg, &logIDs, &estOrigTotal, &estCompTotal, dryRun, autoRepairLiterals, &pendingRoleSavings, initialToolsOrig > 0)
		mutated = blockStats.mutated
		origTokens = blockStats.origTokens
		savedTokens = blockStats.savedTokens
		pendingToolCompacted = blockStats.toolCompacted
		pendingToolDistilled = blockStats.toolDistilled
		localFastSavedEst = int(usageTracker.localSaved.Load())
		toolsAfterMeasured := false
		schemaAfterTok := 0
		var rawToolsSpan []byte
		if hasToolsSpan && toolsSpanStart >= 0 && toolsSpanEnd > toolsSpanStart && toolsSpanEnd <= len(rawBody) {
			rawToolsSpan = rawBody[toolsSpanStart:toolsSpanEnd]
		}
		var warmMetaForPrune *toolWarmDecodeMeta
		if toolsFast.skipped {
			warmMetaForPrune = toolsFast.meta
		}
		compactSchemaDescs := compressToolDescs && !handledToolDescs
		toolsMutatedBeforePrune := blockStats.toolDescMutated || toolDescSlimRes.Changed || mcpFilterRes.Changed
		var cachedRedactedLog *cachedToolSchemaRedactedLog
		if policy.LocalFastPath && compileCtx.Err() == nil {
			wantToolsLogJSON := len(logIDs) == 0 && (payload["tools"] != nil || toolsFast.skipped)
			wantRedactedToolsLog := wantToolsLogJSON && isLogRedactEnabled()
			if !dryRun {
				schemaStart := time.Now()
				if schemaOrig, schemaSaved, origToolsJSON, compToolsJSON, cachedPrunedRaw, cachedPrunedTools, redactedLog, ok := compactUnprotectedToolSchemasFastWithRedactedLog(compileCtx, adapter.protocol, payload, skipCache, compactSchemaDescs, p.TokenEncoding, wantToolsLogJSON, wantRedactedToolsLog, toolsHash, rawToolsSpan, hasToolsSpan, false, toolsMutatedBeforePrune, initialToolsOrig, warmMetaForPrune); ok && schemaSaved > 0 {
					toolsAfterMeasured = true
					schemaAfterTok = schemaOrig - schemaSaved
					prunedToolsRaw = cachedPrunedRaw
					prunedToolsSlice = cachedPrunedTools
					cachedRedactedLog = redactedLog
					schemaDur := time.Since(schemaStart)
					recordRequestLocalCompressObservationWithGuard(compileCtx, schemaDur, "local_tool_schema", schemaSaved, "schema_structural_guards", schemaDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_schema", telemetry.ReasonAdoptedLocal, "工具定义 Schema 本地无损瘦身", "schema_structural_guards", schemaOrig, schemaSaved)
					mutated = true
					schemaSavedDelta = schemaSaved
					localFastSavedEst += schemaSaved
					if !toolDescSlimRes.Changed && !mcpFilterRes.Changed {
						pendingRoleSavings = append(pendingRoleSavings, proxyRoleSaving{role: "tools", orig: schemaOrig, saved: schemaSaved})
					}
					if wantToolsLogJSON && origToolsJSON != "" && compToolsJSON != "" {
						logOrigTok := schemaOrig
						logOrigJSON := origToolsJSON
						if (toolDescSlimRes.Changed || mcpFilterRes.Changed) && initialToolsOrig > 0 {
							logOrigTok = initialToolsOrig
							if len(rawToolsSpan) > 0 {
								logOrigJSON = string(rawToolsSpan)
							}
						}
						ratio, kind, enc := formatLocalFastRatio(logOrigTok, schemaAfterTok, p.TokenEncoding)
						schemaLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
						logEntry := ProxyLog{
							ID: schemaLogID, Timestamp: time.Now().Format("15:04:05"),
							Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
							Mode:     "live",
							Original: logOrigJSON, Compiled: compToolsJSON,
							Decision:            "local_fast",
							Reason:              "工具定义 Schema 本地无损瘦身（<1ms），跳过模型往返",
							Ratio:               ratio,
							MeasurementKind:     kind,
							MeasurementEncoding: enc,
							ValidationMethod:    "schema_structural_guards",
							ElapsedMs:           time.Since(compileStart).Milliseconds(),
							Strategy:            "local_tool_schema",
						}
						if redactedLog != nil && wantRedactedToolsLog && !toolDescSlimRes.Changed && !mcpFilterRes.Changed {
							preBody := &redactedLog.liveBody
							logEntry.Original = preBody.origText
							logEntry.Compiled = preBody.compText
							logEntry.OriginalChars = preBody.origChars
							logEntry.CompiledChars = preBody.compChars
							appendProxyLogWithPreRedactedBody(logEntry, preBody)
						} else {
							appendProxyLog(logEntry)
						}
						logIDs = append(logIDs, schemaLogID)
					}
				}
			} else if initialToolsOrig > 0 {
				dryRunToolsTarget := payload
				if dryRunCandidatePayload != nil {
					dryRunToolsTarget = dryRunCandidatePayload
				}
				schemaStart := time.Now()
				if schemaOrig, schemaSaved, origToolsJSON, _, _, _, redactedLog, ok := compactUnprotectedToolSchemasFastWithRedactedLog(compileCtx, adapter.protocol, dryRunToolsTarget, skipCache, compactSchemaDescs, p.TokenEncoding, wantToolsLogJSON, wantRedactedToolsLog, toolsHash, rawToolsSpan, hasToolsSpan, true, toolsMutatedBeforePrune, initialToolsOrig, warmMetaForPrune); ok && schemaSaved > 0 {
					toolsAfterMeasured = true
					schemaAfterTok = schemaOrig - schemaSaved
					cachedRedactedLog = redactedLog
					schemaDur := time.Since(schemaStart)
					recordRequestLocalCompressObservationWithGuard(compileCtx, schemaDur, "local_tool_schema", schemaSaved, "schema_structural_guards", schemaDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_schema", telemetry.ReasonDryRun, "Dry-Run 工具定义 Schema 可省测算", "schema_structural_guards", schemaOrig, schemaSaved)
					schemaSavedDelta = schemaSaved
					localFastSavedEst += schemaSaved
					if wantToolsLogJSON {
						if (toolDescSlimRes.Changed || mcpFilterRes.Changed) && len(rawToolsSpan) > 0 {
							origToolsJSON = string(rawToolsSpan)
						} else if origToolsJSON == "" && redactedLog == nil && payload["tools"] != nil {
							if rawOrigTools, err := marshalProxyValue(payload["tools"]); err == nil && len(rawOrigTools) > 0 {
								origToolsJSON = string(rawOrigTools)
							}
						}
						if redactedLog != nil && wantRedactedToolsLog && !toolDescSlimRes.Changed && !mcpFilterRes.Changed {
							ratio, kind, enc := formatLocalFastRatio(initialToolsOrig, schemaAfterTok, p.TokenEncoding)
							schemaLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
							preBody := &redactedLog.dryRunBody
							appendProxyLogWithPreRedactedBody(ProxyLog{
								ID: schemaLogID, Timestamp: time.Now().Format("15:04:05"),
								Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
								Mode:                "dry_run",
								Original:            preBody.origText,
								Compiled:            preBody.compText,
								OriginalChars:       preBody.origChars,
								CompiledChars:       preBody.compChars,
								Decision:            "dry_run_would_adopt",
								Reason:              "Dry-Run 观察模式：工具定义 Schema 本地无损瘦身可省 Token，实际已原样转发原文",
								Ratio:               ratio,
								MeasurementKind:     kind,
								MeasurementEncoding: enc,
								ValidationMethod:    "schema_structural_guards",
								ElapsedMs:           time.Since(compileStart).Milliseconds(),
								Strategy:            "local_tool_schema",
							}, preBody)
							logIDs = append(logIDs, schemaLogID)
						} else if origToolsJSON != "" {
							ratio, kind, enc := formatLocalFastRatio(initialToolsOrig, schemaAfterTok, p.TokenEncoding)
							schemaLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
							appendProxyLog(ProxyLog{
								ID: schemaLogID, Timestamp: time.Now().Format("15:04:05"),
								Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
								Mode:     "dry_run",
								Original: origToolsJSON, Compiled: origToolsJSON,
								Decision:            "dry_run_would_adopt",
								Reason:              "Dry-Run 观察模式：工具定义 Schema 本地无损瘦身可省 Token，实际已原样转发原文",
								Ratio:               ratio,
								MeasurementKind:     kind,
								MeasurementEncoding: enc,
								ValidationMethod:    "schema_structural_guards",
								ElapsedMs:           time.Since(compileStart).Milliseconds(),
								Strategy:            "local_tool_schema",
							})
							logIDs = append(logIDs, schemaLogID)
						}
					}
				}
			}
			if adapter.protocol == "openai" && payload["input"] != nil {
				mcpSchemaStart := time.Now()
				if mcpOrig, mcpSaved, okMCP := compactResponsesMCPListToolsSchemas(compileCtx, payload, skipCache, compactSchemaDescs, p.TokenEncoding, dryRun); okMCP && mcpSaved > 0 {
					mcpDur := time.Since(mcpSchemaStart)
					mcpListToolsSchemaSaved = mcpSaved
					origTokens += mcpOrig
					savedTokens += mcpSaved
					localFastSavedEst += mcpSaved
					if !dryRun {
						mutated = true
						blockStats.unpatchableMutation = true
						estCompTotal -= mcpSaved
						if estCompTotal < 0 {
							estCompTotal = 0
						}
						pendingRoleSavings = append(pendingRoleSavings, proxyRoleSaving{role: "tools", orig: mcpOrig, saved: mcpSaved})
						recordRequestLocalCompressObservationWithGuard(compileCtx, mcpDur, "local_tool_schema", mcpSaved, "schema_structural_guards", mcpDur)
						recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_schema", telemetry.ReasonAdoptedLocal, "MCP 工具列表 Schema 本地无损瘦身", "schema_structural_guards", mcpOrig, mcpSaved)
					} else {
						recordRequestLocalCompressObservationWithGuard(compileCtx, mcpDur, "local_tool_schema", mcpSaved, "schema_structural_guards", mcpDur)
						recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_schema", telemetry.ReasonDryRun, "Dry-Run MCP 工具列表 Schema 可省测算", "schema_structural_guards", mcpOrig, mcpSaved)
					}
					if len(logIDs) == 0 {
						ratio, kind, enc := formatLocalFastRatio(mcpOrig, mcpOrig-mcpSaved, p.TokenEncoding)
						mcpLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
						logMode, decision, reason := "live", "local_fast", "MCP 工具列表 Schema 本地无损瘦身（<1ms），跳过模型往返"
						if dryRun {
							logMode, decision, reason = "dry_run", "dry_run_would_adopt", "Dry-Run 观察模式：MCP 工具列表 Schema 本地无损瘦身可省 Token，实际已原样转发原文"
						}
						_, snapText := extractProxyPromptSnapshot(adapter.protocol, payload)
						appendProxyLog(ProxyLog{
							ID: mcpLogID, Timestamp: time.Now().Format("15:04:05"),
							Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
							Mode:     logMode,
							Original: snapText, Compiled: snapText,
							Decision:            decision,
							Reason:              reason,
							Ratio:               ratio,
							MeasurementKind:     kind,
							MeasurementEncoding: enc,
							ValidationMethod:    "schema_structural_guards",
							ElapsedMs:           time.Since(compileStart).Milliseconds(),
							Strategy:            "local_tool_schema",
						})
						logIDs = append(logIDs, mcpLogID)
					}
				}
			}
		}
		// Populate warm toolsHash skip-decode metadata when tools had no cache_control,
		// no tool description mutated, and either mode is strictly deterministic or zero
		// tool description blocks qualified for LLM compilation.
		if !toolsFast.skipped && !slimToolDescs && !mcpFilterActive && warmToolsQueryValid && hasToolsSpan && len(rawToolsSpan) > 0 && len(rawToolsSpan) <= maxToolSchemaArtifactRawBytes &&
			initialToolsOrig > 0 && !toolsMutatedBeforePrune && !toolsHasCacheControl && compileCtx.Err() == nil &&
			!isToolSchemaCacheProtected(adapter.protocol, payload, skipCache) &&
			(warmToolsQuery.deterministicOnly || !handledToolDescs) {
			storeKey := warmToolsQuery
			storeKey.toolsHash = toolsHash
			pruneKey := toolSchemaPruneKey{
				toolsHash:        toolsHash,
				protocol:         adapter.protocol,
				skipCacheControl: skipCache,
				compactDescs:     compactSchemaDescs,
				encoding:         normalizeTokenEncoding(p.TokenEncoding),
			}
			var precomputedXRayTools []xrayDefinedToolEntry
			if rawTools, ok := payload["tools"].([]any); ok && len(rawTools) > 0 {
				precomputedXRayTools = precomputeXRayTools(rawTools)
			}
			meta := &toolWarmDecodeMeta{
				origTokens:            initialToolsOrig,
				hadCollectedToolDescs: handledToolDescs,
				pruneKey:              pruneKey,
				xrayTools:             precomputedXRayTools,
			}
			if cachedRedactedLog != nil {
				meta.redactedLog.Store(cachedRedactedLog)
			}
			toolWarmDecodeCache.Put(storeKey, meta, toolSchemaArtifactTTL)
		}
		// R5-P2-01 / R6-P2-05: Account the full tools section holistically ONCE (before any description mutation vs
		// final tools state), strictly invariant to wantToolsLogJSON and symmetric 1:1 across live & dry-run.
		if initialToolsOrig > 0 {
			toolsTarget := payload
			if dryRun && dryRunCandidatePayload != nil {
				toolsTarget = dryRunCandidatePayload
			}
			finalToolsTok := initialToolsOrig
			if toolsAfterMeasured {
				finalToolsTok = schemaAfterTok
			} else if blockStats.toolDescMutated || toolDescSlimRes.Changed || mcpFilterRes.Changed {
				finalToolsTok = measureRawToolsTokensContext(compileCtx, toolsTarget, p.TokenEncoding)
			}
			if finalToolsTok > initialToolsOrig {
				finalToolsTok = initialToolsOrig
			}
			toolsSaved := initialToolsOrig - finalToolsTok
			estOrigTotal += initialToolsOrig
			if dryRun {
				estCompTotal += initialToolsOrig
			} else {
				estCompTotal += finalToolsTok
			}
			if toolsSaved > 0 {
				if schemaSavedDelta > 0 || toolDescSlimRes.Changed || mcpFilterRes.Changed {
					origTokens += initialToolsOrig
				} else {
					origTokens += min(initialToolsOrig, blockStats.toolDescOrig)
				}
				savedTokens += toolsSaved
			}
			if mcpFilterRes.Changed && !dryRun {
				mutated = true
				if payload["tools"] == nil {
					blockStats.unpatchableMutation = true
				}
			}
			toolsRoleSavingRecorded := false
			mcpExtraSaved := 0
			if mcpFilterRes.Changed && toolsSaved > 0 {
				mcpExtraSaved = min(mcpFilterRes.TokensSaved, max(0, toolsSaved-schemaSavedDelta))
				if mcpExtraSaved > 0 {
					localFastSavedEst += mcpExtraSaved
				}
			}
			if mcpFilterRes.Changed && mcpFilterRes.FilteredCount > 0 {
				obsMCPSaved := mcpFilterRes.TokensSaved
				if obsMCPSaved <= 0 {
					obsMCPSaved = mcpExtraSaved
				}
				if !dryRun {
					if toolsSaved > 0 {
						pendingRoleSavings = append(pendingRoleSavings, proxyRoleSaving{role: "tools", orig: initialToolsOrig, saved: toolsSaved})
						toolsRoleSavingRecorded = true
					}
					recordRequestLocalCompressObservationWithGuard(compileCtx, mcpFilterDur, "mcp_tool_filter", obsMCPSaved, "mcp_policy_guards", mcpFilterDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "mcp_tool_filter", telemetry.ReasonAdoptedLocal, fmt.Sprintf("MCP 工具过滤（移除 %d 项，模式 %s）", mcpFilterRes.FilteredCount, mcpFilterRes.Mode), "mcp_policy_guards", initialToolsOrig, obsMCPSaved)
				} else {
					recordRequestLocalCompressObservationWithGuard(compileCtx, mcpFilterDur, "mcp_tool_filter", obsMCPSaved, "mcp_policy_guards", mcpFilterDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "mcp_tool_filter", telemetry.ReasonDryRun, fmt.Sprintf("Dry-Run MCP 工具过滤可省测算（可移除 %d 项，模式 %s）", mcpFilterRes.FilteredCount, mcpFilterRes.Mode), "mcp_policy_guards", initialToolsOrig, obsMCPSaved)
				}
			}
			if mcpFilterRes.Changed && !dryRun && schemaSavedDelta == 0 && !toolDescSlimRes.Changed && !blockStats.toolDescMutated && hasToolsSpan && payload["tools"] != nil {
				if encodedTools, encErr := marshalProxyValue(payload["tools"]); encErr == nil && len(encodedTools) > 0 {
					filteredToolsRaw = encodedTools
				}
			}
			if toolDescSlimRes.Changed && toolsSaved > 0 {
				slimExtraSaved := toolsSaved - schemaSavedDelta - mcpExtraSaved
				if slimExtraSaved < 0 {
					slimExtraSaved = 0
				}
				if slimExtraSaved > 0 {
					localFastSavedEst += slimExtraSaved
				}
				obsSaved := toolDescSlimRes.TokensSaved
				if obsSaved <= 0 {
					obsSaved = slimExtraSaved
				}
				if !dryRun {
					mutated = true
					if !toolsRoleSavingRecorded {
						pendingRoleSavings = append(pendingRoleSavings, proxyRoleSaving{role: "tools", orig: initialToolsOrig, saved: toolsSaved})
						toolsRoleSavingRecorded = true
					}
					recordRequestLocalCompressObservationWithGuard(compileCtx, toolDescSlimDur, "local_tool_desc_slim", obsSaved, "local_guards", toolDescSlimDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_desc_slim", telemetry.ReasonAdoptedLocal, fmt.Sprintf("MCP 工具描述确定性瘦身（%d 项，省 %d 字节）", toolDescSlimRes.SlimmedCount, toolDescSlimRes.BytesSaved), "local_guards", toolDescSlimRes.TokensOrig, obsSaved)
					if schemaSavedDelta == 0 && !blockStats.toolDescMutated && hasToolsSpan && payload["tools"] != nil {
						if encodedTools, encErr := marshalProxyValue(payload["tools"]); encErr == nil && len(encodedTools) > 0 {
							slimmedToolsRaw = encodedTools
						}
					}
				} else {
					recordRequestLocalCompressObservationWithGuard(compileCtx, toolDescSlimDur, "local_tool_desc_slim", obsSaved, "local_guards", toolDescSlimDur)
					recordRequestBlockReasonWithTokens(compileCtx, "tools", "local_tool_desc_slim", telemetry.ReasonDryRun, fmt.Sprintf("Dry-Run MCP 工具描述确定性瘦身可省测算（%d 项，省 %d 字节）", toolDescSlimRes.SlimmedCount, toolDescSlimRes.BytesSaved), "local_guards", toolDescSlimRes.TokensOrig, obsSaved)
				}
				if len(logIDs) == 0 {
					origToolsJSON := string(rawToolsSpan)
					if origToolsJSON == "" && payload["tools"] != nil {
						if rawOrig, encErr := marshalProxyValue(payload["tools"]); encErr == nil {
							origToolsJSON = string(rawOrig)
						}
					}
					compToolsJSON := origToolsJSON
					logMode, decision, reason := "dry_run", "dry_run_would_adopt", "Dry-Run 观察模式：MCP 工具描述确定性瘦身可省 Token，实际已原样转发原文"
					if !dryRun {
						logMode, decision, reason = "live", "local_fast", fmt.Sprintf("MCP 工具描述确定性瘦身（<1ms，%d 项省 %d 字节），跳过模型往返", toolDescSlimRes.SlimmedCount, toolDescSlimRes.BytesSaved)
						if len(slimmedToolsRaw) > 0 {
							compToolsJSON = string(slimmedToolsRaw)
						} else if payload["tools"] != nil {
							if rawComp, encErr := marshalProxyValue(payload["tools"]); encErr == nil {
								compToolsJSON = string(rawComp)
							}
						}
					}
					if origToolsJSON != "" {
						ratio, kind, enc := formatLocalFastRatio(initialToolsOrig, finalToolsTok, p.TokenEncoding)
						slimLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
						appendProxyLog(ProxyLog{
							ID: slimLogID, Timestamp: time.Now().Format("15:04:05"),
							Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
							Mode:                logMode,
							Original:            origToolsJSON,
							Compiled:            compToolsJSON,
							Decision:            decision,
							Reason:              reason,
							Ratio:               ratio,
							MeasurementKind:     kind,
							MeasurementEncoding: enc,
							ValidationMethod:    "local_guards",
							ElapsedMs:           time.Since(compileStart).Milliseconds(),
							Strategy:            "local_tool_desc_slim",
						})
						logIDs = append(logIDs, slimLogID)
					}
				}
			}
			if mcpFilterRes.Changed && mcpFilterRes.FilteredCount > 0 && len(logIDs) == 0 {
				origToolsJSON := string(rawToolsSpan)
				if origToolsJSON == "" && payload["tools"] != nil {
					if rawOrig, encErr := marshalProxyValue(payload["tools"]); encErr == nil {
						origToolsJSON = string(rawOrig)
					}
				}
				compToolsJSON := origToolsJSON
				logMode, decision, reason := "dry_run", "dry_run_would_adopt", fmt.Sprintf("Dry-Run 观察模式：MCP 工具过滤（可移除 %d 项，模式 %s）可省 Token，实际已原样转发原文", mcpFilterRes.FilteredCount, mcpFilterRes.Mode)
				filteredForLog := 0
				if !dryRun {
					logMode, decision, reason = "live", "local_fast", fmt.Sprintf("MCP 工具过滤（<1ms，已移除 %d 项，模式 %s），跳过模型往返", mcpFilterRes.FilteredCount, mcpFilterRes.Mode)
					filteredForLog = mcpFilterRes.FilteredCount
					if len(filteredToolsRaw) > 0 {
						compToolsJSON = string(filteredToolsRaw)
					} else if payload["tools"] == nil {
						compToolsJSON = "[]"
					} else if rawComp, encErr := marshalProxyValue(payload["tools"]); encErr == nil {
						compToolsJSON = string(rawComp)
					}
				}
				if origToolsJSON != "" {
					ratio, kind, enc := formatLocalFastRatio(initialToolsOrig, finalToolsTok, p.TokenEncoding)
					mcpFilterLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
					appendProxyLog(ProxyLog{
						ID: mcpFilterLogID, Timestamp: time.Now().Format("15:04:05"),
						Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: "tools",
						Mode:                logMode,
						Original:            origToolsJSON,
						Compiled:            compToolsJSON,
						Decision:            decision,
						Reason:              reason,
						Ratio:               ratio,
						MeasurementKind:     kind,
						MeasurementEncoding: enc,
						ValidationMethod:    "mcp_policy_guards",
						ElapsedMs:           time.Since(compileStart).Milliseconds(),
						Strategy:            "mcp_tool_filter",
						MCPFilteredTools:    filteredForLog,
					})
					logIDs = append(logIDs, mcpFilterLogID)
				}
			}
		}
		if localFastSavedEst > savedTokens {
			localFastSavedEst = savedTokens
		}

		obs = usageTracker.snapshotObservations()
		usedLocal = usageTracker.usedLocal.Load() || schemaSavedDelta > 0 || mcpListToolsSchemaSaved > 0 || pendingToolCompacted > 0 || (toolDescSlimRes.Changed && toolDescSlimRes.TokensSaved > 0) || (mcpFilterRes.Changed && mcpFilterRes.FilteredCount > 0)
		usedCache = usageTracker.usedCache.Load()
		usedLLM = obs.llmCompileSucceeded
		valRejected = usageTracker.valRejected.Load()

		if usedLocal || pendingToolDistilled > 0 {
			localMethod := strings.Join(obs.localCompressMethods, "+")
			if localMethod == "" {
				localMethod = "local_fast"
			}
			localEvidence := make([]string, 0, 1+len(obs.localCompressMethods))
			localEvidence = append(localEvidence, fmt.Sprintf("估算节省约 %d tok", localFastSavedEst))
			localEvidence = append(localEvidence, obs.localCompressMethods...)
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageLocalCompress,
				Executed:    true,
				Status:      pipeline.StageStatusPassed,
				StartOffset: obs.localCompressStartOffset,
				Duration:    obs.localCompressDur,
				Method:      localMethod,
				Detail:      fmt.Sprintf("本地压缩/蒸馏命中（节省约 %d tok）", localFastSavedEst),
				Evidence:    localEvidence,
			})
		} else if obs.localCompressExecuted {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageLocalCompress,
				Executed:    true,
				Status:      pipeline.StageStatusSkipped,
				StartOffset: obs.localCompressStartOffset,
				Duration:    obs.localCompressDur,
				Detail:      "已执行本地无损规则检查，未触发进一步缩减",
			})
		} else {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:    pipeline.StageLocalCompress,
				Executed: false,
				Status:   pipeline.StageStatusNotApplicable,
				Detail:   "未启用或无适用本地压缩块",
			})
		}

		if usedCache {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageCacheLookup,
				Executed:    true,
				Status:      pipeline.StageStatusPassed,
				StartOffset: obs.cacheLookupStartOffset,
				Duration:    obs.cacheLookupDur,
				Method:      "compile_cache",
				Detail:      "命中已校验的编译缓存",
			})
		} else if obs.cacheLookupExecuted {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageCacheLookup,
				Executed:    true,
				Status:      pipeline.StageStatusSkipped,
				StartOffset: obs.cacheLookupStartOffset,
				Duration:    obs.cacheLookupDur,
				Method:      "compile_cache",
				Detail:      "已查询编译缓存，未命中",
			})
		} else {
			cacheDetail := "未查询编译缓存"
			if isLocalOnly {
				cacheDetail = "当前为仅本地策略（local_only），跳过 LLM 编译缓存查询"
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:    pipeline.StageCacheLookup,
				Executed: false,
				Status:   pipeline.StageStatusNotApplicable,
				Detail:   cacheDetail,
			})
		}

		if obs.llmCompileExecuted {
			llmMethod := "primary_compiler"
			if obs.llmFallbackUsed {
				llmMethod = "fallback_compiler"
			}
			llmStatus := pipeline.StageStatusPassed
			llmDetail := fmt.Sprintf("编译模型输入 %d / 输出 %d tok", usageTracker.compilerIn.Load(), usageTracker.compilerOut.Load())
			if !obs.llmCompileSucceeded || (obs.llmCompileFailed && !mutated && !(dryRun && savedTokens > 0)) {
				llmStatus = pipeline.StageStatusFailed
				if obs.llmErrorDetail != "" {
					llmDetail = "编译模型调用失败：" + obs.llmErrorDetail
				} else {
					llmDetail = "编译模型调用未返回有效压缩结果"
				}
			}
			llmEv := []string{fmt.Sprintf("输入 %d / 输出 %d tok", usageTracker.compilerIn.Load(), usageTracker.compilerOut.Load())}
			if llmStatus == pipeline.StageStatusFailed && obs.llmErrorDetail != "" {
				llmEv = append(llmEv, "错误: "+obs.llmErrorDetail)
			}
			if len(obs.llmModels) > 0 {
				llmEv = append(llmEv, "调用模型: "+strings.Join(obs.llmModels, ", "))
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageLLMCompile,
				Executed:    true,
				Status:      llmStatus,
				StartOffset: obs.llmCompileStartOffset,
				Duration:    obs.llmCompileDur,
				Method:      llmMethod,
				Detail:      llmDetail,
				Evidence:    llmEv,
			})
		} else if isLocalOnly {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:    pipeline.StageLLMCompile,
				Executed: false,
				Status:   pipeline.StageStatusNotApplicable,
				Detail:   "当前为仅本地策略（local_only），不调用编译模型",
			})
		} else if !isCompilerConfigured(p) {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:    pipeline.StageLLMCompile,
				Executed: false,
				Status:   pipeline.StageStatusNotApplicable,
				Detail:   "未配置编译模型凭据",
			})
		} else {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:    pipeline.StageLLMCompile,
				Executed: false,
				Status:   pipeline.StageStatusSkipped,
				Detail:   "跳过同步 LLM 编译",
			})
		}

		if obs.validationExecuted {
			vStatus := pipeline.StageStatusPassed
			if valRejected || obs.validationStatus == "failed" {
				vStatus = pipeline.StageStatusFailed
			} else if obs.validationStatus == "reused_validation" {
				vStatus = pipeline.StageStatusReusedValidation
			}
			vMethod := obs.validationMethod
			if vMethod == "" {
				vMethod = "local_guards"
			}
			finalDisp := "fallback_original"
			if vStatus == pipeline.StageStatusPassed || vStatus == pipeline.StageStatusReusedValidation {
				switch {
				case obs.validationRepaired && !dryRun && mutated:
					finalDisp = "adopted_after_repair"
				case dryRun && savedTokens > 0:
					finalDisp = "dry_run_would_adopt"
				case obs.validationRepaired:
					finalDisp = "adopted_after_repair"
				case mutated:
					finalDisp = "adopted"
				}
			}
			var vDetail string
			var vEvidence []string
			switch vMethod {
			case "schema_structural_guards":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "工具 Schema 裁剪结构保护通过（未运行文本字面量/语义审计）"
					vEvidence = []string{"工具 Schema 结构裁剪与字段保护通过", "未运行文本字面量/代码/数字语义审计"}
				} else {
					vDetail = "工具 Schema 裁剪结构保护未通过，已保留原定义"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			case "mcp_policy_guards":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "MCP 工具过滤策略护栏通过（已保留 builtin、历史已调用与缓存前缀工具）"
					vEvidence = []string{"MCP 工具过滤策略护栏通过（保留内置工具、历史已调用工具及缓存断点前缀）"}
				} else {
					vDetail = "MCP 工具过滤策略护栏未通过，已保留原工具列表"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			case "duplicate_backref":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "重复内容引用去重（内容哈希一致，未运行语义审计）"
					vEvidence = []string{"重复工具输出内容哈希完全一致，已折叠为引用", "未运行文本字面量/代码/数字不变量或语义审计"}
				} else {
					vDetail = "重复内容引用去重未通过，已保留原文"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			case "local_distill":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "历史工具输出结构化摘要完成（可能省略部分中间细节，未运行语义等价校验）"
					vEvidence = []string{
						"已对早期历史工具输出执行结构化摘要（保留首尾、异常/签名并标注省略量）",
						"注意：历史摘要属于有损压缩，不等同于无损或语义等价证明；可通过 tool_result_distill=off 或 local_only 严格禁用",
					}
				} else {
					vDetail = "历史工具输出结构化摘要未通过，已保留原文"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			case "local_guards":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "本地保护器校验通过（字面量/代码/数字不变量，未调用语义审计模型）"
					vEvidence = []string{"本地确定性保护器校验通过", "未调用语义审计模型"}
				} else {
					vDetail = "本地保护器校验未通过，已回退原文"
					if len(obs.validationIssues) > 0 {
						vEvidence = append([]string(nil), obs.validationIssues...)
					} else {
						vEvidence = []string{"本地确定性保护器检测到受保护项差异"}
					}
				}
			case "compare_llm":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "对比语义审计模型校验通过"
					vEvidence = []string{
						"对比语义审计模型通过",
						fmt.Sprintf("校验模型消耗 %d/%d tok", usageTracker.validatorIn.Load(), usageTracker.validatorOut.Load()),
					}
				} else {
					vDetail = "对比语义审计校验未通过，已回退原文"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			case "blind_validation":
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "盲读语义验证（Reader+Comparator）通过"
					vEvidence = []string{
						"Reader+Comparator 盲读验证通过",
						fmt.Sprintf("校验模型消耗 %d/%d tok", usageTracker.validatorIn.Load(), usageTracker.validatorOut.Load()),
					}
				} else {
					vDetail = "盲读语义验证未通过，已回退原文"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			default:
				if vStatus == pipeline.StageStatusPassed {
					vDetail = "验证通过"
				} else {
					vDetail = "验证未通过，已回退原文"
					vEvidence = append([]string(nil), obs.validationIssues...)
				}
			}
			if obs.validationRepaired && vStatus == pipeline.StageStatusReusedValidation {
				cachedMethod := obs.cacheValidationMethod
				if cachedMethod == "" {
					cachedMethod = vMethod
				}
				vDetail = "初次校验未通过，自动字面量修复后复用已校验缓存（未重复执行二次校验）"
				vEvidence = []string{
					"初次校验未通过 → 自动字面量修复已应用 → 修复候选复用已校验缓存（未重复执行二次校验）",
					"复用缓存原校验方式: " + cachedMethod,
				}
			} else if obs.validationRepaired && vStatus == pipeline.StageStatusPassed {
				vDetail = "初次校验未通过，自动字面量修复后二次校验通过"
				vEvidence = append([]string{"初次校验未通过 → 自动字面量修复已应用 → 二次校验通过"}, vEvidence...)
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:            pipeline.StageValidate,
				Executed:         true,
				Status:           vStatus,
				StartOffset:      obs.validationStartOffset,
				Duration:         obs.validationDur,
				Method:           vMethod,
				Detail:           vDetail,
				Evidence:         vEvidence,
				Attempts:         obs.validationAttempts,
				FinalDisposition: finalDisp,
			})
		} else if obs.validationReused && obs.validationRepairedReused {
			cachedMethod := obs.cacheValidationMethod
			if cachedMethod == "" {
				cachedMethod = "cached"
			}
			finalDisp := "adopted_after_repair"
			if dryRun && savedTokens > 0 {
				finalDisp = "dry_run_would_adopt"
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:            pipeline.StageValidate,
				Executed:         false,
				Status:           pipeline.StageStatusReusedValidation,
				Duration:         obs.validationDur,
				Method:           "reused_validation",
				Detail:           "自动字面量修复后复用已校验缓存，本次未重复调用校验模型",
				FinalDisposition: finalDisp,
				Evidence: []string{
					"自动字面量修复已应用 → 修复候选复用已校验缓存",
					"缓存条目原校验方式: " + cachedMethod,
					"本次请求未重复执行验证调用",
				},
				Attempts: obs.validationAttempts,
			})
		} else if obs.validationRejectionReused {
			rejMethod := obs.validationRejectionMethod
			if rejMethod == "" {
				rejMethod = "negative_cache"
			}
			ev := []string{
				"命中负校验缓存（原校验方式: " + rejMethod + "）",
				"本次请求未重复执行验证调用，沿用近期拒绝结论并回退原文",
			}
			if obs.validationReused && obs.cacheValidationMethod != "" {
				ev = append(ev, "同请求另复用已通过缓存校验: "+obs.cacheValidationMethod)
			}
			if len(obs.validationRejectionIssues) > 0 {
				ev = append(ev, obs.validationRejectionIssues...)
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:            pipeline.StageValidate,
				Executed:         false,
				Status:           pipeline.StageStatusReusedRejection,
				Method:           "reused_rejection",
				Detail:           "复用近期负校验缓存拒绝结论，本次未重复执行验证",
				FinalDisposition: "reused_rejection",
				Evidence:         ev,
				Attempts:         obs.validationAttempts,
			})
		} else if obs.validationReused {
			cachedMethod := obs.cacheValidationMethod
			if cachedMethod == "" {
				cachedMethod = "cached"
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:            pipeline.StageValidate,
				Executed:         false,
				Status:           pipeline.StageStatusReusedValidation,
				Method:           "reused_validation",
				Detail:           "复用已校验缓存条目，本次未重复调用校验模型",
				FinalDisposition: "reused_validation",
				Evidence: []string{
					"缓存条目原校验方式: " + cachedMethod,
					"本次请求未重复执行验证调用",
				},
				Attempts: obs.validationAttempts,
			})
		} else {
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:            pipeline.StageValidate,
				Executed:         false,
				Status:           pipeline.StageStatusNotApplicable,
				Method:           "not_applicable",
				Detail:           "未改写正文，无需校验",
				FinalDisposition: "not_applicable",
			})
		}
	}

	budgetExceeded := cancelCompile != nil && compileCtx.Err() != nil && r.Context().Err() == nil
	if cancelCompile != nil {
		cancelCompile()
	}
	compileElapsedMS := time.Since(compileStart).Milliseconds()
	if r.Context().Err() != nil {
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "canceled", "客户端提前断开，已放弃编译结果")
		}
		return
	}
	if len(blocks) > 0 {
		recordProxyCompileLatency(compileElapsedMS)
	}
	hadLogsBeforeBudget := len(logIDs) > 0
	if budgetExceeded {
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "budget_timeout", "编译预算耗尽，已回退原文")
			logIDs = nil
		}
		mutated = false
		origTokens = 0
		savedTokens = 0
		localFastSavedEst = 0
		pendingToolCompacted = 0
		pendingToolDistilled = 0
		pendingRoleSavings = nil
		blockStats.warmupAdoptions = nil
		mcpFilterRes = mcpToolFilterResult{}
	}

	// Ensure every structured proxy request that proceeds to upstream leaves a visible
	// original-vs-forwarded prompt record even when all blocks were protected by cache
	// prefix rules, shorter than min_runes, developer-only, non-prose, passthrough, or circuit-open.
	var fallbackDecision, fallbackStrategy, fallbackReason string
	var fallbackReasonCode telemetry.ReasonCode
	if passthroughMode {
		var snapRole, snapText string
		if passthroughFastOK {
			snapRole, snapText = ptInsp.snapRole, ptInsp.snapText
		} else {
			snapRole, snapText = extractProxyPromptSnapshot(adapter.protocol, payload)
		}
		fallbackDecision = "kept_original"
		fallbackStrategy = "passthrough_mode"
		fallbackReason = "代理处于仅透传模式（passthrough），已原样转发原文"
		fallbackReasonCode = telemetry.ReasonPassthroughPolicy
		passLabel, _ := telemetry.ReasonMeta(fallbackReasonCode)
		passLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: passLogID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: snapRole,
			Mode:     "passthrough",
			Original: snapText, Compiled: snapText,
			Decision:         fallbackDecision,
			Reason:           fallbackReason,
			ReasonCode:       fallbackReasonCode,
			ReasonLabel:      passLabel,
			ReasonDetail:     fallbackReason,
			ValidationMethod: "none",
			ElapsedMs:        compileElapsedMS,
			Strategy:         fallbackStrategy,
		})
		logIDs = append(logIDs, passLogID)
	} else if len(logIDs) == 0 && !hadLogsBeforeBudget && !mutated {
		snapRole, snapText := extractProxyPromptSnapshot(adapter.protocol, payload)
		fbProfile, hasFallback, _ := resolveFallbackProfile(cfg, p)
		fbUsable := hasFallback && isCompilerConfigured(fbProfile)
		circuitBlocked := !compilerCB.CanAdmitTarget(compilerCBTargetKey(p)) && (!fbUsable || !fallbackCompilerCB.CanAdmitTarget(compilerCBTargetKey(fbProfile)))
		fallbackDecision, fallbackStrategy, fallbackReason = detectProxyPassthroughReason(
			adapter.protocol, payload, blocks, skipCache, compressDev, budgetExceeded, circuitBlocked, policy,
		)
		logMode := "live"
		if dryRun {
			logMode = "dry_run"
		}
		fallbackLogID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: fallbackLogID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: adapter.protocol, Dialect: dialect.Name, Domains: domains, Role: snapRole,
			Mode:     logMode,
			Original: snapText, Compiled: snapText,
			Decision:         fallbackDecision,
			Reason:           fallbackReason,
			ValidationMethod: "none",
			ElapsedMs:        compileElapsedMS,
			Strategy:         fallbackStrategy,
		})
		logIDs = append(logIDs, fallbackLogID)
	}

	// Derive request-level original token total across ALL prompt blocks (including uncompressed passthrough!).
	reqOrigTokens := estOrigTotal
	if reqOrigTokens < origTokens {
		reqOrigTokens = origTokens
	}
	if reqOrigTokens == 0 {
		if passthroughFastOK {
			if ptInsp.snapText != "" {
				reqOrigTokens = countProxyTokensContext(compileCtx, ptInsp.snapText, p.TokenEncoding)
			}
		} else if _, snapText := extractProxyPromptSnapshot(adapter.protocol, payload); snapText != "" {
			reqOrigTokens = countProxyTokensContext(compileCtx, snapText, p.TokenEncoding)
		}
	}
	reqSentTokens := estCompTotal
	if dryRun || passthroughMode || !mutated {
		reqSentTokens = reqOrigTokens
	} else if reqSentTokens == 0 && reqOrigTokens > savedTokens {
		reqSentTokens = reqOrigTokens - savedTokens
	}

	if valRejected && !mutated {
		fallbackReasonCode = telemetry.ReasonValidationFailedFallback
	} else if passthroughMode {
		fallbackReasonCode = telemetry.ReasonPassthroughPolicy
	} else if !mutated && !dryRun && obs.primaryFallbackCode != "" {
		// R2-P2-05: carry structured block-level reason code directly without prose reverse-parsing.
		fallbackReasonCode = obs.primaryFallbackCode
		if fallbackStrategy == "" {
			fallbackStrategy = obs.primaryFallbackStrat
		}
		if fallbackReason == "" {
			fallbackReason = obs.primaryFallbackReason
		}
	}

	valResult := verification.NewResult("not_run", "none")
	if obs.validationExecuted {
		vMethod := obs.validationMethod
		if vMethod == "" {
			vMethod = "local_guards"
		}
		if obs.validationStatus == "reused_validation" {
			valResult = verification.NewResult("passed", "reused_validation")
		} else if obs.validationStatus == "failed" || valRejected {
			valResult = verification.NewResult("failed", vMethod, strings.Join(obs.validationIssues, "; "))
		} else {
			valResult = verification.NewResult("passed", vMethod)
		}
	} else if obs.validationReused {
		valResult = verification.NewResult("passed", "reused_validation")
	}

	hasEffectiveBlocks := len(blocks) > 0 || (toolsFast.skipped && toolsFast.meta != nil && toolsFast.meta.hadCollectedToolDescs)
	budgetTimedOut := budgetExceeded || (!mutated && obs.primaryFallbackCode == telemetry.ReasonBudgetTimeout)
	compDecision := pipeline.ResolveDecision(pipeline.RequestSummaryInput{
		DryRun:             dryRun,
		BudgetExceeded:     budgetTimedOut,
		Mutated:            mutated,
		HasBlocks:          hasEffectiveBlocks,
		OriginalTokens:     reqOrigTokens,
		SentTokens:         reqSentTokens,
		SavedTokens:        savedTokens,
		LocalFastSaved:     localFastSavedEst,
		UsedLocal:          usedLocal,
		UsedCache:          usedCache,
		UsedLLM:            usedLLM,
		UsedDistill:        pendingToolDistilled > 0,
		CompilerConfigured: isCompilerConfigured(p),
		FallbackDecision:   fallbackDecision,
		FallbackStrategy:   fallbackStrategy,
		FallbackReason:     fallbackReason,
		FallbackReasonCode: fallbackReasonCode,
		Validation:         valResult,
		CompileLatency:     time.Since(compileStart),
		Trace:              stageTrace,
	})

	babelStatus := compDecision.BabelStatusHeader()
	if passthroughMode {
		babelStatus = "passthrough"
	} else if !dryRun && !budgetTimedOut && !mutated && hasEffectiveBlocks {
		babelStatus = "fallback"
	}

	var isStream bool
	if passthroughFastOK {
		isStream = ptInsp.isStream
	} else {
		isStream, _ = payload["stream"].(bool)
		if !isStream && isGeminiStreamGeneratePath(r.URL.Path) {
			isStream = true
		}
	}
	// Preserve caller-selected streaming options. Compatible providers may reject
	// optional fields; usage is recorded only when it appears in their response.
	// 未替换任何文本时直接复用原始字节，避免对上 MB 的工具输出重新序列化。
	modifiedBody := rawBody
	modifiedBodyPoolBuf := rawBodyPoolBuf
	if mutated && !dryRun && !passthroughMode {
		ensureToolsMaterializedForMarshal := func() {
			if !toolsFast.skipped || payload["tools"] != nil {
				return
			}
			if schemaSavedDelta > 0 && len(prunedToolsSlice) > 0 {
				payload["tools"] = prunedToolsSlice
				return
			}
			if hasToolsSpan && toolsSpanStart >= 0 && toolsSpanEnd > toolsSpanStart && toolsSpanEnd <= len(rawBody) {
				if decodedTools, decErr := decodeProxyJSONValue(rawBody[toolsSpanStart:toolsSpanEnd]); decErr == nil {
					payload["tools"] = decodedTools
				}
			}
		}
		var extraSpanBacking [1]jsonRawSpanPatch
		var extraSpans []jsonRawSpanPatch
		if hasToolsSpan && !blockStats.toolDescMutated {
			if schemaSavedDelta > 0 && len(prunedToolsRaw) > 0 {
				extraSpanBacking[0] = jsonRawSpanPatch{start: toolsSpanStart, end: toolsSpanEnd, encoded: prunedToolsRaw}
				extraSpans = extraSpanBacking[:1]
			} else if toolDescSlimRes.Changed && len(slimmedToolsRaw) > 0 {
				extraSpanBacking[0] = jsonRawSpanPatch{start: toolsSpanStart, end: toolsSpanEnd, encoded: slimmedToolsRaw}
				extraSpans = extraSpanBacking[:1]
			} else if mcpFilterRes.Changed && len(filteredToolsRaw) > 0 {
				extraSpanBacking[0] = jsonRawSpanPatch{start: toolsSpanStart, end: toolsSpanEnd, encoded: filteredToolsRaw}
				extraSpans = extraSpanBacking[:1]
			}
		}
		// Keep rawBodyPoolBuf alive until the deferred release after finalizeTelemetry:
		// decodeProxyPayloadWithToolsFastPath retains zero-copy json.RawMessage slices
		// into rawBody inside payload that evaluateFastTierRouting and X-Ray read later.
		if !blockStats.unpatchableMutation && (len(blockStats.patches) > 0 || len(extraSpans) > 0) && ((schemaSavedDelta == 0 && !toolDescSlimRes.Changed && !mcpFilterRes.Changed) || len(extraSpans) > 0) {
			if patched, patchedPoolBuf, ok := patchProxyRawBodyWithSpansFastAlloc(rawBody, blockStats.patches, extraSpans, acquireProxyBodyBuf); ok {
				modifiedBody = patched
				modifiedBodyPoolBuf = patchedPoolBuf
				perfMetrics.jsonPatchFastPathHits.Add(1)
			} else {
				perfMetrics.jsonPatchFallbacks.Add(1)
				ensureToolsMaterializedForMarshal()
				if encoded, err := marshalProxyPayload(payload); err == nil {
					modifiedBody = encoded
					modifiedBodyPoolBuf = nil
				}
			}
		} else {
			perfMetrics.jsonPatchFallbacks.Add(1)
			ensureToolsMaterializedForMarshal()
			if encoded, err := marshalProxyPayload(payload); err == nil {
				modifiedBody = encoded
				modifiedBodyPoolBuf = nil
			}
		}
	}

	upstreamStart := time.Now()
	perfMetrics.proxyAddedLatency.Record(upstreamStart.Sub(reqStartedAt).Milliseconds())
	var bodyHolder *pooledBodyHolder
	if modifiedBodyPoolBuf != nil {
		if modifiedBodyPoolBuf == rawBodyPoolBuf {
			rawBodyPoolBuf = nil
		}
		bodyHolder = newPooledBodyHolder(modifiedBody, modifiedBodyPoolBuf)
		defer bodyHolder.Release()
	}

	upstreamFailovers := 0
	translatedProtoLabel := ""
	fastTierModel := ""
	tierRoutedHeader := ""
	if !dryRun && !passthroughMode &&
		matchedRouteName != "probe_override" && matchedRouteName != "header_override" &&
		len(candidates) > 0 &&
		!isCrossProtocolCandidate(routeProto, candidates[0]) &&
		strings.TrimSpace(candidates[0].ModelRewrite) == "" {
		if fm, fu, _, ok := evaluateFastTierRouting(r, routeProto, upstreamModel, payload, reqOrigTokens, candidates); ok {
			candidates = applyFastTierCandidateOverride(routeProto, candidates, fm, fu)
			fastTierModel = fm
		}
	}
	var finalizeOnce sync.Once
	finalizeTelemetry := func(upOK bool, upStatus int, finalOutcome string, realUsage proxyUpstreamUsage) {
		finalizeOnce.Do(func() {
			upStageStatus := pipeline.StageStatusPassed
			upStageDetail := fmt.Sprintf("上游响应 HTTP %d", upStatus)
			if !upOK {
				upStageStatus = pipeline.StageStatusFailed
				if upStatus > 0 {
					upStageDetail = fmt.Sprintf("上游错误 HTTP %d，未计入有效节省", upStatus)
				} else {
					upStageDetail = "上游连接中断，未计入有效节省"
				}
			}
			stageTrace.RecordObservation(pipeline.StageObservation{
				Stage:       pipeline.StageUpstreamForward,
				Executed:    true,
				Status:      upStageStatus,
				StartOffset: max(0, upstreamStart.Sub(compileStart)),
				Duration:    time.Since(upstreamStart),
				Detail:      upStageDetail,
			})

			mode := "live"
			if dryRun {
				mode = "dry_run"
			} else if passthroughMode {
				mode = "passthrough"
			}
			evtSaved := int64(0)
			if dryRun && upOK && savedTokens > 0 {
				evtSaved = int64(savedTokens)
			} else if !dryRun && !passthroughMode && mutated && upOK && savedTokens > 0 {
				evtSaved = int64(savedTokens)
			}
			evtLocalFastSaved := int64(0)
			if !passthroughMode && upOK && localFastSavedEst > 0 {
				evtLocalFastSaved = int64(localFastSavedEst)
			}
			evtOrig := int64(reqOrigTokens)
			evtSent := int64(reqOrigTokens)
			if !dryRun && !passthroughMode && upOK && evtSaved > 0 && int64(reqOrigTokens) >= evtSaved {
				evtSent = int64(reqOrigTokens) - evtSaved
			}
			reasonCode := compDecision.Reason
			reasonLabel := compDecision.ReasonLabel
			reasonDetail := compDecision.ReasonDetail
			if !upOK {
				reasonCode = telemetry.ReasonUpstreamError
				reasonLabel, reasonDetail = telemetry.ReasonMeta(reasonCode)
			}

			pricingModel := upstreamModel
			if tierRoutedHeader != "" && fastTierModel != "" {
				pricingModel = fastTierModel
			}
			consumerPricing, consumerPricingBasis := resolveConsumerPricingSnapshot(p, adapter.protocol, pricingModel)
			tokenEnc := normalizeTokenEncoding(p.TokenEncoding)
			localSrc := "heuristic"
			if tokenEnc != "estimate" && !passthroughHeuristic {
				localSrc = "tokenizer"
			}
			origSrc := localSrc
			sentSrc := localSrc
			// A-P1-02: ONLY label Original or Sent as "provider" when that exact stored value
			// actually came from realUsage.PromptTokens; never label a local count as "provider".
			if upOK && !dryRun && realUsage.PromptTokens > 0 {
				evtSent = int64(realUsage.PromptTokens)
				sentSrc = "provider"
				if !mutated && evtSaved == 0 {
					evtOrig = int64(realUsage.PromptTokens)
					origSrc = "provider"
				}
			}
			savingsSrc := "estimated"
			if origSrc == "provider" && sentSrc == "provider" {
				savingsSrc = "derived"
			}
			mq := telemetry.MeteringQuality{
				Original: origSrc,
				Sent:     sentSrc,
				Savings:  savingsSrc,
				Pricing:  consumerPricingBasis,
			}
			exactMetering := origSrc == "provider" && sentSrc == "provider"

			evt := telemetry.RequestCompleted{
				RequestID:                   requestID,
				DryRunExperimentID:          dryRunExperimentID,
				Timestamp:                   time.Now(),
				Protocol:                    adapter.protocol,
				ClientName:                  clientName,
				Profile:                     p.Name,
				UpstreamModel:               upstreamModel,
				Outcome:                     finalOutcome,
				Mode:                        mode,
				Strategy:                    string(compDecision.Strategy),
				CompressionSource:           compDecision.CompressionSource,
				CacheHit:                    usedCache,
				UpstreamStatus:              upStatus,
				UpstreamOK:                  upOK,
				ReasonCode:                  reasonCode,
				ReasonLabel:                 reasonLabel,
				ReasonDetail:                reasonDetail,
				BlockReasons:                obs.blockReasons,
				OriginalTokens:              evtOrig,
				SentTokens:                  evtSent,
				SavedTokens:                 evtSaved,
				LocalFastSavedTokens:        evtLocalFastSaved,
				UpstreamPromptTokens:        int64(realUsage.PromptTokens),
				UpstreamCachedTokens:        int64(realUsage.CachedTokens),
				UpstreamCacheCreationTokens: int64(realUsage.CacheCreationTokens),
				CompilerInputTokens:         usageTracker.compilerIn.Load(),
				CompilerOutputTokens:        usageTracker.compilerOut.Load(),
				ValidatorInputTokens:        usageTracker.validatorIn.Load(),
				ValidatorOutputTokens:       usageTracker.validatorOut.Load(),
				ModelCallsAccounted:         true,
				CompilerCostUSD:             obs.compilerCostUSD,
				ValidatorCostUSD:            obs.validatorCostUSD,
				ExactMetering:               exactMetering,
				MeteringQuality:             mq,
				PricingBasis:                consumerPricingBasis,
				TokenEncoding:               tokenEnc,
				PricingSnapshot:             consumerPricing,
				LatencyMs:                   time.Since(reqStartedAt).Milliseconds(),
				CompileLatencyMs:            compileElapsedMS,
				Stages:                      stageTrace.Stages(),
			}
			evt = telemetryBus.EmitRequestCompleted(evt)
			if mode != "dry_run" && !passthroughMode && upOK && mutated && len(blockStats.warmupAdoptions) > 0 {
				for _, wa := range blockStats.warmupAdoptions {
					warmupEconomics.RecordAdoptionWithRate(wa.cacheKey, wa.savedTokens, wa.consumerInputUSDPer1M)
				}
			}
			if mode != "dry_run" && upOK && evt.OriginalTokens > 0 {
				proxyMetrics.totalOrigTokensTotal.Add(uint64(evt.OriginalTokens))
				proxyMetrics.totalSentTokensTotal.Add(uint64(evt.SentTokens))
			}
			if upOK && evt.OriginalTokens > 0 {
				var warmXRayTools []xrayDefinedToolEntry
				if toolsFast.skipped && toolsFast.meta != nil {
					warmXRayTools = toolsFast.meta.xrayTools
				}
				coldPassthrough := !usedCache && !mutated && evt.SavedTokens == 0 && mode == "live"
				var xrayFileSaved map[string]int64
				if !dryRun && !passthroughMode && mutated && len(blockStats.fileSavedByPath) > 0 {
					xrayFileSaved = blockStats.fileSavedByPath
				}
				recordProxyXRaySnapshotWithPrecomputedTools(routeProto, upstreamModel, payload, warmXRayTools, evt.OriginalTokens, evt.SavedTokens, coldPassthrough, xrayFileSaved, !dryRun && !passthroughMode && mutated)
			}
			if !dryRun && evt.OriginalTokens > 0 {
				var sessionNetSavedUSD float64
				if upOK && (consumerPricing.ConsumerInputUSDPer1M > 0 || evt.CompilerCostUSD > 0 || evt.ValidatorCostUSD > 0) {
					var gross float64
					if consumerPricing.ConsumerInputUSDPer1M > 0 && evt.SavedTokens > 0 {
						gross = (float64(evt.SavedTokens) / 1e6) * consumerPricing.ConsumerInputUSDPer1M
					}
					sessionNetSavedUSD = telemetry.RoundUSD(gross - evt.CompilerCostUSD - evt.ValidatorCostUSD)
				}
				sessionFP := computeProxySessionFingerprint(routeProto, upstreamModel, payload, passthroughFastOK, ptInsp)
				recordProxySessionTurn(
					sessionFP,
					clientName,
					routeProto,
					pricingModel,
					evt.OriginalTokens,
					evt.SentTokens,
					evt.SavedTokens,
					evt.UpstreamCachedTokens,
					sessionNetSavedUSD,
					tierRoutedHeader != "",
					guardDec.Triggered,
					finalOutcome,
				)
			}
			metering := evt.BuildMetering()
			enrichProxyLogsInspector(logIDs, inspectorUpdatePayload{
				RequestID:     requestID,
				ClientName:    clientName,
				UpstreamModel: upstreamModel,
				Mode:          mode,
				ReasonCode:    evt.ReasonCode,
				ReasonLabel:   evt.ReasonLabel,
				ReasonDetail:  evt.ReasonDetail,
				WhyAdopted:    compDecision.WhyAdopted,
				Stages:        evt.Stages,
				BlockReasons:  obs.blockReasons,
				Metering:      &metering,
			})
			if routeLogName != "" || upstreamFailovers > 0 || translatedProtoLabel != "" || tierRoutedHeader != "" || guardDec.LogAlert != "" {
				applyProxyLogRoutingAndGuardMeta(logIDs, routeLogName, upstreamFailovers, translatedProtoLabel, tierRoutedHeader, guardDec.LogAlert)
			}
			if !dryRun && !passthroughMode && !budgetExceeded && mcpFilterRes.FilteredCount > 0 {
				applyMCPFilterMetaToProxyLogs(logIDs, mcpFilterRes.FilteredCount)
			}
			if probeCap != nil {
				probeCap.mu.Lock()
				probeCap.completed = true
				probeCap.event = evt
				probeCap.decision = string(compDecision.Outcome)
				probeCap.compilerCalled = obs.llmCompileExecuted || usageTracker.compilerIn.Load() > 0 || usageTracker.validatorIn.Load() > 0
				probeCap.mu.Unlock()
			}
		})
	}

	resp, failovers, winningTargetProto, winningModel, err, errHTTPStatus := executeStructuredCandidates(r, adapter, routeProto, upstreamModel, candidates, modifiedBody, bodyHolder, isStream)
	upstreamFailovers = failovers
	if winningTargetProto != "" && winningTargetProto != routeProto {
		translatedProtoLabel = formatTranslatedProtocolHeader(routeProto, winningTargetProto)
	}
	if fastTierModel != "" && strings.EqualFold(strings.TrimSpace(winningModel), fastTierModel) {
		tierRoutedHeader = formatTierRoutedHeader(upstreamModel, fastTierModel)
	}
	if err != nil {
		if r.Context().Err() != nil {
			recordProxyProtocolStats(adapter.protocol, 0)
			if dryRun {
				proxyMetrics.dryRunTotal.Add(1)
			}
			if len(logIDs) > 0 {
				markProxyLogsUpstreamOutcomeWithStatus(logIDs, "canceled", "客户端提前断开，上游尚未返回响应头", 0)
			}
			finalizeTelemetry(false, 0, "canceled", proxyUpstreamUsage{})
			emitProxyTerminalLog(adapter.protocol, "canceled", compileElapsedMS, 0, 0, len(blocks), 0, time.Since(reqStartedAt).Milliseconds())
			return
		}
		if errHTTPStatus == 0 {
			errHTTPStatus = http.StatusBadGateway
		}
		proxyMetrics.upstreamErrorTotal.Add(1)
		if len(logIDs) > 0 {
			note := "上游转发失败，未计入有效节省"
			var ufErr *protocol.UnsupportedFeatureError
			if errors.As(err, &ufErr) {
				note = "跨协议转换拒绝不支持特性：" + ufErr.Error()
			}
			markProxyLogsUpstreamOutcomeWithStatus(logIDs, "upstream_error", note, errHTTPStatus)
		}
		finalizeTelemetry(false, errHTTPStatus, "upstream_error", proxyUpstreamUsage{})
		setDiagnosticHeader(w.Header(), "X-Babel-Request-Id", requestID)
		setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
		emitUpstreamRouteHeaders(w.Header(), routeHeaderName, upstreamFailovers)
		emitGuardrailAndTierHeaders(w.Header(), guardDec, tierRoutedHeader)
		if reqOrigTokens > 0 {
			setDiagnosticHeader(w.Header(), "X-Babel-Request-Original-Tokens", strconv.Itoa(reqOrigTokens))
			setDiagnosticHeader(w.Header(), "X-Babel-Request-Sent-Tokens", strconv.Itoa(reqSentTokens))
		}
		errType := "api_error"
		errMsg := fmt.Sprintf("上游转发失败: %s", sanitizeOutboundError(err).Error())
		if errHTTPStatus == http.StatusBadRequest || errHTTPStatus == http.StatusLoopDetected {
			errType = "invalid_request_error"
			errMsg = sanitizeOutboundError(err).Error()
		}
		writeProxyError(w, adapter.protocol, errHTTPStatus, errType, errMsg)
		emitProxyTerminalLog(adapter.protocol, "upstream_error", compileElapsedMS, 0, 0, len(blocks), errHTTPStatus, time.Since(reqStartedAt).Milliseconds())
		return
	}
	respBody := wrapIdleTimeoutBody(resp.Body, proxyStreamIdleTimeout())
	defer respBody.Close()
	if rejectProxyRedirectForProtocol(w, adapter.protocol, resp) {
		proxyMetrics.upstreamErrorTotal.Add(1)
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcomeWithStatus(logIDs, "upstream_error", fmt.Sprintf("上游重定向 (HTTP %d) 已拒绝，未计入有效节省", resp.StatusCode), resp.StatusCode)
		}
		finalizeTelemetry(false, resp.StatusCode, "upstream_error", proxyUpstreamUsage{})
		emitProxyTerminalLog(adapter.protocol, "upstream_error", compileElapsedMS, 0, 0, len(blocks), http.StatusBadGateway, time.Since(reqStartedAt).Milliseconds())
		return
	}

	// Only book realized adopted/protocol/role/tool-compaction savings after upstream
	// completes body/SSE transfer cleanly without transport abort or in-band SSE error;
	// failed or aborted upstream requests must never inflate ROI or claim adopted logs.
	upstreamOK := resp.StatusCode >= 200 && resp.StatusCode < 300
	if !upstreamOK {
		proxyMetrics.upstreamErrorTotal.Add(1)
		babelStatus = "upstream_error"
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcomeWithStatus(logIDs, "upstream_error", fmt.Sprintf("上游返回 HTTP %d，未计入有效节省", resp.StatusCode), resp.StatusCode)
		}
	}
	termOrig, termSaved := origTokens, savedTokens
	if !upstreamOK {
		termOrig, termSaved = 0, 0
	}
	defer func(upstreamCode int) {
		emitProxyTerminalLog(adapter.protocol, babelStatus, compileElapsedMS, termOrig, termSaved, len(blocks), upstreamCode, time.Since(reqStartedAt).Milliseconds())
	}(resp.StatusCode)

	if budgetExceeded {
		proxyMetrics.budgetTimeoutTotal.Add(1)
	}

	bookSuccess := func(realUsage proxyUpstreamUsage) {
		protoSaved := 0
		if !dryRun && mutated && upstreamOK && savedTokens > 0 {
			protoSaved = savedTokens
		}
		recordProxyProtocolStats(adapter.protocol, protoSaved)
		if upstreamOK && len(logIDs) > 0 {
			markProxyLogsUpstreamOutcomeWithStatus(logIDs, "", "", resp.StatusCode)
		}
		finalOutcome := string(compDecision.Outcome)
		if !upstreamOK {
			finalOutcome = "upstream_error"
		}
		switch {
		case dryRun:
			proxyMetrics.dryRunTotal.Add(1)
			proxyMetrics.passthroughTotal.Add(1)
			if upstreamOK && savedTokens > 0 {
				proxyMetrics.dryRunWouldAdoptTotal.Add(1)
				proxyMetrics.dryRunOrigTokensTotal.Add(uint64(origTokens))
				proxyMetrics.dryRunPotentialSavedTokensTotal.Add(uint64(savedTokens))
			}
		case mutated && upstreamOK:
			proxyMetrics.adoptedTotal.Add(1)
			if savedTokens > 0 {
				proxyMetrics.adoptedOrigTokensTotal.Add(uint64(origTokens))
				proxyMetrics.adoptedSavedTokensTotal.Add(uint64(savedTokens))
			}
			if pendingToolCompacted > 0 {
				proxyMetrics.toolResultCompactedTotal.Add(uint64(pendingToolCompacted))
			}
			if pendingToolDistilled > 0 {
				proxyMetrics.toolResultDistilledTotal.Add(uint64(pendingToolDistilled))
			}
			for _, rs := range pendingRoleSavings {
				recordProxyRoleSavings(rs.role, rs.orig, rs.saved)
			}
		default:
			proxyMetrics.passthroughTotal.Add(1)
		}
		finalizeTelemetry(upstreamOK, resp.StatusCode, finalOutcome, realUsage)
	}

	failMidStream := func(decision, note string, isUpstreamErr bool) {
		recordProxyProtocolStats(adapter.protocol, 0)
		if dryRun {
			proxyMetrics.dryRunTotal.Add(1)
		}
		if !upstreamOK {
			finalizeTelemetry(false, resp.StatusCode, "upstream_error", proxyUpstreamUsage{})
			return
		}
		if isUpstreamErr {
			proxyMetrics.upstreamErrorTotal.Add(1)
		}
		babelStatus = decision
		termOrig, termSaved = 0, 0
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcomeWithStatus(logIDs, decision, note, resp.StatusCode)
		}
		finalizeTelemetry(false, resp.StatusCode, decision, proxyUpstreamUsage{})
	}

	copyProxyResponseHeaders(w.Header(), resp.Header)
	setDiagnosticHeader(w.Header(), "X-Babel-Request-Id", requestID)
	setDiagnosticHeader(w.Header(), "X-Babel-Status", babelStatus)
	setDiagnosticHeader(w.Header(), "X-Babel-Compile-Ms", fmt.Sprintf("%d", compileElapsedMS))
	emitUpstreamRouteHeaders(w.Header(), routeHeaderName, upstreamFailovers)
	emitGuardrailAndTierHeaders(w.Header(), guardDec, tierRoutedHeader)
	if adaptiveBudget.Active {
		setDiagnosticHeader(w.Header(), "X-Babel-Adaptive-Budget", "active")
	}
	if bypassCacheGuard {
		setDiagnosticHeader(w.Header(), "X-Babel-Cache-Guard", "bypassed")
	}
	if !dryRun && !passthroughMode && !budgetExceeded && mcpFilterRes.FilteredCount > 0 {
		setDiagnosticHeader(w.Header(), "X-Babel-MCP-Filtered-Tools", strconv.Itoa(mcpFilterRes.FilteredCount))
		if deferredHeader := sanitizeMCPDeferredServersHeader(mcpFilterRes.DeferredServers); deferredHeader != "" {
			setDiagnosticHeader(w.Header(), "X-Babel-MCP-Deferred-Servers", deferredHeader)
		}
	}
	if reqOrigTokens > 0 {
		setDiagnosticHeader(w.Header(), "X-Babel-Request-Original-Tokens", strconv.Itoa(reqOrigTokens))
		setDiagnosticHeader(w.Header(), "X-Babel-Request-Sent-Tokens", strconv.Itoa(reqSentTokens))
	}
	if upstreamOK {
		if dryRun && savedTokens > 0 {
			setDiagnosticHeader(w.Header(), "X-Babel-Dry-Run-Saved-Tokens", strconv.Itoa(savedTokens))
		} else if !dryRun && mutated && savedTokens > 0 {
			setDiagnosticHeader(w.Header(), "X-Babel-Original-Tokens", strconv.Itoa(origTokens))
			setDiagnosticHeader(w.Header(), "X-Babel-Saved-Tokens", strconv.Itoa(savedTokens))
		}
	}
	if translatedProtoLabel != "" {
		setDiagnosticHeader(w.Header(), "X-Babel-Translated-Protocol", translatedProtoLabel)
		responseModel := firstNonEmpty(strings.TrimSpace(winningModel), strings.TrimSpace(upstreamModel))
		handleTranslatedProxyResponse(
			w, r, adapter, routeProto, winningTargetProto, responseModel,
			resp, respBody, isStream, upstreamOK, reqStartedAt,
			logIDs, estOrigTotal, estCompTotal, bookSuccess, failMidStream,
		)
		return
	}
	w.WriteHeader(resp.StatusCode)

	contentEncoding := normalizeProxyContentEncoding(resp.Header)
	hasEncodedBody := contentEncoding != "" && contentEncoding != "identity"
	useSSE := isEventStreamResponse(resp) || (isStream && resp.StatusCode >= 200 && resp.StatusCode < 300)
	if !useSSE {
		writeTimeout := proxyStreamWriteTimeout()
		canExtractCompressed := upstreamOK && (contentEncoding == "gzip" || contentEncoding == "x-gzip" || contentEncoding == "deflate")
		if (hasEncodedBody && !canExtractCompressed) || resp.ContentLength > maxProxyUsageCaptureBytes {
			if copyErr := copyProxyBodyWithWriteDeadline(w, respBody, nil, writeTimeout); copyErr != nil {
				if r.Context().Err() == nil {
					failMidStream("upstream_error", "上游响应正文转发中途中断："+sanitizeOutboundError(copyErr).Error(), true)
					panic(http.ErrAbortHandler)
				}
				failMidStream("canceled", "客户端提前断开，响应未完成", false)
				return
			}
			bookSuccess(proxyUpstreamUsage{})
			return
		}
		respBytes, copyErr := forwardProxyResponseBodyWithWriteDeadline(w, respBody, writeTimeout)
		if copyErr != nil {
			if r.Context().Err() == nil {
				failMidStream("upstream_error", "上游响应正文转发中途中断："+sanitizeOutboundError(copyErr).Error(), true)
				panic(http.ErrAbortHandler)
			}
			failMidStream("canceled", "客户端提前断开，响应未完成", false)
			return
		}
		if len(respBytes) > 0 && hasEncodedBody {
			respBytes = decompressBoundedProxyUsageBody(respBytes, contentEncoding)
		}
		if upstreamOK && len(respBytes) > 0 && adapter.checkResponseError != nil {
			if errStatus, failed := adapter.checkResponseError(respBytes); failed {
				failMidStream("upstream_error", fmt.Sprintf("上游响应状态为 %s，未计入有效节省", errStatus), true)
				return
			}
		}
		var realUsage proxyUpstreamUsage
		if len(respBytes) > 0 {
			realUsage = adapter.extractUsage(respBytes)
			if realUsage.PromptTokens > 0 {
				applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
			}
		}
		bookSuccess(realUsage)
		return
	}

	pw := newProxyDeadlineWriter(w, proxyStreamWriteTimeout())
	defer pw.Clear()
	if err := pw.WriteAndFlush(nil); err != nil {
		failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
		return
	}
	bufPtr := proxyStreamBufPool.Get().(*[]byte)
	defer putProxyStreamBuf(bufPtr)
	buf := *bufPtr
	var sampler *sseUsageSampler
	if !hasEncodedBody {
		sampler = adapter.newSSESampler()
	}
	firstChunkRecorded := false
	firstContentRecorded := false
	for {
		n, readErr := respBody.Read(buf)
		if n > 0 {
			chunkStart := time.Now()
			if !firstChunkRecorded {
				firstChunkRecorded = true
				perfMetrics.firstChunkLatency.Record(chunkStart.Sub(reqStartedAt).Milliseconds())
			}
			chunk := buf[:n]
			if writeErr := pw.WriteAndFlush(chunk); writeErr != nil {
				failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
				return
			}
			if sampler != nil {
				sampler.Write(chunk)
				if !firstContentRecorded && sampler.sawContentData {
					firstContentRecorded = true
					perfMetrics.ttftLatency.Record(chunkStart.Sub(reqStartedAt).Milliseconds())
				}
			} else if !firstContentRecorded {
				firstContentRecorded = true
				perfMetrics.ttftLatency.Record(chunkStart.Sub(reqStartedAt).Milliseconds())
			}
			perfMetrics.sseForwardDelayUS.Record(time.Since(chunkStart).Microseconds())
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				if r.Context().Err() == nil {
					failMidStream("upstream_error", "上游 SSE 流中途中断："+sanitizeOutboundError(readErr).Error(), true)
					panic(http.ErrAbortHandler)
				}
				failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
				return
			}
			break
		}
	}

	if sampler != nil && sampler.HasError() {
		failMidStream("upstream_error", "上游 SSE 流内返回错误帧，未计入有效节省", true)
		return
	}
	if sampler != nil && upstreamOK && (isEventStreamResponse(resp) || sampler.SawEvents()) && !sampler.IsComplete() {
		failMidStream("upstream_error", "上游 SSE 流未收到协议结束标记即提前结束，未计入有效节省", true)
		return
	}
	var realUsage proxyUpstreamUsage
	if sampler != nil {
		realUsage = sampler.Usage()
		if realUsage.PromptTokens > 0 {
			applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
		}
	}
	bookSuccess(realUsage)
}

const maxProxyUsageCaptureBytes = 1 << 20

type proxyUsageCapture struct {
	data     []byte
	exceeded bool
}

func (capture *proxyUsageCapture) Write(p []byte) (int, error) {
	n := len(p)
	if capture.exceeded {
		return n, nil
	}
	if n > maxProxyUsageCaptureBytes-len(capture.data) {
		capture.data = nil
		capture.exceeded = true
		return n, nil
	}
	needed := len(capture.data) + n
	if needed > cap(capture.data) {
		capacity := 2 * cap(capture.data)
		if capacity < needed {
			capacity = needed
		}
		if capacity > maxProxyUsageCaptureBytes {
			capacity = maxProxyUsageCaptureBytes
		}
		grown := make([]byte, len(capture.data), capacity)
		copy(grown, capture.data)
		capture.data = grown
	}
	capture.data = append(capture.data, p...)
	return n, nil
}

// Response bytes always flow to the caller; the optional usage copy is bounded.
// Once a response exceeds the limit, discard its capture instead of truncating
// the response or interpreting a partial JSON document as complete usage.
func forwardProxyResponseBody(dst io.Writer, src io.Reader) ([]byte, error) {
	capture := &proxyUsageCapture{}
	if _, err := io.Copy(io.MultiWriter(dst, capture), src); err != nil {
		return nil, err
	}
	return capture.data, nil
}

func forwardProxyResponseBodyWithWriteDeadline(w http.ResponseWriter, src io.Reader, writeTimeout time.Duration) ([]byte, error) {
	capture := &proxyUsageCapture{}
	if err := copyProxyBodyWithWriteDeadline(w, src, capture, writeTimeout); err != nil {
		return nil, err
	}
	return capture.data, nil
}

func normalizeProxyContentEncoding(h http.Header) string {
	vals := h.Values("Content-Encoding")
	if len(vals) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(strings.Join(vals, ",")))
}

func readBoundedDecompressedUsage(r io.Reader) ([]byte, bool) {
	decoded, err := io.ReadAll(io.LimitReader(r, maxProxyUsageCaptureBytes+1))
	if err != nil || len(decoded) > maxProxyUsageCaptureBytes {
		return nil, false
	}
	return decoded, true
}

// decompressBoundedProxyUsageBody inflates captured gzip/deflate non-SSE usage
// bodies within maxProxyUsageCaptureBytes so compressed 2xx JSON responses still
// report accurate upstream token counts without inflating raw streams to clients.
func decompressBoundedProxyUsageBody(compressed []byte, contentEncoding string) []byte {
	switch contentEncoding {
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil
		}
		defer gr.Close()
		decoded, ok := readBoundedDecompressedUsage(gr)
		if !ok {
			return nil
		}
		return decoded
	case "deflate":
		if zr, err := zlib.NewReader(bytes.NewReader(compressed)); err == nil {
			defer zr.Close()
			if decoded, ok := readBoundedDecompressedUsage(zr); ok {
				return decoded
			}
			return nil
		}
		// Some non-standard servers send raw RFC 1951 deflate without a zlib wrapper.
		fr := flate.NewReader(bytes.NewReader(compressed))
		defer fr.Close()
		decoded, ok := readBoundedDecompressedUsage(fr)
		if !ok {
			return nil
		}
		return decoded
	default:
		return nil
	}
}

func rejectProxyRedirect(w http.ResponseWriter, resp *http.Response) bool {
	return rejectProxyRedirectForProtocol(w, "openai", resp)
}

func rejectProxyRedirectForProtocol(w http.ResponseWriter, protocol string, resp *http.Response) bool {
	if resp.StatusCode < 300 || resp.StatusCode >= 400 || resp.StatusCode == http.StatusNotModified {
		return false
	}
	// Relaying Location would let an auto-following SDK perform the same unsafe
	// replay. Report the error without that header or the provider's response body.
	setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
	writeProxyError(w, protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("上游重定向已拒绝 (HTTP %d)，请直接配置最终请求地址", resp.StatusCode))
	return true
}
