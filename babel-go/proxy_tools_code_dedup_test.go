package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func buildProxyTestGoSpan(prefix string, startLine, count int, style string) string {
	var b strings.Builder
	for i := 0; i < count; i++ {
		ln := startLine + i
		var code string
		switch {
		case i == 0:
			code = fmt.Sprintf("func %sVerify(ctx context.Context, token string) error {", prefix)
		case i == count-1:
			code = "}"
		default:
			code = fmt.Sprintf("\tif err := check%sRule%02d(ctx, token); err != nil { return err }", prefix, i)
		}
		switch style {
		case "arrow":
			fmt.Fprintf(&b, "%6d→%s\n", ln, code)
		case "colon":
			fmt.Fprintf(&b, "%d: %s\n", ln, code)
		default:
			fmt.Fprintf(&b, "%d\t%s\n", ln, code)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func TestProxyCodeBlockDedupAcrossAllProtocolsAndSafetyRules(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	proxyPolicyMu.Lock()
	proxyCompressToolResults = true
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyToolResultKeepRecent = 2
	proxyToolResultDistill = "off"
	proxyAsyncWarmup = false
	proxyValidationCacheTTL = 10 * time.Minute
	proxyPolicyMu.Unlock()

	fooTab := buildProxyTestGoSpan("JWTAuth", 10, 16, "tab")
	barTab := buildProxyTestGoSpan("KeyStore", 1, 12, "tab")
	fooRead := buildProxyTestGoSpan("JWTAuth", 10, 16, "arrow")
	fooReadEdited := strings.Replace(fooRead, "Rule05", "Rule99", 1)

	exploreTurn1 := "## internal/auth/jwt.go\n" + fooTab + "\n\n## internal/auth/store.go\n" + barTab

	var captured map[string]any
	var rawCaptured string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rawCaptured = string(b)
		_ = json.Unmarshal(b, &captured)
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
				Name:              "default",
				BaseURL:           upstream.URL + "/v1/chat/completions",
				UpstreamURL:       upstream.URL,
				UpstreamOpenAI:    upstream.URL,
				UpstreamAnthropic: upstream.URL,
				UpstreamGemini:    upstream.URL,
				APIKey:            "k",
				Model:             "gpt-4o-mini",
				TokenEncoding:     "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	assertFoldedExplore := func(t *testing.T, proto, olderOut, newerOut string) {
		t.Helper()
		if !strings.Contains(olderOut, "[babel-ref: duplicate code block (internal/auth/jwt.go:10-25, 16 lines, sha256:") ||
			!strings.Contains(olderOut, "shown verbatim in turn 2 — do not re-read]") {
			t.Fatalf("%s expected partial code-block back-ref to turn 2, got:\n%s", proto, olderOut)
		}
		if !strings.Contains(olderOut, "KeyStoreVerify") {
			t.Fatalf("%s expected non-duplicate bar.go section preserved verbatim:\n%s", proto, olderOut)
		}
		if strings.Contains(olderOut, "JWTAuthVerify") {
			t.Fatalf("%s expected duplicated JWTAuthVerify body folded:\n%s", proto, olderOut)
		}
		if newerOut != fooRead {
			t.Fatalf("%s expected keep_recent Read output kept 100%% verbatim, got:\n%s", proto, newerOut)
		}
	}

	t.Run("openai_chat_partial_overlap_and_1byte_edit_and_dryrun", func(t *testing.T) {
		chatRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "codegraph_explore", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": exploreTurn1},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "Read", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": fooRead},
			},
		})

		// Dry-run must observe positive savings without mutating request bytes.
		dryReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatRaw))
		dryReq.Header.Set("Content-Type", "application/json")
		dryReq.Header.Set("Authorization", "Bearer user-key")
		dryReq.Header.Set("X-Babel-Dry-Run", "true")
		dryRec := httptest.NewRecorder()
		openAIProxyHandler(dryRec, dryReq)
		if dryRec.Code != http.StatusOK || rawCaptured != string(chatRaw) {
			t.Fatalf("dry-run mutated request bytes or failed: code=%d", dryRec.Code)
		}
		drySaved, _ := strconv.Atoi(dryRec.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
		if drySaved <= 0 {
			t.Fatalf("expected positive dry-run saved tokens from code-block dedup, got %q", dryRec.Header().Get("X-Babel-Dry-Run-Saved-Tokens"))
		}

		// Live mode folds Turn 1's foo.go pointing forward to Turn 2 while keeping bar.go and Turn 2 verbatim.
		liveReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatRaw))
		liveReq.Header.Set("Content-Type", "application/json")
		liveReq.Header.Set("Authorization", "Bearer user-key")
		liveRec := httptest.NewRecorder()
		openAIProxyHandler(liveRec, liveReq)
		if liveRec.Code != http.StatusOK {
			t.Fatalf("live chat status=%d body=%s", liveRec.Code, liveRec.Body.String())
		}
		msgs := captured["messages"].([]any)
		assertFoldedExplore(t, "openai_chat", msgs[1].(map[string]any)["content"].(string), msgs[3].(map[string]any)["content"].(string))

		// 1-byte edit in Turn 2 Read MUST prevent folding completely.
		editedRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "codegraph_explore", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": exploreTurn1},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "Read", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": fooReadEdited},
			},
		})
		editReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(editedRaw))
		editReq.Header.Set("Content-Type", "application/json")
		editReq.Header.Set("Authorization", "Bearer user-key")
		editRec := httptest.NewRecorder()
		openAIProxyHandler(editRec, editReq)
		if editRec.Code != http.StatusOK {
			t.Fatalf("edited chat status=%d", editRec.Code)
		}
		editMsgs := captured["messages"].([]any)
		if strings.Contains(editMsgs[1].(map[string]any)["content"].(string), "[babel-ref:") {
			t.Fatalf("Rule 2 violated: 1-byte edited code block was folded:\n%s", editMsgs[1].(map[string]any)["content"])
		}
	})

	t.Run("openai_responses_anthropic_and_gemini_partial_overlap", func(t *testing.T) {
		// OpenAI Responses
		respRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "r1", "name": "codegraph_explore", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "r1", "output": exploreTurn1},
				map[string]any{"type": "function_call", "call_id": "r2", "name": "Read", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "r2", "output": fooRead},
			},
		})
		rReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respRaw))
		rReq.Header.Set("Content-Type", "application/json")
		rReq.Header.Set("Authorization", "Bearer user-key")
		rRec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rRec, rReq)
		if rRec.Code != http.StatusOK {
			t.Fatalf("responses status=%d body=%s", rRec.Code, rRec.Body.String())
		}
		rInputs := captured["input"].([]any)
		assertFoldedExplore(t, "openai_responses", rInputs[1].(map[string]any)["output"].(string), rInputs[3].(map[string]any)["output"].(string))

		// Anthropic Messages
		anthRaw, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet-4",
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "codegraph_explore", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": exploreTurn1}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "Read", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": fooRead}}},
			},
		})
		aReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthRaw))
		aReq.Header.Set("Content-Type", "application/json")
		aReq.Header.Set("x-api-key", "ant-key")
		aRec := httptest.NewRecorder()
		anthropicProxyHandler(aRec, aReq)
		if aRec.Code != http.StatusOK {
			t.Fatalf("anthropic status=%d body=%s", aRec.Code, aRec.Body.String())
		}
		aMsgs := captured["messages"].([]any)
		aOut1 := aMsgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		aOut2 := aMsgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		assertFoldedExplore(t, "anthropic", aOut1, aOut2)

		// Gemini v1beta
		gemRaw, _ := json.Marshal(map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "codegraph_explore", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "codegraph_explore", "response": map[string]any{"output": exploreTurn1}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "Read", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "Read", "response": map[string]any{"output": fooRead}}}}},
			},
		})
		gReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(gemRaw))
		gReq.Header.Set("Content-Type", "application/json")
		gReq.Header.Set("x-goog-api-key", "gem-key")
		gRec := httptest.NewRecorder()
		geminiRouteHandler(gRec, gReq)
		if gRec.Code != http.StatusOK {
			t.Fatalf("gemini status=%d body=%s", gRec.Code, gRec.Body.String())
		}
		gContents := captured["contents"].([]any)
		gOut1 := gContents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		gOut2 := gContents[3].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
		assertFoldedExplore(t, "gemini", gOut1, gOut2)
	})

	t.Run("cache_control_prefix_protected_and_uncached_turn_folds_backward", func(t *testing.T) {
		cachedPrefixTurn1 := "## internal/auth/jwt.go\n" + fooTab
		recentTurn3 := "## internal/metrics/sink.go\n" + buildProxyTestGoSpan("MetricsSink", 1, 10, "tab")

		anthCCRaw, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet-4",
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "t1",
						"content": []any{
							map[string]any{"type": "text", "text": cachedPrefixTurn1, "cache_control": map[string]any{"type": "ephemeral"}},
						},
					},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t2", "name": "codegraph_explore", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": exploreTurn1},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t3", "name": "Read", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t3", "content": recentTurn3},
				}},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthCCRaw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "ant-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("anthropic cache_control status=%d body=%s", rec.Code, rec.Body.String())
		}
		msgs := captured["messages"].([]any)
		gotT1 := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		gotT2 := msgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
		gotT3 := msgs[5].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)

		if gotT1 != cachedPrefixTurn1 {
			t.Fatalf("CRITICAL: cache_control prefix Turn 1 was mutated!")
		}
		if !strings.Contains(gotT2, "[babel-ref: duplicate code block (internal/auth/jwt.go:10-25, 16 lines, sha256:") ||
			!strings.Contains(gotT2, "shown verbatim in turn 1 — do not re-read]") ||
			!strings.Contains(gotT2, "KeyStoreVerify") {
			t.Fatalf("expected uncached Turn 2 to fold backward pointing to cached Turn 1 while keeping bar.go:\n%s", gotT2)
		}
		if gotT3 != recentTurn3 {
			t.Fatalf("expected keep_recent Turn 3 untouched")
		}
	})

	t.Run("env_disable_and_passthrough_disable_code_block_dedup", func(t *testing.T) {
		chatRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-4o-mini",
			"messages": []any{
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "codegraph_explore", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": exploreTurn1},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "Read", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": "c2", "content": fooRead},
			},
		})

		// 1. BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP=0 disables code-block dedup cleanly.
		t.Setenv(envProxyEnableCodeBlockDedup, "0")
		reqOff := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatRaw))
		reqOff.Header.Set("Content-Type", "application/json")
		reqOff.Header.Set("Authorization", "Bearer user-key")
		recOff := httptest.NewRecorder()
		openAIProxyHandler(recOff, reqOff)
		if recOff.Code != http.StatusOK {
			t.Fatalf("env off status=%d", recOff.Code)
		}
		msgsOff := captured["messages"].([]any)
		if strings.Contains(msgsOff[1].(map[string]any)["content"].(string), "[babel-ref:") {
			t.Fatalf("expected BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP=0 to disable code-block dedup")
		}

		// 2. Passthrough mode never mutates bytes even when code-block dedup is enabled.
		t.Setenv(envProxyEnableCodeBlockDedup, "1")
		proxyPolicyMu.Lock()
		prevMode := proxyMode
		proxyMode = telemetry.ProxyModePassthrough
		proxyPolicyMu.Unlock()
		defer func() {
			proxyPolicyMu.Lock()
			proxyMode = prevMode
			proxyPolicyMu.Unlock()
		}()
		reqPT := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatRaw))
		reqPT.Header.Set("Content-Type", "application/json")
		reqPT.Header.Set("Authorization", "Bearer user-key")
		recPT := httptest.NewRecorder()
		openAIProxyHandler(recPT, reqPT)
		if recPT.Code != http.StatusOK || rawCaptured != string(chatRaw) {
			t.Fatalf("passthrough mode mutated request bytes or failed: code=%d", recPT.Code)
		}
	})
}

