package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
