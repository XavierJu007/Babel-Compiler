package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func mustMarshalStdNoEscapeHTML(t *testing.T, v any) ([]byte, error) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

func assertSchemaPruneCOWInPlaceRollback(t *testing.T, makeSchema func() map[string]any) (pruned map[string]any, changed bool) {
	t.Helper()
	cowOrig := makeSchema()
	cowSnapshot := cloneProxyJSONValue(cowOrig).(map[string]any)
	cowPruned, cowChanged := pruneJSONSchemaCOW(cowOrig, 0, false)
	if !reflect.DeepEqual(cowOrig, cowSnapshot) {
		t.Fatalf("pruneJSONSchemaCOW mutated input map:\ngot=%#v\nwant=%#v", cowOrig, cowSnapshot)
	}

	inPlace := makeSchema()
	hasPrunable := hasPrunableProxySchemaNode(inPlace, 0, false, computeSchemaReachability(inPlace))
	if hasPrunable != cowChanged {
		t.Fatalf("hasPrunableProxySchemaNode=%v != pruneJSONSchemaCOW changed=%v", hasPrunable, cowChanged)
	}
	var undo []schemaUndoEntry
	pruneJSONSchemaInPlace(inPlace, 0, false, &undo)
	if (len(undo) > 0) != cowChanged {
		t.Fatalf("pruneJSONSchemaInPlace undo len=%d != cowChanged=%v", len(undo), cowChanged)
	}
	if !reflect.DeepEqual(cowPruned, inPlace) {
		t.Fatalf("COW vs InPlace mismatch:\nCOW=%#v\nInPlace=%#v", cowPruned, inPlace)
	}
	if hasPrunableProxySchemaNode(inPlace, 0, false, computeSchemaReachability(inPlace)) {
		t.Fatalf("pruned schema is not idempotent: %#v", inPlace)
	}
	rollbackSchemaUndo(undo)
	if !reflect.DeepEqual(inPlace, cowSnapshot) {
		t.Fatalf("rollbackSchemaUndo failed to restore exact original:\ngot=%#v\nwant=%#v", inPlace, cowSnapshot)
	}
	return cowPruned, cowChanged
}

func TestW58_P0_1_DefsAnchorReachabilityAndFailClosed(t *testing.T) {
	// 1. Direct repro: $ref "#node_anchor" targeting $anchor inside $defs must keep Node + transitive Child and GC Dead.
	pruned, changed := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"$ref": "#node_anchor",
			"$defs": map[string]any{
				"Node": map[string]any{
					"$anchor": "node_anchor",
					"type":    "object",
					"properties": map[string]any{
						"child": map[string]any{"$ref": "#/$defs/Child"},
					},
				},
				"Child": map[string]any{
					"type": "string",
				},
				"Dead": map[string]any{
					"type": "integer",
				},
			},
		}
	})
	if !changed {
		t.Fatal("expected Dead def to be GC'd")
	}
	defs := pruned["$defs"].(map[string]any)
	if _, ok := defs["Node"]; !ok {
		t.Fatalf("expected $defs.Node owning #node_anchor to be preserved, got %#v", defs)
	}
	if defs["Node"].(map[string]any)["$anchor"] != "node_anchor" {
		t.Fatalf("expected $anchor on Node to be preserved, got %#v", defs["Node"])
	}
	if _, ok := defs["Child"]; !ok {
		t.Fatalf("expected transitive $defs.Child to be preserved, got %#v", defs)
	}
	if _, ok := defs["Dead"]; ok {
		t.Fatalf("expected unreferenced $defs.Dead to be deleted")
	}

	// 2. Nested $anchor inside a subschema of a $defs entry must keep the owning def alive.
	prunedNested, changedNested := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"x": map[string]any{"$ref": "#inner_anchor"},
			},
			"$defs": map[string]any{
				"Outer": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"inner": map[string]any{
							"$anchor": "inner_anchor",
							"type":    "string",
						},
					},
				},
				"Unused": map[string]any{"type": "boolean"},
			},
		}
	})
	if !changedNested {
		t.Fatal("expected Unused def to be GC'd")
	}
	nestedDefs := prunedNested["$defs"].(map[string]any)
	if _, ok := nestedDefs["Outer"]; !ok {
		t.Fatalf("expected Outer owning nested #inner_anchor to be preserved, got %#v", nestedDefs)
	}
	if _, ok := nestedDefs["Unused"]; ok {
		t.Fatalf("expected Unused to be GC'd")
	}

	// 3. Unresolvable $anchor ref or malformed $anchor inside $defs must fail-closed (no $defs deleted).
	prunedFailClosed, _ := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"$ref": "#unknown_anchor",
			"$defs": map[string]any{
				"MaybeTarget": map[string]any{"type": "string"},
			},
		}
	})
	if _, ok := prunedFailClosed["$defs"].(map[string]any)["MaybeTarget"]; !ok {
		t.Fatalf("expected unresolvable #unknown_anchor to fail-closed and preserve $defs")
	}

	prunedDupAnchor, _ := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"$ref": "#dup",
			"$defs": map[string]any{
				"A": map[string]any{"$anchor": "dup", "type": "string"},
				"B": map[string]any{"$anchor": "dup", "type": "integer"},
				"C": map[string]any{"type": "boolean"},
			},
		}
	})
	if len(prunedDupAnchor["$defs"].(map[string]any)) != 3 {
		t.Fatalf("expected ambiguous duplicate $anchor to fail-closed and keep all defs, got %#v", prunedDupAnchor["$defs"])
	}
}

