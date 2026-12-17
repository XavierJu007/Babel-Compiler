package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMultiUpstreamRoutingPerProtocol(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var openaiHits, anthropicHits, geminiHits atomic.Int32
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"oa","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`)
	}))
	defer openaiSrv.Close()

	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"anth","type":"message","usage":{"input_tokens":20}}`)
	}))
	defer anthropicSrv.Close()

	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		geminiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":20}}`)
	}))
	defer geminiSrv.Close()

	compSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		writeModelContent(w, "short")
	}))
	defer compSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "multi",
		Profiles: map[string]Profile{
			"multi": {
				Name:              "multi",
				APIKey:            "comp-key",
				BaseURL:           compSrv.URL,
				Model:             "m",
				UpstreamOpenAI:    openaiSrv.URL + "/v1",
				UpstreamAnthropic: anthropicSrv.URL,
				UpstreamGemini:    geminiSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()

	reqOA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	reqOA.Header.Set("Content-Type", "application/json")
	reqOA.Header.Set("Authorization", "Bearer oa-k")
	recOA := httptest.NewRecorder()
	mux.ServeHTTP(recOA, reqOA)
	if recOA.Code != http.StatusOK || openaiHits.Load() != 1 {
		t.Fatalf("OpenAI routing failed: code=%d hits=%d body=%s", recOA.Code, openaiHits.Load(), recOA.Body.String())
	}

	reqAnth := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	reqAnth.Header.Set("Content-Type", "application/json")
	reqAnth.Header.Set("x-api-key", "anth-k")
	recAnth := httptest.NewRecorder()
	mux.ServeHTTP(recAnth, reqAnth)
	if recAnth.Code != http.StatusOK || anthropicHits.Load() != 1 {
		t.Fatalf("Anthropic routing failed: code=%d hits=%d body=%s", recAnth.Code, anthropicHits.Load(), recAnth.Body.String())
	}

	reqGem := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	reqGem.Header.Set("Content-Type", "application/json")
	reqGem.Header.Set("x-goog-api-key", "gem-k")
	recGem := httptest.NewRecorder()
	mux.ServeHTTP(recGem, reqGem)
	if recGem.Code != http.StatusOK || geminiHits.Load() != 1 {
		t.Fatalf("Gemini routing failed: code=%d hits=%d body=%s", recGem.Code, geminiHits.Load(), recGem.Body.String())
	}

	// Verify /v1/models passthrough routes to UpstreamOpenAI while /v1/messages/count_tokens routes to UpstreamAnthropic.
	reqModels := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqModels.Header.Set("Authorization", "Bearer oa-k")
	recModels := httptest.NewRecorder()
	mux.ServeHTTP(recModels, reqModels)
	if recModels.Code != http.StatusOK || openaiHits.Load() != 2 {
		t.Fatalf("/v1/models routing failed: code=%d openaiHits=%d", recModels.Code, openaiHits.Load())
	}

	reqCount := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude","messages":[]}`))
	reqCount.Header.Set("x-api-key", "anth-k")
	recCount := httptest.NewRecorder()
	mux.ServeHTTP(recCount, reqCount)
	if recCount.Code != http.StatusOK || anthropicHits.Load() != 2 {
		t.Fatalf("/v1/messages/count_tokens routing failed: code=%d anthropicHits=%d", recCount.Code, anthropicHits.Load())
	}
}

func TestGeminiTransparentProxyCachedContentSSEAndSecretRedaction(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	proxySkipCacheControl = true

	const sysInstr = "Always follow every repository security policy strictly and never alter JSON schema keys."
	const sysShort = "Enforce security policy; keep JSON keys."
	const cachedSys = "Cached system instruction pinned by cachedContent handle that must remain byte-identical."
	const userLong = "Please carefully analyze the deployment checklist, verify every constraint, and report concise findings."
	const userShort = "Analyze deployment checklist & constraints concisely."
	const modelTurn = "Understood. I will preserve all constraints faithfully across every step of the response."
	const thoughtPart = "Internal chain of thought text that must never be modified."
	const toolDesc = "Execute structured SQL verification queries with read-only permissions across staging databases."
	const toolShort = "Run read-only SQL checks on staging DB."

	compiler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		switch orig {
		case sysInstr:
			writeModelContent(w, sysShort)
		case userLong:
			writeModelContent(w, userShort)
		case toolDesc:
			writeModelContent(w, toolShort)
		case cachedSys, modelTurn, thoughtPart:
			t.Errorf("compiler received protected Gemini part: %q", orig)
			writeModelContent(w, orig)
		default:
			writeModelContent(w, orig)
		}
	}))
	defer compiler.Close()

	var seenBodies []map[string]any
	var seenQueryKeys []string
	var seenPaths []string
	geminiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		seenQueryKeys = append(seenQueryKeys, r.URL.Query().Get("key"))
		if r.URL.Path == "/v1beta/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		doc, err := decodeProxyPayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		seenBodies = append(seenBodies, doc)
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":95,\"cachedContentTokenCount\":60}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":120,"cachedContentTokenCount":80}}`)
	}))
	defer geminiUp.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "gem",
		Profiles: map[string]Profile{
			"gem": {
				Name:           "gem",
				APIKey:         "compiler-secret-do-not-leak",
				BaseURL:        compiler.URL,
				Model:          "m",
				UpstreamGemini: geminiUp.URL + "/v1beta",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	mux := newServerMux()

	// 1) Missing caller auth -> 401 Gemini error without borrowing compiler key.
	unauthReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(`{"contents":[]}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized || !strings.Contains(unauthRec.Body.String(), "UNAUTHENTICATED") {
		t.Fatalf("expected 401 UNAUTHENTICATED, got %d body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	// 2) Full generateContent payload with systemInstruction, user+thought+functionResponse+model, tools.
	genBody, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{
			"parts": []any{map[string]any{"text": sysInstr}},
		},
		"contents": []any{
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"text": thoughtPart, "thought": true},
					map[string]any{"text": userLong},
					map[string]any{"functionResponse": map[string]any{"name": "sql", "response": map[string]any{"rows": 2}}},
				},
			},
			map[string]any{
				"role":  "model",
				"parts": []any{map[string]any{"text": modelTurn}},
			},
		},
		"tools": []any{
			map[string]any{
				"functionDeclarations": []any{
					map[string]any{"name": "run_sql", "description": toolDesc},
				},
			},
		},
	})
	genReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent?key=AIzaSyTestSecretKey999999999999", bytes.NewReader(genBody))
	genReq.Header.Set("Content-Type", "application/json")
	genRec := httptest.NewRecorder()
	mux.ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK {
		t.Fatalf("Gemini generateContent HTTP %d: %s", genRec.Code, genRec.Body.String())
	}

	// 3) cachedContent protection + SSE streaming usageMetadata.
	sseBody, _ := json.Marshal(map[string]any{
		"cachedContent": "cachedContents/ctx-123",
		"systemInstruction": map[string]any{
			"parts": []any{map[string]any{"text": cachedSys}},
		},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": userLong}}},
		},
	})
	sseReq := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", bytes.NewReader(sseBody))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("x-goog-api-key", "goog-hdr-key")
	sseRec := httptest.NewRecorder()
	mux.ServeHTTP(sseRec, sseReq)
	if sseRec.Code != http.StatusOK {
		t.Fatalf("Gemini SSE HTTP %d: %s", sseRec.Code, sseRec.Body.String())
	}

	// 4) Non-generate passthrough GET /v1beta/models (avoid duplicate /v1beta in target path!).
	listReq := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
	listReq.Header.Set("x-goog-api-key", "goog-hdr-key")
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "gemini-2.5-flash") {
		t.Fatalf("/v1beta/models passthrough failed: code=%d body=%s", listRec.Code, listRec.Body.String())
	}

	if len(seenPaths) != 3 || seenPaths[0] != "/v1beta/models/gemini-2.5-flash:generateContent" || seenPaths[2] != "/v1beta/models" {
		t.Fatalf("unexpected upstream Gemini paths (check /v1beta deduplication): %v", seenPaths)
	}
	if seenQueryKeys[0] != "AIzaSyTestSecretKey999999999999" {
		t.Fatalf("query key lost on forwarding: %q", seenQueryKeys[0])
	}
	b0 := seenBodies[0]
	if gotSys := b0["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"]; gotSys != sysShort {
		t.Fatalf("systemInstruction not compressed: %v", gotSys)
	}
	userParts := b0["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if userParts[0].(map[string]any)["text"] != thoughtPart || userParts[1].(map[string]any)["text"] != userShort {
		t.Fatalf("Gemini user parts mismatch: %+v", userParts)
	}
	if b0["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != modelTurn {
		t.Fatalf("Gemini model turn was wrongly mutated")
	}
	if gotTool := b0["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)["description"]; gotTool != toolShort {
		t.Fatalf("Gemini functionDeclaration description not compressed: %v", gotTool)
	}
	b1 := seenBodies[1]
	if gotCachedSys := b1["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"]; gotCachedSys != cachedSys {
		t.Fatalf("cachedContent systemInstruction was mutated: %v", gotCachedSys)
	}

	if got := redactURLQuerySecret("Get \"https://api.example/v1beta/models/m:generateContent?key=AIzaSecretValue12345&alt=sse\": dial tcp"); strings.Contains(got, "AIzaSecretValue") || !strings.Contains(got, "key=***[REDACTED]") {
		t.Fatalf("redactURLQuerySecret failed: %q", got)
	}
	if got := proxyMetrics.upstreamCachedTokensTotal.Load(); got < 140 {
		t.Fatalf("expected Gemini JSON+SSE cachedContentTokenCount (80+60) in upstreamCachedTokensTotal, got %d", got)
	}
}

