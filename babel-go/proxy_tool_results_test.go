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

func TestProxyHistoricalToolResultsCompactedAcrossAllProtocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyPolicyMu.Unlock()

	longPrettyToolOutput := "\x1b[32m{\n  \"status\": \"passed\",\n  \"suite\": \"integration_auth\",\n  \"details\": \"Verified 18 test assertions in 420ms with exit_code 0 across all endpoints.\"\n}\x1b[0m"
	recentPrettyToolOutput := "{\n  \"status\": \"recent_turn\",\n  \"details\": \"This latest turn output must stay byte-identical and never be modified.\"\n}"
	cachedPrefixToolOutput := "{\n  \"status\": \"cached_prefix\",\n  \"details\": \"Locked by cache_control prefix so mutating this would bust prompt cache.\"\n}"

	t.Run("openai_chat_compacts_history_keeps_last_two_and_respects_cache_and_dryrun", func(t *testing.T) {
		proxyMetrics.toolResultCompactedTotal.Store(0)
		var captured map[string]any
		var rawCaptured string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			rawCaptured = string(b)
			_ = json.Unmarshal(b, &captured)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
				"usage":   map[string]any{"prompt_tokens": 50},
			})
		}))
		defer upstream.Close()
		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {Name: "default", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamURL: upstream.URL, APIKey: "k", Model: "gpt-4o-mini"},
			},
		}); err != nil {
			t.Fatal(err)
		}

		bodyPayload := map[string]any{
			"model": "gpt-4o-mini",
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": "lookup_order",
						"parameters": map[string]any{
							"$schema":     "https://json-schema.org/draft/2020-12/schema",
							"type":        "object",
							"description": "",
							"examples":    []any{},
							"properties": map[string]any{
								"order_id": map[string]any{"type": "string", "title": "order_id"},
							},
						},
					},
				},
			},
			"messages": []any{
				map[string]any{"role": "tool", "content": cachedPrefixToolOutput, "cache_control": map[string]any{"type": "ephemeral"}},
				map[string]any{"role": "tool", "content": longPrettyToolOutput},
				map[string]any{"role": "assistant", "content": "working"},
				map[string]any{"role": "tool", "content": recentPrettyToolOutput},
			},
		}
		raw, _ := json.Marshal(bodyPayload)

		// Dry-run must observe potential compaction without mutating request bytes.
		dryReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(raw)))
		dryReq.Header.Set("Content-Type", "application/json")
		dryReq.Header.Set("Authorization", "Bearer test-key")
		dryReq.Header.Set("X-Babel-Dry-Run", "true")
		dryRec := httptest.NewRecorder()
		openAIProxyHandler(dryRec, dryReq)
		if dryRec.Code != http.StatusOK || rawCaptured != string(raw) {
			t.Fatalf("dry-run mutated request bytes or failed: status=%d", dryRec.Code)
		}

		// Live mode compacts index 1 historical tool message + prunes schema boilerplate,
		// preserves cache_control index 0 and latest turn index 3.
		liveReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(raw)))
		liveReq.Header.Set("Content-Type", "application/json")
		liveReq.Header.Set("Authorization", "Bearer test-key")
		liveRec := httptest.NewRecorder()
		openAIProxyHandler(liveRec, liveReq)
		if liveRec.Code != http.StatusOK {
			t.Fatalf("live proxy status=%d body=%s", liveRec.Code, liveRec.Body.String())
		}
		msgs := captured["messages"].([]any)
		if msgs[0].(map[string]any)["content"] != cachedPrefixToolOutput {
			t.Fatalf("cache_control protected tool output was modified")
		}
		hist := msgs[1].(map[string]any)["content"].(string)
		if !strings.HasPrefix(hist, `{"`) || strings.Contains(hist, "\x1b[") {
			t.Fatalf("expected historical tool output compacted without ANSI escapes, got %q", hist)
		}
		if msgs[3].(map[string]any)["content"] != recentPrettyToolOutput {
			t.Fatalf("recent tool output (last 2 messages) should remain untouched")
		}
		if !strings.Contains(rawCaptured, `"$schema"`) {
			t.Fatalf("expected tool JSON schema $schema dialect URI to be preserved")
		}
		// Because messages[0] carries cache_control, preceding tools are part of the cached
		// prefix and must NOT be pruned.
		if !strings.Contains(rawCaptured, `"examples":[]`) || !strings.Contains(rawCaptured, `"description":""`) {
			t.Fatalf("expected tools before cache_control message to stay unpruned to protect prompt cache, got %s", rawCaptured)
		}
		if proxyMetrics.toolResultCompactedTotal.Load() < 1 {
			t.Fatalf("expected tool_result_compacted_total >= 1")
		}

		// Without cache_control on messages, unprotected tool JSON schema boilerplate IS pruned
		// while $schema dialect URI is preserved.
		unprotectedPayload := map[string]any{
			"model": "gpt-4o-mini",
			"tools": bodyPayload["tools"],
			"messages": []any{
				map[string]any{"role": "tool", "content": longPrettyToolOutput},
				map[string]any{"role": "assistant", "content": "working"},
				map[string]any{"role": "tool", "content": recentPrettyToolOutput},
			},
		}
		unprotRaw, _ := json.Marshal(unprotectedPayload)
		unprotReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(unprotRaw)))
		unprotReq.Header.Set("Content-Type", "application/json")
		unprotReq.Header.Set("Authorization", "Bearer test-key")
		unprotRec := httptest.NewRecorder()
		openAIProxyHandler(unprotRec, unprotReq)
		if unprotRec.Code != http.StatusOK {
			t.Fatalf("unprotected live proxy status=%d body=%s", unprotRec.Code, unprotRec.Body.String())
		}
		if !strings.Contains(rawCaptured, `"$schema"`) {
			t.Fatalf("expected tool JSON schema $schema dialect URI to be preserved")
		}
		if strings.Contains(rawCaptured, `"examples":[]`) || strings.Contains(rawCaptured, `"description":""`) {
			t.Fatalf("expected unprotected empty tool JSON schema boilerplate pruned, got %s", rawCaptured)
		}
	})

	t.Run("anthropic_responses_and_gemini_tool_outputs", func(t *testing.T) {
		var captured map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&captured)
			_ = json.NewEncoder(w).Encode(map[string]any{"usage": map[string]any{"input_tokens": 20}})
		}))
		defer upstream.Close()
		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {Name: "default", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamURL: upstream.URL, APIKey: "k", Model: "gpt-4o-mini"},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Anthropic tool_result
		anthRaw, _ := json.Marshal(map[string]any{
			"model": "claude-3-5-sonnet-latest",
			"messages": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": longPrettyToolOutput}}},
				map[string]any{"role": "assistant", "content": "step 2"},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": recentPrettyToolOutput}}},
			},
		})
		aReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(anthRaw)))
		aReq.Header.Set("Content-Type", "application/json")
		aReq.Header.Set("x-api-key", "ant-key")
		aRec := httptest.NewRecorder()
		anthropicProxyHandler(aRec, aReq)
		if aRec.Code != http.StatusOK {
			t.Fatalf("anthropic status=%d body=%s", aRec.Code, aRec.Body.String())
		}
		aMsgs := captured["messages"].([]any)
		aHist := aMsgs[0].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		aRecent := aMsgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		if !strings.HasPrefix(aHist, `{"`) || aRecent != recentPrettyToolOutput {
			t.Fatalf("unexpected anthropic tool_result handling: hist=%q recent=%q", aHist, aRecent)
		}

		// OpenAI Responses function_call_output
		respRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-4.1",
			"input": []any{
				map[string]any{"type": "function_call_output", "call_id": "c1", "output": longPrettyToolOutput},
				map[string]any{"type": "message", "role": "assistant", "content": "step 2"},
				map[string]any{"type": "function_call_output", "call_id": "c2", "output": recentPrettyToolOutput},
			},
		})
		rReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(respRaw)))
		rReq.Header.Set("Content-Type", "application/json")
		rReq.Header.Set("Authorization", "Bearer oai-key")
		rRec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rRec, rReq)
		if rRec.Code != http.StatusOK {
			t.Fatalf("responses status=%d body=%s", rRec.Code, rRec.Body.String())
		}
		rInputs := captured["input"].([]any)
		if rOut0 := rInputs[0].(map[string]any)["output"].(string); !strings.HasPrefix(rOut0, `{"`) {
			t.Fatalf("expected responses function_call_output compacted, got %q", rOut0)
		}
		if rOut2 := rInputs[2].(map[string]any)["output"].(string); rOut2 != recentPrettyToolOutput {
			t.Fatalf("expected recent responses output untouched, got %q", rOut2)
		}

		// Gemini functionResponse
		gemRaw, _ := json.Marshal(map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run_test", "response": map[string]any{"output": longPrettyToolOutput}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"text": "next"}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run_test", "response": map[string]any{"output": recentPrettyToolOutput}}}}},
			},
		})
		gReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(string(gemRaw)))
		gReq.Header.Set("Content-Type", "application/json")
		gReq.Header.Set("x-goog-api-key", "gem-key")
		gRec := httptest.NewRecorder()
		geminiRouteHandler(gRec, gReq)
		if gRec.Code != http.StatusOK {
			t.Fatalf("gemini status=%d body=%s", gRec.Code, gRec.Body.String())
		}
		gContents := captured["contents"].([]any)
		gHist := gContents[0].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		gRecent := gContents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		if !strings.HasPrefix(gHist, `{"`) || gRecent != recentPrettyToolOutput {
			t.Fatalf("unexpected gemini functionResponse handling: hist=%q recent=%q", gHist, gRecent)
		}
	})

	t.Run("configurable_tool_result_keep_recent_via_policy_api", func(t *testing.T) {
		var captured map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&captured)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
				"usage":   map[string]any{"prompt_tokens": 30},
			})
		}))
		defer upstream.Close()
		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {Name: "default", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamURL: upstream.URL, APIKey: "k", Model: "gpt-4o-mini"},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Set tool_result_keep_recent=4 via HTTP policy API -> both index 1 and index 3 stay uncompacted.
		patchRec := httptest.NewRecorder()
		patchReq := httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","tool_result_keep_recent":4}`))
		patchReq.Header.Set("Content-Type", "application/json")
		newServerMux().ServeHTTP(patchRec, patchReq)
		if patchRec.Code != http.StatusOK {
			t.Fatalf("update_policy failed: %d %s", patchRec.Code, patchRec.Body.String())
		}

		rawBody, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "user", "content": "start"},
				map[string]any{"role": "tool", "content": longPrettyToolOutput},
				map[string]any{"role": "assistant", "content": "step"},
				map[string]any{"role": "tool", "content": recentPrettyToolOutput},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawBody)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("proxy status=%d", rec.Code)
		}
		msgs := captured["messages"].([]any)
		if msgs[1].(map[string]any)["content"] != longPrettyToolOutput {
			t.Fatalf("expected index 1 kept untouched when keep_recent=4")
		}

		// Set tool_result_keep_recent=0 -> even the final turn tool output is compacted.
		patchRec0 := httptest.NewRecorder()
		patchReq0 := httptest.NewRequest(http.MethodPost, "/api/logs", strings.NewReader(`{"action":"update_policy","tool_result_keep_recent":0}`))
		patchReq0.Header.Set("Content-Type", "application/json")
		newServerMux().ServeHTTP(patchRec0, patchReq0)
		if patchRec0.Code != http.StatusOK {
			t.Fatalf("update_policy=0 failed: %d", patchRec0.Code)
		}
		req0 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawBody)))
		req0.Header.Set("Content-Type", "application/json")
		req0.Header.Set("Authorization", "Bearer test-key")
		rec0 := httptest.NewRecorder()
		openAIProxyHandler(rec0, req0)
		if rec0.Code != http.StatusOK {
			t.Fatalf("proxy keep=0 status=%d", rec0.Code)
		}
		msgs0 := captured["messages"].([]any)
		if msgs0[3].(map[string]any)["content"] == recentPrettyToolOutput {
			t.Fatalf("expected final turn tool output compacted when keep_recent=0")
		}
	})
}

