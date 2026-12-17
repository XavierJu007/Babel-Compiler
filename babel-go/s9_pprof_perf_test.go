package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
	"unsafe"
)

// referenceScanJSONStringEnd is the exact scalar baseline implementation used
// for differential verification of the 8-byte SWAR scanJSONStringEnd.
func referenceScanJSONStringEnd(b []byte, start int) (int, bool) {
	if start >= len(b) || b[start] != '"' {
		return 0, false
	}
	pos := start + 1
	for pos < len(b) {
		c := b[pos]
		if c == '"' {
			return pos + 1, true
		}
		if c == '\\' {
			if pos+1 >= len(b) {
				return 0, false
			}
			switch b[pos+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				pos += 2
			case 'u':
				if pos+5 >= len(b) ||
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

// referenceContainsASCIIFold is the exact scalar baseline implementation used
// for differential verification of SIMD-anchored containsASCIIFold.
func referenceContainsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerNeedle[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b |= 0x20
		}
		if b != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c |= 0x20
			}
			if c != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func TestS9_SWARScanJSONStringEndParity(t *testing.T) {
	check := func(name string, raw []byte, start int) {
		t.Helper()
		gotEnd, gotOK := scanJSONStringEnd(raw, start)
		wantEnd, wantOK := referenceScanJSONStringEnd(raw, start)
		if gotEnd != wantEnd || gotOK != wantOK {
			t.Fatalf("%s: scanJSONStringEnd(start=%d) = (%d, %v), want (%d, %v) for %q",
				name, start, gotEnd, gotOK, wantEnd, wantOK, raw)
		}
	}

	// 1. Every single byte value 0x00..0xFF at every alignment lane 0..15.
	for bv := 0; bv <= 0xFF; bv++ {
		for lane := 0; lane < 16; lane++ {
			buf := make([]byte, 0, 1+lane+1+16+1)
			buf = append(buf, '"')
			for i := 0; i < lane; i++ {
				buf = append(buf, 'a'+byte(i%26))
			}
			buf = append(buf, byte(bv))
			buf = append(buf, "0123456789abcdef\""...)
			check(fmt.Sprintf("byte_0x%02x_lane_%d", bv, lane), buf, 0)
		}
	}

	// 2. UTF-8 multibyte runs (2-byte, 3-byte CJK, 4-byte emoji), high bytes 0x80..0x9F,
	//    escapes, \uXXXX, invalid escapes, and truncations across 8-byte boundaries.
	cases := []struct {
		name  string
		raw   []byte
		start int
	}{
		{"empty_buf", nil, 0},
		{"not_quote", []byte(`abc"`), 0},
		{"empty_string", []byte(`""`), 0},
		{"unterminated_empty", []byte(`"`), 0},
		{"unterminated_16B", []byte(`"0123456789abcdef`), 0},
		{"unterminated_escape", []byte(`"01234567\`), 0},
		{"bad_escape", []byte(`"01234567\x"`), 0},
		{"short_unicode_escape", []byte(`"01234567\u123"`), 0},
		{"bad_hex_unicode_escape", []byte(`"01234567\u123g"`), 0},
		{"valid_unicode_escape", []byte(`"01234567\u4e2d\u6587abcdef0123456789"`), 0},
		{"all_escapes", []byte(`"prefix \" \\ \/ \b \f \n \r \t \u00Ab suffix 0123456789"`), 0},
		{"cjk_and_emoji", []byte(`"中文测试🚀🔥✨多字节UTF-8边界验证0123456789中文结束"`), 0},
		{"high_bytes_80_9f", append(append([]byte{'"'}, []byte{0x80, 0x81, 0x8f, 0x90, 0x9e, 0x9f, 0xa0, 0xfe, 0xff}...), '"'), 0},
		{"control_after_utf8", append(append([]byte(`"中文边界测试`), 0x1f), []byte(`after"`)...), 0},
		{"del_0x7f_allowed", []byte{'"', 'a', 'b', 'c', 'd', 'e', 'f', 'g', 0x7f, 'h', 'i', '"'}, 0},
		{"nonzero_start", []byte(`{"k":"value with \n escape and 中文🚀"}`), 5},
		{"long_with_many_escapes", []byte(`"` + strings.Repeat("line with 中文🚀 and \\\"quoted\\\" text\\n", 64) + `"`), 0},
	}
	for _, tc := range cases {
		check(tc.name, tc.raw, tc.start)
	}

	// 3. Also verify decodeProxyPayload SWAR parseString / parseStringSlow parity vs encoding/json.
	jsonInputs := []string{
		`{"s":"plain ascii 0123456789abcdefghijklmnop"}`,
		`{"s":"escaped \"quote\" \\slash\\ \n\r\t\b\f \/ \u4e2d\uD83D\uDE80 tail 0123456789"}`,
		`{"s":"中文UTF-8混合ASCII0123456789🚀🔥✨"}`,
		`{"s":"` + strings.Repeat("abcdef0123456789\\n", 100) + `"}`,
	}
	for idx, js := range jsonInputs {
		got, err := decodeProxyPayload([]byte(js))
		if err != nil {
			t.Fatalf("case %d decodeProxyPayload failed: %v", idx, err)
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(js), &want); err != nil {
			t.Fatalf("case %d json.Unmarshal failed: %v", idx, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d mismatch:\ngot:  %#v\nwant: %#v", idx, got, want)
		}
	}
	// Control byte inside JSON string must still be rejected by decodeProxyPayload.
	for ctrl := byte(0); ctrl < 0x20; ctrl++ {
		bad := append(append([]byte(`{"s":"0123456789`), ctrl), []byte(`tail"}`)...)
		if _, err := decodeProxyPayload(bad); err == nil {
			t.Fatalf("decodeProxyPayload accepted unescaped control byte 0x%02x", ctrl)
		}
	}
}

func TestS9_ContainsASCIIFoldParityAndZeroAllocs(t *testing.T) {
	haystacks := []string{
		"",
		"a",
		"A",
		"abc",
		"ABC",
		"aaaab",
		"aaBaa",
		"baab",
		"FoObAr_BaZ-12345",
		"prefix_ONLY_UPPER_END",
		"   spaces   and   UPPERCASE   WORDS   ",
		"中文与English混排_Timeout-Error_Code:504",
		strings.Repeat("System prompt invariant requirement block with structured rules. ", 120) + "Target_Needle_XYZ",
		strings.Repeat("EEEEEEeeeeee", 50) + "z",
	}
	needles := []string{
		"",
		"a",
		"A", // uppercase in lowerNeedle must return false identically to scalar
		"z",
		"_",
		" ",
		"  ",
		"abc",
		"aab",
		"baa",
		"aa",
		"foobar",
		"foobar_baz-12345",
		"only_upper_end",
		"uppercase   words",
		"timeout-error_code:504",
		"target_needle_xyz",
		"nonexistent_needle_xyz",
		"nonexistentonlyletters",
		"eeeeeeez",
		"e ",
		" e",
		"中文",
		"abcA",
		strings.Repeat("x", 64),
	}

	for _, s := range haystacks {
		for _, needle := range needles {
			got := containsASCIIFold(s, needle)
			want := referenceContainsASCIIFold(s, needle)
			if got != want {
				t.Fatalf("containsASCIIFold(%q, %q) = %v, want %v", s, needle, got, want)
			}
		}
	}

	// Zero-allocation guarantee.
	big := strings.Repeat("Shared invariant system prompt text without secrets. ", 250)
	for _, needle := range []string{"nonexistent_needle_xyz", "nonexistentonlyletters", "invariant", "x", "_"} {
		allocs := testing.AllocsPerRun(20, func() {
			_ = containsASCIIFold(big, needle)
		})
		if allocs != 0 {
			t.Fatalf("containsASCIIFold(%q) allocated %.1f times, want 0", needle, allocs)
		}
	}
}

func TestS9_TruncateProxyLogTextIdempotencyAndUTF8(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		maxBytes int
	}{
		{"ascii_64k", strings.Repeat("0123456789abcdef", 8192), maxProxyLogTextBytes},
		{"escaped_64k", strings.Repeat("line with \"quotes\" and 中文\\n\n", 4096), maxProxyLogTextBytes},
		{"escaped_fits_between_cut_and_max", strings.Repeat("a\"b\n", 16380), maxProxyLogTextBytes},
		{"cjk_64k_boundary", strings.Repeat("a", maxProxyLogTextBytes-len(proxyLogTruncSuffix)-1) + "中文边界测试" + strings.Repeat("b", 100), maxProxyLogTextBytes},
		{"emoji_4byte_boundary", strings.Repeat("a", maxProxyLogTextBytes-len(proxyLogTruncSuffix)-2) + "🚀🔥✨" + strings.Repeat("c", 100), maxProxyLogTextBytes},
		{"small_limit_16", "中文" + strings.Repeat("x", 50), 16},
		{"tiny_limit_15", "中文" + strings.Repeat("x", 50), len(proxyLogTruncSuffix)},
		{"tiny_limit_5", "中文" + strings.Repeat("x", 50), 5},
		{"tiny_limit_2_cjk", "中文测试", 2},
		{"exact_fit", strings.Repeat("a", maxProxyLogTextBytes), maxProxyLogTextBytes},
		{"zero_limit", "unchanged", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			once := truncateProxyLogText(tc.input, tc.maxBytes)
			if tc.maxBytes > 0 && len(once) > tc.maxBytes {
				t.Fatalf("len(once) = %d > maxBytes %d", len(once), tc.maxBytes)
			}
			if utf8.ValidString(tc.input) && !utf8.ValidString(once) {
				t.Fatalf("truncateProxyLogText broke UTF-8 validity")
			}
			if tc.maxBytes > len(proxyLogTruncSuffix) && len(tc.input) > tc.maxBytes {
				if !strings.HasSuffix(once, proxyLogTruncSuffix) {
					t.Fatalf("expected suffix %q on truncated string", proxyLogTruncSuffix)
				}
			}

			// Repeat call must be strictly idempotent with 0 allocations and identical backing pointer.
			twice := truncateProxyLogText(once, tc.maxBytes)
			if twice != once {
				t.Fatalf("non-idempotent truncation: len(once)=%d len(twice)=%d", len(once), len(twice))
			}
			if unsafe.StringData(once) != unsafe.StringData(twice) {
				t.Fatalf("second truncateProxyLogText allocated a new backing string")
			}
			allocs := testing.AllocsPerRun(20, func() {
				_ = truncateProxyLogText(once, tc.maxBytes)
			})
			if allocs != 0 {
				t.Fatalf("repeat truncateProxyLogText allocated %.1f times, want 0", allocs)
			}

			// Verify decodeJSONStringBounded matches truncateProxyLogText byte-for-byte
			// on both unescaped and escaped JSON strings.
			if utf8.ValidString(tc.input) && tc.maxBytes > 0 {
				tok, err := json.Marshal(tc.input)
				if err != nil {
					t.Fatal(err)
				}
				gotDec, ok := decodeJSONStringBounded(tok, tc.maxBytes)
				if !ok || gotDec != once {
					t.Fatalf("decodeJSONStringBounded mismatch (ok=%v): len(got)=%d len(want)=%d", ok, len(gotDec), len(once))
				}
			}
		})
	}
}

func TestS9_SHA256StringSumParityAndZeroAllocs(t *testing.T) {
	inputs := []string{
		"",
		"a",
		"hello world",
		strings.Repeat("0123456789abcdef", 64),
		"中文🚀" + strings.Repeat("payload-segment\n", 100),
	}
	for _, s := range inputs {
		got := sha256StringSum(s)
		want := sha256.Sum256([]byte(s))
		if got != want {
			t.Fatalf("sha256StringSum(%d bytes) = %x, want %x", len(s), got, want)
		}
	}
	longStr := strings.Repeat("benchmark-text-segment-", 200)
	allocs := testing.AllocsPerRun(50, func() {
		_ = sha256StringSum(longStr)
	})
	if allocs != 0 {
		t.Fatalf("sha256StringSum allocated %.1f times, want 0", allocs)
	}
}

func TestS9_DiskCacheCountInvariant(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BABEL_CACHE_MAX_BYTES", "700")

	cacheMutex.Lock()
	prevCache := diskCache
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false
	syncDiskCacheTrackerLocked()
	cacheMutex.Unlock()
	t.Cleanup(func() {
		cacheMutex.Lock()
		diskCache = prevCache
		diskCacheTrackedValid = false
		syncDiskCacheTrackerLocked()
		cacheMutex.Unlock()
	})

	if got := diskCacheCount.Load(); got != 0 || !isDiskCacheEmpty() {
		t.Fatalf("expected empty diskCacheCount=0, got %d empty=%v", got, isDiskCacheEmpty())
	}

	// Put 3 entries and overwrite 1 -> count must stay exact.
	cacheMutex.Lock()
	setDiskCacheEntryLocked("k1", CacheEntry{Compiled: strings.Repeat("a", 120), LastAccess: 100})
	setDiskCacheEntryLocked("k2", CacheEntry{Compiled: strings.Repeat("b", 120), LastAccess: 200})
	setDiskCacheEntryLocked("k3", CacheEntry{Compiled: strings.Repeat("c", 120), LastAccess: 300})
	setDiskCacheEntryLocked("k2", CacheEntry{Compiled: strings.Repeat("B", 120), LastAccess: 250})
	wantLen := int64(len(diskCache))
	cacheMutex.Unlock()
	if got := diskCacheCount.Load(); got != wantLen || wantLen != 3 || isDiskCacheEmpty() {
		t.Fatalf("after Put: diskCacheCount=%d len=%d empty=%v", got, wantLen, isDiskCacheEmpty())
	}

	// Trigger byte-budget eviction -> count must match post-eviction map len.
	cacheMutex.Lock()
	setDiskCacheEntryLocked("k4", CacheEntry{Compiled: strings.Repeat("d", 250), LastAccess: 400})
	evictCacheIfNeededLocked()
	wantAfterEvict := int64(len(diskCache))
	cacheMutex.Unlock()
	if got := diskCacheCount.Load(); got != wantAfterEvict || wantAfterEvict >= 4 {
		t.Fatalf("after eviction: diskCacheCount=%d len=%d", got, wantAfterEvict)
	}

	// Persist and reload via initDiskCache -> count must match restored len.
	if err := writeJSONFileAtomic(cacheFilePath(), ".test-cache-*", map[string]CacheEntry{
		"r1": {Compiled: "v1", LastAccess: 10},
		"r2": {Compiled: "v2", LastAccess: 20},
	}); err != nil {
		t.Fatal(err)
	}
	initDiskCache()
	if got := diskCacheCount.Load(); got != 2 || isDiskCacheEmpty() {
		t.Fatalf("after initDiskCache: diskCacheCount=%d empty=%v", got, isDiskCacheEmpty())
	}

	// Clear via clearAllRuntimeCachesWithResult -> count must be 0.
	clearAllRuntimeCachesWithResult()
	if got := diskCacheCount.Load(); got != 0 || !isDiskCacheEmpty() {
		t.Fatalf("after clear: diskCacheCount=%d empty=%v", got, isDiskCacheEmpty())
	}
	_ = os.Remove(cacheFilePath())
}

func TestS9_WarmToolsHashSkipDecodeAndModeIsolation(t *testing.T) {
	var upstreamBodies []string
	var mu sync.Mutex
	mux, _ := setupPerfProxyServer(t, Profile{StrategyPreset: StrategyPresetLocalOnly}, func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		mu.Lock()
		upstreamBodies = append(upstreamBodies, buf.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100}}`))
	})

	tools := buildTestMCPTools(12)
	raw, _ := json.Marshal(map[string]any{
		"model":    "gpt-4o-mini",
		"tools":    tools,
		"messages": []any{map[string]any{"role": "user", "content": "check status"}},
	})

	clearProxyLogs()
	for step := 0; step < 2; step++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Babel-Status") != "adopted" {
			t.Fatalf("step %d status=%d babel=%q", step, rec.Code, rec.Header().Get("X-Babel-Status"))
		}
	}

	// Verify unchanged local_only tool blocks do NOT spam 12 per-block logs (only 1 tools log per request).
	logsMutex.RLock()
	logCount := len(proxyLogs)
	logsMutex.RUnlock()
	if logCount != 2 {
		t.Fatalf("expected 2 request-level tools logs (not 24 per-tool logs), got %d", logCount)
	}

	// Verify resetToolSchemaArtifactCache invalidates warm skip-decode cache cleanly.
	resetToolSchemaArtifactCache()
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer up-key")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || rec3.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("post-reset status=%d babel=%q", rec3.Code, rec3.Header().Get("X-Babel-Status"))
	}
	if misses := perfMetrics.toolSchemaArtifactMisses.Load(); misses != 2 {
		t.Fatalf("expected toolSchemaArtifactMisses=2 after resetToolSchemaArtifactCache, got %d", misses)
	}

	// Verify duplicate top-level "tools" key falls back cleanly without panicking or dropping tools.
	dupRaw := []byte(`{"model":"gpt-4o-mini","tools":[{"type":"function","function":{"name":"first","parameters":{"type":"object","examples":[]}}}],"tools":[{"type":"function","function":{"name":"second","parameters":{"type":"object","examples":[]}}}],"messages":[{"role":"user","content":"hi"}]}`)
	reqDup := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(dupRaw))
	reqDup.Header.Set("Content-Type", "application/json")
	reqDup.Header.Set("Authorization", "Bearer up-key")
	recDup := httptest.NewRecorder()
	mux.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusOK {
		t.Fatalf("duplicate tools key request failed: %d %s", recDup.Code, recDup.Body.String())
	}
	mu.Lock()
	lastBody := upstreamBodies[len(upstreamBodies)-1]
	mu.Unlock()
	if !strings.Contains(lastBody, `"second"`) {
		t.Fatalf("duplicate tools key did not preserve last-key-wins tools: %s", lastBody)
	}

	// Verify warm skip-decode cache isolates deterministicOnly=true (local_only) from
	// deterministicOnly=false (compiler active): lookup under active compiler MUST miss!
	start, end, okSpan := locateTopLevelJSONFieldSpan(raw, "tools")
	if !okSpan {
		t.Fatal("locateTopLevelJSONFieldSpan failed")
	}
	h := sha256.Sum256(raw[start:end])
	pol := snapshotProxyPolicy()
	localKey := toolWarmDecodeKey{
		toolsHash:         h,
		protocol:          "openai",
		skipCacheControl:  pol.SkipCacheControl,
		compressToolDescs: pol.CompressToolDescriptions,
		encoding:          "o200k_base",
		minRunes:          pol.MinRunes,
		skipNonProse:      pol.SkipNonProse,
		localFastPath:     pol.LocalFastPath,
		deterministicOnly: true,
	}
	if _, hit := lookupWarmToolsDecodeMeta(localKey); !hit {
		t.Fatalf("expected warm tools skip-decode hit for local_only key")
	}
	activeKey := localKey
	activeKey.deterministicOnly = false
	if _, hit := lookupWarmToolsDecodeMeta(activeKey); hit {
		t.Fatalf("local_only warm skip-decode entry leaked into active-compiler lookup")
	}
}

func TestS9_InPlaceToolPruningRollbackParity(t *testing.T) {
	// Verify in-place pruning (cloneFirst=false) matches COW pruning (cloneFirst=true)
	// AND rolls back 100% identically when savings <= 0.
	makeTools := func() []any {
		return []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "read_file",
					"description": "Read a workspace file.",
					"parameters": map[string]any{
						"$schema":     "https://json-schema.org/draft/2020-12/schema",
						"type":        "object",
						"description": "",
						"examples":    []any{},
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "",
								"title":       "",
							},
						},
					},
				},
			},
		}
	}

	cowTools := makeTools()
	inPlaceTools := makeTools()

	cowOrig, cowSaved, cowBefore, cowAfter, _, cowOK := measurePrunedToolsArtifactCore(context.Background(), cowTools, true, true, false, "o200k_base", true, 0, true, true)
	ipOrig, ipSaved, ipBefore, ipAfter, _, ipOK := measurePrunedToolsArtifactCore(context.Background(), inPlaceTools, false, true, false, "o200k_base", true, 0, true, true)
	if !cowOK || !ipOK || cowOrig != ipOrig || cowSaved != ipSaved || cowBefore != ipBefore || !bytes.Equal(cowAfter, ipAfter) {
		t.Fatalf("COW vs in-place mismatch: cow=(%d,%d,%v) ip=(%d,%d,%v)", cowOrig, cowSaved, cowOK, ipOrig, ipSaved, ipOK)
	}

	// Test knownBeforeTok skip-marshal parity.
	inPlaceTools2 := makeTools()
	ip2Orig, ip2Saved, _, ip2After, _, ip2OK := measurePrunedToolsArtifactCore(context.Background(), inPlaceTools2, false, true, false, "o200k_base", false, cowOrig, true, false)
	if !ip2OK || ip2Orig != cowOrig || ip2Saved != cowSaved || !bytes.Equal(ip2After, cowAfter) {
		t.Fatalf("knownBeforeTok mismatch: got=(%d,%d,%v) want=(%d,%d,%v)", ip2Orig, ip2Saved, ip2OK, cowOrig, cowSaved, cowOK)
	}

	// Test rollback when savedTok <= 0 (simulated with knownBeforeTok=1 so beforeTok - afterTok <= 0).
	rollbackTools := makeTools()
	beforeSnapshot, _ := marshalProxyValue(rollbackTools)
	_, _, _, _, _, rbOK := measurePrunedToolsArtifactCore(context.Background(), rollbackTools, false, true, false, "o200k_base", false, 1, false, false)
	if rbOK {
		t.Fatalf("expected savedTok <= 0 to return ok=false")
	}
	afterRollback, _ := marshalProxyValue(rollbackTools)
	if !bytes.Equal(beforeSnapshot, afterRollback) {
		t.Fatalf("in-place rollback mutated caller tools:\nbefore=%s\nafter=%s", beforeSnapshot, afterRollback)
	}
}