func TestGeminiPassthroughBlocksLANUpstreamHeaderByDefault(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	var attackerHits atomic.Int64
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	var okHits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash"}]}`)
	}))
	defer upstream.Close()

	lanGuard := &localHTTPGuard{next: newServerMux(), host: "0.0.0.0", port: "18080", wildcard: true, nonLoopback: true}

	req := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:18080/v1beta/models?key=secret-k", nil)
	req.Header.Set("X-Upstream-BaseURL", attacker.URL)
	rec := httptest.NewRecorder()
	lanGuard.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "BABEL_ALLOW_LAN_UPSTREAM_HEADER") {
		t.Fatalf("expected LAN mode to block X-Upstream-BaseURL on Gemini passthrough, got %d %s", rec.Code, rec.Body.String())
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("attacker upstream was contacted %d times despite LAN guard", attackerHits.Load())
	}

	t.Setenv("BABEL_ALLOW_LAN_UPSTREAM_HEADER", "1")
	req2 := httptest.NewRequest(http.MethodGet, "http://192.168.1.10:18080/v1beta/models?key=secret-k", nil)
	req2.Header.Set("X-Upstream-BaseURL", upstream.URL)
	rec2 := httptest.NewRecorder()
	lanGuard.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || okHits.Load() != 1 {
		t.Fatalf("expected allowed LAN X-Upstream-BaseURL to forward to upstream, got code=%d hits=%d body=%s", rec2.Code, okHits.Load(), rec2.Body.String())
	}
}