func TestW58_P0_2_RFC6901PercentEncodedRefs(t *testing.T) {
	// 0. Direct parseSchemaRef assertions for RFC 6901 §6 percent-encoded '/' separators.
	for _, tc := range []struct {
		ref    string
		kind   parsedSchemaRefKind
		bucket string
		def    string
	}{
		{"#/$defs%2FUser", schemaRefDef, "$defs", "User"},
		{"#/$defs/Outer%2Fproperties%2Finner", schemaRefDef, "$defs", "Outer"},
		{"#%2F%24defs%2FUser", schemaRefDef, "$defs", "User"},
		{"#bad%2Fanchor", schemaRefUnsafe, "", ""},
	} {
		k, b, d, _ := parseSchemaRef(tc.ref)
		if k != tc.kind || b != tc.bucket || d != tc.def {
			t.Fatalf("parseSchemaRef(%q) = (%v, %q, %q), want (%v, %q, %q)", tc.ref, k, b, d, tc.kind, tc.bucket, tc.def)
		}
	}

	// 1. %5B/%5D, %20, %7E1 (~1 -> /), %24defs ($defs), and %2F (percent-encoded pointer '/' separators per RFC 6901 §6)
	//    must all percent-decode BEFORE '/' splitting and ~1/~0 unescaping, keeping live defs while GCing dead defs.
	pruned, changed := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"users":        map[string]any{"$ref": "#/$defs/List%5BUser%5D"},
				"myType":       map[string]any{"$ref": "#/$defs/My%20Type"},
				"slashKey":     map[string]any{"$ref": "#/$defs/a%7E1b~0c"},
				"encBuck":      map[string]any{"$ref": "#/%24defs/EncodedBucket"},
				"encSlash1":    map[string]any{"$ref": "#/$defs%2FUser"},
				"encSlashDeep": map[string]any{"$ref": "#/$defs/Outer%2Fproperties%2Finner"},
				"encSlashFull": map[string]any{"$ref": "#%2F%24defs%2FFullEnc"},
			},
			"$defs": map[string]any{
				"List[User]":    map[string]any{"type": "array"},
				"My Type":       map[string]any{"type": "string"},
				"a/b~c":         map[string]any{"type": "number"},
				"EncodedBucket": map[string]any{"type": "boolean"},
				"User":          map[string]any{"type": "object"},
				"Outer": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"inner": map[string]any{"type": "string"},
					},
				},
				"FullEnc": map[string]any{"type": "string"},
				"DeadDef": map[string]any{"type": "integer"},
			},
		}
	})
	if !changed {
		t.Fatal("expected DeadDef to be GC'd")
	}
	defs := pruned["$defs"].(map[string]any)
	for _, keep := range []string{"List[User]", "My Type", "a/b~c", "EncodedBucket", "User", "Outer", "FullEnc"} {
		if _, ok := defs[keep]; !ok {
			t.Fatalf("expected RFC 6901 percent-decoded def %q to be preserved, got %#v", keep, defs)
		}
	}
	if _, ok := defs["DeadDef"]; ok {
		t.Fatal("expected DeadDef to be GC'd")
	}

	// 2. Malformed % escape, whole-bucket ref (raw or percent-encoded), or slash inside anchor must fail-closed and skip $defs GC.
	for _, badRef := range []string{"#/$defs/Bad%ZZ", "#/$defs/Good/properties/Bad%2", "#/$defs", "#%2F%24defs", "#bad%2Fanchor"} {
		prunedBad, changedBad := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
			return map[string]any{
				"$ref": badRef,
				"$defs": map[string]any{
					"KeepMe": map[string]any{"type": "string"},
				},
			}
		})
		if changedBad {
			t.Fatalf("ref %q: expected fail-closed with no changes, got %#v", badRef, prunedBad)
		}
		if _, ok := prunedBad["$defs"].(map[string]any)["KeepMe"]; !ok {
			t.Fatalf("ref %q: expected $defs.KeepMe preserved on fail-closed", badRef)
		}
	}
}