func BenchmarkProxyLocalDeterministic(b *testing.B) {
	oldHome := b.TempDir()
	b.Setenv("HOME", oldHome)
	b.Setenv("USERPROFILE", oldHome)
	oldAsync := logRedactAsync.Swap(false)
	oldLocalFast := proxyLocalFastPath
	oldCompressTools := proxyCompressToolResults
	oldSkipCache := proxySkipCacheControl
	oldBreaker := compilerCB
	oldFallbackBreaker := fallbackCompilerCB
	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyPolicyMu.Unlock()
	compilerCB = newCircuitBreaker(1, time.Hour)
	compilerCB.RecordFailure()
	fallbackCompilerCB = newCircuitBreaker(1, time.Hour)
	fallbackCompilerCB.RecordFailure()
	b.Cleanup(func() {
		logRedactAsync.Store(oldAsync)
		proxyPolicyMu.Lock()
		proxyLocalFastPath = oldLocalFast
		proxyCompressToolResults = oldCompressTools
		proxySkipCacheControl = oldSkipCache
		proxyPolicyMu.Unlock()
		compilerCB = oldBreaker
		fallbackCompilerCB = oldFallbackBreaker
		resetToolResultMemoCache()
	})

	prettyToolOut := "\x1b[32m{\n  \"status\": \"passed\",\n  \"suite\": \"integration_auth\",\n  \"details\": \"Verified 18 test assertions in 420ms with exit_code 0 across all endpoints.\"\n}\x1b[0m"
	recentToolOut := "{\n  \"status\": \"recent_turn\",\n  \"details\": \"Latest turn output stays untouched.\"\n}"
	redundantProse := "Please   note   that   in   order   to   verify   this   configuration   correctly,   we   should   always   preserve   every   exact   flag   and   check   the   output   carefully.   "
	cleanSchema := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "Target file path"},
		},
	}
	prunableSchema := map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"type":        "object",
		"description": "",
		"examples":    []any{},
		"required":    []any{},
		"deprecated":  false,
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "title": "", "description": "Target file path"},
		},
	}
	profile := Profile{Name: "bench", Model: "m", TokenEncoding: "estimate"}
	dialect := getDialect(defaultDialectName)

	runCollectAndCompile := func(b *testing.B, adapter proxyProtocolAdapter, rawBody []byte) {
		b.Helper()
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			payload, err := decodeProxyPayload(rawBody)
			if err != nil {
				b.Fatal(err)
			}
			var blocks []proxyTextBlock
			var estOrig, estComp int
			var logIDs []string
			adapter.collectBlocks(payload, proxyCollectOptions{
				ctx:                     context.Background(),
				skipCacheControl:        true,
				compressToolResults:     true,
				toolResultKeepRecent:    2,
				toolResultKeepRecentSet: true,
				tokenEncoding:           "estimate",
			}, &blocks, &estOrig, &estComp)
			_, _, _, _, _ = compileProxyBlocksWithPolicy(context.Background(), adapter.protocol, blocks, profile, dialect, nil, nil, &logIDs, &estOrig, &estComp, false, false, nil)
			_, _, _, _, _ = compactUnprotectedToolSchemasDetailsWithOptions(adapter.protocol, payload, true, false, "estimate", false)
		}
	}

	b.Run("openai_chat_clean_schema", func(b *testing.B) {
		raw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o",
			"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "read_file", "parameters": cleanSchema}}},
			"messages": []any{
				map[string]any{"role": "tool", "content": prettyToolOut},
				map[string]any{"role": "assistant", "content": "next"},
				map[string]any{"role": "tool", "content": recentToolOut},
				map[string]any{"role": "user", "content": redundantProse},
			},
		})
		runCollectAndCompile(b, openAIProxyAdapter, raw)
	})

	b.Run("openai_responses_prunable_schema", func(b *testing.B) {
		raw, _ := json.Marshal(map[string]any{
			"model": "gpt-5",
			"tools": []any{map[string]any{"type": "function", "name": "read_file", "parameters": prunableSchema}},
			"input": []any{
				map[string]any{"type": "function_call_output", "call_id": "c1", "output": prettyToolOut},
				map[string]any{"type": "message", "role": "assistant", "content": "next"},
				map[string]any{"type": "function_call_output", "call_id": "c2", "output": recentToolOut},
				map[string]any{"type": "message", "role": "user", "content": redundantProse},
			},
		})
		runCollectAndCompile(b, openAIResponsesProxyAdapter, raw)
	})

	b.Run("anthropic_prunable_schema", func(b *testing.B) {
		raw, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet",
			"tools": []any{map[string]any{"name": "read_file", "input_schema": prunableSchema}},
			"messages": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": prettyToolOut}}},
				map[string]any{"role": "assistant", "content": "next"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": recentToolOut},
					map[string]any{"type": "text", "text": redundantProse},
				}},
			},
		})
		runCollectAndCompile(b, anthropicProxyAdapter, raw)
	})

	b.Run("gemini_parametersJsonSchema", func(b *testing.B) {
		raw, _ := json.Marshal(map[string]any{
			"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "read_file", "parametersJsonSchema": prunableSchema}}}},
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": prettyToolOut}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"text": "next"}}},
				map[string]any{"role": "user", "parts": []any{
					map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": recentToolOut}}},
					map[string]any{"text": redundantProse},
				}},
			},
		})
		runCollectAndCompile(b, geminiProxyAdapter, raw)
	})

	b.Run("tool_result_memo_key_64kb", func(b *testing.B) {
		large := strings.Repeat("line 12345 status=ok duration=12ms\n", 1800)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = makeToolResultMemoKey("o200k_base", "epoch", []string{"json"}, large)
		}
	})
}

