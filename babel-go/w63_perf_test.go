package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func decodeWithStdJSONNumber(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("encoding/json decode failed: %v", err)
	}
	return out
}

func assertW63SchemaParity(t *testing.T, name string, compactDescs, strict bool, makeSchema func() map[string]any) map[string]any {
	t.Helper()
	var lastPruned map[string]any
	// Repeat 16 times to exercise randomized Go map iteration orders across
	// the single-pass range loop in pruneJSONSchemaInPlaceWithReach.
	for iter := 0; iter < 16; iter++ {
		cowOrig := makeSchema()
		snapshot := cloneProxyJSONValue(cowOrig).(map[string]any)
		cowPruned, cowChanged := pruneJSONSchemaCOWWithStrict(cowOrig, 0, compactDescs, strict)
		if !reflect.DeepEqual(cowOrig, snapshot) {
			t.Fatalf("%s iter=%d: COW mutated original schema", name, iter)
		}

		inPlace := makeSchema()
		hasPrunable := hasPrunableProxySchemaNodeWithOptions(inPlace, 0, compactDescs, strict, "", computeSchemaReachability(inPlace))
		if hasPrunable != cowChanged {
			t.Fatalf("%s iter=%d: hasPrunable=%v != cowChanged=%v", name, iter, hasPrunable, cowChanged)
		}

		var undo []schemaUndoEntry
		pruneJSONSchemaInPlaceWithStrict(inPlace, 0, compactDescs, strict, &undo)
		if (len(undo) > 0) != cowChanged {
			t.Fatalf("%s iter=%d: inPlace undo len=%d != cowChanged=%v", name, iter, len(undo), cowChanged)
		}
		if !reflect.DeepEqual(inPlace, cowPruned) {
			t.Fatalf("%s iter=%d: InPlace != COW:\nInPlace=%#v\nCOW=%#v", name, iter, inPlace, cowPruned)
		}
		if hasPrunableProxySchemaNodeWithOptions(inPlace, 0, compactDescs, strict, "", computeSchemaReachability(inPlace)) {
			t.Fatalf("%s iter=%d: pruned schema not idempotent: %#v", name, iter, inPlace)
		}

		rollbackSchemaUndo(undo)
		if !reflect.DeepEqual(inPlace, snapshot) {
			t.Fatalf("%s iter=%d: rollbackSchemaUndo failed:\ngot=%#v\nwant=%#v", name, iter, inPlace, snapshot)
		}
		lastPruned = cowPruned
	}
	return lastPruned
}