func TestBalancedPresetEnablesCodeBlockDedupWithEpochStability(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	// 1. Verify balanced preset metadata & runtime transparency wire enable_code_block_dedup=true.
	foundBalanced := false
	for _, spec := range supportedStrategyPresets() {
		if spec.ID == StrategyPresetBalanced {
			foundBalanced = true
			if enabled, _ := spec.Policy["enable_code_block_dedup"].(bool); !enabled {
				t.Fatalf("expected balanced preset Policy[enable_code_block_dedup]=true, got %+v", spec.Policy)
			}
		}
	}
	if !foundBalanced {
		t.Fatalf("missing StrategyPresetBalanced in supportedStrategyPresets()")
	}

	configureProxySpeedDefaults()
	if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
		t.Fatalf("applyStrategyPresetToRuntime(balanced): %v", err)
	}
	view := snapshotRuntimePolicyTransparency(Profile{Name: "bal", StrategyPreset: StrategyPresetBalanced})
	if view.EffectivePreset != StrategyPresetBalanced {
		t.Fatalf("expected EffectivePreset=balanced, got %q (overrides=%+v)", view.EffectivePreset, view.OverrideSources)
	}
	if enabled, _ := view.EffectivePolicy["enable_code_block_dedup"].(bool); !enabled {
		t.Fatalf("expected EffectivePolicy[enable_code_block_dedup]=true, got %+v", view.EffectivePolicy)
	}
	if src := view.OverrideSources["enable_code_block_dedup"]; src != "preset:balanced" {
		t.Fatalf("expected override source preset:balanced, got %q", src)
	}

	// Env override should take precedence and mark EffectivePreset=custom.
	t.Run("env_override_marks_custom", func(t *testing.T) {
		t.Setenv(envProxyEnableCodeBlockDedup, "off")
		vOff := snapshotRuntimePolicyTransparency(Profile{Name: "bal", StrategyPreset: StrategyPresetBalanced})
		if enabled, _ := vOff.EffectivePolicy["enable_code_block_dedup"].(bool); enabled {
			t.Fatalf("expected env override off to disable enable_code_block_dedup")
		}
		if vOff.EffectivePreset != StrategyPresetCustom {
			t.Fatalf("expected env override to mark EffectivePreset=custom, got %q", vOff.EffectivePreset)
		}
	})

	// 2. End-to-end balanced (epoch) session:
	// Epoch 1 commits on Turn 5: Turn 1 (explore foo+bar) folds foo -> verbatim Turn 3 (Read foo);
	// Epoch 1 stays 100% byte-identical on Turns 6..9;
	// Epoch 2 commits on Turn 9: Turn 6 (explore foo+baz) folds foo -> verbatim Turn 3!
	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 120},
		})
	}))
	defer upstream.Close()
	if err := writeConfigFile(Config{
		ActiveProfile: "bal",
		Profiles: map[string]Profile{
			"bal": {
				Name:           "bal",
				UpstreamOpenAI: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	fooTab := buildProxyTestGoSpan("BalancedJWT", 10, 18, "tab")
	barTab := buildProxyTestGoSpan("BalancedStore", 1, 12, "tab")
	bazTab := buildProxyTestGoSpan("BalancedAudit", 1, 12, "tab")
	fooRead := buildProxyTestGoSpan("BalancedJWT", 10, 18, "arrow")

	outputs := []string{
		"## internal/auth/jwt.go\n" + fooTab + "\n\n## internal/auth/store.go\n" + barTab, // Turn 1 (Epoch 1)
		"grep result: 3 matches in internal/auth/jwt.go",                                  // Turn 2 (Epoch 1)
		fooRead,                                  // Turn 3 (Epoch 1 anchor)
		"go test ./internal/auth/... ok (0.12s)", // Turn 4 (Epoch 1)
		"## internal/auth/jwt.go\n" + fooTab + "\n\n## internal/audit/log.go\n" + bazTab, // Turn 5 (Epoch 2)
		"grep result: 1 match in internal/audit/log.go",                                  // Turn 6 (Epoch 2)
		"go vet ./... ok",  // Turn 7 (Epoch 2)
		"git status clean", // Turn 8 (Epoch 2)
		fooRead,            // Turn 9 (keep_recent)
	}

	sendNTurns := func(n int) []string {
		msgs := make([]any, 0, n*2)
		for i := 0; i < n; i++ {
			cid := fmt.Sprintf("b%d", i+1)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": "tool", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": cid, "content": outputs[i]},
			)
		}
		raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer k")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("turn %d failed: %d %s", n, rec.Code, rec.Body.String())
		}
		var out []string
		for _, m := range captured["messages"].([]any) {
			mm := m.(map[string]any)
			if mm["role"] == "tool" {
				out = append(out, mm["content"].(string))
			}
		}
		return out
	}

	// Turn 4: Epoch 1 not yet committed -> all 4 verbatim.
	t4 := sendNTurns(4)
	for i := 0; i < 4; i++ {
		if t4[i] != outputs[i] {
			t.Fatalf("Turn 4 mutated uncommitted batch[%d]: got %q", i, t4[i])
		}
	}

	// Turn 5: Epoch 1 commits! Turn 1 folds foo.go -> Turn 3; Turn 3 stays 100% verbatim; Turn 5 (keep_recent) stays verbatim.
	t5 := sendNTurns(5)
	if !strings.Contains(t5[0], "[babel-ref: duplicate code block (internal/auth/jwt.go:10-27, 18 lines, sha256:") ||
		!strings.Contains(t5[0], "shown verbatim in turn 3 — do not re-read]") ||
		!strings.Contains(t5[0], "BalancedStoreVerify") {
		t.Fatalf("Turn 5 expected Turn 1 folded to Turn 3 while keeping bar.go:\n%s", t5[0])
	}
	if t5[2] != fooRead {
		t.Fatalf("Turn 5 expected anchor Turn 3 kept 100%% verbatim:\n%s", t5[2])
	}
	if t5[4] != outputs[4] {
		t.Fatalf("Turn 5 expected keep_recent Turn 5 verbatim")
	}

	// Turn 9: Epoch 2 commits! Epoch 1 (0..3) MUST stay 100% byte-identical to Turn 5,
	// AND Turn 5 (index 4, Epoch 2) folds foo.go -> verbatim Turn 3 while keeping baz.go!
	t9 := sendNTurns(9)
	for i := 0; i < 4; i++ {
		if t9[i] != t5[i] {
			t.Fatalf("Turn 9 broke Epoch 1 prefix stability at batch[%d]:\nwant=%q\ngot =%q", i, t5[i], t9[i])
		}
	}
	if !strings.Contains(t9[4], "[babel-ref: duplicate code block (internal/auth/jwt.go:10-27, 18 lines, sha256:") ||
		!strings.Contains(t9[4], "shown verbatim in turn 3 — do not re-read]") ||
		!strings.Contains(t9[4], "BalancedAuditVerify") {
		t.Fatalf("Turn 9 expected Epoch 2 Turn 5 folded pointing back to verbatim Turn 3:\n%s", t9[4])
	}
	if t9[8] != outputs[8] {
		t.Fatalf("Turn 9 expected keep_recent Turn 9 verbatim")
	}

	// Audit #8 regression: Epoch 2 contains an EXACT whole-string copy of Epoch 1 Turn 1
	// (which was partially code-block-folded in Epoch 1). Epoch 1 Turn 1 MUST stay 100%
	// byte-identical to Turn 5 (never retroactively reverted to verbatim!), and Epoch 2
	// Turn 5 must fold via code-block refs (foo -> turn 3, bar -> turn 1) with zero chained
	// whole-string pointer to Turn 1.
	outputsExactRepeat := append([]string(nil), outputs...)
	outputsExactRepeat[4] = outputs[0] // exact whole-string copy of raw Turn 1 in Epoch 2!

	sendExactRepeat := func(n int) []string {
		msgs := make([]any, 0, n*2)
		for i := 0; i < n; i++ {
			cid := fmt.Sprintf("r8_%d", i+1)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": "tool", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": cid, "content": outputsExactRepeat[i]},
			)
		}
		raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer k")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("audit #8 turn %d failed: %d %s", n, rec.Code, rec.Body.String())
		}
		var out []string
		for _, m := range captured["messages"].([]any) {
			mm := m.(map[string]any)
			if mm["role"] == "tool" {
				out = append(out, mm["content"].(string))
			}
		}
		return out
	}

	r5 := sendExactRepeat(5)
	r9 := sendExactRepeat(9)
	for i := 0; i < 4; i++ {
		if r9[i] != r5[i] {
			t.Fatalf("Audit #8 regression: Epoch 2 exact duplicate retroactively mutated Epoch 1 batch[%d]:\nwant=%q\ngot =%q", i, r5[i], r9[i])
		}
	}
	if strings.Contains(r9[4], "完全重复") {
		t.Fatalf("Audit #8 regression: Epoch 2 Turn 5 emitted whole-string back-ref onto partially folded Turn 1:\n%s", r9[4])
	}
	if !strings.Contains(r9[4], "internal/auth/jwt.go:10-27, 18 lines") || !strings.Contains(r9[4], "shown verbatim in turn 3") ||
		!strings.Contains(r9[4], "internal/auth/store.go:1-12, 12 lines") || !strings.Contains(r9[4], "shown verbatim in turn 1") {
		t.Fatalf("Audit #8 expected Epoch 2 Turn 5 to fold foo->turn 3 and bar->turn 1 cleanly, got:\n%s", r9[4])
	}
}