func TestCompactJSONSchemaNewRulesAndToolDescriptionEnhancements(t *testing.T) {
	// 1. Traverse prefixItems, patternProperties, dependentSchemas and prune new zero-semantics defaults.
	schema := map[string]any{
		"type":        "object",
		"readOnly":    false,
		"writeOnly":   false,
		"nullable":    false,
		"$defs":       map[string]any{},
		"definitions": map[string]any{},
		"prefixItems": []any{
			map[string]any{"type": "string", "readOnly": false, "title": ""},
			map[string]any{"type": "integer", "writeOnly": true},
		},
		"patternProperties": map[string]any{
			"^meta_": map[string]any{"type": "array", "uniqueItems": false, "examples": []any{}},
		},
		"dependentSchemas": map[string]any{
			"auth_token": map[string]any{
				"type":     "object",
				"nullable": false,
				"$defs":    map[string]any{"NonEmpty": map[string]any{"type": "string", "readOnly": false}},
			},
		},
		"properties": map[string]any{
			"tags": map[string]any{"type": "array", "uniqueItems": true, "readOnly": true, "writeOnly": true, "nullable": true},
		},
	}

	if !hasPrunableJSONSchema(schema) {
		t.Fatalf("expected hasPrunableJSONSchema to detect prunable fields in new schema keywords")
	}
	if !compactJSONSchemaLossless(schema) {
		t.Fatalf("expected compactJSONSchemaLossless to mutate schema")
	}
	if hasPrunableJSONSchema(schema) {
		t.Fatalf("expected no remaining prunable fields after compaction, got %#v", schema)
	}

	for _, deleted := range []string{"readOnly", "writeOnly", "nullable", "$defs", "definitions"} {
		if _, exists := schema[deleted]; exists {
			t.Fatalf("expected zero-semantics %q to be pruned from root schema", deleted)
		}
	}
	p0 := schema["prefixItems"].([]any)[0].(map[string]any)
	if _, exists := p0["readOnly"]; exists {
		t.Fatalf("expected prefixItems[0].readOnly=false to be pruned")
	}
	if _, exists := p0["title"]; exists {
		t.Fatalf("expected prefixItems[0].title='' to be pruned")
	}
	p1 := schema["prefixItems"].([]any)[1].(map[string]any)
	if wo, _ := p1["writeOnly"].(bool); !wo {
		t.Fatalf("expected prefixItems[1].writeOnly=true to be preserved")
	}
	pp := schema["patternProperties"].(map[string]any)["^meta_"].(map[string]any)
	if _, exists := pp["uniqueItems"]; exists {
		t.Fatalf("expected patternProperties uniqueItems=false to be pruned")
	}
	ds := schema["dependentSchemas"].(map[string]any)["auth_token"].(map[string]any)
	if _, exists := ds["nullable"]; exists {
		t.Fatalf("expected dependentSchemas nullable=false to be pruned")
	}
	nonEmptyDefs := ds["$defs"].(map[string]any)
	if _, exists := nonEmptyDefs["NonEmpty"].(map[string]any)["readOnly"]; exists {
		t.Fatalf("expected child readOnly=false inside non-empty $defs to be pruned")
	}
	tags := schema["properties"].(map[string]any)["tags"].(map[string]any)
	for _, preserved := range []string{"uniqueItems", "readOnly", "writeOnly", "nullable"} {
		if v, _ := tags[preserved].(bool); !v {
			t.Fatalf("expected %q=true to be preserved", preserved)
		}
	}

	// Clean schema with only positive flags and non-empty $defs must NOT trigger pruning.
	cleanOnly := map[string]any{
		"type":        "object",
		"readOnly":    true,
		"writeOnly":   true,
		"uniqueItems": true,
		"nullable":    true,
		"$defs":       map[string]any{"Item": map[string]any{"type": "string"}},
	}
	if hasPrunableJSONSchema(cleanOnly) || compactJSONSchemaLossless(cleanOnly) {
		t.Fatalf("expected clean schema with true flags and non-empty $defs not to be pruned")
	}

	// 2. localCompactToolDescription applies inline JSON compaction, boilerplate removal, and ATX heading compaction safely.
	richDesc := strings.Join([]string{
		"## Usage Guide ##",
		"",
		"Please note that   every request must pass `timeout <= 3s`   in order to   avoid retries.",
		"Example payload:",
		`{"mode": "fast", "retries": 2, "strict": true}`,
		"```json",
		"{",
		`  "keep_fence": true`,
		"}",
		"```",
		"Keep `\"Please note that  \"` literal and `in order to` code intact.",
	}, "\n")
	compDesc, changed := localCompactToolDescription(richDesc)
	if !changed {
		t.Fatalf("expected rich tool description to compact")
	}
	for _, want := range []string{
		"## Usage Guide\n",
		"every request must pass `timeout <= 3s` to avoid retries.",
		`{"mode":"fast","retries":2,"strict":true}`,
		"```json\n{\n  \"keep_fence\": true\n}\n```",
		"Keep `\"Please note that  \"` literal and `in order to` code intact.",
	} {
		if !strings.Contains(compDesc, want) {
			t.Fatalf("missing %q in compacted description:\n%s", want, compDesc)
		}
	}
	if strings.Contains(compDesc, "## Usage Guide ##") || strings.Contains(compDesc, "Please note that   every") {
		t.Fatalf("expected ATX suffix and unmasked boilerplate to be stripped, got:\n%s", compDesc)
	}

	// 3. measurePrunedToolsDetailsWithOptions with mixed cached, clean, and dirty tools (wantJSON=false vs true).
	makeMixedTools := func() []any {
		return []any{
			map[string]any{
				"type":          "function",
				"cache_control": map[string]any{"type": "ephemeral"},
				"function": map[string]any{
					"name": "cached_dirty",
					"parameters": map[string]any{
						"type":     "object",
						"readOnly": false,
					},
				},
			},
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "clean_tool",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"id": map[string]any{"type": "string"}},
					},
				},
			},
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "dirty_tool",
					"parameters": map[string]any{
						"type":        "object",
						"readOnly":    false,
						"writeOnly":   false,
						"nullable":    false,
						"$defs":       map[string]any{},
						"definitions": map[string]any{},
						"properties":  map[string]any{"id": map[string]any{"type": "string"}},
					},
				},
			},
		}
	}

	toolsClone := makeMixedTools()
	origNoJSON, savedNoJSON, bJSON, aJSON, okNoJSON := measurePrunedToolsDetailsWithOptions(toolsClone, true, true, false, "o200k_base", false)
	if !okNoJSON || savedNoJSON <= 0 || origNoJSON <= savedNoJSON || bJSON != "" || aJSON != "" {
		t.Fatalf("unexpected wantJSON=false result: ok=%v orig=%d saved=%d bJSON=%q aJSON=%q", okNoJSON, origNoJSON, savedNoJSON, bJSON, aJSON)
	}
	// cloneFirst=true must not mutate toolsClone[2].
	dirtyParamsClone := toolsClone[2].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, exists := dirtyParamsClone["readOnly"]; !exists {
		t.Fatalf("expected cloneFirst=true not to mutate caller's dirty tool")
	}

	toolsMut := makeMixedTools()
	origMut, savedMut, _, _, okMut := measurePrunedToolsDetailsWithOptions(toolsMut, false, true, false, "o200k_base", false)
	if !okMut || origMut != origNoJSON || savedMut != savedNoJSON {
		t.Fatalf("expected cloneFirst=false to report identical subset counts (%d,%d), got (%d,%d)", origNoJSON, savedNoJSON, origMut, savedMut)
	}
	cachedParams := toolsMut[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, exists := cachedParams["readOnly"]; !exists {
		t.Fatalf("expected cache_control tool to remain untouched")
	}
	mutatedParams := toolsMut[2].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, exists := mutatedParams["readOnly"]; exists {
		t.Fatalf("expected dirty tool to be pruned in-place when cloneFirst=false")
	}

	toolsJSON := makeMixedTools()
	origFull, savedFull, fullBefore, fullAfter, okFull := measurePrunedToolsDetailsWithOptions(toolsJSON, false, true, false, "o200k_base", true)
	if !okFull || savedFull <= 0 || origFull != origMut || savedFull != savedMut || fullBefore == "" || fullAfter == "" || !json.Valid([]byte(fullBefore)) || !json.Valid([]byte(fullAfter)) {
		t.Fatalf("unexpected wantJSON=true result (R4-P2-14 expects invariant orig/saved across wantJSON): ok=%v origFull=%d origNoJSON=%d savedFull=%d savedNoJSON=%d", okFull, origFull, origMut, savedFull, savedMut)
	}
}

