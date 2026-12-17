package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func jsonRoundTripString(s string) string {
	b, err := marshalJSONNoEscape(s)
	if err != nil {
		return s
	}
	var out string
	if err := json.Unmarshal([]byte(b), &out); err != nil {
		return s
	}
	return out
}

func jsonLookupPath(doc map[string]any, path []string) (any, bool) {
	var cur any = doc
	for _, seg := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

func isValidJSONCObject(src string) bool {
	if strings.TrimSpace(src) == "" {
		return true
	}
	stripped, err := stripJSONC(src)
	if err != nil {
		return false
	}
	trimmed := bytes.TrimSpace(stripped)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	if !json.Valid(trimmed) {
		return false
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return false
	}
	return true
}

func hasDuplicateKeyInJSONCObject(obj *jsoncObject) bool {
	if obj == nil {
		return false
	}
	seen := make(map[string]struct{}, len(obj.members))
	for i := range obj.members {
		if _, dup := seen[obj.members[i].key]; dup {
			return true
		}
		seen[obj.members[i].key] = struct{}{}
		if obj.members[i].childObj != nil && hasDuplicateKeyInJSONCObject(obj.members[i].childObj) {
			return true
		}
	}
	return false
}

func FuzzJSONCEditor(f *testing.F) {
	f.Add("{\n  // top comment\n  \"a\": \"1\", /* block */\n  \"b\": {\n    \"c\": 2,\n  }\n}\n", "b", "c", "hello", `{"x": 1}`, uint8(0))
	f.Add("{\"a\":1 /* inline */}", "a", "", "new\"val\nline", `"raw"`, uint8(1))
	f.Add("{\n  // comment only\n}\n", "provider", "baseURL", "http://127.0.0.1:8080/v1", `{"type":"local"}`, uint8(2))
	f.Add("{\r\n  \"a\": \"v1\", // keep\r\n  \"b\": \"v2\"\r\n}\r\n", "b", "", "v3", `123`, uint8(3))
	f.Add(`{"a": 1, "b": [1, 2, /* c */ ], "c": {"d": true}}`, "c", "d", "str", `[1, 2]`, uint8(4))
	f.Add(`{"a": 1, "a": 2}`, "a", "", "override", `null`, uint8(5))
	f.Add(`{"a": "esc\\\"quote", "b": "url://not/a/comment"}`, "a", "", "https://example.com//a/*b*/", `true`, uint8(6))
	f.Add(`{"a": foo}`, "a", "", "x", `bar`, uint8(7))
	f.Add(`{"a": 1 /* unterminated`, "a", "", "x", `""`, uint8(8))
	f.Add(`{}`, "k1", "k2", "val", `{}`, uint8(9))
	f.Add(strings.Repeat(`{"a":`, 200)+`1`+strings.Repeat(`}`, 200), "a", "b", "v", `1`, uint8(10))

	f.Fuzz(func(t *testing.T, src, key1, key2, val, rawVal string, opMask uint8) {
		if len(src) > 32*1024 || len(key1) > 256 || len(key2) > 256 || len(val) > 4096 || len(rawVal) > 4096 {
			return
		}

		// 1. Arbitrary input: stripJSONC / parseJSONCRoot / getters / setters / delete must NEVER panic or hang.
		stripped, stripErr := stripJSONC(src)
		root, parseErr := parseJSONCRoot(src)
		if parseErr == nil && root != nil {
			// If parseJSONCRoot accepted src as a valid JSONC root object, stripJSONC must succeed and yield valid JSON!
			if stripErr != nil {
				t.Fatalf("parseJSONCRoot succeeded but stripJSONC failed (%v) on:\n%q", stripErr, src)
			}
			if !json.Valid(stripped) {
				t.Fatalf("parseJSONCRoot accepted invalid JSONC (stripJSONC output not valid JSON):\nsrc=%q\nstripped=%q", src, string(stripped))
			}
		}

		path := []string{key1}
		if opMask&1 != 0 && key2 != "" {
			path = []string{key1, key2}
		}
		if len(key1) == 0 {
			path = []string{"fuzz_key"}
		}

		_, _ = jsoncHasPath(src, path)
		_, _, _ = jsoncGetString(src, path)
		_, _, _ = jsoncGetRawValue(src, path)

		// 2. Test jsoncSetValue invariant: whenever edit succeeds, stripping comments MUST yield valid JSON
		//    containing the expected key/value!
		if setOut, err := jsoncSetValue(src, path, val); err == nil {
			sOut, sErr := stripJSONC(setOut)
			if sErr != nil || !json.Valid(sOut) {
				t.Fatalf("jsoncSetValue succeeded but produced invalid JSONC (stripErr=%v):\nsrc=%q\npath=%q\nval=%q\nout=%q\nstripped=%q",
					sErr, src, path, val, setOut, string(sOut))
			}
			var doc map[string]any
			if err := json.Unmarshal(sOut, &doc); err != nil {
				t.Fatalf("jsoncSetValue output failed json.Unmarshal: %v\nout=%q", err, setOut)
			}
			// Check value when original doc had no duplicate keys along the path.
			if root == nil || !hasDuplicateKeyInJSONCObject(root) {
				normPath := make([]string, len(path))
				for i, seg := range path {
					normPath[i] = jsonRoundTripString(seg)
				}
				wantVal := jsonRoundTripString(val)
				gotVal, found := jsonLookupPath(doc, normPath)
				if !found || gotVal != wantVal {
					t.Fatalf("jsoncSetValue lookup mismatch: path=%q want=%q got=%#v (found=%v)\nsrc=%q\nout=%q",
						normPath, wantVal, gotVal, found, src, setOut)
				}
				gotStr, okStr, gErr := jsoncGetString(setOut, normPath)
				if gErr != nil || !okStr || gotStr != wantVal {
					t.Fatalf("jsoncGetString after jsoncSetValue mismatch: got=%q ok=%v err=%v want=%q\nout=%q",
						gotStr, okStr, gErr, wantVal, setOut)
				}
			}
		}

		// 3. Test jsoncSetRawValue invariant: whenever edit succeeds, stripping comments MUST yield valid JSON!
		if rawOut, err := jsoncSetRawValue(src, path, rawVal); err == nil {
			sOut, sErr := stripJSONC(rawOut)
			if sErr != nil || !json.Valid(sOut) {
				t.Fatalf("jsoncSetRawValue succeeded but produced invalid JSONC (stripErr=%v):\nsrc=%q\npath=%q\nrawVal=%q\nout=%q\nstripped=%q",
					sErr, src, path, rawVal, rawOut, string(sOut))
			}
		}

		// 4. Test jsoncDeleteKey invariant: whenever delete succeeds, stripping comments MUST yield valid JSON!
		if delOut, deleted, err := jsoncDeleteKey(src, path, int(opMask%4)); err == nil && deleted {
			sOut, sErr := stripJSONC(delOut)
			if sErr != nil || !json.Valid(sOut) {
				t.Fatalf("jsoncDeleteKey succeeded but produced invalid JSONC (stripErr=%v):\nsrc=%q\npath=%q\nout=%q\nstripped=%q",
					sErr, src, path, delOut, string(sOut))
			}
			if _, pErr := parseJSONCRoot(delOut); pErr != nil {
				t.Fatalf("jsoncDeleteKey output not re-parseable by parseJSONCRoot: %v\nout=%q", pErr, delOut)
			}
		}

		// 5. Comment-preservation property on a valid JSONC wrapper containing user comments + fuzz key/value.
		if utf8.ValidString(key1) && key1 != "" && key1 != "keep_sibling" && !strings.ContainsAny(key1, "\r\n") {
			safePath := []string{key1}
			if opMask&2 != 0 && utf8.ValidString(key2) && key2 != "" && key2 != "keep_sibling" {
				safePath = []string{key1, key2}
			}
			baseDoc := "{\n  // KEEP_TOP_COMMENT\n  \"keep_sibling\": \"ok\", /* KEEP_BLOCK_COMMENT */\n}\n"
			if opMask&4 != 0 {
				baseDoc = "{\r\n  // KEEP_TOP_COMMENT\r\n  \"keep_sibling\": \"ok\" /* KEEP_BLOCK_COMMENT */\r\n}\r\n"
			}
			afterSet, err := jsoncSetValue(baseDoc, safePath, val)
			if err != nil {
				t.Fatalf("jsoncSetValue on valid baseDoc failed: %v (path=%q val=%q)", err, safePath, val)
			}
			if !strings.Contains(afterSet, "// KEEP_TOP_COMMENT") || !strings.Contains(afterSet, "/* KEEP_BLOCK_COMMENT */") {
				t.Fatalf("jsoncSetValue lost comments:\n%s", afterSet)
			}
			sSet, sErr := stripJSONC(afterSet)
			if sErr != nil || !json.Valid(sSet) {
				t.Fatalf("jsoncSetValue on valid baseDoc produced invalid JSON: err=%v\n%s", sErr, afterSet)
			}
			afterDel, deleted, dErr := jsoncDeleteKey(afterSet, safePath, len(safePath)-1)
			if dErr != nil || !deleted {
				t.Fatalf("jsoncDeleteKey after set failed: deleted=%v err=%v\n%s", deleted, dErr, afterSet)
			}
			if !strings.Contains(afterDel, "// KEEP_TOP_COMMENT") || !strings.Contains(afterDel, "/* KEEP_BLOCK_COMMENT */") {
				t.Fatalf("jsoncDeleteKey lost comments:\n%s", afterDel)
			}
			sDel, sdErr := stripJSONC(afterDel)
			if sdErr != nil || !json.Valid(sDel) {
				t.Fatalf("jsoncDeleteKey produced invalid JSON: err=%v\n%s", sdErr, afterDel)
			}
			if sib, ok, _ := jsoncGetString(afterDel, []string{"keep_sibling"}); !ok || sib != "ok" {
				t.Fatalf("jsoncDeleteKey corrupted sibling: ok=%v val=%q\n%s", ok, sib, afterDel)
			}
		}
		_ = isValidJSONCObject(src)
	})
}

func sanitizeTOMLBareIdent(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			if b.Len() >= 24 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func FuzzTOMLEditor(f *testing.F) {
	f.Add("model = \"o3\"\nopenai_base_url = \"https://relay.example.com/v1\" # keep\n\n[mcp_servers.other]\ncommand = \"other\"\n", "", "openai_base_url", "http://127.0.0.1:8080/v1", `command = "babel"`)
	f.Add("openai_base_url = \"\"\"\nhttps://relay.example.com/v1\n\"\"\" # comment\nother = \"ok\"\n", "", "openai_base_url", "http://127.0.0.1:8080/v1", `args = ["mcp"]`)
	f.Add("openai_base_url = \"\"\"\nunterminated\n[sibling]\nkeep = \"yes\"\n", "", "openai_base_url", "http://127.0.0.1:8080/v1", `x = "1"`)
	f.Add("a = '''\nunterminated literal\n[sibling]\nkeep = \"yes\"\n", "sibling", "keep", "no", `y = "2"`)
	f.Add("matrix = [\n  [1, 2],\n  [\"foo\"]\n]\n\n[projects.\"/tmp/demo\"]\ntrust_level = \"trusted\"\n", "", "openai_base_url", "http://127.0.0.1:8080/v1", `trust_level = "trusted"`)
	f.Add("arr = [\n  \"one\",\n  \"two\"\n]\nkeep = \"yes\"\n", "", "arr", "replaced", `k = "v"`)
	f.Add("[[mcp_servers.babel]]\ncommand = \"arr\"\n", "mcp_servers.babel", "command", "scalar", `command = "new"`)
	f.Add("[a.]\nk = \"v\"\n", "a", "k", "v2", `k = "v3"`)
	f.Add("k = { a = \"x#y\" } # comment\n", "", "k", "new", `k = "v"`)
	f.Add("k = \"\"\"\\\"\"\"\"\"\" # escaped\n", "", "k", "v", `a = "b"`)
	f.Add("k = \"v1\"\r\n\r\n[sec]\r\nk2 = \"v2\"\r\n", "sec", "k2", "v3", `k2 = "v4"`)

	f.Fuzz(func(t *testing.T, src, section, key, val, bodyLine string) {
		if len(src) > 32*1024 || len(section) > 256 || len(key) > 256 || len(val) > 4096 || len(bodyLine) > 1024 {
			return
		}

		// 1. Arbitrary inputs must NEVER panic or hang.
		untermErr := validateTOMLMultilineClosed(src)
		_, _ = tomlGetString(src, section, key)
		_ = tomlHasSection(src, section)
		_, _ = tomlGetTableBody(src, section)
		_, _, _ = tomlSetString(src, section, key, val)
		_, _ = tomlDeleteKey(src, section, key)
		_ = tomlUpsertTable(src, section, []string{bodyLine})
		_, _ = tomlDeleteTable(src, section)

		// 2. Unterminated multiline string protection: trailing lines must NEVER be truncated!
		if untermErr != nil {
			const sentinel = "# SENTINEL_TRAILING_LINE_MUST_SURVIVE"
			withSentinel := src + "\n" + sentinel + "\n"
			safeKey := sanitizeTOMLBareIdent(key, "openai_base_url")
			if setOut, _, _ := tomlSetString(withSentinel, "", safeKey, val); !strings.Contains(setOut, sentinel) {
				t.Fatalf("tomlSetString truncated trailing line after unterminated multiline:\nsrc=%q\nout=%q", withSentinel, setOut)
			}
			if delOut, _ := tomlDeleteKey(withSentinel, "", safeKey); !strings.Contains(delOut, sentinel) {
				t.Fatalf("tomlDeleteKey truncated trailing line after unterminated multiline:\nsrc=%q\nout=%q", withSentinel, delOut)
			}
			return
		}

		// 3. Round-trip & sibling table preservation on clean structured TOML + arbitrary valid UTF-8 value.
		if !utf8.ValidString(val) {
			return
		}
		safeSec := ""
		if section != "" {
			safeSec = "sec_" + sanitizeTOMLBareIdent(section, "target")
		}
		safeKey := "k_" + sanitizeTOMLBareIdent(key, "target")
		base := "# Header comment\nroot_keep = \"root_ok\"\n\n# Sibling comment\n[sibling_keep]\nkeep = \"yes\"\n"
		if strings.Contains(src, "\r\n") {
			base = strings.ReplaceAll(base, "\n", "\r\n")
		}

		afterSet, _, existed := tomlSetString(base, safeSec, safeKey, val)
		if existed {
			t.Fatalf("unexpected existed=true for fresh key %q in %q", safeKey, safeSec)
		}
		got, ok := tomlGetString(afterSet, safeSec, safeKey)
		if !ok || got != val {
			t.Fatalf("tomlSetString->tomlGetString mismatch: sec=%q key=%q want=%q got=%q (ok=%v)\nout=%q",
				safeSec, safeKey, val, got, ok, afterSet)
		}
		if !tomlHasSection(afterSet, "sibling_keep") {
			t.Fatalf("tomlSetString lost sibling_keep section:\n%s", afterSet)
		}
		if sibVal, sibOK := tomlGetString(afterSet, "sibling_keep", "keep"); !sibOK || sibVal != "yes" {
			t.Fatalf("tomlSetString corrupted sibling_keep.keep: got=%q ok=%v\n%s", sibVal, sibOK, afterSet)
		}
		if rootVal, rootOK := tomlGetString(afterSet, "", "root_keep"); !rootOK || rootVal != "root_ok" {
			t.Fatalf("tomlSetString corrupted root_keep: got=%q ok=%v\n%s", rootVal, rootOK, afterSet)
		}

		// Update existing key in place.
		updatedVal := val + "_v2"
		afterUpdate, prev, existed2 := tomlSetString(afterSet, safeSec, safeKey, updatedVal)
		if !existed2 || prev != val {
			t.Fatalf("tomlSetString update prev mismatch: existed=%v prev=%q want=%q\nout=%q", existed2, prev, val, afterUpdate)
		}
		if got2, ok2 := tomlGetString(afterUpdate, safeSec, safeKey); !ok2 || got2 != updatedVal {
			t.Fatalf("tomlGetString after update mismatch: got=%q ok=%v want=%q\nout=%q", got2, ok2, updatedVal, afterUpdate)
		}

		// Delete key and verify sibling survives.
		afterDel, deleted := tomlDeleteKey(afterUpdate, safeSec, safeKey)
		if !deleted {
			t.Fatalf("tomlDeleteKey failed to delete inserted key %q in %q:\n%s", safeKey, safeSec, afterUpdate)
		}
		if _, still := tomlGetString(afterDel, safeSec, safeKey); still {
			t.Fatalf("tomlDeleteKey left key %q behind:\n%s", safeKey, afterDel)
		}
		if sibVal, sibOK := tomlGetString(afterDel, "sibling_keep", "keep"); !sibOK || sibVal != "yes" {
			t.Fatalf("tomlDeleteKey corrupted sibling_keep: got=%q ok=%v\n%s", sibVal, sibOK, afterDel)
		}

		// Multiline array replacement & deletion must collapse the entire array cleanly without orphaned elements.
		arrDoc := safeKey + " = [\n  \"one\",\n  \"two\"\n] # arr comment\n[sibling_keep]\nkeep = \"yes\"\n"
		if arrReplaced, _, hadArr := tomlSetString(arrDoc, "", safeKey, val); !hadArr || strings.Contains(arrReplaced, "\"one\"") || strings.Contains(arrReplaced, "\"two\"") {
			t.Fatalf("tomlSetString left orphaned multiline array elements (had=%v):\n%s", hadArr, arrReplaced)
		} else if gotArr, okArr := tomlGetString(arrReplaced, "", safeKey); !okArr || gotArr != val {
			t.Fatalf("tomlGetString after multiline array replace mismatch: got=%q ok=%v want=%q\n%s", gotArr, okArr, val, arrReplaced)
		}
		if arrDel, delArrOK := tomlDeleteKey(arrDoc, "", safeKey); !delArrOK || strings.Contains(arrDel, "\"one\"") || strings.Contains(arrDel, "\"two\"") || strings.Contains(arrDel, "] # arr comment") {
			t.Fatalf("tomlDeleteKey left orphaned multiline array elements (ok=%v):\n%s", delArrOK, arrDel)
		} else if sibVal, sibOK := tomlGetString(arrDel, "sibling_keep", "keep"); !sibOK || sibVal != "yes" {
			t.Fatalf("tomlDeleteKey on multiline array corrupted sibling_keep: got=%q ok=%v\n%s", sibVal, sibOK, arrDel)
		}

		// Upsert + delete table while preserving sibling table.
		tblName := "tbl_" + sanitizeTOMLBareIdent(section, "babel")
		if tblName != "sibling_keep" {
			upserted := tomlUpsertTable(base, tblName, []string{safeKey + " = " + tomlQuoteString(val)})
			if !tomlHasSection(upserted, tblName) || !tomlHasSection(upserted, "sibling_keep") {
				t.Fatalf("tomlUpsertTable missing target or sibling:\n%s", upserted)
			}
			if gotT, okT := tomlGetString(upserted, tblName, safeKey); !okT || gotT != val {
				t.Fatalf("tomlUpsertTable value mismatch: got=%q ok=%v want=%q\n%s", gotT, okT, val, upserted)
			}
			deletedTbl, tblDelOK := tomlDeleteTable(upserted, tblName)
			if !tblDelOK || tomlHasSection(deletedTbl, tblName) {
				t.Fatalf("tomlDeleteTable failed: ok=%v\n%s", tblDelOK, deletedTbl)
			}
			if sibVal, sibOK := tomlGetString(deletedTbl, "sibling_keep", "keep"); !sibOK || sibVal != "yes" {
				t.Fatalf("tomlDeleteTable corrupted sibling_keep: got=%q ok=%v\n%s", sibVal, sibOK, deletedTbl)
			}
		}
	})
}

func FuzzDotenvAndMarkerEditors(f *testing.F) {
	const startM = "# >>> babel-fuzz >>>"
	const endM = "# <<< babel-fuzz <<<"

	f.Add("# comment\nKEEP_SIBLING=ok\nFOO=bar # inline\n", "FOO", "https://example.com", "export A=1")
	f.Add("export FOO=\"hello \\\"world\\\"\"\r\nKEEP_SIBLING=ok\r\n", "FOO", `a\b\c`, "export B=2")
	f.Add("FOO='single'\nFOO=second\n", "FOO", "val with # hash and 'quotes'", "")
	f.Add("line1\n"+startM+"\nold=1\n"+endM+"\nline2\n", "BAR", "val\nmultiline", "new=2")
	f.Add("line1\n"+startM+"\n"+startM+"\nnested\n"+endM+"\n"+endM+"\n", "BAR", "", "x")
	f.Add("line1\n"+endM+"\nstray\n", "BAR", " leading space ", "x")
	f.Add("line1\n"+startM+"\nunterminated\n", "BAR", "\t\x00\v\f", "x")
	f.Add(startM+"\na\n"+endM+"\n"+startM+"\nb\n"+endM+"\n", "BAR", "v", "x")

	f.Fuzz(func(t *testing.T, src, rawKey, val, body string) {
		if len(src) > 32*1024 || len(rawKey) > 128 || len(val) > 4096 || len(body) > 4096 {
			return
		}

		// 1. Arbitrary dotenv calls must never panic or hang.
		_, _ = dotenvGet(src, rawKey)
		_, _, _ = dotenvSet(src, rawKey, val)
		_, _ = dotenvDelete(src, rawKey)

		// 2. Dotenv round-trip invariant for valid env keys.
		validKey := "FUZZ_" + strings.ToUpper(sanitizeTOMLBareIdent(rawKey, "KEY"))
		validKey = strings.ReplaceAll(validKey, "-", "_")
		if envSecretRefPattern.MatchString(validKey) && utf8.ValidString(val) {
			baseEnv := "# header\nKEEP_SIBLING=preserved_value\n"
			if strings.Contains(src, "\r\n") {
				baseEnv = strings.ReplaceAll(baseEnv, "\n", "\r\n")
			}
			afterSet, _, _ := dotenvSet(baseEnv, validKey, val)
			got, ok := dotenvGet(afterSet, validKey)
			if !ok || got != val {
				t.Fatalf("dotenvSet->dotenvGet round-trip mismatch for key=%q want=%q got=%q (ok=%v)\nout=%q",
					validKey, val, got, ok, afterSet)
			}
			if sib, sibOK := dotenvGet(afterSet, "KEEP_SIBLING"); !sibOK || sib != "preserved_value" {
				t.Fatalf("dotenvSet corrupted KEEP_SIBLING: got=%q ok=%v\n%s", sib, sibOK, afterSet)
			}
			afterDel, deleted := dotenvDelete(afterSet, validKey)
			if !deleted {
				t.Fatalf("dotenvDelete failed to remove %q:\n%s", validKey, afterSet)
			}
			if _, still := dotenvGet(afterDel, validKey); still {
				t.Fatalf("dotenvDelete left %q behind:\n%s", validKey, afterDel)
			}
			if sib, sibOK := dotenvGet(afterDel, "KEEP_SIBLING"); !sibOK || sib != "preserved_value" {
				t.Fatalf("dotenvDelete corrupted KEEP_SIBLING: got=%q ok=%v\n%s", sib, sibOK, afterDel)
			}
		}

		// 3. Marker-fenced block editor strict pairing safety.
		normSrc := strings.ReplaceAll(src, "\r\n", "\n")
		lines := splitLinesPreserveEmpty(normSrc)
		startIdx, endIdx, findErr := findSingleMarkerBlock(lines, startM, endM)

		// Count marker occurrences independently to verify pairing oracle.
		startCount, endCount := 0, 0
		inBlock := false
		malformed := false
		for _, ln := range lines {
			tr := strings.TrimSpace(ln)
			if tr == startM {
				startCount++
				if inBlock || startCount > 1 {
					malformed = true
				}
				inBlock = true
			} else if tr == endM {
				endCount++
				if !inBlock {
					malformed = true
				}
				inBlock = false
			}
		}
		if inBlock {
			malformed = true
		}

		if malformed && findErr == nil {
			t.Fatalf("findSingleMarkerBlock accepted malformed markers (starts=%d ends=%d):\n%q", startCount, endCount, src)
		}
		if !malformed && findErr != nil {
			t.Fatalf("findSingleMarkerBlock rejected valid markers (starts=%d ends=%d): %v\n%q", startCount, endCount, findErr, src)
		}
		if findErr == nil && startIdx != -1 && (startIdx >= endIdx || endIdx >= len(lines)) {
			t.Fatalf("invalid marker indices: start=%d end=%d len=%d", startIdx, endIdx, len(lines))
		}

		upOut, upErr := upsertMarkerBlock(src, startM, endM, body)
		remOut, remRemoved, remErr := removeMarkerBlock(src, startM, endM)
		if malformed {
			if upErr == nil {
				t.Fatalf("upsertMarkerBlock must reject malformed markers:\n%q", src)
			}
			if remErr == nil {
				t.Fatalf("removeMarkerBlock must reject malformed markers:\n%q", src)
			}
			return
		}
		if remErr != nil {
			t.Fatalf("removeMarkerBlock failed on valid input: %v", remErr)
		}
		if (startCount == 1) != remRemoved {
			t.Fatalf("removeMarkerBlock removed=%v want %v", remRemoved, startCount == 1)
		}
		if remRemoved {
			remLines := splitLinesPreserveEmpty(strings.ReplaceAll(remOut, "\r\n", "\n"))
			if rs, re, err := findSingleMarkerBlock(remLines, startM, endM); err != nil || rs != -1 || re != -1 {
				t.Fatalf("markers remained after removeMarkerBlock: rs=%d re=%d err=%v\nout=%q", rs, re, err, remOut)
			}
		}

		// When body itself does not embed marker lines, upsert -> remove must form a clean cycle.
		bodyHasMarker := false
		for _, bl := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
			tr := strings.TrimSpace(bl)
			if tr == startM || tr == endM {
				bodyHasMarker = true
				break
			}
		}
		if !bodyHasMarker {
			if upErr != nil {
				t.Fatalf("upsertMarkerBlock failed on valid input: %v", upErr)
			}
			upLines := splitLinesPreserveEmpty(strings.ReplaceAll(upOut, "\r\n", "\n"))
			if us, ue, err := findSingleMarkerBlock(upLines, startM, endM); err != nil || us == -1 || ue <= us {
				t.Fatalf("upsertMarkerBlock output lacks single valid marker block: us=%d ue=%d err=%v\nout=%q", us, ue, err, upOut)
			}
			afterRem, removed2, err2 := removeMarkerBlock(upOut, startM, endM)
			if err2 != nil || !removed2 {
				t.Fatalf("removeMarkerBlock after upsert failed: removed=%v err=%v\nupOut=%q", removed2, err2, upOut)
			}
			afterRemLines := splitLinesPreserveEmpty(strings.ReplaceAll(afterRem, "\r\n", "\n"))
			if rs, re, err := findSingleMarkerBlock(afterRemLines, startM, endM); err != nil || rs != -1 || re != -1 {
				t.Fatalf("markers remained after upsert->remove: rs=%d re=%d err=%v\nout=%q", rs, re, err, afterRem)
			}
		}
	})
}