func TestW63_SchemaPruneInPlaceCOWRollbackParity(t *testing.T) {
	// 1. Complex schema exercising strict:true, inline strict:true, $defs GC, $anchor,
	//    $id, x-*, nullable+default:null, FastMCP property titles, examples, enum,
	//    allOf (empty & non-empty), false bools, zero ints, empty maps, deep nesting.
	prunedNonStrict := assertW63SchemaParity(t, "complex_non_strict", false, false, func() map[string]any {
		return map[string]any{
			"$schema":              "https://json-schema.org/draft/2020-12/schema",
			"$id":                  "https://example.com/root.json",
			"$comment":             "   ",
			"title":                "RunWorkspaceToolArgs", // root title preserved
			"description":          "  ",
			"type":                 "object",
			"examples":             []any{},
			"required":             []any{}, // pruned when !strict
			"additionalProperties": false,   // MUST be preserved!
			"deprecated":           false,
			"readOnly":             false,
			"writeOnly":            false,
			"uniqueItems":          false,
			"nullable":             false,
			"exclusiveMinimum":     false,
			"exclusiveMaximum":     false,
			"minLength":            json.Number("0"),
			"minItems":             0,
			"minProperties":        float64(0),
			"patternProperties":    map[string]any{},
			"dependentSchemas":     map[string]any{},
			"dependencies":         map[string]any{},
			"x-vendor-flag":        true,
			"x-empty":              "",
			"properties": map[string]any{
				"file_path": map[string]any{
					"type":        "string",
					"title":       "File Path", // FastMCP redundant -> pruned
					"format":      "  ",
					"examples":    []any{},
					"default":     nil, // non-nullable -> pruned
					"nullable":    false,
					"x-internal":  123,
					"description": "Path to file",
				},
				"max_lines": map[string]any{
					"type":     []any{"integer", "null"},
					"title":    "Max Lines", // redundant -> pruned
					"default":  nil,         // nullable via type array -> preserved!
					"minimum":  json.Number("1"),
					"examples": []any{100}, // non-empty -> preserved!
				},
				"timeout": map[string]any{
					"type":     "integer",
					"title":    "Timeout in seconds", // informative -> preserved!
					"nullable": true,
					"default":  nil, // nullable:true -> preserved!
					"enum":     []any{},
					"allOf":    []any{},
				},
				"nullable_anyof": map[string]any{
					"anyOf": []any{
						map[string]any{"type": "string", "title": ""},
						map[string]any{"type": "null"},
					},
					"default": nil, // nullable via anyOf -> preserved!
				},
				"nullable_oneof": map[string]any{
					"oneOf": []any{
						map[string]any{"type": "number", "deprecated": false},
						map[string]any{"type": "null"},
					},
					"default": nil, // nullable via oneOf -> preserved!
				},
				"inline_strict_obj": map[string]any{
					"type":     "object",
					"strict":   true,    // propagates to self & children!
					"required": []any{}, // preserved due to inline strict:true!
					"properties": map[string]any{
						"nested_zero_arg": map[string]any{
							"type":     "object",
							"required": []any{}, // preserved via propagated strict:true!
							"examples": []any{}, // pruned!
						},
					},
				},
				"ref_prop": map[string]any{
					"$ref": "#/$defs/LiveDef",
				},
				"anchor_ref": map[string]any{
					"$ref": "#keep_anchor",
				},
				"tuple_items": map[string]any{
					"type": "array",
					"items": []any{
						map[string]any{"type": "string", "readOnly": false, "x-tag": "drop"},
						map[string]any{"type": "integer", "minLength": int64(0)},
					},
					"prefixItems": []any{
						map[string]any{"type": "boolean", "writeOnly": false},
					},
				},
				"single_keywords": map[string]any{
					"type": "object",
					"not":  map[string]any{"type": "null", "deprecated": false},
					"if":   map[string]any{"type": "object", "examples": []any{}},
					"then": map[string]any{"type": "object", "required": []any{}},
					"else": map[string]any{"type": "object", "x-branch": "else"},
					"contains": map[string]any{
						"type":      "string",
						"minLength": json.Number("0.0"),
					},
					"propertyNames":         map[string]any{"type": "string", "format": ""},
					"additionalItems":       map[string]any{"type": "string", "nullable": false},
					"unevaluatedProperties": map[string]any{"type": "string", "uniqueItems": false},
					"unevaluatedItems":      map[string]any{"type": "string", "$comment": ""},
					"contentSchema":         map[string]any{"type": "object", "allOf": []any{}},
					"additionalProperties":  map[string]any{"type": "string", "exclusiveMinimum": false},
					"allOf": []any{
						map[string]any{"type": "object", "exclusiveMaximum": false},
					},
					"dependencies": map[string]any{
						"arr_dep": []any{"a", "b"},
						"sch_dep": map[string]any{"type": "object", "x-dep": true},
					},
					"patternProperties": map[string]any{
						"^S_": map[string]any{"type": "string", "deprecated": false},
					},
					"dependentSchemas": map[string]any{
						"foo": map[string]any{"type": "object", "readOnly": false},
					},
				},
			},
			"$defs": map[string]any{
				"LiveDef": map[string]any{
					"type":       "object",
					"$anchor":    "unused_anchor", // unused -> pruned
					"deprecated": false,
					"properties": map[string]any{
						"child": map[string]any{"$ref": "#/$defs/TransitiveDef"},
					},
				},
				"TransitiveDef": map[string]any{
					"type":       "string",
					"deprecated": false,
				},
				"AnchoredDef": map[string]any{
					"type":    "string",
					"$anchor": "keep_anchor", // referenced -> preserved!
					"x-meta":  "drop",
				},
				"DeadDef": map[string]any{
					"type": "boolean",
				},
			},
			"definitions": map[string]any{
				"OnlyDead": map[string]any{"type": "number"},
			},
		}
	})

	if _, hasID := prunedNonStrict["$id"]; hasID {
		t.Fatalf("expected root $id to be pruned")
	}
	if _, hasReq := prunedNonStrict["required"]; hasReq {
		t.Fatalf("expected non-strict empty required to be pruned")
	}
	if prunedNonStrict["additionalProperties"] != false {
		t.Fatalf("expected additionalProperties:false to be preserved")
	}
	if prunedNonStrict["title"] != "RunWorkspaceToolArgs" {
		t.Fatalf("expected root title preserved, got %#v", prunedNonStrict["title"])
	}
	if _, hasDefs := prunedNonStrict["definitions"]; hasDefs {
		t.Fatalf("expected all-dead definitions bucket to be removed entirely")
	}
	defs := prunedNonStrict["$defs"].(map[string]any)
	if _, ok := defs["DeadDef"]; ok {
		t.Fatalf("expected DeadDef to be GC'd")
	}
	if _, ok := defs["LiveDef"]; !ok {
		t.Fatalf("expected LiveDef preserved")
	}
	if _, ok := defs["TransitiveDef"]; !ok {
		t.Fatalf("expected TransitiveDef preserved")
	}
	if _, ok := defs["LiveDef"].(map[string]any)["$anchor"]; ok {
		t.Fatalf("expected unused_anchor to be pruned")
	}
	if defs["AnchoredDef"].(map[string]any)["$anchor"] != "keep_anchor" {
		t.Fatalf("expected referenced keep_anchor preserved")
	}
	props := prunedNonStrict["properties"].(map[string]any)
	if _, ok := props["file_path"].(map[string]any)["title"]; ok {
		t.Fatalf("expected redundant FastMCP title 'File Path' to be pruned")
	}
	if _, ok := props["file_path"].(map[string]any)["default"]; ok {
		t.Fatalf("expected non-nullable default:null to be pruned")
	}
	if _, ok := props["max_lines"].(map[string]any)["default"]; !ok {
		t.Fatalf("expected nullable type-array default:null to be preserved")
	}
	if props["timeout"].(map[string]any)["title"] != "Timeout in seconds" {
		t.Fatalf("expected informative title preserved")
	}
	if _, ok := props["timeout"].(map[string]any)["default"]; !ok {
		t.Fatalf("expected nullable:true default:null preserved")
	}
	if _, ok := props["nullable_anyof"].(map[string]any)["default"]; !ok {
		t.Fatalf("expected anyOf nullable default:null preserved")
	}
	if _, ok := props["nullable_oneof"].(map[string]any)["default"]; !ok {
		t.Fatalf("expected oneOf nullable default:null preserved")
	}
	inlineStrict := props["inline_strict_obj"].(map[string]any)
	if _, ok := inlineStrict["required"]; !ok {
		t.Fatalf("expected inline strict:true required:[] preserved")
	}
	nestedStrict := inlineStrict["properties"].(map[string]any)["nested_zero_arg"].(map[string]any)
	if _, ok := nestedStrict["required"]; !ok {
		t.Fatalf("expected child of inline strict:true required:[] preserved")
	}

	// 1b. Empty $anchor on a non-def node is pruned; empty $anchor inside $defs fails closed.
	prunedEmptyAnc := assertW63SchemaParity(t, "empty_anchor_non_def", false, false, func() map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"p": map[string]any{"type": "string", "$anchor": ""},
			},
		}
	})
	if _, ok := prunedEmptyAnc["properties"].(map[string]any)["p"].(map[string]any)["$anchor"]; ok {
		t.Fatalf("expected empty $anchor on non-def property to be pruned")
	}
	prunedFailClosedAnc := assertW63SchemaParity(t, "empty_anchor_in_defs_fail_closed", false, false, func() map[string]any {
		return map[string]any{
			"type": "object",
			"$defs": map[string]any{
				"BadAnchorDef": map[string]any{"type": "string", "$anchor": ""},
				"OtherDef":     map[string]any{"type": "integer"},
			},
		}
	})
	if len(prunedFailClosedAnc["$defs"].(map[string]any)) != 2 {
		t.Fatalf("expected malformed empty $anchor inside $defs to fail-closed and preserve all $defs")
	}

	// 2. Top-level strict:true with compactDescs:true.
	prunedStrict := assertW63SchemaParity(t, "top_level_strict_compact_descs", true, true, func() map[string]any {
		return map[string]any{
			"type":        "object",
			"required":    []any{},
			"examples":    []any{},
			"description": "Please note that this tool reads a workspace file.   It is important to note that it returns UTF-8 text.",
			"properties": map[string]any{
				"nested": map[string]any{
					"type":        "object",
					"required":    []any{},
					"deprecated":  false,
					"description": "Please be advised that this nested object holds query parameters.   In order to avoid errors, pass valid strings.",
				},
			},
		}
	})
	if _, ok := prunedStrict["required"]; !ok {
		t.Fatalf("expected top-level strict required:[] preserved")
	}
	if _, ok := prunedStrict["properties"].(map[string]any)["nested"].(map[string]any)["required"]; !ok {
		t.Fatalf("expected nested strict required:[] preserved")
	}

	// 3. Exhaustive check that every key in exported schema slices is handled identically
	//    between COW, HasPrunable, and single-pass InPlace (guards against future drift).
	for _, k := range prunableFalseBoolSchemaKeys {
		assertW63SchemaParity(t, "false_bool_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "string", k: false}
		})
		assertW63SchemaParity(t, "true_bool_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "string", k: true}
		})
	}
	for _, k := range prunableZeroIntSchemaKeys {
		assertW63SchemaParity(t, "zero_int_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "string", k: json.Number("0")}
		})
		assertW63SchemaParity(t, "nonzero_int_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "string", k: json.Number("2")}
		})
	}
	for _, k := range prunableEmptyMapSchemaKeys {
		assertW63SchemaParity(t, "empty_map_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "object", k: map[string]any{}}
		})
	}
	for _, k := range schemaSingleChildKeywords {
		assertW63SchemaParity(t, "single_child_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "object", k: map[string]any{"type": "string", "deprecated": false}}
		})
	}
	for _, k := range schemaChildListKeys {
		assertW63SchemaParity(t, "list_child_"+k, false, false, func() map[string]any {
			return map[string]any{"type": "object", k: []any{map[string]any{"type": "string", "deprecated": false}}}
		})
	}
}