func TestCollapseUnmaskedInlineSpacesFastPathAndToolResultANSIFastPath(t *testing.T) {
	// Fast-path vs slow-path parity across edge cases.
	cases := []struct {
		line string
		mask []bool
		want string
	}{
		{"plain single space words", make([]bool, len("plain single space words")), "plain single space words"},
		{"  indented single space", make([]bool, len("  indented single space")), "  indented single space"},
		{"trailing space ", make([]bool, len("trailing space ")), "trailing space"},
		{"double  space", make([]bool, len("double  space")), "double space"},
		{"tab\tsep", make([]bool, len("tab\tsep")), "tab sep"},
		{"ideographic\u3000space", make([]bool, len("ideographic\u3000space")), "ideographic space"},
		{"中文， 测试", make([]bool, len("中文， 测试")), "中文，测试"},
		{"测试 ，中文", make([]bool, len("测试 ，中文")), "测试，中文"},
	}
	for _, tc := range cases {
		got, gotMask := collapseUnmaskedInlineSpacesWithMask(tc.line, tc.mask)
		if got != tc.want {
			t.Fatalf("line=%q got=%q want=%q", tc.line, got, tc.want)
		}
		if len(gotMask) != len(got) {
			t.Fatalf("mask length mismatch for %q: got=%d len=%d", tc.line, len(gotMask), len(got))
		}
	}

	// Masked tab/double-space must stay untouched on fast-path or slow-path.
	maskedLine := "keep \"a  b\tc\" end"
	masked := make([]bool, len(maskedLine))
	for i := strings.Index(maskedLine, `"`); i <= strings.LastIndex(maskedLine, `"`); i++ {
		masked[i] = true
	}
	gotMasked, _ := collapseUnmaskedInlineSpacesWithMask(maskedLine, masked)
	if gotMasked != maskedLine {
		t.Fatalf("expected masked spaces/tabs preserved, got %q", gotMasked)
	}

	// localCompressToolResult without \x1b, with CSI-only, and with OSC URLs.
	noANSI := "{\n  \"ok\": true,\n  \"count\": 7,\n  \"note\": \"plain json without escape codes\"\n}"
	outNoANSI, _, _, chNoANSI := localCompressToolResult(noANSI, "o200k_base", nil)
	if !chNoANSI || outNoANSI != `{"ok":true,"count":7,"note":"plain json without escape codes"}` {
		t.Fatalf("unexpected no-ANSI result: ch=%v out=%q", chNoANSI, outNoANSI)
	}

	csiOnly := "\x1b[32m{\n  \"ok\": true,\n  \"count\": 8,\n  \"note\": \"csi color codes only\"\n}\x1b[0m"
	outCSI, _, _, chCSI := localCompressToolResult(csiOnly, "o200k_base", nil)
	if !chCSI || outCSI != `{"ok":true,"count":8,"note":"csi color codes only"}` {
		t.Fatalf("unexpected CSI-only result: ch=%v out=%q", chCSI, outCSI)
	}

	// OSC hyperlink containing a URL not repeated in visible text must be blocked by baseline invariant.
	oscURL := "\x1b]8;;https://secret.example.com/run/42\x07{\n  \"ok\": true,\n  \"count\": 9,\n  \"note\": \"osc link\"\n}\x1b]8;;\x07"
	outOSC, _, _, chOSC := localCompressToolResult(oscURL, "o200k_base", nil)
	if chOSC || outOSC != oscURL {
		t.Fatalf("expected OSC URL invariant to prevent silent URL drop, got ch=%v out=%q", chOSC, outOSC)
	}
}

func TestProxyDuplicateToolResultElisionAcrossProtocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyToolResultKeepRecent = 2
	proxyValidationCacheTTL = 10 * time.Minute
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	var repeatedFile strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&repeatedFile, "%d: func verifyTokenStep%02d(tok string) bool { return len(tok) > %d }\n", i, i, i%7)
	}
	dupPayload := repeatedFile.String()
	recentDifferent := "latest unique test summary line\n{\n  \"status\": \"ok\",\n  \"passed\": 12\n}"
	smallDup := "short status line ok" + strings.Repeat(" ok", 28) // ~104 bytes: cannot save >= 80 bytes over ~100B back-ref

	t.Run("all_four_protocols_elide_older_duplicates_and_keep_newest", func(t *testing.T) {
		var captured map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&captured)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
				"usage":   map[string]any{"prompt_tokens": 100, "input_tokens": 100},
			})
		}))
		defer upstream.Close()
		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {
					Name:          "default",
					BaseURL:       upstream.URL + "/v1/chat/completions",
					UpstreamURL:   upstream.URL,
					APIKey:        "k",
					Model:         "gpt-4o-mini",
					TokenEncoding: "o200k_base",
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// 1. OpenAI Chat: 3 copies of dupPayload (turns 1, 2, 3) + smallDup (turns 4, 5) + recentDifferent (turn 6, keep_recent=2).
		proxyMetrics.toolResultCompactedTotal.Store(0)
		chatRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c3", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c3", "content": dupPayload},
				map[string]any{"role": "tool", "tool_call_id": "c4", "content": smallDup},
				map[string]any{"role": "tool", "tool_call_id": "c5", "content": smallDup},
				map[string]any{"role": "assistant", "content": "checking"},
				map[string]any{"role": "tool", "tool_call_id": "c6", "content": recentDifferent},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(chatRaw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("chat status=%d body=%s", rec.Code, rec.Body.String())
		}
		msgs := captured["messages"].([]any)
		for _, idx := range []int{1, 3} {
			got := msgs[idx].(map[string]any)["content"].(string)
			if !strings.Contains(got, "[Babel duplicate tool_result omitted:") || !strings.Contains(got, "call_id=c3") || !strings.Contains(got, "sha256:") {
				t.Fatalf("expected older duplicate at msg[%d] elided with back-ref to c3, got %q", idx, got)
			}
		}
		if gotNewest := msgs[5].(map[string]any)["content"].(string); gotNewest != dupPayload {
			t.Fatalf("expected newest duplicate at msg[5] kept intact even with validation cache enabled, got %q", gotNewest)
		}
		if gotSmall := msgs[6].(map[string]any)["content"].(string); gotSmall != smallDup {
			t.Fatalf("expected small duplicate (<80B net savings) not to be replaced, got %q", gotSmall)
		}
		if gotRecent := msgs[9].(map[string]any)["content"].(string); gotRecent != recentDifferent {
			t.Fatalf("expected keep_recent turn untouched, got %q", gotRecent)
		}
		if got := proxyMetrics.toolResultCompactedTotal.Load(); got < 2 {
			t.Fatalf("expected tool_result_compacted_total >= 2 for 2 elided duplicates, got %d", got)
		}

		// 2. OpenAI Responses: older copy outside keep_recent, newer copy INSIDE keep_recent stays verbatim!
		respRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "r1", "name": "read_file", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "r1", "output": dupPayload},
				map[string]any{"type": "message", "role": "assistant", "content": "mid"},
				map[string]any{"type": "function_call", "call_id": "r2", "name": "read_file", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "r2", "output": dupPayload},
			},
		})
		rReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(respRaw)))
		rReq.Header.Set("Content-Type", "application/json")
		rReq.Header.Set("Authorization", "Bearer user-key")
		rRec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rRec, rReq)
		if rRec.Code != http.StatusOK {
			t.Fatalf("responses status=%d body=%s", rRec.Code, rRec.Body.String())
		}
		inputs := captured["input"].([]any)
		if rOut0 := inputs[1].(map[string]any)["output"].(string); !strings.Contains(rOut0, "call_id=r2") || !strings.Contains(rOut0, "turn=2") {
			t.Fatalf("expected older responses output elided referencing r2 turn=2, got %q", rOut0)
		}
		if rOutNewest := inputs[4].(map[string]any)["output"].(string); rOutNewest != dupPayload {
			t.Fatalf("expected recent responses output kept byte-identical")
		}

		// 3. Anthropic Messages: array content & string content across turns.
		anthRaw, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet-4",
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "read_file", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": []any{map[string]any{"type": "text", "text": dupPayload}}}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "read_file", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": dupPayload}}},
				map[string]any{"role": "assistant", "content": "ok"},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a3", "content": recentDifferent}}},
			},
		})
		aReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(anthRaw)))
		aReq.Header.Set("Content-Type", "application/json")
		aReq.Header.Set("x-api-key", "ant-key")
		aRec := httptest.NewRecorder()
		anthropicProxyHandler(aRec, aReq)
		if aRec.Code != http.StatusOK {
			t.Fatalf("anthropic status=%d body=%s", aRec.Code, aRec.Body.String())
		}
		aMsgs := captured["messages"].([]any)
		aOld := aMsgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		aNewest := aMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		if !strings.Contains(aOld, "call_id=a2") || !strings.Contains(aOld, "turn=2") {
			t.Fatalf("expected older anthropic tool_result elided referencing a2 turn=2, got %q", aOld)
		}
		if aNewest != dupPayload {
			t.Fatalf("expected newest anthropic tool_result kept intact, got %q", aNewest)
		}

		// 4. Gemini v1beta: functionResponse without id uses tool name + turn index.
		gemRaw, _ := json.Marshal(map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": dupPayload}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": dupPayload}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"text": "done"}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run_tests", "response": map[string]any{"output": recentDifferent}}}}},
			},
		})
		gReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(string(gemRaw)))
		gReq.Header.Set("Content-Type", "application/json")
		gReq.Header.Set("x-goog-api-key", "gem-key")
		gRec := httptest.NewRecorder()
		geminiRouteHandler(gRec, gReq)
		if gRec.Code != http.StatusOK {
			t.Fatalf("gemini status=%d body=%s", gRec.Code, gRec.Body.String())
		}
		gContents := captured["contents"].([]any)
		gOld := gContents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		gNewest := gContents[3].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		if !strings.Contains(gOld, "tool=read_file turn=2") {
			t.Fatalf("expected older gemini functionResponse elided referencing tool=read_file turn=2, got %q", gOld)
		}
		if gNewest != dupPayload {
			t.Fatalf("expected newest gemini functionResponse kept intact, got %q", gNewest)
		}
	})

	t.Run("cache_prefixes_and_keep_recent_and_dryrun_and_error_guards", func(t *testing.T) {
		var upstreamStatus int = http.StatusOK
		var rawCaptured string
		var captured map[string]any
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			rawCaptured = string(b)
			_ = json.Unmarshal(b, &captured)
			w.WriteHeader(upstreamStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"usage": map[string]any{"prompt_tokens": 50}})
		}))
		defer upstream.Close()
		if err := writeConfigFile(Config{
			ActiveProfile: "default",
			Profiles: map[string]Profile{
				"default": {Name: "default", BaseURL: upstream.URL + "/v1/chat/completions", UpstreamURL: upstream.URL, APIKey: "k", Model: "gpt-4o-mini", TokenEncoding: "o200k_base"},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// a) OpenAI prompt_cache_key protects all historical turns from duplicate elision.
		rawCacheKey, _ := json.Marshal(map[string]any{
			"model":            "gpt-4o-mini",
			"prompt_cache_key": "session-key-1",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c3", "type": "function", "function": map[string]any{"name": "run_tests", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c3", "content": recentDifferent},
			},
		})
		reqKey := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawCacheKey)))
		reqKey.Header.Set("Content-Type", "application/json")
		reqKey.Header.Set("Authorization", "Bearer k")
		recKey := httptest.NewRecorder()
		openAIProxyHandler(recKey, reqKey)
		if recKey.Code != http.StatusOK || captured["messages"].([]any)[1].(map[string]any)["content"] != dupPayload {
			t.Fatalf("expected prompt_cache_key to block duplicate elision")
		}

		// b) Gemini cachedContent protects all functionResponses from duplicate elision.
		rawGemCached, _ := json.Marshal(map[string]any{
			"cachedContent": "cachedContents/abc",
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": dupPayload}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": dupPayload}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "run_tests", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "run_tests", "response": map[string]any{"output": recentDifferent}}}}},
			},
		})
		reqGemC := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(string(rawGemCached)))
		reqGemC.Header.Set("Content-Type", "application/json")
		reqGemC.Header.Set("x-goog-api-key", "gem-key")
		recGemC := httptest.NewRecorder()
		geminiRouteHandler(recGemC, reqGemC)
		if recGemC.Code != http.StatusOK {
			t.Fatalf("gemini cachedContent status=%d", recGemC.Code)
		}
		gOut0 := captured["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"]
		if gOut0 != dupPayload {
			t.Fatalf("expected cachedContent to protect gemini functionResponse from duplicate elision")
		}

		// c) Anthropic nested cache_control inside tool_result protects prefix; later uncached duplicates still elide.
		rawAnthCC, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet-4",
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t0", "name": "read_file", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t0", "content": []any{map[string]any{"type": "text", "text": dupPayload, "cache_control": map[string]any{"type": "ephemeral"}}}},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "read_file", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": dupPayload},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t2", "name": "read_file", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": dupPayload},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t3", "name": "run_tests", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t3", "content": recentDifferent},
				}},
			},
		})
		reqAnthCC := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(rawAnthCC)))
		reqAnthCC.Header.Set("Content-Type", "application/json")
		reqAnthCC.Header.Set("x-api-key", "ant-key")
		recAnthCC := httptest.NewRecorder()
		anthropicProxyHandler(recAnthCC, reqAnthCC)
		if recAnthCC.Code != http.StatusOK {
			t.Fatalf("anthropic cache_control status=%d", recAnthCC.Code)
		}
		aCCMsgs := captured["messages"].([]any)
		aCC0 := aCCMsgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
		aCC1 := aCCMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		aCC2 := aCCMsgs[5].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		if aCC0 != dupPayload {
			t.Fatalf("expected nested cache_control tool_result t0 untouched")
		}
		if !strings.Contains(aCC1, "call_id=t2") {
			t.Fatalf("expected uncached duplicate t1 after breakpoint elided to t2, got %q", aCC1)
		}
		if aCC2 != dupPayload {
			t.Fatalf("expected newest uncached copy t2 untouched")
		}

		// d) Duplicates BOTH inside keep_recent must never elide each other.
		rawKeepRecent, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "content": "go"},
				map[string]any{"role": "tool", "tool_call_id": "k1", "content": dupPayload},
				map[string]any{"role": "tool", "tool_call_id": "k2", "content": dupPayload},
			},
		})
		reqKR := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawKeepRecent)))
		reqKR.Header.Set("Content-Type", "application/json")
		reqKR.Header.Set("Authorization", "Bearer k")
		recKR := httptest.NewRecorder()
		openAIProxyHandler(recKR, reqKR)
		if recKR.Code != http.StatusOK {
			t.Fatalf("keep_recent status=%d", recKR.Code)
		}
		krMsgs := captured["messages"].([]any)
		if krMsgs[1].(map[string]any)["content"] != dupPayload || krMsgs[2].(map[string]any)["content"] != dupPayload {
			t.Fatalf("expected duplicates inside keep_recent=2 batch to remain untouched")
		}

		// e) Dry-run observes potential savings without mutating bytes or incrementing counters; upstream 500 does not book counters.
		proxyMetrics.toolResultCompactedTotal.Store(0)
		rawDry, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "d1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "d1", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "d2", "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "d2", "content": dupPayload},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "d3", "type": "function", "function": map[string]any{"name": "run_tests", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "d3", "content": recentDifferent},
			},
		})
		reqDry := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawDry)))
		reqDry.Header.Set("Content-Type", "application/json")
		reqDry.Header.Set("Authorization", "Bearer k")
		reqDry.Header.Set("X-Babel-Dry-Run", "true")
		recDry := httptest.NewRecorder()
		openAIProxyHandler(recDry, reqDry)
		if recDry.Code != http.StatusOK || rawCaptured != string(rawDry) {
			t.Fatalf("dry-run mutated body or failed: code=%d", recDry.Code)
		}
		if recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens") == "" || proxyMetrics.toolResultCompactedTotal.Load() != 0 {
			t.Fatalf("expected dry-run header without incrementing compacted total, header=%q count=%d",
				recDry.Header().Get("X-Babel-Dry-Run-Saved-Tokens"), proxyMetrics.toolResultCompactedTotal.Load())
		}

		upstreamStatus = http.StatusInternalServerError
		reqErr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(rawDry)))
		reqErr.Header.Set("Content-Type", "application/json")
		reqErr.Header.Set("Authorization", "Bearer k")
		recErr := httptest.NewRecorder()
		openAIProxyHandler(recErr, reqErr)
		if recErr.Code != http.StatusInternalServerError || proxyMetrics.toolResultCompactedTotal.Load() != 0 {
			t.Fatalf("expected failed upstream not to book toolResultCompactedTotal, code=%d count=%d", recErr.Code, proxyMetrics.toolResultCompactedTotal.Load())
		}
	})
}