func TestW58_P0_3_CompleteSubschemaKeywordsDepthFailClosedAndIDSafety(t *testing.T) {
	// 1. Draft-7 array items, dependencies, unevaluatedProperties, unevaluatedItems,
	//    additionalItems, contentSchema, and OpenAPI components.schemas keep referenced $defs alive.
	pruned, changed := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type": "object",
			"items": []any{
				map[string]any{"$ref": "#/$defs/Tuple0", "readOnly": false},
				map[string]any{"$ref": "#/$defs/Tuple1"},
			},
			"additionalItems":       map[string]any{"$ref": "#/$defs/AddlItem"},
			"unevaluatedProperties": map[string]any{"$ref": "#/$defs/UnevalProp"},
			"unevaluatedItems":      map[string]any{"$ref": "#/$defs/UnevalItem"},
			"contentSchema":         map[string]any{"$ref": "#/$defs/ContentTarget"},
			"dependencies": map[string]any{
				"propDep":   []any{"otherField"},
				"schemaDep": map[string]any{"$ref": "#/$defs/DepTarget", "writeOnly": false},
			},
			"components": map[string]any{
				"schemas": map[string]any{
					"OpenAPISchema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"nested": map[string]any{"$ref": "#/$defs/CompTarget"},
						},
					},
				},
			},
			"$defs": map[string]any{
				"Tuple0":        map[string]any{"type": "string"},
				"Tuple1":        map[string]any{"type": "integer"},
				"AddlItem":      map[string]any{"type": "boolean"},
				"UnevalProp":    map[string]any{"type": "string"},
				"UnevalItem":    map[string]any{"type": "number"},
				"ContentTarget": map[string]any{"type": "object"},
				"DepTarget":     map[string]any{"type": "string"},
				"CompTarget":    map[string]any{"type": "string"},
				"TrulyUnused":   map[string]any{"type": "null"},
			},
		}
	})
	if !changed {
		t.Fatal("expected TrulyUnused and readOnly/writeOnly=false to be pruned")
	}
	defs := pruned["$defs"].(map[string]any)
	for _, keep := range []string{"Tuple0", "Tuple1", "AddlItem", "UnevalProp", "UnevalItem", "ContentTarget", "DepTarget", "CompTarget"} {
		if _, ok := defs[keep]; !ok {
			t.Fatalf("expected %q to be preserved via subschema traversal, got %#v", keep, defs)
		}
	}
	if _, ok := defs["TrulyUnused"]; ok {
		t.Fatal("expected TrulyUnused to be GC'd")
	}
	// Verify readOnly=false inside Draft-7 array items and writeOnly=false inside dependencies were pruned.
	if _, hasRO := pruned["items"].([]any)[0].(map[string]any)["readOnly"]; hasRO {
		t.Fatal("expected readOnly=false inside Draft-7 items array to be pruned")
	}
	if _, hasWO := pruned["dependencies"].(map[string]any)["schemaDep"].(map[string]any)["writeOnly"]; hasWO {
		t.Fatal("expected writeOnly=false inside dependencies schema to be pruned")
	}

	// 2. Depth overflow (> maxSchemaTraversalDepth) must fail-closed and preserve deep $ref targets, $anchor, and $id.
	makeDeepSchema := func() map[string]any {
		leaf := map[string]any{"$ref": "#/$defs/DeepTarget"}
		cur := leaf
		for i := 0; i < maxSchemaTraversalDepth+4; i++ {
			cur = map[string]any{
				"type":       "object",
				"properties": map[string]any{"n": cur},
			}
		}
		cur["$id"] = "https://example.com/deep.json"
		cur["$anchor"] = "root_a"
		cur["$defs"] = map[string]any{
			"DeepTarget": map[string]any{"type": "string"},
		}
		return cur
	}
	prunedDeep, changedDeep := assertSchemaPruneCOWInPlaceRollback(t, makeDeepSchema)
	if changedDeep {
		t.Fatalf("expected depth overflow to fail-closed with zero deletions, got changed=true")
	}
	if _, ok := prunedDeep["$defs"].(map[string]any)["DeepTarget"]; !ok {
		t.Fatal("expected DeepTarget to survive depth overflow")
	}
	if _, ok := prunedDeep["$id"]; !ok {
		t.Fatal("expected root $id to survive depth overflow")
	}
	if _, ok := prunedDeep["$anchor"]; !ok {
		t.Fatal("expected $anchor to survive depth overflow")
	}

	// 3. $dynamicRef and $recursiveRef must fail-closed and preserve $defs.
	for _, kw := range []string{"$dynamicRef", "$recursiveRef"} {
		prunedDyn, _ := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
			return map[string]any{
				kw: "#meta",
				"$defs": map[string]any{
					"DynamicTarget": map[string]any{"type": "object"},
				},
			}
		})
		if _, ok := prunedDyn["$defs"].(map[string]any)["DynamicTarget"]; !ok {
			t.Fatalf("%s: expected fail-closed to preserve DynamicTarget", kw)
		}
	}

	// 4. Nested $id inside $defs with relative $ref must keep BOTH nested $id and $defs entry (and root $id).
	prunedNestedID, changedNestedID := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"$id":  "https://example.com/root.json",
			"$ref": "sub.json",
			"$defs": map[string]any{
				"Sub": map[string]any{
					"$id":  "sub.json",
					"type": "object",
				},
			},
		}
	})
	if changedNestedID {
		t.Fatalf("expected nested $id + relative $ref to stay untouched, got %#v", prunedNestedID)
	}
	if prunedNestedID["$id"] != "https://example.com/root.json" {
		t.Fatal("expected root $id to be preserved when relative $ref / nested $id exists")
	}
	sub := prunedNestedID["$defs"].(map[string]any)["Sub"].(map[string]any)
	if sub["$id"] != "sub.json" {
		t.Fatalf("expected nested $id inside $defs.Sub to be preserved, got %#v", sub)
	}

	// 5. Root $id WITH relative non-# $ref (even with NO $defs and NO $anchor) must NOT be stripped.
	prunedRelRef, changedRelRef := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"$id": "https://example.com/base/root.json",
			"properties": map[string]any{
				"ext": map[string]any{"$ref": "common/types.json#/$defs/ID"},
			},
		}
	})
	if changedRelRef {
		t.Fatalf("expected root $id with relative non-# $ref not to be stripped, got %#v", prunedRelRef)
	}
	if prunedRelRef["$id"] != "https://example.com/base/root.json" {
		t.Fatal("root $id was stripped despite relative $ref")
	}

	// 6. Nested $id on a property subschema (even with NO $defs and NO $ref) must NOT be stripped.
	prunedPropID, changedPropID := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"child": map[string]any{
					"$id":  "child.json",
					"type": "string",
				},
			},
		}
	})
	if changedPropID {
		t.Fatalf("expected nested $id not to be stripped, got %#v", prunedPropID)
	}
	if prunedPropID["properties"].(map[string]any)["child"].(map[string]any)["$id"] != "child.json" {
		t.Fatal("nested $id was stripped")
	}
}

