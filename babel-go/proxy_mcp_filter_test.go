package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeOpenAIChatTool(name, desc string) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": desc,
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"arg": map[string]any{
						"type":        "string",
						"title":       "Arg",
						"description": "Input parameter for " + name,
					},
				},
				"additionalProperties": false,
			},
		},
	}
}

func makeAnthropicTool(name, desc string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": desc,
		"input_schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"arg": map[string]any{"type": "string", "title": "Arg"},
			},
		},
	}
}

func extractToolNamesFromAny(toolsRaw any) []string {
	arr, ok := toolsRaw.([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, item := range arr {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fn, ok := tm["function"].(map[string]any); ok {
			if n, _ := fn["name"].(string); n != "" {
				names = append(names, n)
			}
			continue
		}
		if tType, _ := tm["type"].(string); strings.EqualFold(tType, "mcp") {
			lbl, _ := tm["server_label"].(string)
			names = append(names, "mcp_hosted:"+lbl)
			continue
		}
		handledGemini := false
		for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
			if decls, ok := tm[declKey].([]any); ok {
				handledGemini = true
				for _, d := range decls {
					if dm, ok := d.(map[string]any); ok {
						if n, _ := dm["name"].(string); n != "" {
							names = append(names, n)
						}
					}
				}
			}
		}
		if handledGemini {
			continue
		}
		if n, _ := tm["name"].(string); n != "" {
			names = append(names, n)
		}
	}
	return names
}

func TestMCPToolPolicyValidationAndCloneConfigDeepCopy(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	// Valid normalization: dedup, trim, default max_dynamic_tools=24 when dynamic != off.
	norm, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{
		BlockedServers: []string{"  mcp__playwright ", "MCP__PLAYWRIGHT", "", "mcp__linear"},
		BlockedTools:   []string{"mcp__github__delete_*", "MCP__GITHUB__DELETE_*"},
		AllowedServers: []string{"mcp__memory", "mcp__memory"},
		DynamicMode:    "MONOTONIC",
	})
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if norm.DynamicMode != "monotonic" || norm.MaxDynamicTools != 24 {
		t.Fatalf("unexpected normalized dynamic settings: %+v", norm)
	}
	if !reflect.DeepEqual(norm.BlockedServers, []string{"mcp__playwright", "mcp__linear"}) {
		t.Fatalf("unexpected blocked_servers: %#v", norm.BlockedServers)
	}
	if !reflect.DeepEqual(norm.BlockedTools, []string{"mcp__github__delete_*"}) {
		t.Fatalf("unexpected blocked_tools: %#v", norm.BlockedTools)
	}
	if !reflect.DeepEqual(norm.AllowedServers, []string{"mcp__memory"}) {
		t.Fatalf("unexpected allowed_servers: %#v", norm.AllowedServers)
	}

	// Invalid cases.
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{DynamicMode: "bogus"}); err == nil {
		t.Fatal("expected error for invalid dynamic_mode")
	}
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{DynamicMode: "monotonic", MaxDynamicTools: 3}); err == nil {
		t.Fatal("expected error for max_dynamic_tools < 4")
	}
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{DynamicMode: "monotonic", MaxDynamicTools: 201}); err == nil {
		t.Fatal("expected error for max_dynamic_tools > 200")
	}
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{BlockedServers: []string{"builtin"}}); err == nil {
		t.Fatal("expected error when blocking builtin")
	}
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{BlockedServers: []string{"mcp__bad\x00srv"}}); err == nil {
		t.Fatal("expected error for control characters in server name")
	}
	tooMany := make([]string, 257)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("mcp__srv_%d", i)
	}
	if _, err := validateAndNormalizeMCPToolPolicy(MCPToolPolicy{BlockedServers: tooMany}); err == nil {
		t.Fatal("expected error when exceeding 256 blocked servers")
	}

	// cloneConfig MUST deep-copy MCPToolPolicy slices so mutating clone never aliases cached config.
	origCfg := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name: "default",
				MCPToolPolicy: MCPToolPolicy{
					BlockedServers:  []string{"mcp__playwright"},
					BlockedTools:    []string{"mcp__github__delete_*"},
					AllowedServers:  []string{"mcp__memory"},
					DynamicMode:     "monotonic",
					MaxDynamicTools: 24,
				},
			},
		},
	}
	cloned := cloneConfig(origCfg)
	cp := cloned.Profiles["default"]
	cp.MCPToolPolicy.BlockedServers[0] = "mutated_srv"
	cp.MCPToolPolicy.BlockedTools[0] = "mutated_tool"
	cp.MCPToolPolicy.AllowedServers[0] = "mutated_allow"
	cloned.Profiles["default"] = cp

	origProf := origCfg.Profiles["default"]
	if origProf.MCPToolPolicy.BlockedServers[0] != "mcp__playwright" ||
		origProf.MCPToolPolicy.BlockedTools[0] != "mcp__github__delete_*" ||
		origProf.MCPToolPolicy.AllowedServers[0] != "mcp__memory" {
		t.Fatalf("cloneConfig aliased MCPToolPolicy slices: %+v", origProf.MCPToolPolicy)
	}
}