func TestBalancedPresetOversizedReadAndCodegraphSessionsCHAOS3(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_c3", "type": "message", "role": "assistant",
				"content": []map[string]any{{"type": "text", "text": "ok"}},
				"usage":   map[string]any{"input_tokens": 120, "output_tokens": 4},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 120},
		})
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "bal_c3",
		Profiles: map[string]Profile{
			"bal_c3": {
				Name:              "bal_c3",
				UpstreamOpenAI:    upstream.URL,
				UpstreamAnthropic: upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
		t.Fatalf("applyStrategyPresetToRuntime(balanced): %v", err)
	}

	// 1. 65-line (~4,711-rune) OpenAI Read/codegraph_explore/fenced session under balanced (NO cache_control).
	t.Run("openai_65line_read_codegraph_balanced_massive_lossless_dedup_and_ui7", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyMetrics.toolResultDistilledTotal.Store(0)
		clearProxyLogs()

		var plainLines []string
		plainLines = append(plainLines, "func ValidateSessionPipeline(ctx context.Context, req *AuthRequest) (*AuthDecision, error) {")
		for i := 1; i <= 63; i++ {
			plainLines = append(plainLines, fmt.Sprintf("\tif err := verifyPipelineRule%02d(ctx, req.Token, req.Scope, \"strict_rule_%02d\"); err != nil { return nil, err }", i, i))
		}
		plainLines = append(plainLines, "\treturn &AuthDecision{Allowed: true, PolicyVersion: \"v2.3\"}, nil }")

		fmtRead := func(style string) string {
			var b strings.Builder
			for i, l := range plainLines {
				switch style {
				case "arrow":
					fmt.Fprintf(&b, "%6d→%s\n", i+1, l)
				case "tab":
					fmt.Fprintf(&b, "%d\t%s\n", i+1, l)
				}
			}
			return strings.TrimSuffix(b.String(), "\n")
		}
		readArrow := fmtRead("arrow")
		readTab := fmtRead("tab")
		if len(readArrow) < 4000 {
			t.Fatalf("expected >=4000-byte 65-line Read payload, got %d", len(readArrow))
		}

		turns := make([]string, 9)
		for i := 0; i < 9; i++ {
			switch i % 3 {
			case 0:
				turns[i] = fmt.Sprintf("Step %d codegraph_explore:\n## internal/auth/pipeline.go\n%s", i+1, readTab)
			case 1:
				turns[i] = fmt.Sprintf("Step %d Read:\n%s", i+1, readArrow)
			default:
				turns[i] = fmt.Sprintf("Step %d Read recheck:\n## internal/auth/pipeline.go\n%s", i+1, readArrow)
			}
		}

		sendOpenAI := func(n int) ([]string, http.Header) {
			msgs := make([]any, 0, n*2)
			for i := 0; i < n; i++ {
				cid := fmt.Sprintf("c3_%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": "Read", "arguments": "{}"}}}},
					map[string]any{"role": "tool", "tool_call_id": cid, "content": turns[i]},
				)
			}
			raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer k")
			rec := httptest.NewRecorder()
			openAIProxyHandler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("openai turn %d status=%d body=%s", n, rec.Code, rec.Body.String())
			}
			var out []string
			for _, m := range captured["messages"].([]any) {
				mm := m.(map[string]any)
				if mm["role"] == "tool" {
					out = append(out, mm["content"].(string))
				}
			}
			return out, rec.Header()
		}

		t5, h5 := sendOpenAI(5)
		t8, h8 := sendOpenAI(8)
		t9, h9 := sendOpenAI(9)

		// Epoch 1 prefix MUST stay 100% byte-identical across turns 5 -> 8 -> 9.
		for i := 0; i < 4; i++ {
			if t8[i] != t5[i] || t9[i] != t5[i] {
				t.Fatalf("Epoch 1 prefix stability violated at turn %d", i+1)
			}
		}
		// Turn 4 (index 3) MUST stay 100% verbatim anchor; Turns 1..3 & 5..8 MUST fold via [babel-ref:].
		if t9[3] != turns[3] {
			t.Fatalf("expected Epoch 1 Turn 4 anchor kept 100%% verbatim, got:\n%s", t9[3])
		}
		foldedCount := 0
		for _, idx := range []int{0, 1, 2, 4, 5, 6, 7} {
			if !strings.Contains(t9[idx], "[babel-ref: duplicate code block") || !strings.Contains(t9[idx], "shown verbatim in turn 4") {
				t.Fatalf("expected turn %d folded to verbatim turn 4, got:\n%s", idx+1, t9[idx])
			}
			foldedCount++
		}
		if foldedCount != 7 {
			t.Fatalf("expected 7 lossless folds across 2 committed epochs, got %d", foldedCount)
		}
		if t9[8] != turns[8] {
			t.Fatalf("expected keep_recent Turn 9 untouched")
		}

		orig9, _ := strconv.Atoi(h9.Get("X-Babel-Request-Original-Tokens"))
		saved9, _ := strconv.Atoi(h9.Get("X-Babel-Saved-Tokens"))
		orig5, _ := strconv.Atoi(h5.Get("X-Babel-Request-Original-Tokens"))
		saved5, _ := strconv.Atoi(h5.Get("X-Babel-Saved-Tokens"))
		orig8, _ := strconv.Atoi(h8.Get("X-Babel-Request-Original-Tokens"))
		saved8, _ := strconv.Atoi(h8.Get("X-Babel-Saved-Tokens"))
		t.Logf("CHAOS-3 65-line OpenAI balanced savings: T5=%d/%d (%.1f%%), T8=%d/%d (%.1f%%), T9=%d/%d (%.1f%%)",
			saved5, orig5, float64(saved5)*100/float64(max(orig5, 1)),
			saved8, orig8, float64(saved8)*100/float64(max(orig8, 1)),
			saved9, orig9, float64(saved9)*100/float64(max(orig9, 1)))
		if orig9 <= 0 || saved9*100 < orig9*65 {
			t.Fatalf("expected >=65%% savings on 9-turn 65-line session under balanced, got %d/%d", saved9, orig9)
		}

		// UI-7: lossless code-block dedup MUST emit strategy="code_block_dedup" (never false lossy tool_result_distill).
		if distTot := proxyMetrics.toolResultDistilledTotal.Load(); distTot != 0 {
			t.Fatalf("UI-7 violation: lossless code-block dedup incremented toolResultDistilledTotal=%d, want 0", distTot)
		}
		logsMutex.RLock()
		foundCodeBlockDedup := false
		for _, l := range proxyLogs {
			if l.ValidationMethod == "duplicate_backref" {
				if l.Strategy != "code_block_dedup" {
					logsMutex.RUnlock()
					t.Fatalf("UI-7 violation: code-block dedup log got Strategy=%q, want code_block_dedup", l.Strategy)
				}
				foundCodeBlockDedup = true
			}
		}
		logsMutex.RUnlock()
		if !foundCodeBlockDedup {
			t.Fatalf("UI-7 expected code_block_dedup ProxyLog entry")
		}
	})

	// 2. 18-line (~2,200-rune) Anthropic session (NO cache_control) under balanced.
	t.Run("anthropic_18line_oversized_balanced_lossless_dedup_no_cache_control", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyMetrics.toolResultDistilledTotal.Store(0)

		var lines18 []string
		lines18 = append(lines18, "export async function verifyTenantPolicy(ctx: RequestContext, token: string, cfg: PolicyConfig): Promise<PolicyOutcome> {")
		for i := 1; i <= 16; i++ {
			lines18 = append(lines18, fmt.Sprintf("  const rule%02d = await checkTenantConstraint(ctx, token, cfg.entries[%d], 'tenant_policy_guard_%02d'); if (!rule%02d.ok) return deny(rule%02d);", i, i, i, i, i))
		}
		lines18 = append(lines18, "  return { ok: true, tenant: ctx.tenantID, issuedAt: ctx.nowMs, signature: hashPolicy(token, cfg) }; }")

		var arrow18 strings.Builder
		for i, l := range lines18 {
			fmt.Fprintf(&arrow18, "%6d→%s\n", i+1, l)
		}
		block18 := strings.TrimSuffix(arrow18.String(), "\n")
		if len(block18) < 2000 {
			t.Fatalf("expected >=2000-byte 18-line Anthropic payload, got %d", len(block18))
		}

		turns := make([]string, 9)
		for i := 0; i < 9; i++ {
			turns[i] = fmt.Sprintf("Anthropic Read turn %d (src/policy/tenant.ts):\n%s", i+1, block18)
		}

		sendAnthropic := func(n int) ([]string, http.Header) {
			msgs := make([]any, 0, n*2)
			for i := 0; i < n; i++ {
				cid := fmt.Sprintf("anth18_%d", i+1)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": cid, "name": "Read", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": cid, "content": turns[i]}}},
				)
			}
			raw, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 64, "messages": msgs})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", "ant-key")
			rec := httptest.NewRecorder()
			anthropicProxyHandler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("anthropic turn %d status=%d body=%s", n, rec.Code, rec.Body.String())
			}
			var out []string
			for _, m := range captured["messages"].([]any) {
				mm := m.(map[string]any)
				if mm["role"] == "user" {
					parts := mm["content"].([]any)
					out = append(out, parts[0].(map[string]any)["content"].(string))
				}
			}
			return out, rec.Header()
		}

		a5, h5 := sendAnthropic(5)
		a9, h9 := sendAnthropic(9)
		for i := 0; i < 4; i++ {
			if a9[i] != a5[i] {
				t.Fatalf("Anthropic 18-line Epoch 1 prefix stability violated at turn %d", i+1)
			}
		}
		if a9[3] != turns[3] {
			t.Fatalf("expected Anthropic Turn 4 anchor kept verbatim")
		}
		for _, idx := range []int{0, 1, 2, 4, 5, 6, 7} {
			if !strings.Contains(a9[idx], "[babel-ref: duplicate code block") || !strings.Contains(a9[idx], "shown verbatim in turn 4") {
				t.Fatalf("expected Anthropic turn %d folded to verbatim turn 4, got:\n%s", idx+1, a9[idx])
			}
		}
		orig5, _ := strconv.Atoi(h5.Get("X-Babel-Request-Original-Tokens"))
		saved5, _ := strconv.Atoi(h5.Get("X-Babel-Saved-Tokens"))
		orig9, _ := strconv.Atoi(h9.Get("X-Babel-Request-Original-Tokens"))
		saved9, _ := strconv.Atoi(h9.Get("X-Babel-Saved-Tokens"))
		t.Logf("CHAOS-3 18-line Anthropic balanced savings (no cache_control): T5=%d/%d (%.1f%%), T9=%d/%d (%.1f%%)",
			saved5, orig5, float64(saved5)*100/float64(max(orig5, 1)),
			saved9, orig9, float64(saved9)*100/float64(max(orig9, 1)))
		if orig9 <= 0 || saved9*100 < orig9*60 {
			t.Fatalf("expected >=60%% savings on 9-turn 18-line Anthropic session under balanced, got %d/%d", saved9, orig9)
		}
		if distTot := proxyMetrics.toolResultDistilledTotal.Load(); distTot != 0 {
			t.Fatalf("UI-7 violation: lossless Anthropic code-block dedup incremented toolResultDistilledTotal=%d, want 0", distTot)
		}
	})
}