func TestW58_P1_8_IsEnglishDominantSourceAccuracy(t *testing.T) {
	shouldBeNonEnglish := []struct {
		name string
		text string
	}{
		{"short_zh_http", "禁用 HTTP"},
		{"short_zh_json", "启用 JSON 校验"},
		{"zh_with_fenced_code", "请严格校验下面接口返回的字段，不要修改原始枚举值，遇到异常立即返回错误码：\n```go\npackage auth\nfunc ValidateInboundSignature(payload map[string]any, secretKey string, maxSkewSeconds int) error {\n\t// verify signature and timestamp bounds strictly before allowing mutation\n\treturn nil\n}\n```"},
		{"zh_with_inline_code", "如果 `caller_id == order.owner_id` 且 `user.hasPermission(\"orders:write\") && request.timeout <= 3000` 才允许取消订单，否则返回 HTTP 403。"},
		{"zh_with_inline_json", `请按下面 JSON 模板生成输出，保持所有键名与默认值不变：{"status": "pending", "retry_policy": {"max_attempts": 5, "backoff_strategy": "exponential", "fallback_action": "reject_with_audit_log"}, "message": "request accepted and queued for background verification"}`},
		{"zh_with_identifiers", "排查 TypeScript 与 PostgreSQL 中 user_profile.displayName 和 X-Request-Id 在 /api/v1/orders 接口的超时问题。"},
		{"ru_with_json", "Верните ответ строго в формате JSON без пояснений."},
		{"ru_short_http", "Отключить HTTP"},
		{"ar_with_json", "أعد النتيجة بصيغة JSON فقط بدون أي شرح إضافي."},
		{"ja_with_api", "この REST API のレスポンスを JSON 形式で返してください。"},
		{"ko_with_json", "응답은 반드시 JSON 형식으로만 반환하세요."},
		{"mixed_en_zh_prose", "Always validate HMAC 签名并检查时间戳。"},
		{"code_only_zh_comment", "```python\n# 检查权限\ndef check(): pass\n```"},
	}
	for _, tc := range shouldBeNonEnglish {
		if isEnglishDominantSource(tc.text) {
			t.Errorf("%s: isEnglishDominantSource(%q) = true, want false", tc.name, tc.text)
		}
	}

	shouldBeEnglish := []struct {
		name string
		text string
	}{
		{"pure_en", "Always validate inbound HMAC signatures and reject expired timestamps with HTTP 401."},
		{"en_with_api_terms", "POST /orders must use READ-ONLY mode and handle null payloads."},
		{"en_with_quoted_cjk_2", `POST /orders must validate HMAC signatures and reject error="签名" with HTTP 401.`},
		{"en_with_quoted_cjk_4", `Always validate inbound HMAC signatures for POST /orders and reject error="签名无效" with HTTP 401 in READ-ONLY mode.`},
		{"en_with_fenced_zh_sample", "Always preserve exact JSON keys and values when validating payloads:\n```json\n{\"msg\": \"中文示例消息\", \"status\": \"ok\"}\n```"},
		{"en_short_return_json", "Return JSON only."},
		{"en_accented_loanword", "Validate café orders and return the full receipt without omitting items."},
	}
	for _, tc := range shouldBeEnglish {
		if !isEnglishDominantSource(tc.text) {
			t.Errorf("%s: isEnglishDominantSource(%q) = false, want true", tc.name, tc.text)
		}
	}
}

