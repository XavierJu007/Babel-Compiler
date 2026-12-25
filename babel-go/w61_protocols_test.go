package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

func TestW61_P0_1_OpenAIStrictModePreservesEmptyRequiredAndCacheIsolation(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()

	makeStrictZeroArgSchema := func() map[string]any {
		return map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"required":             []any{},
			"additionalProperties": false,
		}
	}
	makeNestedEmptyRequiredSchema := func() map[string]any {
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"meta": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{},
					"required":             []any{},
					"additionalProperties": false,
				},
			},
			"required":             []any{"meta"},
			"additionalProperties": false,
			"examples":             []any{},
		}
	}

	// 1. Direct COW / InPlace / hasPrunable / rollback checks for Chat (tools[].function.strict: true)
	// and Responses (tools[].strict: true).
	chatStrictOnly := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":       "ping",
				"strict":     true,
				"parameters": makeStrictZeroArgSchema(),
			},
		},
	}
	if hasPrunableToolsListSchemas(chatStrictOnly, false) {
		t.Fatalf("expected strict:true zero-arg Chat tool with only required:[] to NOT be prunable")
	}
	if pruned, changed := pruneSingleToolCOW(chatStrictOnly[0], false); changed {
		t.Fatalf("expected pruneSingleToolCOW to preserve strict:true required:[], got %#v", pruned)
	}
	var undo []schemaUndoEntry
	pruneSingleToolInPlace(chatStrictOnly[0], false, &undo)
	if len(undo) != 0 {
		t.Fatalf("expected pruneSingleToolInPlace to preserve strict:true required:[], got undo=%d", len(undo))
	}

	// Responses flat strict:true with nested empty required:[] + prunable examples:[]:
	// examples:[] must be pruned while nested required:[] is preserved.
	respStrictNested := []any{
		map[string]any{
			"type":       "function",
			"name":       "get_status",
			"strict":     true,
			"parameters": makeNestedEmptyRequiredSchema(),
		},
		map[string]any{
			"type":       "function",
			"name":       "legacy_non_strict",
			"strict":     false,
			"parameters": makeStrictZeroArgSchema(),
		},
	}
	if !hasPrunableToolsListSchemas(respStrictNested, false) {
		t.Fatalf("expected mixed tools list to be prunable")
	}
	cow0, ch0 := pruneSingleToolCOW(respStrictNested[0], false)
	if !ch0 {
		t.Fatalf("expected strict tool with empty examples:[] to prune examples while preserving required:[]")
	}
	cow0Params := cow0.(map[string]any)["parameters"].(map[string]any)
	if _, hasEx := cow0Params["examples"]; hasEx {
		t.Fatalf("expected empty examples:[] to be pruned even in strict mode")
	}
	metaNode := cow0Params["properties"].(map[string]any)["meta"].(map[string]any)
	if reqs, ok := metaNode["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("strict:true nested object lost required:[], got %#v", metaNode)
	}
	cow1, ch1 := pruneSingleToolCOW(respStrictNested[1], false)
	if !ch1 {
		t.Fatalf("expected strict:false tool to prune required:[]")
	}
	if _, hasReq := cow1.(map[string]any)["parameters"].(map[string]any)["required"]; hasReq {
		t.Fatalf("expected strict:false tool to prune empty required:[]")
	}

	// Verify InPlace + rollback matches COW on strict nested tool.
	inPlaceTool := cloneProxyJSONValue(respStrictNested[0])
	origSnap := cloneProxyJSONValue(respStrictNested[0])
	undo = nil
	pruneSingleToolInPlace(inPlaceTool, false, &undo)
	if !reflect.DeepEqual(inPlaceTool, cow0) {
		t.Fatalf("strict COW vs InPlace mismatch:\ncow=%#v\ninplace=%#v", cow0, inPlaceTool)
	}
	rollbackSchemaUndo(undo)
	if !reflect.DeepEqual(inPlaceTool, origSnap) {
		t.Fatalf("strict rollback failed to restore original:\ngot=%#v\nwant=%#v", inPlaceTool, origSnap)
	}

	// 2. End-to-end HTTP + toolSchemaPruneCache collision test across both
	// /v1/chat/completions and /v1/responses: run strict:false FIRST (populating cache),
	// then run identical schema with strict:true TWICE (miss + warm hit) and verify
	// required:[] is NEVER stripped for strict:true!
	var capturedBodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Errorf("decode upstream body failed: %v", err)
		}
		capturedBodies = append(capturedBodies, doc)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/responses") {
			_, _ = io.WriteString(w, `{"id":"resp_1","status":"completed","usage":{"input_tokens":40}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_1","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-strict",
		Profiles: map[string]Profile{
			"w61-strict": {
				Name:           "w61-strict",
				UpstreamOpenAI: upstream.URL + "/v1",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	sendOpenAI := func(path string, body map[string]any) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	makeChatBody := func(strict bool) map[string]any {
		return map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "user", "content": "ping"}},
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":       "ping",
						"strict":     strict,
						"parameters": makeNestedEmptyRequiredSchema(),
					},
				},
			},
		}
	}
	sendOpenAI("/v1/chat/completions", makeChatBody(false))
	sendOpenAI("/v1/chat/completions", makeChatBody(true))
	sendOpenAI("/v1/chat/completions", makeChatBody(true)) // warm cache hit

	// Body 0 (strict:false): nested required:[] pruned.
	b0Meta := capturedBodies[0]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["properties"].(map[string]any)["meta"].(map[string]any)
	if _, exists := b0Meta["required"]; exists {
		t.Fatalf("expected strict:false Chat tool nested required:[] to be pruned, got %#v", b0Meta)
	}
	// Body 1 & 2 (strict:true miss + warm hit): nested required:[] MUST remain intact!
	for _, idx := range []int{1, 2} {
		fn := capturedBodies[idx]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
		params := fn["parameters"].(map[string]any)
		if _, hasEx := params["examples"]; hasEx {
			t.Fatalf("chat strict:true body[%d]: expected examples:[] pruned", idx)
		}
		meta := params["properties"].(map[string]any)["meta"].(map[string]any)
		if reqs, ok := meta["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("chat strict:true body[%d]: required:[] corrupted/missing: %#v", idx, meta)
		}
	}

	// Responses API /v1/responses strict:false then strict:true (miss + warm hit).
	makeRespBody := func(strict bool) map[string]any {
		return map[string]any{
			"model": "gpt-5",
			"input": "ping",
			"tools": []any{
				map[string]any{
					"type":       "function",
					"name":       "ping",
					"strict":     strict,
					"parameters": makeStrictZeroArgSchema(),
				},
			},
		}
	}
	sendOpenAI("/v1/responses", makeRespBody(false))
	sendOpenAI("/v1/responses", makeRespBody(true))
	sendOpenAI("/v1/responses", makeRespBody(true))

	b3Params := capturedBodies[3]["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)
	if _, exists := b3Params["required"]; exists {
		t.Fatalf("expected strict:false Responses tool required:[] to be pruned")
	}
	for _, idx := range []int{4, 5} {
		params := capturedBodies[idx]["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)
		if reqs, ok := params["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("responses strict:true body[%d]: required:[] corrupted/missing: %#v", idx, params)
		}
	}

	// Also verify direct compactUnprotectedToolSchemasFast cache isolation.
	nonStrictTools := []any{map[string]any{"type": "function", "name": "noop", "strict": false, "parameters": makeStrictZeroArgSchema()}}
	strictTools := []any{map[string]any{"type": "function", "name": "noop", "strict": true, "parameters": makeStrictZeroArgSchema()}}
	rawNonStrict, _ := json.Marshal(nonStrictTools)
	rawStrict, _ := json.Marshal(strictTools)
	pNonStrict := map[string]any{"tools": nonStrictTools}
	pStrict := map[string]any{"tools": strictTools}
	_, savedNS, _, _, _, _, okNS := compactUnprotectedToolSchemasFast(context.Background(), "openai", pNonStrict, true, false, "o200k_base", false, sha256.Sum256(rawNonStrict), rawNonStrict, true, false, false, 0, nil)
	if !okNS || savedNS <= 0 {
		t.Fatalf("expected strict:false fast prune to save tokens, got ok=%v saved=%d", okNS, savedNS)
	}
	_, savedS, _, _, _, _, okS := compactUnprotectedToolSchemasFast(context.Background(), "openai", pStrict, true, false, "o200k_base", false, sha256.Sum256(rawStrict), rawStrict, true, false, false, 0, nil)
	if okS || savedS != 0 {
		t.Fatalf("expected strict:true zero-arg fast prune to preserve required:[] (no savings), got ok=%v saved=%d", okS, savedS)
	}
	if reqs, ok := pStrict["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("strict:true payload lost required:[] after fast cache check: %#v", pStrict)
	}
}

func TestW61_P0_1_InlineSchemaStrictTruePropagatesToDescendants(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()

	makeInlineStrictSchema := func(withPrunable bool) map[string]any {
		s := map[string]any{
			"strict":   true,
			"type":     "object",
			"required": []any{},
			"properties": map[string]any{
				"child": map[string]any{
					"type":     "object",
					"required": []any{},
				},
			},
		}
		if withPrunable {
			s["examples"] = []any{}
		}
		return s
	}

	assertRootAndChildRequired := func(t *testing.T, label string, params map[string]any) {
		t.Helper()
		if reqs, ok := params["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("%s: root required:[] was stripped or corrupted: %#v", label, params)
		}
		child := params["properties"].(map[string]any)["child"].(map[string]any)
		if reqs, ok := child["required"].([]any); !ok || len(reqs) != 0 {
			t.Fatalf("%s: child required:[] was stripped or corrupted: %#v", label, child)
		}
	}

	// 1. Direct COW, InPlace (+ rollback), and hasPrunableProxySchemaNodeWithOptions checks
	// for pure inline strict:true schema (must be non-prunable and unchanged).
	pureSchema := makeInlineStrictSchema(false)
	if hasPrunableProxySchemaNodeWithOptions(pureSchema, 0, false, false, "", computeSchemaReachability(pureSchema)) {
		t.Fatalf("expected hasPrunableProxySchemaNodeWithOptions=false for inline strict:true schema with only required:[]")
	}
	purePruned, pureChanged := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return makeInlineStrictSchema(false)
	})
	if pureChanged {
		t.Fatalf("expected pure inline strict:true schema unchanged, got %#v", purePruned)
	}
	assertRootAndChildRequired(t, "direct-pure", purePruned)

	// 2. Inline strict:true schema WITH a prunable key (examples:[]):
	// examples:[] must be pruned while both root and child required:[] remain intact.
	mixedSchema := makeInlineStrictSchema(true)
	if !hasPrunableProxySchemaNodeWithOptions(mixedSchema, 0, false, false, "", computeSchemaReachability(mixedSchema)) {
		t.Fatalf("expected hasPrunableProxySchemaNodeWithOptions=true when examples:[] is present")
	}
	mixedPruned, mixedChanged := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return makeInlineStrictSchema(true)
	})
	if !mixedChanged {
		t.Fatalf("expected examples:[] to be pruned on inline strict:true schema")
	}
	if _, hasEx := mixedPruned["examples"]; hasEx {
		t.Fatalf("expected examples:[] pruned on inline strict:true schema, got %#v", mixedPruned)
	}
	assertRootAndChildRequired(t, "direct-mixed", mixedPruned)

	// 3. Inline strict:true on a descendant subtree propagates downward without affecting non-strict parent.
	subPruned, subChanged := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type":     "object",
			"required": []any{}, // non-strict root -> PRUNE
			"properties": map[string]any{
				"strict_branch": map[string]any{
					"strict":   true,
					"type":     "object",
					"required": []any{}, // inline strict -> PRESERVE
					"properties": map[string]any{
						"grandchild": map[string]any{
							"type":     "object",
							"required": []any{}, // inherited strict -> PRESERVE
						},
					},
				},
			},
		}
	})
	if !subChanged {
		t.Fatalf("expected non-strict root required:[] to be pruned")
	}
	if _, hasRootReq := subPruned["required"]; hasRootReq {
		t.Fatalf("expected non-strict root required:[] to be pruned, got %#v", subPruned)
	}
	branch := subPruned["properties"].(map[string]any)["strict_branch"].(map[string]any)
	if reqs, ok := branch["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("expected inline strict child required:[] preserved, got %#v", branch)
	}
	grandchild := branch["properties"].(map[string]any)["grandchild"].(map[string]any)
	if reqs, ok := grandchild["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("expected descendant grandchild required:[] preserved, got %#v", grandchild)
	}

	// 4. Tool-list helpers (no outer tool/function strict flag; strict:true lives inline on parameters).
	inlineToolList := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":       "inline_strict_only",
				"parameters": makeInlineStrictSchema(false),
			},
		},
	}
	if hasPrunableToolsListSchemas(inlineToolList, false) {
		t.Fatalf("expected hasPrunableToolsListSchemas=false for inline strict:true tool with only required:[]")
	}
	if prunedTool, ch := pruneSingleToolCOW(inlineToolList[0], false); ch {
		t.Fatalf("expected pruneSingleToolCOW unchanged for inline strict:true tool, got %#v", prunedTool)
	}
	var undo []schemaUndoEntry
	pruneSingleToolInPlace(inlineToolList[0], false, &undo)
	if len(undo) != 0 {
		t.Fatalf("expected pruneSingleToolInPlace unchanged for inline strict:true tool, got undo=%d", len(undo))
	}

	// 5. Live /v1/chat/completions proxy round-trip (both pure inline strict:true and mixed with examples:[] + warm cache hit).
	var capturedBodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Errorf("decode upstream body failed: %v", err)
		}
		capturedBodies = append(capturedBodies, doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chat_inline_strict","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":42}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-inline-strict",
		Profiles: map[string]Profile{
			"w61-inline-strict": {
				Name:           "w61-inline-strict",
				UpstreamOpenAI: upstream.URL + "/v1",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	sendChat := func(withPrunable bool) {
		body := map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "user", "content": "ping"}},
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":       "inline_strict_tool",
						"parameters": makeInlineStrictSchema(withPrunable),
					},
				},
			},
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer up-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/chat/completions failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	sendChat(false) // pure inline strict:true (cold)
	sendChat(false) // pure inline strict:true (warm)
	sendChat(true)  // inline strict:true + prunable examples:[] (cold -> prunes examples, keeps required:[])
	sendChat(true)  // inline strict:true + prunable examples:[] (warm cache hit)

	for i, doc := range capturedBodies {
		params := doc["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
		assertRootAndChildRequired(t, "live-chat-body["+strconv.Itoa(i)+"]", params)
		if i >= 2 {
			if _, hasEx := params["examples"]; hasEx {
				t.Fatalf("live-chat-body[%d]: expected examples:[] pruned while preserving required:[]", i)
			}
		}
	}
}

func TestW61_Rank4a_FastMCPRedundantTitlePruningAndRollbackParity(t *testing.T) {
	// Verify trivial property title restatements are pruned while root titles,
	// informative property titles, and non-property titles are strictly preserved,
	// with full COW == InPlace == hasPrunable == idempotency == rollback parity.
	pruned, changed := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type":  "object",
			"title": "SearchUsersRequest", // root title: MUST be preserved
			"properties": map[string]any{
				"user_id": map[string]any{
					"type":  "string",
					"title": "User Id", // trivial snake_case -> Title Case: PRUNE
				},
				"account_id": map[string]any{
					"type":  "string",
					"title": "account_id", // exact copy: PRUNE
				},
				"maxTokens": map[string]any{
					"type":  "integer",
					"title": "Max Tokens", // camelCase -> Title Case: PRUNE
				},
				"minChars": map[string]any{
					"type":  "integer",
					"title": "Minchars", // Pydantic v2 .title() on camelCase: PRUNE
				},
				"file-path": map[string]any{
					"type":  "string",
					"title": "File Path", // kebab-case -> Title Case: PRUNE
				},
				"HTTPStatus": map[string]any{
					"type":  "integer",
					"title": "Http Status", // acronym boundary: PRUNE
				},
				"v2Endpoint": map[string]any{
					"type":  "string",
					"title": "V2 Endpoint", // digit/letter boundary: PRUNE
				},
				"用户_名称": map[string]any{
					"type":  "string",
					"title": "用户 名称", // Unicode separator restatement: PRUNE
				},
				// Informative titles below MUST be preserved:
				"timeout": map[string]any{
					"type":  "integer",
					"title": "Timeout in seconds",
				},
				"owner_id": map[string]any{
					"type":  "string",
					"title": "Owner Identifier",
				},
				"uuid": map[string]any{
					"type":  "string",
					"title": "UUID (v4)",
				},
				"a_bc": map[string]any{
					"type":  "string",
					"title": "Ab C", // different token split: PRESERVE
				},
				"id_user": map[string]any{
					"type":  "string",
					"title": "User Id", // reversed word order: PRESERVE
				},
				"nested": map[string]any{
					"type":  "object",
					"title": "Nested", // trivial property title: PRUNE
					"properties": map[string]any{
						"api_key_name": map[string]any{
							"type":  "string",
							"title": "API Key Name", // trivial nested property title: PRUNE
						},
					},
				},
				"tags": map[string]any{
					"type":  "array",
					"title": "Tags", // trivial property title: PRUNE
					"items": map[string]any{
						"type":  "string",
						"title": "Tags", // NOT a property schema (under items): PRESERVE
					},
				},
			},
			"$defs": map[string]any{
				"Shared": map[string]any{
					"type":  "object",
					"title": "Shared", // NOT a property schema (under $defs): PRESERVE
					"properties": map[string]any{
						"ref_code": map[string]any{
							"type":  "string",
							"title": "Ref Code", // property inside $defs: PRUNE
						},
					},
				},
			},
			"additionalProperties": map[string]any{
				"$ref": "#/$defs/Shared",
			},
		}
	})
	if !changed {
		t.Fatal("expected redundant property titles to be pruned")
	}
	if pruned["title"] != "SearchUsersRequest" {
		t.Fatalf("root schema title must be preserved, got %#v", pruned["title"])
	}
	props := pruned["properties"].(map[string]any)
	for _, shouldPrune := range []string{"user_id", "account_id", "maxTokens", "minChars", "file-path", "HTTPStatus", "v2Endpoint", "用户_名称", "nested", "tags"} {
		if _, exists := props[shouldPrune].(map[string]any)["title"]; exists {
			t.Fatalf("expected redundant title on property %q to be pruned, got %#v", shouldPrune, props[shouldPrune])
		}
	}
	for prop, wantTitle := range map[string]string{
		"timeout":  "Timeout in seconds",
		"owner_id": "Owner Identifier",
		"uuid":     "UUID (v4)",
		"a_bc":     "Ab C",
		"id_user":  "User Id",
	} {
		if got := props[prop].(map[string]any)["title"]; got != wantTitle {
			t.Fatalf("expected informative title on %q=%q preserved, got %#v", prop, wantTitle, got)
		}
	}
	nestedProps := props["nested"].(map[string]any)["properties"].(map[string]any)
	if _, exists := nestedProps["api_key_name"].(map[string]any)["title"]; exists {
		t.Fatalf("expected nested property api_key_name redundant title to be pruned")
	}
	if got := props["tags"].(map[string]any)["items"].(map[string]any)["title"]; got != "Tags" {
		t.Fatalf("expected non-property items.title preserved, got %#v", got)
	}
	sharedDef := pruned["$defs"].(map[string]any)["Shared"].(map[string]any)
	if sharedDef["title"] != "Shared" {
		t.Fatalf("expected $defs.Shared title preserved, got %#v", sharedDef["title"])
	}
	if _, exists := sharedDef["properties"].(map[string]any)["ref_code"].(map[string]any)["title"]; exists {
		t.Fatalf("expected property inside $defs redundant title pruned")
	}

	// Schema with ONLY root title and informative property titles must NOT be considered prunable.
	cleanOnly, cleanChanged := assertSchemaPruneCOWInPlaceRollback(t, func() map[string]any {
		return map[string]any{
			"type":  "object",
			"title": "RootOnly",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "title": "Workspace File Path"},
			},
		}
	})
	if cleanChanged || cleanOnly["title"] != "RootOnly" {
		t.Fatalf("expected clean informative schema unchanged, changed=%v schema=%#v", cleanChanged, cleanOnly)
	}
}

func TestW61_P1_2_AnthropicAutoCacheNoDoubleCountAndFullBlockAccounting(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	// 1. Unit check: top-level cache_control MUST respect opts.excludeToolsFromTotals
	// AND accurately count tool_result, server_tool_use, web_search_tool_result,
	// mcp_tool_use, mcp_tool_result, document (text/metadata), and search_result!
	const (
		docText      = "Anthropic plain text document content describing architecture invariants in detail."
		toolResText  = "Detailed tool result output from running pytest across 42 backend integration modules."
		mcpResText   = "MCP pull request #842 review summary with CI checks and diff statistics."
		searchTitle  = "OpenAI & Anthropic Prompt Caching Reference"
		searchSource = "https://docs.example.com/prompt-caching"
		searchBody   = "Prompt caching preserves prefix KV state across multi-turn coding agent loops."
		wsTitle      = "Go Race Detector Guide"
		wsURL        = "https://go.dev/doc/articles/race_detector"
		thinkingSig  = "EqoBCkYICxgCKkBsignature-must-never-mutate-or-inflate-1234567890"
		redactedData = "cmVkYWN0ZWQtYmxvYi1tdXN0LW5ldmVyLW11dGF0ZQ=="
	)
	basePayload := func() map[string]any {
		return map[string]any{
			"model":         "claude-sonnet-4-5",
			"max_tokens":    256,
			"cache_control": map[string]any{"type": "ephemeral"},
			"system":        "You are a precise coding assistant.",
			"tools": []any{
				map[string]any{
					"name":        "search_repo",
					"description": strings.Repeat("Search repository files and AST symbols across packages. ", 6),
					"input_schema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query": map[string]any{
								"type":        "string",
								"description": strings.Repeat("Regex or literal symbol query string. ", 4),
							},
						},
					},
				},
			},
			"messages": []any{
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "thinking", "thinking": "Let me search and run MCP tools.", "signature": thinkingSig},
						map[string]any{"type": "redacted_thinking", "data": redactedData},
						map[string]any{"type": "server_tool_use", "id": "srv_1", "name": "web_search", "input": map[string]any{"query": "go race detector best practices"}},
						map[string]any{
							"type":        "web_search_tool_result",
							"tool_use_id": "srv_1",
							"content": []any{
								map[string]any{
									"type":              "web_search_result",
									"title":             wsTitle,
									"url":               wsURL,
									"page_age":          "2025-11-01",
									"encrypted_content": strings.Repeat("ENC_OPAQUE_BASE64_", 200),
								},
							},
						},
						map[string]any{"type": "mcp_tool_use", "id": "mcp_1", "server_name": "github", "name": "get_pr", "input": map[string]any{"repo": "babel", "pr": 842}},
						map[string]any{"type": "mcp_tool_result", "tool_use_id": "mcp_1", "content": []any{map[string]any{"type": "text", "text": mcpResText}}},
					},
				},
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": toolResText},
						map[string]any{
							"type":      "document",
							"title":     "Architecture Spec",
							"context":   "Internal design doc",
							"citations": map[string]any{"enabled": true},
							"source": map[string]any{
								"type":       "text",
								"media_type": "text/plain",
								"data":       docText,
							},
						},
						map[string]any{
							"type":      "document",
							"title":     "Binary PDF Attachment",
							"citations": map[string]any{"enabled": true},
							"source": map[string]any{
								"type":       "base64",
								"media_type": "application/pdf",
								"data":       strings.Repeat("JVBERi0xLjQK", 400),
							},
						},
						map[string]any{
							"type":      "search_result",
							"title":     searchTitle,
							"source":    searchSource,
							"citations": map[string]any{"enabled": true},
							"content":   []any{map[string]any{"type": "text", "text": searchBody}},
						},
					},
				},
			},
		}
	}

	pWithTools := basePayload()
	var b1, b2 []proxyTextBlock
	origIncl, compIncl := 0, 0
	anthropicProxyAdapter.collectBlocks(pWithTools, proxyCollectOptions{
		skipCacheControl:       true,
		compressToolResults:    true,
		tokenEncoding:          "o200k_base",
		excludeToolsFromTotals: false,
	}, &b1, &origIncl, &compIncl)

	origExcl, compExcl := 0, 0
	anthropicProxyAdapter.collectBlocks(pWithTools, proxyCollectOptions{
		skipCacheControl:       true,
		compressToolResults:    true,
		tokenEncoding:          "o200k_base",
		excludeToolsFromTotals: true,
	}, &b2, &origExcl, &compExcl)

	toolDescEstOrig, toolDescEstComp := 0, 0
	estimateToolsDescriptionsTokensWithContext(context.Background(), pWithTools["tools"].([]any), "o200k_base", &toolDescEstOrig, &toolDescEstComp)
	if toolDescEstOrig <= 0 {
		t.Fatal("expected positive tool description tokens in test fixture")
	}
	if origIncl-origExcl != toolDescEstOrig {
		t.Fatalf("excludeToolsFromTotals mismatch under top-level cache_control: incl=%d excl=%d diff=%d wantDiff=%d", origIncl, origExcl, origIncl-origExcl, toolDescEstOrig)
	}

	// Verify EVERY new block type contributed non-zero tokens AND encrypted_content / base64 PDF did NOT inflate tokens!
	for _, tc := range []struct {
		name  string
		block map[string]any
	}{
		{"tool_result", map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": toolResText}},
		{"server_tool_use", map[string]any{"type": "server_tool_use", "name": "web_search", "input": map[string]any{"query": "babel proxy"}}},
		{"web_search_tool_result", map[string]any{"type": "web_search_tool_result", "content": []any{map[string]any{"type": "web_search_result", "title": wsTitle, "url": wsURL, "encrypted_content": strings.Repeat("Z", 4000)}}}},
		{"mcp_tool_use", map[string]any{"type": "mcp_tool_use", "server_name": "github", "name": "get_pr", "input": map[string]any{"pr": 1}}},
		{"mcp_tool_result", map[string]any{"type": "mcp_tool_result", "content": []any{map[string]any{"type": "text", "text": mcpResText}}}},
		{"document_text", map[string]any{"type": "document", "title": "Spec", "context": "Ctx", "source": map[string]any{"type": "text", "data": docText}}},
		{"document_raw_json_source", map[string]any{"type": "document", "title": "Spec", "source": json.RawMessage(`{"type":"text","media_type":"text/plain","data":"` + docText + `"}`)}},
		{"search_result", map[string]any{"type": "search_result", "title": searchTitle, "source": searchSource, "content": []any{map[string]any{"type": "text", "text": searchBody}}}},
	} {
		o, c := 0, 0
		accumulateRawContentTokensWithContext(context.Background(), []any{tc.block}, "o200k_base", &o, &c)
		if o <= 0 || c != o {
			t.Fatalf("block %s expected positive symmetric token count, got orig=%d comp=%d", tc.name, o, c)
		}
		if tc.name == "web_search_tool_result" && o > 100 {
			t.Fatalf("web_search_tool_result inflated by encrypted_content: got %d tokens", o)
		}
	}
	// Base64 PDF source (both map and json.RawMessage) must NOT count raw base64 data.
	pdfRawOrig, pdfRawComp := 0, 0
	accumulateRawContentTokensWithContext(context.Background(), []any{
		map[string]any{
			"type":   "document",
			"title":  "Report",
			"source": json.RawMessage(`{"type":"base64","media_type":"application/pdf","data":"` + strings.Repeat("AAAA", 1000) + `"}`),
		},
	}, "o200k_base", &pdfRawOrig, &pdfRawComp)
	if pdfRawOrig <= 0 || pdfRawOrig > 20 {
		t.Fatalf("base64 PDF document should count title only (not base64 data), got %d", pdfRawOrig)
	}

	// Non-cached user turn must also count document/search_result/mcp_tool_result without mutating document/citations!
	noCachePayload := basePayload()
	delete(noCachePayload, "cache_control")
	var bNC []proxyTextBlock
	ncOrig, ncComp := 0, 0
	anthropicProxyAdapter.collectBlocks(noCachePayload, proxyCollectOptions{
		skipCacheControl:       true,
		compressToolResults:    false,
		tokenEncoding:          "o200k_base",
		excludeToolsFromTotals: true,
	}, &bNC, &ncOrig, &ncComp)
	ncTotal := ncOrig
	for _, blk := range bNC {
		if strings.HasPrefix(blk.role, "tool:") {
			continue
		}
		if blk.role != "system" {
			t.Fatalf("unexpected non-system/non-tool mutable block in non-cached document/citations payload: role=%q", blk.role)
		}
		ncTotal += countProxyTokens(blk.text, "o200k_base")
	}
	if ncTotal != origExcl {
		t.Fatalf("expected non-cached full-block accounting (%d = %d + %d blocks) to match top-level cache accounting (%d)", ncTotal, ncOrig, len(bNC), origExcl)
	}

	// 2. End-to-end HTTP /v1/messages with top-level cache_control:
	// Verify X-Babel-Request-Original-Tokens == nonTools + rawTools (ZERO double-counting!),
	// AND thinking.signature, redacted_thinking.data, and document with citations are strictly untouched.
	var forwardedRaw []byte
	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedRaw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","usage":{"input_tokens":100}}`)
	}))
	defer anthUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-anth",
		Profiles: map[string]Profile{
			"w61-anth": {
				Name:              "w61-anth",
				UpstreamAnthropic: anthUp.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	rawBody, err := json.Marshal(basePayload())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "anth-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/messages status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(forwardedRaw, rawBody) {
		t.Fatalf("top-level cache_control Anthropic payload was mutated!")
	}
	rawToolsTok := measureRawToolsTokensContext(context.Background(), basePayload(), "o200k_base")
	wantTotal := origExcl + rawToolsTok
	gotHeaderTotal, err := strconv.Atoi(rec.Header().Get("X-Babel-Request-Original-Tokens"))
	if err != nil {
		t.Fatalf("missing/invalid X-Babel-Request-Original-Tokens header: %q", rec.Header().Get("X-Babel-Request-Original-Tokens"))
	}
	if gotHeaderTotal != wantTotal {
		t.Fatalf("Anthropic top-level cache_control double-counted or miscounted tokens: got=%d want=%d (nonTools=%d rawTools=%d toolDescEst=%d)",
			gotHeaderTotal, wantTotal, origExcl, rawToolsTok, toolDescEstOrig)
	}
	if !strings.Contains(string(forwardedRaw), thinkingSig) || !strings.Contains(string(forwardedRaw), redactedData) || !strings.Contains(string(forwardedRaw), `"citations":{"enabled":true}`) {
		t.Fatalf("protected signature/redacted_thinking/citations altered in forwarded body")
	}
}