func TestCollectToolsBlocksPolicyParityAndCacheControlAccounting(t *testing.T) {
	longDesc := strings.Repeat("Detailed operational guidance describing exact tool constraints and validation steps. ", 2)
	makeSchema := func(propName string) map[string]any {
		return map[string]any{
			"type":       "object",
			"deprecated": false,
			"properties": map[string]any{
				propName: map[string]any{
					"type":        "string",
					"description": longDesc,
				},
			},
		}
	}

	// 1. Parity across parametersJsonSchema, parameters_json_schema, functionDeclarations, and function_declarations.
	tools := []any{
		map[string]any{
			"name":                 "flat_camel",
			"description":          longDesc,
			"parametersJsonSchema": makeSchema("camel_arg"),
		},
		map[string]any{
			"name":                   "flat_snake",
			"description":            longDesc,
			"parameters_json_schema": makeSchema("snake_arg"),
		},
		map[string]any{
			"functionDeclarations": []any{
				map[string]any{
					"name":                 "gem_camel",
					"description":          longDesc,
					"parametersJsonSchema": makeSchema("decl_camel_arg"),
				},
			},
		},
		map[string]any{
			"function_declarations": []any{
				map[string]any{
					"name":                   "gem_snake",
					"description":            longDesc,
					"parameters_json_schema": makeSchema("decl_snake_arg"),
				},
			},
		},
	}

	var blocks []proxyTextBlock
	var estOrig, estComp int
	protected := collectToolsBlocksWithPolicy(context.Background(), tools, true, true, "o200k_base", &blocks, &estOrig, &estComp)
	if protected {
		t.Fatalf("expected protected=false when no cache_control marker is present")
	}
	if len(blocks) != 8 {
		t.Fatalf("expected 8 collected blocks (4 tool/decl descriptions + 4 schema property descriptions), got %d", len(blocks))
	}
	wantRoles := []string{
		"tool:flat_camel",
		"tool:flat_camel.camel_arg",
		"tool:flat_snake",
		"tool:flat_snake.snake_arg",
		"tool:gem_camel",
		"tool:gem_camel.decl_camel_arg",
		"tool:gem_snake",
		"tool:gem_snake.decl_snake_arg",
	}
	for i, wantRole := range wantRoles {
		if blocks[i].role != wantRole {
			t.Fatalf("block[%d] role=%q, want %q", i, blocks[i].role, wantRole)
		}
	}

	// Compare Gemini declarations sub-slice directly with collectGeminiToolsBlocks.
	var gemBlocks []proxyTextBlock
	var gemProt bool
	var gemOrig, gemComp int
	collectGeminiToolsBlocks(context.Background(), tools[2:], false, true, "o200k_base", &gemProt, &gemBlocks, &gemOrig, &gemComp)
	if gemProt || len(gemBlocks) != 4 {
		t.Fatalf("expected collectGeminiToolsBlocks to collect 4 blocks, got len=%d prot=%v", len(gemBlocks), gemProt)
	}
	for i := range gemBlocks {
		if gemBlocks[i].role != blocks[4+i].role {
			t.Fatalf("gemini parity mismatch at %d: %q vs %q", i, gemBlocks[i].role, blocks[4+i].role)
		}
	}

	// Mutating collected blocks updates the underlying descriptions in place.
	blocks[1].apply("short camel prop")
	blocks[5].apply("short decl camel prop")
	if got := tools[0].(map[string]any)["parametersJsonSchema"].(map[string]any)["properties"].(map[string]any)["camel_arg"].(map[string]any)["description"]; got != "short camel prop" {
		t.Fatalf("expected flat parametersJsonSchema description updated via apply, got %v", got)
	}
	if got := tools[2].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)["parametersJsonSchema"].(map[string]any)["properties"].(map[string]any)["decl_camel_arg"].(map[string]any)["description"]; got != "short decl camel prop" {
		t.Fatalf("expected functionDeclarations parametersJsonSchema description updated via apply, got %v", got)
	}

	// 2. cache_control on tools[1] protects tools[0..1] while accounting their tokens in estOrig/estComp,
	//    and still collects tools[2..].
	cachedTools := []any{
		map[string]any{
			"name":                 "cached_0",
			"description":          longDesc,
			"parametersJsonSchema": makeSchema("arg0"),
		},
		map[string]any{
			"name":          "cached_1",
			"cache_control": map[string]any{"type": "ephemeral"},
			"description":   longDesc,
			"input_schema":  makeSchema("arg1"),
		},
		map[string]any{
			"functionDeclarations": []any{
				map[string]any{
					"name":                   "trailing_uncached",
					"description":            longDesc,
					"parameters_json_schema": makeSchema("arg2"),
				},
			},
		},
	}
	var cBlocks []proxyTextBlock
	var cOrig, cComp int
	cProtected := collectToolsBlocksWithPolicy(context.Background(), cachedTools, true, true, "o200k_base", &cBlocks, &cOrig, &cComp)
	if !cProtected || len(cBlocks) != 2 {
		t.Fatalf("expected protected=true and 2 trailing blocks after cache_control, got protected=%v len=%d", cProtected, len(cBlocks))
	}
	if cBlocks[0].role != "tool:trailing_uncached" || cBlocks[1].role != "tool:trailing_uncached.arg2" {
		t.Fatalf("unexpected trailing block roles: %q, %q", cBlocks[0].role, cBlocks[1].role)
	}
	var expectedPrefixOrig, expectedPrefixComp int
	estimateToolsDescriptionsTokensWithContext(context.Background(), cachedTools[:2], "o200k_base", &expectedPrefixOrig, &expectedPrefixComp)
	if cOrig != expectedPrefixOrig || cComp != expectedPrefixComp || cOrig <= 0 {
		t.Fatalf("expected cached prefix tools accounted in estOrig/estComp (%d,%d), got (%d,%d)", expectedPrefixOrig, expectedPrefixComp, cOrig, cComp)
	}

	// 3. maxProxyCollectedBlocks cap stops cleanly mid-functionDeclarations.
	manyDecls := make([]any, 0, maxProxyCollectedBlocks+20)
	for i := 0; i < maxProxyCollectedBlocks+20; i++ {
		manyDecls = append(manyDecls, map[string]any{
			"name":        fmt.Sprintf("fn_%03d", i),
			"description": longDesc,
		})
	}
	var capBlocks []proxyTextBlock
	var capOrig, capComp int
	_ = collectToolsBlocksWithPolicy(context.Background(), []any{map[string]any{"functionDeclarations": manyDecls}}, false, true, "o200k_base", &capBlocks, &capOrig, &capComp)
	if len(capBlocks) != maxProxyCollectedBlocks {
		t.Fatalf("expected collected blocks capped at %d, got %d", maxProxyCollectedBlocks, len(capBlocks))
	}
}