func TestW58_P1_11_HasCacheControlAndUTF8SkipAndRawMessageTokens(t *testing.T) {
	// 1. hasCacheControl: false, "", {}, null (decoded & json.RawMessage) are NOT cache-protected.
	falsyCases := []struct {
		name string
		val  any
	}{
		{"nil", nil},
		{"bool_false", false},
		{"empty_string", ""},
		{"space_string", "   \t\n"},
		{"empty_map", map[string]any{}},
		{"empty_slice", []any{}},
		{"raw_empty_obj", json.RawMessage(`{}`)},
		{"raw_spaced_empty_obj", json.RawMessage("{ \n\t }")},
		{"raw_false", json.RawMessage(`false`)},
		{"raw_null", json.RawMessage(`null`)},
		{"raw_empty_str", json.RawMessage(`""`)},
		{"raw_space_str", json.RawMessage(`"   "`)},
		{"raw_empty_arr", json.RawMessage(`[]`)},
	}
	for _, tc := range falsyCases {
		if hasCacheControl(map[string]any{"cache_control": tc.val}) {
			t.Errorf("hasCacheControl(%s=%#v) = true, want false", tc.name, tc.val)
		}
	}

	truthyCases := []struct {
		name string
		val  any
	}{
		{"ephemeral_map", map[string]any{"type": "ephemeral"}},
		{"raw_ephemeral_obj", json.RawMessage(`{"type":"ephemeral"}`)},
		{"bool_true", true},
		{"non_empty_string", "ephemeral"},
		{"raw_true", json.RawMessage(`true`)},
		{"raw_string", json.RawMessage(`"ephemeral"`)},
	}
	for _, tc := range truthyCases {
		if !hasCacheControl(map[string]any{"cache_control": tc.val}) {
			t.Errorf("hasCacheControl(%s=%#v) = false, want true", tc.name, tc.val)
		}
	}

	// Verify fast-path decode + hasCacheControl agrees with standard decode on cache_control: {} / false / "".
	for _, rawCC := range []string{`{}`, `false`, `""`, `null`} {
		body := []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":` + rawCC + `}]}]}`)
		stdP, err := decodeProxyPayload(body)
		if err != nil {
			t.Fatalf("decodeProxyPayload(%s): %v", rawCC, err)
		}
		fastP, _, err := decodeProxyPayloadWithToolsFastPath(body, nil)
		if err != nil {
			t.Fatalf("decodeProxyPayloadWithToolsFastPath(%s): %v", rawCC, err)
		}
		stdMsg := stdP["messages"].([]any)[0].(map[string]any)
		fastMsg := fastP["messages"].([]any)[0].(map[string]any)
		if messageHasCacheControl(stdMsg) || messageHasCacheControl(fastMsg) {
			t.Fatalf("cache_control=%s unexpectedly treated as cache-protected (std=%v fast=%v)",
				rawCC, messageHasCacheControl(stdMsg), messageHasCacheControl(fastMsg))
		}
	}

	// 2. scanJSONStringEndValidUTF8 & skipJSONValueValidUTF8 reject invalid UTF-8 at all SWAR lanes.
	invalidSeqs := [][]byte{
		{0x80},
		{0xff},
		{0xe4, 0xb8},             // truncated 3-byte CJK
		{0xc0, 0xaf},             // overlong '/'
		{0xed, 0xa0, 0x80},       // UTF-16 high surrogate in UTF-8
		{0xf0, 0x9f, 0x9a},       // truncated 4-byte emoji
	}
	for _, seq := range invalidSeqs {
		for lane := 0; lane < 12; lane++ {
			buf := make([]byte, 0, 1+lane+len(seq)+12)
			buf = append(buf, '"')
			for i := 0; i < lane; i++ {
				buf = append(buf, 'a'+byte(i))
			}
			buf = append(buf, seq...)
			buf = append(buf, `tail012345"`...)
			if _, ok := scanJSONStringEndValidUTF8(buf, 0); ok {
				t.Fatalf("scanJSONStringEndValidUTF8 accepted invalid UTF-8 %x at lane %d", seq, lane)
			}
		}
	}
	// Valid multibyte UTF-8 across SWAR boundaries must succeed.
	validUTF8Str := []byte(`"01234567中文测试🚀🔥✨多字节边界0123456789\"escaped\"\\中文结束"`)
	if end, ok := scanJSONStringEndValidUTF8(validUTF8Str, 0); !ok || end != len(validUTF8Str) {
		t.Fatalf("scanJSONStringEndValidUTF8 failed on valid UTF-8: end=%d ok=%v want=%d", end, ok, len(validUTF8Str))
	}

	// End-to-end: invalid UTF-8 inside skipped fields must fall back to slow path (coercing to U+FFFD, never raw invalid UTF-8 in json.RawMessage).
	badRawBodies := [][]byte{
		append(append([]byte(`{"messages":[{"role":"assistant","signature":"sig_prefix_`), 0xff, 0xfe), []byte(`_suffix"}]}`)...),
		append(append([]byte(`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"f","input":{"k":"v_`), 0xe4, 0xb8), []byte(`_end"}}]}]}`)...),
		append(append([]byte(`{"tools":[{"name":"t","description":"desc_`), 0x80), []byte(`_end"}]}`)...),
	}
	for idx, rawBody := range badRawBodies {
		fastP, res, err := decodeProxyPayloadWithToolsFastPath(rawBody, nil)
		if err != nil {
			t.Fatalf("case %d: decodeProxyPayloadWithToolsFastPath failed: %v", idx, err)
		}
		stdP, err := decodeProxyPayload(rawBody)
		if err != nil {
			t.Fatalf("case %d: decodeProxyPayload failed: %v", idx, err)
		}
		if idx == 2 && res.hasSpan {
			t.Fatalf("case %d: tools with invalid UTF-8 must not produce raw warm span", idx)
		}
		fastOut, err := marshalProxyPayload(fastP)
		if err != nil {
			t.Fatalf("case %d: marshal fastP: %v", idx, err)
		}
		stdOut, err := marshalProxyPayload(stdP)
		if err != nil {
			t.Fatalf("case %d: marshal stdP: %v", idx, err)
		}
		if !utf8.Valid(fastOut) {
			t.Fatalf("case %d: marshaled fastP contains invalid UTF-8: %x", idx, fastOut)
		}
		if !bytes.Equal(fastOut, stdOut) {
			t.Fatalf("case %d: fastP vs stdP mismatch:\nfast=%s\nstd=%s", idx, fastOut, stdOut)
		}
	}

	// 3. Direct json.RawMessage token counting in accumulateRawJSONValueTokensWithContext.
	rawObj := json.RawMessage(`{"limit":100,"path":"a.go"}`)
	mapObj := map[string]any{"limit": json.Number("100"), "path": "a.go"}
	var rawOrig, rawComp, mapOrig, mapComp int
	accumulateRawJSONValueTokensWithContext(context.Background(), rawObj, "o200k_base", &rawOrig, &rawComp)
	accumulateRawJSONValueTokensWithContext(context.Background(), mapObj, "o200k_base", &mapOrig, &mapComp)
	if rawOrig == 0 || rawOrig != mapOrig || rawComp != mapComp {
		t.Fatalf("json.RawMessage object token mismatch: raw=(%d,%d) map=(%d,%d)", rawOrig, rawComp, mapOrig, mapComp)
	}

	var strRawOrig, strRawComp, strOrig, strComp int
	accumulateRawJSONValueTokensWithContext(context.Background(), json.RawMessage(`"hello\nworld"`), "o200k_base", &strRawOrig, &strRawComp)
	accumulateRawJSONValueTokensWithContext(context.Background(), "hello\nworld", "o200k_base", &strOrig, &strComp)
	if strRawOrig != strOrig || strRawComp != strComp {
		t.Fatalf("json.RawMessage string token mismatch: raw=(%d,%d) str=(%d,%d)", strRawOrig, strRawComp, strOrig, strComp)
	}

	var nullOrig, nullComp int
	accumulateRawJSONValueTokensWithContext(context.Background(), json.RawMessage(`null`), "o200k_base", &nullOrig, &nullComp)
	if nullOrig != 0 || nullComp != 0 {
		t.Fatalf("json.RawMessage null should contribute 0 tokens, got (%d,%d)", nullOrig, nullComp)
	}
}