func TestW61_P1_4_GeminiThoughtSignatureSnakeCaseParityAndFunctionResponseParts(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	// 1. geminiPartIsText must reject thoughtSignature/thought_signature and ALL snake_case non-text keys.
	if txt, ok := geminiPartIsText(map[string]any{"text": "plain text"}); !ok || txt != "plain text" {
		t.Fatalf("expected plain text part to pass geminiPartIsText")
	}
	for _, tc := range []struct {
		name string
		part map[string]any
	}{
		{"thought_true", map[string]any{"text": "chain of thought", "thought": true}},
		{"thoughtSignature", map[string]any{"text": "signed text", "thoughtSignature": "Cg1zaWduYXR1cmVfMTIz"}},
		{"thought_signature", map[string]any{"text": "signed snake", "thought_signature": "Cg1zaWduYXR1cmVfNDU2"}},
		{"inline_data", map[string]any{"text": "mixed", "inline_data": map[string]any{"mime_type": "image/png", "data": "abc"}}},
		{"file_data", map[string]any{"text": "mixed", "file_data": map[string]any{"file_uri": "gs://b/o"}}},
		{"function_call", map[string]any{"text": "mixed", "function_call": map[string]any{"name": "f"}}},
		{"function_response", map[string]any{"text": "mixed", "function_response": map[string]any{"name": "f", "response": map[string]any{}}}},
		{"executable_code", map[string]any{"text": "mixed", "executable_code": map[string]any{"language": "PYTHON", "code": "print(1)"}}},
		{"code_execution_result", map[string]any{"text": "mixed", "code_execution_result": map[string]any{"outcome": "OUTCOME_OK", "output": "1"}}},
	} {
		if _, ok := geminiPartIsText(tc.part); ok {
			t.Fatalf("geminiPartIsText(%s) returned true, want false", tc.name)
		}
	}

	// 2. inspectPassthroughPayload parity: snake_case non-text keys, function_response, and
	// thoughtSignature/thought_signature MUST NOT be emitted as mutable primary user text.
	for _, tc := range []struct {
		name string
		part map[string]any
	}{
		{"thoughtSignature", map[string]any{"text": "SIGNED_CANARY_CAMEL", "thoughtSignature": "sig1"}},
		{"thought_signature", map[string]any{"text": "SIGNED_CANARY_SNAKE", "thought_signature": "sig2"}},
		{"inline_data", map[string]any{"text": "INLINE_CANARY", "inline_data": map[string]any{"mime_type": "image/png", "data": "AA=="}}},
		{"file_data", map[string]any{"text": "FILE_CANARY", "file_data": map[string]any{"file_uri": "gs://bucket/x"}}},
		{"function_call", map[string]any{"text": "FNCALL_CANARY", "function_call": map[string]any{"name": "run"}}},
		{"function_response", map[string]any{"text": "FNRESP_CANARY", "function_response": map[string]any{"name": "run", "response": map[string]any{"ok": true}}}},
		{"executable_code", map[string]any{"text": "EXECCODE_CANARY", "executable_code": map[string]any{"code": "1+1"}}},
		{"code_execution_result", map[string]any{"text": "EXECRES_CANARY", "code_execution_result": map[string]any{"output": "2"}}},
	} {
		body, _ := json.Marshal(map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{tc.part}},
			},
		})
		insp, ok := inspectPassthroughPayload(context.Background(), body, "gemini", protocol.KindGemini, "/v1beta/models/gemini-2.5-flash:generateContent", "o200k_base")
		if !ok {
			t.Fatalf("inspectPassthroughPayload(%s) failed", tc.name)
		}
		if strings.Contains(insp.snapText, "_CANARY") {
			t.Fatalf("inspectPassthroughPayload(%s) leaked non-text/signed part text into snapText=%q", tc.name, insp.snapText)
		}
	}

	// 3. Token accounting for thought:true, executableCode, codeExecutionResult, and functionResponse.parts.
	accPayload := map[string]any{
		"contents": []any{
			map[string]any{
				"role": "model",
				"parts": []any{
					map[string]any{"text": "Thinking step by step about the SQL migration plan.", "thought": true},
					map[string]any{"executableCode": map[string]any{"language": "PYTHON", "code": "for i in range(10): print(i * i)"}},
					map[string]any{"codeExecutionResult": map[string]any{"outcome": "OUTCOME_OK", "output": "0 1 4 9 16 25 36 49 64 81"}},
				},
			},
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{
						"functionResponse": map[string]any{
							"name": "inspect_logs",
							"parts": []any{
								map[string]any{"text": "Multimodal functionResponse part carrying diagnostic output."},
							},
						},
					},
				},
			},
		},
	}
	var accBlocks []proxyTextBlock
	accOrig, accComp := 0, 0
	geminiProxyAdapter.collectBlocks(accPayload, proxyCollectOptions{
		skipCacheControl:    true,
		compressToolResults: false,
		tokenEncoding:       "o200k_base",
	}, &accBlocks, &accOrig, &accComp)
	if accOrig <= 20 || accComp != accOrig {
		t.Fatalf("expected Gemini thought/executableCode/codeExecutionResult/functionResponse.parts to be accurately token-counted, got orig=%d comp=%d", accOrig, accComp)
	}

	// 4. End-to-end HTTP Gemini compaction of functionResponse.parts[].text and nested MCP
	// response.result.content[].text, while protecting thoughtSignature parts AND cachedContent!
	noisyJSON := "{\n" +
		"  \"status\": \"ok\",\n" +
		"  \"items\": [\n" +
		"    {\"id\": 1, \"name\": \"alpha_service\", \"healthy\": true},\n" +
		"    {\"id\": 2, \"name\": \"beta_service\", \"healthy\": true},\n" +
		"    {\"id\": 3, \"name\": \"gamma_service\", \"healthy\": true}\n" +
		"  ]\n" +
		"}\n"
	noisyANSI := "\x1b[32mPASS\x1b[0m\rBuilding targets...\rBuild complete\n" +
		"============================================================\n" +
		strings.Repeat("WARN transient retry on worker node 4\n", 4) +
		noisyJSON
	signedUserText := "User text carrying a Gemini 2.5 thoughtSignature that MUST remain byte-for-byte identical even when verbose.\n" +
		"============================================================\n" +
		"{\n  \"keep\": \"verbatim\",\n  \"nested\": {\n    \"a\": 1,\n    \"b\": 2\n  }\n}"
	signedFnRespPartText := noisyANSI // identical noisy text, but signed -> must NOT mutate!

	var capturedGemini []map[string]any
	gemUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Errorf("decode Gemini upstream body: %v", err)
		}
		capturedGemini = append(capturedGemini, doc)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":50}}`)
	}))
	defer gemUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-gem",
		Profiles: map[string]Profile{
			"w61-gem": {
				Name:           "w61-gem",
				UpstreamGemini: gemUp.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	makeGemReq := func(cachedContent string) map[string]any {
		payload := map[string]any{
			"contents": []any{
				// Older tool turn (outside keep_recent=2) with BOTH functionResponse.parts and nested MCP response.result.content!
				map[string]any{
					"role": "user",
					"parts": []any{
						map[string]any{"text": signedUserText, "thoughtSignature": "Cg11c2VyX3NpZ18x"},
						map[string]any{
							"functionResponse": map[string]any{
								"id":   "call_1",
								"name": "mcp_inspect",
								"response": map[string]any{
									"result": map[string]any{
										"content": []any{
											map[string]any{"type": "text", "text": noisyANSI},
											map[string]any{"type": "image", "mimeType": "image/png", "data": "iVBORw0KGgo="},
										},
										"isError": false,
									},
								},
								"parts": []any{
									map[string]any{"text": noisyANSI},
									map[string]any{"text": signedFnRespPartText, "thought_signature": "Cg1zdWJfc2lnXzI="},
									map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "iVBORw0KGgo="}},
								},
							},
						},
						// Entirely signed function_response (snake_case) -> must NOT mutate anything inside!
						map[string]any{
							"thoughtSignature": "Cg1mbnJlc3Bfc2lnXzM=",
							"function_response": map[string]any{
								"id":   "call_2",
								"name": "signed_tool",
								"response": map[string]any{
									"result": map[string]any{
										"content": []any{map[string]any{"type": "text", "text": noisyANSI}},
									},
								},
								"parts": []any{map[string]any{"text": noisyANSI}},
							},
						},
					},
				},
				map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Working on it."}}},
				// Newer tool turn (most recent tool batch -> protected by keep_recent=2!)
				map[string]any{
					"role": "user",
					"parts": []any{
						map[string]any{
							"functionResponse": map[string]any{
								"id":       "call_recent",
								"name":     "recent_tool",
								"response": map[string]any{"output": "recent"},
								"parts":    []any{map[string]any{"text": noisyANSI}},
							},
						},
					},
				},
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Continue."}}},
			},
		}
		if cachedContent != "" {
			payload["cachedContent"] = cachedContent
		}
		return payload
	}

	sendGem := func(payload map[string]any) {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-goog-api-key", "gem-key")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Gemini status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// Live unprotected request
	sendGem(makeGemReq(""))
	parts0 := capturedGemini[0]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	// Signed user text untouched
	if got := parts0[0].(map[string]any)["text"]; got != signedUserText {
		t.Fatalf("signed Gemini user text was mutated:\ngot=%q\nwant=%q", got, signedUserText)
	}
	fnResp0 := parts0[1].(map[string]any)["functionResponse"].(map[string]any)
	mcpText0 := fnResp0["response"].(map[string]any)["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if mcpText0 == noisyANSI || strings.Contains(mcpText0, "\x1b[") {
		t.Fatalf("expected nested MCP response.result.content[0].text to be compacted, got %q", mcpText0)
	}
	fnPartText0 := fnResp0["parts"].([]any)[0].(map[string]any)["text"].(string)
	if fnPartText0 == noisyANSI || strings.Contains(fnPartText0, "\x1b[") {
		t.Fatalf("expected unsigned functionResponse.parts[0].text to be compacted, got %q", fnPartText0)
	}
	if got := fnResp0["parts"].([]any)[1].(map[string]any)["text"].(string); got != signedFnRespPartText {
		t.Fatalf("signed functionResponse.parts[1].text was mutated!")
	}
	signedSnakeFR := parts0[2].(map[string]any)["function_response"].(map[string]any)
	if got := signedSnakeFR["parts"].([]any)[0].(map[string]any)["text"].(string); got != noisyANSI {
		t.Fatalf("signed function_response.parts was mutated!")
	}
	if got := signedSnakeFR["response"].(map[string]any)["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); got != noisyANSI {
		t.Fatalf("signed function_response.response.result.content was mutated!")
	}
	recentGemPart := capturedGemini[0]["contents"].([]any)[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"].(string)
	if recentGemPart != noisyANSI {
		t.Fatalf("most recent Gemini functionResponse.parts was wrongly mutated under keep_recent=2")
	}

	// Cached request: cachedContent MUST prevent mutating functionResponse.parts & response.result.content!
	sendGem(makeGemReq("cachedContents/ctx-w61"))
	partsCached := capturedGemini[1]["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	fnRespCached := partsCached[1].(map[string]any)["functionResponse"].(map[string]any)
	if got := fnRespCached["response"].(map[string]any)["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); got != noisyANSI {
		t.Fatalf("cachedContent failed to protect nested MCP response.result.content!")
	}
	if got := fnRespCached["parts"].([]any)[0].(map[string]any)["text"].(string); got != noisyANSI {
		t.Fatalf("cachedContent failed to protect functionResponse.parts!")
	}
}

func TestW61_Rank1_ResponsesModernToolsReasoningTurnsAndMCPListTools(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	// 1. responsesLogicalTurns: modern tool calls/outputs + reasoning non-fragmentation!
	items := []any{
		map[string]any{"type": "message", "role": "user", "content": "Fix tests"},                                      // 0 -> turn 0
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_1"},                                              // 1 -> skipped (no fragmentation)
		map[string]any{"type": "local_shell_call", "call_id": "c1", "action": map[string]any{"type": "exec"}},          // 2 -> turn 1 (call batch 1)
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_2"},                                              // 3 -> skipped (keeps inCallRun=true!)
		map[string]any{"type": "apply_patch_call", "call_id": "c2", "operation": map[string]any{}},                     // 4 -> turn 1 (SAME call batch 1!)
		map[string]any{"type": "local_shell_call_output", "call_id": "c1", "output": "ok1"},                            // 5 -> turn 2 (tool batch 1)
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_3"},                                              // 6 -> skipped
		map[string]any{"type": "apply_patch_call_output", "call_id": "c2", "output": "ok2"},                            // 7 -> turn 2 (SAME tool batch 1!)
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_4"},                                              // 8 -> skipped
		map[string]any{"type": "custom_tool_call", "call_id": "c3", "name": "apply_patch", "input": "..."},             // 9 -> turn 3 (call batch 2)
		map[string]any{"type": "custom_tool_call_output", "call_id": "c3", "output": "ok3"},                            // 10 -> turn 4 (tool batch 2)
		map[string]any{"type": "shell_call", "call_id": "c4", "action": map[string]any{}},                              // 11 -> turn 5 (call batch 3)
		map[string]any{"type": "shell_call_output", "call_id": "c4", "output": []any{map[string]any{"stdout": "ok4"}}}, // 12 -> turn 6 (tool batch 3)
		map[string]any{"type": "message", "role": "assistant", "content": "checking mcp"},                              // 13 -> turn 7
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_5"},                                              // 14 -> skipped
		map[string]any{"type": "mcp_call", "id": "m1", "server_label": "gh", "name": "get_pr", "output": "pr1"},        // 15 -> turn 8 (tool batch 4)
		map[string]any{"type": "mcp_call", "id": "m2", "server_label": "gh", "name": "list_ci", "output": "ci2"},       // 16 -> turn 8 (SAME batch 4!)
		map[string]any{"type": "reasoning", "encrypted_content": "ENC_6"},                                              // 17 -> skipped (does NOT erode keep_recent!)
		map[string]any{"type": "message", "role": "assistant", "content": "all done"},                                  // 18 -> turn 9
	}
	turns := responsesLogicalTurns(items)
	if len(turns) != 10 {
		t.Fatalf("expected 10 logical turns (reasoning excluded, parallel batches grouped), got %d: %#v", len(turns), turns)
	}
	if !reflect.DeepEqual(turns[1].indices, []int{2, 4}) {
		t.Fatalf("expected parallel calls [2,4] grouped despite interleaved reasoning, got %#v", turns[1])
	}
	if !turns[2].isToolBatch || !reflect.DeepEqual(turns[2].indices, []int{5, 7}) {
		t.Fatalf("expected parallel outputs [5,7] grouped into 1 tool batch despite reasoning, got %#v", turns[2])
	}
	if !turns[4].isToolBatch || !turns[6].isToolBatch || !turns[8].isToolBatch {
		t.Fatalf("expected custom_tool_call_output, shell_call_output, and mcp_call to be tool batches: %#v", turns)
	}
	if !reflect.DeepEqual(turns[8].indices, []int{15, 16}) {
		t.Fatalf("expected consecutive mcp_call items [15,16] grouped into 1 batch, got %#v", turns[8])
	}
	// With keepRecent=2, turns 8 ([15,16]) and 9 ([18]) are protected, while earlier batches [5,7], [10], [12] are eligible!
	prot := protectedIndicesFromLogicalTurns(turns, 2)
	if !prot[15] || !prot[16] || !prot[18] {
		t.Fatalf("expected latest mcp_call batch [15,16] and assistant [18] protected despite reasoning at 17, got %#v", prot)
	}
	if prot[5] || prot[7] || prot[10] || prot[12] {
		t.Fatalf("expected older tool batches unprotected under keepRecent=2, got %#v", prot)
	}

	// 2. End-to-end HTTP /v1/responses test covering:
	// - local_shell_call_output, shell_call_output (stdout array), custom_tool_call_output,
	//   apply_patch_call_output, and mcp_call compaction
	// - reasoning.encrypted_content strictly unmutated
	// - mcp_list_tools["tools"] counting & safe schema pruning (preserving strict:true required:[],
	//   pruning FastMCP redundant title & examples:[])
	// - Dry-Run immutability + exact accounting
	// - prompt_cache_key & cache_control protection
	noisyOut := "\x1b[32mPASS\x1b[0m\rCompiling package...\rDone\n" +
		"============================================================\n" +
		strings.Repeat("WARN cache miss retrying upstream\n", 4) +
		"{\n  \"exit_code\": 0,\n  \"ok\": true,\n  \"checked_files\": 18\n}"
	const encryptedBlob = "gAAAAABencryptedReasoningBlobMustStayByteIdenticalXYZ=="

	var capturedRespBodies [][]byte
	respUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedRespBodies = append(capturedRespBodies, raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_w61","status":"completed","usage":{"input_tokens":120}}`)
	}))
	defer respUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-resp",
		Profiles: map[string]Profile{
			"w61-resp": {
				Name:           "w61-resp",
				UpstreamOpenAI: respUp.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	makeModernRespPayload := func(withCacheKey bool, withListCacheControl bool) map[string]any {
		mcpListItem := map[string]any{
			"type":         "mcp_list_tools",
			"id":           "mcpl_1",
			"server_label": "deepwiki",
			"tools": []any{
				map[string]any{
					"name":        "read_wiki",
					"description": "Read documentation pages.",
					"strict":      true,
					"input_schema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"repo_name": map[string]any{
								"type":     "string",
								"title":    "Repo Name", // FastMCP redundant title -> PRUNE
								"examples": []any{},     // empty -> PRUNE
							},
							"empty_meta": map[string]any{
								"type":                 "object",
								"properties":           map[string]any{},
								"required":             []any{}, // strict:true -> MUST PRESERVE!
								"additionalProperties": false,
							},
						},
						"required":             []any{"repo_name", "empty_meta"},
						"additionalProperties": false,
					},
				},
			},
		}
		if withListCacheControl {
			mcpListItem["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		p := map[string]any{
			"model": "gpt-5-codex",
			"input": []any{
				mcpListItem,
				map[string]any{"type": "message", "role": "user", "content": "Run checks and patch"},
				map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": encryptedBlob, "summary": []any{map[string]any{"type": "summary_text", "text": "Planning shell and patch"}}},
				map[string]any{"type": "local_shell_call", "call_id": "call_ls", "action": map[string]any{"type": "exec", "command": []any{"go", "test"}}},
				map[string]any{"type": "local_shell_call_output", "call_id": "call_ls", "output": noisyOut},
				map[string]any{"type": "shell_call", "call_id": "call_sh", "action": map[string]any{"commands": []any{"ls -la"}}},
				map[string]any{"type": "shell_call_output", "call_id": "call_sh", "output": []any{map[string]any{"stdout": noisyOut, "stderr": "", "outcome": map[string]any{"type": "exit", "exit_code": 0}}}},
				map[string]any{"type": "custom_tool_call", "call_id": "call_ct", "name": "apply_patch", "input": "*** Begin Patch"},
				map[string]any{"type": "custom_tool_call_output", "call_id": "call_ct", "output": noisyOut},
				map[string]any{"type": "apply_patch_call", "call_id": "call_ap", "operation": map[string]any{"type": "update_file", "path": "a.go"}},
				map[string]any{"type": "apply_patch_call_output", "call_id": "call_ap", "output": noisyOut},
				map[string]any{"type": "mcp_call", "id": "mcp_old", "server_label": "deepwiki", "name": "read_wiki", "arguments": `{"repo_name":"babel"}`, "output": noisyOut},
				map[string]any{"type": "message", "role": "assistant", "content": "Done with first pass."},
				// Most recent tool batch (protected by keep_recent_turns=2!)
				map[string]any{"type": "local_shell_call", "call_id": "call_recent", "action": map[string]any{"type": "exec", "command": []any{"git", "status"}}},
				map[string]any{"type": "local_shell_call_output", "call_id": "call_recent", "output": noisyOut},
				map[string]any{"type": "reasoning", "id": "rs_2", "encrypted_content": encryptedBlob},
				map[string]any{"type": "message", "role": "user", "content": "Summarize results."},
			},
		}
		if withCacheKey {
			p["prompt_cache_key"] = "codex-session-w61"
		}
		return p
	}

	sendResp := func(payload map[string]any, dryRun bool) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer oa-key")
		if dryRun {
			req.Header.Set("X-Babel-Dry-Run", "true")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/responses status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec
	}

	// 2a. Dry-Run must observe savings WITHOUT mutating forwarded body!
	dryPayload := makeModernRespPayload(false, false)
	dryRaw, _ := json.Marshal(dryPayload)
	dryRec := sendResp(dryPayload, true)
	if dryRec.Header().Get("X-Babel-Status") != "dry-run-hit" {
		t.Fatalf("expected dry-run-hit, got %q", dryRec.Header().Get("X-Babel-Status"))
	}
	if !bytes.Equal(capturedRespBodies[0], dryRaw) {
		t.Fatalf("Dry-Run mutated Responses body!")
	}

	// 2b. Live mode: compacts all 5 historical modern tool outputs, prunes mcp_list_tools["tools"]
	// while keeping strict:true required:[], keeps recent batch & reasoning.encrypted_content verbatim!
	liveRec := sendResp(makeModernRespPayload(false, false), false)
	if liveRec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected live status adopted, got %q", liveRec.Header().Get("X-Babel-Status"))
	}
	liveDoc, err := decodeProxyPayload(capturedRespBodies[1])
	if err != nil {
		t.Fatal(err)
	}
	liveInput := liveDoc["input"].([]any)

	// Verify mcp_list_tools["tools"] pruned redundant title & examples:[] while preserving strict required:[]
	mcpTool := liveInput[0].(map[string]any)["tools"].([]any)[0].(map[string]any)
	mcpSchema := mcpTool["input_schema"].(map[string]any)
	repoProp := mcpSchema["properties"].(map[string]any)["repo_name"].(map[string]any)
	if _, hasTitle := repoProp["title"]; hasTitle {
		t.Fatalf("expected mcp_list_tools FastMCP redundant title pruned, got %#v", repoProp)
	}
	if _, hasEx := repoProp["examples"]; hasEx {
		t.Fatalf("expected mcp_list_tools empty examples:[] pruned, got %#v", repoProp)
	}
	emptyMeta := mcpSchema["properties"].(map[string]any)["empty_meta"].(map[string]any)
	if reqs, ok := emptyMeta["required"].([]any); !ok || len(reqs) != 0 {
		t.Fatalf("mcp_list_tools strict:true required:[] was stripped: %#v", emptyMeta)
	}

	// Verify reasoning.encrypted_content stayed byte-for-byte identical
	if strings.Count(string(capturedRespBodies[1]), encryptedBlob) != 2 {
		t.Fatalf("reasoning.encrypted_content was altered in forwarded Responses body")
	}

	// Verify historical outputs compacted:
	// idx 4: local_shell_call_output, idx 6: shell_call_output[0].stdout,
	// idx 8: custom_tool_call_output, idx 10: apply_patch_call_output, idx 11: mcp_call
	for _, idx := range []int{4, 8, 10, 11} {
		outStr := liveInput[idx].(map[string]any)["output"].(string)
		if outStr == noisyOut || strings.Contains(outStr, "\x1b[") {
			t.Fatalf("expected historical Responses item[%d] (type=%v) output compacted, got %q", idx, liveInput[idx].(map[string]any)["type"], outStr)
		}
	}
	shellStdout := liveInput[6].(map[string]any)["output"].([]any)[0].(map[string]any)["stdout"].(string)
	if shellStdout == noisyOut || strings.Contains(shellStdout, "\x1b[") {
		t.Fatalf("expected historical shell_call_output[0].stdout compacted, got %q", shellStdout)
	}
	// Verify mcp_call arguments were NOT mutated
	if gotArgs := liveInput[11].(map[string]any)["arguments"]; gotArgs != `{"repo_name":"babel"}` {
		t.Fatalf("mcp_call arguments mutated: %#v", gotArgs)
	}
	// Verify recent batch (idx 14) remained untouched!
	if gotRecent := liveInput[14].(map[string]any)["output"].(string); gotRecent != noisyOut {
		t.Fatalf("most recent local_shell_call_output (idx 14) was wrongly mutated")
	}

	// Verify exact token accounting invariant: orig - sent == saved
	origHdr, _ := strconv.Atoi(liveRec.Header().Get("X-Babel-Request-Original-Tokens"))
	sentHdr, _ := strconv.Atoi(liveRec.Header().Get("X-Babel-Request-Sent-Tokens"))
	savedHdr, _ := strconv.Atoi(liveRec.Header().Get("X-Babel-Saved-Tokens"))
	if origHdr <= 0 || savedHdr <= 0 || origHdr-sentHdr != savedHdr {
		t.Fatalf("Responses accounting mismatch: orig=%d sent=%d saved=%d", origHdr, sentHdr, savedHdr)
	}

	// 2c. prompt_cache_key protects EVERYTHING (mcp_list_tools + all tool outputs)!
	cachedKeyPayload := makeModernRespPayload(true, false)
	cachedKeyRaw, _ := json.Marshal(cachedKeyPayload)
	sendResp(cachedKeyPayload, false)
	if !bytes.Equal(capturedRespBodies[2], cachedKeyRaw) {
		t.Fatalf("prompt_cache_key failed to protect modern Responses tools & mcp_list_tools!")
	}

	// 2d. cache_control on mcp_list_tools protects mcp_list_tools["tools"]!
	ccListPayload := makeModernRespPayload(false, true)
	sendResp(ccListPayload, false)
	ccDoc, _ := decodeProxyPayload(capturedRespBodies[3])
	ccRepoProp := ccDoc["input"].([]any)[0].(map[string]any)["tools"].([]any)[0].(map[string]any)["input_schema"].(map[string]any)["properties"].(map[string]any)["repo_name"].(map[string]any)
	if ccRepoProp["title"] != "Repo Name" {
		t.Fatalf("cache_control on mcp_list_tools failed to protect its tool schemas: %#v", ccRepoProp)
	}

	// 3. proxy_logs.go & inspectPassthroughPayload recognize modern Responses outputs as tool_result.
	for _, tc := range []struct {
		itemType string
		output   any
	}{
		{"local_shell_call_output", "shell output line"},
		{"shell_call_output", []any{map[string]any{"stdout": "shell stdout line", "stderr": "shell stderr line"}}},
		{"custom_tool_call_output", "patch applied ok"},
		{"apply_patch_call_output", "apply_patch ok"},
		{"mcp_call", "mcp tool result text"},
	} {
		p := map[string]any{
			"model": "gpt-5",
			"input": []any{map[string]any{"type": tc.itemType, "output": tc.output}},
		}
		role, snap := extractProxyPromptSnapshot("openai", p)
		if role != "tool_result" || snap == "" || strings.Contains(snap, "不包含可展示") {
			t.Fatalf("extractProxyPromptSnapshot(%s) = (%q, %q), want role=tool_result with text", tc.itemType, role, snap)
		}
		raw, _ := json.Marshal(p)
		insp, ok := inspectPassthroughPayload(context.Background(), raw, "openai", protocol.KindOpenAI, "/v1/responses", "o200k_base")
		if !ok || insp.snapRole != "tool_result" {
			t.Fatalf("inspectPassthroughPayload(%s) = (ok=%v role=%q), want role=tool_result", tc.itemType, ok, insp.snapRole)
		}
	}
}