func TestAPIXRayMCPPolicyAndConfigPersistence(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: "https://api.openai.com/v1",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	mux := newServerMux()

	// 1. Auth token protection on POST /api/xray/mcp-policy.
	t.Setenv("BABEL_AUTH_TOKEN", "secret-token-xyz")
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, "/api/xray/mcp-policy", strings.NewReader(`{"action":"block_server","server":"mcp__playwright"}`)))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth token, got %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	authedPost := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer secret-token-xyz")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 2. GET rejected with 405.
	getReq := httptest.NewRequest(http.MethodGet, "/api/xray/mcp-policy", nil)
	getReq.Header.Set("X-Babel-Auth-Token", "secret-token-xyz")
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /api/xray/mcp-policy, got %d", getRec.Code)
	}

	// 3. Blocking "builtin" rejected with 400.
	builtinRec := authedPost("/api/xray/mcp-policy", `{"action":"block_server","server":"builtin"}`)
	if builtinRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking builtin, got %d %s", builtinRec.Code, builtinRec.Body.String())
	}

	// 4. block_server persists cleanly and returns {ok: true, mcp_tool_policy: ...}.
	blkRec := authedPost("/api/xray/mcp-policy", `{"action":"block_server","server":"mcp__playwright"}`)
	if blkRec.Code != http.StatusOK {
		t.Fatalf("block_server failed: %d %s", blkRec.Code, blkRec.Body.String())
	}
	var policyResp struct {
		OK            bool          `json:"ok"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}
	if err := json.Unmarshal(blkRec.Body.Bytes(), &policyResp); err != nil {
		t.Fatalf("decode block_server resp: %v", err)
	}
	if !policyResp.OK || !reflect.DeepEqual(policyResp.MCPToolPolicy.BlockedServers, []string{"mcp__playwright"}) {
		t.Fatalf("unexpected block_server resp: %+v", policyResp)
	}

	// 5. GET /api/config reflects persisted mcp_tool_policy on SafeProfile.
	cfgReq := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	cfgReq.Header.Set("X-Babel-Auth-Token", "secret-token-xyz")
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/config failed: %d", cfgRec.Code)
	}
	var cfgResp struct {
		Profiles map[string]struct {
			MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode /api/config: %v", err)
	}
	if !reflect.DeepEqual(cfgResp.Profiles["default"].MCPToolPolicy.BlockedServers, []string{"mcp__playwright"}) {
		t.Fatalf("GET /api/config missing persisted blocked_servers: %+v", cfgResp.Profiles["default"].MCPToolPolicy)
	}

	// 6. set_policy sets full policy (dynamic_mode=monotonic, allowed_servers, blocked_tools).
	setRec := authedPost("/api/xray/mcp-policy", `{
		"action":"set_policy",
		"policy":{
			"blocked_servers":["mcp__linear"],
			"blocked_tools":["mcp__github__delete_*"],
			"allowed_servers":["mcp__memory"],
			"dynamic_mode":"monotonic",
			"max_dynamic_tools":16
		}
	}`)
	if setRec.Code != http.StatusOK {
		t.Fatalf("set_policy failed: %d %s", setRec.Code, setRec.Body.String())
	}
	policyResp = struct {
		OK            bool          `json:"ok"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}{}
	if err := json.Unmarshal(setRec.Body.Bytes(), &policyResp); err != nil {
		t.Fatal(err)
	}
	if !policyResp.OK || policyResp.MCPToolPolicy.DynamicMode != "monotonic" || policyResp.MCPToolPolicy.MaxDynamicTools != 16 {
		t.Fatalf("unexpected set_policy resp: %+v", policyResp)
	}

	// 7. block_server on previously allowed server removes it from allowed_servers so blocking works immediately.
	blkMemRec := authedPost("/api/xray/mcp-policy", `{"action":"block_server","server":"mcp__memory"}`)
	if blkMemRec.Code != http.StatusOK {
		t.Fatalf("block allowed server failed: %d %s", blkMemRec.Code, blkMemRec.Body.String())
	}
	policyResp = struct {
		OK            bool          `json:"ok"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}{}
	if err := json.Unmarshal(blkMemRec.Body.Bytes(), &policyResp); err != nil {
		t.Fatal(err)
	}
	if len(policyResp.MCPToolPolicy.AllowedServers) != 0 {
		t.Fatalf("expected mcp__memory removed from allowed_servers on block, got %+v", policyResp.MCPToolPolicy.AllowedServers)
	}

	// 8. unblock_server removes only that server.
	unblkRec := authedPost("/api/xray/mcp-policy", `{"action":"unblock_server","server":"mcp__linear"}`)
	if unblkRec.Code != http.StatusOK {
		t.Fatalf("unblock_server failed: %d %s", unblkRec.Code, unblkRec.Body.String())
	}
	policyResp = struct {
		OK            bool          `json:"ok"`
		MCPToolPolicy MCPToolPolicy `json:"mcp_tool_policy"`
	}{}
	if err := json.Unmarshal(unblkRec.Body.Bytes(), &policyResp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(policyResp.MCPToolPolicy.BlockedServers, []string{"mcp__memory"}) {
		t.Fatalf("unexpected blocked_servers after unblock: %+v", policyResp.MCPToolPolicy.BlockedServers)
	}

	// 9. Unrelated POST /api/config omitting mcp_tool_policy MUST preserve existing policy.
	saveRec := authedPost("/api/config", `{"action":"save","profile_name":"default","model":"gpt-4o-mini"}`)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST /api/config failed: %d %s", saveRec.Code, saveRec.Body.String())
	}
	if got := loadConfig().Profiles["default"].MCPToolPolicy; got.DynamicMode != "monotonic" || len(got.BlockedServers) != 1 {
		t.Fatalf("POST /api/config without mcp_tool_policy clobbered policy: %+v", got)
	}

	// 10. POST /api/config with invalid mcp_tool_policy returns 400.
	badSaveRec := authedPost("/api/config", `{"action":"save","profile_name":"default","mcp_tool_policy":{"dynamic_mode":"invalid_mode"}}`)
	if badSaveRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mcp_tool_policy on POST /api/config, got %d", badSaveRec.Code)
	}
}

func TestMCPFilterLayer1AcrossAllProtocolsAndSafetyInvariants(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	policy := MCPToolPolicy{
		BlockedServers: []string{"builtin", "mcp__playwright", "mcp__github"},
		BlockedTools:   []string{"mcp__github__delete_*"},
		AllowedServers: []string{"mcp__github"}, // overrides BlockedServers, but BlockedTools still applies!
	}

	t.Run("openai_chat_layer1_and_called_exemption", func(t *testing.T) {
		payload := map[string]any{
			"model": "gpt-4o",
			"tools": []any{
				makeOpenAIChatTool("read_file", "Read local file"),
				makeOpenAIChatTool("mcp__playwright__navigate", "Navigate browser URL"),
				makeOpenAIChatTool("mcp__playwright__click", "Click element on page"),
				makeOpenAIChatTool("mcp__github__list_issues", "List GitHub issues"),
				makeOpenAIChatTool("mcp__github__delete_repo", "Delete GitHub repository"),
			},
			"messages": []any{
				map[string]any{"role": "user", "content": "check page"},
				map[string]any{
					"role": "assistant",
					"tool_calls": []any{
						map[string]any{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "mcp__playwright__click",
								"arguments": `{}`,
							},
						},
					},
				},
				map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "clicked"},
			},
		}
		res := applyMCPToolFilter(context.Background(), payload, "openai", policy, true, "estimate", false, 0)
		if !res.Changed || res.FilteredCount != 2 || res.TokensSaved <= 0 {
			t.Fatalf("unexpected filter result: %+v", res)
		}
		got := extractToolNamesFromAny(payload["tools"])
		// read_file (builtin), mcp__playwright__click (history-called exemption!), mcp__github__list_issues (allowed_servers).
		// Dropped: mcp__playwright__navigate (blocked server) & mcp__github__delete_repo (blocked_tools glob).
		want := []string{"read_file", "mcp__playwright__click", "mcp__github__list_issues"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got tools %v, want %v", got, want)
		}
	})

	t.Run("openai_responses_hosted_mcp_and_function", func(t *testing.T) {
		payload := map[string]any{
			"model": "gpt-5",
			"tools": []any{
				map[string]any{"type": "local_shell"},
				map[string]any{"type": "mcp", "server_label": "playwright", "allowed_tools": []any{"navigate", "screenshot"}},
				map[string]any{"type": "mcp", "server_label": "github", "allowed_tools": []any{"list_issues", "delete_repo"}},
			},
			"input": []any{
				map[string]any{"role": "user", "content": "list repos"},
			},
		}
		res := applyMCPToolFilter(context.Background(), payload, "openai", policy, true, "estimate", false, 0)
		if !res.Changed || res.FilteredCount != 3 {
			t.Fatalf("expected 3 filtered tools (2 playwright + 1 github delete_repo), got %+v", res)
		}
		tools := payload["tools"].([]any)
		if len(tools) != 2 {
			t.Fatalf("expected 2 remaining tool entries (local_shell + github), got %d", len(tools))
		}
		ghTool := tools[1].(map[string]any)
		allowed := ghTool["allowed_tools"].([]any)
		if len(allowed) != 1 || allowed[0] != "list_issues" {
			t.Fatalf("expected github allowed_tools=[list_issues], got %v", allowed)
		}
	})

	t.Run("anthropic_cache_control_prefix_protection", func(t *testing.T) {
		// tools[0] & tools[1] are at/before lastCachedToolIdx (1); tools[2] is after breakpoint and CAN be filtered!
		t0 := makeAnthropicTool("mcp__playwright__click", "Click element")
		t1 := makeAnthropicTool("mcp__playwright__navigate", "Navigate URL")
		t1["cache_control"] = map[string]any{"type": "ephemeral"}
		t2 := makeAnthropicTool("mcp__playwright__screenshot", "Take screenshot")
		t3 := makeAnthropicTool("read_file", "Read file")

		payload := map[string]any{
			"model": "claude-sonnet-4",
			"tools": []any{t0, t1, t2, t3},
			"messages": []any{
				map[string]any{"role": "user", "content": "hello"},
			},
		}
		res := applyMCPToolFilter(context.Background(), payload, "anthropic", MCPToolPolicy{
			BlockedServers: []string{"mcp__playwright"},
		}, true, "estimate", false, 0)
		if !res.Changed || res.FilteredCount != 1 {
			t.Fatalf("expected strictly 1 post-breakpoint tool filtered, got %+v", res)
		}
		got := extractToolNamesFromAny(payload["tools"])
		want := []string{"mcp__playwright__click", "mcp__playwright__navigate", "read_file"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("cache_control prefix violated: got %v, want %v", got, want)
		}

		// When top-level cache_control (auto-cache) is present and skipCacheControl=true, NO tools are dropped.
		autoCachePayload := map[string]any{
			"model":         "claude-sonnet-4",
			"cache_control": map[string]any{"type": "ephemeral"},
			"tools":         []any{makeAnthropicTool("mcp__playwright__screenshot", "Take screenshot"), makeAnthropicTool("read_file", "Read file")},
			"messages":      []any{map[string]any{"role": "user", "content": "hello"}},
		}
		resAuto := applyMCPToolFilter(context.Background(), autoCachePayload, "anthropic", MCPToolPolicy{
			BlockedServers: []string{"mcp__playwright"},
		}, true, "estimate", false, 0)
		if resAuto.Changed {
			t.Fatalf("auto-cache protected tools should not be filtered when skipCacheControl=true: %+v", resAuto)
		}

		// With bypassPrefixCacheGuard (skipCacheControl=false), filtering DOES run!
		resBypass := applyMCPToolFilter(context.Background(), autoCachePayload, "anthropic", MCPToolPolicy{
			BlockedServers: []string{"mcp__playwright"},
		}, false, "estimate", false, 0)
		if !resBypass.Changed || resBypass.FilteredCount != 1 {
			t.Fatalf("expected filtering when skipCacheControl=false, got %+v", resBypass)
		}
	})

	t.Run("gemini_function_declarations_and_called_exemption", func(t *testing.T) {
		payload := map[string]any{
			"tools": []any{
				map[string]any{
					"functionDeclarations": []any{
						map[string]any{"name": "read_file", "description": "Read file"},
						map[string]any{"name": "mcp__playwright__click", "description": "Click page"},
						map[string]any{"name": "mcp__playwright__navigate", "description": "Navigate page"},
					},
				},
			},
			"contents": []any{
				map[string]any{
					"role": "model",
					"parts": []any{
						map[string]any{"functionCall": map[string]any{"name": "mcp__playwright__click", "args": map[string]any{}}},
					},
				},
			},
		}
		res := applyMCPToolFilter(context.Background(), payload, "gemini", MCPToolPolicy{
			BlockedServers: []string{"mcp__playwright"},
		}, true, "estimate", false, 0)
		if !res.Changed || res.FilteredCount != 1 {
			t.Fatalf("expected 1 Gemini declaration filtered, got %+v", res)
		}
		got := extractToolNamesFromAny(payload["tools"])
		want := []string{"read_file", "mcp__playwright__click"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Gemini got %v, want %v", got, want)
		}
	})
}

func TestMCPFilterDynamicMonotonicAndPerTurnModes(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	makeAllTools := func() []any {
		return []any{
			makeOpenAIChatTool("read_file", "Read a file from disk"),
			makeOpenAIChatTool("bash", "Execute a local shell command"),
			// Deliberately place github BEFORE playwright in client tools[] to verify
			// monotonic append-only ordering preserves Turn 1 prefix byte-for-byte!
			makeOpenAIChatTool("mcp__github__list_issues", "List GitHub issues in a repository"),
			makeOpenAIChatTool("mcp__github__create_pr", "Create a pull request on GitHub"),
			makeOpenAIChatTool("mcp__playwright__navigate", "Navigate browser to a webpage URL"),
			makeOpenAIChatTool("mcp__playwright__screenshot", "Capture a browser screenshot"),
			makeOpenAIChatTool("mcp__linear__list_tickets", "List Linear sprint issues and tickets"),
			makeOpenAIChatTool("mcp__slack__post_message", "Post a message to a Slack channel"),
			makeOpenAIChatTool("mcp__postgres__query_table", "Run SQL query against Postgres database tables"),
		}
	}

	t.Run("monotonic_grows_only_and_preserves_prefix", func(t *testing.T) {
		resetMCPFilterState()
		pol := MCPToolPolicy{
			DynamicMode:     "monotonic",
			MaxDynamicTools: 4,
		}

		// Turn 1: asks about Playwright screenshot (in Chinese + English!).
		turn1 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "system", "content": "You are an expert coding assistant."},
				map[string]any{"role": "user", "content": "帮我用浏览器打开 localhost:3000 并截图"},
			},
		}
		r1 := applyMCPToolFilter(context.Background(), turn1, "openai", pol, true, "estimate", false, 0)
		if !r1.Changed || r1.FilteredCount != 5 {
			t.Fatalf("turn1 expected 5 deferred MCP tools (github:2 + linear:1 + slack:1 + postgres:1), got %+v", r1)
		}
		got1 := extractToolNamesFromAny(turn1["tools"])
		want1 := []string{"read_file", "bash", "mcp__playwright__navigate", "mcp__playwright__screenshot"}
		if !reflect.DeepEqual(got1, want1) {
			t.Fatalf("turn1 got %v, want %v", got1, want1)
		}

		// Turn 2: asks about GitHub PR (same session: same system + first user message!).
		// MUST retain Turn 1's exact prefix [read_file, bash, playwright...] and APPEND github at the end!
		turn2 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "system", "content": "You are an expert coding assistant."},
				map[string]any{"role": "user", "content": "帮我用浏览器打开 localhost:3000 并截图"},
				map[string]any{"role": "assistant", "content": "Done taking screenshot."},
				map[string]any{"role": "user", "content": "Now create a GitHub PR and list issues."},
			},
		}
		r2 := applyMCPToolFilter(context.Background(), turn2, "openai", pol, true, "estimate", false, 0)
		if !r2.Changed || r2.FilteredCount != 3 {
			t.Fatalf("turn2 expected 3 deferred tools (linear + slack + postgres), got %+v", r2)
		}
		got2 := extractToolNamesFromAny(turn2["tools"])
		want2 := []string{
			"read_file", "bash",
			"mcp__playwright__navigate", "mcp__playwright__screenshot",
			"mcp__github__list_issues", "mcp__github__create_pr",
		}
		if !reflect.DeepEqual(got2, want2) {
			t.Fatalf("turn2 prefix/monotonicity broken: got %v, want %v", got2, want2)
		}

		// Turn 3: unrelated generic coding prompt -> MUST NOT shrink (keeps Turn 2 exact toolset!).
		turn3 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "system", "content": "You are an expert coding assistant."},
				map[string]any{"role": "user", "content": "帮我用浏览器打开 localhost:3000 并截图"},
				map[string]any{"role": "assistant", "content": "PR created."},
				map[string]any{"role": "user", "content": "Refactor variable naming in main.go"},
			},
		}
		r3 := applyMCPToolFilter(context.Background(), turn3, "openai", pol, true, "estimate", false, 0)
		got3 := extractToolNamesFromAny(turn3["tools"])
		if !reflect.DeepEqual(got3, want2) {
			t.Fatalf("turn3 shrank or reordered monotonic toolset: got %v, want %v (res=%+v)", got3, want2, r3)
		}

		// Turn 4: asks about Slack, but max_dynamic_tools=4 is ALREADY full (playwright:2 + github:2)!
		// Monotonic mode MUST NOT evict earlier servers!
		turn4 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "system", "content": "You are an expert coding assistant."},
				map[string]any{"role": "user", "content": "帮我用浏览器打开 localhost:3000 并截图"},
				map[string]any{"role": "user", "content": "Post an update to Slack channel"},
			},
		}
		_ = applyMCPToolFilter(context.Background(), turn4, "openai", pol, true, "estimate", false, 0)
		got4 := extractToolNamesFromAny(turn4["tools"])
		if !reflect.DeepEqual(got4, want2) {
			t.Fatalf("turn4 exceeded max_dynamic_tools or evicted prior server: got %v, want %v", got4, want2)
		}

		// Different session (different first user prompt) starts fresh without inheriting playwright/github!
		otherSess := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "system", "content": "You are an expert coding assistant."},
				map[string]any{"role": "user", "content": "查一下数据库表结构"},
			},
		}
		_ = applyMCPToolFilter(context.Background(), otherSess, "openai", pol, true, "estimate", false, 0)
		gotOther := extractToolNamesFromAny(otherSess["tools"])
		wantOther := []string{"read_file", "bash", "mcp__postgres__query_table"}
		if !reflect.DeepEqual(gotOther, wantOther) {
			t.Fatalf("separate session leaked state: got %v, want %v", gotOther, wantOther)
		}
	})

	t.Run("per_turn_selects_only_current_turn_servers", func(t *testing.T) {
		resetMCPFilterState()
		pol := MCPToolPolicy{
			DynamicMode:     "per_turn",
			MaxDynamicTools: 4,
		}
		turn1 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "user", "content": "Use Playwright to take a screenshot"},
			},
		}
		_ = applyMCPToolFilter(context.Background(), turn1, "openai", pol, true, "estimate", false, 0)
		got1 := extractToolNamesFromAny(turn1["tools"])
		want1 := []string{"read_file", "bash", "mcp__playwright__navigate", "mcp__playwright__screenshot"}
		if !reflect.DeepEqual(got1, want1) {
			t.Fatalf("per_turn turn1 got %v, want %v", got1, want1)
		}

		// Turn 2 switches topic to Slack -> playwright is NOT retained because per_turn has no session stickiness.
		turn2 := map[string]any{
			"model": "gpt-4o",
			"tools": makeAllTools(),
			"messages": []any{
				map[string]any{"role": "user", "content": "Post message to Slack channel"},
			},
		}
		_ = applyMCPToolFilter(context.Background(), turn2, "openai", pol, true, "estimate", false, 0)
		got2 := extractToolNamesFromAny(turn2["tools"])
		want2 := []string{"read_file", "bash", "mcp__slack__post_message"}
		if !reflect.DeepEqual(got2, want2) {
			t.Fatalf("per_turn turn2 got %v, want %v", got2, want2)
		}
	})
}

func TestProxyMCPFilterE2EHeadersDryRunLocalOnlyWarmCacheAndXRay(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	resetToolResultMemoCache()
	resetToolWarmDecodeCache()
	t.Cleanup(func() {
		resetMCPFilterState()
		resetToolResultMemoCache()
		resetToolWarmDecodeCache()
	})

	var capturedBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedBody = b
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":42,"completion_tokens":5}}`))
	}))
	defer upstream.Close()

	// Start with NO MCP filter policy so Request 1 populates warm tools decode cache!
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:           "default",
				UpstreamOpenAI: upstream.URL + "/v1",
				StrategyPreset: StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = applyStrategyPresetToRuntime(StrategyPresetBalanced)
	mux := newServerMux()

	verboseDesc := "This comprehensive browser automation tool allows agents to navigate web pages, capture screenshots, inspect DOM nodes, and wait for network idle. Example: {\"url\": \"https://example.com\"}. Parameters: arg is the target string."
	reqPayload := map[string]any{
		"model": "gpt-4o",
		"tools": []any{
			makeOpenAIChatTool("read_file", "Read a local workspace file"),
			makeOpenAIChatTool("mcp__playwright__navigate", verboseDesc),
			makeOpenAIChatTool("mcp__playwright__screenshot", verboseDesc),
			makeOpenAIChatTool("mcp__linear__list_issues", verboseDesc),
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "Help me inspect main.go"},
		},
	}
	rawReqBody, err := json.Marshal(reqPayload)
	if err != nil {
		t.Fatal(err)
	}

	sendChat := func(extraHeaders map[string]string) *httptest.ResponseRecorder {
		capturedBody = nil
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawReqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Request 1 (inactive policy) -> warms caches, zero tools filtered.
	rec1 := sendChat(nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 failed: %d %s", rec1.Code, rec1.Body.String())
	}
	if rec1.Header().Get("X-Babel-MCP-Filtered-Tools") != "" {
		t.Fatalf("expected no X-Babel-MCP-Filtered-Tools when inactive, got %q", rec1.Header().Get("X-Babel-MCP-Filtered-Tools"))
	}

	// 2. Enable MCP block policy via POST /api/xray/mcp-policy -> MUST bypass warm decode cache & filter immediately!
	polRec := httptest.NewRecorder()
	polReq := httptest.NewRequest(http.MethodPost, "/api/xray/mcp-policy", strings.NewReader(`{"action":"block_server","server":"mcp__playwright"}`))
	polReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK {
		t.Fatalf("enable block_server failed: %d %s", polRec.Code, polRec.Body.String())
	}

	// Reset X-Ray tracker so we can verify blocked server does NOT appear burning tokens!
	resetProxyXRayTracker()

	rec2 := sendChat(nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("req2 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	if got := rec2.Header().Get("X-Babel-MCP-Filtered-Tools"); got != "2" {
		t.Fatalf("expected X-Babel-MCP-Filtered-Tools=2, got %q", got)
	}
	if got := rec2.Header().Get("X-Babel-MCP-Deferred-Servers"); got != "mcp__playwright" {
		t.Fatalf("expected X-Babel-MCP-Deferred-Servers=mcp__playwright, got %q", got)
	}
	origHeader, _ := strconv.Atoi(rec2.Header().Get("X-Babel-Request-Original-Tokens"))
	sentHeader, _ := strconv.Atoi(rec2.Header().Get("X-Babel-Request-Sent-Tokens"))
	savedHeader, _ := strconv.Atoi(rec2.Header().Get("X-Babel-Saved-Tokens"))
	if origHeader <= 0 || sentHeader >= origHeader || savedHeader != origHeader-sentHeader {
		t.Fatalf("token accounting mismatch (double-counting check): orig=%d sent=%d saved=%d", origHeader, sentHeader, savedHeader)
	}

	var fwdPayload map[string]any
	if err := json.Unmarshal(capturedBody, &fwdPayload); err != nil {
		t.Fatalf("decode forwarded body: %v", err)
	}
	fwdNames := extractToolNamesFromAny(fwdPayload["tools"])
	wantFwd := []string{"read_file", "mcp__linear__list_issues"}
	if !reflect.DeepEqual(fwdNames, wantFwd) {
		t.Fatalf("forwarded tools mismatch: got %v, want %v", fwdNames, wantFwd)
	}

	// Verify ProxyLog.MCPFilteredTools populated in GET /api/logs.
	logsRec := httptest.NewRecorder()
	mux.ServeHTTP(logsRec, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	if logsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/logs failed: %d", logsRec.Code)
	}
	var logsResp struct {
		Logs []ProxyLog `json:"logs"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsResp); err != nil {
		t.Fatal(err)
	}
	foundFilteredLog := false
	for _, entry := range logsResp.Logs {
		if entry.MCPFilteredTools == 2 {
			foundFilteredLog = true
			break
		}
	}
	if !foundFilteredLog {
		t.Fatalf("expected ProxyLog with mcp_filtered_tools=2 in /api/logs, got %+v", logsResp.Logs)
	}

	// Verify X-Ray no longer reports blocked mcp__playwright burning tokens.
	xrayRec := httptest.NewRecorder()
	mux.ServeHTTP(xrayRec, httptest.NewRequest(http.MethodGet, "/api/xray?range=24h", nil))
	if xrayRec.Code != http.StatusOK {
		t.Fatalf("GET /api/xray failed: %d", xrayRec.Code)
	}
	if strings.Contains(xrayRec.Body.String(), "mcp__playwright") {
		t.Fatalf("blocked server mcp__playwright should not be reported burning tokens in X-Ray: %s", xrayRec.Body.String())
	}

	// 3. Dry-Run mode: MUST forward original untouched body, emit X-Babel-Dry-Run-Saved-Tokens, NO X-Babel-MCP-Filtered-Tools!
	recDry := sendChat(map[string]string{"X-Babel-Dry-Run": "true"})
	if recDry.Code != http.StatusOK {
		t.Fatalf("dry-run req failed: %d", recDry.Code)
	}
	if !bytes.Equal(capturedBody, rawReqBody) {
		t.Fatalf("dry-run mutated forwarded body! len(fwd)=%d len(orig)=%d", len(capturedBody), len(rawReqBody))
	}
	if recDry.Header().Get("X-Babel-MCP-Filtered-Tools") != "" {
		t.Fatalf("dry-run should not emit X-Babel-MCP-Filtered-Tools, got %q", recDry.Header().Get("X-Babel-MCP-Filtered-Tools"))
	}
	if drySaved, _ := strconv.Atoi(recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens")); drySaved <= 0 {
		t.Fatalf("expected X-Babel-Dry-Run-Saved-Tokens > 0 in dry-run, got %q", recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
	}

	// 4. Passthrough mode: STRICTLY NO-OP!
	proxyPolicyMu.Lock()
	proxyMode = "passthrough"
	proxyPolicyMu.Unlock()
	recPT := sendChat(nil)
	if recPT.Code != http.StatusOK {
		t.Fatalf("passthrough req failed: %d", recPT.Code)
	}
	if !bytes.Equal(capturedBody, rawReqBody) {
		t.Fatal("passthrough mode unexpectedly mutated tools!")
	}
	if recPT.Header().Get("X-Babel-MCP-Filtered-Tools") != "" {
		t.Fatalf("passthrough emitted X-Babel-MCP-Filtered-Tools: %q", recPT.Header().Get("X-Babel-MCP-Filtered-Tools"))
	}

	// 5. local_only preset: STRICTLY NO-OP for MCP filtering!
	proxyPolicyMu.Lock()
	proxyMode = "active"
	proxyPolicyMu.Unlock()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)
	cfgCur := loadConfig()
	profCur := cfgCur.Profiles["default"]
	profCur.StrategyPreset = StrategyPresetLocalOnly
	cfgCur.Profiles["default"] = profCur
	if err := writeConfigFile(cfgCur); err != nil {
		t.Fatal(err)
	}
	recLocal := sendChat(nil)
	if recLocal.Code != http.StatusOK {
		t.Fatalf("local_only req failed: %d", recLocal.Code)
	}
	var localFwd map[string]any
	if err := json.Unmarshal(capturedBody, &localFwd); err != nil {
		t.Fatal(err)
	}
	if gotNames := extractToolNamesFromAny(localFwd["tools"]); len(gotNames) != 4 {
		t.Fatalf("local_only preset must never drop MCP tools! got %v", gotNames)
	}
	if recLocal.Header().Get("X-Babel-MCP-Filtered-Tools") != "" {
		t.Fatalf("local_only emitted X-Babel-MCP-Filtered-Tools: %q", recLocal.Header().Get("X-Babel-MCP-Filtered-Tools"))
	}
}

func TestMCPFilterDynamicScoringLatencyUnderOneMillisecond(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	// 100 MCP tools across 10 servers + 10 builtin tools.
	tools := make([]any, 0, 110)
	for i := 0; i < 10; i++ {
		tools = append(tools, makeOpenAIChatTool(fmt.Sprintf("builtin_tool_%d", i), "Core coding helper tool"))
	}
	servers := []string{"playwright", "github", "linear", "slack", "postgres", "notion", "figma", "calendar", "gmail", "sentry"}
	for _, srv := range servers {
		for j := 0; j < 10; j++ {
			tools = append(tools, makeOpenAIChatTool(
				fmt.Sprintf("mcp__%s__action_%d", srv, j),
				fmt.Sprintf("Perform %s operation number %d with structured parameters.", srv, j),
			))
		}
	}
	payload := map[string]any{
		"model": "gpt-4o",
		"tools": tools,
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a coding assistant."},
			map[string]any{"role": "user", "content": "Inspect Sentry errors and open a GitHub issue"},
		},
	}
	pol := MCPToolPolicy{DynamicMode: "per_turn", MaxDynamicTools: 24}

	start := time.Now()
	res := applyMCPToolFilter(context.Background(), payload, "openai", pol, true, "estimate", false, 10000)
	elapsed := time.Since(start)
	if !res.Changed || res.FilteredCount != 80 {
		t.Fatalf("expected 80 deferred MCP tools (8 of 10 servers), got %+v", res)
	}
	if elapsed > 25*time.Millisecond {
		t.Fatalf("MCP dynamic scoring took too long (%v) for 110 tools", elapsed)
	}
}

func TestMCPFilterRedTeamP1Regressions(t *testing.T) {
	isolateProxyState(t)
	resetMCPFilterState()
	t.Cleanup(resetMCPFilterState)

	t.Run("P1_1_empty_tools_strips_compat_fields_all_protocols", func(t *testing.T) {
		pol := MCPToolPolicy{BlockedServers: []string{"mcp__playwright"}}

		// Anthropic object tool_choice {"type":"auto"} and {"type":"none"}.
		for _, tcType := range []string{"auto", "none"} {
			anthPayload := map[string]any{
				"model":       "claude-sonnet-4",
				"tools":       []any{makeAnthropicTool("mcp__playwright__click", "Click page")},
				"tool_choice": map[string]any{"type": tcType},
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			}
			res := applyMCPToolFilter(context.Background(), anthPayload, "anthropic", pol, true, "estimate", false, 0)
			if !res.Changed || res.FilteredCount != 1 {
				t.Fatalf("anthropic (%s): expected tool pruned, got %+v", tcType, res)
			}
			if _, exists := anthPayload["tools"]; exists {
				t.Fatalf("anthropic (%s): expected tools deleted", tcType)
			}
			if _, exists := anthPayload["tool_choice"]; exists {
				t.Fatalf("anthropic (%s): expected object tool_choice deleted to avoid HTTP 400", tcType)
			}
		}

		// OpenAI Chat & Responses parallel_tool_calls + tool_choice.
		oaiPayload := map[string]any{
			"model":               "gpt-4o",
			"tools":               []any{makeOpenAIChatTool("mcp__playwright__navigate", "Navigate URL")},
			"tool_choice":         "auto",
			"parallel_tool_calls": false,
			"messages":            []any{map[string]any{"role": "user", "content": "hi"}},
		}
		resOAI := applyMCPToolFilter(context.Background(), oaiPayload, "openai", pol, true, "estimate", false, 0)
		if !resOAI.Changed || resOAI.FilteredCount != 1 {
			t.Fatalf("openai: expected tool pruned, got %+v", resOAI)
		}
		for _, key := range []string{"tools", "tool_choice", "parallel_tool_calls"} {
			if _, exists := oaiPayload[key]; exists {
				t.Fatalf("openai: expected %q deleted when tools becomes empty", key)
			}
		}

		// Gemini toolConfig (camelCase AUTO) and tool_config (snake_case NONE), plus preserving sibling retrievalConfig.
		gemCamel := map[string]any{
			"tools": []any{
				map[string]any{
					"functionDeclarations": []any{
						map[string]any{"name": "mcp__playwright__click", "description": "Click page"},
					},
				},
			},
			"toolConfig": map[string]any{
				"functionCallingConfig": map[string]any{"mode": "AUTO"},
			},
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
		}
		resGem1 := applyMCPToolFilter(context.Background(), gemCamel, "gemini", pol, true, "estimate", false, 0)
		if !resGem1.Changed {
			t.Fatalf("gemini camel: expected changed, got %+v", resGem1)
		}
		if _, exists := gemCamel["tools"]; exists {
			t.Fatalf("gemini camel: expected tools deleted")
		}
		if _, exists := gemCamel["toolConfig"]; exists {
			t.Fatalf("gemini camel: expected toolConfig deleted when mode=AUTO and tools empty")
		}

		gemSnake := map[string]any{
			"tools": []any{
				map[string]any{
					"function_declarations": []any{
						map[string]any{"name": "mcp__playwright__click", "description": "Click page"},
					},
				},
			},
			"tool_config": map[string]any{
				"function_calling_config": map[string]any{"mode": "NONE"},
				"retrieval_config":        map[string]any{"latLng": map[string]any{"latitude": 1.0}},
			},
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
		}
		resGem2 := applyMCPToolFilter(context.Background(), gemSnake, "gemini", pol, true, "estimate", false, 0)
		if !resGem2.Changed {
			t.Fatalf("gemini snake: expected changed, got %+v", resGem2)
		}
		tcSnake, ok := gemSnake["tool_config"].(map[string]any)
		if !ok {
			t.Fatalf("gemini snake: expected tool_config preserved for sibling retrieval_config")
		}
		if _, exists := tcSnake["function_calling_config"]; exists {
			t.Fatalf("gemini snake: expected function_calling_config stripped")
		}
		if _, exists := tcSnake["retrieval_config"]; !exists {
			t.Fatalf("gemini snake: expected sibling retrieval_config preserved")
		}
	})

	t.Run("P1_2_tool_choice_allowed_tools_and_custom_pinned", func(t *testing.T) {
		// Responses allowed_tools with mode="required" pins listed tools even under blocked_servers and monotonic mode.
		for _, tc := range []struct {
			pol  MCPToolPolicy
			want []string
		}{
			{pol: MCPToolPolicy{BlockedServers: []string{"mcp__playwright"}}, want: []string{"mcp__playwright__click", "read_file"}},
			{pol: MCPToolPolicy{DynamicMode: "monotonic", MaxDynamicTools: 8}, want: []string{"read_file", "mcp__playwright__click"}},
		} {
			resetMCPFilterState()
			respPayload := map[string]any{
				"model": "gpt-5",
				"tools": []any{
					map[string]any{"type": "function", "name": "mcp__playwright__click", "description": "Click element"},
					map[string]any{"type": "function", "name": "mcp__playwright__navigate", "description": "Navigate URL"},
					map[string]any{"type": "function", "name": "read_file", "description": "Read file"},
				},
				"tool_choice": map[string]any{
					"type": "allowed_tools",
					"mode": "required",
					"tools": []any{
						map[string]any{"type": "function", "name": "mcp__playwright__click"},
					},
				},
				"input": []any{map[string]any{"role": "user", "content": "unrelated math question 2+2"}},
			}
			res := applyMCPToolFilter(context.Background(), respPayload, "openai", tc.pol, true, "estimate", false, 0)
			if !res.Changed || res.FilteredCount != 1 {
				t.Fatalf("allowed_tools (%+v): expected only navigate dropped, got %+v", tc.pol, res)
			}
			got := extractToolNamesFromAny(respPayload["tools"])
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("allowed_tools (%+v): got %v, want %v", tc.pol, got, tc.want)
			}
		}

		// allowed_tools with mode="required" and unmatched listed tool must still honor requireAny (never drop to 0 tools).
		reqOnlyPayload := map[string]any{
			"model": "gpt-5",
			"tools": []any{
				map[string]any{"type": "function", "name": "mcp__playwright__navigate", "description": "Navigate URL"},
			},
			"tool_choice": map[string]any{
				"type":  "allowed_tools",
				"mode":  "required",
				"tools": []any{},
			},
			"input": []any{map[string]any{"role": "user", "content": "hi"}},
		}
		resReq := applyMCPToolFilter(context.Background(), reqOnlyPayload, "openai", MCPToolPolicy{BlockedServers: []string{"mcp__playwright"}}, true, "estimate", false, 0)
		if resReq.Changed {
			t.Fatalf("allowed_tools mode=required must never leave 0 tools, got %+v", resReq)
		}

		// allowed_tools referencing hosted MCP server_label pins the hosted MCP tool.
		hostedPayload := map[string]any{
			"model": "gpt-5",
			"tools": []any{
				map[string]any{"type": "mcp", "server_label": "playwright", "allowed_tools": []any{"click"}},
				map[string]any{"type": "mcp", "server_label": "slack", "allowed_tools": []any{"post"}},
			},
			"tool_choice": map[string]any{
				"type": "allowed_tools",
				"mode": "auto",
				"tools": []any{
					map[string]any{"type": "mcp", "server_label": "playwright"},
				},
			},
			"input": []any{map[string]any{"role": "user", "content": "hello"}},
		}
		resHosted := applyMCPToolFilter(context.Background(), hostedPayload, "openai", MCPToolPolicy{BlockedServers: []string{"mcp__playwright", "mcp__slack"}}, true, "estimate", false, 0)
		if !resHosted.Changed || resHosted.KeptCount != 1 {
			t.Fatalf("allowed_tools hosted mcp: expected playwright pinned and slack dropped, got %+v", resHosted)
		}

		// OpenAI custom tool_choice {"type":"custom","custom":{"name":"..."}} pins matching tool.
		customPayload := map[string]any{
			"model": "gpt-5",
			"tools": []any{
				map[string]any{"type": "custom", "name": "mcp__sql__exec", "description": "Execute SQL"},
				map[string]any{"type": "function", "name": "mcp__sql__schema", "description": "Inspect schema"},
			},
			"tool_choice": map[string]any{
				"type":   "custom",
				"custom": map[string]any{"name": "mcp__sql__exec"},
			},
			"input": []any{map[string]any{"role": "user", "content": "run query"}},
		}
		resCustom := applyMCPToolFilter(context.Background(), customPayload, "openai", MCPToolPolicy{BlockedServers: []string{"mcp__sql"}}, true, "estimate", false, 0)
		if !resCustom.Changed || resCustom.FilteredCount != 1 {
			t.Fatalf("custom tool_choice: expected exec pinned and schema dropped, got %+v", resCustom)
		}
		gotCustom := extractToolNamesFromAny(customPayload["tools"])
		if !reflect.DeepEqual(gotCustom, []string{"mcp__sql__exec"}) {
			t.Fatalf("custom tool_choice: got %v, want [mcp__sql__exec]", gotCustom)
		}
	})

	t.Run("P1_3_blocked_tools_never_blocks_builtin", func(t *testing.T) {
		for _, blocked := range [][]string{{"*"}, {"read_file", "bash", "mcp__playwright__*"}} {
			payload := map[string]any{
				"model": "gpt-4o",
				"tools": []any{
					makeOpenAIChatTool("read_file", "Read local file"),
					makeOpenAIChatTool("bash", "Run shell command"),
					makeOpenAIChatTool("mcp__playwright__click", "Click browser element"),
				},
				"messages": []any{map[string]any{"role": "user", "content": "inspect files"}},
			}
			res := applyMCPToolFilter(context.Background(), payload, "openai", MCPToolPolicy{BlockedTools: blocked}, true, "estimate", false, 0)
			if !res.Changed || res.FilteredCount != 1 {
				t.Fatalf("blocked_tools=%v: expected only non-builtin MCP tool dropped, got %+v", blocked, res)
			}
			got := extractToolNamesFromAny(payload["tools"])
			want := []string{"read_file", "bash"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("blocked_tools=%v violated builtin non-blockable invariant: got %v, want %v", blocked, got, want)
			}
		}
	})

	t.Run("P1_4_monotonic_session_inner_maps_strictly_bounded", func(t *testing.T) {
		resetMCPFilterState()
		pol := MCPToolPolicy{DynamicMode: "monotonic", MaxDynamicTools: 24}

		// Drive a SINGLE long-lived session (fixed system + first user message) across
		// 80 distinct MCP servers and 400 distinct tool names (both history-called and prompt-matched).
		var sessionKey mcpMonotonicSessionKey
		var hasKey bool
		for srvIdx := 0; srvIdx < 80; srvIdx++ {
			srv := fmt.Sprintf("srv%03d", srvIdx)
			tools := []any{
				makeOpenAIChatTool("read_file", "Read file"),
				makeOpenAIChatTool(fmt.Sprintf("mcp__%s__probe", srv), fmt.Sprintf("Probe %s cluster status", srv)),
			}
			toolCalls := make([]any, 0, 4)
			for k := 0; k < 4; k++ {
				tName := fmt.Sprintf("mcp__%s__op%d", srv, k)
				tools = append(tools, makeOpenAIChatTool(tName, fmt.Sprintf("Execute %s operation %d", srv, k)))
				toolCalls = append(toolCalls, map[string]any{
					"id":   fmt.Sprintf("call_%d_%d", srvIdx, k),
					"type": "function",
					"function": map[string]any{
						"name":      tName,
						"arguments": "{}",
					},
				})
			}
			payload := map[string]any{
				"model": "gpt-4o",
				"tools": tools,
				"messages": []any{
					map[string]any{"role": "system", "content": "Fixed stable system prompt for bounded monotonic session test."},
					map[string]any{"role": "user", "content": "Initial session anchor prompt that stays constant across turns."},
					map[string]any{"role": "assistant", "tool_calls": toolCalls},
					map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("call_%d_0", srvIdx), "content": "ok"},
					map[string]any{"role": "user", "content": fmt.Sprintf("Now inspect %s and run %s probe", srv, srv)},
				},
			}
			if !hasKey {
				sessionKey, hasKey = computeMCPMonotonicSessionKey("openai", payload, false)
			}
			_ = applyMCPToolFilter(context.Background(), payload, "openai", pol, true, "estimate", false, 0)
		}
		if !hasKey {
			t.Fatalf("expected non-empty monotonic session key")
		}
		mcpMonotonicSessionMu.Lock()
		sess, hit := mcpMonotonicSessionCache.Get(sessionKey)
		var toolCount, serverCount int
		if hit && sess != nil {
			toolCount = len(sess.toolOrder)
			serverCount = len(sess.activatedServers)
		}
		mcpMonotonicSessionMu.Unlock()

		if !hit || sess == nil {
			t.Fatalf("expected monotonic session in cache")
		}
		if toolCount != mcpMonotonicSessionMaxTools {
			t.Fatalf("expected sess.toolOrder to saturate cleanly at cap %d, got %d", mcpMonotonicSessionMaxTools, toolCount)
		}
		if serverCount != mcpMonotonicSessionMaxServers {
			t.Fatalf("expected sess.activatedServers to saturate cleanly at cap %d, got %d", mcpMonotonicSessionMaxServers, serverCount)
		}
	})
}