func TestEpochPrefixStabilityAcrossAllProtocols(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyDryRun = false
	proxyValidationCacheTTL = 0
	proxyNegativeCacheTTL = 0
	proxyAsyncWarmup = false
	proxySkipCacheControl = true
	proxyCompressToolResults = true
	proxyToolResultDistill = "epoch"
	proxyToolResultKeepRecent = 2
	proxyLocalFastPath = true
	proxyPolicyMu.Unlock()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 120, "input_tokens": 120},
		})
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {
				Name:          "default",
				BaseURL:       upstream.URL + "/v1/chat/completions",
				UpstreamURL:   upstream.URL,
				APIKey:        "k",
				Model:         "gpt-4o-mini",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	makeLargeGo := func(tag string, lines int) string {
		var b strings.Builder
		b.WriteString("1: package epochtest\n")
		for i := 2; i <= lines; i++ {
			if i%35 == 0 {
				fmt.Fprintf(&b, "%d: func %sStep%d(ctx string, n int) error {\n", i, tag, i)
			} else if i%35 == 34 {
				fmt.Fprintf(&b, "%d: }\n", i)
			} else {
				fmt.Fprintf(&b, "%d:     _ = \"%s_payload_line_%d_with_diagnostic_details\"\n", i, tag, i)
			}
		}
		return b.String()
	}
	dupOutput := makeLargeGo("dup", 140)
	prettyANSIOutput := "\x1b[32m{\n  \"status\": \"ok\",\n  \"suite\": \"epoch_uncommitted_check\",\n  \"details\": \"Must stay verbatim before epoch commit so Turn N and Turn N+1 never mutate twice.\"\n}\x1b[0m"

	// Turns 1..10 outputs: dupOutput appears in Turn 1 (Epoch 1), Turn 5 (keep_recent on T5, uncommitted on T6-T8, Epoch 2 on T9),
	// Turn 7 (uncommitted on T8, Epoch 2 on T9), and Turn 10 (keep_recent on T10).
	// prettyANSIOutput appears in Turn 6 (uncommitted on T7-T8, Epoch 2 on T9).
	turnOutputs := []string{
		dupOutput,                   // 1 (Epoch 1)
		makeLargeGo("unique2", 141), // 2 (Epoch 1)
		makeLargeGo("unique3", 142), // 3 (Epoch 1)
		makeLargeGo("unique4", 143), // 4 (Epoch 1)
		dupOutput,                   // 5 (Epoch 2)
		prettyANSIOutput,            // 6 (Epoch 2)
		dupOutput,                   // 7 (Epoch 2)
		makeLargeGo("unique8", 144), // 8 (Epoch 2)
		makeLargeGo("unique9", 145), // 9 (uncommitted on T10)
		dupOutput,                   // 10 (keep_recent on T10)
	}

	sendTurn := func(t *testing.T, proto string, nTurns int) []string {
		t.Helper()
		var body []byte
		var route string
		var handler http.HandlerFunc
		var headers = map[string]string{"Content-Type": "application/json", "X-Babel-Tool-Result-Distill": "epoch"}

		switch proto {
		case "openai_chat":
			msgs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("c%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": "read_file", "arguments": "{}"}}}},
					map[string]any{"role": "tool", "tool_call_id": cid, "content": turnOutputs[i]},
				)
			}
			body, _ = json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
			route = "/v1/chat/completions"
			headers["Authorization"] = "Bearer k"
			handler = openAIProxyHandler
		case "openai_responses":
			inputs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("r%d", i+1)
				inputs = append(inputs,
					map[string]any{"type": "function_call", "call_id": cid, "name": "read_file", "arguments": "{}"},
					map[string]any{"type": "function_call_output", "call_id": cid, "output": turnOutputs[i]},
				)
			}
			body, _ = json.Marshal(map[string]any{"model": "gpt-5", "input": inputs})
			route = "/v1/responses"
			headers["Authorization"] = "Bearer k"
			handler = openAIResponsesProxyHandler
		case "anthropic":
			msgs := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				cid := fmt.Sprintf("a%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": cid, "name": "read_file", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": cid, "content": turnOutputs[i]}}},
				)
			}
			body, _ = json.Marshal(map[string]any{"model": "claude-sonnet-4", "messages": msgs})
			route = "/v1/messages"
			headers["x-api-key"] = "ant-k"
			handler = anthropicProxyHandler
		case "gemini":
			contents := make([]any, 0, nTurns*2)
			for i := 0; i < nTurns; i++ {
				contents = append(contents,
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": turnOutputs[i]}}}}},
				)
			}
			body, _ = json.Marshal(map[string]any{"contents": contents})
			route = "/v1beta/models/gemini-2.5-flash:generateContent"
			headers["x-goog-api-key"] = "gem-k"
			handler = geminiRouteHandler
		}

		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s turn=%d status=%d body=%s", proto, nTurns, rec.Code, rec.Body.String())
		}

		outs := make([]string, 0, nTurns)
		switch proto {
		case "openai_chat":
			for _, raw := range captured["messages"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "tool" {
					outs = append(outs, m["content"].(string))
				}
			}
		case "openai_responses":
			for _, raw := range captured["input"].([]any) {
				m := raw.(map[string]any)
				if m["type"] == "function_call_output" {
					outs = append(outs, m["output"].(string))
				}
			}
		case "anthropic":
			for _, raw := range captured["messages"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "user" {
					parts := m["content"].([]any)
					outs = append(outs, parts[0].(map[string]any)["content"].(string))
				}
			}
		case "gemini":
			for _, raw := range captured["contents"].([]any) {
				m := raw.(map[string]any)
				if m["role"] == "user" {
					parts := m["parts"].([]any)
					outs = append(outs, parts[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string))
				}
			}
		}
		return outs
	}

	for _, proto := range []string{"openai_chat", "openai_responses", "anthropic", "gemini"} {
		t.Run(proto, func(t *testing.T) {
			resetToolResultMemoCache()

			// Turn 4: 3 old batches (<4), 1 keep_recent -> ALL 4 outputs must remain verbatim (no localCompressToolResult fallback).
			t4 := sendTurn(t, proto, 4)
			for i := 0; i < 4; i++ {
				if t4[i] != turnOutputs[i] {
					t.Fatalf("%s Turn 4 batch[%d] mutated before epoch 1 commit: got %q", proto, i, t4[i])
				}
			}

			// Turn 5: Epoch 1 (batches 0..3) commits! Batch 4 (dupOutput) is in keep_recent.
			// Batch 0 (dupOutput) must NOT reference batch 4 (keep_recent); it becomes the canonical anchor.
			t5 := sendTurn(t, proto, 5)
			if !strings.Contains(t5[0], "[Babel 历史工具输出蒸馏：保留首尾与结构签名") {
				t.Fatalf("%s Turn 5 expected batch[0] structurally distilled as canonical anchor (not referencing keep_recent), got %q", proto, t5[0])
			}
			if t5[4] != turnOutputs[4] {
				t.Fatalf("%s Turn 5 expected keep_recent batch[4] verbatim", proto)
			}

			// Turns 6, 7, 8: Epoch 1 (batches 0..3) MUST remain 100% byte-identical; uncommitted batches 4..6 MUST remain verbatim!
			t6 := sendTurn(t, proto, 6)
			t7 := sendTurn(t, proto, 7)
			t8 := sendTurn(t, proto, 8)
			for turnNum, outs := range map[int][]string{6: t6, 7: t7, 8: t8} {
				for i := 0; i < 4; i++ {
					if outs[i] != t5[i] {
						t.Fatalf("%s Turn %d mutated committed Epoch 1 batch[%d]:\nwant=%q\ngot =%q", proto, turnNum, i, t5[i], outs[i])
					}
				}
				for i := 4; i < turnNum; i++ {
					if outs[i] != turnOutputs[i] {
						t.Fatalf("%s Turn %d mutated uncommitted/recent batch[%d] before Epoch 2 commit: got %q", proto, turnNum, i, outs[i])
					}
				}
			}

			// Turn 9: Epoch 2 (batches 4..7) commits!
			// Epoch 1 (0..3) MUST stay 100% byte-identical to Turn 5!
			// Epoch 2 batches 4 & 6 (dupOutput) MUST reference earlier canonical turn=1 (not vice versa),
			// and batch 5 (prettyANSIOutput) compacts ONCE at Epoch 2 commit.
			t9 := sendTurn(t, proto, 9)
			for i := 0; i < 4; i++ {
				if t9[i] != t5[i] {
					t.Fatalf("%s Turn 9 mutated committed Epoch 1 batch[%d]:\nwant=%q\ngot =%q", proto, i, t5[i], t9[i])
				}
			}
			for _, dupIdx := range []int{4, 6} {
				if !strings.Contains(t9[dupIdx], "[Babel 历史工具输出蒸馏：与较早") || !strings.Contains(t9[dupIdx], "turn=1") {
					t.Fatalf("%s Turn 9 expected batch[%d] to reference earlier canonical turn=1, got %q", proto, dupIdx, t9[dupIdx])
				}
			}
			if t9[5] == turnOutputs[5] || strings.Contains(t9[5], "\x1b[") {
				t.Fatalf("%s Turn 9 expected batch[5] compacted once at Epoch 2 commit, got %q", proto, t9[5])
			}

			// Turn 10: dupOutput arrives in keep_recent again; BOTH Epoch 1 and Epoch 2 (batches 0..7) MUST remain 100% byte-identical!
			t10 := sendTurn(t, proto, 10)
			for i := 0; i < 8; i++ {
				if t10[i] != t9[i] {
					t.Fatalf("%s Turn 10 mutated committed Epoch batch[%d]:\nwant=%q\ngot =%q", proto, i, t9[i], t10[i])
				}
			}
			if t10[8] != turnOutputs[8] || t10[9] != turnOutputs[9] {
				t.Fatalf("%s Turn 10 expected uncommitted batch[8] and keep_recent batch[9] verbatim", proto)
			}
		})
	}
}