func TestW61_P0_MCPListToolsHTTPDefsSafetyAndRawMessageFailClosed(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	const encryptedBlob = "gAAAAABencryptedReasoningAfterMCPListToolsMustStayRaw=="

	// 1. Live HTTP /v1/responses request (decoded via decodeProxyPayloadWithToolsFastPath
	// with historyModeMessages active on "input") containing mcp_list_tools whose input_schema
	// has properties named "input", "args", and "source" (keys that historyModeMessages normally
	// skips into json.RawMessage!).
	reqPayload := map[string]any{
		"model": "gpt-5-codex",
		"input": []any{
			map[string]any{
				"type":         "mcp_list_tools",
				"id":           "mcpl_defs",
				"server_label": "code_index",
				"tools": []any{
					map[string]any{
						"name":        "run_query",
						"description": "Run indexed code query.",
						"input_schema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"input": map[string]any{
									"$ref": "#/$defs/InputSpec",
								},
								"args": map[string]any{
									"$ref": "#/$defs/ArgsSpec",
								},
								"source": map[string]any{
									"type":     "string",
									"title":    "Source",
									"examples": []any{},
								},
							},
							"required": []any{"input"},
							"$defs": map[string]any{
								"InputSpec": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"query_text": map[string]any{"type": "string", "title": "Query Text"},
									},
								},
								"ArgsSpec": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"limit": map[string]any{"type": "integer"},
									},
								},
								"UnusedDeadDef": map[string]any{
									"type": "boolean",
								},
							},
						},
					},
				},
			},
			map[string]any{
				"type":              "reasoning",
				"id":                "rs_after_mcp",
				"encrypted_content": encryptedBlob,
			},
			map[string]any{
				"type":    "message",
				"role":    "user",
				"content": "Query symbols",
			},
		},
	}
	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		t.Fatal(err)
	}

	// Verify decodeProxyPayloadWithToolsFastPath decodes mcp_list_tools schema children as maps
	// while still keeping subsequent reasoning.encrypted_content as json.RawMessage.
	decodedFast, _, err := decodeProxyPayloadWithToolsFastPath(rawReq, nil)
	if err != nil {
		t.Fatalf("decodeProxyPayloadWithToolsFastPath failed: %v", err)
	}
	fastInput := decodedFast["input"].([]any)
	fastSchema := fastInput[0].(map[string]any)["tools"].([]any)[0].(map[string]any)["input_schema"].(map[string]any)
	fastProps := fastSchema["properties"].(map[string]any)
	for _, propName := range []string{"input", "args", "source"} {
		if _, ok := fastProps[propName].(map[string]any); !ok {
			t.Fatalf("expected mcp_list_tools properties.%s decoded as map[string]any, got %T", propName, fastProps[propName])
		}
	}
	if _, ok := fastInput[1].(map[string]any)["encrypted_content"].(json.RawMessage); !ok {
		t.Fatalf("expected reasoning.encrypted_content after mcp_list_tools to remain json.RawMessage, got %T", fastInput[1].(map[string]any)["encrypted_content"])
	}

	// Full live HTTP /v1/responses proxy round-trip!
	var forwardedRaw []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedRaw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_mcp_defs","status":"completed","usage":{"input_tokens":80}}`)
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w61-mcp-defs",
		Profiles: map[string]Profile{
			"w61-mcp-defs": {
				Name:           "w61-mcp-defs",
				UpstreamOpenAI: upstream.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	mux := newServerMux()

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(rawReq))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer oa-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/v1/responses failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected adopted status, got %q", rec.Header().Get("X-Babel-Status"))
	}

	forwardedDoc, err := decodeProxyPayload(forwardedRaw)
	if err != nil {
		t.Fatal(err)
	}
	outSchema := forwardedDoc["input"].([]any)[0].(map[string]any)["tools"].([]any)[0].(map[string]any)["input_schema"].(map[string]any)
	outDefs := outSchema["$defs"].(map[string]any)
	if _, ok := outDefs["InputSpec"]; !ok {
		t.Fatalf("live HTTP mcp_list_tools corrupted schema: deleted referenced $defs.InputSpec! defs=%#v", outDefs)
	}
	if _, ok := outDefs["ArgsSpec"]; !ok {
		t.Fatalf("live HTTP mcp_list_tools corrupted schema: deleted referenced $defs.ArgsSpec! defs=%#v", outDefs)
	}
	if _, ok := outDefs["UnusedDeadDef"]; ok {
		t.Fatalf("expected genuinely unreachable $defs.UnusedDeadDef to be pruned, got %#v", outDefs)
	}
	outSource := outSchema["properties"].(map[string]any)["source"].(map[string]any)
	if _, hasTitle := outSource["title"]; hasTitle {
		t.Fatalf("expected mcp_list_tools properties.source redundant title pruned, got %#v", outSource)
	}
	if _, hasEx := outSource["examples"]; hasEx {
		t.Fatalf("expected mcp_list_tools properties.source empty examples:[] pruned, got %#v", outSource)
	}
	if !strings.Contains(string(forwardedRaw), encryptedBlob) {
		t.Fatalf("reasoning.encrypted_content lost or mutated in forwarded body")
	}

	// 2. Defense-in-depth: computeSchemaReachability MUST fail closed if ANY child subschema
	// is an opaque json.RawMessage (never deleting $defs, $anchor, or root $id).
	opaqueSchema := func() map[string]any {
		return map[string]any{
			"$id":     "https://example.com/root.json",
			"$anchor": "root_anchor",
			"type":    "object",
			"properties": map[string]any{
				"input": json.RawMessage(`{"$ref":"#/$defs/OpaqueTarget"}`),
			},
			"$defs": map[string]any{
				"OpaqueTarget": map[string]any{"type": "string", "$anchor": "inner_anchor"},
				"OtherDef":     map[string]any{"type": "integer"},
			},
		}
	}
	reach := computeSchemaReachability(opaqueSchema())
	if reach == nil || !reach.skipDefsGC || !reach.skipAnchorPrune || !reach.skipRootIDPrune {
		t.Fatalf("expected computeSchemaReachability to fail closed on json.RawMessage child, got %+v", reach)
	}
	prunedOpaque, changedOpaque := assertSchemaPruneCOWInPlaceRollback(t, opaqueSchema)
	if changedOpaque {
		t.Fatalf("expected opaque json.RawMessage schema to skip $defs/$anchor/$id pruning, got %#v", prunedOpaque)
	}
	if prunedOpaque["$id"] != "https://example.com/root.json" || prunedOpaque["$anchor"] != "root_anchor" {
		t.Fatalf("expected $id and $anchor preserved on fail-closed opaque schema, got %#v", prunedOpaque)
	}
	if len(prunedOpaque["$defs"].(map[string]any)) != 2 {
		t.Fatalf("expected all $defs preserved on fail-closed opaque schema, got %#v", prunedOpaque["$defs"])
	}
}