func TestGeminiStreamGenerateContentSetsIdentityAndFlushesChunks(t *testing.T) {
	for _, bypass := range []bool{false, true} {
		name := "structured"
		if bypass {
			name = "bypass"
		}
		t.Run(name, func(t *testing.T) {
			isolateDomainIntegration(t)
			isolateProxyState(t)
			resetProxySpeedVars(t)

			var gotAcceptEncoding atomic.Value
			releaseChunk2 := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `[{"candidates":[{"content":{"parts":[{"text":"part1"}]}}]},`)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				select {
				case <-releaseChunk2:
				case <-time.After(3 * time.Second):
				}
				_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"part2"}]}}]}]`)
			}))
			defer upstream.Close()

			if err := writeConfigFile(Config{
				ActiveProfile: "gem",
				Profiles: map[string]Profile{
					"gem": {Name: "gem", APIKey: "k", BaseURL: upstream.URL, UpstreamGemini: upstream.URL, Model: "m"},
				},
			}); err != nil {
				t.Fatal(err)
			}

			srv := httptest.NewServer(newServerMux())
			defer srv.Close()

			req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-goog-api-key", "goog-k")
			req.Header.Set("Accept-Encoding", "gzip, br")
			if bypass {
				req.Header.Set("X-Babel-Bypass", "1")
			}

			client := srv.Client()
			client.Timeout = 5 * time.Second
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			firstChunk := make([]byte, 128)
			n, readErr := resp.Body.Read(firstChunk)
			close(releaseChunk2)
			if readErr != nil || n == 0 || !strings.Contains(string(firstChunk[:n]), "part1") {
				t.Fatalf("expected immediate first chunk flush before chunk2 release, n=%d err=%v body=%q", n, readErr, string(firstChunk[:n]))
			}
			rest, err := io.ReadAll(resp.Body)
			if err != nil || !strings.Contains(string(rest), "part2") {
				t.Fatalf("expected trailing chunk part2, err=%v rest=%q", err, string(rest))
			}
			if enc, _ := gotAcceptEncoding.Load().(string); enc != "identity" {
				t.Fatalf("expected Accept-Encoding=identity for :streamGenerateContent (%s), got %q", name, enc)
			}
		})
	}
}

func TestGeminiParametersJsonSchemaCompactionAndAccounting(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxySkipCacheControl = true
	proxyCompressToolResults = true
	proxyMinRunes = 60
	proxyPolicyMu.Unlock()

	longSchemaDesc := "Execute structured read-only SQL verification queries across staging databases and return formatted rows without mutating any state."
	longDeclDesc := "Run a safe diagnostic query against the configured staging database cluster."

	toolsPayload := []any{
		map[string]any{
			"functionDeclarations": []any{
				map[string]any{
					"name":        "query_camel",
					"description": longDeclDesc,
					"parametersJsonSchema": map[string]any{
						"$schema":     "https://json-schema.org/draft/2020-12/schema",
						"type":        "object",
						"description": "",
						"examples":    []any{},
						"required":    []any{},
						"deprecated":  false,
						"properties": map[string]any{
							"sql": map[string]any{
								"type":        "string",
								"title":       "",
								"description": longSchemaDesc,
							},
						},
					},
				},
			},
			"function_declarations": []any{
				map[string]any{
					"name": "query_snake",
					"parameters_json_schema": map[string]any{
						"$schema":    "https://json-schema.org/draft/2020-12/schema",
						"type":       "object",
						"$comment":   "",
						"deprecated": false,
						"properties": map[string]any{
							"limit": map[string]any{
								"type":        "integer",
								"description": longSchemaDesc,
							},
						},
					},
				},
			},
		},
	}

	// 1) collectGeminiToolsBlocks collects descriptions from both parametersJsonSchema and parameters_json_schema.
	var blocks []proxyTextBlock
	var estOrig, estComp int
	var protected bool
	collectGeminiToolsBlocks(context.Background(), toolsPayload, false, true, "estimate", &protected, &blocks, &estOrig, &estComp)
	if protected || len(blocks) != 3 {
		t.Fatalf("expected 3 collected blocks (decl desc + 2 schema prop descs) and protected=false, got len=%d protected=%v", len(blocks), protected)
	}

	// 2) skipProtect=true accounts tokens for declaration description and both parametersJsonSchema variants.
	var protBlocks []proxyTextBlock
	var protOrig, protComp int
	var isProt bool
	collectGeminiToolsBlocks(context.Background(), toolsPayload, true, true, "estimate", &isProt, &protBlocks, &protOrig, &protComp)
	if !isProt || len(protBlocks) != 0 || protOrig <= 0 || protOrig != protComp {
		t.Fatalf("expected protected token accounting > 0 without blocks, got prot=%v len=%d orig=%d comp=%d", isProt, len(protBlocks), protOrig, protComp)
	}

	// 3) estimateToolsDescriptionsTokensWithContext matches protected Gemini accounting.
	var estFnOrig, estFnComp int
	estimateToolsDescriptionsTokensWithContext(context.Background(), toolsPayload, "estimate", &estFnOrig, &estFnComp)
	if estFnOrig != protOrig || estFnComp != protComp {
		t.Fatalf("estimateToolsDescriptionsTokensWithContext mismatch: got (%d,%d), want (%d,%d)", estFnOrig, estFnComp, protOrig, protComp)
	}

	// 4) visitToolsListSchemas visits both parametersJsonSchema and parameters_json_schema.
	visited := 0
	visitToolsListSchemas(toolsPayload, false, false, func(schema map[string]any) bool {
		visited++
		return false
	})
	if visited != 2 {
		t.Fatalf("expected visitToolsListSchemas to visit 2 schemas, got %d", visited)
	}

	// 5) End-to-end Gemini proxy request compacts schema boilerplate in parametersJsonSchema & parameters_json_schema
	//    and accounts tokens for protected functionResponse outputs.
	var upstreamCaptured atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, ":generateContent") {
			upstreamCaptured.Store(string(raw))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":50}}`)
			return
		}
		writeModelContent(w, `{"pass":true,"missing":[]}`)
	}))
	defer upstream.Close()
	compilerCB = newCircuitBreaker(1, time.Minute)
	compilerCB.RecordFailure()
	if err := writeConfigFile(Config{
		ActiveProfile: "gem",
		Profiles: map[string]Profile{
			"gem": {Name: "gem", APIKey: "k", BaseURL: upstream.URL, UpstreamGemini: upstream.URL, Model: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	recentRespText := strings.Repeat("recent functionResponse token accounting payload ", 4)
	bodyBytes, _ := json.Marshal(map[string]any{
		"contents": []any{
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"functionResponse": map[string]any{"name": "query_camel", "response": map[string]any{"output": recentRespText}}},
				},
			},
		},
		"tools": toolsPayload,
	})

	// Check protected functionResponse token accounting directly via collectBlocks.
	var gemDoc map[string]any
	gemDoc, _ = decodeProxyPayload(bodyBytes)
	var fnBlocks []proxyTextBlock
	var fnOrig, fnComp int
	geminiProxyAdapter.collectBlocks(gemDoc, proxyCollectOptions{
		skipCacheControl:     true,
		compressToolResults:  true,
		toolResultKeepRecent: 2,
		toolResultKeepRecentSet: true,
		tokenEncoding:        "estimate",
	}, &fnBlocks, &fnOrig, &fnComp)
	wantRespTok := countProxyTokens(recentRespText, "estimate")
	if fnOrig != wantRespTok || fnComp != wantRespTok || len(fnBlocks) != 3 {
		t.Fatalf("expected protected functionResponse (%d tokens) accounted in estOrig/estComp and 3 tool blocks, got orig=%d comp=%d blocks=%d", wantRespTok, fnOrig, fnComp, len(fnBlocks))
	}

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", "goog-k")
	rec := httptest.NewRecorder()
	geminiRouteHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected X-Babel-Status=adopted for schema compaction, got %q", rec.Header().Get("X-Babel-Status"))
	}
	capturedStr, _ := upstreamCaptured.Load().(string)
	if !strings.Contains(capturedStr, `"$schema"`) {
		t.Fatalf("expected $schema dialect URI preserved, got %s", capturedStr)
	}
	if strings.Contains(capturedStr, `"examples":[]`) || strings.Contains(capturedStr, `"required":[]`) || strings.Contains(capturedStr, `"$comment":""`) || strings.Contains(capturedStr, `"deprecated":false`) {
		t.Fatalf("expected empty boilerplate pruned from parametersJsonSchema/parameters_json_schema, got %s", capturedStr)
	}
}