func TestCompressToolDescriptionsNoDoubleCountAndSinglePassCOW(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyMinRunes = 150
	proxyAsyncWarmup = false
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyCompressToolDescriptions = true
	proxyPolicyMu.Unlock()

	const enc = "o200k_base"
	// 80+ rune description with redundant spaces (compiled by compileProxyBlocksWithPolicy via local fast path).
	bloatedDesc := "Read   contents   of   a   local   repository   file   with   explicit   line   offsets   and   bounds   checks."
	compDesc, changed := localCompactToolDescription(bloatedDesc)
	if !changed {
		t.Fatalf("expected bloatedDesc to compact locally")
	}
	descBeforeTok := countProxyTokens(bloatedDesc, enc)
	descAfterTok := countProxyTokens(compDesc, enc)
	wantDescSaved := descBeforeTok - descAfterTok
	if wantDescSaved <= 0 {
		t.Fatalf("expected positive token savings for bloatedDesc")
	}

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("compiler LLM should not be called when local fast path or broken CB handles it")
	}))
	defer compiler.Close()
	compilerCB = newCircuitBreaker(1, time.Hour)
	compilerCB.RecordFailure()

	var upstreamBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&upstreamBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 50},
		})
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", BaseURL: compiler.URL, UpstreamOpenAI: upstream.URL, APIKey: "k", Model: "m", TokenEncoding: enc},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Case 1: Tool with >=60-rune description and clean schema (no prunable boilerplate).
	// Neither live nor dry-run may double-count tool description in origTokens / savedTokens.
	cleanToolsPayload, _ := json.Marshal(map[string]any{
		"model": "gpt-4o-mini",
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "read_file",
					"description": bloatedDesc,
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"path": map[string]any{"type": "string"}},
					},
				},
			},
		},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})

	for _, dry := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(cleanToolsPayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-k")
		req.Header.Set("X-Babel-Compress-Tool-Descriptions", "1")
		if dry {
			req.Header.Set("X-Babel-Dry-Run", "true")
		}
		rec := httptest.NewRecorder()
		newServerMux().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("dry=%v status=%d body=%s", dry, rec.Code, rec.Body.String())
		}
		if dry {
			gotSaved, _ := strconv.Atoi(rec.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
			if gotSaved != wantDescSaved {
				t.Fatalf("dry-run double-counted description savings: got=%d want=%d", gotSaved, wantDescSaved)
			}
		} else {
			gotOrig, _ := strconv.Atoi(rec.Header().Get("X-Babel-Original-Tokens"))
			gotSaved, _ := strconv.Atoi(rec.Header().Get("X-Babel-Saved-Tokens"))
			if gotOrig != descBeforeTok || gotSaved != wantDescSaved {
				t.Fatalf("live mode double-counted tool orig/saved: got (%d,%d), want (%d,%d)", gotOrig, gotSaved, descBeforeTok, wantDescSaved)
			}
		}
	}

	// Case 2: COW measurePrunedToolsDetailsWithOptions leaves caller maps/slices untouched when cloneFirst=true.
	origSchema := map[string]any{
		"type":       "object",
		"deprecated": false,
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": bloatedDesc, "readOnly": false},
		},
	}
	toolsCOW := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": bloatedDesc,
				"parameters":  origSchema,
			},
		},
	}
	origTok, savedTok, _, _, ok := measurePrunedToolsDetailsWithOptions(toolsCOW, true, true, true, enc, false)
	if !ok || savedTok <= 0 || origTok <= savedTok {
		t.Fatalf("expected positive COW pruning result, got ok=%v orig=%d saved=%d", ok, origTok, savedTok)
	}
	if _, stillHasDep := origSchema["deprecated"]; !stillHasDep {
		t.Fatalf("expected cloneFirst=true COW pruning not to mutate caller schema")
	}
	if got := toolsCOW[0].(map[string]any)["function"].(map[string]any)["description"]; got != bloatedDesc {
		t.Fatalf("expected cloneFirst=true COW pruning not to mutate caller tool description")
	}
}