func TestProxyCodeBlockDedupSprint3MultiBlockAnthropicResponsesEditAndEpochPrefix(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetToolResultMemoCache()

	var captured map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		if strings.HasPrefix(r.URL.Path, "/v1/messages") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_s3", "type": "message", "role": "assistant",
				"content": []map[string]any{{"type": "text", "text": "ok"}},
				"usage":   map[string]any{"input_tokens": 120, "output_tokens": 4},
			})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/responses") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "resp_s3", "status": "completed",
				"output": []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "ok"}}}},
				"usage":  map[string]any{"input_tokens": 120, "output_tokens": 4},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 120},
		})
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "s3_coding",
		Profiles: map[string]Profile{
			"s3_coding": {
				Name:              "s3_coding",
				UpstreamOpenAI:    upstream.URL,
				UpstreamAnthropic: upstream.URL,
				TokenEncoding:     "o200k_base",
				StrategyPreset:    StrategyPresetBalanced,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()

	jwtTab := buildProxyTestGoSpan("JWTAuth", 10, 18, "tab")
	jwtArrow := buildProxyTestGoSpan("JWTAuth", 10, 18, "arrow")
	storeTab := buildProxyTestGoSpan("KeyStore", 1, 14, "tab")
	storeEditedTab := strings.Replace(storeTab, "Rule05", "Rule99", 1)
	auditTab := buildProxyTestGoSpan("AuditLog", 30, 12, "tab")

	// 1. Anthropic multi-content-block tool_result arrays + real codegraph_explore `── path:range ──`
	// headers + mid-conversation Edit: unchanged jwt.go folds, edited store.go NEVER folds.
	t.Run("anthropic_multiblock_tool_result_and_mid_edit", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyPolicyMu.Lock()
		proxyCompressToolResults = true
		proxySkipCacheControl = true
		proxyLocalFastPath = true
		proxyToolResultKeepRecent = 1
		proxyToolResultDistill = "off"
		proxyAsyncWarmup = false
		proxyPolicyMu.Unlock()

		anthRaw, _ := json.Marshal(map[string]any{
			"model": "claude-sonnet-4-5",
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "codegraph_explore", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "a1",
						"content": []any{
							map[string]any{"type": "text", "text": "── internal/auth/jwt.go:10-27 ──\n" + jwtTab},
							map[string]any{"type": "text", "text": "── internal/auth/store.go:1-14 ──\n" + storeTab},
						},
					},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "Edit", "input": map[string]any{"file_path": "internal/auth/store.go"}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": "Applied edit to internal/auth/store.go (Rule05 -> Rule99)."},
				}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a3", "name": "codegraph_explore", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "a3",
						"content": []any{
							map[string]any{"type": "text", "text": "── internal/auth/jwt.go:10-27 ──\n" + jwtArrow},
							map[string]any{"type": "text", "text": "── internal/auth/store.go:1-14 ──\n" + storeEditedTab},
							map[string]any{"type": "text", "text": "── internal/audit/log.go:30-41 ──\n" + auditTab},
						},
					},
				}},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthRaw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "ant-key")
		rec := httptest.NewRecorder()
		anthropicProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("anthropic multiblock status=%d body=%s", rec.Code, rec.Body.String())
		}
		msgs := captured["messages"].([]any)
		t1Parts := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)
		t1Jwt := t1Parts[0].(map[string]any)["text"].(string)
		t1Store := t1Parts[1].(map[string]any)["text"].(string)
		if !strings.Contains(t1Jwt, "[babel-ref: duplicate code block (internal/auth/jwt.go:10-27") || !strings.Contains(t1Jwt, "shown verbatim in turn 3") {
			t.Fatalf("expected multi-block turn 1 jwt.go to fold to turn 3, got:\n%s", t1Jwt)
		}
		if strings.Contains(t1Store, "[babel-ref:") || !strings.Contains(t1Store, "Rule05") {
			t.Fatalf("edited store.go in multi-block turn 1 MUST NOT fold to post-edit turn 3:\n%s", t1Store)
		}
	})

	// 2. OpenAI Responses function_call_output array (`input_text`) with `── path:range ──` + mid-edit.
	t.Run("openai_responses_array_function_call_output_and_mid_edit", func(t *testing.T) {
		resetToolResultMemoCache()
		proxyPolicyMu.Lock()
		proxyCompressToolResults = true
		proxySkipCacheControl = true
		proxyLocalFastPath = true
		proxyToolResultKeepRecent = 1
		proxyToolResultDistill = "off"
		proxyAsyncWarmup = false
		proxyPolicyMu.Unlock()

		respRaw, _ := json.Marshal(map[string]any{
			"model": "gpt-5",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "fc1", "name": "codegraph_explore", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "fc1", "output": []any{
					map[string]any{"type": "input_text", "text": "── internal/auth/jwt.go:10-27 ──\n" + jwtTab},
					map[string]any{"type": "input_text", "text": "── internal/auth/store.go:1-14 ──\n" + storeTab},
				}},
				map[string]any{"type": "function_call", "call_id": "fc2", "name": "Edit", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "fc2", "output": "Edited internal/auth/store.go"},
				map[string]any{"type": "function_call", "call_id": "fc3", "name": "Read", "arguments": "{}"},
				map[string]any{"type": "function_call_output", "call_id": "fc3", "output": []any{
					map[string]any{"type": "input_text", "text": "── internal/auth/jwt.go:10-27 ──\n" + jwtArrow},
					map[string]any{"type": "input_text", "text": "── internal/auth/store.go:1-14 ──\n" + storeEditedTab},
				}},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respRaw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		rec := httptest.NewRecorder()
		openAIResponsesProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("responses array status=%d body=%s", rec.Code, rec.Body.String())
		}
		inputs := captured["input"].([]any)
		o1 := inputs[1].(map[string]any)["output"].([]any)
		o1Jwt := o1[0].(map[string]any)["text"].(string)
		o1Store := o1[1].(map[string]any)["text"].(string)
		if !strings.Contains(o1Jwt, "[babel-ref: duplicate code block (internal/auth/jwt.go:10-27") || !strings.Contains(o1Jwt, "shown verbatim in turn 3") {
			t.Fatalf("expected Responses array turn 1 jwt.go folded to turn 3, got:\n%s", o1Jwt)
		}
		if strings.Contains(o1Store, "[babel-ref:") || !strings.Contains(o1Store, "Rule05") {
			t.Fatalf("edited store.go in Responses array turn 1 MUST NOT fold:\n%s", o1Store)
		}
	})

	// 3. Epoch mode (`balanced`) with a cache_control-protected prefix repeating a non-code tool output
	// (git diff / go test): Epoch 1 folds via whole-string back-ref pointing to frozen cached prefix
	// without mutating it, AND stays 100% byte-identical across Epoch 2.
	t.Run("balanced_epoch_cached_prefix_seeds_whole_string_dedup_with_prefix_stability", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatalf("applyStrategyPresetToRuntime(balanced): %v", err)
		}

		var diffBuf strings.Builder
		diffBuf.WriteString("diff --git a/internal/auth/policy.go b/internal/auth/policy.go\n--- a/internal/auth/policy.go\n+++ b/internal/auth/policy.go\n@@ -10,18 +10,20 @@ func Evaluate(ctx context.Context) error {\n")
		for i := 1; i <= 16; i++ {
			fmt.Fprintf(&diffBuf, " \tcheckInvariant%02d(ctx)\n", i)
		}
		diffBuf.WriteString("-\treturn verifyLegacyPolicy(ctx)\n+\treturn verifyStrictPolicy(ctx)\n")
		repeatedDiff := diffBuf.String()

		uniqueTurns := make([]string, 10)
		uniqueTurns[0] = repeatedDiff // cache_control prefix turn 1
		uniqueTurns[1] = repeatedDiff // Epoch 1 repeat of cached prefix turn 1!
		for i := 2; i < 10; i++ {
			uniqueTurns[i] = fmt.Sprintf("Command output step %d: status=ok checked_rule=rule_%02d elapsed=%dms\n%s", i+1, i+1, i*17, strings.Repeat(fmt.Sprintf("detail line step %d marker_%d\n", i+1, i), 12))
		}
		uniqueTurns[5] = repeatedDiff // Epoch 2 repeat of cached prefix turn 1!

		sendAnthropicCached := func(n int) ([]string, http.Header) {
			msgs := make([]any, 0, n*2)
			for i := 0; i < n; i++ {
				cid := fmt.Sprintf("epc_%d", i+1)
				msgs = append(msgs, map[string]any{
					"role":    "assistant",
					"content": []any{map[string]any{"type": "tool_use", "id": cid, "name": "Bash", "input": map[string]any{}}},
				})
				var trContent any = uniqueTurns[i]
				if i == 0 {
					trContent = []any{
						map[string]any{"type": "text", "text": uniqueTurns[i], "cache_control": map[string]any{"type": "ephemeral"}},
					}
				}
				msgs = append(msgs, map[string]any{
					"role":    "user",
					"content": []any{map[string]any{"type": "tool_result", "tool_use_id": cid, "content": trContent}},
				})
			}
			raw, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 64, "messages": msgs})
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", "ant-key")
			rec := httptest.NewRecorder()
			anthropicProxyHandler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("anthropic epoch cached turn %d status=%d body=%s", n, rec.Code, rec.Body.String())
			}
			var out []string
			for _, m := range captured["messages"].([]any) {
				mm := m.(map[string]any)
				if mm["role"] == "user" {
					tr := mm["content"].([]any)[0].(map[string]any)
					switch c := tr["content"].(type) {
					case string:
						out = append(out, c)
					case []any:
						out = append(out, c[0].(map[string]any)["text"].(string))
					}
				}
			}
			return out, rec.Header()
		}

		// Turn 6 has 1 cached prefix turn + 4 Epoch 1 turns (indices 1..4) + 1 keep_recent turn (index 5).
		out6, _ := sendAnthropicCached(6)
		// Turn 10 commits Epoch 2 (indices 5..8) + keep_recent (index 9).
		out10, _ := sendAnthropicCached(10)

		if out6[0] != repeatedDiff || out10[0] != repeatedDiff {
			t.Fatalf("cache_control prefix turn 1 MUST remain 100%% immutable verbatim")
		}
		if !strings.Contains(out6[1], "与较早") || !strings.Contains(out6[1], "turn=1") {
			t.Fatalf("expected Epoch 1 turn 2 repeated git diff to fold backward to cached prefix turn 1, got:\n%s", out6[1])
		}
		for i := 0; i < 5; i++ {
			if out10[i] != out6[i] {
				t.Fatalf("Epoch 1 prefix stability violated at turn %d:\nT6 =%q\nT10=%q", i+1, out6[i], out10[i])
			}
		}
		if !strings.Contains(out10[5], "与较早") || !strings.Contains(out10[5], "turn=1") {
			t.Fatalf("expected Epoch 2 turn 6 repeated git diff to fold backward to cached prefix turn 1, got:\n%s", out10[5])
		}
	})

	// 4. Realistic 10-turn multi-tool coding-agent transcript under `balanced` preset:
	// measures concrete BEFORE vs AFTER o200k_base tokens and asserts critical assertions survive.
	t.Run("realistic_10turn_coding_agent_transcript_before_after_metrics", func(t *testing.T) {
		resetToolResultMemoCache()
		if err := applyStrategyPresetToRuntime(StrategyPresetBalanced); err != nil {
			t.Fatalf("applyStrategyPresetToRuntime(balanced): %v", err)
		}

		var longGoTest strings.Builder
		longGoTest.WriteString("=== RUN   TestAuthPipeline\n")
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&longGoTest, "=== RUN   TestPassCase%02d\n--- PASS: TestPassCase%02d (0.01s)\n", i, i)
		}
		longGoTest.WriteString("=== RUN   TestRefreshTokenRotation\n")
		longGoTest.WriteString("    refresh_test.go:88: expected HTTP 401 on reused token\n")
		longGoTest.WriteString("    refresh_test.go:89: got HTTP 200 (replay accepted)\n")
		longGoTest.WriteString("--- FAIL: TestRefreshTokenRotation (0.04s)\n")
		longGoTest.WriteString("FAIL\tgithub.com/example/auth/internal/auth\t0.81s\n")

		var winGrep strings.Builder
		for i := 1; i <= 22; i++ {
			fmt.Fprintf(&winGrep, "C:\\repo\\internal\\auth\\jwt.go:%d:checkJWTAuthRule%02d(ctx, token)\n", 10+i, i)
		}
		for i := 1; i <= 22; i++ {
			fmt.Fprintf(&winGrep, "C:\\repo\\internal\\auth\\store.go:%d:checkKeyStoreRule%02d(ctx, token)\n", i, i)
		}

		var pytestXdist strings.Builder
		pytestXdist.WriteString("============================= test session starts ==============================\n")
		for i := 1; i <= 36; i++ {
			fmt.Fprintf(&pytestXdist, "[gw%d] [%3d%%] PASSED tests/test_auth.py::test_policy_rule_%02d\n", i%4, i*2, i)
		}
		pytestXdist.WriteString("[gw1] [ 98%] FAILED tests/test_auth.py::test_replay_token_rejected\n")
		pytestXdist.WriteString("=================================== FAILURES ===================================\n")
		pytestXdist.WriteString("_________________________ test_replay_token_rejected ___________________________\n")
		pytestXdist.WriteString(">       assert resp.status_code == 401\n")
		pytestXdist.WriteString("E       AssertionError: assert 200 == 401\n")
		pytestXdist.WriteString("1 failed, 36 passed in 2.41s\n")

		turns := []struct {
			tool string
			out  string
		}{
			{"codegraph_explore", "── internal/auth/jwt.go:10-27 ──\n" + jwtTab + "\n\n── internal/auth/store.go:1-14 ──\n" + storeTab},
			{"Bash", longGoTest.String()},
			{"Grep", winGrep.String()},
			{"Read", "── internal/auth/jwt.go:10-27 ──\n" + jwtArrow},
			{"Bash", pytestXdist.String()},
			{"Edit", "Updated internal/auth/store.go (Rule05 -> Rule99)."},
			{"codegraph_explore", "── internal/auth/jwt.go:10-27 ──\n" + jwtTab + "\n\n── internal/auth/store.go:1-14 ──\n" + storeEditedTab},
			{"Read", "── internal/auth/jwt.go:10-27 ──\n" + jwtArrow},
			{"Bash", longGoTest.String()},
			{"Read", "── internal/audit/log.go:30-41 ──\n" + auditTab},
		}

		msgs := make([]any, 0, len(turns)*2)
		for i, tr := range turns {
			cid := fmt.Sprintf("s3t_%d", i+1)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": cid, "type": "function", "function": map[string]any{"name": tr.tool, "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": cid, "content": tr.out},
			)
		}
		raw, _ := json.Marshal(map[string]any{"model": "gpt-4o-mini", "messages": msgs})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer k")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("10-turn transcript status=%d body=%s", rec.Code, rec.Body.String())
		}

		origTok, _ := strconv.Atoi(rec.Header().Get("X-Babel-Request-Original-Tokens"))
		savedTok, _ := strconv.Atoi(rec.Header().Get("X-Babel-Saved-Tokens"))
		compTok := origTok - savedTok
		pct := float64(savedTok) * 100 / float64(max(origTok, 1))
		t.Logf("Sprint 3 realistic 10-turn coding-agent transcript (balanced, o200k_base): before=%d tokens, after=%d tokens, saved=%d tokens (%.1f%%)",
			origTok, compTok, savedTok, pct)

		if origTok <= 0 || savedTok*100 < origTok*35 {
			t.Fatalf("expected >=35%% token savings on realistic 10-turn coding-agent transcript, got %d/%d (%.1f%%)", savedTok, origTok, pct)
		}

		var outTools []string
		for _, m := range captured["messages"].([]any) {
			mm := m.(map[string]any)
			if mm["role"] == "tool" {
				outTools = append(outTools, mm["content"].(string))
			}
		}
		// Turn 1 jwt.go folded, store.go pre-edit preserved.
		if !strings.Contains(outTools[0], "[babel-ref: duplicate code block (internal/auth/jwt.go:10-27") {
			t.Fatalf("expected turn 1 jwt.go folded:\n%s", outTools[0])
		}
		if !strings.Contains(outTools[0], "Rule05") {
			t.Fatalf("expected turn 1 pre-edit store.go preserved:\n%s", outTools[0])
		}
		// Turn 2 go test failure assertion lines preserved!
		if !strings.Contains(outTools[1], "refresh_test.go:88") || !strings.Contains(outTools[1], "--- FAIL: TestRefreshTokenRotation") {
			t.Fatalf("expected turn 2 go test failure assertions preserved:\n%s", outTools[1])
		}
		// Turn 3 Windows rg grouped cleanly!
		if !strings.Contains(outTools[2], "C:\\repo\\internal\\auth\\jwt.go") || !strings.Contains(outTools[2], "C:\\repo\\internal\\auth\\store.go") {
			t.Fatalf("expected turn 3 Windows rg paths preserved:\n%s", outTools[2])
		}
		// Turn 5 pytest-xdist failure assertion preserved and 36 PASSED folded!
		if !strings.Contains(outTools[4], "AssertionError: assert 200 == 401") || strings.Contains(outTools[4], "test_policy_rule_15") {
			t.Fatalf("expected turn 5 pytest-xdist passed tests folded while failure assertion preserved:\n%s", outTools[4])
		}
	})
}