func TestGeminiSSETruncatedWithUsageMetadataDoesNotBookSavings(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	resetAllTelemetryState()
	t.Cleanup(resetAllTelemetryState)

	// Unit check: intermediate usageMetadata without finishReason must NOT mark stream complete.
	s := newGeminiSSEUsageSampler()
	s.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":420,\"cachedContentTokenCount\":100}}\n\n"))
	if s.IsComplete() {
		t.Fatalf("CHAOS-2 regression: intermediate Gemini SSE chunk with usageMetadata but no finishReason marked complete")
	}
	if s.Usage().PromptTokens != 420 || s.Usage().CachedTokens != 100 {
		t.Fatalf("expected usageMetadata still sampled from intermediate chunk, got %+v", s.Usage())
	}
	// Explicit finishReason marks complete.
	s.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":420,\"cachedContentTokenCount\":100}}\n\n"))
	if !s.IsComplete() {
		t.Fatalf("expected Gemini SSE chunk with finishReason=STOP to mark complete")
	}

	// End-to-end check: truncated Gemini SSE (usageMetadata present, no finishReason) must record upstream_error and 0 saved tokens.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":250}}\n\n")
		// Premature EOF without finishReason.
	}))
	defer upstream.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "gem",
		Profiles: map[string]Profile{
			"gem": {
				Name:           "gem",
				UpstreamGemini: upstream.URL,
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	configureProxySpeedDefaults()
	_ = applyStrategyPresetToRuntime(StrategyPresetLocalOnly)

	compressibleSystem := strings.Repeat("Please   note   that   in   order   to   validate   configuration   deterministically,   we   should   preserve   every   exact   flag   carefully.   ", 3)
	bodyBytes, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{"parts": []map[string]string{{"text": compressibleSystem}}},
		"contents":          []map[string]any{{"role": "user", "parts": []map[string]string{{"text": "hi"}}}},
	})

	beforeErr := proxyMetrics.upstreamErrorTotal.Load()
	beforeAdopted := proxyMetrics.adoptedTotal.Load()
	beforeSaved := proxyMetrics.adoptedSavedTokensTotal.Load()

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", "goog-k")
	rec := httptest.NewRecorder()
	newServerMux().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 headers already flushed before EOF, got %d", rec.Code)
	}
	if proxyMetrics.upstreamErrorTotal.Load() != beforeErr+1 {
		t.Fatalf("CHAOS-2 regression: expected upstreamErrorTotal +1 on truncated Gemini SSE, got delta=%d", proxyMetrics.upstreamErrorTotal.Load()-beforeErr)
	}
	if proxyMetrics.adoptedTotal.Load() != beforeAdopted || proxyMetrics.adoptedSavedTokensTotal.Load() != beforeSaved {
		t.Fatalf("CHAOS-2 regression: truncated Gemini SSE booked false savings (adopted delta=%d, saved delta=%d)",
			proxyMetrics.adoptedTotal.Load()-beforeAdopted, proxyMetrics.adoptedSavedTokensTotal.Load()-beforeSaved)
	}
	snap := sessionLedger.TotalsStructSnapshot()
	if snap.AdoptedSavedTokens != 0 || snap.FailedRequests != 1 {
		t.Fatalf("CHAOS-2 regression: session ledger expected failed=1 saved=0, got failed=%d saved=%d", snap.FailedRequests, snap.AdoptedSavedTokens)
	}
}