func TestW58_ROI2_3_DirectJSONWriterParityAndSWARUTF8Decode(t *testing.T) {
	// 1. Exact byte-for-byte parity of non-reflection marshalProxyValue vs encoding/json (SetEscapeHTML(false)).
	var allASCII bytes.Buffer
	for b := 0; b < 128; b++ {
		allASCII.WriteByte(byte(b))
	}
	// Construct a >8-key map with nested >8-key map to exercise pooled keyStack reallocation/recursion.
	bigChild := make(map[string]any, 14)
	for i := 0; i < 14; i++ {
		bigChild["child_"+string(rune('a'+i))] = i
	}
	bigMap := make(map[string]any, 16)
	for i := 0; i < 15; i++ {
		bigMap["key_"+string(rune('z'-i))] = "val_<tag>&\"quote\"\\中文🚀"
	}
	bigMap["nested_big"] = bigChild

	type customStruct struct {
		A string `json:"a"`
		B int    `json:"b"`
	}

	var nilMap map[string]any
	var nilSlice []any
	var nilRaw json.RawMessage
	var nilStrSlice []string
	var nilStrMap map[string]string

	values := []any{
		nil,
		true,
		false,
		"",
		"plain ascii 0123456789abcdef",
		allASCII.String(),
		"<script>a & b > c</script>",
		"line1\nline2\r\t\b\f\"quote\"\\slash",
		"sep\u2028and\u2029and中文🚀🔥✨",
		string([]byte{'a', 0xff, 'b', 0xe4, 0xb8, 'c'}),
		0.0,
		-0.0,
		3.141592653589793,
		1e-7,
		1e-6,
		1e20,
		1e21,
		float32(1.5),
		float32(1e-7),
		int(-42),
		int64(9007199254740993),
		uint64(18446744073709551615),
		json.Number("12345678901234567890"),
		json.Number(""),
		nilRaw,
		json.RawMessage(`{"a":1,"b":"<x>&y"}`),
		nilSlice,
		[]any{},
		[]any{nil, true, "s", json.Number("1"), []any{1, 2}},
		nilStrSlice,
		[]string{},
		[]string{"a", "<b&c>"},
		nilMap,
		map[string]any{},
		map[string]any{"only": "one"},
		map[string]any{"z": 1, "a": 2, "m": 3, "b": 4, "y": 5, "c": 6, "x": 7, "d": 8},
		bigMap,
		nilStrMap,
		map[string]string{},
		map[string]string{"k": "v"},
		map[string]string{"c": "3", "a": "1", "b": "2"},
		customStruct{A: "<ok>&yes", B: 7},
	}

	for idx, v := range values {
		got, err := marshalProxyValue(v)
		want, wantErr := mustMarshalStdNoEscapeHTML(t, v)
		if (err != nil) != (wantErr != nil) {
			t.Fatalf("case %d (%T): err=%v wantErr=%v", idx, v, err, wantErr)
		}
		if !json.Valid(got) || !utf8.Valid(got) {
			t.Fatalf("case %d (%T): invalid JSON or UTF-8: %q", idx, v, string(got))
		}
		assertJSONSemanticallyEqual(t, got, want)
		// On strings without \b/\f/invalid-UTF-8 (whose escape spelling varies between Go 1.22 json/v1 and Go 1.25+ json/v2),
		// verify exact byte-for-byte parity (including sorted keys, float formatting, and unescaped HTML).
		if idx != 5 && idx != 7 && idx != 9 {
			if !bytes.Equal(got, want) {
				t.Fatalf("case %d (%T) byte mismatch:\n got=%s\nwant=%s", idx, v, string(got), string(want))
			}
		}
	}
	htmlGot, err := marshalProxyValue("<script>a & b > c</script>")
	if err != nil || string(htmlGot) != `"<script>a & b > c</script>"` {
		t.Fatalf("HTML chars escaped unexpectedly: got=%q err=%v", string(htmlGot), err)
	}

	// Error parity on unsupported/invalid values.
	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), json.Number("not-a-num"), json.RawMessage{}, json.RawMessage(`{broken`)} {
		if _, err := marshalProxyValue(bad); err == nil {
			t.Fatalf("expected error marshaling %#v", bad)
		}
	}

	// 2. parseString / parseStringAny / parseStringSlow UTF-8 SWAR parity vs encoding/json across alignments.
	cjkStrings := []string{
		`纯中文测试字符串没有任何转义符验证SWAR八字节扫描准确性🚀🔥✨`,
		`第一行中文内容\n第二行包含\"引号\"与\\反斜杠和\t制表符🚀\u4e2d\uD83D\uDE80结尾`,
		strings.Repeat(`中文混合ASCII_0123456789\n`, 32),
	}
	for idx, s := range cjkStrings {
		for pad := 0; pad < 8; pad++ {
			raw := []byte(`{"` + strings.Repeat("k", pad+1) + `":"` + s + `"}`)
			got, err := decodeProxyPayload(raw)
			if err != nil {
				t.Fatalf("cjk case %d pad %d decodeProxyPayload: %v", idx, pad, err)
			}
			var want map[string]any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("cjk case %d pad %d json.Unmarshal: %v", idx, pad, err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cjk case %d pad %d mismatch:\n got=%#v\nwant=%#v", idx, pad, got, want)
			}
		}
	}
	// Invalid UTF-8 before escape, after escape, and without escape must match encoding/json (\ufffd coercion).
	invalidJSONStrings := [][]byte{
		append(append([]byte(`{"s":"prefix_`), 0xff, 0xe4, 0xb8), []byte(`_tail"}`)...),
		append(append([]byte(`{"s":"prefix_`), 0xff), []byte(`\nmid_中文_`)...),
		append(append([]byte(`{"s":"line1\n`), 0x80, 0xfe), []byte(`_line2"}`)...),
	}
	invalidJSONStrings[1] = append(invalidJSONStrings[1], 0x80, '"', '}')
	for idx, raw := range invalidJSONStrings {
		got, err := decodeProxyPayload(raw)
		if err != nil {
			t.Fatalf("invalid utf8 case %d decodeProxyPayload: %v", idx, err)
		}
		var want map[string]any
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatalf("invalid utf8 case %d json.Unmarshal: %v", idx, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("invalid utf8 case %d mismatch:\n got=%q\nwant=%q", idx, got["s"], want["s"])
		}
	}

	// 3. capToolLabel zero-alloc fast path when len <= maxToolLabelBytes.
	shortLabel := "tool:read_file.properties.path"
	if got := capToolLabel(shortLabel); got != shortLabel {
		t.Fatalf("capToolLabel(%q) = %q", shortLabel, got)
	}
	allocs := testing.AllocsPerRun(100, func() {
		_ = capToolLabel(shortLabel)
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs for capToolLabel(shortLabel), got %.1f", allocs)
	}
	longLabel := strings.Repeat("中文", 80)
	capped := capToolLabel(longLabel)
	if len(capped) > maxToolLabelBytes || !utf8.ValidString(capped) {
		t.Fatalf("capToolLabel(longLabel) invalid: len=%d valid=%v", len(capped), utf8.ValidString(capped))
	}
}