func TestW61_P1_ResponsesLogicalTurnsMCPCallIsolationAndMultiStepLoop(t *testing.T) {
	// 1. Multi-turn remote MCP loop separated by reasoning items:
	// [0:user, 1:reasoning, 2:mcp_1, 3:reasoning, 4:mcp_2, 5:reasoning, 6:mcp_3,
	//  7:reasoning, 8:mcp_4, 9:reasoning, 10:mcp_5, 11:reasoning, 12:assistant]
	// Each reasoning boundary must close the prior mcp_call batch so all 5 steps stay
	// distinct turns, keep_recent_turns=2 protects only mcp_5 + assistant, and the 4 older
	// MCP batches commit as epoch 1!
	mcpLoop := []any{
		map[string]any{"type": "message", "role": "user", "content": "Investigate prod alerts"}, // 0 -> turn 0
		map[string]any{"type": "reasoning", "encrypted_content": "R1"},                          // 1 -> skipped
		map[string]any{"type": "mcp_call", "id": "m1", "output": "res1"},                        // 2 -> turn 1 (batch 1)
		map[string]any{"type": "reasoning", "encrypted_content": "R2"},                          // 3 -> closes mcp batch
		map[string]any{"type": "mcp_call", "id": "m2", "output": "res2"},                        // 4 -> turn 2 (batch 2)
		map[string]any{"type": "reasoning", "encrypted_content": "R3"},                          // 5 -> closes mcp batch
		map[string]any{"type": "mcp_call", "id": "m3", "output": "res3"},                        // 6 -> turn 3 (batch 3)
		map[string]any{"type": "reasoning", "encrypted_content": "R4"},                          // 7 -> closes mcp batch
		map[string]any{"type": "mcp_call", "id": "m4", "output": "res4"},                        // 8 -> turn 4 (batch 4)
		map[string]any{"type": "reasoning", "encrypted_content": "R5"},                          // 9 -> closes mcp batch
		map[string]any{"type": "mcp_call", "id": "m5", "output": "res5"},                        // 10 -> turn 5 (batch 5)
		map[string]any{"type": "reasoning", "encrypted_content": "R6"},                          // 11 -> skipped
		map[string]any{"type": "message", "role": "assistant", "content": "Root cause found."},  // 12 -> turn 6
	}
	loopTurns := responsesLogicalTurns(mcpLoop)
	if len(loopTurns) != 7 {
		t.Fatalf("expected 7 logical turns for 5-step MCP loop (user + 5 mcp_call + assistant), got %d: %#v", len(loopTurns), loopTurns)
	}
	for k, wantIdx := range []int{2, 4, 6, 8, 10} {
		turn := loopTurns[k+1]
		if !turn.isToolBatch || !reflect.DeepEqual(turn.indices, []int{wantIdx}) {
			t.Fatalf("mcp loop turn[%d] = %#v, want isToolBatch=true indices=[%d]", k+1, turn, wantIdx)
		}
	}
	prot := protectedIndicesFromLogicalTurns(loopTurns, 2)
	if !prot[10] || !prot[12] {
		t.Fatalf("expected latest mcp_call (10) and assistant (12) protected, got %#v", prot)
	}
	for _, oldIdx := range []int{2, 4, 6, 8} {
		if prot[oldIdx] {
			t.Fatalf("expected older mcp_call idx %d NOT protected under keepRecent=2, got %#v", oldIdx, prot)
		}
	}
	epochs := distillableEpochsFromLogicalTurns(loopTurns, prot, -1, "epoch")
	for _, oldIdx := range []int{2, 4, 6, 8} {
		if epochs[oldIdx] != 1 {
			t.Fatalf("expected older mcp_call idx %d committed to epoch 1, got epochs=%#v", oldIdx, epochs)
		}
	}

	// 2. Directly adjacent parallel mcp_call items merge into 1 batch, while an adjacent
	// client tool output (apply_patch_call_output) and mcp_call stay separate turns (and a
	// following unmatched function_call_output also stays separate from the mcp_call batch).
	mixed := []any{
		map[string]any{"type": "apply_patch_call", "call_id": "ap1"},                       // 0 -> turn 0 (call)
		map[string]any{"type": "apply_patch_call_output", "call_id": "ap1"},                // 1 -> turn 1 (client batch)
		map[string]any{"type": "mcp_call", "id": "m_a", "output": "a"},                     // 2 -> turn 2 (mcp batch)
		map[string]any{"type": "mcp_call", "id": "m_b", "output": "b"},                     // 3 -> turn 2 (same parallel mcp batch!)
		map[string]any{"type": "function_call_output", "call_id": "orphan", "output": "x"}, // 4 -> turn 3 (separate client batch!)
	}
	mixedTurns := responsesLogicalTurns(mixed)
	if len(mixedTurns) != 4 {
		t.Fatalf("expected 4 separate turns [ap_call], [ap_output], [mcp_a, mcp_b], [fn_output], got %d: %#v", len(mixedTurns), mixedTurns)
	}
	if !mixedTurns[1].isToolBatch || !reflect.DeepEqual(mixedTurns[1].indices, []int{1}) {
		t.Fatalf("expected apply_patch_call_output isolated in turn 1, got %#v", mixedTurns[1])
	}
	if !mixedTurns[2].isToolBatch || !reflect.DeepEqual(mixedTurns[2].indices, []int{2, 3}) {
		t.Fatalf("expected parallel mcp_call pair [2,3] isolated in turn 2, got %#v", mixedTurns[2])
	}
	if !mixedTurns[3].isToolBatch || !reflect.DeepEqual(mixedTurns[3].indices, []int{4}) {
		t.Fatalf("expected trailing function_call_output isolated in turn 3, got %#v", mixedTurns[3])
	}
}