func TestW63_SchemaUndoPoolClearCapAndRaceSafety(t *testing.T) {
	// Build a tools list with >2100 prunable keys to exceed maxPooledSchemaUndoCap (2048)
	// and another normal tools list (<256 keys) to exercise pooled reuse + clear().
	makeTools := func(propCount int) []any {
		props := make(map[string]any, propCount)
		for i := 0; i < propCount; i++ {
			props[fmt.Sprintf("p_%d", i)] = map[string]any{
				"type":       "string",
				"deprecated": false,
				"readOnly":   false,
				"writeOnly":  false,
				"examples":   []any{},
			}
		}
		return []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "big_tool",
					"parameters": map[string]any{
						"type":       "object",
						"properties": props,
					},
				},
			},
		}
	}

	// Normal pooled path: rollback + live prune both succeed and never retain references.
	normalTools := makeTools(40)
	origTok, savedTok, _, afterRaw, prunedSlice, ok := measurePrunedToolsArtifactCoreWithRaw(
		context.Background(), normalTools, false, false, false, "cl100k_base", false, 0, nil, true, true,
	)
	if !ok || origTok <= 0 || savedTok <= 0 || len(afterRaw) == 0 || len(prunedSlice) != 1 {
		t.Fatalf("unexpected normal prune result: orig=%d saved=%d rawLen=%d ok=%v", origTok, savedTok, len(afterRaw), ok)
	}

	// Pull from pool and verify backing slice is zeroed (no retained map pointers).
	ptr := schemaUndoPool.Get().(*[]schemaUndoEntry)
	full := (*ptr)[:cap(*ptr)]
	for i, e := range full {
		if e.m != nil || e.key != "" || e.prev != nil {
			t.Fatalf("pooled schemaUndoEntry[%d] not cleared: %#v", i, e)
		}
	}
	schemaUndoPool.Put(ptr)

	// Oversized path (>2048 undo entries) must work and must not poison pool with >2048 cap.
	hugeTools := makeTools(600) // 600 * 4 = 2400 undo entries > maxPooledSchemaUndoCap
	origHuge, savedHuge, _, _, _, okHuge := measurePrunedToolsArtifactCoreWithRaw(
		context.Background(), hugeTools, false, false, false, "cl100k_base", false, 0, nil, false, false,
	)
	if !okHuge || origHuge <= 0 || savedHuge <= 0 {
		t.Fatalf("unexpected huge prune result: orig=%d saved=%d ok=%v", origHuge, savedHuge, okHuge)
	}
	for i := 0; i < 8; i++ {
		p := schemaUndoPool.Get().(*[]schemaUndoEntry)
		if cap(*p) > maxPooledSchemaUndoCap {
			t.Fatalf("oversized undo slice cap=%d leaked into schemaUndoPool", cap(*p))
		}
		schemaUndoPool.Put(p)
	}

	// Concurrent stress under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 16; i++ {
				ts := makeTools(30)
				_, saved, _, _, _, ok := measurePrunedToolsArtifactCoreWithRaw(
					context.Background(), ts, false, false, true, "cl100k_base", false, 0, nil, true, false,
				)
				if !ok || saved <= 0 {
					t.Errorf("concurrent prune failed: saved=%d ok=%v", saved, ok)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestW63_InternCommonJSONStringsCoverageAndZeroAllocs(t *testing.T) {
	keys := []string{
		"deprecated", "readOnly", "writeOnly", "nullable",
		"$defs", "$comment", "definitions", "$ref", "$id", "$anchor",
		"minimum", "maximum", "minItems", "maxItems", "minLength", "maxLength",
		"uniqueItems", "pattern", "oneOf", "anyOf", "allOf",
		"functionDeclarations", "thoughtSignature", "thought_signature",
		"local_shell_call", "local_shell_call_output",
		"apply_patch_call", "apply_patch_call_output",
		"mcp_list_tools", "mcp_call",
		"shell_call", "shell_call_output",
		"custom_tool_call", "custom_tool_call_output",
	}
	for _, want := range keys {
		raw := []byte(want)
		got, ok := internCommonJSONString(raw)
		if !ok || got != want {
			t.Fatalf("internCommonJSONString(%q) = (%q, %v), want (%q, true)", want, got, ok, want)
		}
		allocs := testing.AllocsPerRun(20, func() {
			_, _ = internCommonJSONString(raw)
		})
		if allocs != 0 {
			t.Fatalf("internCommonJSONString(%q) allocated %.1f times, want 0", want, allocs)
		}
	}

	vals := []string{
		".", "utf-8", "https://json-schema.org/draft/2020-12/schema",
		"local_shell_call", "local_shell_call_output",
		"apply_patch_call", "apply_patch_call_output",
		"mcp_list_tools", "mcp_call",
		"shell_call", "shell_call_output",
		"custom_tool_call", "custom_tool_call_output",
	}
	for _, want := range vals {
		raw := []byte(want)
		got, ok := internCommonJSONStringAny(raw)
		if !ok || got != want {
			t.Fatalf("internCommonJSONStringAny(%q) = (%#v, %v), want (%q, true)", want, got, ok, want)
		}
		allocs := testing.AllocsPerRun(20, func() {
			_, _ = internCommonJSONStringAny(raw)
		})
		if allocs != 0 {
			t.Fatalf("internCommonJSONStringAny(%q) allocated %.1f times, want 0", want, allocs)
		}
	}

	// Negative checks with matching lengths.
	for _, miss := range []string{"x", "$xx", "not_a_key", "local_shell_xxxx", "https://json-schema.org/draft/2019-09/schema"} {
		if _, ok := internCommonJSONString([]byte(miss)); ok {
			t.Fatalf("internCommonJSONString(%q) unexpectedly matched", miss)
		}
		if _, ok := internCommonJSONStringAny([]byte(miss)); ok {
			t.Fatalf("internCommonJSONStringAny(%q) unexpectedly matched", miss)
		}
	}
}

func TestW63_ParseObjectWithHintParity(t *testing.T) {
	raw := []byte(`{
		"model": "gpt-5",
		"stream": false,
		"temperature": 0.2,
		"max_tokens": 4096,
		"tools": [
			{
				"type": "function",
				"function": {
					"name": "search",
					"parameters": {
						"$schema": "https://json-schema.org/draft/2020-12/schema",
						"type": "object",
						"description": "",
						"title": "SearchArgs",
						"examples": [],
						"$defs": {"Item": {"type": "string"}},
						"definitions": {},
						"$comment": "",
						"deprecated": false,
						"additionalProperties": false,
						"properties": {
							"a": {"type": "string", "default": "."},
							"b": {"type": "string", "default": "utf-8"},
							"c": {"type": "integer", "minimum": 1, "maximum": 100},
							"d": {"type": "boolean", "nullable": false},
							"e": {"type": "array", "minItems": 0, "maxItems": 10},
							"f": {"type": "string", "minLength": 0, "maxLength": 64, "pattern": "^[a-z]+$"},
							"g": {"type": "string", "readOnly": false},
							"h": {"type": "string", "writeOnly": false},
							"i": {"type": "array", "uniqueItems": false}
						},
						"required": ["a"]
					}
				}
			},
			{
				"name": "anthropic_tool",
				"input_schema": {},
				"parametersJsonSchema": null
			},
			{
				"name": "non_object_hints",
				"parameters": "literal-string",
				"properties": ["not-an-object"],
				"$defs": 123
			}
		],
		"messages": [{"role": "user", "content": "hi"}]
	}`)

	want := decodeWithStdJSONNumber(t, raw)
	gotStd, err := decodeProxyPayload(raw)
	if err != nil {
		t.Fatalf("decodeProxyPayload: %v", err)
	}
	if !reflect.DeepEqual(gotStd, want) {
		t.Fatalf("decodeProxyPayload mismatch:\ngot=%#v\nwant=%#v", gotStd, want)
	}
	gotFast, _, err := decodeProxyPayloadWithToolsFastPath(raw, nil)
	if err != nil {
		t.Fatalf("decodeProxyPayloadWithToolsFastPath: %v", err)
	}
	if !reflect.DeepEqual(gotFast, want) {
		t.Fatalf("decodeProxyPayloadWithToolsFastPath mismatch:\ngot=%#v\nwant=%#v", gotFast, want)
	}

	// Empty root object.
	emptyGot, err := decodeProxyPayload([]byte(`{}`))
	if err != nil || len(emptyGot) != 0 {
		t.Fatalf("empty decodeProxyPayload = (%#v, %v), want empty map", emptyGot, err)
	}
	emptyFast, _, err := decodeProxyPayloadWithToolsFastPath([]byte(`{}`), nil)
	if err != nil || len(emptyFast) != 0 {
		t.Fatalf("empty decodeProxyPayloadWithToolsFastPath = (%#v, %v), want empty map", emptyFast, err)
	}
}

func TestW63_ParseStringSlowParityBoundariesAndSafety(t *testing.T) {
	checkJSON := func(name string, raw []byte) map[string]any {
		t.Helper()
		want := decodeWithStdJSONNumber(t, raw)
		got, err := decodeProxyPayload(raw)
		if err != nil {
			t.Fatalf("%s: decodeProxyPayload error: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: mismatch vs encoding/json:\ngot:  %q\nwant: %q", name, got["s"], want["s"])
		}
		return got
	}

	// 1. Alignment sweep across 0..15 lanes for ASCII, CJK, emoji, and escapes
	//    (exercises both SWAR found==true and scalar tail found==false).
	for lane := 0; lane < 16; lane++ {
		pad := strings.Repeat("a", lane)
		// Short (<256B)
		shortRaw := fmt.Sprintf(`{"s":"%s\n%s\"\\\/\b\f\r\t%s"}`, pad, pad, pad)
		checkJSON(fmt.Sprintf("short_ascii_lane_%d", lane), []byte(shortRaw))

		// Long (>=256B escaped string)
		longBody := strings.Repeat(pad+`line \"quoted\" \t\n`, 30) + pad
		longRaw := fmt.Sprintf(`{"s":"%s"}`, longBody)
		checkJSON(fmt.Sprintf("long_ascii_lane_%d", lane), []byte(longRaw))

		// Multibyte CJK + 4-byte emoji around escapes across 8-byte boundaries
		utf8Short := fmt.Sprintf(`{"s":"%s中文测试\n🚀🔥✨\"%s結束"}`, pad, pad)
		checkJSON(fmt.Sprintf("short_utf8_lane_%d", lane), []byte(utf8Short))

		utf8Long := fmt.Sprintf(`{"s":"%s"}`, strings.Repeat(pad+`中文UTF-8边界🚀\n\"值\"\t`, 24)+pad)
		checkJSON(fmt.Sprintf("long_utf8_lane_%d", lane), []byte(utf8Long))
	}

	// 2. Exact 256B boundary sweep (240..272 bytes around threshold).
	for n := 240; n <= 272; n++ {
		body := strings.Repeat("x", n-1) + `\n`
		raw := []byte(`{"s":"` + body + `"}`)
		got := checkJSON(fmt.Sprintf("boundary_%d", n), raw)
		if len(got["s"].(string)) != n {
			t.Fatalf("boundary_%d: got len %d, want %d", n, len(got["s"].(string)), n)
		}
	}

	// 3. Surrogate pairs, consecutive backslash/quote edges, & lone surrogates in both <256B and >=256B strings.
	surrogateCases := []struct {
		name string
		body string
	}{
		{"escaped_quote_and_backslashes_short", `a\"b\\c\\\"d\"\"e\\`},
		{"escaped_quote_and_backslashes_long", strings.Repeat(`seg\"q\\bs\\\"adj\"\"tail\n`, 20) + `\\`},
		{"pair_grinning_short", `hi \uD83D\uDE00 world`},
		{"pair_rocket_short", `\uD83D\uDE80\u4e2d\u6587\u0041`},
		{"lone_high_before_ascii", `a\uD83Dbc`},
		{"lone_high_before_nonlow", `a\uD83D\u0041b`},
		{"lone_high_at_end", `end\uD83D`},
		{"lone_low", `a\uDE00b`},
		{"pair_long_direct", strings.Repeat(`prefix \uD83D\uDE00 mid \u4e2d\u6587\n`, 25)},
		{"heavily_escaped_unicode_long", strings.Repeat(`\u0041`, 300)},
		{"heavily_escaped_surrogate_long", strings.Repeat(`\uD83D\uDE00`, 80)},
	}
	for _, tc := range surrogateCases {
		raw := []byte(`{"s":"` + tc.body + `"}`)
		got := checkJSON(tc.name, raw)
		if !utf8.ValidString(got["s"].(string)) {
			t.Fatalf("%s: decoded string is not valid UTF-8", tc.name)
		}
	}

	// 4. Invalid raw UTF-8 -> U+FFFD parity vs encoding/json in <256B and >=256B strings,
	//    with invalid bytes before and after escapes, and with expansion past initial estLen.
	invalidRawCases := []struct {
		name string
		raw  []byte
	}{
		{
			"short_invalid_utf8_no_escape",
			append(append([]byte(`{"s":"abc`), 0x80, 0xfe, 0xff), []byte(`xyz"}`)...),
		},
		{
			"short_invalid_utf8_with_escape",
			append(append([]byte(`{"s":"abc`), 0xc0, 0xaf), []byte(`\ndef`+"\xe0\x80"+`ghi"}`)...),
		},
		{
			"long_invalid_utf8_before_and_after_escape",
			func() []byte {
				var b []byte
				b = append(b, `{"s":"`...)
				b = append(b, bytes.Repeat([]byte("0123456789abcdef"), 10)...)
				b = append(b, 0xff, 0x80, 0xe2, 0x28, 0xa1)
				b = append(b, `\n`...)
				b = append(b, bytes.Repeat([]byte("hello_world_"), 20)...)
				b = append(b, 0xf0, 0x9f, 0x80) // truncated 4-byte emoji
				b = append(b, `\"tail"}`...)
				return b
			}(),
		},
		{
			"long_all_invalid_utf8_growth",
			func() []byte {
				var b []byte
				b = append(b, `{"s":"`...)
				b = append(b, bytes.Repeat([]byte{0xff}, 300)...) // expands 300B -> 900B (3x U+FFFD)
				b = append(b, `\n"}`...)
				return b
			}(),
		},
	}
	for _, tc := range invalidRawCases {
		got := checkJSON(tc.name, tc.raw)
		s := got["s"].(string)
		if !utf8.ValidString(s) || !strings.ContainsRune(s, utf8.RuneError) {
			t.Fatalf("%s: expected sanitized valid UTF-8 containing U+FFFD, got %q", tc.name, s)
		}
	}

	// 5. Immutability / non-aliasing check: decode many >=256B and <256B escaped strings
	//    within the same JSON object (sharing one proxyJSONParser and p.buf) and across
	//    subsequent pooled decodeProxyPayload calls; verify zero aliasing or mutation.
	s1Want := strings.Repeat("alpha-line-with-\"quotes\"-and-中文-🚀\n", 20)
	s2Want := strings.Repeat("beta-short-line\n", 4)
	s3Want := strings.Repeat("gamma-big-block-\\path\\to\\file\t\n", 40)
	s4Want := strings.Repeat("A", 300) // via \u0041 fallback
	multiObj := fmt.Sprintf(
		`{"s1":%q,"s2":%q,"s3":%q,"s4":"%s"}`,
		s1Want, s2Want, s3Want, strings.Repeat(`\u0041`, 300),
	)
	gotMulti, err := decodeProxyPayload([]byte(multiObj))
	if err != nil {
		t.Fatalf("multiObj decodeProxyPayload: %v", err)
	}
	s1Before := gotMulti["s1"].(string)
	s2Before := gotMulti["s2"].(string)
	s3Before := gotMulti["s3"].(string)
	s4Before := gotMulti["s4"].(string)

	// Force reuse of pooled parser buffer with completely different content.
	overwriteObj := fmt.Sprintf(`{"k1":%q,"k2":%q}`, strings.Repeat("Z\n", 500), strings.Repeat("Y\n", 80))
	if _, err := decodeProxyPayload([]byte(overwriteObj)); err != nil {
		t.Fatalf("overwriteObj decodeProxyPayload: %v", err)
	}
	if s1Before != s1Want || s2Before != s2Want || s3Before != s3Want || s4Before != s4Want {
		t.Fatalf("decoded strings were mutated after subsequent parser reuse")
	}

	// 5b. Exercise cold-buffer growth paths (p.buf == nil and tiny p.buf) through findApproxJSONStringEnd.
	coldRaw := []byte(fmt.Sprintf(`{"s":"%s"}`, strings.Repeat(`seg\"q\\bs\\\"adj\"\"tail\n`, 300)+`\\`))
	coldWant := decodeWithStdJSONNumber(t, coldRaw)["s"].(string)
	for _, initCap := range []int{0, 16} {
		var initBuf []byte
		if initCap > 0 {
			initBuf = make([]byte, 0, initCap)
		}
		p := proxyJSONParser{raw: coldRaw, buf: initBuf}
		obj, err := p.parseObjectWithHint(2)
		if err != nil {
			t.Fatalf("cold parseObjectWithHint(initCap=%d): %v", initCap, err)
		}
		if obj["s"] != coldWant {
			t.Fatalf("cold parseStringSlow(initCap=%d) mismatch", initCap)
		}
	}

	// 6. Malformed / error inputs must still be rejected cleanly for both <256B and >=256B.
	pad300 := strings.Repeat("abcdefgh", 40)
	badCases := [][]byte{
		[]byte(`{"s":"abc\`),
		[]byte(`{"s":"` + pad300 + `\`),
		[]byte(`{"s":"abc\xdef"}`),
		[]byte(`{"s":"` + pad300 + `\xdef"}`),
		[]byte(`{"s":"abc\u123"}`),
		[]byte(`{"s":"` + pad300 + `\u123g"}`),
		[]byte(`{"s":"` + pad300 + `\n` + pad300),
		append(append([]byte(`{"s":"`+pad300+`\n123`), 0x07), []byte(`456"}`)...),
		append(append([]byte(`{"s":"ab\n`), 0x00), []byte(`cd"}`)...),
	}
	for i, bad := range badCases {
		if _, err := decodeProxyPayload(bad); err == nil {
			t.Fatalf("badCases[%d]: expected decode error, got nil", i)
		}
	}
}