func TestNestedToolCacheControlProtection(t *testing.T) {
	longDesc := strings.Repeat("Validate request schema and enforce strict authorization boundaries. ", 4)
	makeBloatedTool := func(name string) map[string]any {
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": longDesc,
				"parameters": map[string]any{
					"type":       "object",
					"deprecated": false,
					"properties": map[string]any{
						"id": map[string]any{"type": "string", "description": longDesc},
					},
				},
			},
		}
	}

	// 1. OpenAI-compat tools[1].function.cache_control protects tools[0..1].
	oaiTools := []any{
		makeBloatedTool("cached_0"),
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":          "cached_1",
				"description":   longDesc,
				"cache_control": map[string]any{"type": "ephemeral"},
				"parameters": map[string]any{
					"type":       "object",
					"deprecated": false,
				},
			},
		},
		makeBloatedTool("uncached_2"),
	}
	if got := lastCachedToolIndex(oaiTools); got != 1 {
		t.Fatalf("lastCachedToolIndex(oaiTools) = %d, want 1", got)
	}
	var blocks []proxyTextBlock
	var origTok, compTok int
	protected := collectToolsBlocksWithPolicy(context.Background(), oaiTools, true, true, "o200k_base", &blocks, &origTok, &compTok)
	if !protected || len(blocks) != 2 {
		t.Fatalf("expected protected=true and 2 trailing blocks, got protected=%v len=%d", protected, len(blocks))
	}
	if blocks[0].role != "tool:uncached_2" {
		t.Fatalf("expected trailing block tool:uncached_2, got %q", blocks[0].role)
	}
	if pruneToolsListSchemas(oaiTools, true) {
		// Only uncached_2 should be pruned; cached_0 and cached_1 must retain "deprecated": false.
		if _, ok := oaiTools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["deprecated"]; !ok {
			t.Fatal("cached_0 before function.cache_control was mutated")
		}
		if _, ok := oaiTools[1].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["deprecated"]; !ok {
			t.Fatal("cached_1 with function.cache_control was mutated")
		}
		if _, ok := oaiTools[2].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["deprecated"]; ok {
			t.Fatal("expected trailing uncached_2 to be pruned")
		}
	} else {
		t.Fatal("expected pruneToolsListSchemas to prune trailing uncached_2")
	}

	// 2. Gemini functionDeclarations / function_declarations nested cache_control protects tools[0..i].
	for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
		gemTools := []any{
			map[string]any{
				declKey: []any{
					map[string]any{"name": "g0", "description": longDesc},
					map[string]any{"name": "g1", "description": longDesc, "cache_control": map[string]any{"type": "ephemeral"}},
				},
			},
			map[string]any{
				declKey: []any{
					map[string]any{"name": "g2", "description": longDesc},
				},
			},
		}
		if got := lastCachedToolIndex(gemTools); got != 0 {
			t.Fatalf("%s: lastCachedToolIndex = %d, want 0", declKey, got)
		}
		var gBlocks []proxyTextBlock
		var gOrig, gComp int
		gProtected := collectToolsBlocksWithPolicy(context.Background(), gemTools, true, true, "o200k_base", &gBlocks, &gOrig, &gComp)
		if !gProtected || len(gBlocks) != 1 || gBlocks[0].role != "tool:g2" {
			t.Fatalf("%s: expected protected=true and only tool:g2, got protected=%v blocks=%+v", declKey, gProtected, gBlocks)
		}
	}
}

func TestProxySchemaDefsGCAndOpenAPINoiseAndConditionalWalk(t *testing.T) {
	makeRichSchema := func() map[string]any {
		return map[string]any{
			"$schema":  "https://json-schema.org/draft/2020-12/schema",
			"$id":      "https://example.com/order.schema.json",
			"$anchor":  "unused_root_anchor",
			"x-gen":    "pydantic-v2",
			"type":     "object",
			"required": []any{"order"},
			"properties": map[string]any{
				"order": map[string]any{"$ref": "#/$defs/Order"},
				"x-request-id": map[string]any{
					"type":        "string",
					"default":     nil,
					"enum":        []any{},
					"x-sensitive": true,
				},
				"nullable_note": map[string]any{
					"type":    []any{"string", "null"},
					"default": nil,
				},
				"legacy_nullable": map[string]any{
					"type":     "string",
					"nullable": true,
					"default":  nil,
				},
				"ref_anchor": map[string]any{
					"$ref": "#kept_anchor",
				},
			},
			"if": map[string]any{
				"properties": map[string]any{
					"mode": map[string]any{"description": "Conditional if branch description that is long enough to be collected as a block."},
				},
			},
			"then": map[string]any{
				"description": "Conditional then branch description that is long enough to be collected as a block.",
			},
			"else": map[string]any{
				"description": "Conditional else branch description that is long enough to be collected as a block.",
			},
			"not": map[string]any{
				"description": "Conditional not branch description that is long enough to be collected as a block.",
			},
			"contains": map[string]any{
				"description": "Array contains branch description that is long enough to be collected as a block.",
			},
			"propertyNames": map[string]any{
				"description": "PropertyNames branch description that is long enough to be collected as a block.",
			},
			"$defs": map[string]any{
				"Order": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"item": map[string]any{"$ref": "#/$defs/Item"},
					},
				},
				"Item": map[string]any{
					"type":    "string",
					"$anchor": "kept_anchor",
				},
				"UnusedDef": map[string]any{
					"type": "string",
				},
			},
			"definitions": map[string]any{
				"AllUnused": map[string]any{"type": "integer"},
			},
		}
	}

	// 1. walkSchemaDescriptionNodes traverses not/if/then/else/contains/propertyNames.
	walkSchema := makeRichSchema()
	var blocks []proxyTextBlock
	var origTok, compTok int
	collectSchemaBlocksDepthWithMinRunes(context.Background(), "tool:order", walkSchema, "o200k_base", 20, 0, &blocks, &origTok, &compTok)
	seenRoles := make(map[string]bool, len(blocks))
	for _, b := range blocks {
		seenRoles[b.role] = true
	}
	for _, wantRole := range []string{
		"tool:order.if.mode",
		"tool:order.then",
		"tool:order.else",
		"tool:order.not",
		"tool:order.contains",
		"tool:order.propertyNames",
	} {
		if !seenRoles[wantRole] {
			t.Fatalf("expected walkSchemaDescriptionNodes to collect %q, got roles=%v", wantRole, seenRoles)
		}
	}

	// 2. COW and InPlace+Undo both GC unreferenced $defs/definitions and prune OpenAPI noise.
	cowOrig := makeRichSchema()
	cowPruned, changed := pruneJSONSchemaCOW(cowOrig, 0, false)
	if !changed {
		t.Fatal("expected pruneJSONSchemaCOW to mutate schema")
	}
	if _, ok := cowOrig["$id"]; !ok {
		t.Fatal("pruneJSONSchemaCOW mutated original map")
	}

	inPlace := makeRichSchema()
	if !hasPrunableProxySchemaNode(inPlace, 0, false, computeSchemaReachability(inPlace)) {
		t.Fatal("expected hasPrunableProxySchemaNode to detect $defs GC / OpenAPI noise")
	}
	var undo []schemaUndoEntry
	pruneJSONSchemaInPlace(inPlace, 0, false, &undo)
	if len(undo) == 0 {
		t.Fatal("expected pruneJSONSchemaInPlace to record undo entries")
	}
	if !reflect.DeepEqual(cowPruned, inPlace) {
		t.Fatalf("COW vs InPlace mismatch:\nCOW=%#v\nInPlace=%#v", cowPruned, inPlace)
	}
	if hasPrunableProxySchemaNode(inPlace, 0, false, computeSchemaReachability(inPlace)) {
		t.Fatal("expected pruned schema to be idempotent (no remaining prunable nodes)")
	}

	// Verify semantic preservations & GC results.
	if _, ok := inPlace["$id"]; ok {
		t.Fatal("expected $id to be pruned")
	}
	if _, ok := inPlace["$anchor"]; ok {
		t.Fatal("expected unreferenced $anchor to be pruned")
	}
	if _, ok := inPlace["x-gen"]; ok {
		t.Fatal("expected x-gen vendor extension to be pruned")
	}
	if _, ok := inPlace["definitions"]; ok {
		t.Fatal("expected all-unreferenced definitions bucket to be deleted")
	}
	defs := inPlace["$defs"].(map[string]any)
	if _, ok := defs["UnusedDef"]; ok {
		t.Fatal("expected UnusedDef to be GC'd")
	}
	if _, ok := defs["Order"]; !ok {
		t.Fatal("expected directly referenced Order to be kept")
	}
	itemDef := defs["Item"].(map[string]any)
	if itemDef["$anchor"] != "kept_anchor" {
		t.Fatalf("expected referenced $anchor 'kept_anchor' to be preserved, got %v", itemDef["$anchor"])
	}
	props := inPlace["properties"].(map[string]any)
	xReqID, ok := props["x-request-id"].(map[string]any)
	if !ok {
		t.Fatal("property named x-request-id inside properties must NOT be deleted")
	}
	if _, hasDef := xReqID["default"]; hasDef {
		t.Fatal("expected redundant default:null on non-nullable x-request-id to be pruned")
	}
	if _, hasEnum := xReqID["enum"]; hasEnum {
		t.Fatal("expected empty enum on x-request-id to be pruned")
	}
	if _, hasXSens := xReqID["x-sensitive"]; hasXSens {
		t.Fatal("expected x-sensitive schema extension to be pruned")
	}
	if v, ok := props["nullable_note"].(map[string]any)["default"]; !ok || v != nil {
		t.Fatal("expected default:null on nullable type:['string','null'] to be preserved")
	}
	if v, ok := props["legacy_nullable"].(map[string]any)["default"]; !ok || v != nil {
		t.Fatal("expected default:null on nullable:true to be preserved")
	}

	// Verify rollbackSchemaUndo restores the exact original schema.
	rollbackSchemaUndo(undo)
	if !reflect.DeepEqual(inPlace, cowOrig) {
		t.Fatalf("rollbackSchemaUndo did not restore original schema:\ngot=%#v\nwant=%#v", inPlace, cowOrig)
	}
}
